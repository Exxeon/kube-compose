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
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/docker/cli/cli/config/configfile"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/recorder"

	buildv1alpha1 "github.com/Exxeon/kube-compose/api/v1alpha1"
	"github.com/Exxeon/kube-compose/internal/buildkit"
	"github.com/Exxeon/kube-compose/internal/buildsecrets"
	"github.com/Exxeon/kube-compose/internal/config"
	"github.com/Exxeon/kube-compose/internal/gitcontext"
	"github.com/Exxeon/kube-compose/internal/registry"
)

// Condition reasons.
const (
	ReasonBuilding             = "Building"
	ReasonBuildSucceeded       = "BuildSucceeded"
	ReasonBuildFailed          = "BuildFailed"
	ReasonBuildTimeout         = "BuildTimeout"
	ReasonBuildSecretMissing   = "BuildSecretMissing"
	ReasonInvalidContext       = "InvalidContext"
	ReasonGitHostNotAllowed    = "GitHostNotAllowed"
	ReasonRepositoryNotCreated = "RepositoryNotCreated"
	ReasonRegistryCredentials  = "RegistryCredentialsInvalid"
	ReasonWaitingForCapacity   = "WaitingForCapacity"
	ReasonWaitingForBuildKit   = "WaitingForBuildKit"
	ReasonSpecChanged          = "SpecChanged"
)

// TLSProvider supplies the client TLS configuration for buildkitd.
type TLSProvider interface {
	ClientTLS(serverName string) (*tls.Config, error)
}

// BuildReconciler builds images for Build resources.
type BuildReconciler struct {
	client.Client
	// APIReader reads Secrets without caching them.
	APIReader client.Reader
	Recorder  recorder.EventRecorder

	Config *config.Config
	// Namespace is the controller's namespace (push and platform Secrets,
	// buildkitd).
	Namespace string

	Builder buildkit.Builder
	TLS     TLSProvider
	Secrets *buildsecrets.Resolver

	// Now is for tests.
	Now func() time.Time

	slots    namespaceSlots
	failures sync.Map // types.NamespacedName -> int
}

// +kubebuilder:rbac:groups=build.kube-compose.dev,resources=builds,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=build.kube-compose.dev,resources=builds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

