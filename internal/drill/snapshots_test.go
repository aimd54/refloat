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
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/borg"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/store"
)

// kindHarness is newHarness or newToolHarness, by kind.
func kindHarness(t *testing.T, kind string) *harness {
	t.Helper()
	if kind == backup.KindRestic {
		return newHarness(t, "correct-repo-password", nil)
	}
	return newToolHarness(t, kind, "correct-repo-password")
}

// writer runs the backup tool as the harness's backup job does.
func (h *harness) writer(t *testing.T, kind string, args ...string) []byte {
	t.Helper()
	resolve := map[string]func(string) (string, error){
		backup.KindRestic: restic.ResolveBinary, backup.KindBorg: borg.ResolveBinary, backup.KindKopia: kopia.ResolveBinary}[kind]
	bin, err := resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if kind == backup.KindKopia {
		args = append([]string{"--config-file=" + filepath.Join(h.dir, "writer.config")}, args...)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+filepath.Join(h.dir, "repo"), "RESTIC_PASSWORD=correct-repo-password", "RESTIC_CACHE_DIR="+filepath.Join(h.dir, "cache"),
		"BORG_PASSPHRASE=correct-repo-password", "BORG_BASE_DIR="+filepath.Join(h.dir, "writer"),
		"KOPIA_PASSWORD=correct-repo-password", "KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_LOG_DIR="+filepath.Join(h.dir, "klogs"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", kind, args, err, out)
	}
	return out
}

// backUp snapshots path, in a later second than any earlier snapshot, and
// returns the ID a later remove takes.
func (h *harness) backUp(t *testing.T, kind, path string) string {
	t.Helper()
	time.Sleep(1100 * time.Millisecond)
	switch kind {
	case backup.KindRestic:
		h.writer(t, kind, "backup", path)
		var snap []struct{ ID string }
		if err := json.Unmarshal(h.writer(t, kind, "snapshots", "--json", "--path", path, "--latest", "1"), &snap); err != nil || len(snap) != 1 {
			t.Fatalf("restic snapshots: %v, %v", snap, err)
		}
		return snap[0].ID
	case backup.KindBorg:
		name := "run-" + store.NewID()
		h.writer(t, kind, "create", filepath.Join(h.dir, "repo")+"::"+name, path)
		return name
	default:
		var snap struct{ ID string }
		if err := json.Unmarshal(h.writer(t, kind, "snapshot", "create", path, "--json"), &snap); err != nil {
			t.Fatal(err)
		}
		return snap.ID
	}
}

func (h *harness) remove(t *testing.T, kind, id string) {
	t.Helper()
	switch kind {
	case backup.KindRestic:
		h.writer(t, kind, "forget", id, "--prune")
	case backup.KindBorg:
		h.writer(t, kind, "delete", filepath.Join(h.dir, "repo")+"::"+id)
	default:
		h.writer(t, kind, "snapshot", "delete", id, "--delete")
	}
}

// replaceData leaves name as the only file of the mapped directory.
func (h *harness) replaceData(t *testing.T, name, content string) string {
	t.Helper()
	data := filepath.Join(h.dir, "lab", "appdata")
	if err := os.RemoveAll(data); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return data
}

// restoredFiles runs an L2 drill and returns what it wrote to its scratch
// directory, by file name.
func (h *harness) restoredFiles(t *testing.T) (store.DrillRun, map[string]string) {
	t.Helper()
	files := map[string]string{}
	h.engine.SetProgress(func(step, _, _ string) {
		if step != "restore" {
			return
		}
		err := filepath.WalkDir(filepath.Join(h.engine.dataDir, scratchDir), func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() && d.Name() == toolStateDir {
				return filepath.SkipDir
			}
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			raw, err := os.ReadFile(p)
			files[filepath.Base(p)] = string(raw)
			return err
		})
		if err != nil {
			t.Error(err)
		}
	})
	return h.runDrill(t, 2), files
}

