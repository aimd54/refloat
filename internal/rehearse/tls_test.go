// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/drill"
)

// testCA signs the throwaway certificates of one test.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{cert, key}
}

// issue returns a PEM certificate and key for host (an IP address or a
// DNS name; "" for a client) that expires at notAfter.
func (ca testCA) issue(t *testing.T, host string, notAfter time.Time) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if host != "" {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		if ip := net.ParseIP(host); ip != nil {
			tmpl.IPAddresses = []net.IP{ip}
		} else {
			tmpl.DNSNames = []string{host}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

// serverConfig requires a client certificate signed by ca.
func (ca testCA) serverConfig(t *testing.T, signer testCA, host string, notAfter time.Time) *tls.Config {
	t.Helper()
	certPEM, keyPEM := signer.issue(t, host, notAfter)
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	return &tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
	}
}

// writeClientDir writes ca.pem, cert.pem and key.pem, minus the names
// in omit, to dir.
func writeClientDir(t *testing.T, dir string, trusted, signer testCA, notAfter time.Time, omit ...string) string {
	t.Helper()
	certPEM, keyPEM := signer.issue(t, "", notAfter)
	files := map[string][]byte{
		"ca.pem":   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: trusted.cert.Raw}),
		"cert.pem": certPEM, "key.pem": keyPEM,
	}
	for _, name := range omit {
		delete(files, name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fakeEngine answers the read endpoints of a Docker engine running one
// container of project "lab" that bind-mounts dir. It records every
// request and refuses every write.
type fakeEngine struct {
	dir  string
	mu   sync.Mutex
	seen []string
}

func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Api-Version", "1.47")
	digest := "nginx@sha256:" + strings.Repeat("a", 64)
	var body any
	switch _, route, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); {
	case r.URL.Path == "/_ping":
		return
	case r.Method != http.MethodGet:
		w.WriteHeader(http.StatusInternalServerError)
		body = map[string]string{"message": "writes are refused"}
	case route == "info":
		body = map[string]any{"ID": "engine", "Name": "lab-host"}
	case route == "containers/json":
		body = []any{map[string]any{"Id": "web"}}
	case route == "containers/web/json":
		body = map[string]any{
			"Id": "web", "Name": "/lab-web-1", "Image": "img", "State": map[string]any{"Status": "running"},
			"Config": map[string]any{"Image": digest, "Labels": map[string]string{
				"com.docker.compose.project": "lab", "com.docker.compose.service": "web"}},
			"Mounts": []any{map[string]any{"Type": "bind", "Source": f.dir, "Destination": "/data"}},
		}
	case strings.HasPrefix(route, "images/"):
		body = map[string]any{"Id": "img", "RepoDigests": []string{digest}, "Config": map[string]any{}}
	case route == "volumes":
		body = map[string]any{"Volumes": []any{}}
	default:
		body = []any{}
	}
	_ = json.NewEncoder(w).Encode(body)
}

// requests returns the recorded requests, and those that write.
func (f *fakeEngine) requests() (all, writes []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.seen {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
			writes = append(writes, r)
		}
	}
	return append([]string(nil), f.seen...), writes
}

// serve starts the engine on a unix socket, or with conf on a TLS port,
// and returns its Docker host address.
func (f *fakeEngine) serve(t *testing.T, conf *tls.Config) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(f)
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	t.Cleanup(srv.Close)
	if conf != nil {
		srv.TLS = conf
		srv.StartTLS()
		return "tcp://" + srv.Listener.Addr().String()
	}
	dir, err := os.MkdirTemp("", "rf-") // a socket path holds about 100 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	return "unix://" + l.Addr().String()
}

// setDockerEnv sets the Docker variables of the test process; the ones
// not in env are emptied.
func setDockerEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range []string{"DOCKER_HOST", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_CONFIG", "DOCKER_API_VERSION"} {
		t.Setenv(k, env[k])
	}
	if home, ok := env["HOME"]; ok {
		t.Setenv("HOME", home)
	}
}

