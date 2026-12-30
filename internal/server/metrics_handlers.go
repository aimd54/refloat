// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/metrics"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/version"
)

// metricsTokenSecretKey stores the optional scrape bearer token, encrypted
// at rest like every other credential, never through the plain settings
// endpoints.
const metricsTokenSecretKey = "metrics.scrape.token"

func (s *Server) metricsEnabled() bool {
	var enabled bool
	_, _ = s.st.GetSetting("metrics.enabled", &enabled)
	return enabled
}

func (s *Server) metricsToken() (string, bool) {
	ct, ok, err := s.st.Secret(metricsTokenSecretKey)
	if err != nil || !ok {
		return "", false
	}
	pt, err := s.box.Decrypt(ct)
	if err != nil {
		s.log.Error("metrics: decrypt token", "err", err)
		return "", false
	}
	return string(pt), true
}

// handleMetrics serves a Prometheus exposition snapshot. It lives outside
// the cookie-auth plane (scrapers have no session), so it is its own
// gatekeeper: disabled by default (404 when off), and, when a token is
// configured, requiring a matching bearer token. Operators are expected
// to bind the listener to localhost or a trusted network besides.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.metricsEnabled() {
		writeErr(w, http.StatusNotFound, "not_found", "metrics endpoint is disabled")
		return
	}
	if token, ok := s.metricsToken(); ok {
		want := "Bearer " + token
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeErr(w, http.StatusUnauthorized, "unauthenticated", "valid bearer token required")
			return
		}
	}

	now := time.Now()
	enc := metrics.New()
	enc.Gauge("refloat_build_info", "Build metadata; the value is always 1.", 1,
		metrics.Label{Name: "version", Value: version.Version},
		metrics.Label{Name: "commit", Value: version.Commit})

	services, err := s.st.ListServices()
	if err != nil {
		s.internalErr(w, "metrics: services", err)
		return
	}
	rpos, err := s.mapper.RPOForServices(now)
	if err != nil {
		s.internalErr(w, "metrics: rpo", err)
		return
	}
	scores := map[string]score.Result{}
	for _, svc := range services {
		rpo := rpos[svc.ID]
		res, err := s.scorer.ForService(svc, rpo, now)
		if err != nil {
			s.internalErr(w, "metrics: score", err)
			return
		}
		scores[svc.ID] = res
		svcLbl := metrics.Label{Name: "service", Value: svc.Name}

		enc.Gauge("refloat_restore_confidence", "Restore-confidence score per service (0-100).",
			float64(res.Score), svcLbl)
		if rpo.Mapped && rpo.MeasuredSeconds != nil {
			enc.Gauge("refloat_rpo_seconds", "Age of the newest backup covering a service, in seconds.",
				float64(*rpo.MeasuredSeconds), svcLbl)
		}
		if rpo.Mapped && rpo.PolicySeconds > 0 {
			enc.Gauge("refloat_rpo_policy_seconds", "Per-service RPO policy threshold, in seconds.",
				float64(rpo.PolicySeconds), svcLbl)
		}
		enc.Gauge("refloat_rpo_breach", "1 when a service's measured RPO breaches policy, else 0.",
			b2f(rpo.Breach), svcLbl)

		passes, err := s.st.LatestPassedRuns(svc.ID)
		if err != nil {
			s.internalErr(w, "metrics: passed runs", err)
			return
		}
		for level, run := range passes {
			when := run.StartedAt
			if run.FinishedAt != nil {
				when = *run.FinishedAt
			}
			if ts, ok := unixOf(when); ok {
				enc.Gauge("refloat_drill_last_success_timestamp",
					"Unix time of the last passing drill per service and level.", ts,
					svcLbl, metrics.Label{Name: "level", Value: strconv.Itoa(level)})
			}
		}
	}
	enc.Gauge("refloat_lab_score", "Lab-wide restore-confidence score (0-100).",
		float64(s.scorer.LabScore(scores, services)))
	enc.Gauge("refloat_services_total", "Number of synthesized services.", float64(len(services)))

	counts, err := s.st.DrillRunCounts()
	if err != nil {
		s.internalErr(w, "metrics: drill counts", err)
		return
	}
	for _, c := range counts {
		enc.Counter("refloat_drill_runs_total", "Drill runs by status and failure kind.",
			float64(c.Count),
			metrics.Label{Name: "status", Value: c.Status},
			metrics.Label{Name: "failure_kind", Value: c.FailureKind})
	}

	statuses, err := s.collect.Statuses()
	if err != nil {
		s.internalErr(w, "metrics: collectors", err)
		return
	}
	for name, cs := range statuses {
		colLbl := metrics.Label{Name: "collector", Value: name}
		enc.Gauge("refloat_collector_up", "1 when the collector's last run succeeded, else 0.",
			b2f(cs.OK), colLbl)
		if ts, ok := unixOf(cs.LastRun); ok {
			enc.Gauge("refloat_collector_last_run_timestamp", "Unix time of the collector's last run.",
				ts, colLbl)
		}
		enc.Gauge("refloat_collector_last_duration_seconds", "Duration of the collector's last run, in seconds.",
			float64(cs.DurationMS)/1000, colLbl)
		enc.Gauge("refloat_collector_entities", "Entities upserted on the collector's last run.",
			float64(cs.Entities), colLbl)
		enc.Gauge("refloat_collector_edges", "Edges upserted on the collector's last run.",
			float64(cs.Edges), colLbl)
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(enc.String()))
}

// metricsStatus reports whether the endpoint is on and whether a token
// guards it: enough for the settings UI without revealing the token.
func (s *Server) handleMetricsStatus(w http.ResponseWriter, _ *http.Request) {
	_, hasToken := s.metricsToken()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":          s.metricsEnabled(),
		"token_configured": hasToken,
		"endpoint":         "/metrics",
	})
}

func (s *Server) handlePutMetricsToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	if req.Token == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "token is required (use DELETE to remove it)")
		return
	}
	ct, err := s.box.Encrypt([]byte(req.Token))
	if err != nil {
		s.internalErr(w, "encrypt metrics token", err)
		return
	}
	if err := s.st.PutSecret(metricsTokenSecretKey, ct); err != nil {
		s.internalErr(w, "store metrics token", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stored"})
}

func (s *Server) handleDeleteMetricsToken(w http.ResponseWriter, _ *http.Request) {
	if err := s.st.DeleteSecret(metricsTokenSecretKey); err != nil {
		s.internalErr(w, "delete metrics token", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func unixOf(ts string) (float64, bool) {
	if ts == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0, false
	}
	return float64(t.Unix()), true
}
