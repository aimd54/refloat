// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"strings"
)

// EnableDemo makes every request act as the given user, with no session,
// and refuses the actions that would reach outside the simulated lab.
func (s *Server) EnableDemo(userID string) { s.demoUser = userID }

const demoMessage = "not available in the demo: it would reach outside the simulated lab"

// demoBlocked lists what the demo refuses: adding or removing real
// repositories, checking a drill runner, sending a test notification,
// storing tokens, and setting up self-protection on a directory that is
// thrown away on exit.
// Everything else works on the simulation. (The demo wires no notifier,
// so a saved ntfy target is never sent to.)
func demoBlocked(r *http.Request) (string, bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return "", false
	}
	switch r.URL.Path {
	case "/api/v1/repos",
		"/api/v1/notifications/test",
		"/api/v1/notifications/token",
		"/api/v1/metrics/token",
		"/api/v1/self-drill":
		return demoMessage, true
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/repos/") || strings.HasPrefix(r.URL.Path, "/api/v1/drill-runners/") {
		return demoMessage, true
	}
	return "", false
}
