// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package score

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

func fixture(t *testing.T) (*store.Store, *Computer, store.Service) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	g := graph.New(st)
	ctID, err := g.UpsertNode(store.Now(), graph.KindContainer, "e1/container/app", "docker:e1", map[string]any{
		"name": "app",
		"mounts": []map[string]any{
			{"type": "bind", "source": "/srv/app/data", "destination": "/data", "rw": true},
			{"type": "bind", "source": "/srv/app/cache", "destination": "/cache", "rw": true},
			{"type": "bind", "source": "/etc/localtime", "destination": "/etc/localtime", "rw": false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(svc.ID, []string{ctID}); err != nil {
		t.Fatal(err)
	}
	return st, New(st), svc
}

func passDrill(t *testing.T, st *store.Store, svcID string, level int) {
	t.Helper()
	d, err := st.CreateDrill(svcID, level, "0 3 * * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	rto := int64(60000)
	if err := st.FinishDrillRun(run.ID, "passed", "", &rto, nil, "", "ok"); err != nil {
		t.Fatal(err)
	}
}

func TestScoreZeroWithoutEvidence(t *testing.T) {
	_, c, svc := fixture(t)
	res, err := c.ForService(svc, mapping.RPO{Mapped: false}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Score != 0 {
		t.Errorf("score with no drills and no mapping = %d; want 0", res.Score)
	}
	if res.Inputs.DeepestLevel != -1 {
		t.Errorf("deepest level = %d; want -1", res.Inputs.DeepestLevel)
	}
}

func TestScoreComposition(t *testing.T) {
	st, c, svc := fixture(t)
	passDrill(t, st, svc.ID, 2)

	// One of two writable mounts is mapped.
	subj := mapping.Subject{RepoID: "r1", Path: "/srv/app/data"}.String()
	if err := st.CreateAssertedMapping(svc.ID, "backup_path", subj, "test"); err != nil {
		t.Fatal(err)
	}

	age := int64(3600) // fresh backup, well within silver policy
	rpo := mapping.RPO{Mapped: true, MeasuredSeconds: &age, PolicySeconds: 72 * 3600}
	res, err := c.ForService(svc, rpo, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	in := res.Inputs
	if in.DeepestLevel != 2 || in.WDepth != 0.6 {
		t.Errorf("depth inputs = %+v", in)
	}
	if in.RecencyDecay < 0.99 {
		t.Errorf("fresh pass should have decay ≈ 1, got %f", in.RecencyDecay)
	}
	if in.RPOFactor != 1 {
		t.Errorf("rpo factor = %f; want 1", in.RPOFactor)
	}
	if in.VolumeCoverage != 0.5 {
		t.Errorf("coverage = %f; want 0.5 (1 of 2 rw mounts)", in.VolumeCoverage)
	}
	// 0.6 × ~1 × 1 × 0.5 ≈ 30
	if res.Score < 28 || res.Score > 31 {
		t.Errorf("score = %d; want ≈ 30", res.Score)
	}
}

func TestRPOFactorPenalties(t *testing.T) {
	stale := int64(6 * 24 * 3600) // 6 days old
	cases := []struct {
		rpo  mapping.RPO
		want float64
	}{
		{mapping.RPO{Mapped: false}, 0},
		{mapping.RPO{Mapped: true}, 0.1}, // mapped, nothing covering
		{mapping.RPO{Mapped: true, MeasuredSeconds: &stale, PolicySeconds: 72 * 3600}, 0.5},
	}
	for i, c := range cases {
		if got := rpoFactor(c.rpo); got != c.want {
			t.Errorf("case %d: rpoFactor = %f; want %f", i, got, c.want)
		}
	}
}

func TestLabScoreTierWeighting(t *testing.T) {
	st, c, _ := fixture(t)
	gold, _, _ := st.EnsureServiceAuto("gold-svc")
	_ = st.UpdateService(gold.ID, "", "gold", "")
	gold.Tier = "gold"
	bronze, _, _ := st.EnsureServiceAuto("bronze-svc")
	_ = st.UpdateService(bronze.ID, "", "bronze", "")
	bronze.Tier = "bronze"

	results := map[string]Result{
		gold.ID:   {Score: 100},
		bronze.ID: {Score: 0},
	}
	lab := c.LabScore(results, []store.Service{gold, bronze})
	// gold weight 3, bronze 1 → (300+0)/4 = 75
	if lab != 75 {
		t.Errorf("lab score = %d; want 75", lab)
	}
}
