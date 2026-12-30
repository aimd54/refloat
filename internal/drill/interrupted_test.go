// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// listingDaemon lists fixed drill objects and records what is deleted.
type listingDaemon struct {
	mu      sync.Mutex
	deleted []string
}

func newListingDaemon(t *testing.T, containers, networks, volumes []string) (*listingDaemon, string) {
	t.Helper()
	f := &listingDaemon{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.52")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			f.mu.Lock()
			f.deleted = append(f.deleted, path.Base(r.URL.Path))
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var reply any
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			return
		case !strings.Contains(r.URL.Query().Get("filters"), DrillLabel+"=true"):
			http.Error(w, "listing without the drill label", http.StatusBadRequest)
			return
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			items := []map[string]any{}
			for _, name := range containers {
				items = append(items, map[string]any{"Id": "id-" + name, "Names": []string{"/" + name}, "Labels": drillLabels()})
			}
			reply = items
		case strings.HasSuffix(r.URL.Path, "/networks"):
			items := []map[string]any{}
			for _, name := range networks {
				items = append(items, map[string]any{"Id": "id-" + name, "Name": name, "Labels": drillLabels()})
			}
			reply = items
		case strings.HasSuffix(r.URL.Path, "/volumes"):
			items := []map[string]any{}
			for _, name := range volumes {
				items = append(items, map[string]any{"Name": name, "Labels": drillLabels()})
			}
			reply = map[string]any{"Volumes": items}
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return f, "tcp://" + strings.TrimPrefix(srv.URL, "http://")
}

func TestStartClosesInterruptedRuns(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDrill(svc.ID, 4, DefaultSchedule(4), nil, "", "", "drill-box")
	if err != nil {
		t.Fatal(err)
	}
	offline, err := st.CreateDrill(svc.ID, 3, DefaultSchedule(3), nil, "", "", "offline-box")
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	interruptedOffline, err := st.CreateDrillRun(offline.ID)
	if err != nil {
		t.Fatal(err)
	}

	base := sandboxBase(4, d.ID)
	daemon, host := newListingDaemon(t,
		[]string{base + "-db", "rf-drill-l4-other-db"},
		[]string{base + "-net", "rf-drill-l4-other-net"},
		[]string{base + "-v0", "rf-drill-l4-other-v0"})
	if err := st.PutSetting("drill.runners", map[string]any{"profiles": []map[string]string{
		{"name": "drill-box", "docker_host": host},
		{"name": "offline-box", "docker_host": "tcp://127.0.0.1:1"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting("drill.runner", map[string]string{"docker_host": "tcp://127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}

	engine := NewEngine(st, graph.New(st), nil, nopBus{}, t.TempDir(), slog.New(slog.DiscardHandler))
	current, err := st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Start returns once its context is done, after the clean-up.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	engine.Start(ctx)

	slices.Sort(daemon.deleted)
	want := []string{"id-" + base + "-db", base + "-net", base + "-v0"}
	if !slices.Equal(daemon.deleted, want) {
		t.Errorf("deleted %q; want %q", daemon.deleted, want)
	}
	for _, tc := range []struct{ id, status, summary string }{
		{interrupted.ID, "failed", "refloat stopped"},
		{interruptedOffline.ID, "failed", "could not be removed yet"},
		{current.ID, "running", ""},
	} {
		run, err := st.DrillRunByID(tc.id)
		if err != nil || run == nil {
			t.Fatalf("run %s: %v %v", tc.id, run, err)
		}
		if run.Status != tc.status || !strings.Contains(run.Summary, tc.summary) {
			t.Errorf("run = %s %q; want %s %q", run.Status, run.Summary, tc.status, tc.summary)
		}
	}
}
