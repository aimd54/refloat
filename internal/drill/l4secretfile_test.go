// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// TestSecretFilesInPlan: two containers read one file, one of them without
// a variable, and a value hidden by an earlier collection stays a variable.
func TestSecretFilesInPlan(t *testing.T) {
	bind := func(dest string) map[string]any {
		return map[string]any{"type": "bind", "source": "/srv/app/pw.txt", "destination": dest}
	}
	members := []store.Entity{
		l4Member(t, "db", map[string]any{"name": "db", "image": "postgres:16",
			"env": []string{"POSTGRES_PASSWORD_FILE=/run/secrets/pw", "POSTGRES_USER_FILE=/run/secrets/user"}, "mounts": []any{bind("/run/secrets/pw")}}),
		l4Member(t, "app", map[string]any{"name": "app", "image": "app:1", "mounts": []any{bind("/etc/app/pw")}}),
		l4Member(t, "old", map[string]any{"name": "old", "image": "app:1", "env": []string{"DB_PASSWORD_FILE=" + secret.Redacted}}),
	}
	report := func(subjects []mapping.Subject, resolve func(*l4Plan)) (string, *l4Plan) {
		plan, err := buildL4Plan("rf-drill-l4-x", members, nil, subjects, nil)
		if err != nil {
			t.Fatal(err)
		}
		resolve(plan)
		return closure.Build(closureInput("demo", plan, nil, nil)).Text(), plan
	}

	text, plan := report(nil, func(*l4Plan) {})
	for _, want := range []string{
		"db reads a secret from the file /run/secrets/pw (POSTGRES_PASSWORD_FILE), host path /srv/app/pw.txt, and no backup contains it",
		"app reads a secret from the file /etc/app/pw, host path /srv/app/pw.txt, and no backup contains it",
		"old needs DB_PASSWORD_FILE, and no backup contains it",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("closure lacks %q:\n%s", want, text)
		}
	}
	if len(plan.secretFiles) != 2 || strings.Contains(text, "image default") || strings.Contains(text, "/run/secrets/user") {
		t.Errorf("%d secret files; want 2, none reported as a mount or for a user name:\n%s", len(plan.secretFiles), text)
	}

	subjects := []mapping.Subject{{RepoID: "r1", Path: "/srv/app"}}
	text, plan = report(subjects, func(p *l4Plan) {
		p.Volumes[0].dropped, p.Volumes[0].content = true, []byte("from the backup")
		p.markMissingSecretFiles()
	})
	if strings.Contains(text, "pw.txt") || strings.Contains(text, "/run/secrets/pw") {
		t.Errorf("closure reports a file that the backup holds:\n%s", text)
	}
	if len(plan.Volumes) != 1 || !plan.Volumes[0].secretFile {
		t.Fatalf("volumes = %+v; want the secret file alone", plan.Volumes)
	}
	for _, f := range plan.secretFiles {
		if got := string(plan.fileContent(f)); got != "from the backup" {
			t.Errorf("%s reads %q; want the file of the backup", f.Container, got)
		}
	}
	text, plan = report(subjects, func(p *l4Plan) {
		p.Volumes[0].dropped = true
		p.markMissingSecretFiles()
	})
	if n := strings.Count(text, "/srv/app/pw.txt, and no backup contains it"); n != 2 {
		t.Errorf("%d files reported missing; want 2:\n%s", n, text)
	}
	for _, f := range plan.secretFiles {
		if got := string(plan.fileContent(f)); got != l4Placeholder {
			t.Errorf("%s reads %q; want the placeholder", f.Container, got)
		}
	}
}

// snapshotTool serves one snapshot.
type snapshotTool struct {
	backup.Tool
	files   map[string]string
	openErr error
	waitErr error
}

func (s snapshotTool) DumpStream(_ context.Context, _ backup.Repo, _, file string) (io.ReadCloser, func() error, error) {
	return io.NopCloser(strings.NewReader(s.files[file])), func() error { return s.waitErr }, s.openErr
}

