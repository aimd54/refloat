// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// ntfyImage is pinned by digest (v2.11.0), the same rule as drill images:
// tests never pull a floating tag.
const ntfyImage = "binwiederhier/ntfy@sha256:4a7d0f0adc6d5d9fc36e64ab55ef676e76e124a2bdd50ce115b6d9c1c7430294"

// TestNtfyIntegration exercises the real ntfy server contract end to
// end: publish via the Service, then read the message back through
// ntfy's poll API. The container is rf-test- prefixed, bound to
// loopback only, and always removed.
func TestNtfyIntegration(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skipf("docker daemon unreachable: %v", err)
	}

	name := fmt.Sprintf("rf-test-ntfy-%d", time.Now().UnixNano())
	out, err := exec.Command("docker", "run", "-d", "--name", name,
		"--label", "app.refloat.io/test=true",
		"-p", "127.0.0.1:0:80",
		ntfyImage, "serve", "--base-url", "http://127.0.0.1").CombinedOutput()
	if err != nil {
		t.Fatalf("start ntfy: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "rm", "-f", name).CombinedOutput(); err != nil {
			t.Errorf("cleanup %s: %v\n%s", name, err, out)
		}
	})

	portOut, err := exec.Command("docker", "port", name, "80/tcp").Output()
	if err != nil {
		t.Fatalf("resolve port: %v", err)
	}
	hostPort := strings.TrimSpace(strings.Split(string(portOut), "\n")[0])
	baseURL := "http://" + hostPort

	// Wait for ntfy to accept requests.
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get(baseURL + "/v1/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("ntfy not healthy in time: %v", err)
		}
		time.Sleep(300 * time.Millisecond)
	}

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
	if err := st.PutSetting("notify.ntfy", NtfyConfig{URL: baseURL, Topic: "refloat-it"}); err != nil {
		t.Fatal(err)
	}

	g := graph.New(st)
	svc := New(st, box, mapping.New(st, g, slog.New(slog.DiscardHandler)), score.New(st), nil, slog.New(slog.DiscardHandler))

	svc.DrillFinished(
		store.DrillRun{ID: "run-integration", Status: "failed", FailureKind: "repo_unreachable", Summary: "integration check"},
		store.Drill{Level: 1},
		store.Service{Name: "demo-svc"},
	)

	logged, err := st.ListNotifications(1)
	if err != nil || len(logged) != 1 {
		t.Fatalf("notification log: %v %+v", err, logged)
	}
	if !logged[0].Delivered {
		t.Fatalf("delivery failed: %s", logged[0].Error)
	}

	// Read it back through ntfy's cached-message poll API.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/refloat-it/json?poll=1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var found bool
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var msg struct {
			Title    string   `json:"title"`
			Message  string   `json:"message"`
			Priority int      `json:"priority"`
			Tags     []string `json:"tags"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		if msg.Title == "Drill failed: demo-svc L1" {
			found = true
			if !strings.Contains(msg.Message, "repo_unreachable") {
				t.Errorf("message body = %q", msg.Message)
			}
			if msg.Priority != 4 { // ntfy "high"
				t.Errorf("priority = %d; want 4 (high)", msg.Priority)
			}
		}
	}
	if !found {
		t.Errorf("published message not found via poll API:\n%s", raw)
	}
}
