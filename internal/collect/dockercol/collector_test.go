// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// fixtureSnapshot models a small Immich-style stack. Rebuilt on every call
// because Run mutates the snapshot in place (redaction).
func fixtureSnapshot(includeRedis bool) *Snapshot {
	containers := []ContainerInfo{
		{
			ID: "c1", Name: "immich-server-1", Image: "ghcr.io/immich-app/immich-server:v1.99",
			ImageID: "sha256:aaa", RepoDigest: "ghcr.io/immich-app/immich-server@sha256:aaa",
			State: "running", Status: "Up 2 days", RestartPolicy: "unless-stopped",
			ComposeProject: "immich", ComposeService: "immich-server", ComposeNumber: "1",
			ComposeDependsOn: []string{"database", "redis"},
			Env: []EnvVar{
				{Name: "DB_URL", Value: "postgres://immich:sup3rs3cret@database:5432/immich"},
				{Name: "REDIS_HOSTNAME", Value: "redis"},
				{Name: "POSTGRES_PASSWORD", Value: "sup3rs3cret"},
				{Name: "TZ", Value: "Etc/UTC"},
			},
			Labels: map[string]string{
				"com.docker.compose.project": "immich",
				"com.docker.compose.service": "immich-server",
			},
			Mounts: []MountInfo{
				{Type: "volume", Name: "immich_upload", Source: "immich_upload", Destination: "/usr/src/app/upload", RW: true},
				{Type: "bind", Source: "/etc/localtime", Destination: "/etc/localtime", RW: false},
			},
			Networks: []ContainerNetwork{{Name: "immich_default", Aliases: []string{"immich-server"}}},
			Ports:    []PortInfo{{Proto: "tcp", ContainerPort: 2283, HostIP: "0.0.0.0", HostPort: 2283}},
		},
		{
			ID: "c2", Name: "immich-db-1", Image: "postgres:16",
			ImageID: "sha256:bbb", State: "running", Status: "Up 2 days",
			ComposeProject: "immich", ComposeService: "database", ComposeNumber: "1",
			Env:      []EnvVar{{Name: "POSTGRES_PASSWORD", Value: "sup3rs3cret"}},
			Networks: []ContainerNetwork{{Name: "immich_default", Aliases: []string{"database", "db"}}},
			Mounts:   []MountInfo{{Type: "volume", Name: "immich_pgdata", Source: "immich_pgdata", Destination: "/var/lib/postgresql/data", RW: true}},
		},
	}
	if includeRedis {
		containers = append(containers, ContainerInfo{
			ID: "c3", Name: "immich-redis-1", Image: "redis:7",
			ImageID: "sha256:ccc", State: "running",
			ComposeProject: "immich", ComposeService: "redis", ComposeNumber: "1",
			Networks: []ContainerNetwork{{Name: "immich_default", Aliases: []string{"redis"}}},
		})
	}
	return &Snapshot{
		EngineID:   "engine-1",
		Host:       HostInfo{ID: "engine-1", Name: "lab-host", ServerVersion: "29.0", OS: "linux", Arch: "x86_64", NCPU: 8, MemBytes: 1 << 34},
		Containers: containers,
		Volumes: []VolumeInfo{
			{Name: "immich_upload", Driver: "local", Mountpoint: "/var/lib/docker/volumes/immich_upload/_data"},
			{Name: "immich_pgdata", Driver: "local", Mountpoint: "/var/lib/docker/volumes/immich_pgdata/_data"},
		},
		Networks: []NetworkInfo{{ID: "n1", Name: "immich_default", Driver: "bridge"}},
	}
}

func TestInferDependencies(t *testing.T) {
	snap := fixtureSnapshot(true)
	edges := inferDependencies(snap)

	type key struct{ src, dst, rule string }
	got := map[key]InferredEdge{}
	for _, e := range edges {
		got[key{e.SrcNK, e.DstNK, e.RuleID}] = e
	}

	server := "engine-1/container/immich/immich-server/1"
	db := "engine-1/container/immich/database/1"
	redis := "engine-1/container/immich/redis/1"

	if _, ok := got[key{server, db, "docker.compose.depends_on"}]; !ok {
		t.Error("missing depends_on edge server→database")
	}
	if _, ok := got[key{server, redis, "docker.compose.depends_on"}]; !ok {
		t.Error("missing depends_on edge server→redis")
	}
	envDB, ok := got[key{server, db, "infer.env-hostname"}]
	if !ok {
		t.Fatal("missing env-hostname edge server→database")
	}
	if strings.Contains(envDB.Explanation, "sup3rs3cret") {
		t.Errorf("explanation leaks a credential: %s", envDB.Explanation)
	}
	if !strings.Contains(envDB.Explanation, "database") {
		t.Errorf("explanation should name the resolved host: %s", envDB.Explanation)
	}
	if _, ok := got[key{server, redis, "infer.env-hostname"}]; !ok {
		t.Error("missing env-hostname edge server→redis (REDIS_HOSTNAME)")
	}

	for k := range got {
		if k.src == k.dst {
			t.Errorf("self-edge inferred: %+v", k)
		}
		if k.src == db && k.dst == server {
			t.Errorf("reversed dependency inferred: %+v", k)
		}
	}
}

