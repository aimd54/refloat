// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func changesTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestGraphChangesInsertAndFilter(t *testing.T) {
	st := changesTestStore(t)

	rows := []GraphChange{
		{CycleTS: "2026-07-01T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "appeared", Kind: "Container", Label: "e1/container/app", RefID: "id-app"},
		{CycleTS: "2026-07-01T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "appeared", Kind: "Volume", Label: "e1/volume/data", RefID: "id-vol"},
		{CycleTS: "2026-07-02T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "changed", Kind: "Container", Label: "e1/container/app", RefID: "id-app", Detail: json.RawMessage(`{"fields":["image"]}`)},
		{CycleTS: "2026-07-03T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "disappeared", Kind: "Volume", Label: "e1/volume/data", RefID: "id-vol"},
	}
	for _, r := range rows {
		if err := st.InsertGraphChange(r); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	all, err := st.ListGraphChanges(ChangeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("got %d changes, want 4", len(all))
	}
	// Newest-first: the disappearance leads.
	if all[0].ChangeType != "disappeared" || all[0].CycleTS != "2026-07-03T00:00:00.000000000Z" {
		t.Errorf("ordering wrong: first = %+v", all[0])
	}

	changed, err := st.ListGraphChanges(ChangeFilter{ChangeTypes: []string{"changed"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0].ChangeType != "changed" {
		t.Fatalf("type filter: got %+v", changed)
	}
	var d struct {
		Fields []string `json:"fields"`
	}
	if err := json.Unmarshal(changed[0].Detail, &d); err != nil || len(d.Fields) != 1 || d.Fields[0] != "image" {
		t.Errorf("detail round-trip: %s (%v)", changed[0].Detail, err)
	}

	byKind, err := st.ListGraphChanges(ChangeFilter{Kinds: []string{"Volume"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byKind) != 2 {
		t.Errorf("kind filter: got %d, want 2", len(byKind))
	}

	byRef, err := st.ListGraphChanges(ChangeFilter{RefIDs: []string{"id-app"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byRef) != 2 {
		t.Errorf("ref filter: got %d, want 2", len(byRef))
	}

	since, err := st.ListGraphChanges(ChangeFilter{Since: "2026-07-02T00:00:00.000000000Z"})
	if err != nil {
		t.Fatal(err)
	}
	if len(since) != 2 {
		t.Errorf("since filter: got %d, want 2", len(since))
	}
}

func TestPruneGraphChanges(t *testing.T) {
	st := changesTestStore(t)
	for _, ts := range []string{
		"2026-06-01T00:00:00.000000000Z",
		"2026-07-01T00:00:00.000000000Z",
	} {
		if err := st.InsertGraphChange(GraphChange{
			CycleTS: ts, Source: "docker:e1", ObjectType: "entity",
			ChangeType: "appeared", Kind: "Container", Label: "x",
		}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.PruneGraphChanges("2026-06-15T00:00:00.000000000Z")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned %d, want 1", n)
	}
	rest, _ := st.ListGraphChanges(ChangeFilter{})
	if len(rest) != 1 || rest[0].CycleTS != "2026-07-01T00:00:00.000000000Z" {
		t.Errorf("wrong row survived: %+v", rest)
	}
}

func TestReconcileSourceReturnsGoneRows(t *testing.T) {
	st := changesTestStore(t)

	// Cycle 1: two entities and an edge between them, one source.
	t1 := "2026-07-01T00:00:00.000000000Z"
	appID, _ := st.UpsertEntity(t1, "Container", "e1/container/app", "docker:e1", map[string]any{"image": "app:1"})
	dbID, _ := st.UpsertEntity(t1, "Container", "e1/container/db", "docker:e1", map[string]any{"image": "db:1"})
	if _, err := st.UpsertEdge(t1, appID, dbID, "DEPENDS_ON", "observed", "docker:e1", 1, "", ""); err != nil {
		t.Fatal(err)
	}

	// Cycle 2: only app is re-observed; db and the edge should be reconciled away.
	t2 := "2026-07-02T00:00:00.000000000Z"
	if _, err := st.UpsertEntity(t2, "Container", "e1/container/app", "docker:e1", map[string]any{"image": "app:1"}); err != nil {
		t.Fatal(err)
	}

	goneEnts, goneEdges, err := st.ReconcileSource("docker:e1", t2)
	if err != nil {
		t.Fatal(err)
	}
	if len(goneEnts) != 1 || goneEnts[0].NaturalKey != "e1/container/db" {
		t.Fatalf("gone entities = %+v, want just db", goneEnts)
	}
	if len(goneEdges) != 1 || goneEdges[0].Kind != "DEPENDS_ON" {
		t.Fatalf("gone edges = %+v, want the depends_on edge", goneEdges)
	}

	// The rows are actually soft-deleted, not returned-but-live.
	db, _ := st.EntityByID(dbID)
	if db == nil || db.DeletedAt == nil {
		t.Errorf("db entity not soft-deleted: %+v", db)
	}
	// A second reconcile at the same cycle finds nothing new.
	goneEnts2, goneEdges2, _ := st.ReconcileSource("docker:e1", t2)
	if len(goneEnts2) != 0 || len(goneEdges2) != 0 {
		t.Errorf("second reconcile returned %d ents / %d edges, want 0/0", len(goneEnts2), len(goneEdges2))
	}
}

func TestEdgeByKey(t *testing.T) {
	st := changesTestStore(t)
	ts := "2026-07-01T00:00:00.000000000Z"
	a, _ := st.UpsertEntity(ts, "Container", "a", "docker:e1", nil)
	b, _ := st.UpsertEntity(ts, "Container", "b", "docker:e1", nil)
	if _, err := st.UpsertEdge(ts, a, b, "DEPENDS_ON", "observed", "docker:e1", 1, "", ""); err != nil {
		t.Fatal(err)
	}

	got, err := st.EdgeByKey(a, b, "DEPENDS_ON", "observed")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Src != a || got.Dst != b {
		t.Fatalf("EdgeByKey = %+v, want the edge", got)
	}
	missing, err := st.EdgeByKey(a, b, "DEPENDS_ON", "inferred")
	if err != nil {
		t.Fatal(err)
	}
	if missing != nil {
		t.Errorf("EdgeByKey for absent provenance = %+v, want nil", missing)
	}
}
