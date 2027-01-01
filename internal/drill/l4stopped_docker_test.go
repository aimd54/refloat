// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"strings"
	"testing"
)

// TestL4StoppedServerMustStayUp: a stack that was stopped as Refloat
// observed it holds servers, and a server that exits has not come back,
// whatever its exit code.
func TestL4StoppedServerMustStayUp(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	published := l4Shell(`echo 'nothing to serve'; exit 0`)
	published["ports"] = []map[string]any{{"proto": "tcp", "container_port": 80, "random": true}}
	restarted := l4Shell(`echo 'nothing to serve'; exit 0`, 80)
	restarted["restart_policy"] = "unless-stopped"
	for name, web := range map[string]map[string]any{"published port": published, "restart policy": restarted} {
		t.Run(name, func(t *testing.T) {
			web["state"] = "exited"
			run := newL4ShellHarness(t, map[string]map[string]any{"web": web}).runDrill(t, 4)
			if run.Status != "failed" || run.FailureKind != FailStart || !strings.Contains(run.Summary, "exited with code 0") {
				t.Errorf("L4 = %s/%s: %s; want failed/%s with the exit code", run.Status, run.FailureKind, run.Summary, FailStart)
			}
		})
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}
