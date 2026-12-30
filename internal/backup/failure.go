// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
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

// minSecretPart is the length under which an environment value ("1",
// "yes") or a part of a password is too common a word to remove from a
// text.
const minSecretPart = 4

// Scrub removes the repository's password, environment values and URI
// credentials from a text, in every form Secrets lists.
func (r Repo) Scrub(text string) string {
	var pairs []string
	// Go names what follows the host's colon as the port, up to the first
	// separator, however short.
	if head := uriPassword(r.URI); head != "" && !portPrefix.MatchString(head) {
		head = head[:strings.IndexAny(head+"/", "/?#")]
		pairs = append(pairs, `":`+quoted(head)+`" after host`, `":`+secret.Redacted+`" after host`)
	}
	for _, f := range r.Secrets() {
		pairs = append(pairs, f, secret.Redacted)
	}
	return secret.SanitizeText(strings.NewReplacer(pairs...).Replace(text))
}

// Secrets lists the texts that give away the repository's credentials,
// longest first: each value as written, URL-encoded or decoded, in a
// quoted string or without the space around it, and the parts of a
// password in the URI that a tool may print alone.
func (r Repo) Secrets() []string {
	seen := map[string]bool{"": true}
	var forms []string
	add := func(minLen int, values ...string) {
		for _, v := range values {
			if len(v) >= minLen && !seen[v] {
				seen[v] = true
				forms = append(forms, v)
			}
		}
	}
	addValue := func(minLen int, v string) {
		if len(v) < minLen {
			return
		}
		add(0, v, url.QueryEscape(v), url.PathEscape(v), url.UserPassword("", v).String()[1:], quoted(v))
		add(minSecretPart, strings.TrimSpace(v), jsonEscaped(v))
		if d, err := url.PathUnescape(v); err == nil {
			add(minSecretPart, d, quoted(d), jsonEscaped(d))
		}
	}

	addValue(0, r.Password)
	for _, v := range r.Env {
		addValue(minSecretPart, v)
	}
	pw := uriPassword(r.URI)
	addValue(0, pw)
	if !portPrefix.MatchString(pw) {
		// A URL ends its credentials at the first of / ? #, and some
		// tools at the first @.
		addValue(minSecretPart, pw[:strings.IndexAny(pw+"/", "/?#")])
		addValue(minSecretPart, pw[:strings.Index(pw+"@", "@")])
		for _, part := range strings.FieldsFunc(pw, func(c rune) bool { return strings.ContainsRune("/?#@", c) }) {
			addValue(minSecretPart, part)
		}
	}
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	return forms
}

// quoted returns v as it stands inside a Go string literal.
func quoted(v string) string {
	q := strconv.Quote(v)
	return q[1 : len(q)-1]
}

// jsonEscaped returns v as it stands inside a JSON string.
func jsonEscaped(v string) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw[1 : len(raw)-1])
}

// portPrefix matches what follows the colon of host:port/path, which is no
// password even when the path holds an @.
var portPrefix = regexp.MustCompile(`^\d{1,5}[/?#]`)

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
	user, pw, _ := strings.Cut(rest[:at], ":")
	if strings.ContainsAny(user, "/@") {
		return ""
	}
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
