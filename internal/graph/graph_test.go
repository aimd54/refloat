// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"path/filepath"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

func testService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st), st
}

func TestUpsertKeepsIdentity(t *testing.T) {
	g, st := testService(t)

	id1, err := g.UpsertNode("2026-07-18T00:00:00Z", KindContainer, "e1/container/app", "docker:e1",
		map[string]any{"image": "app:1", "status": "Up 1 day"})
	if err != nil {
		t.Fatal(err)
	}
	id2, err := g.UpsertNode("2026-07-18T01:00:00Z", KindContainer, "e1/container/app", "docker:e1",
		map[string]any{"image": "app:2", "status": "Up 2 days"})
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("same natural key produced two ids: %s %s", id1, id2)
	}
	ent, _ := st.EntityByID(id1)
	if ent.FirstSeen != "2026-07-18T00:00:00Z" {
		t.Errorf("first_seen = %s; want the original", ent.FirstSeen)
	}
	if ent.LastSeen != "2026-07-18T01:00:00Z" {
		t.Errorf("last_seen = %s; want the update", ent.LastSeen)
	}
}

func TestHashIgnoresVolatileAttrs(t *testing.T) {
	g, _ := testService(t)

	_, err := g.UpsertNode("t1", KindContainer, "e1/container/app", "docker:e1",
		map[string]any{"image": "app@sha256:aaa", "status": "Up 1 minute", "health": "starting"})
	if err != nil {
		t.Fatal(err)
	}
	h1, _, _, err := g.ComputeHash()
	if err != nil {
		t.Fatal(err)
	}

	// Volatile churn: hash must not move.
	if _, err := g.UpsertNode("t2", KindContainer, "e1/container/app", "docker:e1",
		map[string]any{"image": "app@sha256:aaa", "status": "Up 2 hours", "health": "healthy"}); err != nil {
		t.Fatal(err)
	}
	h2, _, _, _ := g.ComputeHash()
	if h1 != h2 {
		t.Error("hash changed on volatile attrs only")
	}

	// Real change: hash must move.
	if _, err := g.UpsertNode("t3", KindContainer, "e1/container/app", "docker:e1",
		map[string]any{"image": "app@sha256:bbb", "status": "Up 2 hours", "health": "healthy"}); err != nil {
		t.Fatal(err)
	}
	h3, _, _, _ := g.ComputeHash()
	if h3 == h2 {
		t.Error("hash did not change when the image digest changed")
	}
}

func TestImpactReverseReachability(t *testing.T) {
	g, _ := testService(t)
	ts := "2026-07-18T00:00:00Z"

	host, _ := g.UpsertNode(ts, KindHost, "e1", "docker:e1", nil)
	vol, _ := g.UpsertNode(ts, KindVolume, "e1/volume/pgdata", "docker:e1", nil)
	db, _ := g.UpsertNode(ts, KindContainer, "e1/container/db", "docker:e1", nil)
	app, _ := g.UpsertNode(ts, KindContainer, "e1/container/app", "docker:e1", nil)
	project, _ := g.UpsertNode(ts, KindComposeProject, "e1/compose/p", "docker:e1", nil)

	mustEdge := func(src, dst, kind string) {
		t.Helper()
		if err := g.UpsertEdge(ts, EdgeInput{Src: src, Dst: dst, Kind: kind, Provenance: ProvObserved, Source: "docker:e1", Confidence: 1}); err != nil {
			t.Fatal(err)
		}
	}
	mustEdge(db, host, EdgeRunsOn)
	mustEdge(app, host, EdgeRunsOn)
	mustEdge(db, vol, EdgeMounts)
	mustEdge(app, db, EdgeDependsOn)
	mustEdge(app, project, EdgeMemberOf) // grouping, not dependency

	imp, err := g.Impact(vol)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range imp.Affected {
		got[e.ID] = true
	}
	if !got[db] || !got[app] {
		t.Errorf("impact(volume) missing dependents: got %v, want db and app", got)
	}
	if got[host] || got[project] {
		t.Errorf("impact(volume) pulled in non-dependents: %v", got)
	}

	imp, _ = g.Impact(host)
	if imp.Count != 2 {
		t.Errorf("impact(host) = %d entities; want 2 (both containers)", imp.Count)
	}
}
