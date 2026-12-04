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

package controller

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	buildv1alpha1 "github.com/Exxeon/kube-compose/api/v1alpha1"
	"github.com/Exxeon/kube-compose/internal/buildkit"
	"github.com/Exxeon/kube-compose/internal/buildsecrets"
	"github.com/Exxeon/kube-compose/internal/config"
)

const (
	controllerNS = "kube-compose-system"
	commit       = "3f9c2e1d8b7a6c5d4e3f2a1b0c9d8e7f6a5b4c3d"
)

// fakeBuilder records requests and returns canned results.
type fakeBuilder struct {
	mu       sync.Mutex
	requests []buildkit.Request
	digest   string
	err      error
}

func (f *fakeBuilder) Build(_ context.Context, req buildkit.Request) (buildkit.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	if f.err != nil {
		return buildkit.Result{}, f.err
	}
	return buildkit.Result{Digest: f.digest}, nil
}

func (f *fakeBuilder) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeBuilder) last() buildkit.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1]
}

type fakeTLS struct{ err error }

func (f fakeTLS) ClientTLS(serverName string) (*tls.Config, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}, nil
}

type nopRecorder struct{}

func (nopRecorder) Eventf(runtime.Object, runtime.Object, string, string, string, string, ...any) {}
func (nopRecorder) AnnotatedEventf(runtime.Object, runtime.Object, map[string]string, string, string, string, string, ...any) {
}

