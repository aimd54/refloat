// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// TestContainerPorts reads inspect answers as Docker 29 gives them for a
// running and for a stopped container of the same configuration.
func TestContainerPorts(t *testing.T) {
	const both = `[{"HostIp":"0.0.0.0","HostPort":"%[1]s"},{"HostIp":"::","HostPort":"%[1]s"}]`
	live := func(port string) string { return fmt.Sprintf(both, port) }
	for name, c := range map[string]struct {
		exposed, host, live string
		running, stopped    []PortInfo
	}{
		"exposed only": {`"80/tcp":{}`, `"PortBindings":{}`, `"80/tcp":null`,
			[]PortInfo{{Proto: "tcp", ContainerPort: 80}}, nil},
		"fixed, one address each": {`"80/tcp":{},"53/udp":{},"53/tcp":{}`,
			`"PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"8080"},{"HostIp":"127.0.0.1","HostPort":"8081"}],"53/udp":[{"HostIp":"","HostPort":"53"}]}`,
			`"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"8081"},{"HostIp":"0.0.0.0","HostPort":"8080"},{"HostIp":"::","HostPort":"8080"}],"53/tcp":null,"53/udp":` + live("53"),
			[]PortInfo{
				{Proto: "tcp", ContainerPort: 53}, {Proto: "udp", ContainerPort: 53, HostPort: 53},
				{Proto: "tcp", ContainerPort: 80, HostPort: 8080}, {Proto: "tcp", ContainerPort: 80, HostIP: "127.0.0.1", HostPort: 8081},
			}, nil},
		"picked by the engine": {`"80/tcp":{}`, `"PortBindings":{"80/tcp":[{"HostIp":"","HostPort":""}]}`, `"80/tcp":` + live("32768"),
			[]PortInfo{{Proto: "tcp", ContainerPort: 80, HostPort: 32768, Random: true}},
			[]PortInfo{{Proto: "tcp", ContainerPort: 80, Random: true}}},
		"picked from a range": {`"80/tcp":{}`, `"PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"38100-38110"}]}`, `"80/tcp":` + live("38100"),
			[]PortInfo{{Proto: "tcp", ContainerPort: 80, HostPort: 38100, Random: true}},
			[]PortInfo{{Proto: "tcp", ContainerPort: 80, Random: true}}},
		"publish all": {`"80/tcp":{}`, `"PortBindings":{},"PublishAllPorts":true`, `"80/tcp":` + live("32770"),
			[]PortInfo{{Proto: "tcp", ContainerPort: 80, HostPort: 32770, Random: true}},
			[]PortInfo{{Proto: "tcp", ContainerPort: 80, Random: true}}},
		"host network": {`"80/tcp":{}`, `"NetworkMode":"host","PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"8080"}]}`, ``, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			for _, state := range []struct {
				name, live string
				want       []PortInfo
			}{{"running", c.live, c.running}, {"stopped", "", c.stopped}} {
				want := state.want
				if want == nil {
					want = c.running
				}
				var insp container.InspectResponse
				raw := fmt.Sprintf(`{"Config":{"ExposedPorts":{%s}},"HostConfig":{%s},"NetworkSettings":{"Ports":{%s}}}`, c.exposed, c.host, state.live)
				if err := json.Unmarshal([]byte(raw), &insp); err != nil {
					t.Fatal(err)
				}
				if got := toContainerInfo(insp).Ports; !reflect.DeepEqual(got, want) {
					t.Errorf("%s: ports = %+v; want %+v", state.name, got, want)
				}
			}
		})
	}
}

const statesImage = "nginx@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10"

