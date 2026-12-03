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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BuildSecret makes one key of the build's Secret available to
// RUN --mount=type=secret,id=<id>.
type BuildSecret struct {
	// ID is the secret id the Dockerfile uses.
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`

	// Key is the key in spec.secretName, or in the platform build Secret when
	// spec.secretName doesn't have it.
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`
}

// BuildSpec describes one image build from a git commit.
type BuildSpec struct {
	// Context is the git build context in Compose syntax, pinned to a full
	// commit: URL#<40-char SHA>[:subdir].
	// +kubebuilder:validation:Pattern=`^(https|ssh)://[^#]+#[0-9a-f]{40}(:.+)?$`
	Context string `json:"context"`

	// SecretName is the Secret in the Build's namespace that holds build
	// secrets and GIT_AUTH_TOKEN. Missing keys fall back to the platform build
	// Secret.
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// Dockerfile is the Dockerfile path, relative to the context.
	// +kubebuilder:default=Dockerfile
	// +optional
	Dockerfile string `json:"dockerfile,omitempty"`

	// Target is the build stage to stop at.
	// +optional
	Target string `json:"target,omitempty"`

	// Args are build arguments.
	// +optional
	Args map[string]string `json:"args,omitempty"`

	// Labels are added to the image.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// Secrets are build secrets.
	// +optional
	// +listType=map
	// +listMapKey=id
	Secrets []BuildSecret `json:"secrets,omitempty"`

	// Platforms are the target platforms, e.g. linux/amd64. Empty means the
	// buildkitd node's platform.
	// +optional
	Platforms []string `json:"platforms,omitempty"`

	// NoCache disables the build cache.
	// +optional
	NoCache bool `json:"noCache,omitempty"`

	// Pull always pulls referenced base images.
	// +optional
	Pull bool `json:"pull,omitempty"`
}

// BuildPhase is a short summary of where the build is.
// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed
type BuildPhase string

const (
	BuildPending   BuildPhase = "Pending"
	BuildRunning   BuildPhase = "Running"
	BuildSucceeded BuildPhase = "Succeeded"
	BuildFailed    BuildPhase = "Failed"
)

// Condition types.
const (
	// ConditionReady is True when status.imageRef is an image built from the
	// current spec.
	ConditionReady = "Ready"
	// ConditionSucceeded reports the outcome of the latest build attempt.
	ConditionSucceeded = "Succeeded"
)

// BuildStatus is the observed state of a Build.
type BuildStatus struct {
	// Phase summarises the latest build attempt.
	// +optional
	Phase BuildPhase `json:"phase,omitempty"`

	// ObservedGeneration is the generation the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// BuildKey identifies the inputs of the build that produced imageRef: a
	// hash of the spec and the registry settings.
	// +optional
	BuildKey string `json:"buildKey,omitempty"`

	// ImageRef is the pushed image by digest. A failed build keeps the previous
	// value, so running workloads aren't disturbed.
	// +optional
	ImageRef string `json:"imageRef,omitempty"`

	// Digest is the manifest digest of imageRef.
	// +optional
	Digest string `json:"digest,omitempty"`

	// StartedAt is when the latest build attempt started.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// CompletedAt is when the latest build attempt finished.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// Conditions: Ready and Succeeded.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=kube-compose
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=`.status.imageRef`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Build builds one container image from a git commit with BuildKit and pushes
// it to the configured registry.
type Build struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec BuildSpec `json:"spec"`

	// +optional
	Status BuildStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// BuildList contains a list of Build.
type BuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Build `json:"items"`
}
