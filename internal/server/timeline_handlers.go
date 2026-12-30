// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

// timelineCycle groups one collection cycle's drift for the UI.
type timelineCycle struct {
	CycleTS string              `json:"cycle_ts"`
	Sources []string            `json:"sources"`
	Counts  map[string]int      `json:"counts"`
	Changes []store.GraphChange `json:"changes"`
}

// handleTimeline serves the drift timeline: graph changes grouped by
// collection cycle, newest first. Filters: kind, type (change_type),
// object (entity|edge), source, since (cycle_ts), days (relative window),
// service (scope to a service's members), limit.
func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.ChangeFilter{Limit: 500}

	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			f.Limit = n
		}
	}
	if f.Limit > 2000 {
		f.Limit = 2000
	}
	if v := q.Get("kind"); v != "" {
		f.Kinds = strings.Split(v, ",")
	}
	if v := q.Get("type"); v != "" {
		f.ChangeTypes = strings.Split(v, ",")
	}
	if v := q.Get("object"); v == "entity" || v == "edge" {
		f.ObjectType = v
	}
	if v := q.Get("source"); v != "" {
		f.Source = v
	}
	if v := q.Get("since"); v != "" {
		f.Since = v
	}
	if v := q.Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			f.Since = store.FormatTime(time.Now().AddDate(0, 0, -n))
		}
	}

	// Scope to a single service's member entities when asked. ref_id is
	// the entity id, stable across a member's whole life, so this catches
	// its appeared / changed / disappeared events.
	if svcID := q.Get("service"); svcID != "" {
		members, err := s.st.ServiceMembers(svcID)
		if err != nil {
			s.internalErr(w, "service members", err)
			return
		}
		if len(members) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"cycles": []timelineCycle{}, "total": 0})
			return
		}
		for _, m := range members {
			f.RefIDs = append(f.RefIDs, m.ID)
		}
	}

	changes, err := s.st.ListGraphChanges(f)
	if err != nil {
		s.internalErr(w, "list changes", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"cycles": groupCycles(changes),
		"total":  len(changes),
	})
}

// groupCycles folds a newest-first change list into per-cycle groups,
// preserving order. The input is already sorted by cycle then id, so a
// single pass suffices.
func groupCycles(changes []store.GraphChange) []timelineCycle {
	cycles := []timelineCycle{}
	idx := map[string]int{}
	srcSeen := map[string]map[string]bool{}
	for _, c := range changes {
		i, ok := idx[c.CycleTS]
		if !ok {
			i = len(cycles)
			idx[c.CycleTS] = i
			cycles = append(cycles, timelineCycle{CycleTS: c.CycleTS, Counts: map[string]int{}})
			srcSeen[c.CycleTS] = map[string]bool{}
		}
		cy := &cycles[i]
		cy.Changes = append(cy.Changes, c)
		cy.Counts[c.ChangeType]++
		if !srcSeen[c.CycleTS][c.Source] {
			srcSeen[c.CycleTS][c.Source] = true
			cy.Sources = append(cy.Sources, c.Source)
		}
	}
	return cycles
}
