// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

type Drill struct {
	ID          string          `json:"id"`
	ServiceID   string          `json:"service_id"`
	Level       int             `json:"level"`
	Schedule    string          `json:"schedule"`
	Enabled     bool            `json:"enabled"`
	Budgets     json.RawMessage `json:"budgets"`
	WindowStart string          `json:"window_start,omitempty"`
	WindowEnd   string          `json:"window_end,omitempty"`
	Runner      string          `json:"runner,omitempty"` // named drill-runner profile; empty = default local
	CreatedAt   string          `json:"created_at"`
}

func (s *Store) CreateDrill(serviceID string, level int, schedule string, budgets json.RawMessage, windowStart, windowEnd, runner string) (Drill, error) {
	if budgets == nil {
		budgets = json.RawMessage("{}")
	}
	d := Drill{
		ID: NewID(), ServiceID: serviceID, Level: level, Schedule: schedule,
		Enabled: true, Budgets: budgets, WindowStart: windowStart, WindowEnd: windowEnd,
		Runner: runner, CreatedAt: Now(),
	}
	_, err := s.db.Exec(`
		INSERT INTO drills (id, service_id, level, schedule, enabled, budgets, window_start, window_end, runner, created_at)
		VALUES (?,?,?,?,1,?,?,?,?,?)
		ON CONFLICT(service_id, level) DO UPDATE SET
			schedule = excluded.schedule, enabled = 1, budgets = excluded.budgets,
			window_start = excluded.window_start, window_end = excluded.window_end, runner = excluded.runner`,
		d.ID, d.ServiceID, d.Level, d.Schedule, string(d.Budgets), nullIfEmpty(d.WindowStart), nullIfEmpty(d.WindowEnd), d.Runner, d.CreatedAt)
	if err != nil {
		return d, err
	}
	// The upsert may have kept an existing row's id.
	existing, err := s.DrillByServiceLevel(serviceID, level)
	if err != nil || existing == nil {
		return d, err
	}
	return *existing, nil
}

func (s *Store) UpdateDrill(id string, schedule string, enabled bool, budgets json.RawMessage, windowStart, windowEnd, runner string) error {
	if budgets == nil {
		budgets = json.RawMessage("{}")
	}
	res, err := s.db.Exec(
		`UPDATE drills SET schedule = ?, enabled = ?, budgets = ?, window_start = ?, window_end = ?, runner = ? WHERE id = ?`,
		schedule, enabled, string(budgets), nullIfEmpty(windowStart), nullIfEmpty(windowEnd), runner, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("drill not found")
	}
	return nil
}

func (s *Store) DeleteDrill(id string) error {
	_, err := s.db.Exec(`DELETE FROM drills WHERE id = ?`, id)
	return err
}

const drillSelect = `SELECT id, service_id, level, schedule, enabled, budgets,
	COALESCE(window_start,''), COALESCE(window_end,''), runner, created_at FROM drills`

