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

package config_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/Exxeon/kube-compose/internal/config"
)

// The shape the chart renders in templates/controller.yaml.
const chartConfig = `
builds:
  maxConcurrent: 4
  maxConcurrentPerNamespace: 1
  timeout: 45m
  backoff: { initial: 10s, max: 5m }
  sourceDateEpoch: none
  platformSecret: { name: platform-build }
git:
  allowedHosts: [github.com]
registry:
  host: 123456789012.dkr.ecr.eu-west-1.amazonaws.com
  repositoryPrefix: kube-compose
  insecure: false
  push: { secretName: push, secretKey: .dockerconfigjson }
buildkit:
  service: kc-kube-compose-buildkitd
  port: 1234
  replicas: 2
  tls:
    secretName: kc-kube-compose-buildkitd-tls
    validity: 8760h
    rotateBefore: 720h
`

var _ = Describe("Parse", func() {
	It("reads the chart's configuration", func() {
		c, err := config.Parse([]byte(chartConfig))
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Builds.Timeout.Duration).To(Equal(45 * time.Minute))
		Expect(c.Builds.Backoff.Initial.Duration).To(Equal(10 * time.Second))
		Expect(c.Builds.PlatformSecret.Name).To(Equal("platform-build"))
		Expect(c.BuildKit.Replicas).To(Equal(2))
		Expect(c.BuildKit.TLS.RotateBefore.Duration).To(Equal(720 * time.Hour))
	})

	It("reports every missing required setting", func() {
		_, err := config.Parse([]byte(`builds: {}`))
		Expect(err).To(MatchError(And(
			ContainSubstring("registry.host is required"),
			ContainSubstring("registry.push.secretName is required"),
			ContainSubstring("buildkit.service is required"),
		)))
	})

	It("rejects unknown fields", func() {
		_, err := config.Parse([]byte(chartConfig + "\nregistri: {}\n"))
		Expect(err).To(MatchError(ContainSubstring("registri")))
	})

	It("rejects a bad duration", func() {
		_, err := config.Parse([]byte(`builds: { timeout: forever }`))
		Expect(err).To(HaveOccurred())
	})
})
