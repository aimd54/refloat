// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// newCheckEngine returns an engine with one runner, "box", at host.
func newCheckEngine(t *testing.T, host string) *Engine {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.PutSetting("drill.runners", map[string]any{
		"profiles": []map[string]string{{"name": "box", "docker_host": host}},
	}); err != nil {
		t.Fatal(err)
	}
	return NewEngine(st, graph.New(st), nil, nopBus{}, t.TempDir(), slog.New(slog.DiscardHandler))
}

func checkHost(t *testing.T, host string, timeout time.Duration) RunnerCheck {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := newCheckEngine(t, host).CheckRunner(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if res.CheckedAt == "" {
		t.Error("no time of the check")
	}
	return res
}

// fakeEngine answers like a Docker engine that holds nothing, behind a
// proxy that refuses the "METHOD path" lines matching refuse.
type fakeEngine struct {
	refuse  *regexp.Regexp
	version string
	mu      sync.Mutex
	calls   []string
}

func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	if f.refuse != nil && f.refuse.MatchString(call) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<html><body>Request forbidden by administrative rules.</body></html>")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/_ping"):
		w.Header().Set("Api-Version", "1.47")
	case strings.HasSuffix(r.URL.Path, "/version"):
		_ = json.NewEncoder(w).Encode(map[string]string{"Version": f.version, "Os": "linux", "Arch": "arm64", "ApiVersion": "1.47"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"no such object"}`)
	}
}

func tcpHost(url string) string {
	_, addr, _ := strings.Cut(url, "://")
	return "tcp://" + addr
}

func TestCheckRunnerPermissions(t *testing.T) {
	cases := []struct {
		name, refuse, state string
		refused             []string
	}{
		{"everything allowed", "", "ok", nil},
		{"no version", `/version$`, "ok", nil},
		{"read-only", `^POST|/exec/|/archive$|/logs$`, "failed", []string{"EXEC", "POST", "ALLOW_ARCHIVE", "ALLOW_LOGS"}},
		{"no archive", `/archive$`, "failed", []string{"ALLOW_ARCHIVE"}},
		{"no exec", `/exec/`, "failed", []string{"EXEC"}},
		{"no logs", `/logs$`, "limited", []string{"ALLOW_LOGS"}},
		{"no containers", `/containers/`, "failed", []string{"CONTAINERS"}},
		{"no images, networks, volumes", `/(images|networks|volumes)/`, "failed", []string{"IMAGES", "NETWORKS", "VOLUMES"}},
		{"nothing allowed", `.`, "failed", []string{"PING"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeEngine{version: "28.3.2"}
			if c.refuse != "" {
				fake.refuse = regexp.MustCompile(c.refuse)
			}
			srv := httptest.NewServer(fake)
			defer srv.Close()
			res := checkHost(t, tcpHost(srv.URL), 5*time.Second)
			if res.State != c.state || !slices.Equal(res.Refused, c.refused) {
				t.Errorf("got %+v; want %s, refused %v", res, c.state, c.refused)
			}
			for _, setting := range c.refused {
				if !strings.Contains(res.Error, setting+"=1") {
					t.Errorf("%q does not name %s", res.Error, setting)
				}
			}
			if warns := strings.Contains(res.Error, "leave it as it is"); warns != slices.Contains(c.refused, "POST") {
				t.Errorf("%q: warning about the read-only proxy = %v", res.Error, warns)
			}
			wantEngine := c.name != "no version" && c.name != "nothing allowed"
			if wantEngine && (res.Engine == nil || *res.Engine != RunnerEngine{Version: "28.3.2", OS: "linux", Arch: "arm64"}) {
				t.Errorf("engine = %+v", res.Engine)
			}
			if !wantEngine && res.Engine != nil {
				t.Errorf("engine = %+v; want none", res.Engine)
			}
			harmless := regexp.MustCompile(`^(GET|HEAD) |^POST /v[\d.]+/containers/rf-drill-check-[a-z0-9]+/wait$`)
			for _, call := range fake.calls {
				if !harmless.MatchString(call) {
					t.Errorf("the check sent %s", call)
				}
			}
		})
	}
}

// rawServer accepts connections and hands each one to serve.
func rawServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return "tcp://" + l.Addr().String()
}

func TestCheckRunnerFailures(t *testing.T) {
	const marker = "remote-marker-text"
	status := func(code int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, marker)
		}))
		t.Cleanup(srv.Close)
		return tcpHost(srv.URL)
	}
	tlsServer := httptest.NewTLSServer(&fakeEngine{})
	defer tlsServer.Close()
	silent := make(chan struct{})
	defer close(silent)

	cases := []struct{ name, host, reason string }{
		{"closed port", "tcp://127.0.0.1:1", ReasonUnreachable},
		{"credentials in the address", "tcp://user:hunter2-secret@127.0.0.1:1", ReasonUnreachable},
		{"unknown host", "tcp://drill-box.invalid:2375", ReasonUnreachable},
		{"missing socket", "unix:///nonexistent/docker.sock", ReasonUnreachable},
		{"no answer", rawServer(t, func(c net.Conn) { <-silent; _ = c.Close() }), ReasonTimeout},
		{"connection closed", rawServer(t, func(c net.Conn) { _, _ = c.Read(make([]byte, 4096)); _ = c.Close() }), ReasonClosed},
		{"TLS port", tcpHost(tlsServer.URL), ReasonTLS},
		{"TLS alert", rawServer(t, func(c net.Conn) {
			_, _ = c.Read(make([]byte, 4096))
			_, _ = c.Write([]byte("\x15\x03\x01\x00\x02\x02\x46"))
			c.Close()
		}), ReasonTLS},
		{"SSH server", rawServer(t, func(c net.Conn) {
			_, _ = fmt.Fprintf(c, "SSH-2.0-%s\r\n", marker)
			time.Sleep(time.Second)
			_ = c.Close()
		}), ReasonSSH},
		{"ssh address", "ssh://admin@localhost", ReasonSSH},
		{"not an address", "drill-box", ReasonAddress},
		{"web server", status(http.StatusOK), ReasonNotDocker},
		{"web server without the page", status(http.StatusNotFound), ReasonNotDocker},
		{"login page", status(http.StatusUnauthorized), ReasonNotDocker},
		{"engine stopped", status(http.StatusServiceUnavailable), ReasonEngineDown},
		{"gateway without engine", status(http.StatusBadGateway), ReasonEngineDown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := checkHost(t, c.host, 2*time.Second)
			if res.State != "failed" || res.Reason != c.reason || res.Error == "" || res.Engine != nil {
				t.Errorf("got %+v; want reason %s", res, c.reason)
			}
			raw, _ := json.Marshal(res)
			for _, leak := range []string{marker, "hunter2", "127.0.0.1"} {
				if strings.Contains(string(raw), leak) {
					t.Errorf("the answer repeats %q: %s", leak, raw)
				}
			}
		})
	}
}

func TestCheckRunnerDropsOddVersion(t *testing.T) {
	srv := httptest.NewServer(&fakeEngine{version: "<b>28</b> anything"})
	defer srv.Close()
	res := checkHost(t, tcpHost(srv.URL), 5*time.Second)
	if res.State != "ok" || res.Engine == nil || res.Engine.Version != "" || res.Engine.Arch != "arm64" {
		t.Errorf("got %+v, engine %+v", res, res.Engine)
	}
}

func TestCheckRunnerUnknown(t *testing.T) {
	if _, err := newCheckEngine(t, "tcp://127.0.0.1:1").CheckRunner(context.Background(), "ghost"); !errors.Is(err, ErrUnknownRunner) {
		t.Errorf("err = %v", err)
	}
}

// TestCheckRunnerDefaultEngine checks that nobody is told to open the
// proxy Refloat observes with.
func TestCheckRunnerDefaultEngine(t *testing.T) {
	srv := httptest.NewServer(&fakeEngine{version: "28.3.2", refuse: regexp.MustCompile(`^POST`)})
	defer srv.Close()
	t.Setenv("DOCKER_HOST", tcpHost(srv.URL))
	res, err := newCheckEngine(t, "").CheckRunner(context.Background(), LocalRunner)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonRefused || !strings.Contains(res.Error, "Leave that proxy read-only") || strings.Contains(res.Error, "POST=1") {
		t.Errorf("got %+v", res)
	}
}

// TestCheckRunnerRealProxy runs the check through the proxy image of
// the reference deployment.
func TestCheckRunnerRealProxy(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	compose, err := os.ReadFile("../../deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	image := regexp.MustCompile(`\S*linuxserver/socket-proxy:\S+`).FindString(string(compose))
	if image == "" {
		t.Fatal("deploy/compose.yaml names no socket proxy")
	}
	cli := func(args ...string) string {
		t.Helper()
		var stderr strings.Builder
		cmd := exec.Command("docker", args...)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	read := []string{"CONTAINERS=1", "IMAGES=1", "NETWORKS=1", "VOLUMES=1", "INFO=1", "VERSION=1", "PING=1"}
	cases := []struct {
		name, state string
		env         []string
		refused     []string
	}{
		{"observation", "failed", []string{"EVENTS=1", "POST=0"}, []string{"EXEC", "POST", "ALLOW_ARCHIVE", "ALLOW_LOGS"}},
		{"drill", "ok", []string{"POST=1", "EXEC=1", "ALLOW_ARCHIVE=1", "ALLOW_LOGS=1"}, nil},
		{"without archive", "failed", []string{"POST=1", "EXEC=1", "ALLOW_LOGS=1"}, []string{"ALLOW_ARCHIVE"}},
		{"without logs", "limited", []string{"POST=1", "EXEC=1", "ALLOW_ARCHIVE=1"}, []string{"ALLOW_LOGS"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := []string{"run", "-d", "--read-only", "--tmpfs", "/run", "-p", "127.0.0.1::2375", "-v", "/var/run/docker.sock:/var/run/docker.sock:ro"}
			for _, e := range append(slices.Clone(read), c.env...) {
				args = append(args, "-e", e)
			}
			id := cli(append(args, image)...)
			defer cli("rm", "-f", "-v", id)
			host := "tcp://" + cli("port", id, "2375/tcp")

			var res RunnerCheck
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
				res = checkHost(t, host, 10*time.Second)
				starting := res.Reason == ReasonUnreachable || res.Reason == ReasonClosed
				if !starting || time.Now().After(deadline) {
					break
				}
			}
			if res.State != c.state || !slices.Equal(res.Refused, c.refused) {
				t.Errorf("got %+v; want %s, refused %v", res, c.state, c.refused)
			}
			want := cli("version", "--format", "{{.Server.Version}} {{.Server.Arch}}")
			if res.Engine == nil || res.Engine.Version+" "+res.Engine.Arch != want {
				t.Errorf("engine = %+v; want %s", res.Engine, want)
			}
		})
	}
}
