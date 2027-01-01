// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/secret"
)

// The drill plane's hard safety rails (design doc, "The two-plane
// security model" and "Drill engine"), enforced in code: every object
// this runner creates carries the name prefix and label below; every
// list/remove is label-filtered; production volumes are never
// referenced in any code path here: restores only ever target freshly
// created rf-drill- volumes.
const (
	DrillPrefix = "rf-drill-"
	DrillLabel  = dockercol.DrillLabel // the collector leaves out what carries it
)

// DockerRunner is the guarded write-capable docker client for the drill
// plane. It is a separate connection profile from the observation
// collector (drill.docker_host setting; same-socket is the documented
// lower-isolation default).
type DockerRunner struct {
	cli     *client.Client
	name    string                 // the runner's name in the settings, if any
	refused atomic.Pointer[string] // see noteRefusal
	scrub   func(string) string    // removes the run's secrets from a text, nil without one
}

func NewDockerRunner(host string) (*DockerRunner, error) {
	opts, err := dockercol.HostOpts(host)
	if err != nil {
		return nil, err
	}
	return newDockerRunner(opts...)
}

func newDockerRunner(opts ...client.Opt) (*DockerRunner, error) {
	r := &DockerRunner{}
	cli, err := client.New(append(opts, client.WithHTTPResponseHook(r.noteRefusal))...)
	if err != nil {
		return nil, &dockerError{text: secret.SanitizeValue(err.Error()), err: err}
	}
	r.cli = cli
	return r, nil
}

// NewDockerRunnerTLS connects to a tcp:// host over TLS. certDir holds
// ca.pem, the only authority trusted for the server, and the client
// certificate in cert.pem and key.pem; a missing file is an error.
func NewDockerRunnerTLS(host, certDir string) (*DockerRunner, error) {
	host, err := secret.DockerHost(host)
	if err != nil {
		return nil, err
	}
	return newDockerRunner(
		client.WithHost(host),
		client.WithTLSClientConfig(filepath.Join(certDir, "ca.pem"), filepath.Join(certDir, "cert.pem"), filepath.Join(certDir, "key.pem")),
		client.WithAPIVersionFromEnv(),
	)
}

func (r *DockerRunner) Close() error { return r.cli.Close() }

func guardName(name string) error {
	if !strings.HasPrefix(name, DrillPrefix) {
		return fmt.Errorf("refusing to touch %q: drill objects must be prefixed %s", name, DrillPrefix)
	}
	return nil
}

func drillLabels() map[string]string {
	return map[string]string{DrillLabel: "true", "app.refloat.io/created": time.Now().UTC().Format(time.RFC3339)}
}

func drillFilter() client.Filters {
	return client.Filters{"label": {DrillLabel + "=true": true}}
}

// EnsureImage pulls an image by digest reference only: a drill never
// pulls :latest (observation-time digests or pinned utility digests).
func (r *DockerRunner) EnsureImage(ctx context.Context, ref string) error {
	if !strings.Contains(ref, "@sha256:") {
		return fmt.Errorf("refusing to pull %q: drills only pull digest-pinned images", ref)
	}
	if _, err := r.cli.ImageInspect(ctx, ref); err == nil {
		return nil
	}
	rc, err := r.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return r.explain(err)
	}
	defer rc.Close()
	return rc.Wait(ctx)
}

// ImagePresent reports whether an image reference resolves locally.
// L4 uses it for containers observed without a digest: a local image
// may be used as-is, but a drill never pulls by tag.
func (r *DockerRunner) ImagePresent(ctx context.Context, ref string) bool {
	_, err := r.cli.ImageInspect(ctx, ref)
	return err == nil
}

// ImageDefaults returns an image's configured entrypoint and command.
// L4 needs them where the collector recorded none: it stores only
// overrides of the image defaults.
func (r *DockerRunner) ImageDefaults(ctx context.Context, ref string) (entrypoint, cmd []string, err error) {
	res, err := r.cli.ImageInspect(ctx, ref)
	if err != nil {
		return nil, nil, r.explain(err)
	}
	if res.Config == nil {
		return nil, nil, nil
	}
	return res.Config.Entrypoint, res.Config.Cmd, nil
}

// ImagePorts returns the TCP ports an image exposes, ascending.
func (r *DockerRunner) ImagePorts(ctx context.Context, ref string) ([]int, error) {
	res, err := r.cli.ImageInspect(ctx, ref)
	if err != nil || res.Config == nil {
		return nil, err
	}
	var ports []int
	for exposed := range res.Config.ExposedPorts {
		number, proto, _ := strings.Cut(exposed, "/")
		if port, err := strconv.Atoi(number); err == nil && (proto == "" || proto == "tcp") {
			ports = append(ports, port)
		}
	}
	slices.Sort(ports)
	return ports, nil
}

