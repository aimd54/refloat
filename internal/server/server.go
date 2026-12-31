// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package server assembles the HTTP API: routing, middleware, auth,
// and the SSE event bus.
package server

import (
	"log/slog"
	"net/http"

	refloat "github.com/aimd54/refloat"
	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/config"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/notify"
	"github.com/aimd54/refloat/internal/runbook"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
	"github.com/aimd54/refloat/internal/version"
)

type Server struct {
	cfg     config.Config
	st      *store.Store
	box     *secret.Box
	graph   *graph.Service
	collect *collect.Manager
	mapper  *mapping.Mapper
	drills  *drill.Engine
	scorer  *score.Computer
	runbook *runbook.Generator
	notify  *notify.Service
	bus     *Bus
	log     *slog.Logger

	handler http.Handler

	// demoUser, when set, is the account every request acts as: the demo
	// mode needs no sign-in (see demo.go).
	demoUser string
}

func New(cfg config.Config, st *store.Store, box *secret.Box, g *graph.Service, mgr *collect.Manager, mapper *mapping.Mapper, drills *drill.Engine, scorer *score.Computer, rb *runbook.Generator, nt *notify.Service, bus *Bus, log *slog.Logger) *Server {
	s := &Server{cfg: cfg, st: st, box: box, graph: g, collect: mgr, mapper: mapper, drills: drills, scorer: scorer, runbook: rb, notify: nt, bus: bus, log: log}

	mux := http.NewServeMux()
	s.routes(mux)

	s.handler = s.withRecover(s.withLog(withSecurityHeaders(s.withAuth(mux))))
	return s
}

// Handler returns the fully assembled middleware chain.
func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/v1/version", func(w http.ResponseWriter, _ *http.Request) {
		source := s.cfg.SourceURL
		if source == "" {
			source = version.SourceURL()
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"version":    version.Version,
			"commit":     version.Commit,
			"source_url": source,
		})
	})
	mux.HandleFunc("GET /api/v1/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(refloat.OpenAPISpec)
	})

	mux.HandleFunc("GET /licenses.txt", s.handleLicenses)

	mux.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	mux.HandleFunc("POST /api/v1/auth/setup", s.handleAuthSetup)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("GET /api/v1/auth/me", s.handleAuthMe)

	mux.HandleFunc("GET /api/v1/events", s.handleEvents)

	mux.HandleFunc("GET /api/v1/graph", s.handleGraph)
	mux.HandleFunc("GET /api/v1/entities/{id}", s.handleEntity)
	mux.HandleFunc("GET /api/v1/entities/{id}/observations", s.handleEntityObservations)
	mux.HandleFunc("GET /api/v1/impact/{id}", s.handleImpact)
	mux.HandleFunc("GET /api/v1/timeline", s.handleTimeline)

	mux.HandleFunc("GET /api/v1/collectors", s.handleCollectors)
	mux.HandleFunc("POST /api/v1/collect/{name}", s.handleCollectNow)

	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/v1/settings/{key}", s.handlePutSetting)

	mux.HandleFunc("GET /api/v1/repos", s.handleListRepos)
	mux.HandleFunc("POST /api/v1/repos", s.handleCreateRepo)
	mux.HandleFunc("DELETE /api/v1/repos/{id}", s.handleDeleteRepo)

	mux.HandleFunc("GET /api/v1/services", s.handleListServices)
	mux.HandleFunc("GET /api/v1/services/{id}", s.handleServiceDetail)
	mux.HandleFunc("PATCH /api/v1/services/{id}", s.handleUpdateService)

	mux.HandleFunc("GET /api/v1/triage", s.handleTriageList)
	mux.HandleFunc("POST /api/v1/triage/{id}", s.handleTriageDecide)
	mux.HandleFunc("POST /api/v1/mappings", s.handleCreateMapping)

	mux.HandleFunc("GET /api/v1/probes", s.handleListProbes)

	mux.HandleFunc("GET /api/v1/self-drill", s.handleGetSelfDrill)
	mux.HandleFunc("POST /api/v1/self-drill", s.handleSetupSelfDrill)

	mux.HandleFunc("GET /api/v1/drills", s.handleListDrills)
	mux.HandleFunc("GET /api/v1/drill-runners", s.handleListDrillRunners)
	mux.HandleFunc("POST /api/v1/drill-runners/{name}/check", s.handleCheckDrillRunner)
	mux.HandleFunc("POST /api/v1/drills", s.handleCreateDrill)
	mux.HandleFunc("PATCH /api/v1/drills/{id}", s.handleUpdateDrill)
	mux.HandleFunc("DELETE /api/v1/drills/{id}", s.handleDeleteDrill)
	mux.HandleFunc("POST /api/v1/drills/{id}/run", s.handleRunDrill)
	mux.HandleFunc("GET /api/v1/drill-runs", s.handleListDrillRuns)
	mux.HandleFunc("GET /api/v1/drill-runs/{id}", s.handleDrillRunDetail)
	mux.HandleFunc("GET /api/v1/drill-runs/{id}/transcript", s.handleDrillRunTranscript)
	mux.HandleFunc("GET /api/v1/drill-runs/{id}/evidence", s.handleDrillRunEvidence)
	mux.HandleFunc("GET /api/v1/drill-runs/{id}/closure", s.handleDrillRunClosure)

	mux.HandleFunc("POST /api/v1/runbook/exports", s.handleCreateRunbookExport)
	mux.HandleFunc("GET /api/v1/runbook/exports", s.handleListRunbookExports)
	mux.HandleFunc("GET /api/v1/runbook/exports/{id}/download", s.handleDownloadRunbook)
	mux.HandleFunc("GET /api/v1/runbook/exports/{id}/html", s.handleViewRunbookHTML)
	mux.HandleFunc("GET /api/v1/runbook/exports/{id}/graph", s.handleDownloadGraphJSON)

	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("GET /api/v1/metrics/status", s.handleMetricsStatus)
	mux.HandleFunc("PUT /api/v1/metrics/token", s.handlePutMetricsToken)
	mux.HandleFunc("DELETE /api/v1/metrics/token", s.handleDeleteMetricsToken)

	mux.HandleFunc("GET /api/v1/notifications", s.handleListNotifications)
	mux.HandleFunc("POST /api/v1/notifications/test", s.handleTestNotification)
	mux.HandleFunc("PUT /api/v1/notifications/token", s.handlePutNotifyToken)
	mux.HandleFunc("DELETE /api/v1/notifications/token", s.handleDeleteNotifyToken)

	// Everything else is the embedded SPA (deep links fall back to index.html).
	mux.Handle("GET /", spaHandler())
}