func transcriptOf(t *testing.T, run store.DrillRun) string {
	t.Helper()
	raw, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

var allKinds = []string{backup.KindRestic, backup.KindBorg, backup.KindKopia}

func TestDrillRestoresABackupMadeAfterTheScan(t *testing.T) {
	for _, kind := range allKinds {
		t.Run(kind, func(t *testing.T) {
			h := kindHarness(t, kind)
			before, err := h.st.ListMappings(store.MappingFilter{})
			if err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(h.dir, "lab", "other")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(other, "note.txt"), []byte("other"), 0o644); err != nil {
				t.Fatal(err)
			}
			h.backUp(t, kind, other)
			h.backUp(t, kind, h.replaceData(t, "second.txt", "made after the scan"))

			run, files := h.restoredFiles(t)
			if run.Status != "passed" {
				t.Fatalf("L2 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
			}
			if len(files) != 1 || files["second.txt"] != "made after the scan" {
				t.Errorf("restored %v; want second.txt of the second backup", files)
			}

			// The RPO and the triage candidates follow the list the drill
			// read, and the transcript names the same snapshot time.
			m := mapping.New(h.st, h.g, slog.New(slog.DiscardHandler))
			rpo, err := m.RPOForServices(time.Now())
			if err != nil {
				t.Fatal(err)
			}
			newest := rpo[h.svcID].NewestSnapshot
			if text := transcriptOf(t, run); newest == "" || !strings.Contains(text, "taken "+newest) {
				t.Errorf("RPO counts from %q, which the transcript does not name:\n%s", newest, text)
			}
			subjects, err := m.SnapshotSubjects()
			if err != nil || len(subjects) != 2 || subjects[1].Path != other {
				t.Errorf("SnapshotSubjects = %+v, %v; want appdata and other", subjects, err)
			}
			after, err := h.st.ListMappings(store.MappingFilter{})
			if err != nil || len(after) != len(before) || after[0].Subject != before[0].Subject {
				t.Errorf("mappings = %+v, %v; want only %+v", after, err, before)
			}
		})
	}
}

func TestDrillIgnoresASnapshotPrunedAfterTheScan(t *testing.T) {
	for _, kind := range allKinds {
		t.Run(kind, func(t *testing.T) {
			h := kindHarness(t, kind)
			h.backUp(t, kind, h.replaceData(t, "kept.txt", "kept"))
			pruned := h.backUp(t, kind, h.replaceData(t, "pruned.txt", "pruned"))
			if run, files := h.restoredFiles(t); run.Status != "passed" || files["pruned.txt"] != "pruned" {
				t.Fatalf("before the prune: %s, restored %v; want pruned.txt", run.Summary, files)
			}
			h.remove(t, kind, pruned)

			run, files := h.restoredFiles(t)
			if run.Status != "passed" {
				t.Fatalf("L2 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
			}
			if len(files) != 1 || files["kept.txt"] != "kept" {
				t.Errorf("restored %v; want kept.txt", files)
			}
		})
	}
}

func TestDrillFailsWhenTheSnapshotsCannotBeListed(t *testing.T) {
	for _, kind := range allKinds {
		t.Run(kind, func(t *testing.T) {
			h := kindHarness(t, kind)
			if err := os.Rename(filepath.Join(h.dir, "repo"), filepath.Join(h.dir, "away")); err != nil {
				t.Fatal(err)
			}
			for _, level := range []int{2, 3, 4} {
				run := h.runDrill(t, level)
				if run.Status != "failed" || run.FailureKind != FailRepoUnreachable || !strings.Contains(run.Summary, "list the snapshots of repo "+h.repoID) {
					t.Errorf("L%d = %s/%s (%s); want %s from the listing", level, run.Status, run.FailureKind, run.Summary, FailRepoUnreachable)
				}
				if text := transcriptOf(t, run); strings.Contains(text, "newest snapshot of") {
					t.Errorf("L%d chose a snapshot from the old list:\n%s", level, text)
				}
			}
		})
	}
}

// TestDrillBoundsTheListing maps a repository whose ssh never answers.
func TestDrillBoundsTheListing(t *testing.T) {
	h := newToolHarness(t, backup.KindBorg, "correct-repo-password")
	ssh := filepath.Join(h.dir, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo, err := h.st.CreateBackupRepo(backup.KindBorg, "ssh://backup.internal/./repo", []string{"BORG_RSH"})
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{repo.PasswordSecret: "pw", repo.SecretKeyPrefix() + "env.BORG_RSH": ssh} {
		ct, err := h.box.Encrypt([]byte(value))
		if err != nil {
			t.Fatal(err)
		}
		if err := h.st.PutSecret(key, ct); err != nil {
			t.Fatal(err)
		}
	}
	subject := mapping.Subject{RepoID: repo.ID, Path: "/srv/app"}.String()
	if err := h.st.CreateAssertedMapping(h.svcID, "backup_path", subject, "test fixture"); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, budget, kind string
		listTimeout        time.Duration
	}{
		{"listing timeout", "10m", FailRepoUnreachable, 3 * time.Second},
		{"drill budget", "3s", FailBudget, 10 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			h.engine.listTimeout = c.listTimeout
			budgets, _ := json.Marshal(Budgets{MaxWallClock: c.budget})
			d, err := h.st.CreateDrill(h.svcID, 2, DefaultSchedule(2), budgets, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			run, err := h.engine.RunSync(context.Background(), d.ID, "manual")
			if err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took > 30*time.Second {
				t.Errorf("the drill took %s", took)
			}
			if run.Status != "failed" || run.FailureKind != c.kind || !strings.Contains(run.Summary, repo.ID) {
				t.Errorf("L2 = %s/%s (%s); want %s about repo %s", run.Status, run.FailureKind, run.Summary, c.kind, repo.ID)
			}
		})
	}
}

func TestDrillWithoutARefresherTellsWhenTheListWasRead(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	h.engine.SetRefresher(nil)
	h.backUp(t, backup.KindRestic, h.replaceData(t, "second.txt", "made after the scan"))
	node, err := h.g.NodeByKey("BackupRepo", "restic/"+filepath.Join(h.dir, "repo"))
	if err != nil || node == nil {
		t.Fatalf("repository node = %v, %v", node, err)
	}
	run, files := h.restoredFiles(t)
	if run.Status != "passed" || files["second.txt"] != "" {
		t.Fatalf("L2 = %s, restored %v; want files of the first backup", run.Summary, files)
	}
	if text := transcriptOf(t, run); !strings.Contains(text, "using the snapshot list of repo "+h.repoID+" read at "+node.LastSeen) {
		t.Errorf("the transcript does not tell when the list was read:\n%s", text)
	}
}

func TestL4RestoresABackupMadeAfterTheScan(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4Harness(t)
	for name, content := range map[string]string{
		"html/second.html":  "<p>second backup</p>",
		"dumps/demoapp.sql": fixtureDump + "INSERT INTO items VALUES (4, 'rudder');\n",
	} {
		if err := os.WriteFile(filepath.Join(h.dir, "lab", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h.backUp(t, backup.KindRestic, filepath.Join(h.dir, "lab"))
	h.engine.SetProbes(l4ProbeLib(t, "4", "/second.html"))

	run := h.runDrill(t, 4)
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	if left, err := docker.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
}

// Other backups of a shared repository, however many, do not hide the newest
// one of a service.
func TestDrillFindsItsSnapshotInABusyRepository(t *testing.T) {
	for kind, others := range map[string]int{backup.KindRestic: 31, backup.KindBorg: 51} {
		t.Run(kind, func(t *testing.T) {
			h := kindHarness(t, kind)
			busy := filepath.Join(h.dir, "lab", "busy")
			if err := os.MkdirAll(busy, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(busy, "file"), []byte("another app"), 0o644); err != nil {
				t.Fatal(err)
			}
			for i := range others {
				if kind == backup.KindBorg {
					h.writer(t, kind, "create", fmt.Sprintf("%s::busy-%d", filepath.Join(h.dir, "repo"), i), busy)
				} else {
					h.writer(t, kind, "backup", busy)
				}
			}
			for level := 1; level <= 2; level++ {
				if run := h.runDrill(t, level); run.Status != "passed" {
					t.Errorf("L%d = %s/%s: %s", level, run.Status, run.FailureKind, run.Summary)
				}
			}
		})
	}
}
