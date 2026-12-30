// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// oneSnapshot lists a single snapshot for every repository.
type oneSnapshot struct{}

func (oneSnapshot) Snapshots(context.Context, backup.Repo) ([]backup.Snapshot, error) {
	return []backup.Snapshot{{ID: "abc123", ShortID: "abc", Time: time.Now(), Paths: []string{"/srv/app"}}}, nil
}

func (oneSnapshot) Stats(context.Context, backup.Repo) (*backup.RepoStats, error) {
	return &backup.RepoStats{}, nil
}

// TestAnswersMaskTheRepositoryPassword reads every answer and export that
// names a repository whose address holds a password.
func TestAnswersMaskTheRepositoryPassword(t *testing.T) {
	const address, masked = "rest:http://bob:hunter/sec@ond@host.internal/x", "rest:http://bob:[REDACTED]@host.internal/x"
	srv, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	check := func(what string, resp *http.Response, err error, want string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode/100 != 2 {
			t.Fatalf("%s: status %d, %v: %s", what, resp.StatusCode, err, raw)
		}
		body := string(raw)
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %q: %s", what, want, body)
		}
		for _, s := range []string{"hunter", "sec@", "ond@"} {
			if strings.Contains(body, s) {
				t.Errorf("%s: %q is in %s", what, s, body)
			}
		}
	}
	resp = postJSON(t, client, ts.URL+"/api/v1/repos", map[string]string{"uri": address, "password": "p4ssw0rd"})
	check("new repository", resp, nil, `"uri":"`+masked+`"`)

	export := func() string {
		exp, err := srv.runbook.Export(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return exp.ID
	}
	export() // the next one lists the changes since

	col := resticcol.NewWithLister(srv.st, srv.graph, srv.box, slog.New(slog.DiscardHandler), oneSnapshot{})
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	repos, err := srv.st.ListBackupRepos()
	if err != nil || len(repos) != 1 || repos[0].URI != address {
		t.Fatalf("stored repositories = %+v, %v; want the address as given", repos, err)
	}
	node, err := srv.graph.NodeByKey(graph.KindBackupRepo, resticcol.NaturalKey(repos[0]))
	if err != nil || node == nil {
		t.Fatalf("no graph node under the stored key: %v", err)
	}
	snaps, err := srv.graph.Nodes(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots = %v, %v", snaps, err)
	}

	id := export()
	key, snapKey := "restic/"+masked, "restic/"+masked+"@abc123"
	for path, want := range map[string]string{
		"/api/v1/repos":                                 `"uri":"` + masked + `"`,
		"/api/v1/graph":                                 `"natural_key":"` + snapKey + `"`,
		"/api/v1/entities/" + node.ID:                   `"natural_key":"` + key + `"`,
		"/api/v1/entities/" + snaps[0].ID:               `"natural_key":"` + snapKey + `"`,
		"/api/v1/entities/" + node.ID + "/observations": masked,
		"/api/v1/impact/" + node.ID:                     "",
		"/api/v1/timeline":                              "BackupSnapshot/" + snapKey + " → BackupRepo/" + key,
		"/api/v1/runbook/exports/" + id + "/download":   snapKey,
		"/api/v1/runbook/exports/" + id + "/html":       snapKey,
		"/api/v1/runbook/exports/" + id + "/graph":      snapKey,
	} {
		resp, err := client.Get(ts.URL + path)
		check(path, resp, err, want)
	}
}
