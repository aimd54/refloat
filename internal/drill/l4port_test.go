// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"

	"github.com/aimd54/refloat/internal/backup"
)

func TestPostmasterPort(t *testing.T) {
	const head = "1\n/var/lib/postgresql/data\n1700000000\n"
	for _, c := range []struct {
		name, pidFile string
		want          int
	}{
		{"default port", head + "5432\n/var/run/postgresql\n*\n", 5432},
		{"moved port", head + "5433\n/var/run/postgresql\n*\n", 5433},
		{"no file", "", 0},
		{"file cut before the port", head, 0},
		{"not a port", head + "x\n", 0},
		{"out of range", head + "70000\n", 0},
	} {
		if got := postmasterPort(c.pidFile); got != c.want {
			t.Errorf("%s: postmasterPort() = %d; want %d", c.name, got, c.want)
		}
	}
}

// fakeDaemon serves the part of the Docker API that Exec and
// ContainerState use, for one running container. run answers each command.
func fakeDaemon(t *testing.T, run func(cmd, env []string, stdin string) (string, int)) *DockerRunner {
	t.Helper()
	type execution struct {
		Cmd, Env    []string
		AttachStdin bool
		code        int
	}
	var mu sync.Mutex // guards execs and the exit codes
	var execs []*execution
	byID := func(r *http.Request) *execution {
		mu.Lock()
		defer mu.Unlock()
		n, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || n >= len(execs) {
			t.Errorf("unknown exec %q", r.PathValue("id"))
			return &execution{}
		}
		return execs[n]
	}
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/_ping", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Api-Version", "1.47") })
	mux.HandleFunc("GET /{version}/containers/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"State": map[string]any{"Status": "running"}})
	})
	mux.HandleFunc("POST /{version}/containers/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
		ex := &execution{}
		if err := json.NewDecoder(r.Body).Decode(ex); err != nil {
			t.Error(err)
		}
		mu.Lock()
		id := len(execs)
		execs = append(execs, ex)
		mu.Unlock()
		reply(w, http.StatusCreated, map[string]string{"Id": strconv.Itoa(id)})
	})
	mux.HandleFunc("POST /{version}/exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		ex := byID(r)
		_, _ = io.Copy(io.Discard, r.Body)
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprint(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		var stdin []byte
		if ex.AttachStdin {
			stdin, _ = io.ReadAll(rw)
		}
		out, code := run(ex.Cmd, ex.Env, string(stdin))
		mu.Lock()
		ex.code = code
		mu.Unlock()
		if out != "" {
			_, _ = conn.Write(dockerFrame(byte(stdcopy.Stdout), out))
		}
	})
	mux.HandleFunc("GET /{version}/exec/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		ex := byID(r)
		mu.Lock()
		code := ex.code
		mu.Unlock()
		reply(w, http.StatusOK, map[string]any{"ExitCode": code})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	docker, err := NewDockerRunner("tcp://" + srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker.Close() })
	return docker
}

// movedPostgres fakes a container whose server listens on port 5433 only.
func movedPostgres(t *testing.T) *DockerRunner {
	return fakeDaemon(t, func(cmd, env []string, stdin string) (string, int) {
		line := strings.Join(cmd, " ")
		switch {
		case strings.Contains(line, "postmaster.pid"):
			return "1\n/var/lib/postgresql/data\n1700000000\n5433\n/var/run/postgresql\n*\n  1  4\nready   \n", 0
		case line == "cat /proc/1/comm":
			return "postgres\n", 0
		case cmd[0] == "nc":
			if cmd[len(cmd)-1] == "5433" {
				return "", 0
			}
			return "", 1
		case strings.HasPrefix(line, "sh -c command -v"):
			return "/usr/local/bin/pg_amcheck\n", 0
		case !slices.Contains(env, "PGPORT=5433"):
			return `connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed`, 2
		case strings.Contains(line, "pg_roles"):
			return "role:demo\nnames-clients\n", 0
		case strings.Contains(line, "pg_database"):
			return "demo\n", 0
		case strings.Contains(line, "information_schema"):
			return "3\n", 0
		case line == "psql -q -U demo -d demo" && stdin != "SELECT 1;":
			return "stdin: " + stdin, 3
		}
		return "", 0
	})
}

type stubDumpTool struct{ backup.Tool }

func (stubDumpTool) DumpStream(context.Context, backup.Repo, string, string) (io.ReadCloser, func() error, error) {
	return io.NopCloser(strings.NewReader("SELECT 1;")), func() error { return nil }, nil
}

