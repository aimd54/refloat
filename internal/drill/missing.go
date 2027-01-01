// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// rolesRemedy tells how to bring roles into a backup of one database.
const rolesRemedy = "include roles in the backup, with pg_dumpall or with pg_dumpall --globals-only beside pg_dump"

var missingRole = regexp.MustCompile(`role "([^"\n]+)" does not exist`)

// dumpError explains a PostgreSQL client that did not load a dump. It names
// the roles missing from the server, and quotes nothing else of the output.
func dumpError(exitCode int, out string, errs ...error) error {
	reason := "see the transcript"
	if err := errors.Join(errs...); err != nil {
		reason = err.Error()
	}
	var roles []string
	for _, m := range missingRole.FindAllStringSubmatch(out, -1) {
		if role := fmt.Sprintf("%q", m[1]); !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	if len(roles) > 0 {
		noun := "role"
		if len(roles) > 1 {
			noun = "roles"
		}
		reason += fmt.Sprintf("; it refers to %s %s, which the dump does not create: %s", noun, strings.Join(roles, ", "), rolesRemedy)
	}
	return failf(FailRestore, "dump restore failed (exit %d): %s", exitCode, reason)
}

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
	return text + fmt.Sprintf(". Refloat has not recorded the path. If the next inventory run does not record it either, "+
		"mount the file under /run/secrets, or set %s instead: the drill then uses a placeholder", strings.TrimSuffix(hidden[0], "_FILE"))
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