// TestRehearseDockerHostTLS runs the command against engines that demand
// a client certificate. The accepted certificate gets as far as creating
// sandbox objects; every other setup ends as a setup error before the
// engine sees one request.
func TestRehearseDockerHostTLS(t *testing.T) {
	ca, otherCA := newTestCA(t), newTestCA(t)
	valid, expired := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	lab := e2eLab(t)
	t.Setenv("RESTIC_PASSWORD", "pw")
	repo := testRepo(t, backup.KindRestic, "pw", lab)

	certs := t.TempDir()
	good := writeClientDir(t, filepath.Join(certs, "good"), ca, ca, valid)
	home := filepath.Join(certs, "home")
	writeClientDir(t, filepath.Join(home, ".docker"), ca, ca, valid)
	verify := func(dir string) map[string]string {
		return map[string]string{"DOCKER_TLS_VERIFY": "1", "DOCKER_CERT_PATH": dir}
	}
	server := func(signer testCA, host string, notAfter time.Time) *tls.Config {
		return ca.serverConfig(t, signer, host, notAfter)
	}
	trusted := server(ca, "127.0.0.1", valid)

	cases := []struct {
		name    string
		conf    *tls.Config
		env     map[string]string
		wantErr string // "" = the engine accepts the connection
	}{
		{"right certificate", trusted, verify(good), ""},
		{"right certificate in ~/.docker", trusted, map[string]string{"DOCKER_TLS_VERIFY": "1", "HOME": home}, ""},
		{"client certificate of another CA", trusted, verify(writeClientDir(t, filepath.Join(certs, "client"), ca, otherCA, valid)), "tls: "},
		{"expired client certificate", trusted, verify(writeClientDir(t, filepath.Join(certs, "expired"), ca, ca, expired)), "tls: "},
		{"wrong ca.pem", trusted, verify(writeClientDir(t, filepath.Join(certs, "ca"), otherCA, ca, valid)), "certificate signed by unknown authority"},
		{"server certificate of another CA", server(otherCA, "127.0.0.1", valid), verify(good), "certificate signed by unknown authority"},
		{"server certificate for another name", server(ca, "other.example", valid), verify(good), "cannot validate certificate for 127.0.0.1"},
		{"expired server certificate", server(ca, "127.0.0.1", expired), verify(good), "certificate has expired"},
		{"no ca.pem", trusted, verify(writeClientDir(t, filepath.Join(certs, "no-ca"), ca, ca, valid, "ca.pem")), "ca.pem: no such file"},
		{"no cert.pem", trusted, verify(writeClientDir(t, filepath.Join(certs, "no-cert"), ca, ca, valid, "cert.pem")), "cert.pem: no such file"},
		{"no key.pem", trusted, verify(writeClientDir(t, filepath.Join(certs, "no-key"), ca, ca, valid, "key.pem")), "key.pem: no such file"},
		{"nothing in ~/.docker", trusted, map[string]string{"DOCKER_TLS_VERIFY": "1", "HOME": certs}, "ca.pem: no such file"},
		{"certificates without verify", trusted, map[string]string{"DOCKER_CERT_PATH": good}, "DOCKER_CERT_PATH is set without DOCKER_TLS_VERIFY"},
		{"DOCKER_TLS without verify", trusted, map[string]string{"DOCKER_TLS": "1"}, "DOCKER_TLS is set without DOCKER_TLS_VERIFY"},
		{"no TLS variables", trusted, nil, "HTTP request to an HTTPS server"},
	}
	for _, c := range cases {
		t.Run("drill host/"+c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			source, target := &fakeEngine{dir: lab}, &fakeEngine{dir: lab}
			// The source socket comes from DOCKER_HOST, next to the TLS variables.
			env := map[string]string{"DOCKER_HOST": source.serve(t, nil)}
			for k, v := range c.env {
				env[k] = v
			}
			setDockerEnv(t, env)
			var stdout, stderr bytes.Buffer
			code := Main(context.Background(), []string{"--project", "lab", "--repo", repo,
				"--drill-host", target.serve(t, c.conf)}, os.Environ(), &stdout, &stderr)
			all, writes := target.requests()
			if c.wantErr == "" {
				if code != ExitDrillFailed || len(writes) == 0 {
					t.Fatalf("exit = %d, writes = %v; want %d after refused writes\n%s%s", code, writes, ExitDrillFailed, stdout.String(), stderr.String())
				}
				return
			}
			if code != ExitSetup || !strings.Contains(stderr.String(), c.wantErr) {
				t.Errorf("exit = %d; want %d and an error containing %q\n%s", code, ExitSetup, c.wantErr, stderr.String())
			}
			if len(all) != 0 {
				t.Errorf("requests reached the drill engine: %v", all)
			}
			observed, writes := source.requests()
			if len(writes) != 0 {
				t.Errorf("writes reached the source engine: %v", writes)
			}
			// Missing files and half-set variables stop the command before it connects at all.
			setup := strings.Contains(c.wantErr, "no such file") || strings.Contains(c.wantErr, "is set without")
			if setup && len(observed) != 0 {
				t.Errorf("requests reached the source engine: %v", observed)
			}
		})
	}

	for _, c := range []struct{ name, dir, wantErr string }{
		{"right certificate", good, ""},
		{"wrong ca.pem", filepath.Join(certs, "ca"), "certificate signed by unknown authority"},
	} {
		t.Run("source host/"+c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			source, target := &fakeEngine{dir: lab}, &fakeEngine{dir: lab}
			setDockerEnv(t, verify(c.dir))
			var stdout, stderr bytes.Buffer
			code := Main(context.Background(), []string{"--project", "lab", "--repo", repo,
				"--source-host", source.serve(t, trusted), "--drill-host", target.serve(t, nil)}, os.Environ(), &stdout, &stderr)
			observed, _ := source.requests()
			_, writes := target.requests()
			if c.wantErr == "" {
				if code != ExitDrillFailed || len(observed) == 0 || len(writes) == 0 {
					t.Fatalf("exit = %d, observed %v, writes %v; want %d after refused writes\n%s", code, observed, writes, ExitDrillFailed, stderr.String())
				}
				return
			}
			if code != ExitSetup || !strings.Contains(stderr.String(), c.wantErr) || len(observed)+len(writes) != 0 {
				t.Errorf("exit = %d, observed %v, writes %v; want %d and an error containing %q\n%s", code, observed, writes, ExitSetup, c.wantErr, stderr.String())
			}
		})
	}
}

