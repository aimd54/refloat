// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"path"
	"slices"
	"strings"

	"github.com/aimd54/refloat/internal/secret"
)

// Redact is the persistence chokepoint (design doc, "Security model and
// threat considerations"; decision D1): every Snapshot MUST pass through
// here before it is stored or turned into graph attributes. Hostname
// extraction for dependency inference happens BEFORE this call; see
// Collector.Run for the enforced ordering.
func Redact(s *Snapshot) {
	for i := range s.Containers {
		c := &s.Containers[i]
		mounts := mountPaths(c.Mounts)
		for j, env := range c.Env {
			if secret.IsSecretFileVar(env.Name) && secret.IsSecretFilePath(env.Value, mounts) {
				continue
			}
			c.Env[j].Value = secret.RedactEnvValue(env.Name, env.Value)
		}
		c.Labels = redactMap(c.Labels)
		if strings.HasPrefix(c.HealthcheckTest, "CMD-SHELL ") {
			c.HealthcheckTest = secret.SanitizeScript(c.HealthcheckTest)
		} else {
			c.HealthcheckTest = secret.SanitizeText(c.HealthcheckTest)
		}
		script := shellScript(slices.Concat(c.Entrypoint, c.Cmd))
		c.Entrypoint, c.Cmd = redactCommand(c.Entrypoint, script), redactCommand(c.Cmd, script-len(c.Entrypoint))
	}
	for i := range s.Volumes {
		s.Volumes[i].Labels = redactMap(s.Volumes[i].Labels)
	}
}

// mountPaths lists where a container's volumes and bind mounts are.
func mountPaths(mounts []MountInfo) []string {
	var paths []string
	for _, m := range mounts {
		if m.Type == "volume" || m.Type == "bind" {
			paths = append(paths, m.Destination)
		}
	}
	return paths
}

// shells run the argument after their -c flag as a script.
var shells = map[string]bool{"sh": true, "bash": true, "ash": true, "dash": true, "ksh": true, "zsh": true}

// shellScript returns the index of the argument that a shell runs as a
// script, -1 when there is none.
func shellScript(argv []string) int {
	shell := false
	for i, tok := range argv {
		switch {
		case shells[path.Base(tok)]:
			shell = true
		case shell && len(tok) > 1 && tok[0] == '-' && tok[1] != '-' && strings.HasSuffix(tok, "c") && i+1 < len(argv):
			return i + 1
		case !strings.HasPrefix(tok, "-"):
			shell = false
		}
	}
	return -1
}

// mysqlTools take their password attached to a short flag (-p<password>).
var mysqlTools = map[string]bool{
	"mysql": true, "mysqladmin": true, "mysqldump": true,
	"mariadb": true, "mariadb-admin": true, "mariadb-dump": true,
}

// redactCommand scrubs secrets from an observed entrypoint/command:
// "--password=x" style tokens, the argument following a sensitive flag
// ("--password", "x"; a following "-flag" is left alone), redis-cli's
// "-a x" and the MySQL clients' "-px", inline assignments inside shell
// strings, and credentials embedded in DSN-like values. script is the index
// of the argument that a shell runs, out of range for none.
func redactCommand(argv []string, script int) []string {
	if len(argv) == 0 {
		return argv
	}
	tool := path.Base(argv[0])
	out := make([]string, len(argv))
	prevSecretFlag := false
	for i, tok := range argv {
		switch {
		case prevSecretFlag && !strings.HasPrefix(tok, "-"):
			out[i] = secret.Redacted
		case mysqlTools[tool] && len(tok) > 2 && strings.HasPrefix(tok, "-p"):
			out[i] = "-p" + secret.Redacted
		case i == script:
			out[i] = secret.SanitizeScript(tok)
		default:
			out[i] = secret.SanitizeText(tok)
		}
		prevSecretFlag = (strings.HasPrefix(tok, "-") && !strings.Contains(tok, "=") &&
			secret.IsSensitiveName(strings.Trim(tok, "-"))) ||
			(tool == "redis-cli" && tok == "-a")
	}
	return out
}

func redactMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = secret.RedactEnvValue(k, v)
	}
	return out
}
