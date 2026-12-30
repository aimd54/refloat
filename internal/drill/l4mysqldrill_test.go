// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

const (
	mysqlProdRootPassword = "invented-prod-root-1X!"
	mysqlProdAppPassword  = "invented-prod-app-1X!"
)

// mysqlDrillServer is a MariaDB or MySQL image the drill tests run against.
type mysqlDrillServer struct {
	name, image, digest string
	client, dump        string
	clientFlags         string
	cmd                 []string // the observed command, nil for the image default
}

var mysqlDrillServers = []mysqlDrillServer{
	{"mariadb", "mariadb:11.8", "mariadb@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8",
		"mariadb", "mariadb-dump", "--disable-ssl-verify-server-cert", nil},
	{"mysql", "mysql:8.4", "mysql@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea",
		"mysql", "mysqldump", "", nil},
}

// production initialises a server with invented passwords and three rows
// in shop.items, then leaves its stopped data directory in lab/data or,
// with dumpArgs, only a dump in lab/dumps/shop.sql. Everything is readable
// by the test user, so restic can back it up and t.TempDir can delete it.
func (s mysqlDrillServer) production(t *testing.T, lab, dumpArgs string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI unavailable")
	}
	dir := "data"
	if dumpArgs != "" {
		dir = "dumps"
	}
	out := filepath.Join(lab, dir)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out, 0o777); err != nil {
		t.Fatal(err)
	}
	mount := out + ":/var/lib/mysql"
	if dumpArgs != "" {
		mount = out + ":/out"
	}
	script := `set -e
docker-entrypoint.sh "$SERVER" >/tmp/log 2>&1 &
# Set after the start: the entrypoint's own client would read it too.
export MYSQL_PWD="$MYSQL_ROOT_PASSWORD"
n=0
until $CLIENT -h127.0.0.1 -uroot -e 'SELECT 1' >/dev/null 2>&1; do
  n=$((n+1)); [ $n -lt 90 ] || { tail -n 20 /tmp/log; exit 1; }; sleep 1
done
$CLIENT -uroot shop -e "CREATE TABLE items (id INT PRIMARY KEY, name VARCHAR(20)); INSERT INTO items VALUES (1,'a'),(2,'b'),(3,'c')"
if [ -n "$DUMP" ]; then $DUMP >/out/shop.sql; chmod a+r /out/shop.sql; exit 0; fi
$CLIENT -uroot -e SHUTDOWN
wait
find /var/lib/mysql -type d -exec chmod a+rwx {} +
find /var/lib/mysql -type f -exec chmod a+r {} +
`
	dump := ""
	if dumpArgs != "" {
		dump = s.dump + " -uroot " + dumpArgs
	}
	server := "mysqld"
	if s.name == "mariadb" {
		server = "mariadbd"
	}
	cmd := exec.Command("docker", "run", "--rm", "--label", DrillLabel+"=true",
		"-e", "SERVER="+server, "-e", "CLIENT="+strings.TrimSpace(s.client+" "+s.clientFlags), "-e", "DUMP="+dump,
		"-e", "MYSQL_ROOT_PASSWORD="+mysqlProdRootPassword, "-e", "MYSQL_DATABASE=shop",
		"-e", "MYSQL_USER=app", "-e", "MYSQL_PASSWORD="+mysqlProdAppPassword,
		"-v", mount, "--entrypoint", "bash", s.digest, "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the production %s: %v\n%s", s.name, err, out)
	}
}

// stack is a database and an app that logs in to it over TCP with the
// password the collector redacted, exits if it cannot read the restored
// rows, and keeps logging in through its healthcheck.
func (s mysqlDrillServer) stack(lab string) []l4Node {
	login := strings.TrimSpace(s.client+" "+s.clientFlags) + ` -h db -uapp -p"$DB_PASSWORD" shop -Nse `
	return []l4Node{
		{
			key: "e1/container/demo/db/1",
			attrs: map[string]any{
				"name": "demo-db-1", "image": s.image, "repo_digest": s.digest,
				"state": "running", "compose_project": "demo", "compose_service": "db",
				"cmd": s.cmd,
				"env": []string{"MYSQL_ROOT_PASSWORD=" + secret.Redacted, "MYSQL_DATABASE=shop",
					"MYSQL_USER=app", "MYSQL_PASSWORD=" + secret.Redacted},
				"mounts": []map[string]any{
					{"type": "bind", "source": filepath.Join(lab, "data"), "destination": "/var/lib/mysql", "rw": true},
					{"type": "bind", "source": filepath.Join(lab, "conf"), "destination": "/etc/mysql/conf.d", "rw": false},
				},
				"ports": []map[string]any{{"proto": "tcp", "container_port": 3306}},
			},
		},
		{
			key: "e1/container/demo/app/1",
			attrs: map[string]any{
				"name": "demo-app-1", "image": s.image, "repo_digest": s.digest,
				"state": "running", "compose_project": "demo", "compose_service": "app",
				"env":              []string{"DB_PASSWORD=" + secret.Redacted},
				"entrypoint":       []string{"/bin/bash", "-c"},
				"cmd":              []string{login + `"SELECT CONCAT('rows=', COUNT(*)) FROM items" && exec sleep 2147483647`},
				"has_healthcheck":  true,
				"healthcheck_test": "CMD-SHELL " + login + `"SELECT 1"`,
			},
			dependsOn: []string{"e1/container/demo/db/1"},
		},
	}
}

