// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/borg"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// newToolHarness is newHarness for a borg or kopia repository: a real
// repository made with the tool, inventoried by the real collector, and
// mapped to a service. password is what Refloat is given, which may be
// wrong.
func newToolHarness(t *testing.T, kind, password string) *harness {
	t.Helper()
	var bin string
	var err error
	switch kind {
	case backup.KindBorg:
		bin, err = borg.ResolveBinary("")
	case backup.KindKopia:
		bin, err = kopia.ResolveBinary("")
	}
	if err != nil {
		t.Skipf("%s unavailable: %v", kind, err)
	}

	dir := t.TempDir()
	repoPath := filepath.Join(dir, "repo")
	dataPath := filepath.Join(dir, "lab", "appdata")
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if err := os.WriteFile(filepath.Join(dataPath, fmt.Sprintf("file-%02d.bin", i)),
			[]byte(strings.Repeat(fmt.Sprintf("payload %d ", i), 100)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const realPassword = "correct-repo-password"
	run := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", kind, args, err, out)
		}
	}
	switch kind {
	case backup.KindBorg:
		env := []string{"BORG_PASSPHRASE=" + realPassword, "BORG_BASE_DIR=" + filepath.Join(dir, "writer")}
		run(env, "init", "--encryption=repokey", repoPath)
		// A borg snapshot ID is the archive name, which can be shorter
		// than the 8 characters a restic short ID has.
		run(env, "create", repoPath+"::app", dataPath)
	case backup.KindKopia:
		env := []string{"KOPIA_PASSWORD=" + realPassword, "KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_LOG_DIR=" + filepath.Join(dir, "klogs")}
		cfg := "--config-file=" + filepath.Join(dir, "writer.config")
		run(env, cfg, "repository", "create", "filesystem", "--path", repoPath, "--cache-directory="+filepath.Join(dir, "wcache"))
		run(env, cfg, "snapshot", "create", dataPath)
	}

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
	ctID, err := g.UpsertNode(store.Now(), graph.KindContainer, "e1/container/appdata", "docker:e1", map[string]any{
		"name": "appdata", "image": "nginx:1.27",
		"mounts": []map[string]any{{"type": "bind", "source": dataPath, "destination": "/data", "rw": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := st.EnsureServiceAuto("appdata")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(svc.ID, []string{ctID}); err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateBackupRepo(kind, repoPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Encrypt([]byte(password))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecret(repo.PasswordSecret, ct); err != nil {
		t.Fatal(err)
	}

	opener := tools.New(st, filepath.Join(dir, "refloat"))
	col := resticcol.New(st, g, box, opener.Lister, slog.New(slog.DiscardHandler))
	if password == realPassword {
		if _, err := col.Run(context.Background()); err != nil {
			t.Fatalf("collector over %s: %v", kind, err)
		}
	}
	subject := mapping.Subject{RepoID: repo.ID, Path: dataPath}.String()
	if err := st.CreateAssertedMapping(svc.ID, "backup_path", subject, "test fixture"); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(st, g, box, nopBus{}, filepath.Join(dir, "refloat"), slog.New(slog.DiscardHandler))
	engine.SetTools(opener)
	engine.SetRefresher(col)
	return &harness{st: st, g: g, box: box, engine: engine, svcID: svc.ID, repoID: repo.ID, dir: dir}
}

func TestDrillsOnBorgAndKopia(t *testing.T) {
	for _, kind := range []string{backup.KindBorg, backup.KindKopia} {
		t.Run(kind, func(t *testing.T) {
			h := newToolHarness(t, kind, "correct-repo-password")

			l1 := h.runDrill(t, 1)
			if l1.Status != "passed" {
				t.Fatalf("L1 = %s (%s): %s", l1.Status, l1.FailureKind, l1.Summary)
			}
			transcript, err := ReadBundleFile(l1.EvidencePath, "transcript.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(transcript), kind+" check on repo") {
				t.Errorf("transcript should name the %s check", kind)
			}
			if strings.Contains(string(transcript), "correct-repo-password") {
				t.Fatal("evidence transcript leaks the repo password")
			}

			l2 := h.runDrill(t, 2)
			if l2.Status != "passed" {
				t.Fatalf("L2 = %s (%s): %s", l2.Status, l2.FailureKind, l2.Summary)
			}
			var m map[string]any
			if err := json.Unmarshal(l2.Metrics, &m); err != nil {
				t.Fatal(err)
			}
			// Every fixture file holds 1000 bytes, so the sample's bytes
			// and files must agree exactly.
			files, bytes := m["files_restored"].(float64), m["bytes_restored"].(float64)
			if files == 0 || bytes != files*1000 {
				t.Errorf("L2 metrics = %v; want a sample of whole 1000-byte files", m)
			}
		})
	}
}

func TestBorgAndKopiaWrongPasswordIsRepoUnreachable(t *testing.T) {
	for _, kind := range []string{backup.KindBorg, backup.KindKopia} {
		t.Run(kind, func(t *testing.T) {
			h := newToolHarness(t, kind, "wrong-password")
			run := h.runDrill(t, 1)
			if run.Status != "failed" || run.FailureKind != FailRepoUnreachable {
				t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailRepoUnreachable, run.Summary)
			}
			if strings.Contains(run.Summary, "wrong-password") {
				t.Fatal("failure summary leaks the password")
			}
		})
	}
}
