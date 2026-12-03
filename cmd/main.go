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

// Command manager runs the kube-compose build controller.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"go.uber.org/zap/zapcore"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	buildv1alpha1 "github.com/Exxeon/kube-compose/api/v1alpha1"
	"github.com/Exxeon/kube-compose/internal/buildkit"
	"github.com/Exxeon/kube-compose/internal/buildsecrets"
	"github.com/Exxeon/kube-compose/internal/certs"
	"github.com/Exxeon/kube-compose/internal/config"
	"github.com/Exxeon/kube-compose/internal/controller"
	"github.com/Exxeon/kube-compose/internal/registry"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(buildv1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		configPath    string
		logLevel      string
		metricsAddr   string
		probeAddr     string
		leaderElect   bool
		buildKitLabel string
	)
	flag.StringVar(&configPath, "config", "/etc/kube-compose/config.yaml", "Path to the controller configuration file.")
	flag.StringVar(&logLevel, "log-level", "info", "Log level: debug, info, warn or error.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address for the metrics endpoint; 0 disables it.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address for the health probe endpoint.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election, so only one replica runs builds.")
	flag.StringVar(&buildKitLabel, "buildkit-component-label", "buildkitd",
		"Value of app.kubernetes.io/component on buildkitd pods, restarted after certificate rotation.")
	flag.Parse()

	level, err := zapcore.ParseLevel(logLevel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid --log-level: %v\n", err)
		os.Exit(2)
	}
	ctrl.SetLogger(zap.New(zap.Level(level)))
	setupLog := ctrl.Log.WithName("setup")

	if err := run(configPath, metricsAddr, probeAddr, leaderElect, buildKitLabel); err != nil {
		setupLog.Error(err, "controller failed")
		os.Exit(1)
	}
}

func run(configPath, metricsAddr, probeAddr string, leaderElect bool, buildKitLabel string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("loading %s: %w", configPath, err)
	}
	namespace := os.Getenv("POD_NAMESPACE")
	if namespace == "" {
		return errors.New("POD_NAMESPACE must be set")
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "build-controller.kube-compose.dev",
		LeaderElectionNamespace: namespace,
		// Release the lease on shutdown so the next leader starts quickly.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	certManager := &certs.Manager{
		Client:            mgr.GetClient(),
		Reader:            mgr.GetAPIReader(),
		Namespace:         namespace,
		SecretName:        cfg.BuildKit.TLS.SecretName,
		ServiceName:       cfg.BuildKit.Service,
		BuildKitPodLabels: map[string]string{"app.kubernetes.io/component": buildKitLabel},
		Validity:          cfg.BuildKit.TLS.Validity.Duration,
		RotateBefore:      cfg.BuildKit.TLS.RotateBefore.Duration,
	}
	if err := mgr.Add(certManager); err != nil {
		return err
	}

	reconciler := &controller.BuildReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Recorder:  mgr.GetEventRecorder("kube-compose-build-controller"),
		Config:    cfg,
		Namespace: namespace,
		Builder:   buildkit.Client{},
		TLS:       certManager,
		Secrets: &buildsecrets.Resolver{
			Reader:            mgr.GetAPIReader(),
			PlatformNamespace: namespace,
			PlatformSecret:    cfg.Builds.PlatformSecret.Name,
		},
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up the Build controller: %w", err)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	// Not ready while the push Secret is missing or has no entry for the
	// registry (design 7.4).
	if err := mgr.AddReadyzCheck("push-secret", pushSecretCheck(mgr.GetAPIReader(), namespace, cfg)); err != nil {
		return err
	}

	ctrl.Log.WithName("setup").Info("starting", "registry", cfg.Registry.Host, "buildkitd", cfg.BuildKit.Service)
	return mgr.Start(ctrl.SetupSignalHandler())
}

func pushSecretCheck(reader client.Reader, namespace string, cfg *config.Config) healthz.Checker {
	return func(r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var s corev1.Secret
		key := types.NamespacedName{Namespace: namespace, Name: cfg.Registry.Push.SecretName}
		if err := reader.Get(ctx, key, &s); err != nil {
			return fmt.Errorf("push Secret %s: %w", key, err)
		}
		_, err := registry.DockerConfig(s.Data[cfg.Registry.Push.SecretKey], cfg.Registry.Host)
		return err
	}
}
