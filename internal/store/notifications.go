// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"

	"github.com/aimd54/refloat/internal/secret"
)

type Notification struct {
	ID        int64           `json:"id"`
	Ts        string          `json:"ts"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	Delivered bool            `json:"delivered"`
	Error     string          `json:"error,omitempty"`
}

func (s *Store) LogNotification(kind string, payload json.RawMessage, delivered bool, errMsg string) error {
	_, err := s.db.Exec(
		`INSERT INTO notifications_log (ts, kind, payload, delivered, error) VALUES (?,?,?,?,?)`,
		Now(), kind, string(payload), boolInt(delivered), errMsg)
	return err
}

func (s *Store) ListNotifications(limit int) ([]Notification, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT id, ts, kind, payload, delivered, COALESCE(error,'') FROM notifications_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// LastNotification returns the most recent entry of a kind, delivered or
// not, so senders can suppress repeats of an unchanged message.
func (s *Store) LastNotification(kind string) (*Notification, error) {
	rows, err := s.db.Query(
		`SELECT id, ts, kind, payload, delivered, COALESCE(error,'') FROM notifications_log WHERE kind = ? ORDER BY id DESC LIMIT 1`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	n, err := scanNotification(rows)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

type rowScanner interface{ Scan(dst ...any) error }

func scanNotification(rows rowScanner) (Notification, error) {
	var n Notification
	var payload string
	var delivered int
	if err := rows.Scan(&n.ID, &n.Ts, &n.Kind, &payload, &delivered, &n.Error); err != nil {
		return Notification{}, err
	}
	n.Error = secret.SanitizeValue(n.Error)
	n.Payload = json.RawMessage(payload)
	n.Delivered = delivered != 0
	return n, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
