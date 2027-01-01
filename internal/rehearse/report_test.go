// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/store"
)

// writeBundle packs files into a .tar.zst shaped like a drill evidence
// bundle and returns its path.
func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "run.tar.zst")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFillFromRunReadsTheClosureReport(t *testing.T) {
	// The bundle holds what runL4 writes: the report as JSON
	// and as text, both from closure.Build.
	report := closure.Build(closure.Input{Service: "lab", Secrets: []closure.Secret{{Container: "db", Var: "POSTGRES_PASSWORD"}}})
	reportJSON, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	bundle := writeBundle(t, map[string]string{
		"transcript.jsonl": "{}\n",
		"closure.json":     string(reportJSON),
		"closure.txt":      report.Text(),
	})
	rto := int64(83_000)
	run := &store.DrillRun{Status: "passed", RTOms: &rto, Metrics: json.RawMessage(`{"boot_ms":41000}`), EvidencePath: bundle, Summary: "L4 passed in 1m23s"}

	res := newResult("lab")
	res.fillFromRun(run, false)
	if res.Verdict != "passed" || res.DrillMS != 83_000 || res.Evidence != "" {
		t.Errorf("result = %+v", res)
	}
	if !strings.Contains(string(res.Closure), `"secret-required"`) {
		t.Errorf("closure = %s", res.Closure)
	}
	if !strings.Contains(res.closureText, "Recovery closure report for lab") || !strings.Contains(res.closureText, "db needs POSTGRES_PASSWORD") {
		t.Errorf("closure text = %q", res.closureText)
	}

	res.fillFromRun(run, true)
	if res.Evidence != bundle {
		t.Errorf("with keep, evidence = %q; want %q", res.Evidence, bundle)
	}
}

// TestMissingSecretFileIsNotBackedUp: the folder of a secret file is in a
// snapshot, but the file is not.
func TestMissingSecretFileIsNotBackedUp(t *testing.T) {
	res := newResult("lab")
	res.Mounts = []MountCoverage{
		{Container: "db", Dest: "/run/secrets/pw", Source: "/srv/lab/pw.txt", Covered: true, Path: "/srv/lab/pw.txt"},
		{Container: "db", Dest: "/dumps", Source: "/srv/lab/dumps", Covered: true, Path: "/srv/lab/dumps"},
	}
	res.fillFromRun(&store.DrillRun{Status: "passed", Metrics: json.RawMessage(`{"secret_files_missing":["db /run/secrets/pw"]}`)}, false)
	for _, want := range []string{
		"Mounts (1 of 2 backed up)\n", "  NO BACKUP  db /run/secrets/pw (/srv/lab/pw.txt)\n", "  backed up  db /dumps <- /srv/lab/dumps\n",
	} {
		if got := res.text(); !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
}

func TestResultTextPassed(t *testing.T) {
	res := newResult("lab")
	res.Verdict, res.DrillMS, res.TotalMS = "passed", 83_000, 95_400
	res.Summary = "L4 passed in 1m23s; open port only: web (port 1883)"
	res.Metrics = json.RawMessage(`{"restore_ms":3200,"boot_ms":41000,"containers_started":2}`)
	res.Mounts = []MountCoverage{
		{Container: "db", Dest: "/var/lib/postgresql/data", Source: "/var/lib/docker/volumes/pg/_data"},
		{Container: "web", Dest: "/usr/share/nginx/html", Source: "/srv/lab/html", Covered: true, Path: "/srv/lab/html"},
	}
	res.closureText = "Recovery closure report for lab\n"
	got := res.text()
	for _, want := range []string{
		"Rehearsal of compose project lab: PASSED\n  L4 passed in 1m23s; open port only: web (port 1883)\n",
		"  drill          1m23s\n",
		"  volume restore 3.2s\n",
		"  stack boot     41s\n",
		"  total          1m35s\n",
		"Mounts (1 of 2 backed up)\n",
		"  NO BACKUP  db /var/lib/postgresql/data (/var/lib/docker/volumes/pg/_data)\n",
		"  backed up  web /usr/share/nginx/html <- /srv/lab/html\n",
		"\nRecovery closure report for lab\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("text is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "dump restore") {
		t.Errorf("text shows a dump restore that did not happen:\n%s", got)
	}
}

func TestResultTextFailedWithoutClosure(t *testing.T) {
	res := newResult("lab")
	res.Verdict, res.FailureClass, res.Summary = "failed", "snapshot_missing", "snapshot_missing: service lab has no confirmed backup mapping"
	got := res.text()
	for _, want := range []string{
		"Rehearsal of compose project lab: FAILED (snapshot_missing)\n",
		"  snapshot_missing: service lab has no confirmed backup mapping\n",
		"No closure report: the drill stopped before planning the restore.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("text is missing %q:\n%s", want, got)
		}
	}
}

func TestResultJSONShape(t *testing.T) {
	var buf bytes.Buffer
	if err := newResult("lab").write(&buf, true); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	for _, key := range []string{"project", "verdict", "failure_class", "summary", "drill_ms", "total_ms", "mounts", "outside", "outside_not_checked", "metrics", "closure"} {
		if _, ok := got[key]; !ok {
			t.Errorf("JSON lacks %q: %s", key, buf.String())
		}
	}
	if _, ok := got["mounts"].([]any); !ok {
		t.Errorf("mounts must be an array, got %s", buf.String())
	}
	if got["closure"] != nil {
		t.Errorf("closure must be null before a drill ran, got %v", got["closure"])
	}
}

func TestResultJSONRoundTrip(t *testing.T) {
	in := newResult("lab")
	in.Verdict, in.FailureClass, in.Summary = "failed", "probe_failure", "check home: status 502"
	in.DrillMS, in.TotalMS = 61_000, 70_500
	in.Mounts = []MountCoverage{{Container: "web", Dest: "/usr/share/nginx/html", Source: "/srv/lab/html", Covered: true, Path: "/srv/lab/html"}}
	in.Metrics = json.RawMessage(`{"closure_blockers":0,"closure_gaps":2}`)
	in.Closure = json.RawMessage(`{"service":"lab","skew_ns":0,"findings":[]}`)
	in.Evidence = "/tmp/refloat-rehearse-1/evidence/r1.tar.zst"

	var buf bytes.Buffer
	if err := in.write(&buf, true); err != nil {
		t.Fatal(err)
	}
	var out Result
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	if out.Project != in.Project || out.Verdict != in.Verdict || out.FailureClass != in.FailureClass ||
		out.Summary != in.Summary || out.DrillMS != in.DrillMS || out.TotalMS != in.TotalMS ||
		out.Evidence != in.Evidence || len(out.Mounts) != 1 || out.Mounts[0] != in.Mounts[0] {
		t.Errorf("round trip = %+v\nwant %+v", out, in)
	}
	var metrics map[string]int
	if err := json.Unmarshal(out.Metrics, &metrics); err != nil || metrics["closure_gaps"] != 2 {
		t.Errorf("metrics = %s (%v)", out.Metrics, err)
	}
	var report closure.Report
	if err := json.Unmarshal(out.Closure, &report); err != nil || report.Service != "lab" {
		t.Errorf("closure = %s (%v)", out.Closure, err)
	}
}

func TestMsString(t *testing.T) {
	for ms, want := range map[int64]string{0: "0s", 850: "850ms", 4_240: "4.2s", 511_400: "8m31s"} {
		if got := msString(ms); got != want {
			t.Errorf("msString(%d) = %q; want %q", ms, got, want)
		}
	}
}
