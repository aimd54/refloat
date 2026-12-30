// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import (
	"testing"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/store"
)

func TestProbeRequiresEdges(t *testing.T) {
	f := newFixture(t)
	lib, err := probe.LoadLibrary("")
	if err != nil {
		t.Fatal(err)
	}
	f.m.SetProbes(lib)
	f.refresh(t)

	server, _ := f.st.EntityByKey(graph.KindContainer, "e1/container/immich/server/1")
	db, _ := f.st.EntityByKey(graph.KindContainer, "e1/container/immich/db/1")
	if server == nil || db == nil {
		t.Fatal("fixture containers missing")
	}

	edges, err := f.st.ListEdges(store.EdgeFilter{EntityID: server.ID})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range edges {
		if e.RuleID == "probe.requires" && e.Src == server.ID && e.Dst == db.ID {
			found = true
			if e.Provenance != graph.ProvInferred || e.Confidence != 0.6 {
				t.Errorf("requires edge provenance/confidence = %s/%v", e.Provenance, e.Confidence)
			}
		}
	}
	if !found {
		t.Error("probe.requires edge immich-server→postgres missing")
	}

	// Refresh again: the edge must survive (reconciled, not duplicated).
	f.refresh(t)
	edges, _ = f.st.ListEdges(store.EdgeFilter{EntityID: server.ID})
	count := 0
	for _, e := range edges {
		if e.RuleID == "probe.requires" && e.Dst == db.ID {
			count++
		}
	}
	if count != 1 {
		t.Errorf("probe.requires edges after second refresh = %d; want 1", count)
	}
}
