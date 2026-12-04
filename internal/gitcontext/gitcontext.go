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

// Package gitcontext parses Compose git build contexts pinned to a commit:
// https://host/repo.git#<40-char SHA>[:subdir] (design section 6).
package gitcontext

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Context is a parsed git build context.
type Context struct {
	// Remote is the repository URL without the fragment.
	Remote string
	// Host is the repository host, e.g. github.com.
	Host string
	// Commit is the full commit SHA.
	Commit string
	// Subdir is the directory inside the repository, or "".
	Subdir string
}

// String returns the context in Compose syntax, the form BuildKit's Dockerfile
// frontend accepts as a git context.
func (c Context) String() string {
	s := c.Remote + "#" + c.Commit
	if c.Subdir != "" {
		s += ":" + c.Subdir
	}
	return s
}

// Parse parses and validates a git build context. allowedHosts restricts the
// repository host; an empty list allows any host.
func Parse(raw string, allowedHosts []string) (Context, error) {
	remote, fragment, ok := strings.Cut(raw, "#")
	if !ok {
		return Context{}, fmt.Errorf("context %q has no #<commit>: builds must be pinned to a commit", raw)
	}
	u, err := url.Parse(remote)
	if err != nil {
		return Context{}, fmt.Errorf("context %q: %w", raw, err)
	}
	if u.Scheme != "https" && u.Scheme != "ssh" {
		return Context{}, fmt.Errorf("context %q: only https:// and ssh:// git URLs are supported", raw)
	}
	if u.Hostname() == "" {
		return Context{}, fmt.Errorf("context %q has no host", raw)
	}
	commit, subdir, _ := strings.Cut(fragment, ":")
	if !commitRE.MatchString(commit) {
		return Context{}, fmt.Errorf("context %q: %q is not a full 40-character commit SHA (branches and tags aren't allowed)", raw, commit)
	}
	subdir = strings.Trim(subdir, "/")
	if slices.Contains(strings.Split(subdir, "/"), "..") {
		return Context{}, fmt.Errorf("context %q: subdirectory must not contain \"..\"", raw)
	}
	host := u.Hostname()
	if len(allowedHosts) > 0 && !slices.Contains(allowedHosts, host) {
		return Context{}, &HostNotAllowedError{Host: host, Allowed: allowedHosts}
	}
	return Context{Remote: remote, Host: host, Commit: commit, Subdir: subdir}, nil
}

// HostNotAllowedError is returned when the repository host isn't in the
// controller's git.allowedHosts.
type HostNotAllowedError struct {
	Host    string
	Allowed []string
}

func (e *HostNotAllowedError) Error() string {
	return fmt.Sprintf("git host %q is not allowed (allowed: %s)", e.Host, strings.Join(e.Allowed, ", "))
}
