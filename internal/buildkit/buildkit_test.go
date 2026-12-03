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

package buildkit_test

import (
	"github.com/docker/cli/cli/config/configfile"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/Exxeon/kube-compose/internal/buildkit"
)

var _ = Describe("SolveOpt", func() {
	req := buildkit.Request{
		Context:      "https://github.com/acme/shop.git#3f9c2e1d8b7a6c5d4e3f2a1b0c9d8e7f6a5b4c3d:web",
		Dockerfile:   "Dockerfile",
		Target:       "runtime",
		Args:         map[string]string{"B": "2", "A": "1"},
		Labels:       map[string]string{"team": "a"},
		Platforms:    []string{"linux/amd64", "linux/arm64"},
		NoCache:      true,
		Pull:         true,
		Secrets:      map[string][]byte{"npm": []byte("x")},
		Image:        "r.example.com/kc/team-a/shop-web:3f9c",
		CacheRef:     "r.example.com/kc/team-a/shop-web:cache",
		RegistryAuth: &configfile.ConfigFile{},
	}

	It("uses the Dockerfile frontend with the git URL as context", func() {
		opt := buildkit.SolveOpt(req)
		Expect(opt.Frontend).To(Equal("dockerfile.v0"))
		Expect(opt.FrontendAttrs).To(Equal(map[string]string{
			"context":            req.Context,
			"filename":           "Dockerfile",
			"target":             "runtime",
			"build-arg:A":        "1",
			"build-arg:B":        "2",
			"label:team":         "a",
			"platform":           "linux/amd64,linux/arm64",
			"no-cache":           "",
			"image-resolve-mode": "pull",
		}))
	})

	It("pushes the image and uses a registry cache", func() {
		opt := buildkit.SolveOpt(req)
		Expect(opt.Exports).To(HaveLen(1))
		Expect(opt.Exports[0].Attrs).To(HaveKeyWithValue("name", req.Image))
		Expect(opt.Exports[0].Attrs).To(HaveKeyWithValue("push", "true"))
		Expect(opt.CacheImports[0].Attrs).To(HaveKeyWithValue("ref", req.CacheRef))
		Expect(opt.CacheExports[0].Attrs).To(HaveKeyWithValue("mode", "max"))
		Expect(opt.Session).To(HaveLen(2))
	})
})

var _ = Describe("Replica", func() {
	It("is stable and within range", func() {
		r := buildkit.Replica("team-a", "shop-web", 3)
		Expect(r).To(BeNumerically(">=", 0))
		Expect(r).To(BeNumerically("<", 3))
		Expect(buildkit.Replica("team-a", "shop-web", 3)).To(Equal(r))
	})

	It("spreads builds across replicas", func() {
		seen := map[int]bool{}
		for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
			seen[buildkit.Replica("team-a", name, 3)] = true
		}
		Expect(len(seen)).To(BeNumerically(">", 1))
	})

	It("always picks 0 with one replica", func() {
		Expect(buildkit.Replica("team-a", "shop-web", 1)).To(Equal(0))
	})
})

var _ = Describe("PodHost", func() {
	It("addresses a StatefulSet pod through the headless Service", func() {
		Expect(buildkit.PodHost("kc-buildkitd", "kc-buildkitd", "kube-compose-system", 1)).
			To(Equal("kc-buildkitd-1.kc-buildkitd.kube-compose-system.svc"))
	})
})