// TestCollectorSameInEveryState collects one stack while it is created,
// running, stopped and running again: nothing but the volatile state of its
// containers may differ, and the timeline stays empty.
func TestCollectorSameInEveryState(t *testing.T) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
		t.Skipf("docker daemon unreachable: %v", err)
	}
	pull, err := cli.ImagePull(ctx, statesImage, client.ImagePullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pull.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	const project = "rf-states"
	bg := context.Background()
	remove := func() {
		for _, name := range []string{"web", "random", "inner", "host"} {
			_, _ = cli.ContainerRemove(bg, project+"-"+name+"-1", client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		}
		_, _ = cli.NetworkRemove(bg, project+"-front", client.NetworkRemoveOptions{})
		_, _ = cli.NetworkRemove(bg, project+"-inner", client.NetworkRemoveOptions{})
		_, _ = cli.VolumeRemove(bg, project+"-data", client.VolumeRemoveOptions{Force: true})
	}
	remove() // left by a killed run
	t.Cleanup(remove)
	for name, internal := range map[string]bool{"front": false, "inner": true} {
		if _, err := cli.NetworkCreate(ctx, project+"-"+name, client.NetworkCreateOptions{Internal: internal}); err != nil {
			t.Fatal(err)
		}
	}
	port := network.MustParsePort
	loopback := netip.MustParseAddr("127.0.0.1")
	var ids []string
	create := func(service, net string, bindings network.PortMap, health *container.HealthConfig) {
		t.Helper()
		opts := client.ContainerCreateOptions{
			Name: project + "-" + service + "-1",
			Config: &container.Config{
				Image: statesImage, Entrypoint: []string{"sleep", "600"}, Env: []string{"MODE=demo"}, Healthcheck: health, StopSignal: "SIGKILL",
				ExposedPorts: network.PortSet{port("9000/tcp"): {}, port("53/tcp"): {}, port("53/udp"): {}},
				Labels: map[string]string{
					"com.docker.compose.project": project, "com.docker.compose.service": service, "com.docker.compose.container-number": "1",
				},
			},
			HostConfig: &container.HostConfig{
				NetworkMode: container.NetworkMode(net), PortBindings: bindings,
				Binds: []string{project + "-data:/data", t.TempDir() + ":/etc/demo:ro"},
			},
		}
		if net != "host" {
			opts.NetworkingConfig = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{net: {Aliases: []string{service, "alias-" + service}}}}
		}
		resp, err := cli.ContainerCreate(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, resp.ID)
	}
	create("web", project+"-front", network.PortMap{
		port("80/tcp"): {{HostPort: "38180"}, {HostIP: loopback, HostPort: "38181"}},
		port("53/udp"): {{HostIP: loopback, HostPort: "38153"}},
	}, &container.HealthConfig{Test: []string{"CMD-SHELL", "true"}, Interval: time.Second})
	create("random", project+"-front", network.PortMap{port("80/tcp"): {{HostIP: loopback}}}, nil)
	create("inner", project+"-inner", network.PortMap{port("80/tcp"): {{HostPort: "38182"}}}, nil)
	create("host", "host", nil, nil)
	start := func() {
		for _, id := range ids {
			if _, err := cli.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g := graph.New(st)
	col := New(st, g, slog.New(slog.DiscardHandler))
	// collect returns the stable attributes of the stack's containers and
	// the timeline entries that the collection added about the stack.
	seen := 0
	collect := func(wantState string) (map[string]string, []string) {
		t.Helper()
		if _, err := col.Run(ctx); err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		nodes, err := g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer}})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			var attrs map[string]any
			if err := json.Unmarshal(n.Attrs, &attrs); err != nil {
				t.Fatal(err)
			}
			if attrs["compose_project"] != project {
				continue
			}
			service := attrs["compose_service"].(string)
			if attrs["state"] != wantState {
				t.Fatalf("%s is %v; want %s", service, attrs["state"], wantState)
			}
			for _, k := range []string{"state", "status", "health"} {
				delete(attrs, k)
			}
			raw, _ := json.Marshal(attrs)
			found[service] = string(raw)
		}
		if len(found) != 4 {
			t.Fatalf("collected %d containers of the stack; want 4", len(found))
		}
		all, err := st.ListGraphChanges(store.ChangeFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var changes []string
		for _, c := range all[:len(all)-seen] {
			line := fmt.Sprintf("%s %s %s %s", c.ChangeType, c.Kind, c.Label, c.Detail)
			if strings.Contains(line, project) || strings.Contains(line, "/endpoint/") && strings.Contains(line, ":381") {
				changes = append(changes, line)
			}
		}
		seen = len(all)
		return found, changes
	}

	created, _ := collect("created")
	for _, want := range []string{
		`{"proto":"tcp","container_port":80,"host_port":38180},{"proto":"tcp","container_port":80,"host_ip":"127.0.0.1","host_port":38181}`,
		`{"proto":"udp","container_port":53,"host_ip":"127.0.0.1","host_port":38153}`,
	} {
		var attrs struct {
			Ports json.RawMessage `json:"ports"`
		}
		var got []PortInfo
		if json.Unmarshal([]byte(created["web"]), &attrs) != nil || json.Unmarshal(attrs.Ports, &got) != nil {
			t.Fatal("ports unreadable")
		}
		raw, _ := json.Marshal(got)
		if !strings.Contains(string(raw), want) {
			t.Errorf("created: ports of web = %s; want %s among them", raw, want)
		}
	}

	start()
	running, changes := collect("running")
	for _, service := range []string{"web", "inner", "host"} {
		if created[service] != running[service] {
			t.Errorf("%s differs once started:\ncreated %s\nrunning %s", service, created[service], running[service])
		}
	}
	// The engine picks this port as the container starts.
	changes = slices.DeleteFunc(changes, func(c string) bool { return strings.Contains(c, "/"+project+"/random/") })
	if len(changes) != 0 {
		t.Errorf("timeline after the start: %q; want nothing", changes)
	}
	if _, changes = collect("running"); len(changes) != 0 {
		t.Errorf("timeline while nothing happens: %q; want nothing", changes)
	}

	for _, id := range ids {
		if _, err := cli.ContainerStop(ctx, id, client.ContainerStopOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		stopped, changes := collect("exited")
		if !reflect.DeepEqual(stopped, running) {
			t.Errorf("the stopped stack differs:\nrunning %v\nstopped %v", running, stopped)
		}
		if len(changes) != 0 {
			t.Errorf("timeline after the stop: %q; want nothing", changes)
		}
	}
}
