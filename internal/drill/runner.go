// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"errors"
	"fmt"
)

// A drill targets a named runner: a drill-plane Docker engine connection.
// The default runner is local; additional profiles (e.g. a second box
// reached over tcp://) live in the drill.runners setting. restic still
// runs on the refloat host and streams over the engine API, so a remote
// runner requires the backup repository to be reachable from the refloat
// host; see docs/security-two-plane.md.
const LocalRunner = "local"

// RunnerProfile is one named drill-plane engine connection.
type RunnerProfile struct {
	Name       string `json:"name"`
	DockerHost string `json:"docker_host"`
}

// runnerProfiles reads the configured non-default profiles.
func (e *Engine) runnerProfiles() []RunnerProfile {
	var cfg struct {
		Profiles []RunnerProfile `json:"profiles"`
	}
	_, _ = e.st.GetSetting("drill.runners", &cfg)
	return cfg.Profiles
}

// Runners lists every selectable runner: the default local one (whose
// host is the legacy drill.runner setting) followed by configured
// profiles, deduplicated by name.
func (e *Engine) Runners() []RunnerProfile {
	localHost, _ := e.runnerHost(LocalRunner)
	out := []RunnerProfile{{Name: LocalRunner, DockerHost: localHost}}
	seen := map[string]bool{LocalRunner: true, "": true}
	for _, p := range e.runnerProfiles() {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, p)
	}
	return out
}

// runnerHost resolves a runner name to its Docker host. Empty or
// "local" resolves to the default drill.runner host (same-socket by
// default). The bool is false for an unknown named profile.
func (e *Engine) runnerHost(name string) (string, bool) {
	if name == "" || name == LocalRunner {
		var cfg struct {
			DockerHost string `json:"docker_host,omitempty"`
		}
		_, _ = e.st.GetSetting("drill.runner", &cfg)
		return cfg.DockerHost, true
	}
	for _, p := range e.runnerProfiles() {
		if p.Name == name {
			return p.DockerHost, true
		}
	}
	return "", false
}

// errNoAddress stops a named runner from falling back to the local engine.
var errNoAddress = errors.New("has no address: remove it in Settings and add it again with one")

// ValidRunner reports whether a runner name can be selected for a drill.
func (e *Engine) ValidRunner(name string) bool {
	_, ok := e.runnerHost(name)
	return ok
}

// drillDockerFor opens the drill-plane Docker connection for a runner.
func (e *Engine) drillDockerFor(name string) (*DockerRunner, error) {
	host, ok := e.runnerHost(name)
	if !ok {
		return nil, fmt.Errorf("unknown drill runner %q", name)
	}
	if host == "" && name != "" && name != LocalRunner {
		return nil, fmt.Errorf("drill runner %q %w", name, errNoAddress)
	}
	if name == "" {
		name = LocalRunner
	}
	var docker *DockerRunner
	var err error
	if e.localCertDir != "" && name == LocalRunner {
		docker, err = NewDockerRunnerTLS(host, e.localCertDir)
	} else {
		docker, err = NewDockerRunner(host)
	}
	if err != nil {
		return nil, fmt.Errorf("runner %q: %w", name, err)
	}
	docker.name = name
	return docker, nil
}
