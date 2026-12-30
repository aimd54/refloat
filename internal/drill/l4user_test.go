// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// TestL4SpecCarriesUser: the observed user reaches the container spec,
// and an entity without one leaves the choice to the image.
func TestL4SpecCarriesUser(t *testing.T) {
	plan, err := buildL4Plan("rf-drill-l4-x", []store.Entity{
		l4Member(t, "app", map[string]any{"name": "app", "image": "app:1", "user": "1000:1000"}),
		l4Member(t, "old", map[string]any{"name": "old", "image": "app:1"}),
	}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"app": "1000:1000", "old": ""}
	if len(plan.Containers) != len(want) {
		t.Fatalf("containers = %d; want %d", len(plan.Containers), len(want))
	}
	for _, ct := range plan.Containers {
		if got := ct.spec("rf-drill-l4-x", "n", plan).User; got != want[ct.Name] {
			t.Errorf("%s: spec user = %q; want %q", ct.Name, got, want[ct.Name])
		}
	}
}

// TestInitialisesDataDir: only a real server without restored data starts
// on a directory the image owns.
func TestInitialisesDataDir(t *testing.T) {
	const dataDir = "/var/lib/postgresql/data"
	server := l4Container{Name: "db", Image: "postgres:16-alpine",
		Entrypoint: []string{"docker-entrypoint.sh"}, Cmd: []string{"postgres"}}
	sidecar := l4Container{Name: "db", Image: "postgres:16-alpine",
		Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"pg_dump -h db; sleep 300"}}
	app := l4Container{Name: "db", Image: "nginx:1.27",
		Entrypoint: []string{"/docker-entrypoint.sh"}, Cmd: []string{"nginx", "-g", "daemon off;"}}
	for _, c := range []struct {
		name  string
		ct    l4Container
		mount string // destination of the restored volume, if any
		drop  bool   // the volume was dropped during the restore
		want  bool
	}{
		{"server without a restored mount", server, "", false, true},
		{"server with a restored mount elsewhere", server, "/dumps", false, true},
		{"server with a restored data dir", server, dataDir, false, false},
		{"server whose data dir volume was dropped", server, dataDir, true, true},
		{"sidecar on the postgres image", sidecar, "", false, false},
		{"other image named like a database", app, "", false, false},
	} {
		plan := &l4Plan{mounts: map[string]map[string]string{}}
		if c.mount != "" {
			plan.Volumes = []*l4Volume{{Name: "v0", dropped: c.drop}}
			plan.mounts["db"] = map[string]string{c.mount: "v0"}
		}
		if got := plan.initialisesDataDir(c.ct); got != c.want {
			t.Errorf("%s: initialisesDataDir = %v; want %v", c.name, got, c.want)
		}
	}
}

// TestL4RunsAsObservedUser reads the uid and gid from the container's own
// output, with and without an observed user.
func TestL4RunsAsObservedUser(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	for _, c := range []struct {
		name, user, want string
	}{
		{"observed", "1234:2345", "runs as 1234:2345\n"},
		{"not recorded", "", "runs as 0:0\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			extra := map[string]any{
				"entrypoint": []string{"/bin/sh", "-c"},
				"cmd":        []string{`echo "runs as $(id -u):$(id -g)"; exec sleep 2147483647`},
				"ports":      nil,
			}
			if c.user != "" {
				extra["user"] = c.user
			}
			run := newL4WebHarness(t, extra).runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			if run.Status != "passed" {
				t.Fatalf("L4 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
			}
			logs, err := ReadBundleFile(run.EvidencePath, "logs-web.txt")
			if err != nil || string(logs) != c.want {
				t.Errorf("logs-web.txt = %q (%v); want %q", logs, err, c.want)
			}
		})
	}
}

// TestL4PostgresRunsAsObservedUser: a server that never runs as root has
// to read the drill pg_hba.conf and own its restored data directory. The
// healthcheck passes only under the observed uid.
func TestL4PostgresRunsAsObservedUser(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	nodes := func(lab string) []l4Node {
		return []l4Node{{
			key: "e1/container/demo/db/1",
			attrs: map[string]any{
				"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
				"state": "running", "compose_project": "demo", "compose_service": "db", "user": "70:70",
				"env": []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
				"mounts": []map[string]any{
					{"type": "bind", "source": filepath.Join(lab, "data"), "destination": "/var/lib/postgresql/data", "rw": true},
				},
				"has_healthcheck":  true,
				"healthcheck_test": `CMD-SHELL [ "$(id -u):$(id -g)" = 70:70 ] && pg_isready -U demo -d demoapp`,
			},
		}}
	}
	h := newL4FixtureWith(t, func(lab string) { pgDataDirFixture(t, lab, false, "") }, nodes, []string{"data"})
	run := h.runDrill(t, 4)
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
	transcript, _ := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if relaxed, _ := metrics["db_auth_relaxed"].([]any); len(relaxed) != 1 || relaxed[0] != "db" {
		t.Errorf("db_auth_relaxed = %v; want [db]", metrics["db_auth_relaxed"])
	}
	if metrics["consistency"] != "passed" {
		t.Errorf("consistency = %v; want passed\n%s", metrics["consistency"], transcript)
	}
	if !strings.Contains(string(transcript), `"step":"boot:db"`) {
		t.Errorf("transcript has no boot step for db:\n%s", transcript)
	}
}

// TestL4PostgresFromDumpIgnoresObservedUser: with only a dump backed up,
// the drill's data directory belongs to the image, and a server running
// as another uid could not initialise it.
func TestL4PostgresFromDumpIgnoresObservedUser(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	nodes := func(lab string) []l4Node {
		return []l4Node{{
			key: "e1/container/demo/db/1",
			attrs: map[string]any{
				"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
				"state": "running", "compose_project": "demo", "compose_service": "db", "user": "1000:1000",
				"env": []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
				"mounts": []map[string]any{
					{"type": "bind", "source": filepath.Join(lab, "pgdata"), "destination": "/var/lib/postgresql/data", "rw": true},
				},
			},
		}}
	}
	h := newL4Fixture(t, map[string]string{"dumps/demoapp.sql": fixtureDump}, nodes, []string{"dumps"})
	run := h.runDrill(t, 4)
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
	transcript, _ := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if n, _ := metrics["tables_found"].(float64); n < 1 {
		t.Errorf("tables_found = %v; want the dump's table", metrics["tables_found"])
	}
	if !strings.Contains(string(transcript), "observed user 1000:1000 not applied") {
		t.Errorf("transcript does not say the user was left out:\n%s", transcript)
	}
}
