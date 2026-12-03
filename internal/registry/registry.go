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

// Package registry names images and reads push credentials (design section 7).
package registry

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
)

// Repository returns <host>/<prefix>/<namespace>/<name>, the repository a
// Build pushes to.
func Repository(host, prefix, namespace, name string) string {
	parts := []string{strings.TrimSuffix(host, "/")}
	if p := strings.Trim(prefix, "/"); p != "" {
		parts = append(parts, p)
	}
	parts = append(parts, namespace, name)
	return strings.ToLower(strings.Join(parts, "/"))
}

// DockerConfig parses a kubernetes.io/dockerconfigjson payload and checks it
// has credentials for host.
func DockerConfig(data []byte, host string) (*configfile.ConfigFile, error) {
	cf, err := config.LoadFromReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parsing dockerconfigjson: %w", err)
	}
	if _, ok := cf.AuthConfigs[host]; !ok {
		return nil, fmt.Errorf("dockerconfigjson has no entry for registry %q", host)
	}
	return cf, nil
}

// IsRepositoryMissing reports whether a push error means the registry has no
// such repository and didn't create it: the registry isn't set up to create
// repositories on push (design section 7.4).
func IsRepositoryMissing(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{
		"name_unknown",
		"name unknown",
		"repository name not known",
		"repositorynotfoundexception",
		"repository does not exist",
		"the repository with name",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}