var _ = Describe("Build controller", func() {
	var (
		ns         string
		builder    *fakeBuilder
		reconciler *BuildReconciler
		cfg        *config.Config
	)

	newBuild := func(name string, mutate ...func(*buildv1alpha1.Build)) *buildv1alpha1.Build {
		b := &buildv1alpha1.Build{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: buildv1alpha1.BuildSpec{
				Context:    "https://github.com/acme/shop.git#" + commit + ":services/web",
				SecretName: "shop",
				Args:       map[string]string{"NODE_ENV": "production"},
			},
		}
		for _, m := range mutate {
			m(b)
		}
		Expect(k8sClient.Create(ctx, b)).To(Succeed())
		return b
	}

	reconcileBuild := func(b *buildv1alpha1.Build) (ctrl.Result, *buildv1alpha1.Build) {
		res, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: b.Namespace, Name: b.Name}})
		Expect(err).NotTo(HaveOccurred())
		var got buildv1alpha1.Build
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: b.Namespace, Name: b.Name}, &got)).To(Succeed())
		return res, &got
	}

	condition := func(b *buildv1alpha1.Build, t string) *metav1.Condition {
		return meta.FindStatusCondition(b.Status.Conditions, t)
	}

	BeforeEach(func() {
		ns = fmt.Sprintf("team-%d", time.Now().UnixNano())
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())

		cfg = config.Default()
		cfg.Registry.Host = "registry.example.com"
		cfg.Registry.Push.SecretName = "push"
		cfg.BuildKit.Service = "kc-buildkitd"
		cfg.BuildKit.TLS.SecretName = "kc-buildkitd-tls"
		cfg.Git.AllowedHosts = []string{"github.com"}
		cfg.Builds.PlatformSecret.Name = "platform"

		builder = &fakeBuilder{digest: "sha256:abc"}
		reconciler = &BuildReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Recorder:  nopRecorder{},
			Config:    cfg,
			Namespace: controllerNS,
			Builder:   builder,
			TLS:       fakeTLS{},
			Secrets:   &buildsecrets.Resolver{Reader: k8sClient, PlatformNamespace: controllerNS, PlatformSecret: "platform"},
		}
	})

	It("builds, pushes and records the image by digest", func() {
		b := newBuild("shop-web")
		res, got := reconcileBuild(b)

		Expect(res.RequeueAfter).To(BeZero())
		Expect(got.Status.Phase).To(Equal(buildv1alpha1.BuildSucceeded))
		Expect(got.Status.ImageRef).To(Equal("registry.example.com/kube-compose/" + ns + "/shop-web@sha256:abc"))
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		Expect(condition(got, buildv1alpha1.ConditionReady).Status).To(Equal(metav1.ConditionTrue))

		req := builder.last()
		Expect(req.Context).To(Equal("https://github.com/acme/shop.git#" + commit + ":services/web"))
		Expect(req.Image).To(Equal("registry.example.com/kube-compose/" + ns + "/shop-web:" + commit))
		Expect(req.CacheRef).To(Equal("registry.example.com/kube-compose/" + ns + "/shop-web:cache"))
		Expect(req.Address).To(Equal("tcp://kc-buildkitd-0.kc-buildkitd." + controllerNS + ".svc:1234"))
		Expect(req.TLS.ServerName).To(Equal("kc-buildkitd-0.kc-buildkitd." + controllerNS + ".svc"))
		Expect(req.Args).To(HaveKeyWithValue("NODE_ENV", "production"))
		Expect(req.RegistryAuth.AuthConfigs).To(HaveKey("registry.example.com"))
	})

	It("doesn't rebuild when nothing changed", func() {
		b := newBuild("shop-web")
		reconcileBuild(b)
		reconcileBuild(b)
		Expect(builder.calls()).To(Equal(1))
	})

	It("rebuilds when the spec changes", func() {
		b := newBuild("shop-web")
		_, got := reconcileBuild(b)
		got.Spec.Args["NODE_ENV"] = "staging"
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		reconcileBuild(got)
		Expect(builder.calls()).To(Equal(2))
	})

	It("passes build secrets from the app Secret, falling back to the platform Secret", func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns},
			Data:       map[string][]byte{"npm_token": []byte("app-npm")},
		})).To(Succeed())
		b := newBuild("shop-web", func(b *buildv1alpha1.Build) {
			b.Spec.Secrets = []buildv1alpha1.BuildSecret{{ID: "npm", Key: "npm_token"}, {ID: "pip", Key: "pip_token"}}
		})
		reconcileBuild(b)

		secrets := builder.last().Secrets
		Expect(secrets).To(HaveKeyWithValue("npm", []byte("app-npm")))
		Expect(secrets).To(HaveKeyWithValue("pip", []byte("platform-pip")))
		Expect(secrets).To(HaveKeyWithValue("GIT_AUTH_TOKEN.github.com", []byte("platform-git")))
	})

	It("fails with BuildSecretMissing and retries later", func() {
		b := newBuild("shop-web", func(b *buildv1alpha1.Build) {
			b.Spec.Secrets = []buildv1alpha1.BuildSecret{{ID: "nope", Key: "nope"}}
		})
		res, got := reconcileBuild(b)

		Expect(builder.calls()).To(BeZero())
		Expect(res.RequeueAfter).To(Equal(cfg.Builds.Backoff.Initial.Duration))
		Expect(got.Status.Phase).To(Equal(buildv1alpha1.BuildFailed))
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Reason).To(Equal(ReasonBuildSecretMissing))

		res, _ = reconcileBuild(b)
		Expect(res.RequeueAfter).To(Equal(2 * cfg.Builds.Backoff.Initial.Duration))
	})

	It("rejects a git host that isn't allowed, without retrying", func() {
		b := newBuild("shop-web", func(b *buildv1alpha1.Build) {
			b.Spec.Context = "https://gitlab.example.com/acme/shop.git#" + commit
		})
		res, got := reconcileBuild(b)

		Expect(builder.calls()).To(BeZero())
		Expect(res.RequeueAfter).To(BeZero())
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Reason).To(Equal(ReasonGitHostNotAllowed))
	})

	It("keeps the last good image when a rebuild fails", func() {
		b := newBuild("shop-web")
		_, got := reconcileBuild(b)
		good := got.Status.ImageRef

		builder.err = errors.New("RUN npm ci: exit code 1")
		got.Spec.Args["NODE_ENV"] = "staging"
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		res, got := reconcileBuild(got)

		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(got.Status.Phase).To(Equal(buildv1alpha1.BuildFailed))
		Expect(got.Status.ImageRef).To(Equal(good))
		Expect(condition(got, buildv1alpha1.ConditionReady).Status).To(Equal(metav1.ConditionFalse))
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Message).To(ContainSubstring("npm ci"))
	})

	It("reports RepositoryNotCreated when the registry doesn't create repositories on push", func() {
		builder.err = errors.New("failed to push: NAME_UNKNOWN: repository name not known to registry")
		_, got := reconcileBuild(newBuild("shop-web"))
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Reason).To(Equal(ReasonRepositoryNotCreated))
	})

	It("reports bad push credentials", func() {
		cfg.Registry.Push.SecretName = "missing"
		_, got := reconcileBuild(newBuild("shop-web"))
		Expect(builder.calls()).To(BeZero())
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Reason).To(Equal(ReasonRegistryCredentials))
	})

	It("waits while the buildkitd certificates aren't ready", func() {
		reconciler.TLS = fakeTLS{err: errors.New("not ready")}
		res, got := reconcileBuild(newBuild("shop-web"))
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(got.Status.Phase).To(Equal(buildv1alpha1.BuildPending))
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Reason).To(Equal(ReasonWaitingForBuildKit))
	})

	It("limits concurrent builds per namespace", func() {
		cfg.Builds.MaxConcurrentPerNamespace = 1
		release, ok := reconciler.slots.acquire(ns, 1)
		Expect(ok).To(BeTrue())
		defer release()

		res, got := reconcileBuild(newBuild("shop-web"))
		Expect(builder.calls()).To(BeZero())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(condition(got, buildv1alpha1.ConditionSucceeded).Reason).To(Equal(ReasonWaitingForCapacity))
	})
})

var _ = Describe("BuildKey", func() {
	reg := &config.Registry{Host: "r.example.com", RepositoryPrefix: "kc"}

	It("is stable and changes with the spec or registry", func() {
		spec := &buildv1alpha1.BuildSpec{Context: "https://github.com/a/b.git#" + commit}
		k := BuildKey(spec, reg)
		Expect(BuildKey(spec, reg)).To(Equal(k))
		Expect(BuildKey(&buildv1alpha1.BuildSpec{Context: spec.Context, Target: "x"}, reg)).NotTo(Equal(k))
		Expect(BuildKey(spec, &config.Registry{Host: "other.example.com", RepositoryPrefix: "kc"})).NotTo(Equal(k))
	})
})

// createFixtures creates what every test shares: the controller namespace with
// the push and platform Secrets. Called from BeforeSuite.
func createFixtures() {
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: controllerNS}})).To(Succeed())
	Expect(k8sClient.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "push", Namespace: controllerNS},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(
			`{"auths":{"registry.example.com":{"auth":"dXNlcjpwYXNz"}}}`)},
	})).To(Succeed())
	Expect(k8sClient.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "platform", Namespace: controllerNS},
		Data: map[string][]byte{
			"pip_token":                 []byte("platform-pip"),
			"GIT_AUTH_TOKEN.github.com": []byte("platform-git"),
		},
	})).To(Succeed())
}
