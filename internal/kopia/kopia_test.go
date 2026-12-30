// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kopia

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tooltest"
)

func TestParseURI(t *testing.T) {
	cases := map[string]string{
		"/srv/backup/kopia":           "filesystem --path /srv/backup/kopia",
		"filesystem:/mnt/k":           "filesystem --path /mnt/k",
		"s3:s3.example.com/lab":       "s3 --endpoint s3.example.com --bucket lab",
		"s3:s3.example.com/lab/kopia": "s3 --endpoint s3.example.com --bucket lab --prefix kopia/",
		"b2:lab-bucket/nightly/":      "b2 --bucket lab-bucket --prefix nightly/",
		"rclone:gdrive:backups/kopia": "rclone --remote-path gdrive:backups/kopia",
	}
	for uri, want := range cases {
		st, err := ParseURI(uri)
		got := st.Type + " " + strings.Join(st.Args, " ")
		if err != nil || got != want {
			t.Errorf("ParseURI(%q) = %q, %v; want %q", uri, got, err, want)
		}
	}
	for _, bad := range []string{"", "filesystem:relative", "s3:only-endpoint", "sftp:host:/x"} {
		if _, err := ParseURI(bad); err == nil {
			t.Errorf("ParseURI(%q) accepted", bad)
		}
	}
}

// Recorded from `kopia snapshot list --json --all`, trimmed.
const listGolden = `[{"id":"90a31c3e0f6286749409daec1aa9cf2b","source":{"host":"lab-host","userName":"root","path":"/srv/photos/library"},
"startTime":"2026-07-12T03:00:01.5Z","tags":{"tag:app":"photos"},
"rootEntry":{"name":"library","type":"d","obj":"k9a0a65d98734bf892e9db6ed58e93a88","summ":{"size":20045,"files":3}}}]`

func TestParseSnapshotsContract(t *testing.T) {
	snaps, err := ParseSnapshots([]byte(listGolden))
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ParseSnapshots = %v, %v", snaps, err)
	}
	s := snaps[0]
	if s.ID != "k9a0a65d98734bf892e9db6ed58e93a88" || s.ShortID != "90a31c3e" || s.Paths[0] != "/srv/photos/library" {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Tags) != 1 || s.Tags[0] != "photos" || s.Summary.TotalBytesProcessed != 20045 {
		t.Errorf("tags/summary = %v %+v", s.Tags, s.Summary)
	}
}

func TestParseLs(t *testing.T) {
	out := strings.Join([]string{
		"drwxr-xr-x        20000 2026-11-15 12:39:39 UTC kcd12ed99c454f3ed17b83444256343af  sub/",
		"-rw-r--r--        20000 2026-11-15 12:39:39 UTC 13fbb136a602a80975257d02d14bd429   sub/b.bin",
		"-rw-r--r--           17 2026-11-15 12:39:57 UTC 7b1145bd8037eea9ec4502d6f1fddb92   a file.txt",
	}, "\n")
	got := ParseLs(strings.NewReader(out), "/srv/app", 10)
	if len(got) != 2 || got[0].Path != "/srv/app/sub/b.bin" || got[1].Path != "/srv/app/a file.txt" || got[1].Size != 17 {
		t.Fatalf("ParseLs = %+v", got)
	}
}

// TestContract runs against a real kopia, when one is installed.
func TestContract(t *testing.T) {
	bin, err := ResolveBinary("")
	if err != nil {
		t.Skip("kopia not installed:", err)
	}
	dir := t.TempDir()
	repo := backup.Repo{URI: filepath.Join(dir, "repo"), Password: "contract-pass"}
	src := filepath.Join(dir, "srv", "app")
	writer := filepath.Join(dir, "writer.config")
	kopia := func(args ...string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"--config-file=" + writer}, args...)...)
		cmd.Env = append(os.Environ(), "KOPIA_PASSWORD="+repo.Password, "KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_LOG_DIR="+filepath.Join(dir, "logs"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("kopia %v: %v\n%s", args, err, out)
		}
	}
	kopia("repository", "create", "filesystem", "--path", repo.URI, "--cache-directory="+filepath.Join(dir, "wcache"))
	tooltest.WriteFirst(t, src)
	kopia("snapshot", "create", src)
	tooltest.WriteSecond(t, src)
	kopia("snapshot", "create", src)

	tooltest.Run(t, &Runner{Bin: bin, ConfigDir: filepath.Join(dir, "refloat")}, tooltest.Fixture{Repo: repo, Dir: src})
}
