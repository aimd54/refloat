// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockertest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

const testRef = "nginx@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10"

// fakeDaemon answers the nth pull with the nth reply, and any later pull
// with the last one. pulls counts the requests.
func fakeDaemon(t *testing.T, replies ...http.HandlerFunc) (cli *client.Client, pulls *int) {
	t.Helper()
	pulls = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/images/create") {
			w.Header().Set("Api-Version", "1.52")
			return
		}
		*pulls++
		replies[min(*pulls, len(replies))-1](w, r)
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://" + srv.Listener.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli, pulls
}

// refused fails the request, as a daemon does when it cannot sign in to
// the registry.
func refused(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprint(w, `{"message":"failed to fetch anonymous token: connection reset by peer"}`)
}

// interrupted accepts the request, then reports a failed download.
func interrupted(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprintln(w, `{"errorDetail":{"message":"unexpected EOF"},"error":"unexpected EOF"}`)
}

func pulled(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprintln(w, `{"status":"Status: Image is up to date"}`)
}

func TestPullTriesAgain(t *testing.T) {
	cli, pulls := fakeDaemon(t, refused, interrupted, pulled)
	if err := pull(context.Background(), cli, testRef, time.Millisecond); err != nil {
		t.Errorf("pull: %v; want the third attempt to succeed", err)
	}
	if *pulls != 3 {
		t.Errorf("pulls = %d; want 3", *pulls)
	}
}

func TestPullReportsTheLastError(t *testing.T) {
	cli, pulls := fakeDaemon(t, refused)
	err := pull(context.Background(), cli, testRef, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "connection reset by peer") {
		t.Errorf("pull: %v; want the daemon's error", err)
	}
	if *pulls != pullAttempts {
		t.Errorf("pulls = %d; want %d", *pulls, pullAttempts)
	}
}

func TestPullStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cli, pulls := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		refused(w, r)
		time.AfterFunc(50*time.Millisecond, cancel)
	})
	start := time.Now()
	if err := pull(ctx, cli, testRef, time.Minute); err == nil {
		t.Error("pull succeeded; want an error")
	}
	if *pulls != 1 || time.Since(start) > 10*time.Second {
		t.Errorf("pulls = %d in %s; want 1, without the full wait", *pulls, time.Since(start))
	}
}
