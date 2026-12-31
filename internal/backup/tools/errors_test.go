// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package tools

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/borg"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/restic"
)

// failingTool answers the calls that lead up to a dump of /data, and fails
// the others with status 3 and the credentials in its error output.
const failingTool = `#!/bin/sh
case "$*" in
*"repository connect"*) exit 0 ;;
*"snapshot list"*) echo '[{"id":"k1","source":{"host":"h","path":"/data"},"startTime":"2026-01-02T03:04:05Z","rootEntry":{"name":"data","type":"d","obj":"o1"}}]'; exit 0 ;;
*"list --json-lines"*"::k1 data"*) echo '{"type":"d","path":"data"}'; exit 0 ;;
esac
echo "cannot open http://bob:first/second@host/x with the-passphrase" >&2
exit 3
`

func TestToolErrorsHoldNoCredentials(t *testing.T) {
	const pw = "the-passphrase"
	bin := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(bin, []byte(failingTool), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := backup.Repo{URI: "rest:http://bob:first/second@host/x", Password: pw}
	kopiaRepo := backup.Repo{URI: "filesystem:/srv/repo", Password: pw}
	for _, c := range []struct {
		kind string
		tool backup.Tool
		repo backup.Repo
	}{
		{backup.KindRestic, &restic.Runner{Bin: bin}, repo},
		{backup.KindBorg, &borg.Runner{Bin: bin, BaseDir: t.TempDir()}, repo},
		{backup.KindKopia, &kopia.Runner{Bin: bin, ConfigDir: t.TempDir()}, kopiaRepo},
	} {
		check := func(op string, err error) {
			t.Helper()
			var te *backup.ToolError
			var exit *exec.ExitError
			if !errors.As(err, &te) || !errors.As(err, &exit) || exit.ExitCode() != 3 {
				t.Errorf("%s %s: %v is no ToolError with the exit status", c.kind, op, err)
				return
			}
			for _, s := range []string{"first", "second", pw} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("%s %s: %q is in %q", c.kind, op, s, err)
				}
			}
			if !strings.Contains(err.Error(), "cannot open") || !strings.Contains(err.Error(), "[REDACTED]") {
				t.Errorf("%s %s: %q lacks the tool's message", c.kind, op, err)
			}
		}

		_, err := c.tool.Ls(t.Context(), c.repo, "k1", 10)
		check("ls", err)
		_, err = c.tool.Restore(t.Context(), c.repo, "k1", []string{"/data"}, t.TempDir())
		check("restore", err)
		stream, wait, err := c.tool.DumpStream(t.Context(), c.repo, "k1", "/data")
		if err != nil {
			t.Errorf("%s dump: %v", c.kind, err)
			continue
		}
		_, readErr := io.Copy(io.Discard, stream)
		stream.Close()
		if err = wait(); err == nil {
			err = readErr
		}
		check("dump", err)
		if s, ok := c.tool.(backup.DirStater); ok {
			_, err = s.DirMeta(t.Context(), c.repo, "k1", "/data")
			check("stat", err)
		}
	}
}
