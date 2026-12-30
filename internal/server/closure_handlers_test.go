// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"archive/tar"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/aimd54/refloat/internal/closure"
)

// writeBundle writes a minimal evidence bundle (tar.zst) the way the
// drill recorder packs one.
func writeBundle(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDrillRunClosure(t *testing.T) {
	srv, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup",
		map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	svc, _, err := srv.st.EnsureServiceAuto("demo")
	if err != nil {
		t.Fatal(err)
	}
	d, err := srv.st.CreateDrill(svc.ID, 4, "0 5 1 * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	finishedRun := func(files map[string]string) string {
		run, err := srv.st.CreateDrillRun(d.ID)
		if err != nil {
			t.Fatal(err)
		}
		bundle := filepath.Join(t.TempDir(), run.ID+".tar.zst")
		writeBundle(t, bundle, files)
		if err := srv.st.FinishDrillRun(run.ID, "passed", "", nil, nil, bundle, "ok"); err != nil {
			t.Fatal(err)
		}
		return run.ID
	}

	withClosure := finishedRun(map[string]string{
		"transcript.jsonl": "{}\n",
		"closure.json":     `{"service":"demo","skew_ns":0,"findings":[{"kind":"secret-required","severity":"gap","subject":"db POSTGRES_PASSWORD","detail":"d","fix":"f"}]}`,
	})
	var report closure.Report
	getJSON(t, client, ts.URL+"/api/v1/drill-runs/"+withClosure+"/closure", &report)
	if report.Service != "demo" || len(report.Findings) != 1 || report.Findings[0].Kind != closure.KindSecretRequired {
		t.Errorf("closure = %+v", report)
	}

	// Runs from other levels (or older versions) have no closure report.
	without := finishedRun(map[string]string{"transcript.jsonl": "{}\n"})
	resp, err = client.Get(ts.URL + "/api/v1/drill-runs/" + without + "/closure")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("closure without report = %d; want 404", resp.StatusCode)
	}
}
