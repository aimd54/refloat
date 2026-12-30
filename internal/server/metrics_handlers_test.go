// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func getText(t *testing.T, c *http.Client, url string, header map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestMetricsEndpoint(t *testing.T) {
	srv, ts, client := newTestEnv(t)

	// Disabled by default: 404, and nothing leaks.
	if code, _ := getText(t, client, ts.URL+"/metrics", nil); code != http.StatusNotFound {
		t.Fatalf("disabled metrics = %d; want 404", code)
	}

	// Seed a service with a passed and a failed drill run.
	svc, _, err := srv.st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	d, err := srv.st.CreateDrill(svc.ID, 1, "0 3 * * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sf := range []struct{ status, failure string }{{"passed", ""}, {"failed", "repo_unreachable"}} {
		run, err := srv.st.CreateDrillRun(d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.st.FinishDrillRun(run.ID, sf.status, sf.failure, nil, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}

	if err := srv.st.PutSetting("metrics.enabled", true); err != nil {
		t.Fatal(err)
	}

	code, body := getText(t, client, ts.URL+"/metrics", nil)
	if code != http.StatusOK {
		t.Fatalf("enabled metrics = %d; want 200", code)
	}
	for _, want := range []string{
		"# TYPE refloat_build_info gauge",
		"refloat_build_info{",
		"refloat_services_total 1",
		`refloat_restore_confidence{service="app"}`,
		`refloat_rpo_breach{service="app"}`,
		"# TYPE refloat_drill_runs_total counter",
		`status="passed"`,
		`failure_kind="repo_unreachable"`,
		"refloat_lab_score",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q\n---\n%s", want, body)
		}
	}

	// With a token configured, an unauthenticated scrape is rejected.
	ct, err := srv.box.Encrypt([]byte("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.st.PutSecret(metricsTokenSecretKey, ct); err != nil {
		t.Fatal(err)
	}
	if code, _ := getText(t, client, ts.URL+"/metrics", nil); code != http.StatusUnauthorized {
		t.Errorf("token-gated scrape without header = %d; want 401", code)
	}
	if code, _ := getText(t, client, ts.URL+"/metrics", map[string]string{"Authorization": "Bearer wrong"}); code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d; want 401", code)
	}
	if code, _ := getText(t, client, ts.URL+"/metrics", map[string]string{"Authorization": "Bearer s3cret"}); code != http.StatusOK {
		t.Errorf("correct token = %d; want 200", code)
	}

	// The token-management endpoint is session-protected.
	noAuth := &http.Client{}
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/metrics/token", nil)
	resp, err := noAuth.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token endpoint without session = %d; want 401", resp.StatusCode)
	}
}
