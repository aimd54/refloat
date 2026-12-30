// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/store"
)

type serviceListItem struct {
	store.Service
	MemberCount int          `json:"member_count"`
	LiveMembers int          `json:"live_members"`
	RPO         mapping.RPO  `json:"rpo"`
	Score       score.Result `json:"score"`
	Pending     int          `json:"pending_triage"`
}

func (s *Server) handleListServices(w http.ResponseWriter, _ *http.Request) {
	services, err := s.st.ListServices()
	if err != nil {
		s.internalErr(w, "list services", err)
		return
	}
	rpos, err := s.mapper.RPOForServices(time.Now())
	if err != nil {
		s.internalErr(w, "compute rpo", err)
		return
	}

	now := time.Now()
	out := make([]serviceListItem, 0, len(services))
	for _, svc := range services {
		item := serviceListItem{Service: svc, RPO: rpos[svc.ID]}
		item.Score, err = s.scorer.ForService(svc, rpos[svc.ID], now)
		if err != nil {
			s.internalErr(w, "compute score", err)
			return
		}
		members, err := s.st.ServiceMembers(svc.ID)
		if err != nil {
			s.internalErr(w, "service members", err)
			return
		}
		item.MemberCount = len(members)
		for _, m := range members {
			if m.DeletedAt == nil {
				item.LiveMembers++
			}
		}
		pending, err := s.st.ListMappings(store.MappingFilter{ServiceID: svc.ID, Statuses: []string{"suggested"}})
		if err != nil {
			s.internalErr(w, "pending mappings", err)
			return
		}
		item.Pending = len(pending)
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleServiceDetail(w http.ResponseWriter, r *http.Request) {
	svc, err := s.st.ServiceByID(r.PathValue("id"))
	if err != nil {
		s.internalErr(w, "load service", err)
		return
	}
	if svc == nil {
		writeErr(w, http.StatusNotFound, "not_found", "service not found")
		return
	}
	members, err := s.st.ServiceMembers(svc.ID)
	if err != nil {
		s.internalErr(w, "service members", err)
		return
	}
	mappings, err := s.st.ListMappings(store.MappingFilter{ServiceID: svc.ID})
	if err != nil {
		s.internalErr(w, "service mappings", err)
		return
	}
	rpos, err := s.mapper.RPOForServices(time.Now())
	if err != nil {
		s.internalErr(w, "compute rpo", err)
		return
	}
	scoreRes, err := s.scorer.ForService(*svc, rpos[svc.ID], time.Now())
	if err != nil {
		s.internalErr(w, "compute score", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":  svc,
		"members":  members,
		"mappings": mappings,
		"rpo":      rpos[svc.ID],
		"score":    scoreRes,
	})
}

func (s *Server) handleUpdateService(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DisplayName string `json:"display_name"`
		Tier        string `json:"tier"`
		Notes       string `json:"notes"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Tier == "" {
		req.Tier = "silver"
	}
	if err := s.st.UpdateService(r.PathValue("id"), strings.TrimSpace(req.DisplayName), req.Tier, req.Notes); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.bus.Publish("service.updated", map[string]string{"id": r.PathValue("id")})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type triageItem struct {
	store.Mapping
	ServiceName string          `json:"service_name"`
	Parsed      mapping.Subject `json:"parsed_subject"`
}

func (s *Server) handleTriageList(w http.ResponseWriter, _ *http.Request) {
	suggested, err := s.st.ListMappings(store.MappingFilter{Statuses: []string{"suggested"}})
	if err != nil {
		s.internalErr(w, "list triage", err)
		return
	}
	out := make([]triageItem, 0, len(suggested))
	for _, m := range suggested {
		item := triageItem{Mapping: m}
		if svc, err := s.st.ServiceByID(m.ServiceID); err == nil && svc != nil {
			item.ServiceName = svc.Name
		}
		item.Parsed, _ = mapping.ParseSubject(m.Subject)
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleTriageDecide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Decision string `json:"decision"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Decision != "confirm" && req.Decision != "reject" {
		writeErr(w, http.StatusBadRequest, "bad_request", `decision must be "confirm" or "reject"`)
		return
	}
	if err := s.st.DecideMapping(r.PathValue("id"), req.Decision == "confirm"); err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.bus.Publish("triage.decided", map[string]string{"id": r.PathValue("id"), "decision": req.Decision})
	writeJSON(w, http.StatusOK, map[string]string{"status": req.Decision + "ed"})
}

func (s *Server) handleCreateMapping(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServiceID string `json:"service_id"`
		RepoID    string `json:"repo_id"`
		Path      string `json:"path"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.ServiceID == "" || req.RepoID == "" || req.Path == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "service_id, repo_id, and path are required")
		return
	}
	svc, err := s.st.ServiceByID(req.ServiceID)
	if err != nil || svc == nil {
		writeErr(w, http.StatusNotFound, "not_found", "service not found")
		return
	}
	repo, err := s.st.BackupRepoByID(req.RepoID)
	if err != nil || repo == nil {
		writeErr(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}
	subject := mapping.Subject{RepoID: req.RepoID, Path: req.Path}.String()
	if err := s.st.CreateAssertedMapping(req.ServiceID, "backup_path", subject, "created manually"); err != nil {
		s.internalErr(w, "create mapping", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"status": "created"})
}

func (s *Server) handleListProbes(w http.ResponseWriter, _ *http.Request) {
	specs, err := s.st.ListProbeSpecs()
	if err != nil {
		s.internalErr(w, "list probes", err)
		return
	}
	writeJSON(w, http.StatusOK, specs)
}
