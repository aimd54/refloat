// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// runL4AppScript drills a stack restored from a single-database dump
// (no roles) whose app container runs script. The db healthcheck is a
// pg_isready without -U.
func runL4AppScript(t *testing.T, script, appHealth string) *store.DrillRun {
	t.Helper()
	docker := dockerAvailable(t)
	defer docker.Close()
	app := map[string]any{
		"name": "demo-app-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
		"state": "running", "compose_project": "demo", "compose_service": "app",
		"env":        []string{"DATABASE_URL=postgres://demo:" + secret.Redacted + "@db:5432/demoapp"},
		"entrypoint": []string{"/bin/sh", "-c"},
		"cmd":        []string{script},
	}
	if appHealth != "" {
		app["has_healthcheck"], app["healthcheck_test"] = true, appHealth
	}
	nodes := func(string) []l4Node {
		return []l4Node{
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
					"ports":            []map[string]any{{"proto": "tcp", "container_port": 5432}},
					"has_healthcheck":  true,
					"healthcheck_test": "CMD-SHELL pg_isready",
				},
			},
			{key: "e1/container/demo/app/1", attrs: app, dependsOn: []string{"e1/container/demo/db/1"}},
		}
	}
	h := newL4Fixture(t, map[string]string{"dumps/demoapp.sql": fixtureDump}, nodes, []string{"dumps"})
	run := h.runDrill(t, 4)
	t.Logf("L4 = %s/%s: %s", run.Status, run.FailureKind, run.Summary)
	left, err := docker.RemoveDrillObjects(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("leak check: %d drill objects remained after L4", left)
	}
	return &run
}

