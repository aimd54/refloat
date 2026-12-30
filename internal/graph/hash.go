// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/aimd54/refloat/internal/store"
)

// volatileAttrKeys are runtime facts that change without the lab actually
// changing; they are excluded from the graph hash so a container restart
// does not flag every printed runbook as stale.
var volatileAttrKeys = []string{"state", "status", "health", "started_at", "uptime"}

// ComputeHash returns a content hash of the documentation-relevant graph:
// live nodes (kind, natural key, stable attrs) and live edges by natural
// reference. Runbook exports record this hash for staleness detection.
func (g *Service) ComputeHash() (hash string, nodes int, edges int, err error) {
	ents, err := g.st.ListEntities(store.EntityFilter{})
	if err != nil {
		return "", 0, 0, err
	}
	byID := make(map[string]store.Entity, len(ents))
	h := sha256.New()
	for _, e := range ents {
		byID[e.ID] = e
		fmt.Fprintf(h, "N|%s|%s|%s\n", e.Kind, e.NaturalKey, stableAttrs(e.Attrs))
	}

	edgs, err := g.st.ListEdges(store.EdgeFilter{})
	if err != nil {
		return "", 0, 0, err
	}
	lines := make([]string, 0, len(edgs))
	for _, e := range edgs {
		src, okS := byID[e.Src]
		dst, okD := byID[e.Dst]
		if !okS || !okD {
			continue // an endpoint is soft-deleted; the edge no longer documents anything live
		}
		lines = append(lines, fmt.Sprintf("E|%s|%s/%s|%s/%s|%s",
			e.Kind, src.Kind, src.NaturalKey, dst.Kind, dst.NaturalKey, e.Provenance))
	}
	sort.Strings(lines)
	for _, l := range lines {
		fmt.Fprintln(h, l)
	}

	return hex.EncodeToString(h.Sum(nil)), len(ents), len(lines), nil
}

// SnapshotNow computes the current hash and records it.
func (g *Service) SnapshotNow(ts string) (string, error) {
	hash, n, e, err := g.ComputeHash()
	if err != nil {
		return "", err
	}
	return hash, g.st.SaveGraphSnapshot(hash, ts, n, e)
}

func stableAttrs(raw json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return string(raw)
	}
	for _, k := range volatileAttrKeys {
		delete(m, k)
	}
	out, err := json.Marshal(m) // encoding/json sorts map keys: canonical enough
	if err != nil {
		return string(raw)
	}
	return string(out)
}
