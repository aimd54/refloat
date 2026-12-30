// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

type ObservationMeta struct {
	ID        int64  `json:"id"`
	Collector string `json:"collector"`
	Subject   string `json:"subject"`
	TS        string `json:"ts"`
	SizeBytes int    `json:"size_bytes"`
}

func (s *Store) InsertObservation(collector, subject, ts string, payloadZst []byte) (int64, error) {
	res, err := s.db.Exec(
		`INSERT INTO observations (collector, subject, ts, payload_zst) VALUES (?,?,?,?)`,
		collector, subject, ts, payloadZst)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Observations(collector, subject string, limit int) ([]ObservationMeta, error) {
	q := `SELECT id, collector, COALESCE(subject,''), ts, length(payload_zst) FROM observations WHERE collector = ?`
	args := []any{collector}
	if subject != "" {
		q += ` AND subject = ?`
		args = append(args, subject)
	}
	q += ` ORDER BY ts DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ObservationMeta
	for rows.Next() {
		var m ObservationMeta
		if err := rows.Scan(&m.ID, &m.Collector, &m.Subject, &m.TS, &m.SizeBytes); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) ObservationPayload(id int64) ([]byte, error) {
	var payload []byte
	err := s.db.QueryRow(`SELECT payload_zst FROM observations WHERE id = ?`, id).Scan(&payload)
	return payload, err
}

// PruneObservations enforces the retention policy (used by the GC job).
func (s *Store) PruneObservations(before string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM observations WHERE ts < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) SaveGraphSnapshot(hash, ts string, nodeCount, edgeCount int) error {
	_, err := s.db.Exec(
		`INSERT INTO graph_snapshots (hash, created_at, node_count, edge_count) VALUES (?,?,?,?)
		 ON CONFLICT(hash) DO NOTHING`,
		hash, ts, nodeCount, edgeCount)
	return err
}