func TestRedactSnapshot(t *testing.T) {
	snap := fixtureSnapshot(true)
	Redact(snap)

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sup3rs3cret") {
		t.Fatal("redacted snapshot still contains a secret value")
	}
	// The DSN survives with its password masked; the hostname stays.
	var dbURL string
	for _, e := range snap.Containers[0].Env {
		if e.Name == "DB_URL" {
			dbURL = e.Value
		}
	}
	if !strings.Contains(dbURL, "database:5432") {
		t.Errorf("hostname lost during redaction: %q", dbURL)
	}
	if !strings.Contains(dbURL, "[REDACTED]") {
		t.Errorf("DSN password not masked: %q", dbURL)
	}
}

func TestRedactCommand(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		// name=value flag tokens.
		{[]string{"serve", "--admin-password=hunter2"}, []string{"serve", "--admin-password=" + secret.Redacted}},
		// The argument after a sensitive flag.
		{[]string{"backup", "--password", "hunter2", "-v"}, []string{"backup", "--password", secret.Redacted, "-v"}},
		// Inline assignments inside a shell string keep the script.
		{[]string{"/bin/sh", "-c", "PGPASSWORD=x pg_dump -h db"},
			[]string{"/bin/sh", "-c", "PGPASSWORD=" + secret.Redacted + " pg_dump -h db"}},
		// Secret flags without "password" in their name.
		{[]string{"redis-server", "--requirepass", "hunter2"}, []string{"redis-server", "--requirepass", secret.Redacted}},
		{[]string{"redis-cli", "-a", "hunter2", "ping"}, []string{"redis-cli", "-a", secret.Redacted, "ping"}},
		{[]string{"/usr/bin/mysqladmin", "ping", "-phunter2"}, []string{"/usr/bin/mysqladmin", "ping", "-p" + secret.Redacted}},
		{[]string{"/bin/sh", "-c", "redis-server --requirepass hunter2"},
			[]string{"/bin/sh", "-c", "redis-server --requirepass " + secret.Redacted}},
		// A flag after a sensitive flag is a flag, not its value.
		{[]string{"pg_dump", "--no-password", "-h", "db"}, []string{"pg_dump", "--no-password", "-h", "db"}},
		// Short -a / -p mean nothing secret outside those clients.
		{[]string{"ls", "-a", "/data"}, []string{"ls", "-a", "/data"}},
		{[]string{"mysqladmin", "ping", "-P", "3306"}, []string{"mysqladmin", "ping", "-P", "3306"}},
		// A shell script keeps a reference to a secret.
		{[]string{"/bin/bash", "-e", "-c", "DB_PASSWORD=$(cat /run/secrets/x) app", "PASSWORD=$ecret"},
			[]string{"/bin/bash", "-e", "-c", "DB_PASSWORD=$(cat /run/secrets/x) app", "PASSWORD=" + secret.Redacted}},
		// Without a shell, a dollar sign is a part of the secret.
		{[]string{"app", "-c", "PASSWORD=$ecret"}, []string{"app", "-c", "PASSWORD=" + secret.Redacted}},
		{[]string{"sh", "app.sh", "-c", "PASSWORD=$ecret"}, []string{"sh", "app.sh", "-c", "PASSWORD=" + secret.Redacted}},
		// Harmless commands survive verbatim.
		{[]string{"nginx", "-g", "daemon off;"}, []string{"nginx", "-g", "daemon off;"}},
		{nil, nil},
	}
	for _, c := range cases {
		got := redactCommand(c.in, shellScript(c.in))
		if len(got) != len(c.want) {
			t.Fatalf("redactCommand(%v) = %v; want %v", c.in, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("redactCommand(%v)[%d] = %q; want %q", c.in, i, got[i], c.want[i])
			}
		}
	}
}

func TestRedactSnapshotHealthchecks(t *testing.T) {
	snap := &Snapshot{Containers: []ContainerInfo{
		{Name: "db", HealthcheckTest: "CMD-SHELL PGPASSWORD=hunter2 pg_isready -h localhost"},
		{Name: "cache", HealthcheckTest: "CMD redis-cli -a hunter2 ping"},
		{Name: "maria", HealthcheckTest: "CMD-SHELL mysqladmin ping -uroot -phunter2"},
		{Name: "file", HealthcheckTest: `CMD-SHELL DB_PASSWORD="$(cat /run/secrets/x)" check`},
		{Name: "exec", HealthcheckTest: "CMD check --password=$ecret"},
		{Name: "split", Entrypoint: []string{"sh", "-c"}, Cmd: []string{"printf 'password=%s' \"$PW\""}},
		{Name: "web", HealthcheckTest: "CMD-SHELL curl -fs http://localhost/health"},
	}}
	Redact(snap)
	want := map[string]string{
		"db":    "CMD-SHELL PGPASSWORD=" + secret.Redacted + " pg_isready -h localhost",
		"cache": "CMD redis-cli -a " + secret.Redacted + " ping",
		"maria": "CMD-SHELL mysqladmin ping -uroot -p" + secret.Redacted,
		"file":  `CMD-SHELL DB_PASSWORD="$(cat /run/secrets/x)" check`,
		"exec":  "CMD check --password=" + secret.Redacted,
		"web":   "CMD-SHELL curl -fs http://localhost/health",
	}
	for _, c := range snap.Containers {
		if c.HealthcheckTest != want[c.Name] {
			t.Errorf("%s healthcheck = %q; want %q", c.Name, c.HealthcheckTest, want[c.Name])
		}
		if got := strings.Join(c.Cmd, ""); c.Name == "split" && got != "printf 'password=%s' \"$PW\"" {
			t.Errorf("a script split over entrypoint and command is recorded as %q", got)
		}
	}
}