// ImageEnv returns the environment an image sets, as NAME=value.
func (r *DockerRunner) ImageEnv(ctx context.Context, ref string) ([]string, error) {
	res, err := r.cli.ImageInspect(ctx, ref)
	if err != nil || res.Config == nil {
		return nil, err
	}
	return res.Config.Env, nil
}

// CreateNetwork creates an internal (egress-denied) sandbox network.
func (r *DockerRunner) CreateNetwork(ctx context.Context, name string) (string, error) {
	if err := guardName(name); err != nil {
		return "", err
	}
	resp, err := r.cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Internal: true, // no route out: a restored app must not phone home
		Labels:   drillLabels(),
	})
	if err != nil {
		return "", r.explain(err)
	}
	return resp.ID, nil
}

// NetworkGateways returns the gateway addresses of a drill network: the
// addresses the drill host holds on it.
func (r *DockerRunner) NetworkGateways(ctx context.Context, name string) ([]netip.Addr, error) {
	if err := guardName(name); err != nil {
		return nil, err
	}
	res, err := r.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		return nil, r.explain(err)
	}
	var gateways []netip.Addr
	for _, cfg := range res.Network.IPAM.Config {
		if cfg.Gateway.IsValid() {
			gateways = append(gateways, cfg.Gateway)
		}
	}
	return gateways, nil
}

func (r *DockerRunner) CreateVolume(ctx context.Context, name string) error {
	if err := guardName(name); err != nil {
		return err
	}
	_, err := r.cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: drillLabels()})
	return r.explain(err)
}

// VolumeMount attaches one drill volume inside a drill container.
type VolumeMount struct {
	Volume string // drill volume name (rf-drill- prefixed)
	Dest   string // mount path inside the container
	RO     bool
}

// ContainerSpec is the restricted surface a drill may create: no port
// publishing, no host mounts except drill volumes, resource-capped.
type ContainerSpec struct {
	Name       string
	Image      string // digest-pinned reference
	Env        []string
	Entrypoint []string
	Cmd        []string
	User       string   // empty = image default
	Network    string   // drill network name
	Aliases    []string // network aliases (original service/container names)
	Mounts     []VolumeMount
	HealthTest []string // observed healthcheck test; empty = image default
	MemoryMB   int64
	NanoCPUs   int64 // 1e9 = one CPU
	TmpfsSize  string
}

func (r *DockerRunner) CreateContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	if err := guardName(spec.Name); err != nil {
		return "", err
	}
	if spec.Network != "" {
		if err := guardName(spec.Network); err != nil {
			return "", err
		}
	}
	var binds []string
	for _, m := range spec.Mounts {
		if err := guardName(m.Volume); err != nil {
			return "", err // production volumes are never mounted, by construction
		}
		bind := m.Volume + ":" + m.Dest
		if m.RO {
			bind += ":ro"
		}
		binds = append(binds, bind)
	}
	if spec.MemoryMB == 0 {
		spec.MemoryMB = 2048
	}
	if spec.NanoCPUs == 0 {
		spec.NanoCPUs = 2e9
	}
	hostCfg := &container.HostConfig{
		Binds: binds,
		Resources: container.Resources{
			Memory:   spec.MemoryMB * 1024 * 1024,
			NanoCPUs: spec.NanoCPUs,
		},
		// No PortBindings: probes run inside the sandbox network.
	}
	netCfg := &network.NetworkingConfig{}
	if spec.Network != "" {
		netCfg.EndpointsConfig = map[string]*network.EndpointSettings{
			spec.Network: {Aliases: spec.Aliases},
		}
	}
	cfg := &container.Config{
		Image:      spec.Image,
		Env:        spec.Env,
		Entrypoint: spec.Entrypoint,
		Cmd:        spec.Cmd,
		User:       spec.User,
		Labels:     drillLabels(),
	}
	if len(spec.HealthTest) > 0 {
		cfg.Healthcheck = &container.HealthConfig{Test: spec.HealthTest}
	}
	resp, err := r.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:           cfg,
		HostConfig:       hostCfg,
		NetworkingConfig: netCfg,
		Name:             spec.Name,
	})
	if err != nil {
		return "", r.explain(err)
	}
	return resp.ID, nil
}

