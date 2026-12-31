// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

// remoteRun is an L4 run on the runner "drill-box" at host.
func remoteRun(t *testing.T, host string) store.DrillRun {
	t.Helper()
	h := newL4Harness(t)
	if err := h.st.PutSetting("drill.runners", map[string]any{
		"profiles": []map[string]string{{"name": "drill-box", "docker_host": host}},
	}); err != nil {
		t.Fatal(err)
	}
	d, err := h.st.CreateDrill(h.svcID, 4, DefaultSchedule(4), nil, "", "", "drill-box")
	if err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")
	runs, err := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if err != nil || len(runs) != 1 {
		t.Fatalf("drill runs: %v %v", runs, err)
	}
	return runs[0]
}

func wantFailure(t *testing.T, run store.DrillRun, kind string, wants ...string) {
	t.Helper()
	if run.Status != "failed" || run.FailureKind != kind {
		t.Fatalf("run = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, kind, run.Summary)
	}
	for _, want := range wants {
		if !strings.Contains(run.Summary, want) {
			t.Errorf("summary lacks %q: %s", want, run.Summary)
		}
	}
}

func TestUnreachableRunnerIsNamed(t *testing.T) {
	for _, tc := range []struct{ name, host, want string }{
		{"refused", "tcp://admin:box-password@127.0.0.1:1", "127.0.0.1:1"},
		{"invalid address", "tcp://admin:box-password@127.0.0.1:port", "invalid port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := remoteRun(t, tc.host)
			wantFailure(t, run, FailStart, `runner "drill-box"`, tc.want)
			if strings.Contains(run.Summary+bundleText(t, &run, "transcript.jsonl"), "box-password") {
				t.Errorf("the run shows the password: %s", run.Summary)
			}
		})
	}
}
