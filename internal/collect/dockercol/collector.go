// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// settings under key "collector.docker".
type settings struct {
	Enabled         *bool  `json:"enabled,omitempty"`
	Host            string `json:"host,omitempty"` // "" → DOCKER_HOST env or default unix socket
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
}

type Collector struct {
	st  *store.Store
	g   *graph.Service
	log *slog.Logger

	// newClient is swappable so tests run on fixtures, no daemon needed.
	newClient func(host string) (Client, error)
}

func New(st *store.Store, g *graph.Service, log *slog.Logger) *Collector {
	return &Collector{st: st, g: g, log: log, newClient: newDockerClient}
}

// NewWithClient observes the given engine instead of a real daemon. The
// demo mode uses it to feed a simulated lab through the same graph code.
func NewWithClient(st *store.Store, g *graph.Service, log *slog.Logger, cli Client) *Collector {
	return &Collector{st: st, g: g, log: log, newClient: func(string) (Client, error) { return cli, nil }}
}

func (c *Collector) Name() string                   { return "docker" }
func (c *Collector) DefaultInterval() time.Duration { return 5 * time.Minute }

func (c *Collector) Run(ctx context.Context) (collect.Summary, error) {
	var cfg settings
	if _, err := c.st.GetSetting("collector.docker", &cfg); err != nil {
		return collect.Summary{}, err
	}

	cli, err := c.newClient(cfg.Host)
	if err != nil {
		return collect.Summary{}, fmt.Errorf("connect to docker: %w", err)
	}
	defer cli.Close()

	snap, err := cli.Snapshot(ctx)
	if err != nil {
		return collect.Summary{}, fmt.Errorf("observe docker engine: %w", err)
	}

	ts := store.Now()
	snap.TakenAt = ts
	dropSandboxes(snap)

	// ORDER MATTERS (D1): inference reads raw values; redaction runs
	// before anything is persisted; nothing below this block may touch
	// pre-redaction data.
	inferred := inferDependencies(snap)
	c.keepRandomPorts(snap)
	Redact(snap)

	payload, err := json.Marshal(snap)
	if err != nil {
		return collect.Summary{}, err
	}
	if _, err := c.st.InsertObservation("docker", snap.EngineID, ts, collect.Compress(payload)); err != nil {
		return collect.Summary{}, fmt.Errorf("store observation: %w", err)
	}

	summary, err := c.upsertGraph(ts, snap, inferred)
	if err != nil {
		return summary, err
	}

	source := "docker:" + snap.EngineID
	if _, _, err := c.g.Reconcile(source, ts); err != nil {
		return summary, fmt.Errorf("reconcile: %w", err)
	}
	if _, err := c.g.SnapshotNow(ts); err != nil {
		return summary, fmt.Errorf("graph snapshot: %w", err)
	}
	return summary, nil
}

