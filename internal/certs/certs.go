/*
Copyright 2026 The kube-compose Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package certs creates and rotates the mTLS certificates between the build
// controller and buildkitd (design section 11.6), so the chart needs neither
// cert-manager nor Helm-generated certificates.
//
// Two Secrets in the controller's namespace:
//   - <name>-ca (ca.crt, ca.key): the CA, read only by the controller.
//   - <name> (ca.crt, tls.crt, tls.key): buildkitd's server certificate,
//     mounted by buildkitd.
//
// The controller's client certificate is kept in memory and reissued when it
// nears expiry.
package certs

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	caValidity = 10 * 365 * 24 * time.Hour

	// KeyCACert, KeyCAKey, KeyCert and KeyKey are the Secret data keys.
	KeyCACert = "ca.crt"
	KeyCAKey  = "ca.key"
	KeyCert   = "tls.crt"
	KeyKey    = "tls.key"

	clientCommonName = "kube-compose-build-controller"
)

// ErrNotReady is returned by ClientTLS before the first successful Ensure.
var ErrNotReady = errors.New("buildkitd certificates are not ready yet")

// Manager keeps the certificates valid.
type Manager struct {
	// Client writes Secrets and deletes buildkitd pods; Reader reads Secrets
	// without caching them.
	Client client.Client
	Reader client.Reader

	Namespace string
	// SecretName is buildkitd's server certificate Secret; the CA is stored in
	// SecretName + "-ca".
	SecretName string
	// ServiceName is the headless buildkitd Service; it determines the
	// server certificate's DNS names.
	ServiceName string
	// BuildKitPodLabels select the buildkitd pods to restart after the server
	// certificate changes, because buildkitd only reads it at start-up.
	BuildKitPodLabels map[string]string

	Validity     time.Duration
	RotateBefore time.Duration
	// Interval between checks when running as a manager Runnable.
	Interval time.Duration

	// Now is for tests.
	Now func() time.Time

	mu        sync.RWMutex
	clientTLS *tls.Config
	clientExp time.Time
	caPEM     []byte
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Start runs Ensure now and then every Interval, until ctx is cancelled. It
// implements manager.Runnable.
func (m *Manager) Start(ctx context.Context) error {
	log := logf.FromContext(ctx).WithName("certs")
	interval := m.Interval
	if interval == 0 {
		interval = time.Hour
	}
	for {
		if err := m.Ensure(ctx); err != nil {
			log.Error(err, "ensuring buildkitd certificates")
			interval = min(interval, time.Minute)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// NeedLeaderElection makes only the leader write certificates.
func (m *Manager) NeedLeaderElection() bool { return true }

// ClientTLS returns the TLS configuration for dialling buildkitd at serverName.
func (m *Manager) ClientTLS(serverName string) (*tls.Config, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.clientTLS == nil {
		return nil, ErrNotReady
	}
	cfg := m.clientTLS.Clone()
	cfg.ServerName = serverName
	return cfg, nil
}

// Ensure creates or rotates the CA, the server certificate and the client
// certificate as needed.
func (m *Manager) Ensure(ctx context.Context) error {
	ca, caKey, caPEM, err := m.ensureCA(ctx)
	if err != nil {
		return err
	}
	if err := m.ensureServer(ctx, ca, caKey, caPEM); err != nil {
		return err
	}
	return m.ensureClient(ca, caKey, caPEM)
}

func (m *Manager) caSecretName() string { return m.SecretName + "-ca" }

func (m *Manager) ensureCA(ctx context.Context) (*x509.Certificate, *ecdsa.PrivateKey, []byte, error) {
	s, err := m.getSecret(ctx, m.caSecretName())
	if err != nil {
		return nil, nil, nil, err
	}
	if s != nil {
		cert, key, err := parsePair(s.Data[KeyCACert], s.Data[KeyCAKey])
		if err == nil && m.fresh(cert) {
			return cert, key, s.Data[KeyCACert], nil
		}
	}

	logf.FromContext(ctx).Info("issuing buildkitd CA", "secret", m.caSecretName())
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl := m.template("kube-compose-buildkitd-ca", caValidity)
	tmpl.IsCA = true
	tmpl.BasicConstraintsValid = true
	tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM, keyPEM, err := encode(der, key)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := m.writeSecret(ctx, m.caSecretName(), map[string][]byte{KeyCACert: certPEM, KeyCAKey: keyPEM}); err != nil {
		return nil, nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return cert, key, certPEM, err
}

func (m *Manager) ensureServer(ctx context.Context, ca *x509.Certificate, caKey *ecdsa.PrivateKey, caPEM []byte) error {
	s, err := m.getSecret(ctx, m.SecretName)
	if err != nil {
		return err
	}
	if s != nil && bytes.Equal(s.Data[KeyCACert], caPEM) {
		if cert, _, err := parsePair(s.Data[KeyCert], s.Data[KeyKey]); err == nil && m.fresh(cert) && cert.CheckSignatureFrom(ca) == nil {
			return nil
		}
	}

	logf.FromContext(ctx).Info("issuing buildkitd server certificate", "secret", m.SecretName)
	tmpl := m.template(m.ServiceName, m.Validity)
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	svc, ns := m.ServiceName, m.Namespace
	tmpl.DNSNames = []string{
		svc, svc + "." + ns, svc + "." + ns + ".svc", svc + "." + ns + ".svc.cluster.local",
		// StatefulSet pods: <pod>.<svc>.<ns>.svc
		"*." + svc, "*." + svc + "." + ns + ".svc", "*." + svc + "." + ns + ".svc.cluster.local",
	}
	certPEM, keyPEM, err := m.issue(tmpl, ca, caKey)
	if err != nil {
		return err
	}
	if err := m.writeSecret(ctx, m.SecretName, map[string][]byte{KeyCACert: caPEM, KeyCert: certPEM, KeyKey: keyPEM}); err != nil {
		return err
	}
	// A freshly created Secret is picked up by pods still waiting to start; a
	// rotated one needs a restart.
	if s != nil {
		return m.restartBuildKit(ctx)
	}
	return nil
}

func (m *Manager) ensureClient(ca *x509.Certificate, caKey *ecdsa.PrivateKey, caPEM []byte) error {
	m.mu.RLock()
	current := m.clientTLS != nil && bytes.Equal(m.caPEM, caPEM) && m.clientExp.Sub(m.now()) > m.RotateBefore
	m.mu.RUnlock()
	if current {
		return nil
	}
	tmpl := m.template(clientCommonName, m.Validity)
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	certPEM, keyPEM, err := m.issue(tmpl, ca, caKey)
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.clientTLS = &tls.Config{
		Certificates: []tls.Certificate{pair},
		RootCAs:      pool,
		MinVersion:   tls.VersionTLS12,
	}
	m.clientExp = tmpl.NotAfter
	m.caPEM = caPEM
	return nil
}

// fresh reports whether cert is valid now and not within RotateBefore of expiry.
func (m *Manager) fresh(cert *x509.Certificate) bool {
	now := m.now()
	return now.After(cert.NotBefore) && cert.NotAfter.Sub(now) > m.RotateBefore
}

func (m *Manager) template(cn string, validity time.Duration) *x509.Certificate {
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	now := m.now()
	return &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"kube-compose"}},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.Add(validity),
	}
}

func (m *Manager) issue(tmpl, ca *x509.Certificate, caKey *ecdsa.PrivateKey) ([]byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	return encode(der, key)
}

func (m *Manager) getSecret(ctx context.Context, name string) (*corev1.Secret, error) {
	var s corev1.Secret
	err := m.Reader.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: name}, &s)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s/%s: %w", m.Namespace, name, err)
	}
	return &s, nil
}

func (m *Manager) writeSecret(ctx context.Context, name string, data map[string][]byte) error {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: m.Namespace,
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "kube-compose-build-controller"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	err := m.Client.Create(ctx, s)
	if apierrors.IsAlreadyExists(err) {
		err = m.Client.Update(ctx, s)
	}
	if err != nil {
		return fmt.Errorf("writing Secret %s/%s: %w", m.Namespace, name, err)
	}
	return nil
}

func (m *Manager) restartBuildKit(ctx context.Context) error {
	if len(m.BuildKitPodLabels) == 0 {
		return nil
	}
	logf.FromContext(ctx).Info("restarting buildkitd to load its new certificate")
	return client.IgnoreNotFound(m.Client.DeleteAllOf(ctx, &corev1.Pod{},
		client.InNamespace(m.Namespace), client.MatchingLabels(m.BuildKitPodLabels)))
}

func encode(der []byte, key *ecdsa.PrivateKey) ([]byte, []byte, error) {
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

func parsePair(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, nil, errors.New("invalid PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}
