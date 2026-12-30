// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"errors"
	"strings"
	"testing"
)

var errExit = errors.New("exit status 1")

// The inputs are what restic 0.19.1, borg 1.4.5 and kopia 0.23.1 write.
func TestFailureOutput(t *testing.T) {
	cases := []struct{ name, stderr, want string }{
		{"restic json", `{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}` + "\n",
			"wrong password or no key found"},
		{"restic unreachable", `Stat(<config/>) returned error, retrying after 1.226545535s: Head "http://bob:***@127.0.0.1:1/x/config": dial tcp 127.0.0.1:1: connect: connection refused
Stat(<config/>) returned error, retrying after 2.182064608s: Head "http://bob:***@127.0.0.1:1/x/config": dial tcp 127.0.0.1:1: connect: connection refused
`, `Head "http://bob:[REDACTED]@127.0.0.1:1/x/config": dial tcp 127.0.0.1:1: connect: connection refused`},
		{"restic unreadable", `Stat(<config/>) failed: stat /backups/r/config: permission denied
{"message_type":"exit_error","code":1,"message":"Fatal: unable to open config file: stat /backups/r/config: permission denied\n/backups/r"}
`, "unable to open config file: stat /backups/r/config: permission denied\n/backups/r"},
		{"restic ssh", `subprocess ssh: ssh: connect to host 127.0.0.1 port 1: Connection refused
{"message_type":"exit_error","code":1,"message":"Fatal: unable to open repository at sftp:bob@127.0.0.1:/x"}
`, "subprocess ssh: ssh: connect to host 127.0.0.1 port 1: Connection refused\nunable to open repository at sftp:bob@127.0.0.1:/x"},
		{"borg traceback", `Local Exception
Traceback (most recent call last):
  File "borg/archiver.py", line 5917, in main
  File "borg/repository.py", line 470, in open
PermissionError: [Errno 13] Permission denied: '/backups/borg/config'

Platform: Linux lab-host 6.1.0 x86_64
sys.argv: ['borg', '--bypass-lock', 'info', '/backups/borg']
`, "PermissionError: [Errno 13] Permission denied: '/backups/borg/config'"},
		{"borg usage", `usage: borg info [-h] [--critical]
                 [REPOSITORY_OR_ARCHIVE]
borg info: error: argument REPOSITORY_OR_ARCHIVE: Invalid location format: "x"
`, `borg info: error: argument REPOSITORY_OR_ARCHIVE: Invalid location format: "x"`},
		{"kopia", "can't connect to storage: cannot access storage path: stat /backups/kopia: no such file or directory\n",
			"can't connect to storage: cannot access storage path: stat /backups/kopia: no such file or directory"},
	}
	for _, c := range cases {
		if got := Failure(Repo{}, "tool verb", errExit, c.stderr).Output; got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestFailureHoldsNoCredentials(t *testing.T) {
	const pw, key, uriPw = `hunter"two&3`, "wJalrXUtnFEMI/K7MDENG", "p@ss/word9"
	repo := Repo{
		URI:      "rest:https://bob:" + uriPw + "@backup.example.com/x",
		Password: pw,
		Env:      map[string]string{"AWS_SECRET_ACCESS_KEY": key, "RCLONE_FLAG": "1"},
	}
	secrets := []string{pw, "hunter", key, "wJalr", uriPw, "word9", "K7MDENG"}
	cases := map[string]string{
		"restic, address refused": `{"message_type":"exit_error","code":1,"message":"Fatal: parsing repository location failed: parse \"https://bob:` + uriPw + `@bad host/x/\": invalid character \" \" in host name"}`,
		"restic, sftp":            `{"message_type":"exit_error","code":1,"message":"Fatal: unable to open repository at sftp://bob:other-one@127.0.0.1:1//x: unable to start the sftp session"}`,
		"restic, password quoted": `{"message_type":"exit_error","code":1,"message":"Fatal: bad password hunter\"two&3"}`,
		"borg, address refused":   `borg info: error: argument REPOSITORY_OR_ARCHIVE: Invalid location format: "ssh://bob:` + uriPw + `@127.0.0.1:1/x"`,
		"kopia, s3 key":           `can't connect to storage: error retrieving storage config: signature mismatch for wJalrXUtnFEMI%2FK7MDENG and ` + key,
		"kopia, password":         "error connecting to repository: invalid repository password " + pw,
		"cut in a credential":     strings.Repeat("x", 490) + key,
	}
	for name, stderr := range cases {
		err := Failure(repo, "tool verb", errExit, stderr)
		for _, text := range []string{err.Error(), repo.Reason(err), repo.Reason(errors.New(stderr))} {
			for _, s := range append(secrets, "other-one") {
				if strings.Contains(text, s) {
					t.Errorf("%s: %q is in %q", name, s, text)
				}
			}
			if !strings.Contains(text, "[RED") {
				t.Errorf("%s: nothing redacted in %q", name, text)
			}
		}
	}
	if got := repo.Reason(errExit); got != "exit status 1" {
		t.Errorf("a short environment value was removed: %q", got)
	}
}
