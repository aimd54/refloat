// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/moby/moby/client"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type harness struct {
	st     *store.Store
	g      *graph.Service
	box    *secret.Box
	engine *Engine
	svcID  string
	repoID string
	dir    string
}

type nopBus struct{}

func (nopBus) Publish(string, any) {}

// newHarness builds a full drill environment: scratch restic repo with
// real data, graph fixtures, a service with a confirmed mapping.
// extraFiles are written into the backed-up directory before the
// snapshot (L3 seeds dump artifacts this way).
func newHarness(t *testing.T, password string, extraFiles map[string]string) *harness {
	t.Helper()
	bin, err := restic.ResolveBinary("")
	if err != nil {
		t.Skipf("restic unavailable (run `make tools`): %v", err)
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
	for name, content := range extraFiles {
		if err := os.WriteFile(filepath.Join(dataPath, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(),
		"RESTIC_REPOSITORY="+repoPath,
		"RESTIC_PASSWORD=correct-repo-password",
		"RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"))
	for _, args := range [][]string{{"init"}, {"backup", "--tag", "appdata", dataPath}} {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, out)
		}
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

	// Graph fixture: one container with attrs rich enough for L0.
	ts := store.Now()
	ctID, err := g.UpsertNode(ts, graph.KindContainer, "e1/container/appdata", "docker:e1", map[string]any{
		"name": "appdata", "image": "nginx:1.27", "repo_digest": "nginx@sha256:feed",
		"env":    []string{"TZ=Etc/UTC"},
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

	repo, err := st.CreateBackupRepo("restic", repoPath, nil)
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

	// Populate BackupSnapshot entities via the real collector.
	col := resticcol.New(st, g, box, tools.New(st, dir).Lister, slog.New(slog.DiscardHandler))
	if password == "correct-repo-password" {
		if _, err := col.Run(context.Background()); err != nil {
			t.Fatalf("restic collector: %v", err)
		}
	}

	subject := mapping.Subject{RepoID: repo.ID, Path: dataPath}.String()
	if err := st.CreateAssertedMapping(svc.ID, "backup_path", subject, "test fixture"); err != nil {
		t.Fatal(err)
	}

	engine := NewEngine(st, g, box, nopBus{}, dir, slog.New(slog.DiscardHandler))
	engine.SetRefresher(col)
	return &harness{st: st, g: g, box: box, engine: engine, svcID: svc.ID, repoID: repo.ID, dir: dir}
}

// runDrill creates the drill, executes it synchronously, and returns
// the finished run.
func (h *harness) runDrill(t *testing.T, level int) store.DrillRun {
	t.Helper()
	d, err := h.st.CreateDrill(h.svcID, level, DefaultSchedule(level), nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")
	runs, err := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if err != nil || len(runs) != 1 {
		t.Fatalf("drill runs: %v %v", runs, err)
	}
	return runs[0]
}

func TestL1RepoCheckPasses(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	run := h.runDrill(t, 1)
	if run.Status != "passed" {
		t.Fatalf("L1 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	if run.EvidencePath == "" {
		t.Fatal("no evidence bundle")
	}
	transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(transcript), "correct-repo-password") {
		t.Fatal("evidence transcript leaks the repo password")
	}
	if !strings.Contains(string(transcript), "no errors were found") {
		t.Errorf("transcript should carry restic check output")
	}
}

func TestL1WrongPasswordIsRepoUnreachable(t *testing.T) {
	h := newHarness(t, "wrong-password", nil)
	run := h.runDrill(t, 1)
	if run.Status != "failed" || run.FailureKind != FailRepoUnreachable {
		t.Fatalf("L1 wrong pw = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailRepoUnreachable, run.Summary)
	}
	// The password itself must not leak into the failure summary.
	if strings.Contains(run.Summary, "wrong-password") {
		t.Fatal("failure summary leaks the password")
	}
}

func TestL2SampleRestore(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	run := h.runDrill(t, 2)
	if run.Status != "passed" {
		t.Fatalf("L2 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["files_restored"].(float64) == 0 {
		t.Error("no files restored")
	}
	if metrics["bytes_restored"].(float64) == 0 {
		t.Error("no bytes restored")
	}
	if _, ok := metrics["full_restore_estimate_s"]; !ok {
		t.Error("missing full-restore extrapolation")
	}
	// Scratch space must be reclaimed.
	if _, err := os.Stat(filepath.Join(h.dir, "drill-scratch", run.ID)); !os.IsNotExist(err) {
		t.Error("drill scratch workspace not cleaned up")
	}
}

func TestL2WithoutMappingIsSnapshotMissing(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	svc, _, err := h.st.EnsureServiceAuto("lonely-service")
	if err != nil {
		t.Fatal(err)
	}
	d, err := h.st.CreateDrill(svc.ID, 2, DefaultSchedule(2), nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")
	runs, _ := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if len(runs) != 1 || runs[0].FailureKind != FailSnapshotMissing {
		t.Fatalf("unmapped L2 = %+v; want %s", runs, FailSnapshotMissing)
	}
}

func TestL0ComposeResurrection(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	run := h.runDrill(t, 0)
	if run.Status != "passed" {
		t.Fatalf("L0 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	composeArtifact, err := ReadBundleFile(run.EvidencePath, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(composeArtifact), "nginx@sha256:feed") {
		t.Error("L0 artifact should pin the observed digest")
	}
}

func TestBudgetTimeout(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	budgets, _ := json.Marshal(Budgets{MaxWallClock: "1ns"})
	d, err := h.st.CreateDrill(h.svcID, 1, DefaultSchedule(1), budgets, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")
	runs, _ := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if len(runs) != 1 || runs[0].Status != "failed" {
		t.Fatalf("budget run = %+v", runs)
	}
	if k := runs[0].FailureKind; k != FailBudget && k != FailRepoUnreachable {
		// A 1ns deadline can surface as either depending on where the
		// context fires; budget_exceeded is the expected common case.
		t.Errorf("failure kind = %s", k)
	}
}

// TestDockerRunnerGuardrails needs the local daemon; it creates only
// rf-drill- prefixed, labeled objects and removes them.
func TestDockerRunnerGuardrails(t *testing.T) {
	runner, err := NewDockerRunner("")
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	defer runner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := runner.cli.Ping(ctx, client.PingOptions{}); err != nil {
		t.Skipf("docker daemon unreachable: %v", err)
	}

	// Guardrails: names without the prefix are refused outright.
	if _, err := runner.CreateNetwork(ctx, "innocent-network"); err == nil {
		t.Fatal("runner created a non-prefixed network")
	}
	if err := runner.CreateVolume(ctx, "innocent-volume"); err == nil {
		t.Fatal("runner created a non-prefixed volume")
	}
	if err := runner.EnsureImage(ctx, "nginx:latest"); err == nil {
		t.Fatal("runner agreed to pull an image by tag")
	}

	// Real objects: created prefixed + labeled, then reaped by GC.
	name := fmt.Sprintf("rf-drill-test-%d", time.Now().UnixNano())
	if _, err := runner.CreateNetwork(ctx, name+"-net"); err != nil {
		t.Fatalf("create network: %v", err)
	}
	if err := runner.CreateVolume(ctx, name+"-vol"); err != nil {
		t.Fatalf("create volume: %v", err)
	}
	removed, err := runner.RemoveDrillObjects(ctx, 0)
	if err != nil {
		t.Fatalf("gc: %v", err)
	}
	if removed < 2 {
		t.Errorf("gc removed %d objects; want ≥ 2", removed)
	}

	// Leak check: nothing drill-labeled may remain.
	left, err := runner.RemoveDrillObjects(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("leak check: %d drill objects remained", left)
	}
}
