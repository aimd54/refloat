// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

type BackupRepo struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	URI            string   `json:"uri"`
	PasswordSecret string   `json:"-"`
	EnvKeys        []string `json:"env_keys,omitempty"`
	CreatedAt      string   `json:"created_at"`
}

// SecretKeyPrefix returns the settings_secrets namespace for this repo.
func (r BackupRepo) SecretKeyPrefix() string { return "repo." + r.ID + "." }

func (s *Store) CreateBackupRepo(kind, uri string, envKeys []string) (BackupRepo, error) {
	r := BackupRepo{ID: NewID(), Kind: kind, URI: uri, EnvKeys: envKeys, CreatedAt: Now()}
	r.PasswordSecret = r.SecretKeyPrefix() + "password"
	envJSON, err := json.Marshal(envKeys)
	if err != nil {
		return r, err
	}
	_, err = s.db.Exec(
		`INSERT INTO backup_repos (id, kind, uri, password_secret, env, created_at) VALUES (?,?,?,?,?,?)`,
		r.ID, r.Kind, r.URI, r.PasswordSecret, string(envJSON), r.CreatedAt,
	)
	return r, err
}

func (s *Store) ListBackupRepos() ([]BackupRepo, error) {
	rows, err := s.db.Query(`SELECT id, kind, uri, COALESCE(password_secret,''), env, created_at FROM backup_repos ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BackupRepo
	for rows.Next() {
		r, err := scanBackupRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) BackupRepoByID(id string) (*BackupRepo, error) {
	rows, err := s.db.Query(`SELECT id, kind, uri, COALESCE(password_secret,''), env, created_at FROM backup_repos WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	r, err := scanBackupRepo(rows)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func scanBackupRepo(rows *sql.Rows) (BackupRepo, error) {
	var r BackupRepo
	var envJSON string
	if err := rows.Scan(&r.ID, &r.Kind, &r.URI, &r.PasswordSecret, &envJSON, &r.CreatedAt); err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(envJSON), &r.EnvKeys); err != nil && envJSON != "{}" {
		return r, fmt.Errorf("repo %s env keys: %w", r.ID, err)
	}
	return r, nil
}

// DeleteBackupRepo removes the repo row and every secret in its namespace.
func (s *Store) DeleteBackupRepo(id string) error {
	repo, err := s.BackupRepoByID(id)
	if err != nil {
		return err
	}
	if repo == nil {
		return errors.New("repository not found")
	}
	if err := s.DeleteSecretsByPrefix(repo.SecretKeyPrefix()); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM backup_repos WHERE id = ?`, id)
	return err
}

func (s *Store) DeleteSecretsByPrefix(prefix string) error {
	_, err := s.db.Exec(`DELETE FROM settings_secrets WHERE key LIKE ? ESCAPE '\'`, likeEscape(prefix)+"%")
	return err
}
