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

// Package config loads the build controller's configuration, rendered by the
// Helm chart into a ConfigMap (charts/kube-compose/templates/controller.yaml).
package config

import (
	"errors"
	"fmt"
	"os"
	"time"

	"sigs.k8s.io/yaml"
)

// Config is the controller configuration file.
type Config struct {
	Builds   Builds   `json:"builds"`
	Git      Git      `json:"git"`
	Registry Registry `json:"registry"`
	BuildKit BuildKit `json:"buildkit"`
}

// Builds limits and tunes build execution.
type Builds struct {
	MaxConcurrent             int            `json:"maxConcurrent"`
	MaxConcurrentPerNamespace int            `json:"maxConcurrentPerNamespace"`
	Timeout                   Duration       `json:"timeout"`
	Backoff                   Backoff        `json:"backoff"`
	SourceDateEpoch           string         `json:"sourceDateEpoch"`
	PlatformSecret            PlatformSecret `json:"platformSecret"`
}

// Backoff bounds the retry delay after a failed build.
type Backoff struct {
	Initial Duration `json:"initial"`
	Max     Duration `json:"max"`
}

// PlatformSecret names the fallback Secret for build secrets.
type PlatformSecret struct {
	Name string `json:"name"`
}

// Git restricts where build contexts may come from.
type Git struct {
	AllowedHosts []string `json:"allowedHosts"`
}

// Registry is where built images are pushed.
type Registry struct {
	Host             string `json:"host"`
	RepositoryPrefix string `json:"repositoryPrefix"`
	Insecure         bool   `json:"insecure"`
	Push             Push   `json:"push"`
}

// Push names the dockerconfigjson Secret with push credentials.
type Push struct {
	SecretName string `json:"secretName"`
	SecretKey  string `json:"secretKey"`
}

// BuildKit is how to reach the shared buildkitd StatefulSet.
type BuildKit struct {
	Service  string `json:"service"`
	Port     int    `json:"port"`
	Replicas int    `json:"replicas"`
	TLS      TLS    `json:"tls"`
}

// TLS configures the certificates the controller manages for buildkitd.
type TLS struct {
	SecretName   string   `json:"secretName"`
	Validity     Duration `json:"validity"`
	RotateBefore Duration `json:"rotateBefore"`
}

// Duration is a time.Duration that unmarshals from strings such as "30m".
type Duration struct{ time.Duration }

// UnmarshalJSON parses a Go duration string.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := yaml.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string such as \"30m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// MarshalJSON writes the duration as a string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return fmt.Appendf(nil, "%q", d.String()), nil
}

// Load reads and validates the configuration file at path.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse decodes and validates configuration, filling in defaults.
func Parse(b []byte) (*Config, error) {
	c := Default()
	if err := yaml.UnmarshalStrict(b, c); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	return c, c.Validate()
}

// Default returns the configuration defaults, matching the chart's values.yaml.
func Default() *Config {
	return &Config{
		Builds: Builds{
			MaxConcurrent:             8,
			MaxConcurrentPerNamespace: 2,
			Timeout:                   Duration{30 * time.Minute},
			Backoff:                   Backoff{Initial: Duration{30 * time.Second}, Max: Duration{10 * time.Minute}},
			SourceDateEpoch:           "commit",
		},
		Registry: Registry{RepositoryPrefix: "kube-compose", Push: Push{SecretKey: ".dockerconfigjson"}},
		BuildKit: BuildKit{
			Port:     1234,
			Replicas: 1,
			TLS:      TLS{Validity: Duration{365 * 24 * time.Hour}, RotateBefore: Duration{30 * 24 * time.Hour}},
		},
	}
}

// Validate reports every missing or invalid setting at once.
func (c *Config) Validate() error {
	var errs []error
	if c.Registry.Host == "" {
		errs = append(errs, errors.New("registry.host is required"))
	}
	if c.Registry.Push.SecretName == "" {
		errs = append(errs, errors.New("registry.push.secretName is required"))
	}
	if c.BuildKit.Service == "" {
		errs = append(errs, errors.New("buildkit.service is required"))
	}
	if c.BuildKit.TLS.SecretName == "" {
		errs = append(errs, errors.New("buildkit.tls.secretName is required"))
	}
	if c.BuildKit.Replicas < 1 {
		errs = append(errs, errors.New("buildkit.replicas must be at least 1"))
	}
	if c.Builds.MaxConcurrent < 1 || c.Builds.MaxConcurrentPerNamespace < 1 {
		errs = append(errs, errors.New("builds.maxConcurrent and builds.maxConcurrentPerNamespace must be at least 1"))
	}
	if c.BuildKit.TLS.RotateBefore.Duration >= c.BuildKit.TLS.Validity.Duration {
		errs = append(errs, errors.New("buildkit.tls.rotateBefore must be shorter than buildkit.tls.validity"))
	}
	switch c.Builds.SourceDateEpoch {
	case "commit", "none":
	default:
		errs = append(errs, fmt.Errorf("builds.sourceDateEpoch must be commit or none, got %q", c.Builds.SourceDateEpoch))
	}
	return errors.Join(errs...)
}
