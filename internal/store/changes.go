// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"strings"

	"github.com/aimd54/refloat/internal/secret"
)

// GraphChange is one recorded drift event: an entity or edge that
// appeared, changed, or disappeared during a collection cycle. Rows are
// grouped by cycle_ts (the cycle timestamp the graph upserts share) to
// reconstruct the timeline.
type GraphChange struct {
	ID         int64           `json:"id"`
	CycleTS    string          `json:"cycle_ts"`
	Source     string          `json:"source"`
	ObjectType string          `json:"object_type"` // "entity" | "edge"
	ChangeType string          `json:"change_type"` // "appeared" | "changed" | "disappeared"
	Kind       string          `json:"kind"`        // entity kind, or edge kind
	Label      string          `json:"label"`       // entity natural key, or "srcK/srcNK → dstK/dstNK"
	RefID      string          `json:"ref_id,omitempty"`
	Detail     json.RawMessage `json:"detail,omitempty"`
	CreatedAt  string          `json:"created_at"`
}

// EdgeArrow separates the two ends in an edge's label.
const EdgeArrow = " → "

// MaskedLabel returns the label fit to be shown, as MaskKey does.
func (c GraphChange) MaskedLabel() string {
	if c.ObjectType != "edge" {
		return MaskKey(c.Kind, c.Label)
	}
	ends := strings.Split(c.Label, EdgeArrow)
	if len(ends) != 2 {
		return secret.MaskAddress(c.Label)
	}
	for i, end := range ends {
		if kind, key, ok := strings.Cut(end, "/"); ok {
			ends[i] = kind + "/" + MaskKey(kind, key)
		}
	}
	return strings.Join(ends, EdgeArrow)
}

// MarshalJSON writes the masked label.
func (c GraphChange) MarshalJSON() ([]byte, error) {
	type plain GraphChange
	c.Label = c.MaskedLabel()
	return json.Marshal(plain(c))
}

func (s *Store) InsertGraphChange(c GraphChange) error {
	if c.CreatedAt == "" {
		c.CreatedAt = Now()
	}
	_, err := s.db.Exec(
		`INSERT INTO graph_changes
			(cycle_ts, source, object_type, change_type, kind, label, ref_id, detail, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?)`,
		c.CycleTS, c.Source, c.ObjectType, c.ChangeType, c.Kind, c.Label, c.RefID, string(c.Detail), c.CreatedAt)
	return err
}

type ChangeFilter struct {
	Since       string   // cycle_ts >= (inclusive)
	Until       string   // cycle_ts <= (inclusive)
	Kinds       []string // entity/edge kind IN
	ChangeTypes []string // change_type IN
	ObjectType  string   // "entity" | "edge"
	Source      string
	RefIDs      []string // ref_id IN (used to scope to a service's members)
	Limit       int
}

// ListGraphChanges returns changes newest-first (cycle then insertion
// order), so a caller can group consecutive rows into cycles cheaply.
func (s *Store) ListGraphChanges(f ChangeFilter) ([]GraphChange, error) {
	q := `SELECT id, cycle_ts, source, object_type, change_type, kind, label, ref_id, detail, created_at
		FROM graph_changes WHERE 1=1`
	var args []any
	if f.Since != "" {
		q += ` AND cycle_ts >= ?`
		args = append(args, f.Since)
	}
	if f.Until != "" {
		q += ` AND cycle_ts <= ?`
		args = append(args, f.Until)
	}
	if f.ObjectType != "" {
		q += ` AND object_type = ?`
		args = append(args, f.ObjectType)
	}
	if f.Source != "" {
		q += ` AND source = ?`
		args = append(args, f.Source)
	}
	if len(f.Kinds) > 0 {
		q += ` AND kind IN (` + placeholders(len(f.Kinds)) + `)`
		for _, k := range f.Kinds {
			args = append(args, k)
		}
	}
	if len(f.ChangeTypes) > 0 {
		q += ` AND change_type IN (` + placeholders(len(f.ChangeTypes)) + `)`
		for _, t := range f.ChangeTypes {
			args = append(args, t)
		}
	}
	if len(f.RefIDs) > 0 {
		q += ` AND ref_id IN (` + placeholders(len(f.RefIDs)) + `)`
		for _, r := range f.RefIDs {
			args = append(args, r)
		}
	}
	q += ` ORDER BY cycle_ts DESC, id DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GraphChange
	for rows.Next() {
		var c GraphChange
		var detail string
		if err := rows.Scan(&c.ID, &c.CycleTS, &c.Source, &c.ObjectType, &c.ChangeType,
			&c.Kind, &c.Label, &c.RefID, &detail, &c.CreatedAt); err != nil {
			return nil, err
		}
		if detail != "" {
			c.Detail = json.RawMessage(detail)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PruneGraphChanges drops drift rows older than the cutoff (retention GC).
func (s *Store) PruneGraphChanges(before string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM graph_changes WHERE cycle_ts < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
