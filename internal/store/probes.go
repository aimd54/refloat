// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

type ProbeSpecRow struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	YAML     string `json:"yaml"`
	LoadedAt string `json:"loaded_at"`
}

func (s *Store) UpsertProbeSpec(name, source, yaml string) error {
	_, err := s.db.Exec(`
		INSERT INTO probe_specs (name, source, yaml, loaded_at) VALUES (?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET source = excluded.source, yaml = excluded.yaml, loaded_at = excluded.loaded_at`,
		name, source, yaml, Now())
	return err
}

func (s *Store) ListProbeSpecs() ([]ProbeSpecRow, error) {
	rows, err := s.db.Query(`SELECT name, source, yaml, loaded_at FROM probe_specs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProbeSpecRow
	for rows.Next() {
		var r ProbeSpecRow
		if err := rows.Scan(&r.Name, &r.Source, &r.YAML, &r.LoadedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