func requireMySQLDrillPassed(t *testing.T, docker *DockerRunner, run *store.DrillRun) map[string]any {
	t.Helper()
	transcript := bundleText(t, run, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	relaxed, _ := metrics["db_auth_relaxed"].([]any)
	if len(relaxed) != 1 || relaxed[0] != "db" {
		t.Errorf("db_auth_relaxed = %v; want [db]", metrics["db_auth_relaxed"])
	}
	if metrics["tables_found"] != 1.0 {
		t.Errorf("tables_found = %v; want 1", metrics["tables_found"])
	}
	if !strings.Contains(transcript, `"step":"auth"`) {
		t.Error("transcript has no auth step: the relaxation must be on the record")
	}
	if got := bundleText(t, run, "logs-app.txt"); !strings.Contains(got, "rows=3") {
		t.Errorf("the app did not read the restored rows:\n%s", got)
	}
	if closure := bundleText(t, run, "closure.json"); !strings.Contains(closure, "db-auth-not-verified") {
		t.Errorf("closure report lacks db-auth-not-verified:\n%s", closure)
	}
	if left, err := docker.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
	return metrics
}

// TestL4MySQLRestoredDataDir: the restored accounts keep production's
// passwords, which no backup holds in plain text, and the app still logs in.
func TestL4MySQLRestoredDataDir(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		t.Run(s.name, func(t *testing.T) {
			// A server named in the command, as compose files often do.
			s.cmd = []string{"mysqld", "--character-set-server=utf8mb4"}
			if s.name == "mariadb" {
				s.cmd[0] = "mariadbd"
			}
			h := newL4FixtureWith(t, func(lab string) { s.production(t, lab, "") }, s.stack, []string{"data"})
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			requireMySQLDrillPassed(t, docker, &run)
			if closure := bundleText(t, &run, "closure.json"); !strings.Contains(closure, "live-datadir") {
				t.Errorf("closure report lacks live-datadir:\n%s", closure)
			}
		})
	}
}

// TestL4MySQLDump restores both dump shapes: one database, and all of
// them, which brings production's accounts along.
func TestL4MySQLDump(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		for name, args := range map[string]string{"one database": "shop", "all databases": "--all-databases"} {
			t.Run(s.name+"/"+name, func(t *testing.T) {
				h := newL4FixtureWith(t, func(lab string) { s.production(t, lab, args) }, s.stack, []string{"dumps"})
				run := h.runDrill(t, 4)
				defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
				metrics := requireMySQLDrillPassed(t, docker, &run)
				if file, _ := metrics["dump_file"].(string); !strings.HasSuffix(file, "/dumps/shop.sql") {
					t.Errorf("dump_file = %v", metrics["dump_file"])
				}
			})
		}
	}
}

// TestL4MySQLFailingDump: a restored option file that tells clients to go on
// after an error does not reach the drill's own.
// The failing row stays out of the evidence.
func TestL4MySQLFailingDump(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	const row = "invented-row-content"
	for _, s := range mysqlDrillServers {
		t.Run(s.name, func(t *testing.T) {
			h := newL4FixtureWith(t, func(lab string) {
				s.production(t, lab, "shop")
				file := filepath.Join(lab, "dumps", "shop.sql")
				raw, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				bad := strings.Replace(string(raw), "-- Dump completed", "INSERT INTO items VALUES (1,'"+row+"');\n-- Dump completed", 1)
				if bad == string(raw) {
					t.Fatal("the dump has no end line")
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(bad), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(lab, "conf"), 0o755); err != nil {
					t.Fatal(err)
				}
				conf := "[mysql]\nforce\n"
				if err := os.WriteFile(filepath.Join(lab, "conf", "client.cnf"), []byte(conf), 0o644); err != nil {
					t.Fatal(err)
				}
			}, s.stack, []string{"dumps", "conf"})
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			transcript := bundleText(t, &run, "transcript.jsonl")
			if run.Status != "failed" || run.FailureKind != FailRestore || !strings.Contains(run.Summary, "ERROR 1062 (23000) at line") {
				t.Fatalf("L4 = %s (%s): %s; want a %s with the error number\n%s", run.Status, run.FailureKind, run.Summary, FailRestore, transcript)
			}
			if strings.Contains(transcript+run.Summary, row) {
				t.Errorf("the failing row is in the evidence:\n%s\n%s", run.Summary, transcript)
			}
		})
	}
}

