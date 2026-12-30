// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/store"
)

type drillListItem struct {
	store.Drill
	ServiceName string          `json:"service_name"`
	LastRun     *store.DrillRun `json:"last_run,omitempty"`
}

// handleListDrillRunners lists the selectable drill runners (the default
// local one plus any configured remote profiles) so the UI can offer a
// choice. Docker hosts may carry credentials in the URL, so only names
// are returned.
func (s *Server) handleListDrillRunners(w http.ResponseWriter, _ *http.Request) {
	profiles := s.drills.Runners()
	names := make([]string, 0, len(profiles))
	for _, p := range profiles {
		names = append(names, p.Name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runners": names})
}

func (s *Server) handleListDrills(w http.ResponseWriter, _ *http.Request) {
	drills, err := s.st.ListDrills()
	if err != nil {
		s.internalErr(w, "list drills", err)
		return
	}
	out := make([]drillListItem, 0, len(drills))
	for _, d := range drills {
		item := drillListItem{Drill: d}
		if svc, err := s.st.ServiceByID(d.ServiceID); err == nil && svc != nil {
			item.ServiceName = svc.Name
		}
		runs, err := s.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
		if err == nil && len(runs) == 1 {
			item.LastRun = &runs[0]
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateDrill(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServiceID   string          `json:"service_id"`
		Level       *int            `json:"level"`
		Schedule    string          `json:"schedule,omitempty"`
		Budgets     json.RawMessage `json:"budgets,omitempty"`
		WindowStart string          `json:"window_start,omitempty"`
		WindowEnd   string          `json:"window_end,omitempty"`
		Runner      string          `json:"runner,omitempty"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.ServiceID == "" || req.Level == nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "service_id and level are required")
		return
	}
	if *req.Level < 0 || *req.Level > 4 {
		writeErr(w, http.StatusBadRequest, "bad_request", "level must be 0–4")
		return
	}
	if req.Runner != "" && !s.drills.ValidRunner(req.Runner) {
		writeErr(w, http.StatusBadRequest, "bad_request", "unknown drill runner")
		return
	}
	svc, err := s.st.ServiceByID(req.ServiceID)
	if err != nil || svc == nil {
		writeErr(w, http.StatusNotFound, "not_found", "service not found")
		return
	}
	if req.Schedule == "" {
		req.Schedule = drill.DefaultSchedule(*req.Level)
	}
	if err := drill.ValidateSchedule(req.Schedule); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_schedule", fmt.Sprintf("invalid cron expression: %v", err))
		return
	}
	d, err := s.st.CreateDrill(req.ServiceID, *req.Level, req.Schedule, req.Budgets, req.WindowStart, req.WindowEnd, req.Runner)
	if err != nil {
		s.internalErr(w, "create drill", err)
		return
	}
	if err := s.drills.Reload(); err != nil {
		s.log.Warn("drill reload", "err", err)
	}
	s.bus.Publish("drills.changed", map[string]string{"id": d.ID})
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) handleUpdateDrill(w http.ResponseWriter, r *http.Request) {
	existing, err := s.st.DrillByID(r.PathValue("id"))
	if err != nil {
		s.internalErr(w, "load drill", err)
		return
	}
	if existing == nil {
		writeErr(w, http.StatusNotFound, "not_found", "drill not found")
		return
	}
	req := struct {
		Schedule    string          `json:"schedule"`
		Enabled     *bool           `json:"enabled"`
		Budgets     json.RawMessage `json:"budgets"`
		WindowStart *string         `json:"window_start"`
		WindowEnd   *string         `json:"window_end"`
		Runner      *string         `json:"runner"`
	}{}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	schedule := existing.Schedule
	if req.Schedule != "" {
		schedule = req.Schedule
	}
	if err := drill.ValidateSchedule(schedule); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_schedule", err.Error())
		return
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	budgets := existing.Budgets
	if req.Budgets != nil {
		budgets = req.Budgets
	}
	windowStart, windowEnd := existing.WindowStart, existing.WindowEnd
	if req.WindowStart != nil {
		windowStart = *req.WindowStart
	}
	if req.WindowEnd != nil {
		windowEnd = *req.WindowEnd
	}
	runner := existing.Runner
	if req.Runner != nil {
		runner = *req.Runner
	}
	if runner != "" && !s.drills.ValidRunner(runner) {
		writeErr(w, http.StatusBadRequest, "bad_request", "unknown drill runner")
		return
	}
	if err := s.st.UpdateDrill(existing.ID, schedule, enabled, budgets, windowStart, windowEnd, runner); err != nil {
		s.internalErr(w, "update drill", err)
		return
	}
	if err := s.drills.Reload(); err != nil {
		s.log.Warn("drill reload", "err", err)
	}
	s.bus.Publish("drills.changed", map[string]string{"id": existing.ID})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDeleteDrill(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteDrill(r.PathValue("id")); err != nil {
		s.internalErr(w, "delete drill", err)
		return
	}
	if err := s.drills.Reload(); err != nil {
		s.log.Warn("drill reload", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleRunDrill(w http.ResponseWriter, r *http.Request) {
	if err := s.drills.RunNow(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "triggered"})
}

func (s *Server) handleListDrillRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	runs, err := s.st.ListDrillRuns(store.DrillRunFilter{
		DrillID:   q.Get("drill_id"),
		ServiceID: q.Get("service_id"),
	})
	if err != nil {
		s.internalErr(w, "list drill runs", err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) handleDrillRunDetail(w http.ResponseWriter, r *http.Request) {
	run, err := s.st.DrillRunByID(r.PathValue("id"))
	if err != nil {
		s.internalErr(w, "load drill run", err)
		return
	}
	if run == nil {
		writeErr(w, http.StatusNotFound, "not_found", "drill run not found")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// handleDrillRunTranscript serves the parsed transcript for the UI's
// evidence viewer.
func (s *Server) handleDrillRunTranscript(w http.ResponseWriter, r *http.Request) {
	run, err := s.st.DrillRunByID(r.PathValue("id"))
	if err != nil || run == nil || run.EvidencePath == "" {
		writeErr(w, http.StatusNotFound, "not_found", "no evidence for this run")
		return
	}
	raw, err := drill.ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/jsonl")
	_, _ = w.Write(raw)
}

// handleDrillRunClosure serves an L4 run's recovery closure report
// (closure.json from the evidence bundle); runs without one get 404.
func (s *Server) handleDrillRunClosure(w http.ResponseWriter, r *http.Request) {
	run, err := s.st.DrillRunByID(r.PathValue("id"))
	if err != nil || run == nil || run.EvidencePath == "" {
		writeErr(w, http.StatusNotFound, "not_found", "no evidence for this run")
		return
	}
	raw, err := drill.ReadBundleFile(run.EvidencePath, "closure.json")
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "this run has no closure report")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func (s *Server) handleDrillRunEvidence(w http.ResponseWriter, r *http.Request) {
	run, err := s.st.DrillRunByID(r.PathValue("id"))
	if err != nil || run == nil || run.EvidencePath == "" {
		writeErr(w, http.StatusNotFound, "not_found", "no evidence for this run")
		return
	}
	w.Header().Set("Content-Type", "application/zstd")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "evidence-"+run.ID+".tar.zst"))
	http.ServeFile(w, r, run.EvidencePath)
}
