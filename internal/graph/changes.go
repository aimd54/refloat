// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"encoding/json"
	"sort"

	"github.com/aimd54/refloat/internal/store"
)

// Drift change/object types recorded in the timeline.
const (
	ChangeAppeared    = "appeared"
	ChangeChanged     = "changed"
	ChangeDisappeared = "disappeared"

	objectEntity = "entity"
	objectEdge   = "edge"
)

// emit writes one drift row. Recording is best-effort telemetry: a failure
// is logged but never propagated, so it can't take down a collection cycle.
func (g *Service) emit(c store.GraphChange) {
	if err := g.st.InsertGraphChange(c); err != nil {
		g.warn("drift: record change", "type", c.ChangeType, "kind", c.Kind, "label", c.MaskedLabel(), "err", err)
	}
}

// recordNodeChange emits an appeared/changed row for an entity upsert.
// prior is the row as it existed before the upsert (nil if brand new).
func (g *Service) recordNodeChange(ts, source, kind, nk, id string, prior *store.Entity, newAttrs any) {
	if prior == nil || prior.DeletedAt != nil {
		g.emit(store.GraphChange{
			CycleTS: ts, Source: source, ObjectType: objectEntity,
			ChangeType: ChangeAppeared, Kind: kind, Label: nk, RefID: id,
		})
		return
	}
	newRaw, err := json.Marshal(newAttrs)
	if err != nil {
		return
	}
	fields := attrChanges(prior.Attrs, newRaw)
	if len(fields) == 0 {
		return // only volatile churn, or no change at all
	}
	detail, _ := json.Marshal(map[string][]string{"fields": fields})
	g.emit(store.GraphChange{
		CycleTS: ts, Source: source, ObjectType: objectEntity,
		ChangeType: ChangeChanged, Kind: kind, Label: nk, RefID: id, Detail: detail,
	})
}

// edgeLabel renders a human "srcKind/srcNK → dstKind/dstNK" reference,
// falling back to raw ids when an endpoint can't be resolved.
func (g *Service) edgeLabel(srcID, dstID string) string {
	return g.entityRef(srcID) + store.EdgeArrow + g.entityRef(dstID)
}

func (g *Service) entityRef(id string) string {
	e, err := g.st.EntityByID(id)
	if err != nil || e == nil {
		return id
	}
	return e.Kind + "/" + e.NaturalKey
}

// attrChanges returns the sorted attribute keys whose values differ,
// excluding the volatile runtime keys the graph hash also ignores, so a
// container restart is never reported as drift, consistent with staleness.
func attrChanges(oldRaw, newRaw json.RawMessage) []string {
	om := parseStableMap(oldRaw)
	nm := parseStableMap(newRaw)
	seen := map[string]bool{}
	for k := range om {
		seen[k] = true
	}
	for k := range nm {
		seen[k] = true
	}
	var out []string
	for k := range seen {
		if canonicalJSON(om[k]) != canonicalJSON(nm[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func parseStableMap(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]json.RawMessage{}
	}
	for _, k := range volatileAttrKeys {
		delete(m, k)
	}
	return m
}

// canonicalJSON re-encodes a value so key order and whitespace differences
// between two collection cycles don't register as an attribute change.
func canonicalJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	out, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return string(raw)
	}
	return string(out)
}
