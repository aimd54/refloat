// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// TestL4MissingRoleStopsApp: an app that exits because postgres refuses its
// role fails the drill with the role, not only with its own log.
func TestL4MissingRoleStopsApp(t *testing.T) {
	run := runL4AppScript(t, `psql -h db -U oc_admin -d demoapp -c 'SELECT 1' >/dev/null 2>&1; echo cannot start; exit 1`, "")
	wantFailure(t, *run, FailStart, "app did not become ready", `role "oc_admin"`, "pg_dumpall --globals-only", "cannot start")
}

// TestDumpNamingAMissingRole restores a pg_dump archive whose policy is for
// a role that a dump of one database does not create.
func TestDumpNamingAMissingRole(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	const script = `set -e
docker-entrypoint.sh postgres >/tmp/log 2>&1 &
n=0
until psql -h 127.0.0.1 -U postgres -c 'SELECT 1' >/dev/null 2>&1; do
  n=$((n+1)); [ $n -lt 90 ] || { tail -n 20 /tmp/log; exit 1; }; sleep 1
done
psql -q -v ON_ERROR_STOP=1 -U postgres -c 'CREATE ROLE oc_admin' -c 'CREATE TABLE items (id integer)' -c 'CREATE POLICY own ON items TO oc_admin USING (true)'
pg_dump -U postgres -Fc >/out/app.dump
chmod a+rw /out/app.dump
`
	if out, err := exec.Command("docker", "run", "--rm", "--label", DrillLabel+"=true", "-e", "POSTGRES_HOST_AUTH_METHOD=trust",
		"-v", dir+":/out", "--entrypoint", "sh", DefaultPostgresImage, "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("build the dump: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "app.dump"))
	if err != nil {
		t.Fatal(err)
	}
	h := newL4Fixture(t, map[string]string{"dumps/app.dump": string(raw)}, func(string) []l4Node {
		return []l4Node{postgresNode([]string{"POSTGRES_PASSWORD=" + secret.Redacted})}
	}, []string{"dumps"})
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
	for _, level := range []int{3, 4} {
		run := h.runDrill(t, level)
		wantFailure(t, run, FailRestore, `role "oc_admin"`, "the dump does not create", "pg_dumpall --globals-only")
		if strings.Contains(run.Summary, "<nil>") {
			t.Errorf("L%d summary: %s", level, run.Summary)
		}
	}
}
