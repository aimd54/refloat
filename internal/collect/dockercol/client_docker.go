// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/secret"
)

// dockerClient adapts the official SDK to the Client interface. This is
// the only file that touches the SDK, and it calls exclusively read
// endpoints: the observation plane holds no write capability (design
// doc, "The two-plane security model").
type dockerClient struct {
	cli *client.Client
}

// HostOpts returns the client options for a Docker host without the user
// and password in its address. An empty host takes the DOCKER_* variables.
func HostOpts(host string) ([]client.Opt, error) {
	fromEnv := host == ""
	if fromEnv {
		host = os.Getenv(client.EnvOverrideHost)
	}
	host, err := secret.DockerHost(host)
	if err != nil {
		return nil, err
	}
	var opts []client.Opt
	if fromEnv {
		opts = append(opts, client.WithTLSClientConfigFromEnv(), client.WithAPIVersionFromEnv())
	}
	if host != "" {
		opts = append(opts, client.WithHost(host))
	}
	return opts, nil
}

func newDockerClient(host string) (Client, error) {
	opts, err := HostOpts(host)
	if err != nil {
		return nil, err
	}
	cli, err := client.New(opts...)
	if err != nil {
		return nil, err
	}
	return &dockerClient{cli: cli}, nil
}

// NewTLSClient connects to a tcp:// host over TLS. certDir holds ca.pem,
// the only authority trusted for the server, and the client certificate
// in cert.pem and key.pem; a missing file is an error.
func NewTLSClient(host, certDir string) (Client, error) {
	host, err := secret.DockerHost(host)
	if err != nil {
		return nil, err
	}
	cli, err := client.New(
		client.WithHost(host),
		client.WithTLSClientConfig(filepath.Join(certDir, "ca.pem"), filepath.Join(certDir, "cert.pem"), filepath.Join(certDir, "key.pem")),
		client.WithAPIVersionFromEnv(),
	)
	if err != nil {
		return nil, err
	}
	return &dockerClient{cli: cli}, nil
}

func (d *dockerClient) Close() error { return d.cli.Close() }

func (d *dockerClient) Snapshot(ctx context.Context) (*Snapshot, error) {
	res, err := d.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return nil, fmt.Errorf("docker info: %w", err)
	}
	info := res.Info
	snap := &Snapshot{
		EngineID: info.ID,
		Host: HostInfo{
			ID: info.ID, Name: info.Name, ServerVersion: info.ServerVersion,
			OS: info.OperatingSystem, Arch: info.Architecture,
			NCPU: info.NCPU, MemBytes: info.MemTotal,
		},
	}

	// Left zero when unreadable: no volume then counts as recent.
	snap.engineTime, _ = time.Parse(time.RFC3339Nano, info.SystemTime)

	list, err := d.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("container list: %w", err)
	}
	images := map[string]imageMeta{} // image id → digest + default process
	for _, item := range list.Items {
		insp, err := d.cli.ContainerInspect(ctx, item.ID, client.ContainerInspectOptions{})
		if err != nil {
			continue // container vanished between list and inspect
		}
		ci := toContainerInfo(insp.Container)
		if ci.ImageID != "" {
			if _, ok := images[ci.ImageID]; !ok {
				images[ci.ImageID] = d.imageMeta(ctx, ci.ImageID)
			}
			meta := images[ci.ImageID]
			ci.RepoDigest = meta.digest
			ci.ImageEnv = imageEnvNames(ci.Env, meta.env)
			// Inspect reports the resolved process even when it is just
			// the image default; only an actual override is observation.
			if slices.Equal(ci.Entrypoint, meta.entrypoint) {
				ci.Entrypoint = nil
			}
			if slices.Equal(ci.Cmd, meta.cmd) {
				ci.Cmd = nil
			}
			if ci.User == meta.user {
				ci.User = ""
			}
		}
		snap.Containers = append(snap.Containers, ci)
	}

	vols, err := d.cli.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, fmt.Errorf("volume list: %w", err)
	}
	for _, v := range vols.Items {
		snap.Volumes = append(snap.Volumes, VolumeInfo{
			Name: v.Name, Driver: v.Driver, Mountpoint: v.Mountpoint,
			Created: v.CreatedAt, Labels: v.Labels,
		})
	}

	nets, err := d.cli.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, fmt.Errorf("network list: %w", err)
	}
	for _, n := range nets.Items {
		ni := NetworkInfo{ID: n.ID, Name: n.Name, Driver: n.Driver, Internal: n.Internal, Labels: n.Labels}
		for _, cfg := range n.IPAM.Config {
			if cfg.Subnet.IsValid() {
				ni.Subnets = append(ni.Subnets, cfg.Subnet.String())
			}
		}
		snap.Networks = append(snap.Networks, ni)
	}
	unpublishInternal(snap)

	// A drill may have created a container, and its anonymous volumes,
	// after the first list of containers.
	sandbox, err := d.cli.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: client.Filters{"label": {DrillLabel + "=true": true}},
	})
	if err != nil {
		return nil, fmt.Errorf("drill container list: %w", err)
	}
	for _, item := range sandbox.Items {
		for _, m := range item.Mounts {
			if m.Name != "" {
				snap.sandboxVolumes = append(snap.sandboxVolumes, m.Name)
			}
		}
	}
	return snap, nil
}

