// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package mapping solves the join at the heart of the product (design
// doc, "Service identity and mapping"): {containers} × {backup
// snapshot paths} → logical Services, with everything ambiguous parked
// in a triage queue instead of guessed at.
package mapping

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/store"
)

type Mapper struct {
	st     *store.Store
	g      *graph.Service
	probes *probe.Library
	log    *slog.Logger
}

func New(st *store.Store, g *graph.Service, log *slog.Logger) *Mapper {
	return &Mapper{st: st, g: g, log: log}
}

// SetProbes attaches the probe library; its `requires` declarations
// join the inference sources on the next Refresh.
func (m *Mapper) SetProbes(lib *probe.Library) { m.probes = lib }

// Refresh re-synthesizes services from the graph and regenerates mapping
// suggestions. It runs after every collector cycle; all of it is
// idempotent and none of it overrides a human decision.
func (m *Mapper) Refresh(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.syncServices(); err != nil {
		return fmt.Errorf("service synthesis: %w", err)
	}
	if err := m.suggest(); err != nil {
		return fmt.Errorf("mapping suggestions: %w", err)
	}
	if err := m.applyProbeRequires(store.Now()); err != nil {
		return fmt.Errorf("probe requires: %w", err)
	}
	return nil
}

// syncServices derives Services: one per compose project, one per
// standalone container. Services deliberately live in their own tables,
// a layer above the observed graph: they are the user's mental model,
// not an observation.
func (m *Mapper) syncServices() error {
	containers, err := m.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer}})
	if err != nil {
		return err
	}

	type memberSet struct{ ids []string }
	byService := map[string]*memberSet{}

	for _, ct := range containers {
		var attrs struct {
			Name           string `json:"name"`
			ComposeProject string `json:"compose_project"`
		}
		if err := json.Unmarshal(ct.Attrs, &attrs); err != nil {
			m.log.Warn("container attrs unreadable", "entity", ct.ID, "err", err)
			continue
		}
		name := attrs.ComposeProject
		if name == "" {
			name = attrs.Name
		}
		if name == "" {
			continue
		}
		name = strings.ToLower(name)
		if byService[name] == nil {
			byService[name] = &memberSet{}
		}
		byService[name].ids = append(byService[name].ids, ct.ID)
	}

	for name, members := range byService {
		svc, _, err := m.st.EnsureServiceAuto(name)
		if err != nil {
			return err
		}
		if err := m.st.ReplaceServiceMembers(svc.ID, members.ids); err != nil {
			return err
		}
	}
	return nil
}

// Subject is the canonical mapping subject: which slice of which repo.
type Subject struct {
	RepoID string `json:"repo_id"`
	Path   string `json:"path"`
}

func (s Subject) String() string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func ParseSubject(raw string) (Subject, error) {
	var s Subject
	err := json.Unmarshal([]byte(raw), &s)
	return s, err
}
