// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"strings"
	"testing"
)

func TestEncoderGroupsAndOrders(t *testing.T) {
	e := New()
	// Interleave two families deliberately; the encoder must still group
	// each family's samples contiguously under one HELP/TYPE header.
	e.Gauge("refloat_restore_confidence", "score", 80, Label{"service", "immich"})
	e.Gauge("refloat_services_total", "count", 2)
	e.Gauge("refloat_restore_confidence", "score", 55, Label{"service", "paperless"})

	got := e.String()
	want := strings.Join([]string{
		"# HELP refloat_restore_confidence score",
		"# TYPE refloat_restore_confidence gauge",
		`refloat_restore_confidence{service="immich"} 80`,
		`refloat_restore_confidence{service="paperless"} 55`,
		"# HELP refloat_services_total count",
		"# TYPE refloat_services_total gauge",
		"refloat_services_total 2",
		"",
	}, "\n")
	if got != want {
		t.Errorf("exposition mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestEncoderEscaping(t *testing.T) {
	e := New()
	e.Counter("refloat_drill_runs_total", "runs by status", 3,
		Label{"status", "failed"}, Label{"failure_kind", `weird"\value`})
	got := e.String()
	if !strings.Contains(got, `failure_kind="weird\"\\value"`) {
		t.Errorf("label not escaped: %q", got)
	}
	if !strings.Contains(got, "# TYPE refloat_drill_runs_total counter") {
		t.Errorf("counter type missing: %q", got)
	}
	// Labels are emitted in sorted order regardless of add order.
	if !strings.Contains(got, `refloat_drill_runs_total{failure_kind=`) {
		t.Errorf("labels not sorted: %q", got)
	}
}

func TestEncoderFloatFormatting(t *testing.T) {
	e := New()
	e.Gauge("g", "", 0)
	e.Gauge("g", "", 87)
	e.Gauge("g", "", 0.5)
	got := e.String()
	for _, want := range []string{"g 0\n", "g 87\n", "g 0.5\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}