type imageMeta struct {
	digest     string
	entrypoint []string
	cmd        []string
	user       string
	env        []string
}

func (d *dockerClient) imageMeta(ctx context.Context, imageID string) imageMeta {
	insp, err := d.cli.ImageInspect(ctx, imageID)
	if err != nil {
		return imageMeta{}
	}
	meta := imageMeta{}
	if len(insp.RepoDigests) > 0 {
		meta.digest = insp.RepoDigests[0]
	}
	if insp.Config != nil {
		meta.entrypoint = insp.Config.Entrypoint
		meta.cmd = insp.Config.Cmd
		meta.user = insp.Config.User
		meta.env = insp.Config.Env
	}
	return meta
}

// imageEnvNames lists the variables a container has unchanged from its
// image. It compares the values, so it runs before redaction.
func imageEnvNames(env []EnvVar, imageEnv []string) []string {
	var names []string
	for _, e := range env {
		if slices.Contains(imageEnv, e.Name+"="+e.Value) {
			names = append(names, e.Name)
		}
	}
	slices.Sort(names)
	return names
}

func toContainerInfo(insp container.InspectResponse) ContainerInfo {
	ci := ContainerInfo{
		ID:      insp.ID,
		Name:    strings.TrimPrefix(insp.Name, "/"),
		Created: insp.Created,
	}
	if insp.State != nil {
		ci.State = string(insp.State.Status)
		ci.Status = string(insp.State.Status)
		if insp.State.Health != nil {
			ci.Health = string(insp.State.Health.Status)
		}
	}
	if insp.HostConfig != nil {
		ci.RestartPolicy = string(insp.HostConfig.RestartPolicy.Name)
	}
	if insp.Config != nil {
		ci.Image = insp.Config.Image
		ci.ImageID = insp.Image
		ci.Labels = insp.Config.Labels
		for _, kv := range insp.Config.Env {
			name, value, _ := strings.Cut(kv, "=")
			ci.Env = append(ci.Env, EnvVar{Name: name, Value: value})
		}
		if hc := insp.Config.Healthcheck; hc != nil && len(hc.Test) > 0 && hc.Test[0] != "NONE" {
			ci.HasHealthcheck = true
			ci.HealthcheckTest = strings.Join(hc.Test, " ")
		}
		ci.Entrypoint = insp.Config.Entrypoint
		ci.Cmd = insp.Config.Cmd
		ci.User = insp.Config.User
	}

	labels := ci.Labels
	ci.ComposeProject = labels["com.docker.compose.project"]
	ci.ComposeService = labels["com.docker.compose.service"]
	ci.ComposeNumber = labels["com.docker.compose.container-number"]
	ci.ComposeWorkingDir = labels["com.docker.compose.project.working_dir"]
	ci.ComposeConfigFiles = labels["com.docker.compose.project.config_files"]
	if deps := labels["com.docker.compose.depends_on"]; deps != "" {
		for _, part := range strings.Split(deps, ",") {
			// format: "service:condition:restart"
			if svc, _, _ := strings.Cut(strings.TrimSpace(part), ":"); svc != "" {
				ci.ComposeDependsOn = append(ci.ComposeDependsOn, svc)
			}
		}
	}

	for _, m := range insp.Mounts {
		ci.Mounts = append(ci.Mounts, MountInfo{
			Type: string(m.Type), Name: m.Name, Source: m.Source,
			Destination: m.Destination, RW: m.RW,
		})
	}
	// The engine lists them in any order.
	slices.SortFunc(ci.Mounts, func(a, b MountInfo) int { return strings.Compare(a.Destination, b.Destination) })

	if insp.NetworkSettings != nil {
		netNames := make([]string, 0, len(insp.NetworkSettings.Networks))
		for name := range insp.NetworkSettings.Networks {
			netNames = append(netNames, name)
		}
		sort.Strings(netNames)
		for _, name := range netNames {
			ep := insp.NetworkSettings.Networks[name]
			cn := ContainerNetwork{Name: name}
			if ep != nil {
				cn.Aliases = append(cn.Aliases, ep.Aliases...)
			}
			ci.Networks = append(ci.Networks, cn)
		}
	}
	ci.Ports = containerPorts(insp)
	return ci
}

