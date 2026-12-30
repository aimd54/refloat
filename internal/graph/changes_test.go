// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"encoding/json"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

func TestAttrChangesIgnoresVolatile(t *testing.T) {
	old := json.RawMessage(`{"image":"app@sha256:aaa","status":"Up 1 minute","health":"starting","env":["A=1"]}`)

	// Only volatile churn: no reported change.
	sameStable := json.RawMessage(`{"image":"app@sha256:aaa","status":"Up 3 hours","health":"healthy","env":["A=1"]}`)
	if got := attrChanges(old, sameStable); len(got) != 0 {
		t.Errorf("volatile-only churn reported changes: %v", got)
	}

	// A real change plus volatile churn: only the real field is reported.
	realChange := json.RawMessage(`{"image":"app@sha256:bbb","status":"Up 3 hours","health":"healthy","env":["A=2"]}`)
	got := attrChanges(old, realChange)
	if len(got) != 2 || got[0] != "env" || got[1] != "image" {
		t.Errorf("attrChanges = %v, want [env image]", got)
	}
}

func TestAttrChangesKeyOrderStable(t *testing.T) {
	a := json.RawMessage(`{"labels":{"x":"1","y":"2"},"image":"i"}`)
	b := json.RawMessage(`{"image":"i","labels":{"y":"2","x":"1"}}`)
	if got := attrChanges(a, b); len(got) != 0 {
		t.Errorf("reordered keys reported as change: %v", got)
	}
}

func latestChange(t *testing.T, st *store.Store, f store.ChangeFilter) store.GraphChange {
	t.Helper()
	rows, err := st.ListGraphChanges(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("no changes for filter %+v", f)
	}
	return rows[0]
}

func TestDriftRecordingLifecycle(t *testing.T) {
	g, st := testService(t)
	nk := "e1/container/app"

	// Cycle 1: appears.
	id, err := g.UpsertNode("2026-07-01T00:00:00.000000000Z", KindContainer, nk, "docker:e1",
		map[string]any{"image": "app@sha256:aaa", "status": "Up 1 minute"})
	if err != nil {
		t.Fatal(err)
	}
	c := latestChange(t, st, store.ChangeFilter{RefIDs: []string{id}})
	if c.ChangeType != ChangeAppeared || c.Label != nk || c.Kind != KindContainer {
		t.Fatalf("first upsert change = %+v, want appeared for %s", c, nk)
	}

	// Cycle 2: volatile-only churn records nothing new.
	before, _ := st.ListGraphChanges(store.ChangeFilter{})
	if _, err := g.UpsertNode("2026-07-02T00:00:00.000000000Z", KindContainer, nk, "docker:e1",
		map[string]any{"image": "app@sha256:aaa", "status": "Up 1 day"}); err != nil {
		t.Fatal(err)
	}
	after, _ := st.ListGraphChanges(store.ChangeFilter{})
	if len(after) != len(before) {
		t.Errorf("volatile churn recorded a change: before=%d after=%d", len(before), len(after))
	}

	// Cycle 3: a real change records 'changed' with the field.
	if _, err := g.UpsertNode("2026-07-03T00:00:00.000000000Z", KindContainer, nk, "docker:e1",
		map[string]any{"image": "app@sha256:bbb", "status": "Up 1 day"}); err != nil {
		t.Fatal(err)
	}
	c = latestChange(t, st, store.ChangeFilter{ChangeTypes: []string{ChangeChanged}})
	var d struct {
		Fields []string `json:"fields"`
	}
	if err := json.Unmarshal(c.Detail, &d); err != nil || len(d.Fields) != 1 || d.Fields[0] != "image" {
		t.Errorf("changed detail = %s, want fields=[image]", c.Detail)
	}

	// Cycle 4: the entity is not re-observed → reconcile records 'disappeared'.
	if _, _, err := g.Reconcile("docker:e1", "2026-07-04T00:00:00.000000000Z"); err != nil {
		t.Fatal(err)
	}
	c = latestChange(t, st, store.ChangeFilter{ChangeTypes: []string{ChangeDisappeared}})
	if c.Label != nk || c.ObjectType != objectEntity {
		t.Errorf("disappeared change = %+v, want entity %s", c, nk)
	}
}

func TestDriftRecordingEdges(t *testing.T) {
	g, st := testService(t)
	ts := "2026-07-01T00:00:00.000000000Z"
	app, _ := g.UpsertNode(ts, KindContainer, "e1/container/app", "docker:e1", nil)
	db, _ := g.UpsertNode(ts, KindContainer, "e1/container/db", "docker:e1", nil)

	if err := g.UpsertEdge(ts, EdgeInput{Src: app, Dst: db, Kind: EdgeDependsOn, Provenance: ProvInferred, Source: "docker:e1", Confidence: 0.6}); err != nil {
		t.Fatal(err)
	}
	c := latestChange(t, st, store.ChangeFilter{ObjectType: objectEdge, ChangeTypes: []string{ChangeAppeared}})
	if c.Kind != EdgeDependsOn {
		t.Fatalf("edge appeared change = %+v", c)
	}
	if c.Label != "Container/e1/container/app → Container/e1/container/db" {
		t.Errorf("edge label = %q, want resolved endpoints", c.Label)
	}

	// Re-observing the same edge does not record a second 'appeared'.
	before, _ := st.ListGraphChanges(store.ChangeFilter{ObjectType: objectEdge})
	if err := g.UpsertEdge("2026-07-02T00:00:00.000000000Z", EdgeInput{Src: app, Dst: db, Kind: EdgeDependsOn, Provenance: ProvInferred, Source: "docker:e1", Confidence: 0.6}); err != nil {
		t.Fatal(err)
	}
	after, _ := st.ListGraphChanges(store.ChangeFilter{ObjectType: objectEdge})
	if len(after) != len(before) {
		t.Errorf("re-observed edge recorded again: before=%d after=%d", len(before), len(after))
	}
}
