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

package gitcontext_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/Exxeon/kube-compose/internal/gitcontext"
)

const sha = "3f9c2e1d8b7a6c5d4e3f2a1b0c9d8e7f6a5b4c3d"

var _ = Describe("Parse", func() {
	DescribeTable("valid contexts",
		func(raw string, want gitcontext.Context) {
			got, err := gitcontext.Parse(raw, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			Expect(got.String()).To(Equal(raw))
		},
		Entry("https, no subdir", "https://github.com/acme/shop.git#"+sha,
			gitcontext.Context{Remote: "https://github.com/acme/shop.git", Host: "github.com", Commit: sha}),
		Entry("https with subdir", "https://github.com/acme/shop.git#"+sha+":services/web",
			gitcontext.Context{Remote: "https://github.com/acme/shop.git", Host: "github.com", Commit: sha, Subdir: "services/web"}),
		Entry("ssh with user and port", "ssh://git@gitlab.example.com:2222/acme/shop.git#"+sha,
			gitcontext.Context{Remote: "ssh://git@gitlab.example.com:2222/acme/shop.git", Host: "gitlab.example.com", Commit: sha}),
	)

	DescribeTable("invalid contexts",
		func(raw, want string) {
			_, err := gitcontext.Parse(raw, nil)
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("no commit", "https://github.com/acme/shop.git", "no #<commit>"),
		Entry("branch", "https://github.com/acme/shop.git#main", "not a full 40-character commit SHA"),
		Entry("short SHA", "https://github.com/acme/shop.git#3f9c2e1", "not a full 40-character commit SHA"),
		Entry("local path", "./services/web#"+sha, "only https:// and ssh://"),
		Entry("http", "http://github.com/acme/shop.git#"+sha, "only https:// and ssh://"),
		Entry("escaping subdir", "https://github.com/acme/shop.git#"+sha+":../x", `must not contain ".."`),
	)

	It("enforces the allowed hosts", func() {
		_, err := gitcontext.Parse("https://evil.example.com/x.git#"+sha, []string{"github.com"})
		var hostErr *gitcontext.HostNotAllowedError
		Expect(err).To(BeAssignableToTypeOf(hostErr))
		Expect(err).To(MatchError(ContainSubstring(`"evil.example.com" is not allowed`)))

		_, err = gitcontext.Parse("https://github.com/x.git#"+sha, []string{"github.com"})
		Expect(err).NotTo(HaveOccurred())
	})
})
