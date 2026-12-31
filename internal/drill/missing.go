// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"fmt"
	"regexp"
	"strings"
)

// missingFile explains, from the container's log, a start that failed
// because the file that a *_FILE variable points to is not in the sandbox.
// It is empty for any other failure.
func (p *l4Plan) missingFile(ct l4Container, log string) string {
	var hidden []string
	for _, kv := range ct.Env {
		name, file, _ := strings.Cut(kv, "=")
		plain, ok := strings.CutSuffix(name, "_FILE")
		if !ok || file == "" || !reportsMissing(log, file) {
			continue
		}
		if strings.Contains(file, l4Placeholder) {
			hidden = append(hidden, name)
			continue
		}
		return fmt.Sprintf("%s points to %s, which was not restored. Back up the folder that holds the file and mount that folder, or set %s instead",
			name, file, plain)
	}
	if len(hidden) == 0 {
		return ""
	}
	text := strings.Join(hidden, " or ") + " points to a file that is not in the sandbox"
	if files := p.missingSecretFiles(ct); len(files) > 0 {
		text += " (not restored: " + strings.Join(files, ", ") + ")"
	}
	return text + fmt.Sprintf(". Refloat hides the value of a variable with such a name, so the drill cannot give the path. "+
		"To drill this container, set %s instead: the drill then uses a placeholder", strings.TrimSuffix(hidden[0], "_FILE"))
}

// reportsMissing tells whether a log line says that file does not exist.
func reportsMissing(log, file string) bool {
	named := regexp.MustCompile(regexp.QuoteMeta(file) + `(?:[^\w./-]|$)`)
	for line := range strings.Lines(log) {
		if strings.Contains(strings.ToLower(line), "no such file or directory") && named.MatchString(line) {
			return true
		}
	}
	return false
}

// missingSecretFiles lists the mounts of ct that the sandbox lacks and that
// hold a single file: Compose secrets, and files found in a snapshot.
func (p *l4Plan) missingSecretFiles(ct l4Container) []string {
	var files []string
	for _, mnt := range ct.Mounts {
		vol := p.volume(p.mounts[ct.Name][mnt.Dest])
		if vol != nil && vol.dropped || vol == nil && strings.HasPrefix(mnt.Dest, "/run/secrets/") {
			files = append(files, mnt.Dest)
		}
	}
	return files
}
