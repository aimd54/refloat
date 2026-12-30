// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package demo runs Refloat against a simulated lab: a Docker engine and
// restic repositories that exist only in memory, and drills that act out
// their steps instead of restoring anything. The real collectors, mapper,
// scorer, runbook generator and drill engine do the rest, so what the
// interface shows is what Refloat makes of such a lab.
//
// Every name, path and address here is invented for the demo.
package demo

import (
	"context"
	"sync"

	"github.com/aimd54/refloat/internal/collect/dockercol"
)

// EngineID names the simulated Docker engine.
const EngineID = "demo-engine"

// Docker is a simulated Docker engine. Its state moves through phases,
// each a step in the lab's history, so collector runs record drift.
type Docker struct {
	mu    sync.Mutex
	phase int
}

// NewDocker starts the engine at the lab's earliest state.
func NewDocker() *Docker { return &Docker{} }

// Phases is the number of states the lab moves through.
const Phases = 4

// SetPhase moves the lab to state p (0 to Phases-1).
func (d *Docker) SetPhase(p int) {
	d.mu.Lock()
	d.phase = p
	d.mu.Unlock()
}

func (d *Docker) Snapshot(context.Context) (*dockercol.Snapshot, error) {
	d.mu.Lock()
	p := d.phase
	d.mu.Unlock()
	return labAt(p), nil
}

func (d *Docker) Close() error { return nil }

func compose(project, service, image string) dockercol.ContainerInfo {
	return dockercol.ContainerInfo{
		ID:             "demo-" + project + "-" + service,
		Name:           project + "-" + service + "-1",
		Image:          image,
		ImageID:        "sha256:" + digest(image),
		RepoDigest:     image + "@sha256:" + digest(image+"@repo"),
		State:          "running",
		Status:         "Up 3 days",
		RestartPolicy:  "unless-stopped",
		Created:        "2026-01-04T09:00:00Z",
		ComposeProject: project,
		ComposeService: service,
		ComposeNumber:  "1",
		Labels: map[string]string{
			"com.docker.compose.project": project,
			"com.docker.compose.service": service,
		},
		ComposeWorkingDir:  "/srv/" + project,
		ComposeConfigFiles: "/srv/" + project + "/compose.yaml",
	}
}

func standalone(name, image string) dockercol.ContainerInfo {
	return dockercol.ContainerInfo{
		ID: "demo-" + name, Name: name, Image: image,
		ImageID:       "sha256:" + digest(image),
		RepoDigest:    image + "@sha256:" + digest(image+"@repo"),
		State:         "running",
		Status:        "Up 12 days",
		RestartPolicy: "always",
		Created:       "2026-01-04T09:00:00Z",
		Labels:        map[string]string{},
	}
}

func bind(src, dst string) dockercol.MountInfo {
	return dockercol.MountInfo{Type: "bind", Source: src, Destination: dst, RW: true}
}

func volume(name, dst string) dockercol.MountInfo {
	return dockercol.MountInfo{Type: "volume", Name: name, Source: volumePath(name), Destination: dst, RW: true}
}

func volumePath(name string) string { return "/var/lib/docker/volumes/" + name + "/_data" }

func net(names ...string) []dockercol.ContainerNetwork {
	out := make([]dockercol.ContainerNetwork, 0, len(names))
	for _, n := range names {
		out = append(out, dockercol.ContainerNetwork{Name: n})
	}
	return out
}

func port(container, host int) dockercol.PortInfo {
	return dockercol.PortInfo{Proto: "tcp", ContainerPort: container, HostPort: host}
}

func env(pairs ...string) []dockercol.EnvVar {
	out := make([]dockercol.EnvVar, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, dockercol.EnvVar{Name: pairs[i], Value: pairs[i+1]})
	}
	return out
}

