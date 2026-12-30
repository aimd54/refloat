// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"errors"
	"fmt"
)

type Service struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	DisplayName string  `json:"display_name,omitempty"`
	Tier        string  `json:"tier"`
	Origin      string  `json:"origin"`
	Notes       string  `json:"notes,omitempty"`
	CreatedAt   string  `json:"created_at"`
	DeletedAt   *string `json:"deleted_at,omitempty"`
}

// EnsureServiceAuto creates the service if the name is new; an existing
// service is returned untouched so user-set tier/display/notes survive
// every re-synthesis.
func (s *Store) EnsureServiceAuto(name string) (Service, bool, error) {
	res, err := s.db.Exec(
		`INSERT INTO services (id, name, tier, origin, created_at) VALUES (?,?,?,?,?)
		 ON CONFLICT(name) DO NOTHING`,
		NewID(), name, "silver", "auto", Now(),
	)
	if err != nil {
		return Service{}, false, err
	}
	created, _ := res.RowsAffected()
	svc, err := s.ServiceByName(name)
	if err != nil {
		return Service{}, false, err
	}
	if svc == nil {
		return Service{}, false, fmt.Errorf("service %q vanished during ensure", name)
	}
	return *svc, created > 0, nil
}

const serviceSelect = `SELECT id, name, COALESCE(display_name,''), tier, origin, COALESCE(notes,''), created_at, deleted_at FROM services`

func (s *Store) ListServices() ([]Service, error) {
	rows, err := s.db.Query(serviceSelect + ` WHERE deleted_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		svc, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}

func (s *Store) ServiceByID(id string) (*Service, error) {
	return s.serviceRow(serviceSelect+` WHERE id = ?`, id)
}

func (s *Store) ServiceByName(name string) (*Service, error) {
	return s.serviceRow(serviceSelect+` WHERE name = ?`, name)
}

func (s *Store) serviceRow(q string, args ...any) (*Service, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	svc, err := scanService(rows)
	if err != nil {
		return nil, err
	}
	return &svc, nil
}

func scanService(rows *sql.Rows) (Service, error) {
	var svc Service
	var deleted sql.NullString
	err := rows.Scan(&svc.ID, &svc.Name, &svc.DisplayName, &svc.Tier, &svc.Origin, &svc.Notes, &svc.CreatedAt, &deleted)
	if deleted.Valid {
		svc.DeletedAt = &deleted.String
	}
	return svc, err
}

// UpdateService applies user edits and marks the service user-owned.
func (s *Store) UpdateService(id, displayName, tier, notes string) error {
	if tier != "gold" && tier != "silver" && tier != "bronze" {
		return fmt.Errorf("invalid tier %q", tier)
	}
	res, err := s.db.Exec(
		`UPDATE services SET display_name = ?, tier = ?, notes = ?, origin = 'user' WHERE id = ? AND deleted_at IS NULL`,
		displayName, tier, notes, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("service not found")
	}
	return nil
}

func (s *Store) ReplaceServiceMembers(serviceID string, entityIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM service_members WHERE service_id = ?`, serviceID); err != nil {
		return err
	}
	for _, eid := range entityIDs {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO service_members (service_id, entity_id) VALUES (?,?)`, serviceID, eid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ServiceMembers(serviceID string) ([]Entity, error) {
	rows, err := s.db.Query(`
		SELECT e.id, e.kind, e.natural_key, e.source, e.attrs, e.first_seen, e.last_seen, e.deleted_at
		FROM service_members sm JOIN entities e ON e.id = sm.entity_id
		WHERE sm.service_id = ? ORDER BY e.kind, e.natural_key`, serviceID)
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

// ServicesForEntities maps entity ids to the services containing them.
func (s *Store) ServicesForEntities(entityIDs []string) (map[string][]Service, error) {
	if len(entityIDs) == 0 {
		return map[string][]Service{}, nil
	}
	q := `SELECT sm.entity_id, ` + serviceColumns + `
		FROM service_members sm JOIN services sv ON sv.id = sm.service_id
		WHERE sv.deleted_at IS NULL AND sm.entity_id IN (` + placeholders(len(entityIDs)) + `)`
	args := make([]any, len(entityIDs))
	for i, id := range entityIDs {
		args[i] = id
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Service{}
	for rows.Next() {
		var eid string
		var svc Service
		var deleted sql.NullString
		if err := rows.Scan(&eid, &svc.ID, &svc.Name, &svc.DisplayName, &svc.Tier, &svc.Origin, &svc.Notes, &svc.CreatedAt, &deleted); err != nil {
			return nil, err
		}
		out[eid] = append(out[eid], svc)
	}
	return out, rows.Err()
}

const serviceColumns = `sv.id, sv.name, COALESCE(sv.display_name,''), sv.tier, sv.origin, COALESCE(sv.notes,''), sv.created_at, sv.deleted_at`
