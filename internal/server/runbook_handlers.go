// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

func (s *Server) handleCreateRunbookExport(w http.ResponseWriter, _ *http.Request) {
	exp, err := s.runbook.Export(time.Now())
	if err != nil {
		s.internalErr(w, "export runbook", err)
		return
	}
	s.bus.Publish("runbook.exported", map[string]string{"id": exp.ID, "graph_hash": exp.GraphHash})
	writeJSON(w, http.StatusCreated, exp)
}

type runbookExportItem struct {
	store.RunbookExport
	Stale bool `json:"stale"`
}

// handleListRunbookExports lists past exports, each flagged stale when
// the live graph hash has moved on since it was generated.
func (s *Server) handleListRunbookExports(w http.ResponseWriter, _ *http.Request) {
	exports, err := s.st.ListRunbookExports()
	if err != nil {
		s.internalErr(w, "list exports", err)
		return
	}
	currentHash, _, _, err := s.graph.ComputeHash()
	if err != nil {
		s.internalErr(w, "compute graph hash", err)
		return
	}
	out := make([]runbookExportItem, 0, len(exports))
	for _, e := range exports {
		out = append(out, runbookExportItem{RunbookExport: e, Stale: e.GraphHash != currentHash})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) serveExportFile(w http.ResponseWriter, r *http.Request, filename, contentType string) {
	exp, err := s.st.RunbookExportByID(r.PathValue("id"))
	if err != nil {
		s.internalErr(w, "load export", err)
		return
	}
	if exp == nil {
		writeErr(w, http.StatusNotFound, "not_found", "export not found")
		return
	}
	raw, err := os.ReadFile(filepath.Join(exp.Path, filename))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "export file missing on disk")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	_, _ = w.Write(raw)
}

func (s *Server) handleDownloadRunbook(w http.ResponseWriter, r *http.Request) {
	s.serveExportFile(w, r, "runbook.md", "text/markdown; charset=utf-8")
}

func (s *Server) handleDownloadGraphJSON(w http.ResponseWriter, r *http.Request) {
	s.serveExportFile(w, r, "graph.json", "application/json")
}

// handleViewRunbookHTML serves the print-ready HTML inline (no attachment
// disposition) so the browser renders it: the user prints it or saves it
// as PDF from there.
func (s *Server) handleViewRunbookHTML(w http.ResponseWriter, r *http.Request) {
	exp, err := s.st.RunbookExportByID(r.PathValue("id"))
	if err != nil {
		s.internalErr(w, "load export", err)
		return
	}
	if exp == nil {
		writeErr(w, http.StatusNotFound, "not_found", "export not found")
		return
	}
	raw, err := os.ReadFile(filepath.Join(exp.Path, "runbook.html"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "export file missing on disk")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(raw)
}