// TestL4MySQLTruncatedDumpFails cuts the dump after its last statement, so
// the client reports success and only the missing end line tells.
func TestL4MySQLTruncatedDumpFails(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	s := mysqlDrillServers[0]
	h := newL4FixtureWith(t, func(lab string) {
		s.production(t, lab, "shop")
		file := filepath.Join(lab, "dumps", "shop.sql")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		body, _, found := strings.Cut(string(raw), "-- Dump completed")
		if !found {
			t.Fatal("the dump has no end line to cut")
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}, s.stack, []string{"dumps"})
	run := h.runDrill(t, 4)
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
	if run.Status != "failed" || run.FailureKind != FailRestore || !strings.Contains(run.Summary, "Dump completed") {
		t.Fatalf("L4 = %s (%s): %s; want a %s naming the missing end line", run.Status, run.FailureKind, run.Summary, FailRestore)
	}
}

// namedByFile is stack with the database name in the file db_name of a
// mounted folder, or with no name at all when variable is empty.
func (s mysqlDrillServer) namedByFile(variable string) func(lab string) []l4Node {
	return func(lab string) []l4Node {
		nodes := s.stack(lab)
		db := nodes[0].attrs
		env := []string{}
		for _, kv := range db["env"].([]string) {
			if kv != "MYSQL_DATABASE=shop" {
				env = append(env, kv)
			}
		}
		if variable != "" {
			env = append(env, variable+"=/run/names/db_name")
		}
		db["env"] = env
		db["mounts"] = append(db["mounts"].([]map[string]any),
			map[string]any{"type": "bind", "source": filepath.Join(lab, "names"), "destination": "/run/names", "rw": false})
		return nodes
	}
}

// productionWithName is production with a dump of the shop database, which
// does not name it, and the name in lab/names/db_name.
func (s mysqlDrillServer) productionWithName(t *testing.T, lab string) {
	t.Helper()
	s.production(t, lab, "shop")
	if err := os.MkdirAll(filepath.Join(lab, "names"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lab, "names", "db_name"), []byte("shop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestL4MySQLDatabaseNameFile loads a dump that does not name its database
// into the one named by a restored file.
func TestL4MySQLDatabaseNameFile(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		t.Run(s.name, func(t *testing.T) {
			variable := strings.ToUpper(s.name) + "_DATABASE_FILE"
			h := newL4FixtureWith(t, func(lab string) { s.productionWithName(t, lab) }, s.namedByFile(variable), []string{"dumps", "names"})
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			requireMySQLDrillPassed(t, docker, &run)
			if transcript := bundleText(t, &run, "transcript.jsonl"); !strings.Contains(transcript, "--database=shop") {
				t.Errorf("the transcript does not show the database the dump went to:\n%s", transcript)
			}
		})
	}
}

// TestL4MySQLDatabaseNameMissing: the failure tells which name is missing and
// how to give it, when its file is not restored and when nothing sets it.
func TestL4MySQLDatabaseNameMissing(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		plain := strings.ToUpper(s.name) + "_DATABASE"
		for _, c := range []struct{ name, variable, kind, want string }{
			{"file not restored", plain + "_FILE", FailStart, plain + "_FILE points to /run/names/db_name"},
			{"no name", "", FailRestore, "ERROR 1046 (3D000)"},
		} {
			t.Run(s.name+"/"+c.name, func(t *testing.T) {
				h := newL4FixtureWith(t, func(lab string) { s.productionWithName(t, lab) }, s.namedByFile(c.variable), []string{"dumps"})
				run := h.runDrill(t, 4)
				defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
				if run.Status != "failed" || run.FailureKind != c.kind ||
					!strings.Contains(run.Summary, c.want) || !strings.Contains(run.Summary, "Set "+plain+" ") {
					t.Fatalf("L4 = %s (%s): %s; want a %s with %q and how to set %s\n%s", run.Status, run.FailureKind, run.Summary,
						c.kind, c.want, plain, bundleText(t, &run, "transcript.jsonl"))
				}
			})
		}
	}
}

// TestL4MySQLBakDump loads a dump named .bak, and leaves alone newer .bak
// files that hold no dump or one of another engine.
func TestL4MySQLBakDump(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		t.Run(s.name, func(t *testing.T) {
			h := newL4FixtureWith(t, func(lab string) {
				s.production(t, lab, "shop")
				dumps := filepath.Join(lab, "dumps")
				if err := os.Rename(filepath.Join(dumps, "shop.sql"), filepath.Join(dumps, "shop.bak")); err != nil {
					t.Fatal(err)
				}
				later := time.Now().Add(time.Hour)
				for name, content := range map[string]string{"app.db.bak": sqliteBak, "other.bak": fixtureDump} {
					p := filepath.Join(dumps, name)
					if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					if err := os.Chtimes(p, later, later); err != nil {
						t.Fatal(err)
					}
				}
			}, s.stack, []string{"dumps"})
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			metrics := requireMySQLDrillPassed(t, docker, &run)
			if file, _ := metrics["dump_file"].(string); !strings.HasSuffix(file, "/dumps/shop.bak") {
				t.Errorf("dump_file = %v", metrics["dump_file"])
			}
		})
	}
}
