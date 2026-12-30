// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"log/slog"

	"github.com/aimd54/refloat/internal/store"
)

type Service struct {
	st  *store.Store
	log *slog.Logger
}

func New(st *store.Store) *Service { return &Service{st: st} }

// SetLogger wires a logger for best-effort drift-recording diagnostics.
// Drift recording is silent on the happy path; only failures are logged,
// and they never block a collection cycle.
func (g *Service) SetLogger(l *slog.Logger) { g.log = l }

func (g *Service) warn(msg string, args ...any) {
	if g.log != nil {
		g.log.Warn(msg, args...)
	}
}

// UpsertNode inserts or refreshes an entity and records the resulting
// drift (appeared / attribute change) in the timeline.
func (g *Service) UpsertNode(ts, kind, naturalKey, source string, attrs any) (string, error) {
	prior, readErr := g.st.EntityByKey(kind, naturalKey)
	if readErr != nil {
		g.warn("drift: read prior entity", "kind", kind, "natural_key", store.MaskKey(kind, naturalKey), "err", readErr)
	}
	id, err := g.st.UpsertEntity(ts, kind, naturalKey, source, attrs)
	if err != nil {
		return "", err
	}
	if readErr == nil {
		g.recordNodeChange(ts, source, kind, naturalKey, id, prior, attrs)
	}
	return id, nil
}

type EdgeInput struct {
	Src, Dst    string // entity ids
	Kind        string
	Provenance  string
	Source      string
	Confidence  float64
	RuleID      string
	Explanation string
}

// UpsertEdge inserts or refreshes an edge and records its appearance in
// the timeline when it is new (or returns after a soft-deletion).
func (g *Service) UpsertEdge(ts string, e EdgeInput) error {
	prior, readErr := g.st.EdgeByKey(e.Src, e.Dst, e.Kind, e.Provenance)
	if readErr != nil {
		g.warn("drift: read prior edge", "kind", e.Kind, "err", readErr)
	}
	id, err := g.st.UpsertEdge(ts, e.Src, e.Dst, e.Kind, e.Provenance, e.Source, e.Confidence, e.RuleID, e.Explanation)
	if err != nil {
		return err
	}
	if readErr == nil && (prior == nil || prior.DeletedAt != nil) {
		g.emit(store.GraphChange{
			CycleTS: ts, Source: e.Source, ObjectType: objectEdge,
			ChangeType: ChangeAppeared, Kind: e.Kind, Label: g.edgeLabel(e.Src, e.Dst), RefID: id,
		})
	}
	return nil
}

// Reconcile soft-deletes what this source's cycle no longer observes and
// records each disappearance in the timeline. It returns the entity and
// edge counts so callers keep their existing signature.
func (g *Service) Reconcile(source, ts string) (int64, int64, error) {
	ents, edges, err := g.st.ReconcileSource(source, ts)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range ents {
		g.emit(store.GraphChange{
			CycleTS: ts, Source: source, ObjectType: objectEntity,
			ChangeType: ChangeDisappeared, Kind: e.Kind, Label: e.NaturalKey, RefID: e.ID,
		})
	}
	for _, e := range edges {
		g.emit(store.GraphChange{
			CycleTS: ts, Source: source, ObjectType: objectEdge,
			ChangeType: ChangeDisappeared, Kind: e.Kind, Label: g.edgeLabel(e.Src, e.Dst), RefID: e.ID,
		})
	}
	return int64(len(ents)), int64(len(edges)), nil
}

func (g *Service) Nodes(f store.EntityFilter) ([]store.Entity, error) { return g.st.ListEntities(f) }
func (g *Service) Edges(f store.EdgeFilter) ([]store.Edge, error)     { return g.st.ListEdges(f) }
func (g *Service) NodeByID(id string) (*store.Entity, error)          { return g.st.EntityByID(id) }
func (g *Service) NodeByKey(kind, nk string) (*store.Entity, error) {
	return g.st.EntityByKey(kind, nk)
}
