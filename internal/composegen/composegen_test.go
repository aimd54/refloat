// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package composegen

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

func buildFixture(t *testing.T) (*store.Store, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := graph.New(st)
	ts := store.Now()

	serverID, err := g.UpsertNode(ts, graph.KindContainer, "e1/container/app/web/1", "docker:e1", map[string]any{
		"name": "app-web-1", "compose_project": "app", "compose_service": "web",
		"image": "ghcr.io/example/web:1.0", "repo_digest": "ghcr.io/example/web@sha256:abcd",
		"restart_policy": "unless-stopped",
		"env": []string{
			"TZ=Etc/UTC",
			"DB_PASSWORD=[REDACTED]",
			"DB_URL=postgres://app:[REDACTED]@db:5432/app",
		},
		"mounts": []map[string]any{
			{"type": "volume", "name": "app_data", "source": "app_data", "destination": "/data", "rw": true},
			{"type": "bind", "source": "/srv/app/config", "destination": "/config", "rw": false},
		},
		// One binding per address family, as the engine reports them.
		"ports": []map[string]any{
			{"proto": "tcp", "container_port": 8080, "host_port": 8080, "host_ip": "0.0.0.0"},
			{"proto": "tcp", "container_port": 8080, "host_port": 8080, "host_ip": "::"},
			// The engine picks the host port at each start.
			{"proto": "tcp", "container_port": 9090, "host_port": 32768, "random": true},
			{"proto": "tcp", "container_port": 9091, "random": true},
		},
		"has_healthcheck": true, "healthcheck_test": "CMD-SHELL curl -f http://localhost:8080/health",
	})
	if err != nil {
		t.Fatal(err)
	}
	dbID, err := g.UpsertNode(ts, graph.KindContainer, "e1/container/app/db/1", "docker:e1", map[string]any{
		"name": "app-db-1", "compose_project": "app", "compose_service": "db",
		"image": "postgres:16", "repo_digest": "postgres@sha256:beef",
		"env":    []string{"POSTGRES_PASSWORD=[REDACTED]", "REPLICA_PASSWORD_FILE=/run/secrets/replica"},
		"mounts": []map[string]any{{"type": "volume", "name": "app_pgdata", "source": "app_pgdata", "destination": "/var/lib/postgresql/data", "rw": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A sidecar with process overrides: the collector records these only
	// when they differ from the image defaults.
	cronID, err := g.UpsertNode(ts, graph.KindContainer, "e1/container/app/cron/1", "docker:e1", map[string]any{
		"name": "app-cron-1", "compose_project": "app", "compose_service": "cron",
		"image": "postgres:16", "repo_digest": "postgres@sha256:beef",
		"user":       "1000:1000",
		"entrypoint": []string{"/bin/sh", "-c"},
		"cmd":        []string{"while true; do pg_dump -h db; sleep 300; done"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.UpsertEdge(ts, graph.EdgeInput{
		Src: serverID, Dst: dbID, Kind: graph.EdgeDependsOn,
		Provenance: graph.ProvObserved, Source: "docker:e1", Confidence: 1,
		RuleID: "docker.compose.depends_on",
	}); err != nil {
		t.Fatal(err)
	}

	svc, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(svc.ID, []string{serverID, dbID, cronID}); err != nil {
		t.Fatal(err)
	}
	return st, svc.ID
}

func TestGenerate(t *testing.T) {
	st, svcID := buildFixture(t)
	res, err := Generate(st, svcID)
	if err != nil {
		t.Fatal(err)
	}
	yaml := string(res.ComposeYAML)

	for _, want := range []string{
		"ghcr.io/example/web@sha256:abcd", // digest-pinned
		"postgres@sha256:beef",
		"DB_PASSWORD=${DB_PASSWORD}",                 // secret → placeholder
		"DB_URL=${DB_URL}",                           // masked DSN → placeholder
		"TZ=Etc/UTC",                                 // harmless value inline
		"REPLICA_PASSWORD_FILE=/run/secrets/replica", // path of a secret file inline
		"app_data:/data:rw",
		"/srv/app/config:/config:ro",
		"8080:8080/tcp",
		"- 9090/tcp",
		"- 9091/tcp",
		"restart: unless-stopped",
		"depends_on",
		"app_pgdata",
		"CMD-SHELL",
		"user: 1000:1000",
		"entrypoint",
		"- /bin/sh",
		"command",
		"- while true; do pg_dump -h db; sleep 300; done",
	} {
		if !strings.Contains(yaml, want) {
			t.Errorf("compose yaml missing %q\n---\n%s", want, yaml)
		}
	}
	if strings.Contains(yaml, "[REDACTED]") {
		t.Error("compose yaml must not carry redaction markers; placeholders only")
	}
	if n := strings.Count(yaml, "8080:8080/tcp"); n != 1 {
		t.Errorf("dual-family port binding emitted %d times; want 1", n)
	}

	env := string(res.EnvTemplate)
	for _, want := range []string{"DB_PASSWORD=", "DB_URL=", "POSTGRES_PASSWORD="} {
		if !strings.Contains(env, want) {
			t.Errorf("env template missing %q\n---\n%s", want, env)
		}
	}

	if notes := strings.Join(res.Notes, "\n"); !strings.Contains(notes, "db: REPLICA_PASSWORD_FILE reads a secret from the file /run/secrets/replica") {
		t.Errorf("notes do not name the secret file:\n%s", notes)
	}

	// Determinism: the artifact must be byte-stable across generations.
	res2, err := Generate(st, svcID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(res.ComposeYAML, res2.ComposeYAML) {
		t.Error("compose generation is not deterministic")
	}
}
