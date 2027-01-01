// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// marker stands for any value that must never reach the output.
const marker = "zq7marker"

// snapshotEngine serves one fixed snapshot to the docker collector.
type snapshotEngine struct{ snap *dockercol.Snapshot }

func (f snapshotEngine) Snapshot(context.Context) (*dockercol.Snapshot, error) { return f.snap, nil }
func (f snapshotEngine) Close() error                                          { return nil }

// ct is a running container of a compose project, or of none when
// project is empty.
func ct(project, service, image string, networks ...string) dockercol.ContainerInfo {
	c := dockercol.ContainerInfo{Name: service, Image: image, State: "running", Labels: map[string]string{}}
	if project != "" {
		c.Name = project + "-" + service + "-1"
		c.ComposeProject, c.ComposeService, c.ComposeNumber = project, service, "1"
	}
	for _, n := range networks {
		c.Networks = append(c.Networks, dockercol.ContainerNetwork{Name: n})
	}
	return c
}

func withPort(c dockercol.ContainerInfo, container, host int) dockercol.ContainerInfo {
	c.Ports = append(c.Ports, dockercol.PortInfo{Proto: "tcp", ContainerPort: container, HostPort: host})
	return c
}

func withRandomPort(c dockercol.ContainerInfo, container int) dockercol.ContainerInfo {
	c.Ports = append(c.Ports, dockercol.PortInfo{Proto: "tcp", ContainerPort: container, Random: true})
	return c
}

func withEnv(c dockercol.ContainerInfo, name, value string) dockercol.ContainerInfo {
	c.Env = append(c.Env, dockercol.EnvVar{Name: name, Value: value})
	return c
}

func withLabel(c dockercol.ContainerInfo, key, value string) dockercol.ContainerInfo {
	c.Labels[key] = value
	return c
}

func withBind(c dockercol.ContainerInfo, source, dest string) dockercol.ContainerInfo {
	c.Mounts = append(c.Mounts, dockercol.MountInfo{Type: "bind", Source: source, Destination: dest})
	return c
}

func stopped(c dockercol.ContainerInfo) dockercol.ContainerInfo {
	c.State = "exited"
	return c
}

// observed runs the docker collector over the containers and returns the
// workspace with the members of project app.
func observed(t *testing.T, containers ...dockercol.ContainerInfo) (*workspace, []store.Entity) {
	t.Helper()
	ws := testWorkspace(t)
	snap := &dockercol.Snapshot{EngineID: "e1", Containers: containers}
	seen := map[string]bool{}
	for _, c := range containers {
		for _, n := range c.Networks {
			if !seen[n.Name] {
				seen[n.Name] = true
				snap.Networks = append(snap.Networks, dockercol.NetworkInfo{ID: n.Name, Name: n.Name, Driver: "bridge"})
			}
		}
	}
	log := slog.New(slog.DiscardHandler)
	if _, err := dockercol.NewWithClient(ws.st, ws.g, log, snapshotEngine{snap}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	nodes, err := ws.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer}})
	if err != nil {
		t.Fatal(err)
	}
	members, _ := projectMembers(nodes, "app")
	if len(members) == 0 {
		t.Fatal("the fixture has no member of project app")
	}
	return ws, members
}

