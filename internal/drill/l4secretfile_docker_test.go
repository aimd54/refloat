// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/store"
)

const (
	secretFilePath = "/run/secrets/db_password"
	secretFileText = "invented-file-secret-1X!"
)

// observed returns the env and mounts of a container as the Docker
// collector records them.
func observed(env map[string]string, mounts ...dockercol.MountInfo) (recorded []string, attrs []dockercol.MountInfo) {
	ct := dockercol.ContainerInfo{Mounts: mounts}
	for name, value := range env {
		ct.Env = append(ct.Env, dockercol.EnvVar{Name: name, Value: value})
	}
	snap := &dockercol.Snapshot{Containers: []dockercol.ContainerInfo{ct}}
	dockercol.Redact(snap)
	for _, v := range snap.Containers[0].Env {
		recorded = append(recorded, v.Name+"="+v.Value)
	}
	return recorded, mounts
}

func secretBind(lab string) dockercol.MountInfo {
	return dockercol.MountInfo{Type: "bind", Source: filepath.Join(lab, "secrets", "db_password.txt"), Destination: secretFilePath}
}

// pgSecretStack is a postgres and an app that runs as another user, reads
// the password from the same file, and exits if it cannot read the rows.
func pgSecretStack(file string, secret func(lab string) dockercol.MountInfo) func(lab string) []l4Node {
	return func(lab string) []l4Node {
		env, mounts := observed(map[string]string{"POSTGRES_PASSWORD_FILE": file, "POSTGRES_USER": "demo", "POSTGRES_DB": "demoapp"},
			secret(lab), dockercol.MountInfo{Type: "volume", Name: "demo_pgdata", Source: "/var/lib/docker/volumes/demo_pgdata/_data",
				Destination: "/var/lib/postgresql/data", RW: true})
		db := l4Node{key: "e1/container/demo/db/1", attrs: map[string]any{
			"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
			"state": "running", "compose_project": "demo", "compose_service": "db", "env": env, "mounts": mounts,
			"ports": []map[string]any{{"proto": "tcp", "container_port": 5432}},
		}}
		env, mounts = observed(map[string]string{"DB_PASSWORD_FILE": file}, secret(lab))
		app := dockercol.ContainerInfo{Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{
			`export PGPASSWORD="$(cat "$DB_PASSWORD_FILE")" && printf 'password=%s\n' "$PGPASSWORD" &&
psql -h db -U demo -d demoapp -Atc "SELECT 'rows=' || count(*) FROM items" && exec sleep 2147483647`}}
		snap := &dockercol.Snapshot{Containers: []dockercol.ContainerInfo{app}}
		dockercol.Redact(snap)
		app = snap.Containers[0]
		return []l4Node{db, {key: "e1/container/demo/app/1", attrs: map[string]any{
			"name": "demo-app-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
			"state": "running", "compose_project": "demo", "compose_service": "app", "env": env, "mounts": mounts,
			"user": "1000:1000", "entrypoint": app.Entrypoint, "cmd": app.Cmd,
		}, dependsOn: []string{"e1/container/demo/db/1"}}}
	}
}

// wantInRun checks a passed run whose app read the rows with the password
// it logged, and returns the closure report.
func wantInRun(t *testing.T, run *store.DrillRun, password string) string {
	t.Helper()
	transcript := bundleText(t, run, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
	}
	logs := bundleText(t, run, "logs-app.txt")
	if !strings.Contains(logs, "password="+password+"\n") || !strings.Contains(logs, "rows=3\n") {
		t.Errorf("app log = %q; want password=%s and rows=3", logs, password)
	}
	closure := bundleText(t, run, "closure.json")
	if strings.Contains(transcript+logs+closure+run.Summary+string(run.Metrics), secretFileText) {
		t.Error("the evidence holds the secret from the backup")
	}
	return closure
}

