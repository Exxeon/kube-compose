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

// Package buildsecrets resolves build secrets and git credentials: first from
// the app's Secret in the Build's namespace, then from the platform build
// Secret in the controller's namespace (design section 4.6).
package buildsecrets

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	buildv1alpha1 "github.com/Exxeon/kube-compose/api/v1alpha1"
)

// GitAuthTokenKey is BuildKit's secret id for git HTTP credentials. A
// host-specific GIT_AUTH_TOKEN.<host> takes precedence.
const GitAuthTokenKey = "GIT_AUTH_TOKEN"

// Resolver looks up secret values. It reads Secrets by name only (get), never
// lists or watches them.
type Resolver struct {
	// Reader should be an uncached reader (the manager's API reader), so the
	// controller never caches tenant Secrets.
	Reader client.Reader
	// PlatformNamespace and PlatformSecret locate the fallback Secret. An empty
	// PlatformSecret disables the fallback.
	PlatformNamespace string
	PlatformSecret    string
}

// MissingError lists build secret ids found in neither Secret.
type MissingError struct {
	IDs []string
}

func (e *MissingError) Error() string {
	return fmt.Sprintf("build secrets not found in the app Secret or the platform build Secret: %s", strings.Join(e.IDs, ", "))
}

// Resolve returns the values for build, keyed by secret id, plus any git
// credentials for gitHost.
func (r *Resolver) Resolve(ctx context.Context, build *buildv1alpha1.Build, gitHost string) (map[string][]byte, error) {
	app, err := r.get(ctx, build.Namespace, build.Spec.SecretName)
	if err != nil {
		return nil, err
	}
	platform, err := r.get(ctx, r.PlatformNamespace, r.PlatformSecret)
	if err != nil {
		return nil, err
	}
	lookup := func(key string) ([]byte, bool) {
		if v, ok := app[key]; ok {
			return v, true
		}
		v, ok := platform[key]
		return v, ok
	}

	out := map[string][]byte{}
	var missing []string
	for _, s := range build.Spec.Secrets {
		v, ok := lookup(s.Key)
		if !ok {
			missing = append(missing, s.ID)
			continue
		}
		out[s.ID] = v
	}
	if len(missing) > 0 {
		return nil, &MissingError{IDs: missing}
	}

	// Git credentials are optional: public repositories need none.
	for _, key := range []string{GitAuthTokenKey + "." + gitHost, GitAuthTokenKey} {
		if v, ok := lookup(key); ok {
			out[key] = v
		}
	}
	return out, nil
}

// get returns the data of a Secret, or nil if name is empty or the Secret
// doesn't exist.
func (r *Resolver) get(ctx context.Context, namespace, name string) (map[string][]byte, error) {
	if name == "" {
		return nil, nil
	}
	var s corev1.Secret
	if err := r.Reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading Secret %s/%s: %w", namespace, name, err)
	}
	return s.Data, nil
}