func TestFindOutside(t *testing.T) {
	web := func(networks ...string) dockercol.ContainerInfo { return ct("app", "web", "demo/web:1", networks...) }
	cases := []struct {
		name       string
		containers []dockercol.ContainerInfo
		needs      []string
		want       []string // "name|neededBy|uncertain|reason"
		notChecked int
	}{
		{
			"proxy publishing 443", []dockercol.ContainerInfo{web("app_default", "proxy"), withPort(ct("edge", "gate", "demo/gate:1", "proxy"), 443, 443)}, nil,
			[]string{"edge/gate|web|false|publishes port 443 on network proxy, which web uses"}, 0,
		},
		{
			"proxy publishing container port 443 elsewhere", []dockercol.ContainerInfo{web("proxy"), withPort(ct("edge", "gate", "demo/gate:1", "proxy"), 443, 8443)}, nil,
			[]string{"edge/gate|web|false|publishes container port 443 as port 8443 on network proxy, which web uses"}, 0,
		},
		{
			"proxy of no compose project", []dockercol.ContainerInfo{web("proxy"), withPort(ct("", "reverse-proxy", "demo/gate:1", "proxy"), 80, 80)}, nil,
			[]string{"reverse-proxy|web|false|publishes port 80 on network proxy, which web uses"}, 0,
		},
		{
			"port 443 without a shared network", []dockercol.ContainerInfo{web("app_default"), withPort(ct("edge", "gate", "demo/gate:1", "proxy"), 443, 443)}, nil,
			nil, 0,
		},
		{
			"the default bridge is not a shared network", []dockercol.ContainerInfo{web("bridge"), withPort(ct("edge", "gate", "demo/gate:1", "bridge"), 443, 443)}, nil,
			nil, 0,
		},
		{
			"stopped proxy", []dockercol.ContainerInfo{web("proxy"), stopped(withPort(ct("edge", "gate", "demo/gate:1", "proxy"), 443, 443))}, nil,
			nil, 0,
		},
		{
			"traefik labels, unusual port", []dockercol.ContainerInfo{
				withLabel(web("proxy"), "traefik.http.routers.app.rule", "Host(`app.example.com`)"),
				withPort(ct("edge", "router", "registry.internal/mirror/traefik:v3", "proxy"), 8000, 8000),
				ct("other", "hello", "traefik/whoami:v1", "proxy"),
			}, nil,
			[]string{"edge/router|web|false|web has traefik labels"}, 1,
		},
		{
			"traefik on the host network", []dockercol.ContainerInfo{
				withLabel(web("app_default"), "traefik.enable", "true"), ct("edge", "router", "traefik:v3", "host"),
			}, nil,
			[]string{"edge/router|web|false|web has traefik labels"}, 0,
		},
		{
			"traefik disabled by label", []dockercol.ContainerInfo{
				withLabel(withLabel(web("proxy"), "traefik.enable", "false"), "traefik.docker.network", "proxy"), ct("edge", "router", "traefik:v3", "proxy"),
			}, nil,
			nil, 1,
		},
		{
			"caddy labels", []dockercol.ContainerInfo{
				withLabel(web("proxy"), "caddy_0.reverse_proxy", "x"), ct("edge", "router", "demo/caddy-docker-proxy:2", "proxy"),
			}, nil,
			[]string{"edge/router|web|false|web has caddy labels"}, 0,
		},
		{
			"unlabelled proxy on the host network", []dockercol.ContainerInfo{
				withPort(web("app_default"), 80, 8080), ct("edge", "nginx", "nginx:1", "host"), ct("other", "agent", "demo/agent:1", "host"),
			}, nil,
			[]string{"edge/nginx|web|true|runs on the host network and may be the proxy in front of web"}, 0,
		},
		{
			"host proxy in front of a stopped app with a random port", []dockercol.ContainerInfo{
				stopped(withRandomPort(web("app_default"), 80)), ct("edge", "nginx", "nginx:1", "host"),
			}, nil,
			[]string{"edge/nginx|web|true|runs on the host network and may be the proxy in front of web"}, 0,
		},
		{
			"host proxy cannot reach an app that publishes nothing", []dockercol.ContainerInfo{web("app_default"), ct("edge", "nginx", "nginx:1", "host")}, nil,
			nil, 0,
		},
		{
			"two strangers on the host network", []dockercol.ContainerInfo{
				withEnv(web("host"), "NAME", "agent"), ct("other", "agent", "demo/agent:1", "host"),
			}, nil,
			nil, 0,
		},
		{
			"shared database", []dockercol.ContainerInfo{
				withEnv(web("shared"), "DATABASE_URL", "postgres://u:pw@postgres:5432/x"), ct("data", "postgres", "postgres:16", "shared"),
			}, nil,
			[]string{"data/postgres|web|false|named in the environment of web"}, 0,
		},
		{
			"same service name inside the project", []dockercol.ContainerInfo{
				withEnv(web("app_default", "shared"), "REDIS_HOST", "redis"), ct("app", "redis", "redis:8", "app_default"), ct("other", "redis", "redis:8", "shared"),
			}, nil,
			[]string{"other/redis|web|true|may be what the environment of web names, though this project has its own redis"}, 0,
		},
		{
			"own service of that name is not the one named", []dockercol.ContainerInfo{
				withEnv(web("app_default", "shared"), "DB_HOST", "data-db-1"), ct("app", "db", "postgres:16", "app_default"), ct("data", "db", "postgres:16", "shared"),
			}, nil,
			[]string{"data/db|web|false|named in the environment of web"}, 0,
		},
		{
			"named with --needs", []dockercol.ContainerInfo{
				web("app_default", "shared"), ct("edge", "tunnel", "demo/tunnel:1", "elsewhere"), stopped(ct("", "backup-proxy", "demo/gate:1")), ct("other", "app", "demo/app:1", "shared"),
			}, []string{"edge/tunnel", "backup-proxy"},
			[]string{"backup-proxy||false|named with --needs", "edge/tunnel||false|named with --needs"}, 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ws, members := observed(t, c.containers...)
			res, err := findOutside(ws, members, c.needs)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, o := range res.Containers {
				got = append(got, fmt.Sprintf("%s|%s|%t|%s", o.Name, o.NeededBy, o.Uncertain, o.Reason))
			}
			if !slices.Equal(got, c.want) || res.NotChecked != c.notChecked {
				t.Errorf("found %q, %d not checked; want %q, %d", got, res.NotChecked, c.want, c.notChecked)
			}
		})
	}
}