// TestDrillFollowsPostgresPort: every step that talks to a stack's postgres
// server uses the port the server listens on.
func TestDrillFollowsPostgresPort(t *testing.T) {
	ct := l4Container{Name: "db", Image: "postgres:16-alpine", Env: []string{"POSTGRES_USER=demo"},
		Entrypoint: []string{"docker-entrypoint.sh"}, Cmd: []string{"postgres", "-p", "5433"}, Ports: []int{5432}}
	e := &Engine{}
	for _, c := range []struct {
		name string
		run  func(ctx context.Context, docker *DockerRunner, rc *runContext) error
	}{
		{"stack readiness", func(ctx context.Context, docker *DockerRunner, _ *runContext) error {
			return e.waitL4Ready(ctx, docker, "util", ct, "db", nil)
		}},
		{"server readiness", func(ctx context.Context, docker *DockerRunner, _ *runContext) error {
			return waitPostgresReady(ctx, docker, "db", "demo", "demo", time.Second)
		}},
		{"dump restore", func(ctx context.Context, docker *DockerRunner, rc *runContext) error {
			dump := &dumpCandidate{tool: stubDumpTool{}, path: "/dumps/all.sql", format: "sql"}
			return e.applyDump(ctx, docker, "db", ct, dump, &backup.Repo{}, rc)
		}},
		{"consistency check", func(ctx context.Context, docker *DockerRunner, rc *runContext) error {
			if err := e.checkPostgresConsistency(ctx, docker, "db", ct, rc); err != nil {
				return err
			}
			if rc.metrics["consistency"] != "passed" {
				return fmt.Errorf("consistency = %v", rc.metrics["consistency"])
			}
			return nil
		}},
		{"role list", func(ctx context.Context, docker *DockerRunner, _ *runContext) error {
			_, _, err := serverRoles(ctx, docker, "db", "demo")
			return err
		}},
		{"table count", func(ctx context.Context, docker *DockerRunner, _ *runContext) error {
			n, err := countRestoredTables(ctx, docker, "db", "demo", "x")
			if err == nil && n != 3 {
				err = fmt.Errorf("%d tables; want 3", n)
			}
			return err
		}},
		{"generic checks", func(ctx context.Context, docker *DockerRunner, rc *runContext) error {
			plan := &l4Plan{Containers: []l4Container{ct}}
			return e.genericL4Checks(ctx, docker, "util", plan, map[string]string{"db": "db"}, &ct, rc)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rec, err := newRecorder(t.TempDir(), "run-1")
			if err != nil {
				t.Fatal(err)
			}
			rc := &runContext{evidence: rec, metrics: map[string]any{}}
			if err := c.run(ctx, movedPostgres(t), rc); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestL4FollowsMovedPostgresPort starts the real image with each way of
// moving the port. The image exposes 5432 whatever the server listens on.
func TestL4FollowsMovedPostgresPort(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	ctx := context.Background()
	if err := docker.EnsureImage(ctx, DefaultPostgresImage); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		name string
		cmd  []string
		env  []string
	}{
		{"postgres -p 5433", []string{"postgres", "-p", "5433"}, nil},
		{"-p 5433", []string{"-p", "5433"}, nil},
		{"-p5433", []string{"-p5433"}, nil},
		{"--port=5433", []string{"--port=5433"}, nil},
		{"-c port=5433", []string{"-c", "port=5433"}, nil},
		{"last flag wins", []string{"-p", "5434", "-c", "port=5433"}, nil},
		{"PGPORT", nil, []string{"PGPORT=5433"}},
		{"flag over PGPORT", []string{"-p", "5433"}, []string{"PGPORT=5434"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := DrillPrefix + "l4port-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(i)
			netName := base + "-net"
			if _, err := docker.CreateNetwork(ctx, netName); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := docker.RemoveNetwork(ctx, netName); err != nil {
					t.Errorf("remove network: %v", err)
				}
			}()
			ct := l4Container{Name: "db", Image: "postgres:16-alpine", RepoDigest: DefaultPostgresImage,
				Env: append([]string{"POSTGRES_USER=demo", "POSTGRES_PASSWORD=x"}, c.env...), Cmd: c.cmd, Ports: []int{5432}}
			ct, err := ct.withImageDefaults(ctx, docker)
			if err != nil {
				t.Fatal(err)
			}
			id, err := docker.CreateContainer(ctx, ct.spec(base, netName, &l4Plan{mounts: map[string]map[string]string{}}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := docker.RemoveContainer(ctx, id); err != nil {
					t.Errorf("remove container: %v", err)
				}
			}()
			gateways, err := docker.NetworkGateways(ctx, netName)
			if err != nil {
				t.Fatal(err)
			}
			archive, err := drillHBAArchive(gateways)
			if err != nil {
				t.Fatal(err)
			}
			if err := docker.CopyTarTo(ctx, id, "/", bytes.NewReader(archive)); err != nil {
				t.Fatal(err)
			}
			if err := docker.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}

			// The server must be up on 5433 before the drill's own steps count.
			up := false
			for deadline := time.Now().Add(60 * time.Second); !up && time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
				_, code, err := docker.Exec(ctx, id, []string{"pg_isready", "-h", "127.0.0.1", "-p", "5433"}, nil, nil)
				up = err == nil && code == 0
			}
			if !up {
				t.Fatalf("no server on 5433:\n%s", docker.LogsTail(ctx, id, "40"))
			}
			// The container is its own utility container: it has nc, and
			// resolves its alias.
			short, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := (&Engine{}).waitL4Ready(short, docker, id, ct, id, nil); err != nil {
				t.Errorf("stack readiness: %v", err)
			}
			if err := waitPostgresReady(ctx, docker, id, "demo", "demo", 5*time.Second); err != nil {
				t.Errorf("server readiness: %v", err)
			}
			if _, _, err := serverRoles(ctx, docker, id, "demo"); err != nil {
				t.Errorf("role list: %v", err)
			}
		})
	}
}