func TestReadSecretFile(t *testing.T) {
	broken := errors.New("repository unreachable")
	held := map[string]string{"/srv/pw": "text\n"}
	for _, tc := range []struct {
		name    string
		tool    snapshotTool
		want    string
		wantErr bool
	}{
		{"held", snapshotTool{files: held}, "text\n", false},
		{"not in the snapshot", snapshotTool{openErr: fmt.Errorf("tool: %w", backup.ErrNotInSnapshot)}, "", false},
		{"not in the snapshot, told at the end", snapshotTool{waitErr: fmt.Errorf("tool: %w", backup.ErrNotInSnapshot)}, "", false},
		{"empty", snapshotTool{files: map[string]string{"/srv/pw": ""}}, "", false},
		{"empty folder", snapshotTool{files: map[string]string{"/srv/pw": strings.Repeat("\x00", 1024)}}, "", false},
		{"cut short", snapshotTool{files: held, waitErr: broken}, "", true},
		{"not opened", snapshotTool{openErr: broken}, "", true},
		{"too large", snapshotTool{files: map[string]string{"/srv/pw": strings.Repeat("a", maxSecretFile+1)}}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readSecretFile(context.Background(), tc.tool, backup.Repo{}, "s1", "/srv/pw")
			if string(got) != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("readSecretFile = %q, %v; want %q, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestSecretTextScrubbed: every text that gives a secret away is removed,
// also when it is cut, or split over two writes.
func TestSecretTextScrubbed(t *testing.T) {
	rec, err := newRecorder(t.TempDir(), "run")
	if err != nil {
		t.Fatal(err)
	}
	const first, second = `p4ss"wörd&<1/é+`, "second-line-7Q"
	addSecretText(&runContext{evidence: rec}, first+"\n"+second+"\nab\n")
	addSecretText(&runContext{evidence: rec}, "tok~en?>9\n")
	asJSON, _ := json.Marshal(first)
	for name, text := range map[string]string{
		"whole":        first + "\n" + second + "\nab",
		"first line":   "x " + first + " y",
		"second line":  "x " + second + " y",
		"json":         string(asJSON),
		"go string":    fmt.Sprintf("%q", first),
		"query":        "pw=" + url.QueryEscape(first),
		"address":      (&url.URL{Scheme: "http", Host: "db", User: url.UserPassword("app", first)}).String(),
		"base64":       base64.StdEncoding.EncodeToString([]byte("tok~en?>9")),
		"base64 url":   base64.URLEncoding.EncodeToString([]byte("tok~en?>9")),
		"basic auth":   base64.StdEncoding.EncodeToString([]byte("app:tok~en?>9")),
		"basic auth 2": base64.StdEncoding.EncodeToString([]byte("ap:tok~en?>9")),
		"basic auth 3": base64.StdEncoding.EncodeToString([]byte("a:tok~en?>9")),
	} {
		got := rec.scrub(text)
		if !strings.Contains(got, "[REDACTED]") || strings.Contains(got, "p4ss") || strings.Contains(got, "line-7Q") || len(got) > len("http://app:@db[REDACTED]")+4 {
			t.Errorf("%s: %q is recorded as %q", name, text, got)
		}
	}
	docker := &DockerRunner{scrub: rec.scrubCut}
	for n := 1; n < len(second); n++ {
		got := docker.clip("error: "+second+" refused", len("error: ")+n)
		if strings.Contains(got, second[:min(n, 4)]) {
			t.Errorf("cut after %d characters: %q", n, got)
		}
	}
	if got := docker.scrubbed("error: " + second[:9]); got != "error: [REDACTED]" {
		t.Errorf("a secret cut short by its source is recorded as %q", got)
	}
}

func TestWholeLinesKeepsValuesTogether(t *testing.T) {
	var out strings.Builder
	stdout, stderr := &wholeLines{out: &out}, &wholeLines{out: &out}
	for _, w := range []struct {
		to   *wholeLines
		text string
	}{{stdout, "a\npass=sec"}, {stderr, "warn\n"}, {stdout, "ret\nend"}} {
		if n, err := w.to.Write([]byte(w.text)); n != len(w.text) || err != nil {
			t.Fatal(n, err)
		}
	}
	if out.String() != "a\nwarn\npass=secret\n" || string(stdout.rest) != "end" {
		t.Errorf("lines = %q, rest = %q", out.String(), stdout.rest)
	}
}