// ContainerState reports a drill container's state and health strings
// ("running"/"exited"…, "healthy"/"starting"/"" when no healthcheck).
func (r *DockerRunner) ContainerState(ctx context.Context, id string) (state, health string, err error) {
	insp, err := r.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return "", "", r.explain(err)
	}
	if insp.Container.State == nil {
		return "", "", fmt.Errorf("no state in inspect response")
	}
	state = string(insp.Container.State.Status)
	if insp.Container.State.Health != nil {
		health = string(insp.Container.State.Health.Status)
	}
	return state, health, nil
}

// ExitCode returns the exit code of a stopped drill container, or -1 when
// it cannot be read.
func (r *DockerRunner) ExitCode(ctx context.Context, id string) int {
	insp, err := r.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil || insp.Container.State == nil {
		return -1
	}
	return insp.Container.State.ExitCode
}

// CopyTarTo streams a tar archive into a drill container's filesystem,
// preserving uid/gid from the archive headers (the daemon extracts, so
// no tar binary is needed inside). Restores write into freshly created
// rf-drill- volumes through their mount path.
func (r *DockerRunner) CopyTarTo(ctx context.Context, containerID, dest string, content io.Reader) error {
	_, err := r.cli.CopyToContainer(ctx, containerID, client.CopyToContainerOptions{
		DestinationPath: dest,
		Content:         content,
		CopyUIDGID:      true,
	})
	return r.explain(err)
}

func (r *DockerRunner) StartContainer(ctx context.Context, id string) error {
	_, err := r.cli.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return r.explain(err)
}

// RestartContainer restarts one drill container. A database gets a minute
// to stop cleanly before it is killed.
func (r *DockerRunner) RestartContainer(ctx context.Context, id string) error {
	timeout := 60
	_, err := r.cli.ContainerRestart(ctx, id, client.ContainerRestartOptions{Timeout: &timeout})
	return r.explain(err)
}

// Exec runs a command inside a drill container, optionally feeding
// stdin, and returns combined output.
func (r *DockerRunner) Exec(ctx context.Context, containerID string, cmd []string, stdin io.Reader, env []string) (string, int, error) {
	return r.ExecAs(ctx, containerID, "", cmd, stdin, env)
}

// ExecAs is Exec under another user, given as "uid:gid"; empty means the
// container's own.
func (r *DockerRunner) ExecAs(ctx context.Context, containerID, user string, cmd []string, stdin io.Reader, env []string) (string, int, error) {
	execResp, err := r.cli.ExecCreate(ctx, containerID, client.ExecCreateOptions{
		User: user, Cmd: cmd, Env: env, AttachStdout: true, AttachStderr: true, AttachStdin: stdin != nil,
	})
	if err != nil {
		return "", -1, r.explain(err)
	}
	attach, err := r.cli.ExecAttach(ctx, execResp.ID, client.ExecAttachOptions{})
	if err != nil {
		return "", -1, r.explain(err)
	}
	defer attach.Close()

	if stdin != nil {
		go func() {
			_, _ = io.Copy(attach.Conn, stdin)
			_ = attach.CloseWrite()
		}()
	}
	var buf bytes.Buffer
	if _, err := stdcopy.StdCopy(&buf, &buf, attach.Reader); err != nil && ctx.Err() == nil {
		return buf.String(), -1, err
	}
	inspect, err := r.cli.ExecInspect(ctx, execResp.ID, client.ExecInspectOptions{})
	if err != nil {
		return buf.String(), -1, r.explain(err)
	}
	return buf.String(), inspect.ExitCode, nil
}

func (r *DockerRunner) LogsTail(ctx context.Context, containerID string, lines string) string {
	rc, err := r.cli.ContainerLogs(ctx, containerID, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Tail: lines,
	})
	if err != nil {
		return ""
	}
	defer rc.Close()
	// Whole lines only: the other stream must not split a secret.
	var buf strings.Builder
	stdout, stderr := &wholeLines{out: &buf}, &wholeLines{out: &buf}
	_, _ = stdcopy.StdCopy(stdout, stderr, io.LimitReader(rc, 64<<10))
	buf.Write(stdout.rest)
	if len(stdout.rest) > 0 && len(stderr.rest) > 0 {
		buf.WriteByte('\n')
	}
	buf.Write(stderr.rest)
	return r.scrubbed(cleanPGLog(buf.String()))
}

// wholeLines passes what is written to it on by whole lines, and keeps the
// rest.
type wholeLines struct {
	out  io.Writer
	rest []byte
}

