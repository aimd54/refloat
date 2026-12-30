// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

func TestCoveringSubjectNarrowsToTheRestoredPath(t *testing.T) {
	candidates := []mapping.Subject{
		{RepoID: "r1", Path: "/srv"},
		{RepoID: "r2", Path: "/data/photos/library"},
	}
	cases := []struct {
		source string
		want   mapping.Subject
		ok     bool
	}{
		{"/srv/app/data", mapping.Subject{RepoID: "r1", Path: "/srv/app/data"}, true},       // mount inside the backup
		{"/srv", mapping.Subject{RepoID: "r1", Path: "/srv"}, true},                         // exact
		{"/data/photos", mapping.Subject{RepoID: "r2", Path: "/data/photos/library"}, true}, // backup inside the mount
		{"/var/lib/docker/volumes/x/_data", mapping.Subject{}, false},                       // not backed up
		{"", mapping.Subject{}, false},                                                      // no source
	}
	for _, c := range cases {
		got, ok := CoveringSubject(c.source, candidates)
		if ok != c.ok || got != c.want {
			t.Errorf("CoveringSubject(%q) = %+v, %v; want %+v, %v", c.source, got, ok, c.want, c.ok)
		}
	}
}

// oneShotEngine is an engine over a fresh store with one service whose
// single container is enough for an L0 drill (no restic, no daemon).
func oneShotEngine(t *testing.T) (*Engine, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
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
	ctID, err := g.UpsertNode(store.Now(), graph.KindContainer, "e1/container/web", "docker:e1", map[string]any{
		"name": "web", "image": "nginx:1.27", "repo_digest": "nginx@sha256:feed", "state": "running",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := st.EnsureServiceAuto("web")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(svc.ID, []string{ctID}); err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDrill(svc.ID, 0, DefaultSchedule(0), nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(st, g, box, nopBus{}, dir, slog.New(slog.DiscardHandler)), st, d.ID
}

func TestRunSyncReturnsTheFinishedRun(t *testing.T) {
	engine, _, drillID := oneShotEngine(t)
	run, err := engine.RunSync(context.Background(), drillID, "rehearse")
	if err != nil {
		t.Fatal(err)
	}
	if run.FinishedAt == nil || run.Status == "running" {
		t.Fatalf("run not finished: %+v", run)
	}
	if run.Status != "passed" {
		t.Errorf("L0 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	if run.EvidencePath == "" {
		t.Error("no evidence bundle")
	}
}

func TestRunSyncHonorsACancelledContext(t *testing.T) {
	engine, st, drillID := oneShotEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := engine.RunSync(ctx, drillID, "rehearse"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want context.Canceled", err)
	}
	runs, err := st.ListDrillRuns(store.DrillRunFilter{DrillID: drillID})
	if err != nil || len(runs) != 0 {
		t.Errorf("a cancelled RunSync recorded runs: %+v %v", runs, err)
	}
	if _, err := engine.RunSync(context.Background(), "no-such-drill", "rehearse"); err == nil {
		t.Error("unknown drill: want an error")
	}
}

func TestRunSyncStreamsProgress(t *testing.T) {
	engine, _, drillID := oneShotEngine(t)
	var steps []string
	engine.SetProgress(func(step, detail, errText string) { steps = append(steps, step) })
	if _, err := engine.RunSync(context.Background(), drillID, "rehearse"); err != nil {
		t.Fatal(err)
	}
	if len(steps) < 3 || steps[0] != "start" || steps[len(steps)-1] != "result" {
		t.Errorf("progress steps = %v; want start ... result", steps)
	}
}
