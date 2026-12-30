// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"errors"
)

// Secrets are stored as age ciphertext; encryption and decryption happen
// in the caller (internal/secret.Box). The store never sees plaintext.

func (s *Store) PutSecret(key string, ciphertext []byte) error {
	_, err := s.db.Exec(
		`INSERT INTO settings_secrets (key, ciphertext, updated_at) VALUES (?,?,?)
		 ON CONFLICT(key) DO UPDATE SET ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
		key, ciphertext, Now(),
	)
	return err
}

func (s *Store) Secret(key string) ([]byte, bool, error) {
	var ct []byte
	err := s.db.QueryRow(`SELECT ciphertext FROM settings_secrets WHERE key = ?`, key).Scan(&ct)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ct, true, nil
}

func (s *Store) DeleteSecret(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings_secrets WHERE key = ?`, key)
	return err
}

func (s *Store) SecretKeys() ([]string, error) {
	rows, err := s.db.Query(`SELECT key FROM settings_secrets ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}