// Reconcile builds a Build's image when its inputs changed since the last
// successful build.
func (r *BuildReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var b buildv1alpha1.Build
	if err := r.Get(ctx, req.NamespacedName, &b); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !b.DeletionTimestamp.IsZero() {
		// Images are never deleted: other environments may run the same
		// digest (design 6.4).
		return ctrl.Result{}, nil
	}

	key := BuildKey(&b.Spec, &r.Config.Registry)
	if b.Status.BuildKey == key && b.Status.Phase == buildv1alpha1.BuildSucceeded {
		// Only metadata changed, e.g. a label. Nothing to build.
		if b.Status.ObservedGeneration != b.Generation {
			orig := b.DeepCopy()
			b.Status.ObservedGeneration = b.Generation
			return ctrl.Result{}, r.Status().Patch(ctx, &b, client.MergeFrom(orig))
		}
		return ctrl.Result{}, nil
	}

	gitCtx, err := gitcontext.Parse(b.Spec.Context, r.Config.Git.AllowedHosts)
	if err != nil {
		reason := ReasonInvalidContext
		var hostErr *gitcontext.HostNotAllowedError
		if errors.As(err, &hostErr) {
			reason = ReasonGitHostNotAllowed
		}
		// Retrying won't help until the spec changes.
		return ctrl.Result{}, r.fail(ctx, &b, reason, err.Error())
	}

	release, ok := r.slots.acquire(b.Namespace, r.Config.Builds.MaxConcurrentPerNamespace)
	if !ok {
		return ctrl.Result{RequeueAfter: 15 * time.Second},
			r.pending(ctx, &b, ReasonWaitingForCapacity,
				fmt.Sprintf("namespace %s already runs %d builds", b.Namespace, r.Config.Builds.MaxConcurrentPerNamespace))
	}
	defer release()

	secrets, err := r.Secrets.Resolve(ctx, &b, gitCtx.Host)
	if err != nil {
		var missing *buildsecrets.MissingError
		if errors.As(err, &missing) {
			return r.retryAfterFailure(ctx, &b, ReasonBuildSecretMissing, err.Error())
		}
		return ctrl.Result{}, err
	}

	auth, err := r.pushCredentials(ctx)
	if err != nil {
		return r.retryAfterFailure(ctx, &b, ReasonRegistryCredentials, err.Error())
	}

	replica := buildkit.Replica(b.Namespace, b.Name, r.Config.BuildKit.Replicas)
	host := buildkit.PodHost(r.Config.BuildKit.Service, r.Config.BuildKit.Service, r.Namespace, replica)
	tlsCfg, err := r.TLS.ClientTLS(host)
	if err != nil {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, r.pending(ctx, &b, ReasonWaitingForBuildKit, err.Error())
	}

	repo := registry.Repository(r.Config.Registry.Host, r.Config.Registry.RepositoryPrefix, b.Namespace, b.Name)
	generation := b.Generation
	if err := r.running(ctx, &b); err != nil {
		return ctrl.Result{}, err
	}

	buildCtx, cancel := context.WithTimeout(ctx, r.Config.Builds.Timeout.Duration)
	defer cancel()
	log.Info("building", "context", gitCtx.String(), "image", repo, "buildkitd", host)
	res, err := r.Builder.Build(buildCtx, buildkit.Request{
		Address:      fmt.Sprintf("tcp://%s:%d", host, r.Config.BuildKit.Port),
		TLS:          tlsCfg,
		Context:      gitCtx.String(),
		Dockerfile:   b.Spec.Dockerfile,
		Target:       b.Spec.Target,
		Args:         b.Spec.Args,
		Labels:       b.Spec.Labels,
		Platforms:    b.Spec.Platforms,
		NoCache:      b.Spec.NoCache,
		Pull:         b.Spec.Pull,
		Secrets:      secrets,
		Image:        repo + ":" + gitCtx.Commit,
		CacheRef:     repo + ":cache",
		RegistryAuth: auth,
		Insecure:     r.Config.Registry.Insecure,
		Progress:     func(line string) { log.V(1).Info(line) },
	})
	if err != nil {
		reason := ReasonBuildFailed
		switch {
		case registry.IsRepositoryMissing(err):
			reason = ReasonRepositoryNotCreated
			err = fmt.Errorf("%w (the registry must create repositories on push; see design section 7)", err)
		case errors.Is(buildCtx.Err(), context.DeadlineExceeded):
			reason = ReasonBuildTimeout
		case ctx.Err() != nil:
			// The controller is shutting down; the next leader retries.
			return ctrl.Result{}, ctx.Err()
		}
		return r.retryAfterFailure(ctx, &b, reason, err.Error())
	}

	r.failures.Delete(req.NamespacedName)
	return ctrl.Result{}, r.succeed(ctx, &b, key, generation, repo+"@"+res.Digest, res.Digest)
}

// BuildKey hashes everything that determines the built image.
func BuildKey(spec *buildv1alpha1.BuildSpec, reg *config.Registry) string {
	b, _ := json.Marshal(struct {
		Spec             *buildv1alpha1.BuildSpec
		Host, Prefix     string
		RegistryInsecure bool
	}{spec, reg.Host, reg.RepositoryPrefix, reg.Insecure})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (r *BuildReconciler) pushCredentials(ctx context.Context) (*configfile.ConfigFile, error) {
	var s corev1.Secret
	name := r.Config.Registry.Push.SecretName
	if err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: name}, &s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("push Secret %s/%s not found", r.Namespace, name)
		}
		return nil, err
	}
	data, ok := s.Data[r.Config.Registry.Push.SecretKey]
	if !ok {
		return nil, fmt.Errorf("push Secret %s/%s has no key %q", r.Namespace, name, r.Config.Registry.Push.SecretKey)
	}
	return registry.DockerConfig(data, r.Config.Registry.Host)
}

func (r *BuildReconciler) now() metav1.Time {
	if r.Now != nil {
		return metav1.NewTime(r.Now())
	}
	return metav1.Now()
}

func (r *BuildReconciler) pending(ctx context.Context, b *buildv1alpha1.Build, reason, msg string) error {
	if b.Status.Phase == buildv1alpha1.BuildPending && conditionReason(b, buildv1alpha1.ConditionSucceeded) == reason {
		return nil
	}
	orig := b.DeepCopy()
	b.Status.Phase = buildv1alpha1.BuildPending
	r.setCondition(b, buildv1alpha1.ConditionSucceeded, metav1.ConditionUnknown, reason, msg)
	r.setReadyForPendingSpec(b)
	return r.Status().Patch(ctx, b, client.MergeFrom(orig))
}

