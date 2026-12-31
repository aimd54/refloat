// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// credentials are what can stand before the host of a Docker address, and
// unclear those that hide where the host begins.
var (
	credentials = []string{"bob:hunter2@", "me@example.com:hunter2@", "bob:hun%zzter2@", "hunter2@", ""}
	unclear     = []string{"bob:hun/ter2@", "bo/b:hunter2@", "localhost:12/hunter2@", "localhost:12#hunter2@", "bob%3Ahunter2%40"}
)

func leaks(text string) bool {
	return strings.Contains(text, "hun") || strings.Contains(text, "ter2")
}

func TestRunnerAddressCredentialsAreNotUsed(t *testing.T) {
	var auth, host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, host = r.Header.Get("Authorization"), r.Host
		w.Header().Set("Api-Version", "1.47")
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	for _, c := range credentials {
		for _, fromEnv := range []bool{false, true} {
			auth, host = "none", ""
			given := "tcp://" + c + addr
			t.Setenv("DOCKER_HOST", given)
			if fromEnv {
				given = ""
			}
			r, err := NewDockerRunner(given)
			if err != nil {
				t.Errorf("%q, environment %v: %v", c, fromEnv, err)
				continue
			}
			if err := r.Ping(context.Background()); err != nil || auth != "" || host != addr {
				t.Errorf("%q, environment %v: ping = %v, host %q, authorization %q", c, fromEnv, err, host, auth)
			}
			if got := r.cli.DaemonHost(); got != "tcp://"+addr {
				t.Errorf("%q, environment %v: the client holds %q", c, fromEnv, got)
			}
			r.Close()
		}
	}
}

// TestUnclearRunnerAddressConnectsNowhere checks that no host is guessed.
func TestUnclearRunnerAddressConnectsNowhere(t *testing.T) {
	reached := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer srv.Close()
	for _, c := range append(unclear, "unix") {
		given := "tcp://" + c + strings.TrimPrefix(srv.URL, "http://")
		if c == "unix" {
			given = "unix://bob:hunter2@127.0.0.1"
		}
		for _, host := range []string{given, ""} {
			t.Setenv("DOCKER_HOST", given)
			if r, err := NewDockerRunner(host); !errors.Is(err, secret.ErrDockerHost) {
				t.Errorf("%s, given %q: runner %v, error %v", given, host, r, err)
			}
		}
		if _, err := NewDockerRunnerTLS(given, t.TempDir()); !errors.Is(err, secret.ErrDockerHost) {
			t.Errorf("%s with TLS: %v", given, err)
		}
	}
	if reached {
		t.Error("a server was contacted")
	}
}

// TestRunnerAddressErrorsHoldNoCredentials reads each place where the
// error of a runner that cannot be reached ends up.
func TestRunnerAddressErrorsHoldNoCredentials(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1") // the cleanup visits the local runner
	for _, c := range append(unclear, credentials...) {
		for _, addr := range []string{"tcp://" + c + "127.0.0.1:1", c + "127.0.0.1:1"} {
			e := newCheckEngine(t, addr)
			var log bytes.Buffer
			e.log = slog.New(slog.NewTextHandler(&log, nil))

			err := e.gcOrphans(context.Background())
			if err == nil || leaks(err.Error()) || leaks(log.String()) {
				t.Errorf("%s: cleanup error %v, log %s", addr, err, log.String())
			}
			if _, err := e.removeSandboxOf(context.Background(), store.Drill{ID: "d", Level: 4, Runner: "box"}); err == nil || leaks(err.Error()) {
				t.Errorf("%s: sandbox removal error %v", addr, err)
			}
			if res := checkHost(t, addr, checkTimeout); res.State != "failed" || res.Error == "" || leaks(res.Error) {
				t.Errorf("%s: check %+v", addr, res)
			}
		}
	}
}
