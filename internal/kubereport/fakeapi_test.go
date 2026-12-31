// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const testToken = "test-token"

// rbacFile is the example the documentation gives.
var rbacFile = filepath.Join("..", "..", "deploy", "kubernetes", "kube-report-rbac.yaml")

// permission is one right: a verb on a resource in a namespace, "" for the
// whole cluster.
type permission struct{ verb, group, plural, namespace string }

// fakeAPI is an API server holding fixtures. It allows what rights holds
// and answers 403 to anything else, as RBAC does.
type fakeAPI struct {
	*httptest.Server
	objects []map[string]any
	rights  map[permission]bool
	fail    map[string]int // plural -> status to answer
	page    int            // items per page at most
	message string         // of every error, when set
	delay   time.Duration  // before every answer
	// ignoreSelector returns every object, whatever the labels asked for.
	ignoreSelector bool

	mu   sync.Mutex
	seen map[permission]int
}

var plurals = map[string]string{
	"Deployment": "deployments", "StatefulSet": "statefulsets", "Pod": "pods",
	"PersistentVolumeClaim": "persistentvolumeclaims", "PersistentVolume": "persistentvolumes",
	"Volume": "volumes", "Backup": "backups", "BackupTarget": "backuptargets",
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{
		objects: readYAML(t, filepath.Join("testdata", "cluster.yaml")),
		rights:  rightsOf(t, readYAML(t, rbacFile)),
		fail:    map[string]int{}, page: 2, seen: map[permission]int{},
	}
	f.Server = httptest.NewTLSServer(f)
	t.Cleanup(f.Close)
	return f
}

func readYAML(t *testing.T, file string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if doc != nil {
			out = append(out, doc)
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s holds no object", file)
	}
	return out
}

// rightsOf reads the rules of the Roles and ClusterRoles of a manifest.
func rightsOf(t *testing.T, docs []map[string]any) map[permission]bool {
	t.Helper()
	out := map[permission]bool{}
	for _, doc := range docs {
		if kind := doc["kind"]; kind != "Role" && kind != "ClusterRole" {
			continue
		}
		namespace, _ := field(doc, "metadata", "namespace").(string)
		for _, r := range doc["rules"].([]any) {
			rule := r.(map[string]any)
			for _, group := range rule["apiGroups"].([]any) {
				for _, plural := range rule["resources"].([]any) {
					for _, verb := range rule["verbs"].([]any) {
						out[permission{verb.(string), group.(string), plural.(string), namespace}] = true
					}
				}
			}
		}
	}
	return out
}

func field(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		next, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = next[k]
	}
	return v
}

// object returns a fixture for a test to change.
func (f *fakeAPI) object(t *testing.T, kind, name string) map[string]any {
	t.Helper()
	for _, o := range f.objects {
		if o["kind"] == kind && field(o, "metadata", "name") == name {
			return o
		}
	}
	t.Fatalf("no fixture %s/%s", kind, name)
	return nil
}

func (f *fakeAPI) forbid(plural string) {
	for right := range f.rights {
		if right.plural == plural {
			delete(f.rights, right)
		}
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := func(code int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
	status := func(code int) {
		if f.message != "" {
			answer(code, map[string]any{"kind": "Status", "code": code, "message": f.message})
			return
		}
		answer(code, map[string]any{"kind": "Status", "code": code, "message": fmt.Sprintf("status %d", code)})
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		status(http.StatusUnauthorized)
		return
	}
	time.Sleep(f.delay)
	// /api/VERSION/... or /apis/GROUP/VERSION/..., then
	// [namespaces/NAMESPACE/]PLURAL[/NAME].
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	want, apiVersion := permission{}, ""
	if parts[0] == "apis" && len(parts) > 3 {
		want.group, apiVersion, parts = parts[1], parts[1]+"/"+parts[2], parts[3:]
	} else if parts[0] == "api" && len(parts) > 2 {
		apiVersion, parts = parts[1], parts[2:]
	}
	if parts[0] == "namespaces" && len(parts) > 2 {
		want.namespace, parts = parts[1], parts[2:]
	}
	want.plural, want.verb = parts[0], "list"
	name := ""
	if len(parts) > 1 {
		name, want.verb = strings.Join(parts[1:], "/"), "get"
	}
	switch {
	case r.Method != http.MethodGet:
		want.verb = r.Method
	case r.URL.Query().Has("watch"):
		want.verb = "watch"
	}
	f.mu.Lock()
	f.seen[want]++
	f.mu.Unlock()
	if !f.rights[want] {
		status(http.StatusForbidden)
		return
	}
	if code := f.fail[want.plural]; code != 0 {
		status(code)
		return
	}

	found := []any{}
	for _, o := range f.objects {
		ns, _ := field(o, "metadata", "namespace").(string)
		if plurals[o["kind"].(string)] != want.plural || o["apiVersion"] != apiVersion || ns != want.namespace {
			continue
		}
		if name != "" && field(o, "metadata", "name") == name {
			answer(http.StatusOK, o)
			return
		}
		if key, value, ok := strings.Cut(r.URL.Query().Get("labelSelector"), "="); ok && !f.ignoreSelector && field(o, "metadata", "labels", key) != value {
			continue
		}
		found = append(found, o)
	}
	if name != "" {
		status(http.StatusNotFound)
		return
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("continue"))
	end, next := min(start+f.page, len(found)), ""
	if end < len(found) {
		next = strconv.Itoa(end)
	}
	answer(http.StatusOK, map[string]any{
		"kind": "List", "metadata": map[string]any{"continue": next}, "items": slices.Clone(found[start:end]),
	})
}

// kubeconfig writes a kubeconfig file for the server and returns its path.
func (f *fakeAPI) kubeconfig(t *testing.T) string {
	t.Helper()
	return writeKubeconfig(t, f.URL, f.Certificate(), "token: "+testToken)
}

func writeKubeconfig(t *testing.T, server string, ca *x509.Certificate, user string) string {
	t.Helper()
	pemCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
	file := filepath.Join(t.TempDir(), "config")
	content := fmt.Sprintf(`current-context: test
contexts: [{name: test, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: %q, certificate-authority-data: %s}}]
users: [{name: u, user: {%s}}]
`, server, base64.StdEncoding.EncodeToString(pemCA), user)
	writeFile(t, file, content)
	return file
}

func writeFile(t *testing.T, file, content string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