func TestL4PostgresSecretFile(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	folder := func(lab string) dockercol.MountInfo {
		return dockercol.MountInfo{Type: "bind", Source: filepath.Join(lab, "secrets"), Destination: "/etc/app/secrets"}
	}
	withSecret := map[string]string{"dumps/demoapp.sql": fixtureDump, "secrets/db_password.txt": secretFileText + "\n"}
	without := map[string]string{"dumps/demoapp.sql": fixtureDump, "secrets/other.txt": "x"}
	const inFolder = "/etc/app/secrets/db_password.txt"
	for _, tc := range []struct {
		name     string
		files    map[string]string
		mapped   []string
		file     string
		mount    func(lab string) dockercol.MountInfo
		password string
	}{
		{"no mapping", withSecret, []string{"dumps"}, secretFilePath, secretBind, l4Placeholder},
		{"not in the snapshot", without, []string{"dumps", "secrets"}, secretFilePath, secretBind, l4Placeholder},
		{"in the backup", withSecret, []string{"dumps", "secrets"}, secretFilePath, secretBind, "[REDACTED]"},
		{"folder without a mapping", withSecret, []string{"dumps"}, inFolder, folder, l4Placeholder},
		{"folder in the backup", withSecret, []string{"dumps", "secrets"}, inFolder, folder, "[REDACTED]"},
		{"folder in the backup without the file", without, []string{"dumps", "secrets"}, inFolder, folder, l4Placeholder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newL4Fixture(t, tc.files, pgSecretStack(tc.file, tc.mount), tc.mapped)
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			closure := wantInRun(t, &run, tc.password)
			if got, want := strings.Contains(string(run.Metrics), `"secret_files_missing":["app `+tc.file+`","db `+tc.file+`"]`), tc.password == l4Placeholder; got != want {
				t.Errorf("metrics list both files as missing: %v; want %v\n%s", got, want, run.Metrics)
			}
			for _, subject := range []string{"db POSTGRES_PASSWORD_FILE", "app DB_PASSWORD_FILE"} {
				if got, want := strings.Contains(closure, `"`+subject+`"`), tc.password == l4Placeholder; got != want {
					t.Errorf("closure names %q: %v; want %v\n%s", subject, got, want, closure)
				}
			}
			if strings.Contains(closure, `"db `+secretFilePath+`"`) {
				t.Errorf("closure lists the secret file as a mount too:\n%s", closure)
			}
			if left, err := docker.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
				t.Errorf("leak check: %d drill objects remained (%v)", left, err)
			}
		})
	}
}

// TestL4PostgresSecretFileWithoutData: the secret file alone does not make a
// drill of a stack whose rows are in no backup pass.
func TestL4PostgresSecretFileWithoutData(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	secretOnly := map[string]string{"secrets/db_password.txt": secretFileText}
	otherData := map[string]string{"dumps/demoapp.sql": strings.ReplaceAll(fixtureDump, "items", "things")}
	for _, tc := range []struct {
		name, kind, want string
		files            map[string]string
		mapped           []string
	}{
		{"only the secret is mapped", FailSnapshotMissing, "nothing to resurrect data from", secretOnly, []string{"secrets"}},
		{"a dump without the rows", FailStart, "app did not become ready", otherData, []string{"dumps"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newL4Fixture(t, tc.files, pgSecretStack(secretFilePath, secretBind), tc.mapped)
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			wantFailure(t, run, tc.kind, tc.want)
		})
	}
}

