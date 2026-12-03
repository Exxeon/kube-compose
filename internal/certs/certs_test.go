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

package certs_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/Exxeon/kube-compose/internal/certs"
)

const ns = "kube-compose-system"

var _ = Describe("Manager", func() {
	var (
		ctx context.Context
		c   client.Client
		m   *certs.Manager
		now time.Time
	)

	secret := func(name string) *corev1.Secret {
		var s corev1.Secret
		Expect(c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &s)).To(Succeed())
		return &s
	}

	BeforeEach(func() {
		ctx = context.Background()
		c = fake.NewClientBuilder().WithObjects(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "kc-buildkitd-0", Namespace: ns,
				Labels: map[string]string{"app.kubernetes.io/component": "buildkitd"}},
		}).Build()
		now = time.Now()
		m = &certs.Manager{
			Client:            c,
			Reader:            c,
			Namespace:         ns,
			SecretName:        "kc-buildkitd-tls",
			ServiceName:       "kc-buildkitd",
			BuildKitPodLabels: map[string]string{"app.kubernetes.io/component": "buildkitd"},
			Validity:          365 * 24 * time.Hour,
			RotateBefore:      30 * 24 * time.Hour,
			Now:               func() time.Time { return now },
		}
	})

	It("isn't ready before the first Ensure", func() {
		_, err := m.ClientTLS("x")
		Expect(err).To(MatchError(certs.ErrNotReady))
	})

	It("creates a CA and a server certificate, keeping the CA key out of buildkitd's Secret", func() {
		Expect(m.Ensure(ctx)).To(Succeed())

		ca := secret("kc-buildkitd-tls-ca")
		Expect(ca.Data).To(HaveKey(certs.KeyCAKey))
		server := secret("kc-buildkitd-tls")
		Expect(server.Data).To(HaveKey(certs.KeyCert))
		Expect(server.Data).To(HaveKey(certs.KeyKey))
		Expect(server.Data).NotTo(HaveKey(certs.KeyCAKey))
		Expect(server.Data[certs.KeyCACert]).To(Equal(ca.Data[certs.KeyCACert]))
	})

	It("lets the controller and buildkitd complete a mutual-TLS handshake", func() {
		Expect(m.Ensure(ctx)).To(Succeed())
		server := secret("kc-buildkitd-tls")
		pair, err := tls.X509KeyPair(server.Data[certs.KeyCert], server.Data[certs.KeyKey])
		Expect(err).NotTo(HaveOccurred())
		pool := x509.NewCertPool()
		Expect(pool.AppendCertsFromPEM(server.Data[certs.KeyCACert])).To(BeTrue())

		host := "kc-buildkitd-0.kc-buildkitd." + ns + ".svc"
		clientCfg, err := m.ClientTLS(host)
		Expect(err).NotTo(HaveOccurred())

		// buildkitd requires and verifies client certificates when given a CA.
		serverCfg := &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool,
			ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- tls.Server(a, serverCfg).Handshake() }()
		Expect(tls.Client(b, clientCfg).Handshake()).To(Succeed())
		Expect(<-done).To(Succeed())
	})

	It("leaves valid certificates alone", func() {
		Expect(m.Ensure(ctx)).To(Succeed())
		before := secret("kc-buildkitd-tls").Data[certs.KeyCert]
		Expect(m.Ensure(ctx)).To(Succeed())
		Expect(secret("kc-buildkitd-tls").Data[certs.KeyCert]).To(Equal(before))
		var pods corev1.PodList
		Expect(c.List(ctx, &pods)).To(Succeed())
		Expect(pods.Items).To(HaveLen(1))
	})

	It("rotates the server certificate before it expires and restarts buildkitd", func() {
		Expect(m.Ensure(ctx)).To(Succeed())
		before := secret("kc-buildkitd-tls").Data[certs.KeyCert]

		now = now.Add(340 * 24 * time.Hour) // inside rotateBefore
		Expect(m.Ensure(ctx)).To(Succeed())

		Expect(secret("kc-buildkitd-tls").Data[certs.KeyCert]).NotTo(Equal(before))
		var pods corev1.PodList
		Expect(c.List(ctx, &pods)).To(Succeed())
		Expect(pods.Items).To(BeEmpty())
	})

	It("reissues the server certificate when the CA changes", func() {
		Expect(m.Ensure(ctx)).To(Succeed())
		Expect(c.Delete(ctx, secret("kc-buildkitd-tls-ca"))).To(Succeed())
		Expect(m.Ensure(ctx)).To(Succeed())
		Expect(secret("kc-buildkitd-tls").Data[certs.KeyCACert]).To(Equal(secret("kc-buildkitd-tls-ca").Data[certs.KeyCACert]))
	})
})