// containerPorts lists a container's ports from its configuration, which
// a stopped container keeps. The engine's live bindings only add the host
// ports that it picked itself.
func containerPorts(insp container.InspectResponse) []PortInfo {
	if insp.Config == nil || insp.HostConfig == nil {
		return nil
	}
	// No port belongs to the container in these modes.
	if mode := insp.HostConfig.NetworkMode; mode.IsHost() || mode.IsNone() || mode.IsContainer() {
		return nil
	}
	bindings := network.PortMap{}
	for port := range insp.Config.ExposedPorts {
		bindings[port] = nil
		if insp.HostConfig.PublishAllPorts {
			bindings[port] = []network.PortBinding{{}}
		}
	}
	for port, configured := range insp.HostConfig.PortBindings {
		if len(configured) > 0 {
			bindings[port] = configured
		}
	}
	var ports []PortInfo
	for port, configured := range bindings {
		base := PortInfo{Proto: string(port.Proto()), ContainerPort: int(port.Num())}
		if len(configured) == 0 {
			ports = append(ports, base)
			continue
		}
		var live []network.PortBinding
		if insp.NetworkSettings != nil {
			live = insp.NetworkSettings.Ports[port]
		}
		var picked []int
		for _, b := range configured {
			p := base
			if b.HostIP.IsValid() {
				p.HostIP = b.HostIP.String()
			}
			// Empty or a range: the engine picks a port at each start.
			fixed, err := strconv.Atoi(b.HostPort)
			p.HostPort, p.Random = fixed, err != nil || fixed == 0
			if p.Random {
				p.HostPort = pickedPort(live, b.HostIP, picked)
				picked = append(picked, p.HostPort)
			}
			ports = append(ports, p)
		}
	}
	slices.SortFunc(ports, func(a, b PortInfo) int {
		return cmp.Or(cmp.Compare(a.ContainerPort, b.ContainerPort), strings.Compare(a.Proto, b.Proto),
			strings.Compare(a.HostIP, b.HostIP), cmp.Compare(a.HostPort, b.HostPort))
	})
	return ports
}

// pickedPort returns the host port that the engine bound on ip, any
// address when ip is unset, and that is not in taken. It is 0 while the
// container has no live binding.
func pickedPort(live []network.PortBinding, ip netip.Addr, taken []int) int {
	for _, b := range live {
		if ip.IsValid() && b.HostIP != ip {
			continue
		}
		if port, err := strconv.Atoi(b.HostPort); err == nil && !slices.Contains(taken, port) {
			return port
		}
	}
	return 0
}

// unpublishInternal clears the host side of the ports of containers
// attached to internal networks only: the engine never binds it.
func unpublishInternal(s *Snapshot) {
	internal := map[string]bool{}
	for _, n := range s.Networks {
		internal[n.Name] = n.Internal
	}
	for i := range s.Containers {
		ct := &s.Containers[i]
		if len(ct.Networks) == 0 || slices.ContainsFunc(ct.Networks, func(n ContainerNetwork) bool { return !internal[n.Name] }) {
			continue
		}
		for j, p := range ct.Ports {
			ct.Ports[j] = PortInfo{Proto: p.Proto, ContainerPort: p.ContainerPort}
		}
		ct.Ports = slices.Compact(ct.Ports)
	}
}