// bundleText reads one evidence file of a run.
func bundleText(t *testing.T, run *store.DrillRun, name string) string {
	t.Helper()
	raw, err := ReadBundleFile(run.EvidencePath, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestL4MissingLoginRoleFails: the app stays up while postgres refuses
// its role, which a single-database dump does not carry.
func TestL4MissingLoginRoleFails(t *testing.T) {
	run := runL4AppScript(t, `while true; do psql -h db -U oc_admin -d demoapp -c 'SELECT 1'; sleep 1; done`, "")
	if run.Status != "failed" || run.FailureKind != FailProbe {
		t.Fatalf("L4 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailProbe, run.Summary)
	}
	for _, want := range []string{`"oc_admin"`, " db ", "pg_dumpall --globals-only"} {
		if !strings.Contains(run.Summary, want) {
			t.Errorf("summary %q does not mention %q", run.Summary, want)
		}
	}
	logs := bundleText(t, run, "logs-db.txt")
	if !strings.Contains(logs, `role "oc_admin" does not exist`) {
		t.Errorf("captured db log lost the refusal:\n%s", logs)
	}
	if strings.Contains(logs, "rf-drill[") || strings.Contains(logs, "connection authorized") {
		t.Errorf("captured db log carries drill instrumentation:\n%s", logs)
	}
}

// TestL4PgIsreadyWithoutUserPasses: pg_isready logs a missing role
// "root", from the db healthcheck and from the app's wait loop.
func TestL4PgIsreadyWithoutUserPasses(t *testing.T) {
	run := runL4AppScript(t,
		`until pg_isready -h db; do sleep 1; done; psql "$DATABASE_URL" -c 'SELECT 1' && exec sleep 2147483647`,
		"CMD-SHELL pg_isready -h db -d demoapp")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s/%s: %s", run.Status, run.FailureKind, run.Summary)
	}
	if logs := bundleText(t, run, "logs-db.txt"); !strings.Contains(logs, `role "root" does not exist`) {
		t.Errorf("pg_isready left no refusal in the db log, so this run proves nothing:\n%s", logs)
	}
	if tr := bundleText(t, run, "transcript.jsonl"); !strings.Contains(tr, `"step":"check:db-roles"`) {
		t.Errorf("transcript has no login role check:\n%s", tr)
	}
}

// TestL4RoleCreatedByAppPasses: an app whose startup creates the role it
// was first refused for is healthy.
func TestL4RoleCreatedByAppPasses(t *testing.T) {
	run := runL4AppScript(t,
		`psql -h db -U late -d demoapp -c 'SELECT 1'; psql "$DATABASE_URL" -c 'CREATE ROLE late LOGIN' && psql -h db -U late -d demoapp -c 'SELECT 1' && exec sleep 2147483647`, "")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s/%s: %s", run.Status, run.FailureKind, run.Summary)
	}
	if logs := bundleText(t, run, "logs-db.txt"); !strings.Contains(logs, `role "late" does not exist`) {
		t.Errorf("the app was never refused, so this run proves nothing:\n%s", logs)
	}
}

const fixtureStamp = "2026-01-02 03:04:05.678 UTC [77] "

// loginLog is what a server logs for one TCP or socket login attempt.
func loginLog(host, session, user, app, sqlstate, refusal string) string {
	line := func(state, who, text string) string {
		return fmt.Sprintf("%srf-drill[%s %s %s %s]rf %s\n", fixtureStamp, state, host, session, who, text)
	}
	out := line("00000", "[unknown]", "LOG:  connection received: host="+host)
	if !strings.Contains(refusal, "pg_hba.conf") {
		authorized := "LOG:  connection authorized: user=" + user + " database=app"
		if app != "" {
			authorized += " application_name=" + app
		}
		out += line("00000", user, authorized)
	}
	if sqlstate != "" {
		out += line(sqlstate, user, "FATAL:  "+refusal)
	}
	return out
}

func TestLoginScan(t *testing.T) {
	const remote = "172.18.0.3"
	noRole := func(role string) string { return fmt.Sprintf("role %q does not exist", role) }
	for _, c := range []struct {
		name, log string
		want      []string
	}{
		{"missing role from another container", loginLog(remote, "a.1", "oc_admin", "", "28000", noRole("oc_admin")), []string{"oc_admin"}},
		{"IPv6 client", loginLog("fd00::3", "a.1", "oc_admin", "psql", "28000", noRole("oc_admin")), []string{"oc_admin"}},
		{"translated messages", strings.NewReplacer("[unknown]", "[unbekannt]", "connection authorized: user", "Verbindung autorisiert: Benutzer").Replace(
			loginLog(remote, "a.1", "oc_admin", "", "28000", "Rolle existiert nicht")), []string{"oc_admin"}},
		{"odd characters", loginLog(remote, "a.1", "a]b%c [d", "", "28000", noRole("x")), []string{"a]b%c [d"}},
		{"repeated refusals are one role", loginLog(remote, "a.1", "x", "", "28000", noRole("x")) + loginLog(remote, "a.2", "x", "", "28000", noRole("x")), []string{"x"}},
		{"remote pg_isready", loginLog(remote, "a.1", "root", "pg_isready", "28000", noRole("root")), nil},
		{"remote pg_isready over TLS", loginLog(remote, "a.1", "root", "pg_isready SSL enabled (protocol=TLSv1.3)", "28000", noRole("root")), nil},
		{"unix socket", loginLog("[local]", "a.1", "root", "psql", "28000", noRole("root")), nil},
		{"IPv4 loopback", loginLog("127.0.0.1", "a.1", "root", "psql", "28000", noRole("root")), nil},
		{"IPv6 loopback", loginLog("::1", "a.1", "root", "psql", "28000", noRole("root")), nil},
		{"pg_hba rejection", loginLog(remote, "a.1", "ghost", "", "28000", "pg_hba.conf rejects connection"), nil},
		{"pg_hba rejection, translated", strings.ReplaceAll(loginLog(remote, "a.1", "ghost", "", "28000", "pg_hba.conf rejects connection"), "[unknown]", "[unbekannt]"), nil},
		{"missing database", loginLog(remote, "a.1", "app", "", "3D000", "database does not exist"), nil},
		{"accepted login", loginLog(remote, "a.1", "app", "", "", ""), nil},
		{"app text without the prefix", "FATAL:  role \"x\" does not exist\n", nil},
	} {
		scan := &loginScan{}
		for line := range strings.Lines(c.log) {
			scan.line(strings.TrimSuffix(line, "\n"))
		}
		if !slices.Equal(scan.refused, c.want) {
			t.Errorf("%s: refused = %q; want %q", c.name, scan.refused, c.want)
		}
	}
}

// dockerFrame wraps text in the daemon's multiplexed log framing
// (1 = stdout, 2 = stderr).
func dockerFrame(stream byte, text string) []byte {
	head := make([]byte, 8, 8+len(text))
	head[0] = stream
	binary.BigEndian.PutUint32(head[4:], uint32(len(text)))
	return append(head, text...)
}

// TestLoginScanChattyServer buries one refusal in megabytes of log, with
// an unterminated stdout line and an oversized statement around it.
func TestLoginScanChattyServer(t *testing.T) {
	var log bytes.Buffer
	chatter := func(from int) {
		for i := range 20000 {
			log.Write(dockerFrame(2, loginLog("172.18.0.3", fmt.Sprintf("b.%x", from+i), "app", "", "", "")))
		}
	}
	chatter(0)
	log.Write(dockerFrame(2, "\tSTATEMENT "+strings.Repeat("x", 1<<20)+"\n"))
	refusal := loginLog("172.18.0.3", "a.1", "oc_admin", "", "28000", "role missing")
	log.Write(dockerFrame(2, refusal[:len(refusal)-40]))
	log.Write(dockerFrame(1, "creating subdirectories ... "))
	log.Write(dockerFrame(2, refusal[len(refusal)-40:]))
	chatter(20000)

	scan := &loginScan{}
	if err := scanLogStream(&log, scan.line, scan.line); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(scan.refused, []string{"oc_admin"}) {
		t.Errorf("refused = %q; want [oc_admin]", scan.refused)
	}
	if n := len(scan.young) + len(scan.old); n > 2*maxLogSessions {
		t.Errorf("scan holds %d sessions; want at most %d", n, 2*maxLogSessions)
	}
}

func TestPGLogCleaner(t *testing.T) {
	in := "initdb output\n" +
		fixtureStamp + "rf-drill[00000  a.0 ]rf LOG:  database system is ready\n" +
		loginLog("172.18.0.3", "a.1", "oc_admin", "", "28000", "role missing") +
		fixtureStamp + "rf-drill[00000 172.18.0.3 a.2 app]rf LOG:  statement: UPDATE users\n\tSET password = 'hunter2'\n" +
		fixtureStamp + "rf-drill[42P01 172.18.0.3 a.2 app]rf ERROR:  relation missing\n\tcontinued\n"
	want := "initdb output\n" +
		fixtureStamp + "LOG:  database system is ready\n" +
		fixtureStamp + "FATAL:  role missing\n" +
		fixtureStamp + "ERROR:  relation missing\n\tcontinued\n"
	if got := cleanPGLog(in); got != want {
		t.Errorf("cleaned log =\n%s\nwant\n%s", got, want)
	}
	if plain := "app says hi\n\tindented"; cleanPGLog(plain) != plain {
		t.Errorf("text without the prefix changed: %q", cleanPGLog(plain))
	}
}