// TestRedactKeepsSecretFilePaths: only a *_FILE variable whose value is a
// path in the container keeps it.
func TestRedactKeepsSecretFilePaths(t *testing.T) {
	const path = "/run/secrets/db_password"
	bind := MountInfo{Type: "bind", Source: "/srv/app/pw.txt", Destination: "/etc/app/pw"}
	for _, c := range []struct {
		name, value string
		mount       MountInfo
		want        string
	}{
		{"POSTGRES_PASSWORD_FILE", path, MountInfo{}, path},
		{"POSTGRES_PASSWORD_FILE", "/etc/app/pw", bind, "/etc/app/pw"},
		{"POSTGRES_PASSWORD_FILE", "/etc/app/pw", MountInfo{}, secret.Redacted},
		{"POSTGRES_PASSWORD_FILE", "/etc/app/pw", MountInfo{Type: "tmpfs", Destination: "/etc/app"}, secret.Redacted},
		{"POSTGRES_PASSWORD_FILE", "hunter2", bind, secret.Redacted},
		{"POSTGRES_PASSWORD_FILE", "/hunter2", bind, secret.Redacted},
		{"POSTGRES_PASSWORD_FILE", "", bind, ""},
		{"POSTGRES_PASSWORD", path, MountInfo{}, secret.Redacted},
		{"DATABASE_FILE", "postgres://u:hunter2@db/app", bind, "postgres://u:" + secret.Redacted + "@db/app"},
	} {
		snap := &Snapshot{Containers: []ContainerInfo{{Env: []EnvVar{{Name: c.name, Value: c.value}}, Mounts: []MountInfo{c.mount}}}}
		Redact(snap)
		if got := snap.Containers[0].Env[0].Value; got != c.want {
			t.Errorf("%s=%q with mount %q is recorded as %q; want %q", c.name, c.value, c.mount.Destination, got, c.want)
		}
	}
}

func TestCollectorRunReconciles(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g := graph.New(st)

	include := true
	col := New(st, g, slog.New(slog.DiscardHandler))
	col.newClient = func(string) (Client, error) {
		return &fakeClient{build: func() *Snapshot { return fixtureSnapshot(include) }}, nil
	}

	sum, err := col.Run(context.Background())
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if sum.Entities == 0 || sum.Edges == 0 {
		t.Fatalf("summary = %+v; want entities and edges", sum)
	}

	redisNK := "engine-1/container/immich/redis/1"
	ent, err := st.EntityByKey(graph.KindContainer, redisNK)
	if err != nil || ent == nil {
		t.Fatalf("redis entity missing after run 1: %v", err)
	}
	if ent.DeletedAt != nil {
		t.Fatal("redis should be live after run 1")
	}
	firstSeen := ent.FirstSeen

	// The observation payload must be stored redacted.
	metas, err := st.Observations("docker", "engine-1", 1)
	if err != nil || len(metas) != 1 {
		t.Fatalf("observations: %v %v", metas, err)
	}
	compressed, _ := st.ObservationPayload(metas[0].ID)
	payload, err := collect.Decompress(compressed)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if strings.Contains(string(payload), "sup3rs3cret") {
		t.Fatal("stored observation contains an unredacted secret")
	}

	// Run 2: redis disappears → soft-deleted, evidence preserved.
	include = false
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatalf("run 2: %v", err)
	}
	ent, _ = st.EntityByKey(graph.KindContainer, redisNK)
	if ent == nil || ent.DeletedAt == nil {
		t.Fatal("redis should be soft-deleted after disappearing")
	}

	// Run 3: redis returns → resurrected, first_seen preserved.
	include = true
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatalf("run 3: %v", err)
	}
	ent, _ = st.EntityByKey(graph.KindContainer, redisNK)
	if ent == nil || ent.DeletedAt != nil {
		t.Fatal("redis should be live again after reappearing")
	}
	if ent.FirstSeen != firstSeen {
		t.Errorf("first_seen changed across soft-delete cycle: %s → %s", firstSeen, ent.FirstSeen)
	}
}

type fakeClient struct {
	build func() *Snapshot
}

func (f *fakeClient) Snapshot(context.Context) (*Snapshot, error) { return f.build(), nil }
func (f *fakeClient) Close() error                                { return nil }