// labAt is the lab in phase p:
//
//	0 (three weeks ago): the photos server on an older image, a document
//	   indexer still running, a thumbnail cache volume.
//	1 (nine days ago): the indexer and its cache are gone, a message
//	   broker joins the documents stack.
//	2 (three days ago): the photos server is upgraded, the media server
//	   appears.
//	3 (hours ago): the password vault is upgraded and its container now
//	   reports unhealthy while it migrates.
func labAt(p int) *dockercol.Snapshot {
	photosImage := "ghcr.io/demo/photos-server:1.41.0"
	if p >= 2 {
		photosImage = "ghcr.io/demo/photos-server:1.42.1"
	}
	vaultImage := "ghcr.io/demo/vault:1.32.0"
	vaultHealth := "healthy"
	if p >= 3 {
		vaultImage = "ghcr.io/demo/vault:1.33.0"
		vaultHealth = "starting"
	}

	photosServer := compose("photos", "app", photosImage)
	photosServer.Mounts = []dockercol.MountInfo{bind("/srv/photos/library", "/data/library"), bind("/srv/photos/config", "/config")}
	photosServer.Networks = net("photos_default", "proxy")
	photosServer.Ports = []dockercol.PortInfo{port(2283, 2283)}
	photosServer.Env = env("DB_HOSTNAME", "photos-db", "REDIS_HOSTNAME", "photos-cache", "DB_PASSWORD", "demo-secret")
	photosServer.ComposeDependsOn = []string{"db", "cache"}
	photosServer.HasHealthcheck, photosServer.Health = true, "healthy"

	photosDB := compose("photos", "db", "postgres:16")
	photosDB.Mounts = []dockercol.MountInfo{volume("photos-pgdata", "/var/lib/postgresql/data")}
	photosDB.Networks = net("photos_default")
	photosDB.Env = env("POSTGRES_DB", "photos", "POSTGRES_PASSWORD", "demo-secret")
	photosDB.HasHealthcheck, photosDB.Health = true, "healthy"

	photosCache := compose("photos", "cache", "redis:7")
	photosCache.Networks = net("photos_default")

	docsWeb := compose("paperwork", "web", "ghcr.io/demo/paperwork:2.14.7")
	docsWeb.Mounts = []dockercol.MountInfo{bind("/srv/paperwork/media", "/usr/src/paperwork/media"), bind("/srv/paperwork/consume", "/usr/src/paperwork/consume")}
	docsWeb.Networks = net("paperwork_default", "proxy")
	docsWeb.Ports = []dockercol.PortInfo{port(8000, 8010)}
	docsWeb.Env = env("PAPERWORK_DBHOST", "paperwork-db", "PAPERWORK_REDIS", "redis://paperwork-broker:6379")
	docsWeb.ComposeDependsOn = []string{"db"}

	docsDB := compose("paperwork", "db", "postgres:15")
	docsDB.Mounts = []dockercol.MountInfo{volume("paperwork-pgdata", "/var/lib/postgresql/data")}
	docsDB.Networks = net("paperwork_default")
	docsDB.Env = env("POSTGRES_DB", "paperwork", "POSTGRES_PASSWORD", "demo-secret")

	vault := compose("vault", "app", vaultImage)
	vault.Mounts = []dockercol.MountInfo{bind("/srv/vault/data", "/data")}
	vault.Networks = net("proxy")
	vault.Ports = []dockercol.PortInfo{port(80, 8081)}
	vault.HasHealthcheck, vault.Health = true, vaultHealth

	home := compose("home-automation", "core", "ghcr.io/demo/home-core:2026.1")
	home.Mounts = []dockercol.MountInfo{bind("/srv/home-automation/config", "/config")}
	home.Networks = net("proxy")
	home.Ports = []dockercol.PortInfo{port(8123, 8123)}

	proxy := standalone("reverse-proxy", "caddy:2")
	proxy.Mounts = []dockercol.MountInfo{volume("proxy-data", "/data"), bind("/srv/proxy/Caddyfile", "/etc/caddy/Caddyfile")}
	proxy.Networks = net("proxy")
	proxy.Ports = []dockercol.PortInfo{port(80, 80), port(443, 443)}

	containers := []dockercol.ContainerInfo{photosServer, photosDB, photosCache, docsWeb, docsDB, vault, home, proxy}
	volumes := []dockercol.VolumeInfo{
		{Name: "photos-pgdata", Driver: "local", Mountpoint: volumePath("photos-pgdata"), Created: "2026-01-04T09:00:00Z"},
		{Name: "paperwork-pgdata", Driver: "local", Mountpoint: volumePath("paperwork-pgdata"), Created: "2026-01-04T09:00:00Z"},
		{Name: "proxy-data", Driver: "local", Mountpoint: volumePath("proxy-data"), Created: "2026-01-04T09:00:00Z"},
	}
	networks := []dockercol.NetworkInfo{
		{ID: "n1", Name: "proxy", Driver: "bridge"},
		{ID: "n2", Name: "photos_default", Driver: "bridge", Internal: true},
		{ID: "n3", Name: "paperwork_default", Driver: "bridge", Internal: true},
	}

	if p == 0 {
		indexer := compose("paperwork", "indexer", "ghcr.io/demo/doc-indexer:0.9")
		indexer.Networks = net("paperwork_default")
		containers = append(containers, indexer)
		volumes = append(volumes, dockercol.VolumeInfo{Name: "photos-thumbs-cache", Driver: "local", Mountpoint: volumePath("photos-thumbs-cache"), Created: "2026-01-04T09:00:00Z"})
		photosServer.Mounts = append(photosServer.Mounts, volume("photos-thumbs-cache", "/cache"))
		containers[0] = photosServer
	}
	if p >= 1 {
		broker := compose("paperwork", "broker", "redis:7")
		broker.Networks = net("paperwork_default")
		containers = append(containers, broker)
	}
	if p >= 2 {
		media := standalone("media-server", "ghcr.io/demo/media-server:10.10")
		media.Mounts = []dockercol.MountInfo{bind("/srv/media/config", "/config"), {Type: "bind", Source: "/mnt/media", Destination: "/media"}}
		media.Networks = net("proxy")
		media.Ports = []dockercol.PortInfo{port(8096, 8096)}
		containers = append(containers, media)
	}

	return &dockercol.Snapshot{
		EngineID: EngineID,
		Host: dockercol.HostInfo{
			ID: EngineID, Name: "lab-host", ServerVersion: "27.4.1",
			OS: "Debian GNU/Linux 12 (bookworm)", Arch: "x86_64", NCPU: 8, MemBytes: 32 << 30,
		},
		Containers: containers,
		Volumes:    volumes,
		Networks:   networks,
	}
}
