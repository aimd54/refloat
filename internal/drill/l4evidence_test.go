// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/store"
)

func TestPortSurveyReady(t *testing.T) {
	for _, c := range []struct {
		name      string
		survey    portSurvey
		published []int
		waited    time.Duration
		want      bool
	}{
		{"nothing answers", portSurvey{Closed: []int{80}}, nil, time.Hour, false},
		{"SSH while the web port is closed", portSurvey{SSH: []int{22}, Closed: []int{3000}}, []int{22}, time.Hour, false},
		{"SSH is all there is", portSurvey{SSH: []int{22}}, []int{22}, 0, true},
		{"HTTP on the published port", portSurvey{HTTP: 3000, Closed: []int{443}}, []int{3000}, 0, true},
		{"HTTP, only SSH published", portSurvey{HTTP: 3000, SSH: []int{22}, Closed: []int{443}}, []int{22}, 0, true},
		{"HTTP, nothing published", portSurvey{HTTP: 3000, Closed: []int{443}}, nil, 0, true},
		{"HTTP beside a closed published port", portSurvey{HTTP: 9090, Closed: []int{8080}}, []int{8080}, 0, false},
		{"the same after the grace period", portSurvey{HTTP: 9090, Closed: []int{8080}}, []int{8080}, portGrace, true},
		{"TCP, every port open", portSurvey{TCP: []int{1883}}, []int{1883}, 0, true},
		{"TCP beside a closed port", portSurvey{TCP: []int{1883}, Closed: []int{9001}}, nil, 0, false},
		{"TCP after the grace period", portSurvey{TCP: []int{1883}, Closed: []int{9001}}, nil, portGrace, true},
	} {
		if got := c.survey.ready(c.published, c.waited); got != c.want {
			t.Errorf("%s: ready = %v; want %v", c.name, got, c.want)
		}
	}
}

func TestWeakestEvidence(t *testing.T) {
	db := containerEvidence{Container: "db", Kind: evidenceTables, database: true}
	cache := containerEvidence{Container: "cache", Kind: evidencePort, Detail: "port 6379", database: true}
	web := containerEvidence{Container: "web", Kind: evidenceHTTP, Detail: "port 80"}
	broker := containerEvidence{Container: "broker", Kind: evidencePort, Detail: "port 1883"}
	worker := containerEvidence{Container: "worker", Kind: evidenceProcess}
	for _, c := range []struct {
		name   string
		checks []containerEvidence
		level  string
		note   string
	}{
		{"nothing", nil, "", ""},
		{"databases and workers do not hide the app", []containerEvidence{db, cache, web, worker}, evidenceHTTP, "HTTP answer only: web (port 80)"},
		{"the weakest app counts", []containerEvidence{web, broker}, evidencePort, "open port only: broker (port 1883)"},
		{"databases alone", []containerEvidence{db, worker}, evidenceTables, "database tables counted: db"},
		{"a worker alone", []containerEvidence{worker}, evidenceProcess, "running process only: worker"},
	} {
		if level, note := weakestEvidence(c.checks); level != c.level || note != c.note {
			t.Errorf("%s: %q, %q; want %q, %q", c.name, level, note, c.level, c.note)
		}
	}
}

func TestIsSSHGreeting(t *testing.T) {
	for text, want := range map[string]bool{
		"SSH-2.0-OpenSSH_10.0\r\n":   true,
		"Not allowed at this time\r": true,
		"220 mail ESMTP":             false,
		"":                           false,
	} {
		if got := isSSHGreeting(text); got != want {
			t.Errorf("isSSHGreeting(%q) = %v; want %v", text, got, want)
		}
	}
}

// TestSpecChecksStack: a spec whose checks cannot run is no evidence.
func TestSpecChecksStack(t *testing.T) {
	plan := &l4Plan{Containers: []l4Container{{Name: "web", Image: "nginx:1"}}}
	spec := &probe.Spec{}
	spec.Match.Images = []string{"nginx*"}
	if specChecksStack(plan, spec, true) {
		t.Error("a spec without checks counts as evidence")
	}
	spec.Checks = []probe.Check{{Name: "rows", SQL: &probe.SQLCheck{Engine: "postgres"}}}
	if specChecksStack(plan, spec, false) || !specChecksStack(plan, spec, true) {
		t.Error("an SQL check must count only with a postgres server")
	}
	spec.Checks = nil
	spec.Restore.Ready = &probe.ReadyCheck{HTTP: &probe.HTTPCheck{Path: "/alive"}}
	if !specChecksStack(plan, spec, false) {
		t.Error("the readiness check of the matched container must count")
	}
}

// TestBuildL4PlanSkipsUDPPorts: the drill's probes only speak TCP.
func TestBuildL4PlanSkipsUDPPorts(t *testing.T) {
	plan, err := buildL4Plan("rf-drill-l4-x", []store.Entity{l4Member(t, "dns", map[string]any{
		"name": "demo-dns-1", "image": "dns:1", "state": "running", "compose_service": "dns",
		"ports": []map[string]any{
			{"proto": "udp", "container_port": 53, "host_port": 53},
			{"proto": "tcp", "container_port": 3000, "host_port": 3000},
		},
	})}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct := plan.Containers[0]
	if len(ct.Ports) != 1 || ct.Ports[0] != 3000 || len(ct.Published) != 1 {
		t.Errorf("ports %v, published %v; want only 3000", ct.Ports, ct.Published)
	}
}