func TestFindOutsideUnknownNeeds(t *testing.T) {
	ws, members := observed(t, ct("app", "web", "demo/web:1", "shared"), ct("other", "secretapp", "demo/x:1", "shared"))
	for _, name := range []string{"edge/caddy", "app/web"} { // absent, and a member
		_, err := findOutside(ws, members, []string{name})
		if err == nil || !strings.Contains(err.Error(), "--needs "+name+": no container outside the project has that name") {
			t.Errorf("--needs %s: err = %v", name, err)
		} else if strings.Contains(err.Error(), "secretapp") {
			t.Errorf("the error names an unrelated container: %v", err)
		}
	}
}

func TestOutsideMountCoverage(t *testing.T) {
	proxy := withPort(ct("edge", "gate", "demo/gate:1", "proxy"), 443, 443)
	proxy = withBind(proxy, "/srv/edge/conf", "/etc/gate")
	proxy = withBind(proxy, "/srv/edge/data", "/data")
	proxy = withBind(proxy, "/var/run/docker.sock", "/var/run/docker.sock")
	replica := proxy
	replica.Name, replica.ComposeNumber = "edge-gate-2", "2"
	ws, members := observed(t, ct("app", "web", "demo/web:1", "proxy"), proxy, replica)
	res, err := findOutside(ws, members, nil)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := ws.st.CreateBackupRepo("restic", "/backups/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.g.UpsertNode(store.Now(), graph.KindBackupSnapshot, "restic//backups/repo@aaaa1111", "restic:"+repo.ID,
		map[string]any{"short_id": "aaaa1111", "time": "2026-09-30T03:00:00Z", "paths": []string{"/srv/edge/data"}}); err != nil {
		t.Fatal(err)
	}
	if err := coverOutside(ws, res.Containers, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	want := []OutsideMount{
		{Dest: "/etc/gate", Source: "/srv/edge/conf"},
		{Dest: "/data", Source: "/srv/edge/data", Covered: true, Path: "/srv/edge/data"},
	}
	if len(res.Containers) != 1 || !slices.Equal(res.Containers[0].Mounts, want) {
		t.Fatalf("containers = %+v; want one with mounts %+v", res.Containers, want)
	}
	// The covered mount is not confirmed: L4 would restore it.
	rows, err := ws.st.ListMappings(store.MappingFilter{})
	if err != nil || len(rows) != 0 {
		t.Errorf("mappings = %+v, %v; want none", rows, err)
	}
	report := closure.Build(closure.Input{Service: "app", Outside: closureOutside(res.Containers)})
	if len(report.Findings) != 1 || report.Findings[0].Kind != closure.KindOutsideMount || report.Findings[0].Subject != "edge/gate /etc/gate" {
		t.Errorf("findings = %+v; want one gap about /etc/gate", report.Findings)
	}
}

func TestOutsideOutputNamesNoUnrelatedContainerOrValue(t *testing.T) {
	web := withEnv(ct("app", "web", "demo/web:1", "app_default", "shared"), "DATABASE_URL", "postgres://u:pw@postgres:5432/"+marker)
	web = withLabel(withLabel(web, "traefik.http.routers.app.rule", "Host(`"+marker+".example.com`)"), "caddy", marker+".example.com")
	containers := []dockercol.ContainerInfo{
		web,
		withLabel(withEnv(ct("data", "postgres", "postgres:16", "shared"), "NOTE", marker), "note", marker),
		withPort(withEnv(ct("edge", "router", "traefik:v3", "shared"), "NOTE", marker), 443, 443),
	}
	for i := range 20 {
		c := withPort(ct(fmt.Sprintf("stranger%02d", i), "strangerapp", "demo/stranger:1", "shared"), 80, 9000+i)
		containers = append(containers, withBind(withEnv(c, "PEER", "web"), "/srv/stranger", "/data"))
	}
	ws, members := observed(t, containers...)
	res, err := findOutside(ws, members, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Containers) != 2 || res.NotChecked != 20 {
		t.Fatalf("found %+v, %d not checked; want 2 and 20", res.Containers, res.NotChecked)
	}
	out := newResult("app")
	out.Verdict, out.Outside, out.OutsideNotChecked = "passed", res.Containers, res.NotChecked
	report := closure.Build(closure.Input{Service: "app", Outside: closureOutside(res.Containers)})
	out.closureText = report.Text()
	if out.Closure, err = json.Marshal(report); err != nil {
		t.Fatal(err)
	}
	for _, asJSON := range []bool{false, true} {
		var buf bytes.Buffer
		if err := out.write(&buf, asJSON); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "edge/router") || !strings.Contains(buf.String(), "20") {
			t.Errorf("json=%t: the output lacks edge/router or the count:\n%s", asJSON, buf.String())
		}
		for _, banned := range []string{marker, "stranger"} {
			if strings.Contains(buf.String(), banned) {
				t.Errorf("json=%t: the output contains %q:\n%s", asJSON, banned, buf.String())
			}
		}
	}
}

