// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type captured struct {
	Path  string
	Title string
	Prio  string
	Tags  string
	Auth  string
	Body  string
}

type sink struct {
	mu   sync.Mutex
	msgs []captured
}

func (s *sink) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.msgs = append(s.msgs, captured{
			Path:  r.URL.Path,
			Title: r.Header.Get("Title"),
			Prio:  r.Header.Get("Priority"),
			Tags:  r.Header.Get("Tags"),
			Auth:  r.Header.Get("Authorization"),
			Body:  string(body),
		})
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
}

func (s *sink) all() []captured {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]captured(nil), s.msgs...)
}

func fixture(t *testing.T) (*Service, *store.Store, *sink) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}

	sk := &sink{}
	ts := httptest.NewServer(sk.handler())
	t.Cleanup(ts.Close)

	if err := st.PutSetting("notify.ntfy", NtfyConfig{URL: ts.URL, Topic: "refloat-test"}); err != nil {
		t.Fatal(err)
	}
	ct, err := box.Encrypt([]byte("token-123"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecret(TokenSecretKey, ct); err != nil {
		t.Fatal(err)
	}

	g := graph.New(st)
	mapper := mapping.New(st, g, slog.New(slog.DiscardHandler))
	svc := New(st, box, mapper, score.New(st), nil, slog.New(slog.DiscardHandler))
	return svc, st, sk
}

func TestDrillFinishedFailureNotifies(t *testing.T) {
	n, st, sk := fixture(t)

	run := store.DrillRun{ID: "run12345678", Status: "failed", FailureKind: "probe_failure", Summary: "SQL check failed"}
	n.DrillFinished(run, store.Drill{Level: 3}, store.Service{Name: "photos"})

	msgs := sk.all()
	if len(msgs) != 1 {
		t.Fatalf("got %d messages; want 1", len(msgs))
	}
	m := msgs[0]
	if m.Path != "/refloat-test" || m.Title != "Drill failed: photos L3" || m.Prio != "high" {
		t.Errorf("message = %+v", m)
	}
	if m.Auth != "Bearer token-123" {
		t.Errorf("auth header = %q", m.Auth)
	}
	for _, want := range []string{"probe_failure", "SQL check failed", "run12345"} {
		if !containsStr(m.Body, want) {
			t.Errorf("body missing %q: %s", want, m.Body)
		}
	}

	logged, err := st.ListNotifications(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(logged) != 1 || logged[0].Kind != "drill_failed" || !logged[0].Delivered {
		t.Errorf("log = %+v", logged)
	}
}

func TestDrillFinishedPassIsSilent(t *testing.T) {
	n, st, sk := fixture(t)
	n.DrillFinished(store.DrillRun{ID: "r", Status: "passed"}, store.Drill{Level: 1}, store.Service{Name: "photos"})
	if len(sk.all()) != 0 {
		t.Error("a passed drill must not notify")
	}
	if logged, _ := st.ListNotifications(10); len(logged) != 0 {
		t.Error("a passed drill must not be logged")
	}
}

func TestUnconfiguredIsNoop(t *testing.T) {
	n, st, _ := fixture(t)
	if err := st.PutSetting("notify.ntfy", NtfyConfig{}); err != nil {
		t.Fatal(err)
	}
	n.DrillFinished(store.DrillRun{Status: "failed", FailureKind: "internal_error"}, store.Drill{}, store.Service{Name: "x"})
	if logged, _ := st.ListNotifications(10); len(logged) != 0 {
		t.Errorf("unconfigured ntfy should drop silently, logged %+v", logged)
	}
}

// breachFixture maps a service to a repo with no covering snapshot →
// Mapped=true, Breach=true.
func breachFixture(t *testing.T, st *store.Store) {
	t.Helper()
	svc, _, err := st.EnsureServiceAuto("photos")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateBackupRepo("restic", "/backups/repo1", nil)
	if err != nil {
		t.Fatal(err)
	}
	subj := mapping.Subject{RepoID: repo.ID, Path: "/srv/photos"}.String()
	if err := st.CreateAssertedMapping(svc.ID, "backup_path", subj, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestRPOBreachAggregatesAndSuppressesRepeats(t *testing.T) {
	n, st, sk := fixture(t)
	breachFixture(t, st)
	now := time.Now()

	n.CheckRPOBreaches(context.Background(), now)
	msgs := sk.all()
	if len(msgs) != 1 {
		t.Fatalf("got %d messages; want 1", len(msgs))
	}
	if !containsStr(msgs[0].Title, "RPO breach: 1 service") || !containsStr(msgs[0].Body, "photos") {
		t.Errorf("message = %+v", msgs[0])
	}

	// Unchanged breach list the next day: silence.
	n.CheckRPOBreaches(context.Background(), now.Add(24*time.Hour))
	if len(sk.all()) != 1 {
		t.Error("unchanged breach list must not be re-sent")
	}
}

func TestRPOBreachNoneIsSilent(t *testing.T) {
	n, st, sk := fixture(t)
	if _, _, err := st.EnsureServiceAuto("unmapped-svc"); err != nil {
		t.Fatal(err)
	}
	n.CheckRPOBreaches(context.Background(), time.Now())
	if len(sk.all()) != 0 {
		t.Error("no breaches must mean no message")
	}
}

func TestWeeklyDigest(t *testing.T) {
	n, st, sk := fixture(t)
	breachFixture(t, st)

	// One passed L2 drill with a measured RTO.
	svcs, err := st.ListServices()
	if err != nil || len(svcs) != 1 {
		t.Fatalf("services: %v %v", svcs, err)
	}
	d, err := st.CreateDrill(svcs[0].ID, 2, "0 3 * * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	rto := int64(11*60000 + 42000) // 11m42s
	if err := st.FinishDrillRun(run.ID, "passed", "", &rto, nil, "", "ok"); err != nil {
		t.Fatal(err)
	}

	n.SendWeeklyDigest(context.Background(), time.Now())
	msgs := sk.all()
	if len(msgs) != 1 {
		t.Fatalf("got %d messages; want 1", len(msgs))
	}
	body := msgs[0].Body
	for _, want := range []string{
		"1 services documented, 1 verified",
		"This week: 1 drills, 1 passed, 0 failed",
		"RPO breaches: 1",
		"photos restores in 11m42s (L2)",
	} {
		if !containsStr(body, want) {
			t.Errorf("digest missing %q:\n%s", want, body)
		}
	}
	var msg Message
	logged, _ := st.ListNotifications(1)
	if len(logged) != 1 || json.Unmarshal(logged[0].Payload, &msg) != nil || msg.Title != "Refloat weekly digest" {
		t.Errorf("digest log = %+v", logged)
	}
}

func containsStr(haystack, needle string) bool { return strings.Contains(haystack, needle) }

func TestDeliveryErrorsHoldNoCredentials(t *testing.T) {
	for addr, want := range map[string]string{
		"https://bob:hun/ter2@ntfy.internal":   "ntfy server URL is not valid",
		"https://bob:hun%zzter2@ntfy.internal": "ntfy server URL is not valid",
		"https://bob:12/hunter2@ntfy.internal": "ntfy server URL is not valid",
		"http://bob:hunter2@127.0.0.1:1":       "cannot be reached: dial tcp 127.0.0.1:1",
		"http://hunter2@127.0.0.1:1":           "cannot be reached: dial tcp 127.0.0.1:1",
	} {
		n, st, _ := fixture(t)
		if err := st.PutSetting("notify.ntfy", NtfyConfig{URL: addr, Topic: "t"}); err != nil {
			t.Fatal(err)
		}
		err := n.SendTest(context.Background())
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hun") {
			t.Errorf("%s: error %v", addr, err)
		}
		logged, _ := st.ListNotifications(1)
		if len(logged) != 1 || logged[0].Error != err.Error() {
			t.Errorf("%s: logged %+v", addr, logged)
		}
	}
}

func TestLoggedErrorsAreMaskedWhenRead(t *testing.T) {
	_, st, _ := fixture(t)
	if err := st.LogNotification("test", json.RawMessage("{}"), false, `Post "https://bob:***@ss/word@ntfy.internal/t": EOF`); err != nil {
		t.Fatal(err)
	}
	logged, err := st.ListNotifications(1)
	if err != nil || len(logged) != 1 || logged[0].Error != `Post "https://bob:[REDACTED]@ntfy.internal/t": EOF` {
		t.Errorf("logged %+v, %v", logged, err)
	}
}

// TestRedirects checks that the token stays with the configured server and
// that a message is not reported as sent when it is lost.
func TestRedirects(t *testing.T) {
	other := &sink{}
	otherServer := httptest.NewServer(other.handler())
	defer otherServer.Close()
	for _, c := range []struct {
		name, location string
		status         int
		delivered      bool
	}{
		{"another server", strings.Replace(otherServer.URL, "//", "//bob:hunter2@", 1) + "/t", 307, false},
		{"another server, permanently", otherServer.URL + "/t", 308, false},
		{"another server, as GET", otherServer.URL + "/t", 302, false},
		{"unreadable", "http://bob:hun/ter2@h/", 307, false},
		{"same server, as GET", "/moved", 302, false},
		{"same server", "/moved", 307, true},
		{"loop", "", 307, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, st, _ := fixture(t)
			var moved []string
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/moved" {
					moved = append(moved, r.Method+" "+r.Header.Get("Authorization"))
					return
				}
				location := c.location
				if location == "" {
					location = r.URL.Path
				}
				w.Header().Set("Location", location)
				w.WriteHeader(c.status)
			}))
			defer first.Close()
			if err := st.PutSetting("notify.ntfy", NtfyConfig{URL: first.URL, Topic: "t"}); err != nil {
				t.Fatal(err)
			}
			err := n.SendTest(context.Background())
			if c.delivered {
				if err != nil || len(moved) != 1 || moved[0] != "POST Bearer token-123" {
					t.Errorf("error %v, received %q", err, moved)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "redirects to another address") || strings.Contains(err.Error(), "hun") || strings.Contains(err.Error(), "127.0.0.1") {
				t.Errorf("error = %v", err)
			}
			if got := other.all(); len(got) != 0 || len(moved) != 0 {
				t.Errorf("the other address received %+v %q", got, moved)
			}
		})
	}
}

func TestServerOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://NTFY.internal/base":       "https://ntfy.internal:443",
		"http://bob:pw@ntfy.internal:8080": "http://ntfy.internal:8080",
		"http://[::1]":                     "http://[::1]:80",
		"https://bob:12/pw@ntfy.internal":  "",
		"ntfy.internal":                    "",
		"":                                 "",
	} {
		if got := ServerOrigin(in); got != want {
			t.Errorf("ServerOrigin(%q) = %q; want %q", in, got, want)
		}
	}
}
