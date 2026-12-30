// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSnapshotUserOverride reads three containers from a stub engine:
// the user is an attribute only where it differs from the image's.
func TestSnapshotUserOverride(t *testing.T) {
	bodies := map[string]string{
		"/info":    `{"ID":"e1"}`,
		"/volumes": `{"Volumes":[]}`, "/networks": `[]`,
		"/containers/json":             `[{"Id":"override"},{"Id":"inherited"},{"Id":"unset"}]`,
		"/containers/override/json":    `{"Id":"override","Name":"/override","Image":"sha256:plain","Config":{"Image":"app:1","User":"1000:1000"}}`,
		"/containers/inherited/json":   `{"Id":"inherited","Name":"/inherited","Image":"sha256:withuser","Config":{"Image":"app:2","User":"nobody"}}`,
		"/containers/unset/json":       `{"Id":"unset","Name":"/unset","Image":"sha256:plain","Config":{"Image":"app:1","User":""}}`,
		"/images/sha256:plain/json":    `{"Id":"sha256:plain","Config":{}}`,
		"/images/sha256:withuser/json": `{"Id":"sha256:withuser","Config":{"User":"nobody"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		p := r.URL.Path
		if strings.HasPrefix(p, "/v1.") {
			p = p[strings.Index(p[1:], "/")+1:]
		}
		body, ok := bodies[p]
		if !ok && p != "/_ping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	cli, err := newDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	snap, err := cli.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Containers) != 3 {
		t.Fatalf("containers = %d; want 3", len(snap.Containers))
	}
	want := map[string]any{"override": "1000:1000", "inherited": nil, "unset": nil}
	for _, ct := range snap.Containers {
		if got := containerAttrs(ct)["user"]; got != want[ct.Name] {
			t.Errorf("%s: user attribute = %v; want %v", ct.Name, got, want[ct.Name])
		}
	}
}
