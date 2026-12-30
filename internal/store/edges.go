// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
)

type Edge struct {
	ID          string  `json:"id"`
	Src         string  `json:"src"`
	Dst         string  `json:"dst"`
	Kind        string  `json:"kind"`
	Provenance  string  `json:"provenance"`
	Source      string  `json:"source"`
	Confidence  float64 `json:"confidence"`
	RuleID      string  `json:"rule_id,omitempty"`
	Explanation string  `json:"explanation,omitempty"`
	EvidenceRef string  `json:"evidence_ref,omitempty"`
	FirstSeen   string  `json:"first_seen"`
	LastSeen    string  `json:"last_seen"`
	DeletedAt   *string `json:"deleted_at,omitempty"`
}

func (s *Store) UpsertEdge(ts, src, dst, kind, provenance, source string, confidence float64, ruleID, explanation string) (string, error) {
	var id string
	err := s.db.QueryRow(`
		INSERT INTO edges (id, src, dst, kind, provenance, source, confidence, rule_id, explanation, first_seen, last_seen)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(src, dst, kind, provenance) DO UPDATE SET
			source = excluded.source,
			confidence = excluded.confidence,
			rule_id = excluded.rule_id,
			explanation = excluded.explanation,
			last_seen = excluded.last_seen,
			deleted_at = NULL
		RETURNING id`,
		NewID(), src, dst, kind, provenance, source, confidence, nullIfEmpty(ruleID), nullIfEmpty(explanation), ts, ts,
	).Scan(&id)
	return id, err
}

// EdgeByKey returns the edge with this natural identity (including a
// soft-deleted one, so the drift path can tell a reappearance from a
// brand-new edge), or nil if none exists.
func (s *Store) EdgeByKey(src, dst, kind, provenance string) (*Edge, error) {
	rows, err := s.db.Query(edgeSelect+` WHERE src = ? AND dst = ? AND kind = ? AND provenance = ?`,
		src, dst, kind, provenance)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	e, err := scanEdgeRow(rows)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

type EdgeFilter struct {
	Provenances    []string
	MinConfidence  float64
	EntityID       string // matches src or dst
	IncludeDeleted bool
}

func (s *Store) ListEdges(f EdgeFilter) ([]Edge, error) {
	q := edgeSelect + ` WHERE 1=1`
	var args []any
	if !f.IncludeDeleted {
		q += ` AND deleted_at IS NULL`
	}
	if len(f.Provenances) > 0 {
		q += ` AND provenance IN (` + placeholders(len(f.Provenances)) + `)`
		for _, p := range f.Provenances {
			args = append(args, p)
		}
	}
	if f.MinConfidence > 0 {
		q += ` AND confidence >= ?`
		args = append(args, f.MinConfidence)
	}
	if f.EntityID != "" {
		q += ` AND (src = ? OR dst = ?)`
		args = append(args, f.EntityID, f.EntityID)
	}
	q += ` ORDER BY kind, src, dst`

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edge
	for rows.Next() {
		e, err := scanEdgeRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const edgeSelect = `SELECT id, src, dst, kind, provenance, source, confidence,
	COALESCE(rule_id,''), COALESCE(explanation,''), COALESCE(evidence_ref,''),
	first_seen, last_seen, deleted_at FROM edges`

func scanEdgeRow(rows *sql.Rows) (Edge, error) {
	var e Edge
	var deleted sql.NullString
	err := rows.Scan(&e.ID, &e.Src, &e.Dst, &e.Kind, &e.Provenance, &e.Source, &e.Confidence,
		&e.RuleID, &e.Explanation, &e.EvidenceRef, &e.FirstSeen, &e.LastSeen, &deleted)
	if err != nil {
		return e, err
	}
	if deleted.Valid {
		e.DeletedAt = &deleted.String
	}
	return e, nil
}

// ReconcileSource soft-deletes entities and edges owned by source that the
// cycle stamped ts did not re-observe, and returns exactly those rows so
// the caller can record their disappearance in the drift timeline. Nothing
// is ever hard-deleted here: resolution is a layer on top of evidence, not
// a mutation of it. The doomed rows are selected before the update; the
// single database connection makes the read-then-update sequence atomic
// enough for reconciliation, which only ever runs one cycle at a time per
// source.
func (s *Store) ReconcileSource(source, ts string) (goneEntities []Entity, goneEdges []Edge, err error) {
	entRows, err := s.db.Query(entitySelect+` WHERE source = ? AND last_seen < ? AND deleted_at IS NULL`, source, ts)
	if err != nil {
		return nil, nil, err
	}
	for entRows.Next() {
		e, err := scanEntityRow(entRows)
		if err != nil {
			entRows.Close()
			return nil, nil, err
		}
		goneEntities = append(goneEntities, e)
	}
	entRows.Close()
	if err := entRows.Err(); err != nil {
		return nil, nil, err
	}

	edgeRows, err := s.db.Query(edgeSelect+` WHERE source = ? AND last_seen < ? AND deleted_at IS NULL`, source, ts)
	if err != nil {
		return nil, nil, err
	}
	for edgeRows.Next() {
		e, err := scanEdgeRow(edgeRows)
		if err != nil {
			edgeRows.Close()
			return nil, nil, err
		}
		goneEdges = append(goneEdges, e)
	}
	edgeRows.Close()
	if err := edgeRows.Err(); err != nil {
		return nil, nil, err
	}

	if _, err := s.db.Exec(
		`UPDATE entities SET deleted_at = ? WHERE source = ? AND last_seen < ? AND deleted_at IS NULL`,
		ts, source, ts); err != nil {
		return nil, nil, err
	}
	if _, err := s.db.Exec(
		`UPDATE edges SET deleted_at = ? WHERE source = ? AND last_seen < ? AND deleted_at IS NULL`,
		ts, source, ts); err != nil {
		return nil, nil, err
	}
	return goneEntities, goneEdges, nil
}

func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}