func TestResultTextOutside(t *testing.T) {
	res := newResult("lab")
	res.Outside = []OutsideContainer{
		{Name: "edge/caddy", NeededBy: "web", Reason: "publishes port 443 on network proxy, which web uses", Mounts: []OutsideMount{
			{Dest: "/etc/caddy", Source: "/srv/caddy"},
			{Dest: "/data", Source: "/srv/caddy-data", Covered: true, Path: "/srv/caddy-data"},
		}},
		{Name: "edge/nginx", NeededBy: "web", Reason: "runs on the host network and may be the proxy in front of web", Uncertain: true},
		{Name: "tunnel", Reason: "named with --needs"},
	}
	res.OutsideNotChecked = 4
	want := `
Needed from outside this project (not rehearsed, nothing here was restored)
  edge/caddy: publishes port 443 on network proxy, which web uses
    NO BACKUP  /etc/caddy (/srv/caddy)
    in backup  /data <- /srv/caddy-data
  edge/nginx (uncertain): runs on the host network and may be the proxy in front of web
  tunnel: named with --needs
    no mounts to back up
  Not checked: 4 other containers share a network with this project (--needs NAME adds one).
`
	if got := res.text(); !strings.Contains(got, want) {
		t.Errorf("text lacks the section:\n%s\nwant\n%s", got, want)
	}
	if got := newResult("lab").text(); strings.Contains(got, "outside") {
		t.Errorf("text shows an empty section:\n%s", got)
	}
}
