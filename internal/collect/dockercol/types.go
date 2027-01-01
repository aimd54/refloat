// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package dockercol observes a Docker engine, read-only, and feeds the
// entity graph. The Docker SDK is confined to client_docker.go; everything
// else works on these DTOs, which is also what makes the collector
// testable without a daemon.
package dockercol

import (
	"context"
	"fmt"
	"time"
)

// Snapshot is one collection cycle's view of a Docker engine. It is
// persisted (zstd-compressed) as the observation payload: after
// Redact(), never before.
type Snapshot struct {
	EngineID   string          `json:"engine_id"`
	TakenAt    string          `json:"taken_at"`
	Host       HostInfo        `json:"host"`
	Containers []ContainerInfo `json:"containers"`
	Volumes    []VolumeInfo    `json:"volumes"`
	Networks   []NetworkInfo   `json:"networks"`

	sandboxVolumes []string  // mounted by drill containers when the volumes were listed
	engineTime     time.Time // the engine's clock when the snapshot began
}

type HostInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ServerVersion string `json:"server_version"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	NCPU          int    `json:"ncpu"`
	MemBytes      int64  `json:"mem_bytes"`
}

type ContainerInfo struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Image         string            `json:"image"`       // reference as configured
	ImageID       string            `json:"image_id"`    // sha256:…
	RepoDigest    string            `json:"repo_digest"` // name@sha256:…
	State         string            `json:"state"`       // volatile
	Status        string            `json:"status"`      // volatile
	Health        string            `json:"health"`      // volatile
	RestartPolicy string            `json:"restart_policy"`
	Created       string            `json:"created"`
	Env           []EnvVar          `json:"env"`
	ImageEnv      []string          `json:"image_env,omitempty"` // names whose value is the image's own
	Labels        map[string]string `json:"labels"`

	ComposeProject     string   `json:"compose_project,omitempty"`
	ComposeService     string   `json:"compose_service,omitempty"`
	ComposeNumber      string   `json:"compose_number,omitempty"`
	ComposeDependsOn   []string `json:"compose_depends_on,omitempty"`
	ComposeWorkingDir  string   `json:"compose_working_dir,omitempty"`
	ComposeConfigFiles string   `json:"compose_config_files,omitempty"`

	Entrypoint []string `json:"entrypoint,omitempty"` // as configured on the container
	Cmd        []string `json:"cmd,omitempty"`
	User       string   `json:"user,omitempty"` // only where it overrides the image's

	Mounts   []MountInfo        `json:"mounts"`
	Networks []ContainerNetwork `json:"networks"`
	Ports    []PortInfo         `json:"ports"`

	HasHealthcheck  bool   `json:"has_healthcheck"`
	HealthcheckTest string `json:"healthcheck_test,omitempty"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type MountInfo struct {
	Type        string `json:"type"` // volume | bind
	Name        string `json:"name,omitempty"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	RW          bool   `json:"rw"`
}

type ContainerNetwork struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
}

type PortInfo struct {
	Proto         string `json:"proto"`
	ContainerPort int    `json:"container_port"`
	HostIP        string `json:"host_ip,omitempty"`   // as configured; empty = every address
	HostPort      int    `json:"host_port,omitempty"` // 0 = not published, or Random and not known yet
	Random        bool   `json:"random,omitempty"`    // published on a port the engine picks at each start
}

type VolumeInfo struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Mountpoint string            `json:"mountpoint"`
	Created    string            `json:"created"`
	Labels     map[string]string `json:"labels,omitempty"`
}

type NetworkInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Driver   string   `json:"driver"`
	Internal bool     `json:"internal"`
	Subnets  []string `json:"subnets,omitempty"`

	Labels map[string]string `json:"-"` // read to recognise drill networks, never stored
}

// Client is what the collector needs from a Docker engine. The real
// implementation (SDK) lives in client_docker.go; tests use a fake.
type Client interface {
	Snapshot(ctx context.Context) (*Snapshot, error)
	Close() error
}

// Natural keys: stable logical identity per the design doc's "Data model
// and storage". Compose-managed containers keep their identity across
// recreations; ad-hoc containers key by name.

func nkHost(engineID string) string { return engineID }

func nkContainer(engineID string, c ContainerInfo) string {
	if c.ComposeProject != "" && c.ComposeService != "" {
		num := c.ComposeNumber
		if num == "" {
			num = "1"
		}
		return fmt.Sprintf("%s/container/%s/%s/%s", engineID, c.ComposeProject, c.ComposeService, num)
	}
	return fmt.Sprintf("%s/container/%s", engineID, c.Name)
}

func nkComposeProject(engineID, project string) string {
	return fmt.Sprintf("%s/compose/%s", engineID, project)
}

func nkVolume(engineID, name string) string { return fmt.Sprintf("%s/volume/%s", engineID, name) }

func nkBindMount(engineID, source string) string { return fmt.Sprintf("%s/bind/%s", engineID, source) }

func nkNetwork(engineID, name string) string { return fmt.Sprintf("%s/network/%s", engineID, name) }

func nkEndpoint(engineID string, p PortInfo) string {
	host := p.HostIP
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "*"
	}
	return fmt.Sprintf("%s/endpoint/%s:%d/%s", engineID, host, p.HostPort, p.Proto)
}
