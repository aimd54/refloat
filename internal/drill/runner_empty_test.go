// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRunnerWithoutAddress checks that a named runner never stands for the
// local engine.
func TestRunnerWithoutAddress(t *testing.T) {
	reached := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.Header().Set("Api-Version", "1.47")
	}))
	defer srv.Close()
	t.Setenv("DOCKER_HOST", tcpHost(srv.URL))
	e := newCheckEngine(t, "")
	const want = `drill runner "box" has no address`
	if _, err := e.drillDockerFor("box"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a drill gets the error %v", err)
	}
	if res, err := e.CheckRunner(context.Background(), "box"); err != nil || res.Reason != ReasonAddress || !strings.Contains(res.Error, "has no address") {
		t.Errorf("check = %+v, %v", res, err)
	}
	if reached {
		t.Error("the local engine was contacted")
	}
	r, err := e.drillDockerFor(LocalRunner)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Ping(context.Background()); err != nil || !reached {
		t.Errorf("the default runner: %v, contacted %v", err, reached)
	}
}
