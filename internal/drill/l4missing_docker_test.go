// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aimd54/refloat/internal/secret"
)

// postgresNode is a database container with env, whose data directory is
// in no backup.
func postgresNode(env []string, mounts ...map[string]any) l4Node {
	return l4Node{key: "e1/container/demo/db/1", attrs: map[string]any{
		"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
		"state": "running", "compose_project": "demo", "compose_service": "db", "env": env,
		"mounts": append(mounts, map[string]any{"type": "volume", "name": "demo_pgdata",
			"source": "/var/lib/docker/volumes/demo_pgdata/_data", "destination": "/var/lib/postgresql/data", "rw": true}),
		"ports": []map[string]any{{"proto": "tcp", "container_port": 5432}},
	}}
}

// TestL4MissingVariableFile: a server that cannot read the file a variable
// points to fails the drill with the variable and the path.
func TestL4MissingVariableFile(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, tc := range []struct {
		name  string
		env   []string
		wants []string
	}{
		{"path hidden", []string{"POSTGRES_PASSWORD_FILE=" + secret.Redacted},
			[]string{"POSTGRES_PASSWORD_FILE", "/run/secrets/db_pw", "set POSTGRES_PASSWORD instead"}},
		{"path recorded", []string{"POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER_FILE=/run/secrets/db_user"},
			[]string{"POSTGRES_USER_FILE points to /run/secrets/db_user", "set POSTGRES_USER instead"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newL4Fixture(t, map[string]string{"dumps/demoapp.sql": fixtureDump, "db_pw": "x", "db_user": "demo"},
				func(lab string) []l4Node {
					return []l4Node{postgresNode(tc.env,
						map[string]any{"type": "bind", "source": filepath.Join(lab, "db_pw"), "destination": "/run/secrets/db_pw"},
						map[string]any{"type": "bind", "source": filepath.Join(lab, "db_user"), "destination": "/run/secrets/db_user"})}
				}, []string{"dumps"})
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			wantFailure(t, run, FailStart, append(tc.wants, "db did not start")...)
		})
	}
}
