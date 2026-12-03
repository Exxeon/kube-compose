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

package registry_test

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/Exxeon/kube-compose/internal/registry"
)

var _ = Describe("Repository", func() {
	DescribeTable("names",
		func(host, prefix, want string) {
			Expect(registry.Repository(host, prefix, "team-a", "shop-web")).To(Equal(want))
		},
		Entry("ECR", "123456789012.dkr.ecr.eu-west-1.amazonaws.com", "kube-compose",
			"123456789012.dkr.ecr.eu-west-1.amazonaws.com/kube-compose/team-a/shop-web"),
		Entry("nested prefix, stray slashes", "ghcr.io/", "/exxeon/apps/", "ghcr.io/exxeon/apps/team-a/shop-web"),
		Entry("no prefix", "registry.local:5000", "", "registry.local:5000/team-a/shop-web"),
		Entry("lower-cases", "ghcr.io", "Exxeon", "ghcr.io/exxeon/team-a/shop-web"),
	)
})

var _ = Describe("DockerConfig", func() {
	It("accepts a config with an entry for the host", func() {
		cf, err := registry.DockerConfig([]byte(`{"auths":{"r.example.com":{"auth":"dXNlcjpwYXNz"}}}`), "r.example.com")
		Expect(err).NotTo(HaveOccurred())
		Expect(cf.AuthConfigs["r.example.com"].Username).To(Equal("user"))
	})

	It("rejects a config without an entry for the host", func() {
		_, err := registry.DockerConfig([]byte(`{"auths":{"other.example.com":{"auth":"dXNlcjpwYXNz"}}}`), "r.example.com")
		Expect(err).To(MatchError(ContainSubstring(`no entry for registry "r.example.com"`)))
	})

	It("rejects invalid JSON", func() {
		_, err := registry.DockerConfig([]byte(`{`), "r.example.com")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("IsRepositoryMissing", func() {
	DescribeTable("recognises registries' 'no such repository' errors",
		func(msg string, want bool) {
			Expect(registry.IsRepositoryMissing(errors.New(msg))).To(Equal(want))
		},
		Entry("distribution", "failed to push: NAME_UNKNOWN: repository name not known to registry", true),
		Entry("ECR", "RepositoryNotFoundException: The repository with name 'kube-compose/x' does not exist", true),
		Entry("other", "failed to push: unauthorized", false),
	)

	It("is false for nil", func() {
		Expect(registry.IsRepositoryMissing(nil)).To(BeFalse())
	})
})
