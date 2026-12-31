// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var pods = Resource{Version: "v1", Plural: "pods"}

type object struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
}

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func certPEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// kubeconfigFor writes a kubeconfig whose context "main" has the given
// cluster and user settings.
func kubeconfigFor(t *testing.T, dir, cluster, user string) string {
	t.Helper()
	return write(t, dir, "config", fmt.Sprintf(`current-context: main
contexts: [{name: main, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {%s}}]
users: [{name: u, user: {%s}}]
`, cluster, user))
}

func listPods(t *testing.T, cfg Config) ([]object, error) {
	t.Helper()
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return List[object](t.Context(), c, pods, "app", "")
}

const onePod = `{"kind":"PodList","metadata":{},"items":[{"metadata":{"name":"web","namespace":"app"}}]}`

func TestTokenSources(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			http.Error(w, `{"message":"no"}`, http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, onePod)
	}))
	defer srv.Close()
	dir := t.TempDir()
	write(t, dir, "ca.crt", certPEM(srv.Certificate().Raw))
	write(t, dir, "token", "good\n")
	cluster := fmt.Sprintf("server: %q, certificate-authority: ca.crt", srv.URL)

	for name, user := range map[string]string{
		"token":                        "token: good",
		"token file":                   "tokenFile: token",
		"token file wins over a token": "token: bad, tokenFile: token",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := Load("", "", env(map[string]string{"KUBECONFIG": kubeconfigFor(t, dir, cluster, user)}))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := listPods(t, cfg); err != nil || len(got) != 1 || got[0].Metadata.Name != "web" {
				t.Errorf("pods = %v, %v", got, err)
			}
		})
	}
	t.Run("in cluster", func(t *testing.T) {
		cfg, err := inCluster(strings.TrimPrefix(srv.URL, "https://"), dir)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := listPods(t, cfg); err != nil || len(got) != 1 {
			t.Errorf("pods = %v, %v", got, err)
		}
	})
	t.Run("another certificate authority", func(t *testing.T) {
		cfg, err := Load(kubeconfigFor(t, dir, fmt.Sprintf("server: %q", srv.URL), "token: good"), "", env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := listPods(t, cfg); err == nil {
			t.Error("a server signed by an unknown authority was accepted")
		}
	})
}

func TestClientCertificate(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) != 1 || string(r.TLS.PeerCertificates[0].Raw) != string(der) {
			http.Error(w, "{}", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, onePod)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	cfg, err := Load(kubeconfigFor(t, t.TempDir(),
		fmt.Sprintf("server: %q, certificate-authority-data: %s", srv.URL, b64(certPEM(srv.Certificate().Raw))),
		fmt.Sprintf("client-certificate-data: %s, client-key-data: %s", b64(certPEM(der)), b64(string(keyPEM)))), "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := listPods(t, cfg); err != nil || len(got) != 1 {
		t.Errorf("pods = %v, %v", got, err)
	}
}

func TestLoadRefuses(t *testing.T) {
	const server = "server: https://k8s.internal"
	for _, c := range []struct{ name, cluster, user, want string }{
		{"exec", server, "exec: {command: login}", "a credential plugin (exec), which is not supported"},
		{"auth provider", server, "auth-provider: {name: oidc}", "an auth provider"},
		{"password", server, "username: a, password: b", "a username and password"},
		{"impersonation", server, "token: a, as: admin", "impersonation (as)"},
		{"impersonated group", server, "token: a, as-groups: [admins]", "impersonation (as)"},
		{"token over http", "server: http://k8s.internal", "token: a", "only sent over https"},
		{"userinfo", "server: https://bob:hunter2@k8s.internal", "token: a", "holds a user name or password"},
		{"userinfo over http", "server: http://bob:hunter2@k8s.internal", "", "holds a user name or password"},
		{"query", `server: "https://k8s.internal/?key=hunter2"`, "token: a", "holds a query or a fragment"},
		{"empty query", `server: "https://k8s.internal/?"`, "token: a", "holds a query or a fragment"},
		{"fragment", `server: "https://k8s.internal/#hunter2"`, "token: a", "holds a query or a fragment"},
		{"authority and no verification", server + ", insecure-skip-tls-verify: true, certificate-authority-data: aGVsbG8=", "token: a", "both a certificate authority and insecure-skip-tls-verify"},
		{"authority file and no verification", server + ", insecure-skip-tls-verify: true, certificate-authority: ca.crt", "token: a", "both a certificate authority and insecure-skip-tls-verify"},
		{"token pasted as a token file", server, "tokenFile: eyJhbGci.hunter2.sig", "read tokenFile: no such file or directory"},
		{"no server", "", "token: a", "not an http or https address"},
		{"bad authority", server + ", certificate-authority-data: aGVsbG8=", "token: a", "no PEM certificate"},
		{"missing token file", server, "tokenFile: absent", "read tokenFile"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Load(kubeconfigFor(t, t.TempDir(), c.cluster, c.user), "", env(nil))
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("err = %v; want %q", err, c.want)
			}
		})
	}
	file := kubeconfigFor(t, t.TempDir(), server, "token: a")
	if _, err := Load(file, "absent", env(nil)); err == nil || !strings.Contains(err.Error(), `no context "absent"`) {
		t.Errorf("unknown context: %v", err)
	}
	if _, err := Load("", "", env(map[string]string{"KUBECONFIG": file + string(os.PathListSeparator) + file})); err == nil || !strings.Contains(err.Error(), "several files") {
		t.Errorf("several files: %v", err)
	}
	if _, err := Load("", "", env(map[string]string{"HOME": t.TempDir()})); err == nil || !strings.Contains(err.Error(), "give --kubeconfig") {
		t.Errorf("no credentials: %v", err)
	}
	inPod := map[string]string{"KUBERNETES_SERVICE_HOST": "192.0.2.1", "KUBERNETES_SERVICE_PORT": "443"}
	if _, err := Load("", "", env(inPod)); err == nil || !strings.Contains(err.Error(), serviceAccountDir) {
		t.Errorf("in a pod without a service account: %v", err)
	}
	broken := write(t, t.TempDir(), "config", "users: [{user: {token: hunter2")
	if _, err := Load(broken, "", env(nil)); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("broken file: %v", err)
	}
}

