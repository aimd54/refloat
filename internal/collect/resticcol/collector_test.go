// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package resticcol

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// The integration test drives the real pinned binary against a scratch
// repository. Repo creation (init/backup) happens via direct exec here in
// the test harness: deliberately NOT through internal/restic, which
// exposes read operations only.
func TestCollectorAgainstRealRepo(t *testing.T) {
	bin, err := restic.ResolveBinary("")
	if err != nil {
		t.Skipf("restic binary unavailable (run `make tools`): %v", err)
	}

	dir := t.TempDir()
	repoPath := filepath.Join(dir, "repo")
	dataPath := filepath.Join(dir, "lab-data")
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataPath, "photo.jpg"), []byte("fake image bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataPath, "db.sql"), []byte("-- dump"), 0o644); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"RESTIC_REPOSITORY="+repoPath,
		"RESTIC_PASSWORD=test-repo-password",
		"RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"),
	)
	for _, args := range [][]string{
		{"init"},
		{"backup", "--tag", "demo-app", dataPath},
	} {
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
	defer st.Close()
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}

	repo, err := st.CreateBackupRepo("restic", repoPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Encrypt([]byte("test-repo-password"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecret(repo.PasswordSecret, ct); err != nil {
		t.Fatal(err)
	}

	g := graph.New(st)
	col := New(st, g, box, tools.New(st, dir).Lister, slog.New(slog.DiscardHandler))
	sum, err := col.Run(context.Background())
	if err != nil {
		t.Fatalf("collector run: %v", err)
	}
	if sum.Entities < 2 {
		t.Fatalf("summary = %+v; want repo + snapshot entities", sum)
	}

	repoEnt, err := st.EntityByKey(graph.KindBackupRepo, "restic/"+repoPath)
	if err != nil || repoEnt == nil {
		t.Fatalf("BackupRepo entity missing: %v", err)
	}
	var attrs map[string]any
	if err := json.Unmarshal(repoEnt.Attrs, &attrs); err != nil {
		t.Fatal(err)
	}
	if attrs["snapshot_count"].(float64) != 1 {
		t.Errorf("snapshot_count = %v; want 1", attrs["snapshot_count"])
	}
	if attrs["newest_snapshot_time"] == nil {
		t.Error("newest_snapshot_time missing: RPO would be unmeasurable")
	}

	snaps, err := st.ListEntities(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
	if err != nil || len(snaps) != 1 {
		t.Fatalf("BackupSnapshot entities = %d, %v; want 1", len(snaps), err)
	}
	var snapAttrs map[string]any
	_ = json.Unmarshal(snaps[0].Attrs, &snapAttrs)
	tags, _ := json.Marshal(snapAttrs["tags"])
	if !strings.Contains(string(tags), "demo-app") {
		t.Errorf("snapshot tags = %s; want demo-app", tags)
	}

	// A second run must not fail and must not duplicate entities.
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatalf("second run: %v", err)
	}
	snaps, _ = st.ListEntities(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
	if len(snaps) != 1 {
		t.Errorf("after second run: %d snapshot entities; want 1", len(snaps))
	}
}

func TestRunWithoutReposIsCalm(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}
	col := New(st, graph.New(st), box, tools.New(st, dir).Lister, slog.New(slog.DiscardHandler))
	sum, err := col.Run(context.Background())
	if err != nil {
		t.Fatalf("run with no repos should not error: %v", err)
	}
	if sum.Note == "" {
		t.Error("expected an explanatory note")
	}
}
