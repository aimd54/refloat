// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aimd54/refloat/internal/secret"
)

type Entity struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	NaturalKey string          `json:"natural_key"`
	Source     string          `json:"source"`
	Attrs      json.RawMessage `json:"attrs"`
	FirstSeen  string          `json:"first_seen"`
	LastSeen   string          `json:"last_seen"`
	DeletedAt  *string         `json:"deleted_at,omitempty"`
}

// MarshalJSON masks the password that the address in a repository's key
// can hold: entities leave the store as JSON only in answers and exports.
func (e Entity) MarshalJSON() ([]byte, error) {
	type plain Entity
	e.NaturalKey = MaskKey(e.Kind, e.NaturalKey)
	return json.Marshal(plain(e))
}

// MaskKey returns a natural key fit to be shown. A snapshot's key is its
// repository's followed by "@<snapshot-id>".
func MaskKey(kind, key string) string {
	if at := strings.LastIndex(key, "@"); kind == "BackupSnapshot" && at >= 0 {
		return secret.MaskAddress(key[:at]) + key[at:]
	}
	return secret.MaskAddress(key)
}

// UpsertEntity inserts or refreshes an entity identified by (kind,
// natural_key). first_seen survives updates; a reappearing entity is
// undeleted. ts is the collection-cycle timestamp so that one cycle's
// upserts and reconciliation agree on a single instant.
func (s *Store) UpsertEntity(ts, kind, naturalKey, source string, attrs any) (string, error) {
	raw, err := marshalAttrs(attrs)
	if err != nil {
		return "", err
	}
	var id string
	err = s.db.QueryRow(`
		INSERT INTO entities (id, kind, natural_key, source, attrs, first_seen, last_seen)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(kind, natural_key) DO UPDATE SET
			attrs = excluded.attrs,
			source = excluded.source,
			last_seen = excluded.last_seen,
			deleted_at = NULL
		RETURNING id`,
		NewID(), kind, naturalKey, source, raw, ts, ts,
	).Scan(&id)
	return id, err
}

func (s *Store) EntityByID(id string) (*Entity, error) {
	return s.scanEntity(s.db.QueryRow(entitySelect+` WHERE id = ?`, id))
}

func (s *Store) EntityByKey(kind, naturalKey string) (*Entity, error) {
	return s.scanEntity(s.db.QueryRow(entitySelect+` WHERE kind = ? AND natural_key = ?`, kind, naturalKey))
}

type EntityFilter struct {
	Kinds          []string
	Source         string
	IncludeDeleted bool
}

func (s *Store) ListEntities(f EntityFilter) ([]Entity, error) {
	q := entitySelect + ` WHERE 1=1`
	var args []any
	if !f.IncludeDeleted {
		q += ` AND deleted_at IS NULL`
	}
	if len(f.Kinds) > 0 {
		q += ` AND kind IN (` + placeholders(len(f.Kinds)) + `)`
		for _, k := range f.Kinds {
			args = append(args, k)
		}
	}
	if f.Source != "" {
		q += ` AND source = ?`
		args = append(args, f.Source)
	}
	q += ` ORDER BY kind, natural_key`

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entity
	for rows.Next() {
		e, err := scanEntityRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const entitySelect = `SELECT id, kind, natural_key, source, attrs, first_seen, last_seen, deleted_at FROM entities`

func (s *Store) scanEntity(row *sql.Row) (*Entity, error) {
	var e Entity
	var attrs string
	var deleted sql.NullString
	err := row.Scan(&e.ID, &e.Kind, &e.NaturalKey, &e.Source, &attrs, &e.FirstSeen, &e.LastSeen, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.Attrs = json.RawMessage(attrs)
	if deleted.Valid {
		e.DeletedAt = &deleted.String
	}
	return &e, nil
}

func scanEntityRow(rows *sql.Rows) (Entity, error) {
	var e Entity
	var attrs string
	var deleted sql.NullString
	err := rows.Scan(&e.ID, &e.Kind, &e.NaturalKey, &e.Source, &attrs, &e.FirstSeen, &e.LastSeen, &deleted)
	if err != nil {
		return e, err
	}
	e.Attrs = json.RawMessage(attrs)
	if deleted.Valid {
		e.DeletedAt = &deleted.String
	}
	return e, nil
}

func marshalAttrs(attrs any) (string, error) {
	if attrs == nil {
		return "{}", nil
	}
	raw, err := json.Marshal(attrs)
	if err != nil {
		return "", fmt.Errorf("marshal attrs: %w", err)
	}
	return string(raw), nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
