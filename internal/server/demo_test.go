// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http/httptest"
	"testing"
)

func TestDemoBlocksWhatLeavesTheSimulation(t *testing.T) {
	cases := []struct {
		method, path string
		blocked      bool
	}{
		{"GET", "/api/v1/repos", false},
		{"POST", "/api/v1/repos", true},
		{"DELETE", "/api/v1/repos/abc", true},
		{"POST", "/api/v1/notifications/test", true},
		{"PUT", "/api/v1/metrics/token", true},
		{"POST", "/api/v1/self-drill", true},
		{"GET", "/api/v1/drill-runners", false},
		{"POST", "/api/v1/drill-runners/local/check", true},
		{"POST", "/api/v1/drills/abc/run", false},
		{"POST", "/api/v1/triage/abc", false},
		{"PUT", "/api/v1/settings/runbook.lab", false},
		{"POST", "/api/v1/runbook/exports", false},
	}
	for _, c := range cases {
		_, got := demoBlocked(httptest.NewRequest(c.method, c.path, nil))
		if got != c.blocked {
			t.Errorf("%s %s blocked = %v; want %v", c.method, c.path, got, c.blocked)
		}
	}
}
