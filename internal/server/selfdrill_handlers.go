// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// selfServiceName is the synthesized service standing for Refloat's own
// data (the SQLite database and the age key). Drilling it proves Refloat
// can restore itself: the ultimate dogfood.
const selfServiceName = "refloat"

// Canned schedules for the self-protection drills: a weekly repo-integrity
// check and a monthly sample restore. Both are cheap and non-destructive.
const (
	selfL1Schedule = "0 4 * * 0" // Sundays at 04:00, restic check
	selfL2Schedule = "0 5 1 * *" // 1st of the month at 05:00, verified sample restore
)

type selfDrillEntry struct {
	store.Drill
	LastRun *store.DrillRun `json:"last_run,omitempty"`
}

type selfDrillStatus struct {
	Configured   bool             `json:"configured"`
	DataDir      string           `json:"data_dir"`
	AgeKeyInData bool             `json:"age_key_in_data_dir"`
	ServiceID    string           `json:"service_id,omitempty"`
	RepoID       string           `json:"repo_id,omitempty"`
	Path         string           `json:"path,omitempty"`
	RPO          *mapping.RPO     `json:"rpo,omitempty"`
	Drills       []selfDrillEntry `json:"drills,omitempty"`
}

func (s *Server) selfDrillStatus() (selfDrillStatus, error) {
	st := selfDrillStatus{
		DataDir:      s.cfg.DataDir,
		AgeKeyInData: filepath.Clean(filepath.Dir(s.cfg.AgeKeyFile)) == filepath.Clean(s.cfg.DataDir),
	}
	svc, err := s.st.ServiceByName(selfServiceName)
	if err != nil {
		return st, err
	}
	if svc == nil {
		return st, nil
	}
	st.ServiceID = svc.ID

	maps, err := s.st.ListMappings(store.MappingFilter{ServiceID: svc.ID, Statuses: []string{"confirmed"}})
	if err != nil {
		return st, err
	}
	for _, m := range maps {
		if subj, err := mapping.ParseSubject(m.Subject); err == nil {
			st.RepoID = subj.RepoID
			st.Path = subj.Path
			break
		}
	}

	all, err := s.st.ListDrills()
	if err != nil {
		return st, err
	}
	for _, d := range all {
		if d.ServiceID != svc.ID {
			continue
		}
		entry := selfDrillEntry{Drill: d}
		if runs, err := s.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1}); err == nil && len(runs) > 0 {
			entry.LastRun = &runs[0]
		}
		st.Drills = append(st.Drills, entry)
	}

	st.Configured = st.RepoID != "" && len(st.Drills) > 0

	if rpos, err := s.mapper.RPOForServices(time.Now()); err == nil {
		if r, ok := rpos[svc.ID]; ok {
			st.RPO = &r
		}
	}
	return st, nil
}

func (s *Server) handleGetSelfDrill(w http.ResponseWriter, _ *http.Request) {
	st, err := s.selfDrillStatus()
	if err != nil {
		s.internalErr(w, "self-drill status", err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleSetupSelfDrill wires Refloat to drill its own backup: it ensures
// the "refloat" service, records a confirmed mapping to the repo+path that
// holds the data-dir backup, and creates the canned L1/L2 drills. It is
// idempotent: re-running updates the mapping and schedules in place.
func (s *Server) handleSetupSelfDrill(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RepoID string `json:"repo_id"`
		Path   string `json:"path"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if req.RepoID == "" || req.Path == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "repo_id and path are required")
		return
	}
	repo, err := s.st.BackupRepoByID(req.RepoID)
	if err != nil || repo == nil {
		writeErr(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	svc, _, err := s.st.EnsureServiceAuto(selfServiceName)
	if err != nil {
		s.internalErr(w, "ensure self service", err)
		return
	}
	// Mark it gold and user-owned so re-synthesis leaves it alone.
	if err := s.st.UpdateService(svc.ID, "Refloat (self)", "gold",
		"Refloat's own data: the SQLite database and age key. Drilling this proves you can restore Refloat itself after losing the box."); err != nil {
		s.internalErr(w, "label self service", err)
		return
	}

	subject := mapping.Subject{RepoID: req.RepoID, Path: req.Path}.String()
	if err := s.st.CreateAssertedMapping(svc.ID, "backup_path", subject, "refloat self-protection"); err != nil {
		s.internalErr(w, "map self backup", err)
		return
	}

	for _, spec := range []struct {
		level    int
		schedule string
	}{{1, selfL1Schedule}, {2, selfL2Schedule}} {
		if _, err := s.st.CreateDrill(svc.ID, spec.level, spec.schedule, nil, "", "", ""); err != nil {
			s.internalErr(w, "create self drill", err)
			return
		}
	}

	s.bus.Publish("selfdrill.configured", map[string]string{"service_id": svc.ID})
	st, err := s.selfDrillStatus()
	if err != nil {
		s.internalErr(w, "self-drill status", err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