func (c *Collector) upsertGraph(ts string, s *Snapshot, inferred []InferredEdge) (collect.Summary, error) {
	source := "docker:" + s.EngineID
	ids := map[string]string{} // natural key → entity id
	var nEnt, nEdg int

	up := func(kind, nk string, attrs any) (string, error) {
		id, err := c.g.UpsertNode(ts, kind, nk, source, attrs)
		if err != nil {
			return "", fmt.Errorf("upsert %s %s: %w", kind, nk, err)
		}
		ids[nk] = id
		nEnt++
		return id, nil
	}
	edge := func(srcID, dstID, kind, provenance string, conf float64, rule, expl string) error {
		if err := c.g.UpsertEdge(ts, graph.EdgeInput{
			Src: srcID, Dst: dstID, Kind: kind, Provenance: provenance,
			Source: source, Confidence: conf, RuleID: rule, Explanation: expl,
		}); err != nil {
			return fmt.Errorf("upsert edge %s: %w", kind, err)
		}
		nEdg++
		return nil
	}

	hostID, err := up(graph.KindHost, nkHost(s.EngineID), map[string]any{
		"name": s.Host.Name, "server_version": s.Host.ServerVersion,
		"os": s.Host.OS, "arch": s.Host.Arch, "ncpu": s.Host.NCPU, "mem_bytes": s.Host.MemBytes,
		"runtime": "docker",
	})
	if err != nil {
		return collect.Summary{}, err
	}

	for _, n := range s.Networks {
		if _, err := up(graph.KindNetwork, nkNetwork(s.EngineID, n.Name), map[string]any{
			"driver": n.Driver, "internal": n.Internal, "subnets": n.Subnets,
		}); err != nil {
			return collect.Summary{}, err
		}
	}

	for _, v := range s.Volumes {
		if _, err := up(graph.KindVolume, nkVolume(s.EngineID, v.Name), map[string]any{
			"name": v.Name, "driver": v.Driver, "mountpoint": v.Mountpoint,
			"created": v.Created, "labels": v.Labels,
		}); err != nil {
			return collect.Summary{}, err
		}
	}

	projects := map[string]ContainerInfo{} // project name → any member (for labels)
	for _, ct := range s.Containers {
		if ct.ComposeProject != "" {
			if _, ok := projects[ct.ComposeProject]; !ok || ct.ComposeConfigFiles != "" {
				projects[ct.ComposeProject] = ct
			}
		}
	}
	projectNames := make([]string, 0, len(projects))
	for name := range projects {
		projectNames = append(projectNames, name)
	}
	sort.Strings(projectNames)
	for _, name := range projectNames {
		member := projects[name]
		if _, err := up(graph.KindComposeProject, nkComposeProject(s.EngineID, name), map[string]any{
			"name": name, "working_dir": member.ComposeWorkingDir, "config_files": member.ComposeConfigFiles,
		}); err != nil {
			return collect.Summary{}, err
		}
	}

	for _, ct := range s.Containers {
		ctID, err := up(graph.KindContainer, nkContainer(s.EngineID, ct), containerAttrs(ct))
		if err != nil {
			return collect.Summary{}, err
		}
		if err := edge(ctID, hostID, graph.EdgeRunsOn, graph.ProvObserved, 1.0, "docker.container", ""); err != nil {
			return collect.Summary{}, err
		}
		if ct.ComposeProject != "" {
			if err := edge(ctID, ids[nkComposeProject(s.EngineID, ct.ComposeProject)],
				graph.EdgeMemberOf, graph.ProvObserved, 1.0, "docker.compose.project", ""); err != nil {
				return collect.Summary{}, err
			}
		}
		for _, m := range ct.Mounts {
			switch m.Type {
			case "volume":
				volID, ok := ids[nkVolume(s.EngineID, m.Name)]
				if !ok {
					var err error
					volID, err = up(graph.KindVolume, nkVolume(s.EngineID, m.Name), map[string]any{"name": m.Name})
					if err != nil {
						return collect.Summary{}, err
					}
				}
				if err := edge(ctID, volID, graph.EdgeMounts, graph.ProvObserved, 1.0, "docker.mount.volume",
					fmt.Sprintf("mounted at %s (rw=%t)", m.Destination, m.RW)); err != nil {
					return collect.Summary{}, err
				}
			case "bind":
				bindID, err := up(graph.KindBindMount, nkBindMount(s.EngineID, m.Source), map[string]any{
					"source": m.Source,
				})
				if err != nil {
					return collect.Summary{}, err
				}
				if err := edge(ctID, bindID, graph.EdgeMounts, graph.ProvObserved, 1.0, "docker.mount.bind",
					fmt.Sprintf("bound at %s (rw=%t)", m.Destination, m.RW)); err != nil {
					return collect.Summary{}, err
				}
			}
		}
		for _, n := range ct.Networks {
			netID, ok := ids[nkNetwork(s.EngineID, n.Name)]
			if !ok {
				var err error
				netID, err = up(graph.KindNetwork, nkNetwork(s.EngineID, n.Name), map[string]any{"name": n.Name})
				if err != nil {
					return collect.Summary{}, err
				}
			}
			if err := edge(ctID, netID, graph.EdgeAttachedTo, graph.ProvObserved, 1.0, "docker.network", ""); err != nil {
				return collect.Summary{}, err
			}
		}
		for _, p := range ct.Ports {
			if p.HostPort == 0 {
				continue
			}
			// Several bindings can share one endpoint: 0.0.0.0 and ::, or
			// a stopped container and the one that replaced it.
			epID, ok := ids[nkEndpoint(s.EngineID, p)]
			if !ok {
				var err error
				epID, err = up(graph.KindEndpoint, nkEndpoint(s.EngineID, p), map[string]any{
					"host_ip": p.HostIP, "host_port": p.HostPort, "proto": p.Proto, "container_port": p.ContainerPort,
				})
				if err != nil {
					return collect.Summary{}, err
				}
			}
			if err := edge(ctID, epID, graph.EdgeExposes, graph.ProvObserved, 1.0, "docker.port", ""); err != nil {
				return collect.Summary{}, err
			}
		}
	}

	for _, ie := range inferred {
		srcID, okS := ids[ie.SrcNK]
		dstID, okD := ids[ie.DstNK]
		if !okS || !okD {
			continue
		}
		if err := edge(srcID, dstID, graph.EdgeDependsOn, ie.Provenance, ie.Confidence, ie.RuleID, ie.Explanation); err != nil {
			return collect.Summary{}, err
		}
	}

	return collect.Summary{Entities: nEnt, Edges: nEdg}, nil
}

