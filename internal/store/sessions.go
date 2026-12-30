// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"errors"
	"time"
)

func (s *Store) CreateSession(tokenHash, userID string, expires time.Time) error {
	_, err := s.db.Exec(
		`INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?,?,?,?)`,
		tokenHash, userID, Now(), FormatTime(expires),
	)
	return err
}

// SessionUserID resolves a session token hash to a user id, if the session
// exists and has not expired.
func (s *Store) SessionUserID(tokenHash string, now time.Time) (string, bool, error) {
	var userID string
	err := s.db.QueryRow(
		`SELECT user_id FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		tokenHash, FormatTime(now),
	).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return userID, true, nil
}

func (s *Store) DeleteSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *Store) DeleteExpiredSessions(now time.Time) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, FormatTime(now))
	return err
}