func TestList(t *testing.T) {
	answers := map[string]string{
		"":   `{"kind":"PodList","metadata":{"continue":"p2"},"items":[{"metadata":{"name":"a","namespace":"app"}}]}`,
		"p2": `{"kind":"PodList","metadata":{},"items":[{"metadata":{"name":"b","namespace":"app"}}]}`,
	}
	var last *url.URL
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = r.URL
		body, ok := answers[r.URL.Query().Get("continue")]
		if !ok {
			http.Error(w, `{"message":"expired"}`, http.StatusGone)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	cfg := Config{Server: srv.URL}

	got, err := listPods(t, cfg)
	if err != nil || len(got) != 2 || got[1].Metadata.Name != "b" {
		t.Errorf("pods = %v, %v", got, err)
	}
	if last.Path != "/api/v1/namespaces/app/pods" {
		t.Errorf("path = %s", last.Path)
	}

	// A page that fails takes the whole list with it.
	delete(answers, "p2")
	if got, err := listPods(t, cfg); got != nil || err == nil || !strings.Contains(err.Error(), "410: expired") {
		t.Errorf("failed page: %v, %v", got, err)
	}
	for name, body := range map[string]string{"another object": `{}`, "a web page": `<html>`} {
		answers[""] = body
		if got, err := listPods(t, cfg); got != nil || err == nil {
			t.Errorf("%s was taken for a list: %v", name, got)
		}
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		fmt.Fprint(w, onePod)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	if _, err := listPods(t, Config{Server: srv.URL}); err == nil || reached {
		t.Errorf("err = %v, other server reached = %v", err, reached)
	}
}

// serve answers every request with what body returns for its number.
func serve(t *testing.T, body func(n int) string) Config {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n++
		fmt.Fprint(w, body(n))
	}))
	t.Cleanup(srv.Close)
	return Config{Server: srv.URL}
}

func TestEndlessListIsAFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	many := strings.Repeat(`{"metadata":{"name":"a","namespace":"app"}},`, 5000)
	for name, c := range map[string]struct{ items, want string }{
		"empty pages": {"", "over 1000 pages"},
		"full pages":  {strings.TrimSuffix(many, ","), "over 100000 objects"},
	} {
		t.Run(name, func(t *testing.T) {
			cl, err := NewClient(serve(t, func(n int) string {
				return fmt.Sprintf(`{"kind":"PodList","metadata":{"continue":"t%d"},"items":[%s]}`, n%2, c.items)
			}))
			if err != nil {
				t.Fatal(err)
			}
			got, err := List[object](ctx, cl, pods, "app", "")
			if got != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%d objects, %v; want %q", len(got), err, c.want)
			}
		})
	}
}

func TestAnswersThatDoNotMatchTheRequest(t *testing.T) {
	for name, body := range map[string]string{
		"no items":            `{"kind":"PodList","metadata":{}}`,
		"null items":          `{"kind":"PodList","metadata":{},"items":null}`,
		"another namespace":   `{"kind":"PodList","metadata":{},"items":[{"metadata":{"name":"a","namespace":"other"}}]}`,
		"an unnamed object":   `{"kind":"PodList","metadata":{},"items":[{"metadata":{"namespace":"app"}}]}`,
		"more objects remain": `{"kind":"PodList","metadata":{"remainingItemCount":3},"items":[{"metadata":{"name":"a","namespace":"app"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := listPods(t, serve(t, func(int) string { return body })); err == nil {
				t.Errorf("taken for a list: %v", got)
			}
		})
	}
	for name, body := range map[string]string{
		"another name":      `{"metadata":{"name":"b","namespace":"app"}}`,
		"another namespace": `{"metadata":{"name":"a","namespace":"other"}}`,
		"another object":    `{"kind":"Status"}`,
	} {
		t.Run("get "+name, func(t *testing.T) {
			c, err := NewClient(serve(t, func(int) string { return body }))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Get[object](t.Context(), c, pods, "app", "a"); err == nil {
				t.Errorf("taken for the object: %v", got)
			}
		})
	}
}