// keepRandomPorts gives a stopped container the host ports that the engine
// had picked for it when it last ran, so that a stop is not a change.
func (c *Collector) keepRandomPorts(s *Snapshot) {
	for i := range s.Containers {
		ct := &s.Containers[i]
		unknown := func(p PortInfo) bool { return p.Random && p.HostPort == 0 }
		if !slices.ContainsFunc(ct.Ports, unknown) {
			continue
		}
		prior, err := c.g.NodeByKey(graph.KindContainer, nkContainer(s.EngineID, *ct))
		if err != nil || prior == nil {
			continue
		}
		var last struct {
			Created string     `json:"created"`
			Ports   []PortInfo `json:"ports"`
		}
		if json.Unmarshal(prior.Attrs, &last) != nil || last.Created != ct.Created {
			continue
		}
		withoutRandom := func(ports []PortInfo) []PortInfo {
			ports = slices.Clone(ports)
			for j := range ports {
				if ports[j].Random {
					ports[j].HostPort = 0
				}
			}
			return ports
		}
		if slices.Equal(withoutRandom(last.Ports), ct.Ports) {
			ct.Ports = last.Ports
		}
	}
}

func containerAttrs(ct ContainerInfo) map[string]any {
	envs := make([]string, 0, len(ct.Env))
	for _, e := range ct.Env {
		envs = append(envs, e.Name+"="+e.Value)
	}
	sort.Strings(envs)
	attrs := map[string]any{
		"name":             ct.Name,
		"image":            ct.Image,
		"image_id":         ct.ImageID,
		"repo_digest":      ct.RepoDigest,
		"state":            ct.State,
		"status":           ct.Status,
		"health":           ct.Health,
		"restart_policy":   ct.RestartPolicy,
		"created":          ct.Created,
		"env":              envs,
		"labels":           ct.Labels,
		"compose_project":  ct.ComposeProject,
		"compose_service":  ct.ComposeService,
		"entrypoint":       ct.Entrypoint,
		"cmd":              ct.Cmd,
		"mounts":           ct.Mounts,
		"ports":            ct.Ports,
		"has_healthcheck":  ct.HasHealthcheck,
		"healthcheck_test": ct.HealthcheckTest,
	}
	if len(ct.ImageEnv) > 0 {
		attrs["image_env"] = ct.ImageEnv
	}
	if ct.User != "" {
		attrs["user"] = ct.User
	}
	return attrs
}