func (w *wholeLines) Write(p []byte) (int, error) {
	w.rest = append(w.rest, p...)
	if i := bytes.LastIndexByte(w.rest, '\n'); i >= 0 {
		if _, err := w.out.Write(w.rest[:i+1]); err != nil {
			return 0, err
		}
		w.rest = w.rest[i+1:]
	}
	return len(p), nil
}

// scrubbed returns text without the run's secrets. Call it before text is
// cut: a part of a secret is not recognised.
func (r *DockerRunner) scrubbed(text string) string {
	if r.scrub == nil {
		return text
	}
	return r.scrub(text)
}

// clip cuts text to n bytes once it is scrubbed.
func (r *DockerRunner) clip(text string, n int) string { return truncate(r.scrubbed(text), n) }

// RemoveContainer force-removes one drill container together with the
// anonymous volumes Docker created for its image's VOLUME paths. Named
// rf-drill- volumes survive (RemoveVolumes never touches named volumes)
// and are removed by name.
func (r *DockerRunner) RemoveContainer(ctx context.Context, id string) error {
	_, err := r.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	return r.explain(err)
}

// RemoveNetwork removes one drill network by name.
func (r *DockerRunner) RemoveNetwork(ctx context.Context, name string) error {
	if err := guardName(name); err != nil {
		return err
	}
	_, err := r.cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{})
	return r.explain(err)
}

// RemoveVolume removes one drill volume by name.
func (r *DockerRunner) RemoveVolume(ctx context.Context, name string) error {
	if err := guardName(name); err != nil {
		return err
	}
	_, err := r.cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true})
	return r.explain(err)
}

// Teardown removes every drill-labeled object belonging to a run's
// name set (or, with olderThan > 0, every orphan past the TTL).
func (r *DockerRunner) RemoveDrillObjects(ctx context.Context, olderThan time.Duration) (int, error) {
	removed := 0
	cutoff := time.Now().Add(-olderThan)

	containers, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: drillFilter()})
	if err != nil {
		return 0, r.explain(err)
	}
	for _, ct := range containers.Items {
		if olderThan > 0 && !createdBefore(ct.Labels, cutoff) {
			continue
		}
		if _, err := r.cli.ContainerRemove(ctx, ct.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err == nil {
			removed++
		}
	}

	nets, err := r.cli.NetworkList(ctx, client.NetworkListOptions{Filters: drillFilter()})
	if err != nil {
		return removed, r.explain(err)
	}
	for _, n := range nets.Items {
		if olderThan > 0 && !createdBefore(n.Labels, cutoff) {
			continue
		}
		if _, err := r.cli.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{}); err == nil {
			removed++
		}
	}

	vols, err := r.cli.VolumeList(ctx, client.VolumeListOptions{Filters: drillFilter()})
	if err != nil {
		return removed, r.explain(err)
	}
	for _, v := range vols.Items {
		if olderThan > 0 && !createdBefore(v.Labels, cutoff) {
			continue
		}
		if _, err := r.cli.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{Force: true}); err == nil {
			removed++
		}
	}
	return removed, nil
}

func createdBefore(labels map[string]string, cutoff time.Time) bool {
	created, err := time.Parse(time.RFC3339, labels["app.refloat.io/created"])
	if err != nil {
		return true // unparseable age: eligible for GC
	}
	return created.Before(cutoff)
}

// gcOrphans reaps leftover drill objects on engine start (design doc,
// "Drill engine"), across every configured runner: a crash may have
// left a sandbox on a remote engine too. One unreachable runner never
// blocks GC of the others.
func (e *Engine) gcOrphans(ctx context.Context) error {
	ttl := 24 * time.Hour
	var cfg struct {
		OrphanTTLHours int `json:"orphan_ttl_hours,omitempty"`
	}
	if _, err := e.st.GetSetting("drill.gc", &cfg); err == nil && cfg.OrphanTTLHours > 0 {
		ttl = time.Duration(cfg.OrphanTTLHours) * time.Hour
	}
	var firstErr error
	for _, profile := range e.Runners() {
		runner, err := e.drillDockerFor(profile.Name)
		if err != nil {
			e.log.Warn("drill orphan GC failed for runner", "runner", profile.Name, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed, err := runner.RemoveDrillObjects(ctx, ttl)
		runner.Close()
		if err != nil {
			e.log.Warn("drill orphan GC failed for runner", "runner", profile.Name, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if removed > 0 {
			e.log.Info("drill orphan GC", "runner", profile.Name, "removed", removed)
		}
	}
	return firstErr
}
