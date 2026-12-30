// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package retain

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

func TestSweep(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	now := time.Now()

	// Old + fresh observations.
	if _, err := st.InsertObservation("docker", "old", store.FormatTime(now.AddDate(0, 0, -30)), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertObservation("docker", "fresh", store.FormatTime(now), []byte("x")); err != nil {
		t.Fatal(err)
	}

	// One old drill run with an on-disk evidence bundle, one fresh.
	svc, _, _ := st.EnsureServiceAuto("app")
	d, _ := st.CreateDrill(svc.ID, 1, "0 3 * * *", nil, "", "", "")
	oldBundle := filepath.Join(dir, "old.tar.zst")
	freshBundle := filepath.Join(dir, "fresh.tar.zst")
	for _, p := range []string{oldBundle, freshBundle} {
		if err := os.WriteFile(p, []byte("bundle"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldRun, _ := st.CreateDrillRun(d.ID)
	if err := st.FinishDrillRun(oldRun.ID, "passed", "", nil, nil, oldBundle, "ok"); err != nil {
		t.Fatal(err)
	}
	// Backdate the old run past the evidence cutoff.
	if err := st.BackdateDrillRunForTest(oldRun.ID, store.FormatTime(now.AddDate(0, 0, -120))); err != nil {
		t.Fatal(err)
	}
	freshRun, _ := st.CreateDrillRun(d.ID)
	if err := st.FinishDrillRun(freshRun.ID, "passed", "", nil, nil, freshBundle, "ok"); err != nil {
		t.Fatal(err)
	}

	// Twelve exports; keep-10 policy must drop the two oldest.
	var exportDirs []string
	for i := 0; i < 12; i++ {
		ed := filepath.Join(dir, "exports", store.NewID())
		if err := os.MkdirAll(ed, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateRunbookExport("markdown", ed, "hash"); err != nil {
			t.Fatal(err)
		}
		exportDirs = append(exportDirs, ed)
	}

	New(st, slog.New(slog.DiscardHandler)).Sweep(now)

	// Observations: old gone, fresh kept.
	if obs, _ := st.Observations("docker", "old", 10); len(obs) != 0 {
		t.Error("old observation survived the sweep")
	}
	if obs, _ := st.Observations("docker", "fresh", 10); len(obs) != 1 {
		t.Error("fresh observation was pruned")
	}

	// Evidence: old bundle deleted + ref cleared; run row survives.
	if _, err := os.Stat(oldBundle); !os.IsNotExist(err) {
		t.Error("old evidence bundle still on disk")
	}
	if run, _ := st.DrillRunByID(oldRun.ID); run == nil || run.EvidencePath != "" || run.Status != "passed" {
		t.Errorf("old run after sweep = %+v", run)
	}
	if _, err := os.Stat(freshBundle); err != nil {
		t.Error("fresh evidence bundle was deleted")
	}

	// Exports: 10 kept, oldest two dirs removed.
	exports, _ := st.ListRunbookExports()
	if len(exports) != 10 {
		t.Errorf("exports after sweep = %d; want 10", len(exports))
	}
	if _, err := os.Stat(exportDirs[0]); !os.IsNotExist(err) {
		t.Error("oldest export dir still on disk")
	}
	if _, err := os.Stat(exportDirs[11]); err != nil {
		t.Error("newest export dir was deleted")
	}
}
