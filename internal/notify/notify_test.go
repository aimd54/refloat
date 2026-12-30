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
