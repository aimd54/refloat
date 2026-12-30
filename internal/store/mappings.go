// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"errors"
)

type Mapping struct {
	ID         string  `json:"id"`
	ServiceID  string  `json:"service_id"`
	Kind       string  `json:"kind"`
	Subject    string  `json:"subject"`
	Status     string  `json:"status"`
	Provenance string  `json:"provenance"`
	Confidence float64 `json:"confidence"`
	Rationale  string  `json:"rationale,omitempty"`
	CreatedAt  string  `json:"created_at"`
	DecidedAt  *string `json:"decided_at,omitempty"`
}

// UpsertMappingSuggestion records a heuristic suggestion. Decided rows
// (confirmed or rejected) are never touched: a triage decision must
// survive every re-discovery cycle. Returns whether a new row was
// created.
func (s *Store) UpsertMappingSuggestion(serviceID, kind, subject string, confidence float64, rationale string, autoConfirm bool) (bool, error) {
	status := "suggested"
	var decidedAt any
	if autoConfirm {
		status = "confirmed"
		decidedAt = Now()
	}
	res, err := s.db.Exec(`
		INSERT INTO mappings (id, service_id, kind, subject, status, provenance, confidence, rationale, created_at, decided_at)
		VALUES (?,?,?,?,?,'inferred',?,?,?,?)
		ON CONFLICT(service_id, kind, subject) DO UPDATE SET
			confidence = excluded.confidence,
			rationale = excluded.rationale
		WHERE mappings.status = 'suggested'`,
		NewID(), serviceID, kind, subject, status, confidence, rationale, Now(), decidedAt,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

type MappingFilter struct {
	ServiceID string
	Statuses  []string
}

func (s *Store) ListMappings(f MappingFilter) ([]Mapping, error) {
	q := mappingSelect + ` WHERE 1=1`
	var args []any
	if f.ServiceID != "" {
		q += ` AND service_id = ?`
		args = append(args, f.ServiceID)
	}
	if len(f.Statuses) > 0 {
		q += ` AND status IN (` + placeholders(len(f.Statuses)) + `)`
		for _, st := range f.Statuses {
			args = append(args, st)
		}
	}
	q += ` ORDER BY confidence DESC, created_at`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mapping
	for rows.Next() {
		m, err := scanMapping(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) MappingByID(id string) (*Mapping, error) {
	rows, err := s.db.Query(mappingSelect+` WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	m, err := scanMapping(rows)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// DecideMapping records a human triage decision; the row becomes
// asserted and is immune to future heuristic updates.
func (s *Store) DecideMapping(id string, confirm bool) error {
	status := "rejected"
	if confirm {
		status = "confirmed"
	}
	res, err := s.db.Exec(
		`UPDATE mappings SET status = ?, provenance = 'asserted', decided_at = ? WHERE id = ?`,
		status, Now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("mapping not found")
	}
	return nil
}

// CreateAssertedMapping records a user-created mapping directly as
// confirmed, overriding any prior suggestion for the same subject.
func (s *Store) CreateAssertedMapping(serviceID, kind, subject, rationale string) error {
	_, err := s.db.Exec(`
		INSERT INTO mappings (id, service_id, kind, subject, status, provenance, confidence, rationale, created_at, decided_at)
		VALUES (?,?,?,?,'confirmed','asserted',1.0,?,?,?)
		ON CONFLICT(service_id, kind, subject) DO UPDATE SET
			status = 'confirmed', provenance = 'asserted', confidence = 1.0,
			rationale = excluded.rationale, decided_at = excluded.decided_at`,
		NewID(), serviceID, kind, subject, rationale, Now(), Now(),
	)
	return err
}

const mappingSelect = `SELECT id, service_id, kind, subject, status, provenance, confidence, COALESCE(rationale,''), created_at, decided_at FROM mappings`

func scanMapping(rows *sql.Rows) (Mapping, error) {
	var m Mapping
	var decided sql.NullString
	err := rows.Scan(&m.ID, &m.ServiceID, &m.Kind, &m.Subject, &m.Status, &m.Provenance, &m.Confidence, &m.Rationale, &m.CreatedAt, &decided)
	if decided.Valid {
		m.DecidedAt = &decided.String
	}
	return m, err
}