// TestL4MySQLSecretFile: a server keeps production's passwords or creates
// fresh accounts, and the app logs in with what its file holds.
func TestL4MySQLSecretFile(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		for _, tc := range []struct {
			name, dump, password string
			mapped               []string
			passes               bool
		}{
			{"data directory", "", l4Placeholder, []string{"data"}, true},
			{"dump", "shop", l4Placeholder, []string{"dumps"}, true},
			{"data directory and secret", "", mysqlProdAppPassword, []string{"data", "secrets"}, true},
			{"dump and secret", "shop", mysqlProdAppPassword, []string{"dumps", "secrets"}, true},
			{"data in no backup", "", mysqlProdAppPassword, []string{"secrets"}, false},
		} {
			t.Run(s.name+"/"+tc.name, func(t *testing.T) {
				stack := func(lab string) []l4Node {
					nodes := s.stack(lab)
					data := nodes[0].attrs["mounts"].([]map[string]any)[0]["source"].(string)
					nodes[0].attrs["env"], nodes[0].attrs["mounts"] = observed(map[string]string{
						"MYSQL_ROOT_PASSWORD_FILE": secretFilePath, "MYSQL_PASSWORD_FILE": secretFilePath,
						"MYSQL_DATABASE": "shop", "MYSQL_USER": "app"},
						secretBind(lab), dockercol.MountInfo{Type: "bind", Source: data, Destination: "/var/lib/mysql", RW: true})
					app := nodes[1].attrs
					app["env"], app["mounts"] = observed(map[string]string{"DB_PASSWORD_FILE": secretFilePath}, secretBind(lab))
					app["user"] = "1000:1000"
					app["cmd"] = []string{`DB_PASSWORD=$(cat "$DB_PASSWORD_FILE") && ` + app["cmd"].([]string)[0]}
					app["healthcheck_test"] = strings.Replace(app["healthcheck_test"].(string), "CMD-SHELL ", `CMD-SHELL DB_PASSWORD=$(cat "$DB_PASSWORD_FILE") && `, 1)
					return nodes
				}
				h := newL4FixtureWith(t, func(lab string) {
					s.production(t, lab, tc.dump)
					if err := os.MkdirAll(filepath.Join(lab, "secrets"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(lab, "secrets", "db_password.txt"), []byte(mysqlProdAppPassword), 0o600); err != nil {
						t.Fatal(err)
					}
				}, stack, tc.mapped)
				run := h.runDrill(t, 4)
				defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
				if !tc.passes {
					wantFailure(t, run, FailSnapshotMissing, "nothing to resurrect data from")
					return
				}
				requireMySQLDrillPassed(t, docker, &run)
				closure := bundleText(t, &run, "closure.json")
				if got, want := strings.Contains(closure, `"app DB_PASSWORD_FILE"`), tc.password == l4Placeholder; got != want {
					t.Errorf("closure names the secret file: %v; want %v\n%s", got, want, closure)
				}
			})
		}
	}
}

// secretFolder mounts the secrets folder of the lab.
func secretFolder(lab string) dockercol.MountInfo {
	return dockercol.MountInfo{Type: "bind", Source: filepath.Join(lab, "secrets"), Destination: "/etc/app/secrets"}
}

const inSecretFolder = "/etc/app/secrets/db_password.txt"