// TestDockerTLSTrustsOnlyCAFile connects to an engine whose certificate
// comes from a CA of the system pool that is not the one in ca.pem. It
// runs in a child process, because Go reads SSL_CERT_FILE once.
func TestDockerTLSTrustsOnlyCAFile(t *testing.T) {
	const childEnv = "REFLOAT_TEST_TLS_CHILD"
	if dir := os.Getenv(childEnv); dir != "" {
		host := os.Getenv("REFLOAT_TEST_TLS_HOST")
		pool, err := x509.SystemCertPool()
		if err != nil {
			t.Fatal(err)
		}
		conn, err := tls.Dial("tcp", strings.TrimPrefix(host, "tcp://"), &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool})
		if err != nil {
			t.Fatalf("the system pool does not trust the engine: %v", err)
		}
		conn.Close()
		const want = "certificate signed by unknown authority"
		t.Run("drill", func(t *testing.T) {
			runner, err := drill.NewDockerRunnerTLS(host, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			if err := runner.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Ping = %v; want %q", err, want)
			}
		})
		t.Run("source", func(t *testing.T) {
			cli, err := dockercol.NewTLSClient(host, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			if _, err := cli.Snapshot(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Snapshot = %v; want %q", err, want)
			}
		})
		return
	}

	ca, systemCA := newTestCA(t), newTestCA(t)
	valid := time.Now().Add(time.Hour)
	engine := &fakeEngine{dir: t.TempDir()}
	host := engine.serve(t, ca.serverConfig(t, systemCA, "127.0.0.1", valid))
	systemFile := filepath.Join(t.TempDir(), "system.pem")
	if err := os.WriteFile(systemFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: systemCA.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDockerTLSTrustsOnlyCAFile$", "-test.v")
	cmd.Env = append(os.Environ(), "SSL_CERT_FILE="+systemFile, "REFLOAT_TEST_TLS_HOST="+host,
		childEnv+"="+writeClientDir(t, t.TempDir(), ca, ca, valid))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	for _, name := range []string{"drill", "source"} {
		if !strings.Contains(string(out), "--- PASS: TestDockerTLSTrustsOnlyCAFile/"+name) {
			t.Errorf("the %s check did not run:\n%s", name, out)
		}
	}
	if all, _ := engine.requests(); len(all) != 0 {
		t.Errorf("requests reached the engine: %v", all)
	}
}

// TestRehearseEndToEndTLS rehearses on the local engine behind a proxy
// that demands a client certificate, while the source stays the default
// socket: every drill step, exec streams included, goes through TLS.
func TestRehearseEndToEndTLS(t *testing.T) {
	cli := e2eDocker(t, "a Docker daemon and restic")
	lab := e2eLab(t)
	repo := testRepo(t, backup.KindRestic, "e2e-repo-password", lab)
	const project = "rf-e2e"
	e2eStack(t, cli, project, lab)

	ca := newTestCA(t)
	valid := time.Now().Add(time.Hour)
	l, err := tls.Listen("tcp", "127.0.0.1:0", ca.serverConfig(t, ca, "127.0.0.1", valid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var served atomic.Int64
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				front := conn.(*tls.Conn)
				if front.Handshake() != nil {
					return
				}
				back, err := cli.Dialer()(context.Background())
				if err != nil {
					return
				}
				defer back.Close()
				served.Add(1)
				go func() {
					_, _ = io.Copy(back, front)
					if half, ok := back.(interface{ CloseWrite() error }); ok {
						_ = half.CloseWrite() // ends an exec's stdin
					}
				}()
				_, _ = io.Copy(front, back)
			}()
		}
	}()

	t.Setenv("RESTIC_PASSWORD", "e2e-repo-password")
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("DOCKER_TLS", "")
	t.Setenv("DOCKER_TLS_VERIFY", "1")
	t.Setenv("DOCKER_CERT_PATH", writeClientDir(t, t.TempDir(), ca, ca, valid))
	var stdout, stderr bytes.Buffer
	code := Main(context.Background(), []string{"--project", project, "--repo", repo, "--max-wall-clock", "10m",
		"--drill-host", "tcp://" + l.Addr().String()}, os.Environ(), &stdout, &stderr)
	if code != ExitPassed || !strings.Contains(stdout.String(), "PASSED") {
		t.Fatalf("exit = %d; want %d\n%s%s", code, ExitPassed, stdout.String(), stderr.String())
	}
	if served.Load() == 0 {
		t.Error("no connection went through the TLS proxy")
	}

	t.Setenv("DOCKER_TLS_VERIFY", "")
	t.Setenv("DOCKER_CERT_PATH", "")
	runner, err := drill.NewDockerRunner("")
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if left, err := runner.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
}
