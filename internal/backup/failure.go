// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/aimd54/refloat/internal/secret"
)

// ToolError is a backup tool's failed command. Output is what the tool
// said, condensed and free of the repository's credentials.
type ToolError struct {
	Op     string // the tool and its verb, such as "restic snapshots"
	Err    error
	Output string
}

func (e *ToolError) Error() string { return fmt.Sprintf("%s: %v: %s", e.Op, e.Err, e.Output) }
func (e *ToolError) Unwrap() error { return e.Err }

// maxOutput leaves room for kopia, which names the storage path twice
// before it gives the cause.
const maxOutput = 2000

// Failure describes a command that ended with err after writing stderr.
// Credentials are removed before the text is shortened, so that a cut
// cannot leave a part of one behind.
func Failure(repo Repo, op string, err error, stderr string) *ToolError {
	return &ToolError{Op: op, Err: err, Output: Tail(repo.Scrub(condense(stderr)), maxOutput)}
}

// Reason is the part of a failure worth showing to a person: what the
// tool said, or the error itself when it said nothing.
func (r Repo) Reason(err error) string {
	var te *ToolError
	if errors.As(err, &te) && te.Output != "" {
		return r.Scrub(te.Output)
	}
	return r.Scrub(err.Error())
}

// minEnvSecret is the length under which an environment value ("1",
// "yes") is too common a word to remove from a text.
const minEnvSecret = 4

// Scrub removes the repository's password, environment values and URI
// credentials from a text, as written, URL-encoded or in a quoted
// string.
func (r Repo) Scrub(text string) string {
	values := []string{r.Password}
	for _, v := range r.Env {
		if len(v) >= minEnvSecret {
			values = append(values, v)
		}
	}
	values = append(values, uriPassword(r.URI))

	seen := map[string]bool{"": true}
	var forms []string
	for _, v := range values {
		quoted := strconv.Quote(v)
		for _, f := range []string{v, url.QueryEscape(v), url.PathEscape(v), url.UserPassword("", v).String()[1:], quoted[1 : len(quoted)-1]} {
			if !seen[f] {
				seen[f] = true
				forms = append(forms, f)
			}
		}
	}
	sort.Slice(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f, secret.Redacted)
	}
	return secret.SanitizeText(strings.NewReplacer(pairs...).Replace(text))
}

// uriPassword returns the password of scheme://user:password@host, up to
// the last @, since a password may hold one that was not encoded.
func uriPassword(uri string) string {
	_, rest, ok := strings.Cut(uri, "://")
	if !ok {
		return ""
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return ""
	}
	_, pw, _ := strings.Cut(rest[:at], ":")
	return pw
}

// Retrying marks the line restic writes before each new attempt.
const Retrying = " returned error, retrying after "

// condense keeps what explains a failure: the message of restic's JSON
// error, the last of its repeated attempts, the exception of a borg
// traceback, and borg's error without its usage text.
func condense(stderr string) string {
	var out []string
	retry := -1
	skipIndented := false
	for line := range strings.Lines(stderr) {
		line = strings.TrimRight(line, "\r\n")
		if skipIndented && strings.HasPrefix(line, " ") {
			continue
		}
		skipIndented = false
		var exit struct {
			Type    string `json:"message_type"`
			Message string `json:"message"`
		}
		switch {
		case strings.HasPrefix(line, "Platform: "):
			return strings.TrimSpace(strings.Join(out, "\n"))
		case strings.TrimSpace(line) == "", line == "Local Exception":
		case strings.HasPrefix(line, "Traceback "), strings.HasPrefix(line, "usage: "):
			skipIndented = true
		case strings.Contains(line, Retrying):
			_, attempt, _ := strings.Cut(line, Retrying)
			if _, cause, ok := strings.Cut(attempt, ": "); ok {
				attempt = cause
			}
			if retry < 0 {
				retry = len(out)
				out = append(out, "")
			}
			out[retry] = attempt
		case strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &exit) == nil && exit.Message != "":
			// The message repeats the failed access to the config file.
			out = slices.DeleteFunc(out, func(l string) bool { return strings.HasPrefix(l, "Stat(<config/>) failed: ") })
			out = append(out, strings.TrimPrefix(exit.Message, "Fatal: "))
		default:
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
