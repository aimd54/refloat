// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

type RunbookExport struct {
	ID        string `json:"id"`
	CreatedAt string `json:"created_at"`
	Format    string `json:"format"`
	Path      string `json:"path"`
	GraphHash string `json:"graph_hash"`
}

func (s *Store) CreateRunbookExport(format, path, graphHash string) (RunbookExport, error) {
	return s.CreateRunbookExportWithID(NewID(), format, path, graphHash)
}

// CreateRunbookExportWithID lets the caller pick the ID so the on-disk
// export directory can be named after it before the row exists.
func (s *Store) CreateRunbookExportWithID(id, format, path, graphHash string) (RunbookExport, error) {
	e := RunbookExport{ID: id, CreatedAt: Now(), Format: format, Path: path, GraphHash: graphHash}
	_, err := s.db.Exec(
		`INSERT INTO runbook_exports (id, created_at, format, path, graph_hash) VALUES (?,?,?,?,?)`,
		e.ID, e.CreatedAt, e.Format, e.Path, e.GraphHash)
	return e, err
}

func (s *Store) ListRunbookExports() ([]RunbookExport, error) {
	rows, err := s.db.Query(`SELECT id, created_at, format, path, graph_hash FROM runbook_exports ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunbookExport
	for rows.Next() {
		var e RunbookExport
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Format, &e.Path, &e.GraphHash); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) RunbookExportByID(id string) (*RunbookExport, error) {
	rows, err := s.db.Query(`SELECT id, created_at, format, path, graph_hash FROM runbook_exports WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var e RunbookExport
	if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Format, &e.Path, &e.GraphHash); err != nil {
		return nil, err
	}
	return &e, nil
}

func (s *Store) DeleteRunbookExport(id string) error {
	_, err := s.db.Exec(`DELETE FROM runbook_exports WHERE id = ?`, id)
	return err
}
