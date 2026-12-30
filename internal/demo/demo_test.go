// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package demo

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/runbook"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type quiet struct{}

func (quiet) Publish(string, any) {}

func seeded(t *testing.T) (*store.Store, *mapping.Mapper, *Lab) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "refloat.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	g := graph.New(st)
	mapper := mapping.New(st, g, log)
	lab := New(time.Now())
	eng := drill.NewEngine(st, g, box, quiet{}, dir, log)
	eng.SetSimulator(lab.Drills.Simulate)
	err = lab.Seed(context.Background(), Deps{
		Store: st, Mapper: mapper, Engine: eng,
		Runbook:   runbook.New(st, g, mapper, score.New(st), dir),
		DockerCol: dockercol.NewWithClient(st, g, log, lab.Docker),
		ResticCol: resticcol.NewWithLister(st, g, box, log, lab.Restic),
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return st, mapper, lab
}

func TestSeedTellsTheLabsStory(t *testing.T) {
	st, mapper, lab := seeded(t)

	svcs, err := st.ListServices()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, s := range svcs {
		ids[s.Name] = s.ID
	}
	for _, svc := range svcs {
		if f, ok := serviceFacts[svc.Name]; ok && (svc.DisplayName != f.display || svc.Tier != f.tier) {
			t.Errorf("service %s is %q/%s; want %q/%s", svc.Name, svc.DisplayName, svc.Tier, f.display, f.tier)
		}
	}
	for name := range serviceFacts {
		if ids[name] == "" {
			t.Errorf("service %s was not synthesized", name)
		}
	}

	// Strong matches are confirmed by the heuristics; weak ones wait in triage.
	pending, err := st.ListMappings(store.MappingFilter{Statuses: []string{"suggested"}})
	if err != nil {
		t.Fatal(err)
	}
	waiting := map[string]bool{}
	for _, m := range pending {
		for name, id := range ids {
			if id == m.ServiceID {
				waiting[name] = true
			}
		}
	}
	if !waiting["home-automation"] || !waiting["media-server"] {
		t.Errorf("triage holds %v; want home-automation and media-server", waiting)
	}

	rpos, err := mapper.RPOForServices(lab.Start)
	if err != nil {
		t.Fatal(err)
	}
	if r := rpos[ids["paperwork"]]; !r.Mapped || !r.Breach {
		t.Errorf("paperwork RPO = %+v; want a mapped breach", r)
	}
	if r := rpos[ids["photos"]]; !r.Mapped || r.Breach {
		t.Errorf("photos RPO = %+v; want mapped, within policy", r)
	}
	if r := rpos[ids["reverse-proxy"]]; r.Mapped {
		t.Errorf("reverse-proxy RPO = %+v; want unmapped", r)
	}

	runs, err := st.ListDrillRuns(store.DrillRunFilter{ServiceID: ids["paperwork"]})
	if err != nil {
		t.Fatal(err)
	}
	var failed int
	for _, r := range runs {
		if r.Status == "failed" {
			failed++
			if r.FailureKind != drill.FailProbe {
				t.Errorf("paperwork failure kind = %q", r.FailureKind)
			}
		}
		if r.StartedAt >= store.FormatTime(lab.Start) {
			t.Errorf("run %s started %s; want it in the past", r.ID, r.StartedAt)
		}
	}
	if failed != 2 {
		t.Errorf("paperwork failed runs = %d; want 2", failed)
	}

	changes, err := st.ListGraphChanges(store.ChangeFilter{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	cycles := map[string]bool{}
	for _, c := range changes {
		cycles[c.CycleTS] = true
	}
	if len(cycles) != 3 {
		t.Errorf("timeline has %d cycles; want the 3 drift cycles", len(cycles))
	}

	exports, err := st.ListRunbookExports()
	if err != nil || len(exports) != 2 {
		t.Fatalf("exports = %d (%v); want 2", len(exports), err)
	}
}

func TestSimulatedDrillsKeepRunning(t *testing.T) {
	d := &Drills{}
	var steps []string
	err := d.Simulate(context.Background(), 2, "photos", func(name, _ string) { steps = append(steps, name) })
	if err != nil || len(steps) != 3 {
		t.Fatalf("L2 photos: steps %v, err %v", steps, err)
	}
	if err := d.Simulate(context.Background(), 3, "paperwork", func(string, string) {}); drill.Classify(err) != drill.FailProbe {
		t.Fatalf("paperwork L3 err = %v; want a probe failure", err)
	}
}

func TestReposKeepTakingSnapshots(t *testing.T) {
	start := time.Now()
	r := NewRestic(start)
	before, err := r.Snapshots(context.Background(), localRepo())
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return start.Add(7 * time.Hour) }
	after, err := r.Snapshots(context.Background(), localRepo())
	if err != nil {
		t.Fatal(err)
	}
	newest := func(s []resticSnap) time.Time { return s[len(s)-1].Time }
	if !newest(after).After(newest(before)) {
		t.Error("no new snapshot after seven hours")
	}
}

type resticSnap = restic.Snapshot

func localRepo() restic.Repo { return restic.Repo{URI: LocalRepo} }
