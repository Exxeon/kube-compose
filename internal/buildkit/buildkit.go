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

// Package buildkit runs builds on the shared buildkitd (design sections 6.2
// and 8.1).
package buildkit

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"

	"github.com/docker/cli/cli/config/configfile"
	bkclient "github.com/moby/buildkit/client"
	"github.com/moby/buildkit/exporter/containerimage/exptypes"
	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/session/auth/authprovider"
	"github.com/moby/buildkit/session/secrets/secretsprovider"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const (
	attrRegistryInsecure = "registry.insecure"
	attrTrue             = "true"
)

// Request is one build.
type Request struct {
	// Address is buildkitd's gRPC address, e.g. tcp://host:1234.
	Address string
	// TLS authenticates the controller to buildkitd and verifies its server
	// certificate.
	TLS *tls.Config

	// Context is the git context in Compose syntax (URL#commit[:subdir]).
	Context    string
	Dockerfile string
	Target     string
	Args       map[string]string
	Labels     map[string]string
	Platforms  []string
	NoCache    bool
	Pull       bool

	// Secrets are build secrets and git credentials, keyed by secret id.
	Secrets map[string][]byte

	// Image is the repository and tag to push; CacheRef the registry cache
	// reference.
	Image    string
	CacheRef string
	// RegistryAuth holds the push credentials.
	RegistryAuth *configfile.ConfigFile
	Insecure     bool

	// Progress receives build log lines. Optional.
	Progress func(line string)
}

// Result is a successful build.
type Result struct {
	// Digest is the pushed manifest (or index) digest.
	Digest string
}

// Builder runs builds. The controller depends on this interface so tests can
// replace BuildKit.
type Builder interface {
	Build(ctx context.Context, req Request) (Result, error)
}

// Client builds with a remote buildkitd.
type Client struct{}

var _ Builder = Client{}

// Build implements Builder.
func (Client) Build(ctx context.Context, req Request) (Result, error) {
	c, err := bkclient.New(ctx, req.Address,
		bkclient.WithGRPCDialOption(grpc.WithTransportCredentials(credentials.NewTLS(req.TLS))),
		// BuildKit defaults the :authority to host:port, which gRPC rejects when
		// it differs from the TLS server name.
		bkclient.WithGRPCDialOption(grpc.WithAuthority(req.TLS.ServerName)))
	if err != nil {
		return Result{}, fmt.Errorf("connecting to buildkitd at %s: %w", req.Address, err)
	}
	defer func() { _ = c.Close() }()

	statusCh := make(chan *bkclient.SolveStatus)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for st := range statusCh {
			if req.Progress == nil {
				continue
			}
			for _, l := range st.Logs {
				for line := range strings.SplitSeq(strings.TrimRight(string(l.Data), "\n"), "\n") {
					req.Progress(line)
				}
			}
			for _, v := range st.Vertexes {
				if v.Error != "" {
					req.Progress(fmt.Sprintf("%s: %s", v.Name, v.Error))
				}
			}
		}
	}()

	resp, err := c.Solve(ctx, nil, SolveOpt(req), statusCh)
	<-done
	if err != nil {
		return Result{}, err
	}
	digest := resp.ExporterResponse[exptypes.ExporterImageDigestKey]
	if digest == "" {
		return Result{}, errors.New("buildkitd returned no image digest")
	}
	return Result{Digest: digest}, nil
}

// SolveOpt builds the BuildKit solve options for req. Exported for tests.
func SolveOpt(req Request) bkclient.SolveOpt {
	attrs := map[string]string{
		// A git URL as context makes the Dockerfile frontend fetch the source
		// itself: the controller never clones anything.
		"context":  req.Context,
		"filename": req.Dockerfile,
	}
	if req.Target != "" {
		attrs["target"] = req.Target
	}
	for _, k := range slices.Sorted(maps.Keys(req.Args)) {
		attrs["build-arg:"+k] = req.Args[k]
	}
	for _, k := range slices.Sorted(maps.Keys(req.Labels)) {
		attrs["label:"+k] = req.Labels[k]
	}
	if len(req.Platforms) > 0 {
		attrs["platform"] = strings.Join(req.Platforms, ",")
	}
	if req.NoCache {
		attrs["no-cache"] = ""
	}
	if req.Pull {
		attrs["image-resolve-mode"] = "pull"
	}

	insecure := fmt.Sprint(req.Insecure)
	opt := bkclient.SolveOpt{
		Frontend:      "dockerfile.v0",
		FrontendAttrs: attrs,
		Exports: []bkclient.ExportEntry{{
			Type: bkclient.ExporterImage,
			Attrs: map[string]string{
				"name":               req.Image,
				"push":               attrTrue,
				attrRegistryInsecure: insecure,
				"oci-mediatypes":     attrTrue,
			},
		}},
		Session: []session.Attachable{
			secretsprovider.FromMap(req.Secrets),
			authprovider.NewDockerAuthProvider(authprovider.DockerAuthProviderConfig{
				AuthConfigProvider: authprovider.LoadAuthConfig(req.RegistryAuth),
			}),
		},
	}
	if req.CacheRef != "" {
		opt.CacheImports = []bkclient.CacheOptionsEntry{{
			Type:  "registry",
			Attrs: map[string]string{"ref": req.CacheRef, attrRegistryInsecure: insecure},
		}}
		opt.CacheExports = []bkclient.CacheOptionsEntry{{
			Type:  "registry",
			Attrs: map[string]string{"ref": req.CacheRef, "mode": "max", "image-manifest": attrTrue, "oci-mediatypes": attrTrue, attrRegistryInsecure: insecure},
		}}
	}
	return opt
}

// Replica picks the buildkitd replica for a build, so repeated builds of the
// same Build land on the same cache (design section 8.1).
func Replica(namespace, name string, replicas int) int {
	if replicas <= 1 {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(namespace + "/" + name))
	return int(h.Sum32() % uint32(replicas))
}

// PodHost returns the DNS name of a StatefulSet pod behind a headless Service.
func PodHost(statefulSet, service, namespace string, replica int) string {
	return fmt.Sprintf("%s-%d.%s.%s.svc", statefulSet, replica, service, namespace)
}