func (r *BuildReconciler) running(ctx context.Context, b *buildv1alpha1.Build) error {
	orig := b.DeepCopy()
	now := r.now()
	b.Status.Phase = buildv1alpha1.BuildRunning
	b.Status.StartedAt = &now
	b.Status.CompletedAt = nil
	r.setCondition(b, buildv1alpha1.ConditionSucceeded, metav1.ConditionUnknown, ReasonBuilding, "building "+b.Spec.Context)
	r.setReadyForPendingSpec(b)
	r.Recorder.Eventf(b, nil, corev1.EventTypeNormal, ReasonBuilding, "Build", "Building %s", b.Spec.Context)
	return r.Status().Patch(ctx, b, client.MergeFrom(orig))
}

func (r *BuildReconciler) succeed(ctx context.Context, b *buildv1alpha1.Build, key string, generation int64, imageRef, digest string) error {
	orig := b.DeepCopy()
	now := r.now()
	b.Status.Phase = buildv1alpha1.BuildSucceeded
	b.Status.ObservedGeneration = generation
	b.Status.BuildKey = key
	b.Status.ImageRef = imageRef
	b.Status.Digest = digest
	b.Status.CompletedAt = &now
	r.setCondition(b, buildv1alpha1.ConditionSucceeded, metav1.ConditionTrue, ReasonBuildSucceeded, "pushed "+imageRef)
	r.setCondition(b, buildv1alpha1.ConditionReady, metav1.ConditionTrue, ReasonBuildSucceeded, "image built from the current spec")
	r.Recorder.Eventf(b, nil, corev1.EventTypeNormal, ReasonBuildSucceeded, "Build", "Pushed %s", imageRef)
	return r.Status().Patch(ctx, b, client.MergeFrom(orig))
}

// fail records a failed attempt. status.imageRef is left alone, so workloads
// keep running the last good image (design 6.2).
func (r *BuildReconciler) fail(ctx context.Context, b *buildv1alpha1.Build, reason, msg string) error {
	orig := b.DeepCopy()
	now := r.now()
	b.Status.Phase = buildv1alpha1.BuildFailed
	b.Status.ObservedGeneration = b.Generation
	b.Status.CompletedAt = &now
	r.setCondition(b, buildv1alpha1.ConditionSucceeded, metav1.ConditionFalse, reason, msg)
	r.setCondition(b, buildv1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg)
	r.Recorder.Eventf(b, nil, corev1.EventTypeWarning, reason, "Build", "%s", truncate(msg, 1000))
	return r.Status().Patch(ctx, b, client.MergeFrom(orig))
}

// retryAfterFailure records the failure and retries with exponential backoff
// between builds.backoff.initial and builds.backoff.max.
func (r *BuildReconciler) retryAfterFailure(ctx context.Context, b *buildv1alpha1.Build, reason, msg string) (ctrl.Result, error) {
	nn := types.NamespacedName{Namespace: b.Namespace, Name: b.Name}
	n := 0
	if v, ok := r.failures.Load(nn); ok {
		n = v.(int)
	}
	r.failures.Store(nn, n+1)
	delay := r.Config.Builds.Backoff.Initial.Duration << min(n, 16)
	delay = min(delay, r.Config.Builds.Backoff.Max.Duration)
	if err := r.fail(ctx, b, reason, msg); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: delay}, nil
}

// setReadyForPendingSpec marks Ready False while the current spec has no image
// yet. A previous image stays in status.imageRef.
func (r *BuildReconciler) setReadyForPendingSpec(b *buildv1alpha1.Build) {
	msg := "no image built yet"
	if b.Status.ImageRef != "" {
		msg = "the spec changed since " + b.Status.ImageRef + " was built"
	}
	r.setCondition(b, buildv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonSpecChanged, msg)
}

func (r *BuildReconciler) setCondition(b *buildv1alpha1.Build, t string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&b.Status.Conditions, metav1.Condition{
		Type:               t,
		Status:             s,
		Reason:             reason,
		Message:            truncate(msg, 32000),
		ObservedGeneration: b.Generation,
		LastTransitionTime: r.now(),
	})
}

func conditionReason(b *buildv1alpha1.Build, t string) string {
	if c := meta.FindStatusCondition(b.Status.Conditions, t); c != nil {
		return c.Reason
	}
	return ""
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// SetupWithManager sets up the controller with the Manager.
func (r *BuildReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&buildv1alpha1.Build{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		WithOptions(ctrlcontroller.Options{MaxConcurrentReconciles: r.Config.Builds.MaxConcurrent}).
		Named("build").
		Complete(r)
}

// namespaceSlots limits concurrent builds per namespace (design 8.3).
type namespaceSlots struct {
	mu      sync.Mutex
	running map[string]int
}

func (s *namespaceSlots) acquire(namespace string, limit int) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = map[string]int{}
	}
	if s.running[namespace] >= limit {
		return nil, false
	}
	s.running[namespace]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.running[namespace]--
	}, true
}