// TestL4SecretFileInFolder: the folder's backup counts only when the
// containers find a secret at the path.
func TestL4SecretFileInFolder(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	link := func(target string) func(string) error {
		return func(file string) error { return os.Symlink(target, file) }
	}
	content := func(text string) func(string) error {
		return func(file string) error { return os.WriteFile(file, []byte(text), 0o644) }
	}
	for _, tc := range []struct {
		name     string
		create   func(file string) error
		password string // what the app reads, empty when the drill fails
		failure  string
	}{
		{"empty file", content(""), l4Placeholder, ""},
		{"dangling link", link("/nowhere/key"), l4Placeholder, ""},
		{"named pipe", func(file string) error { return syscall.Mkfifo(file, 0o644) }, l4Placeholder, ""},
		{"empty folder", func(file string) error { return os.Mkdir(file, 0o755) }, l4Placeholder, ""},
		{"absolute link", link("/etc/app/secrets/real/key"), "[REDACTED]", ""},
		{"relative link", link("real/key"), "[REDACTED]", ""},
		{"folder with files", func(file string) error {
			return errors.Join(os.Mkdir(file, 0o755), content("x")(filepath.Join(file, "x")))
		}, "", "it is a folder, not a file"},
		{"too large", content(strings.Repeat("k", maxSecretFile+1)), "", "is larger than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newL4FixtureWith(t, func(lab string) {
				if err := errors.Join(
					os.MkdirAll(filepath.Join(lab, "dumps"), 0o755),
					os.MkdirAll(filepath.Join(lab, "secrets", "real"), 0o755),
					content(fixtureDump)(filepath.Join(lab, "dumps", "demoapp.sql")),
					content(secretFileText+"\n")(filepath.Join(lab, "secrets", "real", "key")),
					tc.create(filepath.Join(lab, "secrets", "db_password.txt")),
				); err != nil {
					t.Fatal(err)
				}
			}, pgSecretStack(inSecretFolder, secretFolder), []string{"dumps", "secrets"})
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			if tc.password == "" {
				wantFailure(t, run, FailRestore, tc.failure)
				return
			}
			closure := wantInRun(t, &run, tc.password)
			for _, subject := range []string{"db POSTGRES_PASSWORD_FILE", "app DB_PASSWORD_FILE"} {
				if got, want := strings.Contains(closure, `"`+subject+`"`), tc.password == l4Placeholder; got != want {
					t.Errorf("closure names %q: %v; want %v\n%s", subject, got, want, closure)
				}
			}
		})
	}
}

// TestL4SecretFileOverFolder: a file mounted over a folder takes nothing from
// the folder's backup, and never changes what another container reads there.
func TestL4SecretFileOverFolder(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	over := func(lab string) dockercol.MountInfo {
		return dockercol.MountInfo{Type: "bind", Source: filepath.Join(lab, "own", "key"), Destination: inSecretFolder}
	}
	for _, tc := range []struct {
		name    string
		mapped  []string
		both    bool // the server has the file mount too
		failure string
	}{
		{"file in no backup", []string{"dumps", "secrets"}, true, ""},
		{"another container reads the folder", []string{"dumps", "secrets", "own"}, false, "several containers share"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stack := func(lab string) []l4Node {
				nodes := pgSecretStack(inSecretFolder, secretFolder)(lab)
				for i, n := range nodes {
					if i == 1 || tc.both {
						n.attrs["mounts"] = append(n.attrs["mounts"].([]dockercol.MountInfo), over(lab))
					}
				}
				return nodes
			}
			h := newL4Fixture(t, map[string]string{"dumps/demoapp.sql": fixtureDump,
				"secrets/db_password.txt": "stale-folder-secret-9Z", "own/key": secretFileText}, stack, tc.mapped)
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			if tc.failure != "" {
				wantFailure(t, run, FailRestore, tc.failure)
				return
			}
			closure := wantInRun(t, &run, l4Placeholder)
			if !strings.Contains(closure, `"app DB_PASSWORD_FILE"`) {
				t.Errorf("closure lacks the file that no backup holds:\n%s", closure)
			}
		})
	}
}

// TestL4SecretFileCutInSummary: the summary quotes the end of a log, which
// starts in the middle of the secret here.
func TestL4SecretFileCutInSummary(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	stack := func(lab string) []l4Node {
		nodes := pgSecretStack(secretFilePath, secretBind)(lab)
		nodes[1].attrs["cmd"] = []string{`printf '%s%0590d\n' "$(cat "$DB_PASSWORD_FILE")" 0; exit 1`}
		return nodes
	}
	h := newL4Fixture(t, map[string]string{"dumps/demoapp.sql": fixtureDump, "secrets/db_password.txt": secretFileText + "\n"},
		stack, []string{"dumps", "secrets"})
	run := h.runDrill(t, 4)
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
	wantFailure(t, run, FailStart, strings.Repeat("0", 500))
	if strings.Contains(run.Summary, secretFileText[len(secretFileText)-10:]) {
		t.Errorf("the summary holds the end of the secret: %s", run.Summary)
	}
}
