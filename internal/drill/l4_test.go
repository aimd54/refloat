// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// --- pure planning tests --------------------------------------------------

func TestCoveringSubject(t *testing.T) {
	subjects := []mapping.Subject{
		{RepoID: "r1", Path: "/srv/app/data"},
		{RepoID: "r1", Path: "/backups/exports/html"},
	}
	cases := []struct {
		source   string
		wantDump string
		wantSub  string
		wantOK   bool
	}{
		{"/srv/app/data", "/srv/app/data", "", true},                 // exact
		{"/srv/app/data/uploads", "/srv/app/data/uploads", "", true}, // mount inside backup
		{"/backups/exports", "/backups/exports/html", "html", true},  // backup inside mount
		{"/srv/other", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		_, dump, sub, ok := coveringSubject(c.source, subjects)
		if ok != c.wantOK || dump != c.wantDump || sub != c.wantSub {
			t.Errorf("coveringSubject(%s) = (%q, %q, %v); want (%q, %q, %v)",
				c.source, dump, sub, ok, c.wantDump, c.wantSub, c.wantOK)
		}
	}
}

func TestResolveEnvPlaceholders(t *testing.T) {
	env, placeholders := resolveEnv([]string{
		"POSTGRES_PASSWORD=" + secret.Redacted,
		"POSTGRES_USER=demo",
		"PATH=/usr/bin",
		"HOME=/root",
		"EMPTY=",
	})
	if want := []string{"EMPTY=", "POSTGRES_PASSWORD=" + l4Placeholder, "POSTGRES_USER=demo"}; !equalSlices(env, want) {
		t.Errorf("env = %v; want %v", env, want)
	}
	if want := []string{"POSTGRES_PASSWORD"}; !equalSlices(placeholders, want) {
		t.Errorf("placeholders = %v; want %v", placeholders, want)
	}
}

func TestResolveEnvKeepsDSNStructure(t *testing.T) {
	env, placeholders := resolveEnv([]string{
		"DATABASE_URL=postgres://app:" + secret.Redacted + "@db:5432/app?sslmode=disable",
		"DB_PASSWORD=" + secret.Redacted,
		"TZ=Etc/UTC",
	})
	want := []string{
		"DATABASE_URL=postgres://app:" + l4Placeholder + "@db:5432/app?sslmode=disable",
		"DB_PASSWORD=" + l4Placeholder,
		"TZ=Etc/UTC",
	}
	if !equalSlices(env, want) {
		t.Errorf("env = %v; want %v", env, want)
	}
	if want := []string{"DATABASE_URL", "DB_PASSWORD"}; !equalSlices(placeholders, want) {
		t.Errorf("placeholders = %v; want %v", placeholders, want)
	}
}

func TestBuildL4PlanFillsCommandPlaceholders(t *testing.T) {
	members := []store.Entity{
		l4Member(t, "cache", map[string]any{
			"name": "app-cache-1", "image": "redis:7.4", "state": "running", "compose_service": "cache",
			"cmd":              []string{"redis-server", "--requirepass", secret.Redacted},
			"has_healthcheck":  true,
			"healthcheck_test": "CMD-SHELL redis-cli -a " + secret.Redacted + " ping",
		}),
		l4Member(t, "worker", map[string]any{
			"name": "app-worker-1", "image": "app:1", "state": "running", "compose_service": "worker",
			"entrypoint": []string{"/bin/sh", "-c"},
			"cmd":        []string{"exec worker --dsn postgres://app:" + secret.Redacted + "@db/app"},
		}),
	}
	plan, err := buildL4Plan("rf-drill-l4-x", members, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]l4Container{}
	for _, ct := range plan.Containers {
		byName[ct.Name] = ct
	}

	cache := byName["cache"]
	if want := []string{"redis-server", "--requirepass", l4Placeholder}; !equalSlices(cache.Cmd, want) {
		t.Errorf("cache cmd = %v; want %v", cache.Cmd, want)
	}
	if want := []string{"CMD-SHELL", "redis-cli -a " + l4Placeholder + " ping"}; !equalSlices(cache.HealthTest, want) {
		t.Errorf("cache healthcheck = %v; want %v", cache.HealthTest, want)
	}
	if want := []string{"(cmd)", "(healthcheck)"}; !equalSlices(cache.Placeholder, want) {
		t.Errorf("cache placeholders = %v; want %v", cache.Placeholder, want)
	}

	worker := byName["worker"]
	if want := []string{"/bin/sh", "-c"}; !equalSlices(worker.Entrypoint, want) {
		t.Errorf("worker entrypoint = %v; want %v", worker.Entrypoint, want)
	}
	if want := []string{"exec worker --dsn postgres://app:" + l4Placeholder + "@db/app"}; !equalSlices(worker.Cmd, want) {
		t.Errorf("worker cmd = %v; want %v", worker.Cmd, want)
	}
	if want := []string{"(cmd)"}; !equalSlices(worker.Placeholder, want) {
		t.Errorf("worker placeholders = %v; want %v", worker.Placeholder, want)
	}

	// The plan note names the command, so the closure report can too.
	found := false
	for _, n := range plan.Notes {
		if strings.Contains(n, "cache") && strings.Contains(n, "(cmd)") {
			found = true
		}
	}
	if !found {
		t.Errorf("missing command placeholder note in %v", plan.Notes)
	}
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestBootOrder(t *testing.T) {
	cts := []l4Container{
		{Name: "web", Image: "nginx:1", DependsOn: []string{"db"}},
		{Name: "worker", Image: "app:1", DependsOn: []string{"db"}},
		{Name: "db", Image: "postgres:16"},
	}
	names := func(order []l4Container) []string {
		var out []string
		for _, ct := range order {
			out = append(out, ct.Name)
		}
		return out
	}

	// Topology first, alphabetical among equals.
	if got := names(bootOrder(cts, nil)); !equalSlices(got, []string{"db", "web", "worker"}) {
		t.Errorf("plain topo = %v", got)
	}
	// The spec hint reorders topologically-equal siblings.
	if got := names(bootOrder(cts, []string{"worker"})); !equalSlices(got, []string{"db", "worker", "web"}) {
		t.Errorf("hinted topo = %v", got)
	}
	// A cycle falls back to a stable order instead of hanging.
	cyc := []l4Container{
		{Name: "a", DependsOn: []string{"b"}},
		{Name: "b", DependsOn: []string{"a"}},
	}
	if got := names(bootOrder(cyc, nil)); len(got) != 2 {
		t.Errorf("cycle order = %v", got)
	}
}

func l4Member(t *testing.T, id string, attrs map[string]any) store.Entity {
	t.Helper()
	raw, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	return store.Entity{ID: id, Kind: "Container", NaturalKey: "e1/container/" + id, Attrs: raw}
}

func TestBuildL4Plan(t *testing.T) {
	members := []store.Entity{
		l4Member(t, "web", map[string]any{
			"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": "nginx@sha256:abc",
			"state": "running", "compose_service": "web",
			"mounts": []map[string]any{
				{"type": "bind", "source": "/srv/html", "destination": "/usr/share/nginx/html", "rw": false},
				{"type": "bind", "source": "/srv/unmapped", "destination": "/etc/nginx/conf.d", "rw": false},
			},
			"ports": []map[string]any{{"proto": "tcp", "container_port": 80, "host_port": 8090}},
		}),
		l4Member(t, "db", map[string]any{
			"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": "postgres@sha256:def",
			"state": "running", "compose_service": "db",
			"env": []string{"POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
			"mounts": []map[string]any{
				{"type": "volume", "name": "dumps", "source": "/var/lib/docker/volumes/dumps/_data", "destination": "/dumps", "rw": true},
			},
		}),
		l4Member(t, "dumper", map[string]any{
			"name": "demo-dumper-1", "image": "postgres:16-alpine", "repo_digest": "postgres@sha256:def",
			"state": "running", "compose_service": "dumper",
			"entrypoint": []string{"/bin/sh", "-c"}, "cmd": []string{"while true; do sleep 300; done"},
			"mounts": []map[string]any{
				{"type": "volume", "name": "dumps", "source": "/var/lib/docker/volumes/dumps/_data", "destination": "/dumps", "rw": true},
			},
		}),
	}
	deps := map[string][]string{"web": {"db"}}
	subjects := []mapping.Subject{
		{RepoID: "r1", Path: "/srv/html"},
		{RepoID: "r1", Path: "/var/lib/docker/volumes/dumps/_data"},
	}

	plan, err := buildL4Plan("rf-drill-l4-x", members, deps, subjects, []string{"db"})
	if err != nil {
		t.Fatal(err)
	}

	// The shared dumps volume dedupes into one drill volume.
	if len(plan.Volumes) != 2 {
		t.Fatalf("volumes = %d; want 2 (%+v)", len(plan.Volumes), plan.Volumes)
	}
	if plan.mounts["db"]["/dumps"] != plan.mounts["dumper"]["/dumps"] {
		t.Error("shared observed volume should map to one drill volume")
	}
	// Boot order: db first (dependency + hint), then its dependents.
	if plan.Containers[0].Name != "db" {
		t.Errorf("boot order starts with %s; want db", plan.Containers[0].Name)
	}
	// The unmapped mount is noted, not fatal.
	foundNote := false
	for _, n := range plan.Notes {
		if strings.Contains(n, "/srv/unmapped") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Errorf("missing unmapped-mount note in %v", plan.Notes)
	}
	// Placeholder note names the variable.
	foundPH := false
	for _, n := range plan.Notes {
		if strings.Contains(n, "POSTGRES_PASSWORD") {
			foundPH = true
		}
	}
	if !foundPH {
		t.Errorf("missing placeholder note in %v", plan.Notes)
	}

	// Container specs: aliases, read-only flags, guarded names.
	var web l4Container
	for _, ct := range plan.Containers {
		if ct.Name == "web" {
			web = ct
		}
	}
	spec := web.spec("rf-drill-l4-x", "rf-drill-l4-x-net", plan)
	if spec.Name != "rf-drill-l4-x-web" {
		t.Errorf("spec name = %s", spec.Name)
	}
	if !equalSlices(spec.Aliases, []string{"web", "demo-web-1"}) {
		t.Errorf("aliases = %v", spec.Aliases)
	}
	if len(spec.Mounts) != 1 || !spec.Mounts[0].RO || spec.Mounts[0].Dest != "/usr/share/nginx/html" {
		t.Errorf("web mounts = %+v", spec.Mounts)
	}

	// A dropped volume disappears from container specs.
	plan.volume(plan.mounts["db"]["/dumps"]).dropped = true
	for _, ct := range plan.Containers {
		if ct.Name == "db" {
			if got := ct.spec("rf-drill-l4-x", "rf-drill-l4-x-net", plan); len(got.Mounts) != 0 {
				t.Errorf("dropped volume still mounted: %+v", got.Mounts)
			}
		}
	}
}

func TestDumpServer(t *testing.T) {
	official := []string{"docker-entrypoint.sh"}
	pg := l4Container{Name: "pg", Image: "postgres:17", Entrypoint: official, Cmd: []string{"postgres"}}
	maria := l4Container{Name: "maria", Image: "mariadb:11", Entrypoint: official, Cmd: []string{"mariadbd"}}
	bitnami := l4Container{Name: "maria", Image: "bitnami/mariadb:11", Entrypoint: []string{"/opt/bitnami/scripts/mariadb/entrypoint.sh"}}
	mysql := l4Container{Name: "mysql", Image: "mysql:8.4", Entrypoint: official, Cmd: []string{"mysqld"}}
	full := maria
	full.Name, full.Mounts = "full", []l4Mount{{Dest: "/var/lib/mysql"}}
	moved := maria
	moved.Name, moved.Cmd, moved.Mounts = "moved", []string{"mariadbd", "--datadir=/data"}, []l4Mount{{Dest: "/data"}}
	client := l4Container{Name: "backup", Image: "mariadb:11", Entrypoint: []string{"/bin/bash", "-c"}, Cmd: []string{"sleep 60"}}
	for _, c := range []struct {
		name, engine string
		stack        []l4Container
		want         string
	}{
		{"postgres dump beside mariadb", "postgres", []l4Container{maria, pg}, "pg"},
		{"mariadb dump beside postgres", "mariadb", []l4Container{pg, maria}, "maria"},
		{"mysql dump into mariadb", "mysql", []l4Container{maria}, "maria"},
		{"unknown dump prefers postgres", "", []l4Container{maria, pg}, "pg"},
		{"unknown dump without postgres", "", []l4Container{maria}, "maria"},
		{"postgres dump without postgres", "postgres", []l4Container{maria}, ""},
		{"mariadb dump without mariadb", "mariadb", []l4Container{pg}, ""},
		{"image with its own entrypoint", "mariadb", []l4Container{bitnami}, ""},
		{"tool on the mariadb image", "mariadb", []l4Container{client, maria}, "maria"},
		{"mysql dump beside mariadb", "mysql", []l4Container{maria, mysql}, "mysql"},
		{"restored server beside an empty one", "mariadb", []l4Container{full, maria}, "maria"},
		{"restored server alone", "mariadb", []l4Container{full}, "full"},
		{"restored directory set by a flag", "mariadb", []l4Container{moved, maria}, "maria"},
		{"two empty servers", "mariadb", []l4Container{maria, {Name: "maria2", Image: "mariadb:10", Entrypoint: official}}, "error"},
	} {
		got := ""
		plan := &l4Plan{Containers: c.stack, Volumes: []*l4Volume{{Name: "v"}},
			mounts: map[string]map[string]string{"full": {"/var/lib/mysql": "v"}, "moved": {"/data": "v"}}}
		server, err := plan.dumpServer(&dumpCandidate{engine: c.engine})
		switch {
		case err != nil:
			got = "error"
		case server != nil:
			got = server.Name
		}
		if got != c.want {
			t.Errorf("%s: loaded into %q; want %q", c.name, got, c.want)
		}
	}
}

func TestUnappliedDump(t *testing.T) {
	const (
		unmapped = iota
		restored
		dropped
	)
	type mount struct {
		dest  string
		state int
	}
	type container struct {
		name, image string
		mounts      []mount
	}
	web := container{"web", "wordpress:6", []mount{{"/var/www/html", restored}}}
	cases := []struct {
		name       string
		containers []container
		wantFail   string // summary fragment; "" when the drill goes on
		wantNote   string // note fragment when the drill goes on; "" means "dump not needed"
	}{
		{"mariadb without its data", []container{web, {"db", "mariadb:11", []mount{{"/var/lib/mysql", unmapped}}}}, "it runs db (mariadb)", ""},
		{"postgres without its data", []container{web, {"db", "postgres:17", nil}}, "it runs db (postgres)", ""},
		{"mariadb with its data", []container{web, {"db", "mariadb:11", []mount{{"/var/lib/mysql", restored}}}}, "", ""},
		{"trailing slash", []container{{"db", "mysql:8.4", []mount{{"/var/lib/mysql/", restored}}}}, "", ""},
		{"dropped volume", []container{{"db", "mariadb:11", []mount{{"/var/lib/mysql", dropped}}}}, "it runs db (mariadb)", ""},
		{"other volume of the database", []container{{"db", "mariadb:11", []mount{{"/etc/mysql/conf.d", restored}, {"/var/lib/mysql-files", restored}}}}, "it runs db (mariadb)", ""},
		{"parent mount", []container{{"db", "bitnami/mariadb:11", []mount{{"/bitnami/mariadb", restored}}}}, "", ""},
		{"unmapped volume below a restored parent", []container{{"db", "mysql:8.4", []mount{{"/var/lib", restored}, {"/var/lib/mysql", unmapped}}}}, "it runs db (mysql)", ""},
		{"linuxserver mariadb", []container{{"db", "lscr.io/linuxserver/mariadb:latest", []mount{{"/config", restored}}}}, "", ""},
		{"percona mongodb", []container{{"db", "percona/percona-server-mongodb:7.0", []mount{{"/data/db", restored}}}}, "", ""},
		{"restored cache beside an empty database", []container{{"db", "mariadb:11", nil}, {"cache", "redis:7", []mount{{"/data", restored}}}}, "it runs db (mariadb), cache (redis)", ""},
		{"one of two databases restored", []container{{"db", "mariadb:11", nil}, {"docs", "mongo:7", []mount{{"/data/db", restored}}}}, "", ""},
		{"sqlite app with its data", []container{web}, "", "runs no database server"},
		{"sqlite app and cache with their data", []container{web, {"cache", "redis:7", []mount{{"/data", restored}}}}, "", "runs no database server"},
		{"sqlite app with only a dropped volume", []container{{"web", "vaultwarden/server:1", []mount{{"/data", dropped}}}}, "no volume was restored", ""},
		{"sqlite app with an unmapped volume", []container{{"web", "vaultwarden/server:1", []mount{{"/data", unmapped}}}}, "no volume was restored", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan := &l4Plan{mounts: map[string]map[string]string{}}
			for _, ct := range c.containers {
				plan.mounts[ct.name] = map[string]string{}
				pc := l4Container{Name: ct.name, Image: ct.image}
				for _, m := range ct.mounts {
					pc.Mounts = append(pc.Mounts, l4Mount{Dest: m.dest})
					if m.state == unmapped {
						continue
					}
					vol := &l4Volume{Name: ct.name + m.dest, dropped: m.state == dropped}
					plan.Volumes = append(plan.Volumes, vol)
					plan.mounts[ct.name][m.dest] = vol.Name
				}
				plan.Containers = append(plan.Containers, pc)
			}
			note, err := unappliedDump(plan, &dumpCandidate{path: "/srv/dumps/app.sql"})
			if c.wantFail == "" {
				want := []string{"dump not needed"}
				if c.wantNote != "" {
					want = []string{"dump not applied", c.wantNote}
				}
				for _, w := range want {
					if err != nil || !strings.Contains(note, w) {
						t.Fatalf("unappliedDump = %q, %v; want a note with %q and no failure", note, err, w)
					}
				}
				return
			}
			if err == nil || Classify(err) != FailRestore {
				t.Fatalf("unappliedDump error = %v; want %s", err, FailRestore)
			}
			if !strings.Contains(note, "dump not applied") {
				t.Errorf("note = %q", note)
			}
			for _, want := range []string{"/srv/dumps/app.sql", "no database server L4 can load it into", c.wantFail} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

func TestTarRewrite(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	write := func(name string, typ byte, body string, link string) {
		hdr := &tar.Header{Name: name, Typeflag: typ, Mode: 0o644, Size: int64(len(body)), Linkname: link}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("srv/data/a.txt", tar.TypeReg, "hello", "")
	write("srv/data/sub/", tar.TypeDir, "", "")
	write("srv/data/sub/b.txt", tar.TypeReg, "world", "")
	write("srv/data/link.txt", tar.TypeLink, "", "srv/data/a.txt")
	write("srv/elsewhere/c.txt", tar.TypeReg, "outside", "")
	tw.Close()

	out, counter := tarRewrite(bytes.NewReader(buf.Bytes()), "srv/data", 0)
	var names, links []string
	tr := tar.NewReader(out)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		if hdr.Typeflag == tar.TypeLink {
			links = append(links, hdr.Linkname)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"a.txt", "sub/", "sub/b.txt", "link.txt"}; !equalSlices(names, want) {
		t.Errorf("names = %v; want %v", names, want)
	}
	if want := []string{"a.txt"}; !equalSlices(links, want) {
		t.Errorf("hardlink targets = %v; want %v", links, want)
	}
	if counter.n() != int64(len("hello")+len("world")) {
		t.Errorf("counted bytes = %d", counter.n())
	}

	// The quota aborts the stream instead of filling the disk.
	out, counter = tarRewrite(bytes.NewReader(buf.Bytes()), "srv/data", 3)
	_, err := io.Copy(io.Discard, out)
	if err == nil || !counter.overQuota() {
		t.Errorf("quota: err=%v over=%v", err, counter.overQuota())
	}
}

func TestIsTarHeader(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "x", Size: 0, Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if !isTarHeader(buf.Bytes()) {
		t.Error("real tar header not recognized")
	}
	if isTarHeader([]byte("-- PostgreSQL database dump")) {
		t.Error("sql text misdetected as tar")
	}
	if isTarHeader(make([]byte, 100)) {
		t.Error("short buffer misdetected as tar")
	}
}

func TestHTTPStatusParse(t *testing.T) {
	// busybox wget -S writes status lines like these to stderr.
	out := "  HTTP/1.1 301 Moved Permanently\n  Location: /login\n  HTTP/1.1 200 OK\n  Content-Type: text/html\n"
	m := httpStatusRe.FindAllStringSubmatch(out, -1)
	if len(m) != 2 || m[len(m)-1][1] != "200" {
		t.Errorf("parsed %v", m)
	}
}

func TestSanitizeName(t *testing.T) {
	for in, want := range map[string]string{
		"web":       "web",
		"my app/2":  "my-app-2",
		"caché":     "cach-",
		"db_1.prod": "db_1.prod",
	} {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestL4BudgetDefaults(t *testing.T) {
	b := parseBudgets(nil, 4)
	if b.MaxWallClock != "45m" {
		t.Errorf("L4 wall clock = %s", b.MaxWallClock)
	}
	if b.MaxScratchMB != 20*1024 {
		t.Errorf("L4 scratch = %d", b.MaxScratchMB)
	}
}

func TestIsPostgresAndIdentity(t *testing.T) {
	pg := l4Container{Name: "db", Image: "postgres:16-alpine",
		Env: []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + l4Placeholder, "POSTGRES_USER=demo"}}
	if !pg.isPostgres() {
		t.Error("postgres image not detected")
	}
	if pg.pgUser() != "demo" || pg.pgDB() != "demoapp" {
		t.Errorf("identity = %s/%s", pg.pgUser(), pg.pgDB())
	}
	bare := l4Container{Name: "database", Image: "ghcr.io/x/custom:1"}
	if !bare.isPostgres() {
		t.Error("db-named service not detected")
	}
	if bare.pgUser() != "postgres" || bare.pgDB() != "postgres" {
		t.Errorf("defaults = %s/%s", bare.pgUser(), bare.pgDB())
	}
	web := l4Container{Name: "web", Image: "nginx:1.27"}
	if web.isPostgres() {
		t.Error("nginx misdetected as postgres")
	}
}

func TestIsPostgresIgnoresOtherEngines(t *testing.T) {
	cases := []struct {
		name, image string
		want        bool
	}{
		// Another engine keeps its identity whatever the service is called.
		{"db", "mariadb:11.4", false},
		{"db", "lscr.io/linuxserver/mariadb:latest", false},
		{"database", "mysql:8.4", false},
		{"db", "percona/percona-server:8.0", false},
		{"db", "mongo:7", false},
		{"pg", "redis:7-alpine", false},
		{"database", "valkey/valkey:8", false},
		// Name-based matching still covers custom postgres builds
		// (Immich's pgvecto-rs image is served as "database").
		{"database", "ghcr.io/x/custom:1", true},
		{"database", "tensorchord/pgvecto-rs:pg14-v0.2.0", true},
		{"db", "postgres:16-alpine", true},
		// The image wins over the name.
		{"cache", "postgres:16-alpine", true},
	}
	for _, c := range cases {
		ct := l4Container{Name: c.name, Image: c.image}
		if got := ct.isPostgres(); got != c.want {
			t.Errorf("isPostgres(%s, %s) = %v; want %v", c.name, c.image, got, c.want)
		}
	}
}

func TestRelaxesDBAuth(t *testing.T) {
	cases := []struct {
		name string
		ct   l4Container
		want bool
	}{
		{"official image, defaults observed as empty",
			l4Container{Name: "db", Image: "postgres:16-alpine"}, true},
		{"official image, defaults resolved from the image",
			l4Container{Name: "db", Image: "postgres:16-alpine", Entrypoint: []string{"docker-entrypoint.sh"}, Cmd: []string{"postgres"}}, true},
		{"custom server flags (Immich)",
			l4Container{Name: "database", Image: "tensorchord/pgvecto-rs:pg14-v0.2.0", Cmd: []string{"postgres", "-c", "shared_preload_libraries=vectors.so"}}, true},
		{"entrypoint wrapper named like the official one",
			l4Container{Name: "database", Image: "ghcr.io/immich-app/postgres:14", Entrypoint: []string{"/usr/local/bin/immich-docker-entrypoint.sh"}, Cmd: []string{"postgres"}}, true},
		{"dump sidecar on a postgres image",
			l4Container{Name: "dumper", Image: "postgres:16-alpine", Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"while true; do sleep 300; done"}}, false},
		{"exporter with its own entrypoint",
			l4Container{Name: "metrics", Image: "quay.io/prometheuscommunity/postgres-exporter:v0.15.0", Entrypoint: []string{"/bin/postgres_exporter"}}, false},
		{"non-postgres command",
			l4Container{Name: "db", Image: "postgres:16-alpine", Cmd: []string{"pg_dump", "-h", "x"}}, false},
		{"bare server flags",
			l4Container{Name: "db", Image: "postgres:16-alpine", Entrypoint: []string{"docker-entrypoint.sh"}, Cmd: []string{"-c", "max_connections=200"}}, true},
		{"bare flags of a tool with its own entrypoint",
			l4Container{Name: "metrics", Image: "quay.io/prometheuscommunity/postgres-exporter:v0.15.0", Entrypoint: []string{"/bin/postgres_exporter"}, Cmd: []string{"--log.level=debug"}}, false},
		{"bare flags with an unknown entrypoint",
			l4Container{Name: "metrics", Image: "quay.io/prometheuscommunity/postgres-exporter:v0.15.0", Cmd: []string{"--log.level=debug"}}, false},
		{"shell on the official entrypoint",
			l4Container{Name: "db", Image: "postgres:16-alpine", Entrypoint: []string{"docker-entrypoint.sh"}, Cmd: []string{"bash"}}, false},
		{"other engine named db",
			l4Container{Name: "db", Image: "mariadb:11.4"}, false},
		{"web server",
			l4Container{Name: "web", Image: "nginx:1.27"}, false},
	}
	for _, c := range cases {
		if got := c.ct.relaxesDBAuth(); got != c.want {
			t.Errorf("%s: relaxesDBAuth() = %v; want %v", c.name, got, c.want)
		}
	}
}

func TestSpecInstallsDrillHBA(t *testing.T) {
	plan := &l4Plan{mounts: map[string]map[string]string{}}
	drill := append([]string{"-c", "hba_file=" + drillHBAPath}, drillLogFlags...)

	db := l4Container{Name: "db", Image: "postgres:16-alpine"}
	if got, want := db.spec("rf-drill-l4-x", "n", plan).Cmd, append([]string{"postgres"}, drill...); !equalSlices(got, want) {
		t.Errorf("empty command: cmd = %v; want %v", got, want)
	}

	immich := l4Container{Name: "database", Image: "tensorchord/pgvecto-rs:pg14-v0.2.0",
		Cmd: []string{"postgres", "-c", "shared_preload_libraries=vectors.so"}}
	want := append([]string{"postgres", "-c", "shared_preload_libraries=vectors.so"}, drill...)
	if got := immich.spec("rf-drill-l4-x", "n", plan).Cmd; !equalSlices(got, want) {
		t.Errorf("custom flags: cmd = %v; want %v", got, want)
	}
	if len(immich.Cmd) != 3 {
		t.Errorf("spec mutated the observed command: %v", immich.Cmd)
	}

	flags := l4Container{Name: "db", Image: "postgres:16-alpine",
		Entrypoint: []string{"docker-entrypoint.sh"}, Cmd: []string{"-c", "max_connections=200"}}
	want = append([]string{"-c", "max_connections=200"}, drill...)
	if got := flags.spec("rf-drill-l4-x", "n", plan).Cmd; !equalSlices(got, want) {
		t.Errorf("bare flags: cmd = %v; want %v", got, want)
	}

	dumper := l4Container{Name: "dumper", Image: "postgres:16-alpine",
		Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"while true; do sleep 300; done"}}
	if got := dumper.spec("rf-drill-l4-x", "n", plan).Cmd; !equalSlices(got, dumper.Cmd) {
		t.Errorf("sidecar command changed: %v", got)
	}
}

func TestDrillHBAArchive(t *testing.T) {
	raw, err := drillHBAArchive([]netip.Addr{netip.MustParseAddr("172.25.0.1"), netip.MustParseAddr("fd00:dead::1")})
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	type entry struct {
		mode int64
		typ  byte
		body string
	}
	got := map[string]entry{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = entry{mode: hdr.Mode, typ: hdr.Typeflag, body: string(body)}
	}
	dir, ok := got["rf-drill/"]
	if !ok || dir.typ != tar.TypeDir || dir.mode != 0o755 {
		t.Errorf("rf-drill/ entry = %+v (present %v); want a 0755 directory", dir, ok)
	}
	file, ok := got["rf-drill/pg_hba.conf"]
	if !ok || file.typ != tar.TypeReg || file.mode != 0o644 {
		t.Fatalf("rf-drill/pg_hba.conf entry = %+v (present %v); want a 0644 file", file, ok)
	}
	// pg_hba.conf takes the first matching line: the gateway rejects
	// must come before the sandbox trust, and nothing may trust "all".
	want := "local all all trust\n" +
		"host  all all 172.25.0.1/32 reject\n" +
		"host  all all fd00:dead::1/128 reject\n" +
		"host  all all samenet trust\n"
	if !strings.HasSuffix(file.body, want) {
		t.Errorf("pg_hba.conf rules =\n%s\nwant them to end with\n%s", file.body, want)
	}
	if strings.Contains(file.body, "all all all") {
		t.Errorf("pg_hba.conf trusts every address:\n%s", file.body)
	}
	if _, err := drillHBAArchive(nil); err == nil {
		t.Error("drillHBAArchive(nil) succeeded; without a gateway to reject the host could log in")
	}
}

// --- integration: full resurrection against the local daemon ---------------

// nginxTestImage pins the web half of the L4 fixture stack (multi-arch
// index digest of nginx:1.27-alpine, resolved 2026-07-22).
const nginxTestImage = "nginx@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10"

// l4Node is one observed container of an L4 integration fixture.
type l4Node struct {
	key       string         // natural key, e.g. "e1/container/demo/db/1"
	attrs     map[string]any // collector-shaped attributes
	dependsOn []string       // natural keys this container depends on
}

// newL4Fixture is the shared L4 integration fixture: it writes files
// (paths relative to <tmp>/lab), snapshots the lab into a fresh restic
// repo, records nodes(lab) as the members of service "demo" with their
// compose dependencies, confirms a backup mapping for each lab-relative
// path in mapped, and returns the harness. It skips without restic.
func newL4Fixture(t *testing.T, files map[string]string, nodes func(lab string) []l4Node, mapped []string) *harness {
	t.Helper()
	return newL4FixtureWith(t, func(lab string) {
		for name, content := range files {
			p := filepath.Join(lab, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}, nodes, mapped)
}

// newL4FixtureWith is newL4Fixture for a lab that plain files cannot
// describe (a real postgres data directory): prepare fills lab before
// it is snapshotted.
func newL4FixtureWith(t *testing.T, prepare func(lab string), nodes func(lab string) []l4Node, mapped []string) *harness {
	t.Helper()
	bin, err := restic.ResolveBinary("")
	if err != nil {
		t.Skipf("restic unavailable (run `make tools`): %v", err)
	}

	dir := t.TempDir()
	repoPath := filepath.Join(dir, "repo")
	lab := filepath.Join(dir, "lab")
	prepare(lab)
	env := append(os.Environ(),
		"RESTIC_REPOSITORY="+repoPath,
		"RESTIC_PASSWORD=correct-repo-password",
		"RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"))
	for _, args := range [][]string{{"init"}, {"backup", "--tag", "lab", lab}} {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, out)
		}
	}
	return newL4RepoHarness(t, dir, lab, backup.KindRestic, repoPath, nodes, mapped)
}

// newL4RepoHarness is the harness over an existing repository of any kind,
// opened with "correct-repo-password", that holds a snapshot of lab.
func newL4RepoHarness(t *testing.T, dir, lab, kind, repoPath string, nodes func(lab string) []l4Node, mapped []string) *harness {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}
	g := graph.New(st)

	ts := store.Now()
	fixture := nodes(lab)
	ids := map[string]string{}
	var memberIDs []string
	for _, n := range fixture {
		id, err := g.UpsertNode(ts, graph.KindContainer, n.key, "docker:e1", n.attrs)
		if err != nil {
			t.Fatal(err)
		}
		ids[n.key] = id
		memberIDs = append(memberIDs, id)
	}
	for _, n := range fixture {
		for _, dep := range n.dependsOn {
			if err := g.UpsertEdge(ts, graph.EdgeInput{
				Src: ids[n.key], Dst: ids[dep], Kind: "DEPENDS_ON", Provenance: "observed",
				Source: "docker:e1", Confidence: 1.0, RuleID: "docker.compose.depends_on",
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	svc, _, err := st.EnsureServiceAuto("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(svc.ID, memberIDs); err != nil {
		t.Fatal(err)
	}

	repo, err := st.CreateBackupRepo(kind, repoPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Encrypt([]byte("correct-repo-password"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecret(repo.PasswordSecret, ct); err != nil {
		t.Fatal(err)
	}
	col := resticcol.New(st, g, box, tools.New(st, dir).Lister, slog.New(slog.DiscardHandler))
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatalf("%s collector: %v", kind, err)
	}

	for _, rel := range mapped {
		subject := mapping.Subject{RepoID: repo.ID, Path: filepath.Join(lab, rel)}.String()
		if err := st.CreateAssertedMapping(svc.ID, "backup_path", subject, "test fixture"); err != nil {
			t.Fatal(err)
		}
	}

	engine := NewEngine(st, g, box, nopBus{}, dir, slog.New(slog.DiscardHandler))
	engine.SetRefresher(col)
	engine.settle = time.Second
	return &harness{st: st, g: g, box: box, engine: engine, svcID: svc.ID, repoID: repo.ID, dir: dir}
}

// newL4Harness builds a two-container "production" fixture (nginx
// serving a mapped html directory, postgres whose data arrives via a
// mapped dump directory) with real snapshots behind confirmed
// mappings, exactly the demo-lab shape.
func newL4Harness(t *testing.T) *harness {
	t.Helper()
	files := map[string]string{
		"html/index.html":       "<h1>demo</h1>",
		"html/drill-proof.html": "<p>resurrected</p>",
		"dumps/demoapp.sql":     fixtureDump,
	}
	nodes := func(lab string) []l4Node {
		return []l4Node{
			{
				key: "e1/container/demo/web/1",
				attrs: map[string]any{
					"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": nginxTestImage,
					"state": "running", "compose_project": "demo", "compose_service": "web",
					"env": []string{"TZ=Etc/UTC"},
					"mounts": []map[string]any{
						{"type": "bind", "source": filepath.Join(lab, "html"), "destination": "/usr/share/nginx/html", "rw": false},
					},
					"ports": []map[string]any{{"proto": "tcp", "container_port": 80, "host_ip": "127.0.0.1", "host_port": 8090}},
				},
				dependsOn: []string{"e1/container/demo/db/1"},
			},
			{
				key: "e1/container/demo/db/1",
				attrs: map[string]any{
					"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
					"state": "running", "compose_project": "demo", "compose_service": "db",
					"env": []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
					"mounts": []map[string]any{
						{"type": "volume", "name": "demo_pgdata", "source": "/var/lib/docker/volumes/demo_pgdata/_data",
							"destination": "/var/lib/postgresql/data", "rw": true},
					},
					"ports": []map[string]any{{"proto": "tcp", "container_port": 5432}},
				},
			},
		}
	}
	return newL4Fixture(t, files, nodes, []string{"html", "dumps"})
}

func l4ProbeLib(t *testing.T, sqlExpect, httpPath string) *probe.Library {
	t.Helper()
	dir := t.TempDir()
	spec := `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: l4-fixture
match:
  images: ["nginx*"]
restore:
  order: [db, web]
checks:
  - name: proof-page
    http: { path: ` + httpPath + `, expect_status: 200 }
  - name: rows
    sql: { engine: postgres, query: "SELECT count(*) FROM items", expect: "` + sqlExpect + `" }
success: all
`
	if err := os.WriteFile(dir+"/l4.yaml", []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err := probe.LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func TestL4FullResurrectionPasses(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4Harness(t)
	h.engine.SetProbes(l4ProbeLib(t, "> 0", "/drill-proof.html"))

	danglingBefore := danglingVolumes(t, docker)
	run := h.runDrill(t, 4)
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["containers_started"].(float64) != 2 {
		t.Errorf("containers_started = %v", metrics["containers_started"])
	}
	if metrics["volumes_restored"].(float64) != 1 {
		t.Errorf("volumes_restored = %v", metrics["volumes_restored"])
	}
	if metrics["bytes_restored"].(float64) == 0 {
		t.Error("no bytes restored")
	}
	if metrics["dump_format"] != "sql" {
		t.Errorf("dump_format = %v", metrics["dump_format"])
	}
	if metrics["evidence_level"] != evidenceProbe || !strings.Contains(run.Summary, "app probe: web (spec l4-fixture)") {
		t.Errorf("evidence = %v, summary %q; want the app's probe spec", metrics["evidence_level"], run.Summary)
	}
	if metrics["spec"] != "l4-fixture" {
		t.Errorf("spec = %v", metrics["spec"])
	}
	if run.RTOms == nil || *run.RTOms == 0 {
		t.Error("no measured RTO")
	}

	transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	text := string(transcript)
	for _, want := range []string{"boot:db", "boot:web", "check:proof-page", "check:rows", "POSTGRES_PASSWORD"} {
		if !strings.Contains(text, want) {
			t.Errorf("transcript missing %q", want)
		}
	}
	// The database must boot before the app that depends on it.
	if strings.Index(text, "boot:db") > strings.Index(text, "boot:web") {
		t.Error("boot order: web before db")
	}
	if strings.Contains(text, "correct-repo-password") {
		t.Fatal("transcript leaks the repo password")
	}

	// The recovery closure report ships in the bundle. The fixture's
	// pgdata volume is unbacked but rebuilt from the dump (a note, not a
	// blocker), and POSTGRES_PASSWORD is in no backup (a gap).
	closureText, err := ReadBundleFile(run.EvidencePath, "closure.txt")
	if err != nil {
		t.Fatalf("no closure report: %v", err)
	}
	if !strings.Contains(string(closureText), "POSTGRES_PASSWORD") {
		t.Errorf("closure.txt does not list the missing secret:\n%s", closureText)
	}
	if metrics["closure_blockers"] != float64(0) {
		t.Errorf("closure_blockers = %v; want 0\n%s", metrics["closure_blockers"], closureText)
	}
	if gaps, _ := metrics["closure_gaps"].(float64); gaps < 1 {
		t.Errorf("closure_gaps = %v; want at least 1\n%s", metrics["closure_gaps"], closureText)
	}

	// Zero-leak: the whole sandbox must be gone.
	left, err := docker.RemoveDrillObjects(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("leak check: %d drill objects remained after L4", left)
	}
	// Images that declare VOLUME (postgres does) get an anonymous volume
	// for every unmapped declared path; it must go with its container.
	if after := danglingVolumes(t, docker); after != danglingBefore {
		t.Errorf("leak check: %d anonymous volumes left behind by L4", after-danglingBefore)
	}
}

// danglingVolumes counts volumes no container references.
func danglingVolumes(t *testing.T, docker *DockerRunner) int {
	t.Helper()
	res, err := docker.cli.VolumeList(context.Background(), client.VolumeListOptions{
		Filters: client.Filters{"dangling": {"true": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return len(res.Items)
}

func TestL4FailedChecksAreProbeFailure(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4Harness(t)
	// Both checks fail: the page does not exist, the fixture has 3 rows.
	h.engine.SetProbes(l4ProbeLib(t, "> 100000", "/definitely-not-there.html"))

	run := h.runDrill(t, 4)
	if run.Status != "failed" || run.FailureKind != FailProbe {
		t.Fatalf("L4 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailProbe, run.Summary)
	}
	if _, err := ReadBundleFile(run.EvidencePath, "closure.json"); err != nil {
		t.Errorf("failed drill has no closure report: %v", err)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

func TestL4UnpullableImageIsStartFailure(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	// The v0.1 harness fixture pins a digest that exists nowhere.
	h := newHarness(t, "correct-repo-password", nil)
	run := h.runDrill(t, 4)
	if run.Status != "failed" || run.FailureKind != FailStart {
		t.Fatalf("L4 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailStart, run.Summary)
	}
	left, err := docker.RemoveDrillObjects(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("leak check: %d drill objects remained", left)
	}
}

// TestL4UnappliedDumpIsRestoreFailure rehearses a dump-only backup of a
// stack whose database is not postgres. The database container runs nginx
// under a mariadb image name: the verdict rests on the observed image and
// mounts, so the stand-in only has to start.
func TestL4UnappliedDumpIsRestoreFailure(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4Fixture(t, map[string]string{
		"html/index.html": "<h1>installer</h1>",
		"dumps/app.sql":   "CREATE TABLE posts (id int);\n",
	}, func(lab string) []l4Node {
		return []l4Node{
			{
				key: "e1/container/demo/web/1",
				attrs: map[string]any{
					"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": nginxTestImage,
					"state": "running", "compose_project": "demo", "compose_service": "web",
					"mounts": []map[string]any{
						{"type": "bind", "source": filepath.Join(lab, "html"), "destination": "/usr/share/nginx/html"},
					},
					"ports": []map[string]any{{"proto": "tcp", "container_port": 80}},
				},
				dependsOn: []string{"e1/container/demo/db/1"},
			},
			{
				key: "e1/container/demo/db/1",
				attrs: map[string]any{
					"name": "demo-db-1", "image": "mariadb:11.4", "repo_digest": nginxTestImage,
					"state": "running", "compose_project": "demo", "compose_service": "db",
					"mounts": []map[string]any{
						{"type": "volume", "name": "demo_db", "source": "/var/lib/docker/volumes/demo_db/_data",
							"destination": "/var/lib/mysql", "rw": true},
					},
					"ports": []map[string]any{{"proto": "tcp", "container_port": 80}},
				},
			},
		}
	}, []string{"html", "dumps"})

	run := h.runDrill(t, 4)
	if run.Status != "failed" || run.FailureKind != FailRestore {
		t.Fatalf("L4 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailRestore, run.Summary)
	}
	for _, want := range []string{"/dumps/app.sql", "no database server L4 can load it into", "db (mariadb)"} {
		if !strings.Contains(run.Summary, want) {
			t.Errorf("summary %q does not mention %q", run.Summary, want)
		}
	}
	transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(transcript), "dump not applied") {
		t.Errorf("transcript has no unapplied dump step:\n%s", transcript)
	}
}

func TestL4WithoutMappingIsSnapshotMissing(t *testing.T) {
	h := newL4Harness(t)
	svc, _, err := h.st.EnsureServiceAuto("lonely-service")
	if err != nil {
		t.Fatal(err)
	}
	d, err := h.st.CreateDrill(svc.ID, 4, DefaultSchedule(4), nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")
	runs, _ := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if len(runs) != 1 || runs[0].FailureKind != FailSnapshotMissing {
		t.Fatalf("unmapped L4 = %+v; want %s", runs, FailSnapshotMissing)
	}
}

// fixtureDumpall is the part of a pg_dumpall that breaks placeholder
// credentials: CREATE ROLE fails on the existing role (psql carries on,
// as with any real dumpall) and ALTER ROLE resets the role's password
// to its production value, which the drill can never know.
const fixtureDumpall = `--
-- PostgreSQL database cluster dump (fixture)
--
SET default_transaction_read_only = off;
CREATE ROLE demo;
ALTER ROLE demo WITH LOGIN PASSWORD 'production-only-password';
CREATE TABLE items (id integer PRIMARY KEY, label text);
INSERT INTO items VALUES (1, 'anchor'), (2, 'buoy'), (3, 'keel');
`

// newL4AuthHarness is a stack whose app logs into postgres over TCP with
// a password, the way real apps do: a pg_dumpall-style dump plus an
// "app" container (the postgres image, for its psql) that queries the
// database through a DSN whose password the collector redacted, exits
// if that fails, and keeps checking through its healthcheck. The app logs
// the server's hba_file and max_connections; dbCmd is the database's
// observed command, nil for the image default, and port where it listens.
func newL4AuthHarness(t *testing.T, dbCmd []string, port string) *harness {
	t.Helper()
	files := map[string]string{"dumps/all.sql": fixtureDumpall}
	dsn := "postgres://demo:" + secret.Redacted + "@db:" + port + "/demoapp"
	nodes := func(string) []l4Node {
		return []l4Node{
			{
				key: "e1/container/demo/db/1",
				attrs: map[string]any{
					"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
					"state": "running", "compose_project": "demo", "compose_service": "db",
					"cmd": dbCmd,
					"env": []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
					"mounts": []map[string]any{
						{"type": "volume", "name": "demo_pgdata", "source": "/var/lib/docker/volumes/demo_pgdata/_data",
							"destination": "/var/lib/postgresql/data", "rw": true},
					},
					"ports": []map[string]any{{"proto": "tcp", "container_port": 5432}},
				},
			},
			{
				key: "e1/container/demo/app/1",
				attrs: map[string]any{
					"name": "demo-app-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
					"state": "running", "compose_project": "demo", "compose_service": "app",
					"env":        []string{"DATABASE_URL=" + dsn},
					"entrypoint": []string{"/bin/sh", "-c"},
					"cmd": []string{`psql "$DATABASE_URL" -tAc 'SELECT count(*) FROM items' && ` +
						`psql "$DATABASE_URL" -tAc "SELECT current_setting('hba_file'), current_setting('max_connections')" && exec sleep 2147483647`},
					"has_healthcheck":  true,
					"healthcheck_test": `CMD-SHELL psql "$DATABASE_URL" -tAc 'SELECT 1'`,
				},
				dependsOn: []string{"e1/container/demo/db/1"},
			},
		}
	}
	return newL4Fixture(t, files, nodes, []string{"dumps"})
}

// TestL4AppAuthenticatesAfterDumpall is the regression test for the
// placeholder-credential defect: a dump (or a restored data dir) brings
// the role's production password back, the app keeps the placeholder,
// and without drill-side auth relaxation the app can never log in.
func TestL4AppAuthenticatesAfterDumpall(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	for _, c := range []struct {
		name           string
		dbCmd          []string
		port           string
		maxConnections string
	}{
		{"image default command", nil, "5432", "100"},
		{"bare server flags", []string{"-c", "max_connections=200"}, "5432", "200"},
		{"moved port", []string{"-p", "5433"}, "5433", "100"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newL4AuthHarness(t, c.dbCmd, c.port)
			run := h.runDrill(t, 4)
			if run.Status != "passed" {
				t.Fatalf("L4 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
			}
			var metrics map[string]any
			if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
				t.Fatal(err)
			}
			relaxed, _ := metrics["db_auth_relaxed"].([]any)
			if len(relaxed) != 1 || relaxed[0] != "db" {
				t.Errorf("db_auth_relaxed = %v; want [db] (the app container must keep its own auth)", metrics["db_auth_relaxed"])
			}
			if !strings.Contains(bundleText(t, &run, "transcript.jsonl"), `"step":"auth"`) {
				t.Error("transcript has no auth step: the relaxation must be on the record")
			}
			if got, want := bundleText(t, &run, "logs-app.txt"), drillHBAPath+"|"+c.maxConnections; !strings.Contains(got, want) {
				t.Errorf("server settings seen by the app:\n%s\nwant %s", got, want)
			}
			left, err := docker.RemoveDrillObjects(context.Background(), 0)
			if err != nil {
				t.Fatal(err)
			}
			if left != 0 {
				t.Errorf("leak check: %d drill objects remained after L4", left)
			}
		})
	}
}

// TestDrillHBARejectsHost proves the drill pg_hba.conf trusts the sandbox
// and never the drill host: the host reaches an internal network through
// its gateway address, so a psql run with host networking must be
// refused by pg_hba whatever password it sends.
func TestDrillHBARejectsHost(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not on PATH")
	}
	ctx := context.Background()
	if err := docker.EnsureImage(ctx, DefaultPostgresImage); err != nil {
		t.Fatal(err)
	}
	base := DrillPrefix + "hba-" + strconv.Itoa(os.Getpid())
	netName := base + "-net"
	if _, err := docker.CreateNetwork(ctx, netName); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := docker.RemoveNetwork(ctx, netName); err != nil {
			t.Errorf("remove network: %v", err)
		}
	}()

	ct := l4Container{Name: "db", Image: "postgres:16-alpine", RepoDigest: DefaultPostgresImage,
		Env: []string{"POSTGRES_USER=demo", "POSTGRES_PASSWORD=production-only-password"}}
	id, err := docker.CreateContainer(ctx, ct.spec(base, netName, &l4Plan{mounts: map[string]map[string]string{}}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := docker.RemoveContainer(ctx, id); err != nil {
			t.Errorf("remove container: %v", err)
		}
	}()
	gateways, err := docker.NetworkGateways(ctx, netName)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := drillHBAArchive(gateways)
	if err != nil {
		t.Fatal(err)
	}
	if err := docker.CopyTarTo(ctx, id, "/", bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	if err := docker.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := waitPostgresReady(ctx, docker, id, "demo", "demo", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	ip, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id).Output()
	if err != nil {
		t.Fatal(err)
	}
	host := exec.Command("docker", "run", "--rm", "--network", "host",
		"--name", base+"-host", "--label", DrillLabel+"=true",
		"-e", "PGPASSWORD=wrong", "-e", "PGCONNECT_TIMEOUT=5", DefaultPostgresImage,
		"psql", "-h", strings.TrimSpace(string(ip)), "-U", "demo", "-d", "demo", "-tAc", "SELECT 1")
	out, err := host.CombinedOutput()
	t.Logf("host psql: err=%v\n%s", err, out)
	if err == nil {
		t.Fatalf("the drill host logged in to the relaxed server with a wrong password")
	}
	if !strings.Contains(string(out), "pg_hba.conf rejects connection") {
		t.Fatalf("host connection was not refused by pg_hba (the test proves nothing unless it reached the server)")
	}
}

// TestWaitL4ReadyOutlastsPostgresInit holds the image's init phase open
// while the container already gives its readiness signal: L4 must wait for
// the server that replaces the temporary one, whatever its port.
func TestWaitL4ReadyOutlastsPostgresInit(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	ctx := context.Background()
	if err := docker.EnsureImage(ctx, DefaultPostgresImage); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	for i, c := range []struct {
		name       string
		healthTest []string
		cmd        []string
		wantPort   string
	}{
		{"healthcheck", []string{"CMD-SHELL", "pg_isready -U demo"}, nil, "5432"},
		{"no signal", nil, []string{"postgres"}, "5432"},
		{"port flag", nil, []string{"postgres", "-p", "5433"}, "5433"},
		{"flags only", nil, []string{"-c", "port=5433"}, "5433"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ct := l4Container{
				Name: "db", Image: "postgres:16-alpine", RepoDigest: DefaultPostgresImage,
				Env:        []string{"POSTGRES_USER=demo", "POSTGRES_PASSWORD=x"},
				Cmd:        c.cmd,
				HealthTest: c.healthTest,
			}
			id, err := docker.CreateContainer(ctx, ContainerSpec{
				Name:  DrillPrefix + "l4init-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(i),
				Image: ct.imageRef(), Env: ct.Env, Cmd: ct.Cmd, HealthTest: ct.HealthTest,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := docker.RemoveContainer(ctx, id); err != nil {
					t.Errorf("remove container: %v", err)
				}
			}()
			if err := docker.CopyTarTo(ctx, id, "/docker-entrypoint-initdb.d", bytes.NewReader(initGateArchive(t))); err != nil {
				t.Fatal(err)
			}
			if err := docker.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}

			// The gate holds the temporary server up; a healthcheck without
			// an interval first runs after 30 seconds.
			signalled := false
			for deadline := time.Now().Add(90 * time.Second); !signalled && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				_, health, err := docker.ContainerState(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				_, code, err := docker.Exec(ctx, id, []string{"pg_isready", "-p", "5432"}, nil, nil)
				signalled = err == nil && code == 0 && (len(c.healthTest) == 0 || health == "healthy")
			}
			if !signalled {
				t.Fatalf("no readiness signal during init:\n%s", docker.LogsTail(ctx, id, "40"))
			}
			short, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			if err := e.waitL4Ready(short, docker, "", ct, id, nil); err == nil {
				t.Fatal("reported ready while the init phase was still running")
			}

			if out, code, err := docker.Exec(ctx, id, []string{"touch", "/tmp/release"}, nil, nil); err != nil || code != 0 {
				t.Fatalf("release init: exit %d, %v (%s)", code, err, out)
			}
			if err := e.waitL4Ready(ctx, docker, "", ct, id, nil); err != nil {
				t.Fatalf("final server: %v\n%s", err, docker.LogsTail(ctx, id, "40"))
			}
			if out, code, err := docker.Exec(ctx, id, []string{"pg_isready", "-h", "127.0.0.1", "-p", c.wantPort}, nil, nil); err != nil || code != 0 {
				t.Errorf("tcp %s after ready: exit %d, %v (%s)", c.wantPort, code, err, out)
			}
		})
	}
}

// TestWaitL4ReadyIgnoresPostgresTools starts containers of a postgres
// image that run no server: staying up is all L4 may ask of them.
func TestWaitL4ReadyIgnoresPostgresTools(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	ctx := context.Background()
	if err := docker.EnsureImage(ctx, DefaultPostgresImage); err != nil {
		t.Fatal(err)
	}
	for i, ct := range []l4Container{
		{Name: "dumper", Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"exec sleep 300"}},
		{Name: "job", Cmd: []string{"sleep", "300"}},
		{Name: "flags", Entrypoint: []string{"tail"}, Cmd: []string{"-f", "/dev/null"}},
	} {
		ct.Image, ct.RepoDigest = "postgres:16-alpine", DefaultPostgresImage
		id, err := docker.CreateContainer(ctx, ContainerSpec{
			Name:  DrillPrefix + "l4tool-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(i),
			Image: ct.imageRef(), Entrypoint: ct.Entrypoint, Cmd: ct.Cmd,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup(func(c context.Context) error { return docker.RemoveContainer(c, id) })
		if err := docker.StartContainer(ctx, id); err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := (&Engine{}).waitL4Ready(short, docker, "", ct, id, nil); err != nil {
			t.Errorf("%s: %v", ct.Name, err)
		}
		cancel()
	}
}

func TestIsLastingPostgres(t *testing.T) {
	pidFile := func(pid, listen, status string) string {
		return pid + "\n/var/lib/postgresql/data\n1700000000\n5432\n/run/postgresql\n" + listen + "\n        1         4\n" + status + "\n"
	}
	cases := []struct {
		name, comm, pidFile string
		want                bool
	}{
		{"initdb, no server", "bash", "", false},
		{"temporary server", "bash", pidFile("42", "", "ready   "), false},
		{"temporary server stopping", "bash", pidFile("42", "", "stopping"), false},
		{"final server starting", "postgres", pidFile("1", "*", "starting"), false},
		{"final server", "postgres", pidFile("1", "*", "ready   "), true},
		{"final server, socket only", "postgres", pidFile("1", "", "ready   "), true},
		{"final server, data outside PGDATA", "postgres", "", true},
		{"final server under a wrapper", "tini", pidFile("7", "*", "ready   "), true},
		{"PostgreSQL 9.6 has no status line", "postgres", "1\n/var/lib/postgresql/data\n1700000000\n5432\n/run/postgresql\n*\n  1  4\n", true},
	}
	for _, c := range cases {
		if got := isLastingPostgres(c.comm, c.pidFile); got != c.want {
			t.Errorf("%s: isLastingPostgres() = %v; want %v", c.name, got, c.want)
		}
	}
}