func (s *Store) ListDrills() ([]Drill, error) {
	rows, err := s.db.Query(drillSelect + ` ORDER BY service_id, level`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Drill
	for rows.Next() {
		d, err := scanDrill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) DrillByID(id string) (*Drill, error) {
	return s.drillRow(drillSelect+` WHERE id = ?`, id)
}

func (s *Store) DrillByServiceLevel(serviceID string, level int) (*Drill, error) {
	return s.drillRow(drillSelect+` WHERE service_id = ? AND level = ?`, serviceID, level)
}

func (s *Store) drillRow(q string, args ...any) (*Drill, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	d, err := scanDrill(rows)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func scanDrill(rows *sql.Rows) (Drill, error) {
	var d Drill
	var budgets string
	err := rows.Scan(&d.ID, &d.ServiceID, &d.Level, &d.Schedule, &d.Enabled, &budgets, &d.WindowStart, &d.WindowEnd, &d.Runner, &d.CreatedAt)
	d.Budgets = json.RawMessage(budgets)
	return d, err
}

type DrillRun struct {
	ID           string          `json:"id"`
	DrillID      string          `json:"drill_id"`
	StartedAt    string          `json:"started_at"`
	FinishedAt   *string         `json:"finished_at,omitempty"`
	Status       string          `json:"status"`
	FailureKind  string          `json:"failure_kind,omitempty"`
	RTOms        *int64          `json:"rto_ms,omitempty"`
	Metrics      json.RawMessage `json:"metrics"`
	EvidencePath string          `json:"evidence_path,omitempty"`
	Summary      string          `json:"summary,omitempty"`
}

func (s *Store) CreateDrillRun(drillID string) (DrillRun, error) {
	r := DrillRun{ID: NewID(), DrillID: drillID, StartedAt: Now(), Status: "running", Metrics: json.RawMessage("{}")}
	_, err := s.db.Exec(
		`INSERT INTO drill_runs (id, drill_id, started_at, status, metrics) VALUES (?,?,?,?,'{}')`,
		r.ID, r.DrillID, r.StartedAt, r.Status)
	return r, err
}

func (s *Store) FinishDrillRun(id, status, failureKind string, rtoMS *int64, metrics json.RawMessage, evidencePath, summary string) error {
	if metrics == nil {
		metrics = json.RawMessage("{}")
	}
	_, err := s.db.Exec(`
		UPDATE drill_runs SET finished_at = ?, status = ?, failure_kind = ?, rto_ms = ?, metrics = ?, evidence_path = ?, summary = ?
		WHERE id = ?`,
		Now(), status, nullIfEmpty(failureKind), rtoMS, string(metrics), nullIfEmpty(evidencePath), nullIfEmpty(summary), id)
	return err
}

type DrillRunFilter struct {
	DrillID   string
	ServiceID string
	Since     string // started_at >= Since (timestamps sort lexicographically)
	Status    string
	Limit     int
}

func (s *Store) ListDrillRuns(f DrillRunFilter) ([]DrillRun, error) {
	q := drillRunSelect + ` WHERE 1=1`
	var args []any
	if f.DrillID != "" {
		q += ` AND r.drill_id = ?`
		args = append(args, f.DrillID)
	}
	if f.ServiceID != "" {
		q += ` AND r.drill_id IN (SELECT id FROM drills WHERE service_id = ?)`
		args = append(args, f.ServiceID)
	}
	if f.Since != "" {
		q += ` AND r.started_at >= ?`
		args = append(args, f.Since)
	}
	if f.Status != "" {
		q += ` AND r.status = ?`
		args = append(args, f.Status)
	}
	q += ` ORDER BY r.started_at DESC`
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	q += ` LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DrillRun
	for rows.Next() {
		r, err := scanDrillRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DrillRunByID(id string) (*DrillRun, error) {
	rows, err := s.db.Query(drillRunSelect+` WHERE r.id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	r, err := scanDrillRun(rows)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// LatestPassedRun returns the most recent successful run per drill for a
// service, keyed by level: the verification-stamp source (design doc,
// "Runbook generator").
func (s *Store) LatestPassedRuns(serviceID string) (map[int]DrillRun, error) {
	rows, err := s.db.Query(`
		SELECT d.level, `+drillRunColumns+`
		FROM drill_runs r JOIN drills d ON d.id = r.drill_id
		WHERE d.service_id = ? AND r.status = 'passed'
		ORDER BY r.started_at ASC`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]DrillRun{}
	for rows.Next() {
		var level int
		r, err := scanDrillRunWith(rows, &level)
		if err != nil {
			return nil, err
		}
		out[level] = r // ascending order: the last write per level wins
	}
	return out, rows.Err()
}

// DrillRunStat is a run count grouped by status and failure kind, for the
// refloat_drill_runs_total metric.
type DrillRunStat struct {
	Status      string
	FailureKind string
	Count       int64
}

func (s *Store) DrillRunCounts() ([]DrillRunStat, error) {
	rows, err := s.db.Query(`
		SELECT status, COALESCE(failure_kind, ''), COUNT(*)
		FROM drill_runs
		GROUP BY status, failure_kind
		ORDER BY status, failure_kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DrillRunStat
	for rows.Next() {
		var st DrillRunStat
		if err := rows.Scan(&st.Status, &st.FailureKind, &st.Count); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

const drillRunColumns = `r.id, r.drill_id, r.started_at, r.finished_at, r.status,
	COALESCE(r.failure_kind,''), r.rto_ms, r.metrics, COALESCE(r.evidence_path,''), COALESCE(r.summary,'')`

const drillRunSelect = `SELECT ` + drillRunColumns + ` FROM drill_runs r`

func scanDrillRun(rows *sql.Rows) (DrillRun, error) {
	return scanDrillRunWith(rows, nil)
}

func scanDrillRunWith(rows *sql.Rows, level *int) (DrillRun, error) {
	var r DrillRun
	var finished sql.NullString
	var rto sql.NullInt64
	var metrics string
	dest := []any{}
	if level != nil {
		dest = append(dest, level)
	}
	dest = append(dest, &r.ID, &r.DrillID, &r.StartedAt, &finished, &r.Status, &r.FailureKind, &rto, &metrics, &r.EvidencePath, &r.Summary)
	if err := rows.Scan(dest...); err != nil {
		return r, err
	}
	if finished.Valid {
		r.FinishedAt = &finished.String
	}
	if rto.Valid {
		r.RTOms = &rto.Int64
	}
	r.Metrics = json.RawMessage(metrics)
	return r, nil
}

// EvidenceRef points at one run's on-disk evidence bundle.
type EvidenceRef struct {
	RunID string
	Path  string
}

// DrillRunsWithEvidenceBefore lists runs whose evidence bundle is older
// than the cutoff: candidates for retention GC.
func (s *Store) DrillRunsWithEvidenceBefore(before string) ([]EvidenceRef, error) {
	rows, err := s.db.Query(
		`SELECT id, evidence_path FROM drill_runs WHERE evidence_path != '' AND started_at < ?`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EvidenceRef
	for rows.Next() {
		var ref EvidenceRef
		if err := rows.Scan(&ref.RunID, &ref.Path); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// ClearDrillRunEvidence records that a run's evidence bundle was
// removed by retention; the run itself (status, RTO, metrics) stays.
func (s *Store) ClearDrillRunEvidence(runID string) error {
	_, err := s.db.Exec(`UPDATE drill_runs SET evidence_path = '' WHERE id = ?`, runID)
	return err
}

// BackdateDrillRunForTest rewrites a run's started_at; retention tests
// need aged rows and the canonical clock is not injectable.
func (s *Store) BackdateDrillRunForTest(runID, startedAt string) error {
	_, err := s.db.Exec(`UPDATE drill_runs SET started_at = ? WHERE id = ?`, startedAt, runID)
	return err
}
