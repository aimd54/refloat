// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Redacted replaces sensitive values everywhere Refloat persists data.
const Redacted = "[REDACTED]"

// redactionSubstrings implements the pattern list in the design doc's
// "Security model and threat considerations" (*PASSWORD*, *SECRET*,
// *TOKEN*, *KEY*, …). Matching is deliberately greedy: a false
// positive hides a hostname, a false negative leaks a credential. The
// safe direction is obvious.
var redactionSubstrings = []string{
	"PASSWORD",
	"PASSWD",
	"PASS", // DB_PASS, PAPERLESS_DBPASS, redis --requirepass
	"SECRET",
	"TOKEN",
	"KEY",
	"CREDENTIAL",
	"AUTH",
	"SIGNATURE",
	"SALT",
}

var (
	// urlUserRe matches an address in a text up to the colon after its
	// user, which may be empty or an e-mail address.
	urlUserRe = regexp.MustCompile("://(?:[^/\\s:@\\[][^/\\s:@]*(?:@[^/\\s:@\\[?#\"'`<>,;&]*)*)?:")
	// addrUserRe is urlUserRe for a string that is one address.
	addrUserRe = regexp.MustCompile(`://(?:[^/\s:@\[][^/\s:@]*(?:@[^/\s:@\[?#]*)*)?:`)
	// urlPortRe matches a port and what ends it. An @ further on belongs
	// to the path or the query.
	urlPortRe = regexp.MustCompile(`^\d{1,5}[/?#]`)
	// quotedPortRe matches the port of an address in quotes.
	quotedPortRe = regexp.MustCompile("^\\d{1,5}[\"'`<>]")
)

// IsSensitiveName reports whether an environment-variable, label, or
// config-field name looks like it holds a secret.
func IsSensitiveName(name string) bool {
	upper := strings.ToUpper(name)
	for _, s := range redactionSubstrings {
		if strings.Contains(upper, s) {
			return true
		}
	}
	return false
}

// SanitizeValue masks embedded credentials that hide inside otherwise
// harmless values: typically DSNs like postgres://user:pw@db:5432/app
// under a name ("DATABASE_URL") the name-based list does not catch.
func SanitizeValue(value string) string {
	var out strings.Builder
	for {
		loc := urlUserRe.FindStringIndex(value)
		if loc == nil {
			out.WriteString(value)
			return out.String()
		}
		head := value[loc[0]:loc[1]]
		out.WriteString(value[:loc[1]])
		value = value[loc[1]:]
		// After user@host, a number is a port.
		if strings.Contains(head, "@") && quotedPortRe.MatchString(value) {
			continue
		}
		if n := passwordLen(value); n > 0 {
			out.WriteString(Redacted)
			value = value[n:]
		}
	}
}

// passwordLen returns the length of the URL password text starts with, 0
// for none. A password may hold separators that were not encoded, so it
// ends at the last @ before a space, the next address or, once past the
// first @, a quote or an angle bracket.
func passwordLen(text string) int {
	if urlPortRe.MatchString(text) {
		return 0
	}
	if i := strings.IndexAny(text, " \t\r\n\v\f"); i >= 0 {
		text = text[:i]
	}
	if i := strings.Index(text, "://"); i >= 0 {
		text = text[:i]
	}
	first := strings.Index(text, "@")
	if first < 0 {
		return 0
	}
	if i := strings.IndexAny(text[first:], "\"'`<>"); i >= 0 {
		text = text[:first+i]
	}
	return strings.LastIndex(text, "@")
}

// MaskAddress masks the password in a string that is one address, up to
// its last @ whatever stands before it.
func MaskAddress(addr string) string {
	start, end := addressPassword(addr)
	if start == end {
		return addr
	}
	return addr[:start] + Redacted + addr[end:]
}

// AddressPassword returns the password that MaskAddress masks.
func AddressPassword(addr string) string {
	start, end := addressPassword(addr)
	return addr[start:end]
}

func addressPassword(addr string) (start, end int) {
	loc := addrUserRe.FindStringIndex(addr)
	at := strings.LastIndex(addr, "@")
	if loc == nil || at <= loc[1] || urlPortRe.MatchString(addr[loc[1]:]) {
		return 0, 0
	}
	return loc[1], at
}

// ErrDockerHost reports a Docker host address whose host is not clear. It
// does not quote the address, which may hold a password.
var ErrDockerHost = errors.New("the Docker host address is not valid: use tcp://host:port or unix:///path/to/docker.sock")

var (
	schemeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://$`)
	socketRe = regexp.MustCompile(`^(?:/.*|@?[\w./-]+)$`)
	// serverRe matches a host with an optional port and path.
	serverRe = regexp.MustCompile(`^(?:\[[0-9A-Fa-f:.]+(?:%25[\w.-]+)?\]|[^/\\?#\s@%:\[\]]*)(?::\d{1,5})?(?:/[^?#@\s]*)?$`)
)

// splitServer splits the address of a server around the user and password
// in it. ok is false when it is not clear where they end and the host
// begins; scheme is then empty unless it can be shown.
func splitServer(addr string) (scheme, userinfo, host string, ok bool) {
	host = addr
	if i := strings.Index(addr, "://"); i >= 0 {
		scheme, host = addr[:i+3], addr[i+3:]
		if !schemeRe.MatchString(scheme) {
			return "", "", "", false
		}
	}
	if scheme == "unix://" || scheme == "npipe://" {
		return scheme, "", host, socketRe.MatchString(host)
	}
	if at := strings.LastIndex(host, "@"); at >= 0 {
		userinfo, host = host[:at], host[at+1:]
	}
	ok = !strings.ContainsAny(userinfo, `/\?#`) && serverRe.MatchString(host) && !strings.Contains(host, "%40")
	return scheme, userinfo, host, ok
}

// ClearServer reports whether it is clear which part of an address is the
// host. A password with an unencoded separator makes it unclear.
func ClearServer(addr string) bool {
	_, _, _, ok := splitServer(addr)
	return ok
}

// DockerHost returns a Docker host address without the user and password
// in it. The Docker client never sends them, but quotes them in errors.
func DockerHost(addr string) (string, error) {
	scheme, _, host, ok := splitServer(addr)
	if !ok {
		return "", ErrDockerHost
	}
	return scheme + host, nil
}

// MaskServer masks the password in the address of a server. A user without
// a password is masked too, except for SSH. When it is not clear which part
// is the host, all that follows the scheme is masked.
func MaskServer(addr string) string {
	scheme, userinfo, host, ok := splitServer(addr)
	user, password, _ := strings.Cut(userinfo, ":")
	switch {
	case !ok:
		return scheme + Redacted
	case userinfo == "", password == "" && scheme == "ssh://":
		return addr
	case password == "":
		return scheme + Redacted + "@" + host
	}
	return scheme + user + ":" + Redacted + "@" + host
}

// sensitiveWord matches a name containing one of the patterns.
var sensitiveWord = `[A-Za-z0-9_-]*(?:` + strings.Join(redactionSubstrings, "|") + `)[A-Za-z0-9_-]*`

// shellWord matches one value in free text: a quoted string or a bare
// token.
const shellWord = `'[^']*'|"[^"]*"|[^\s"';&|]+`

// assignRe matches NAME=value pairs with a sensitive-looking NAME inside
// free text (shell command strings, config blobs). Built from the same
// pattern list as IsSensitiveName.
var assignRe = regexp.MustCompile(`(?i)(` + sensitiveWord + `)=(` + shellWord + `)`)

// flagValueRe matches a sensitive-looking flag followed by its value as
// the next word ("--requirepass s3cret"). A next word that starts with
// "-" is another flag ("--no-password -h db"), not a value.
var flagValueRe = regexp.MustCompile(`(?i)((?:^|\s)-{1,2}` + sensitiveWord + `\s+)('[^']*'|"[^"]*"|[^\s"';&|-][^\s"';&|]*)`)

// clientPasswordRes cover the two ubiquitous clients whose password
// flags carry no sensitive-looking name: redis-cli -a <pw> and the
// MySQL/MariaDB family's attached -p<pw>.
var clientPasswordRes = []*regexp.Regexp{
	regexp.MustCompile(`(\bredis-cli\b[^;&|\n]*?\s-a\s+)(` + shellWord + `)`),
	regexp.MustCompile(`(\b(?:mysql|mysqladmin|mysqldump|mariadb|mariadb-admin|mariadb-dump)\b[^;&|\n]*?\s-p)(` + shellWord + `)`),
}

// SanitizeText scrubs a free-form string: URL userinfo credentials,
// inline NAME=value assignments and "--flag value" pairs whose name
// looks sensitive, and the redis-cli/MySQL client password flags. Meant
// for observed shell commands and healthchecks, where redacting the
// whole string would destroy the very definition being preserved.
func SanitizeText(value string) string {
	value = SanitizeValue(value)
	value = assignRe.ReplaceAllString(value, "${1}="+Redacted)
	value = flagValueRe.ReplaceAllString(value, "${1}"+Redacted)
	for _, re := range clientPasswordRes {
		value = re.ReplaceAllString(value, "${1}"+Redacted)
	}
	return value
}

// RedactEnvValue returns the value safe to persist for a given variable,
// label, or config-field name.
func RedactEnvValue(name, value string) string {
	if value == "" {
		return value
	}
	if IsSensitiveName(name) {
		return Redacted
	}
	return SanitizeValue(value)
}

// secretsDir is where Compose, Swarm and Podman put a container's secrets.
const secretsDir = "/run/secrets"

// plainPathRe matches an absolute path made of ordinary file names, without
// the characters that addresses, assignments and base64 text use.
var plainPathRe = regexp.MustCompile(`^(?:/[A-Za-z0-9._-]+)+$`)

// IsSecretFileVar reports whether a variable names a file that holds a
// secret, as POSTGRES_PASSWORD_FILE does.
func IsSecretFileVar(name string) bool {
	return strings.HasSuffix(name, "_FILE") && IsSensitiveName(name)
}

// IsSecretFilePath reports whether value is surely the path of a file, and
// not a secret pasted into a *_FILE variable: a plain absolute path that is
// one of the container's mounts, or lies in one or in /run/secrets without
// a part that looks generated. mounts are the paths mounted in the container.
func IsSecretFilePath(value string, mounts []string) bool {
	if !plainPathRe.MatchString(value) || path.Clean(value) != value {
		return false
	}
	for _, dir := range append([]string{secretsDir}, mounts...) {
		dir = path.Clean(dir)
		if value == dir {
			return dir != secretsDir
		}
		rest, ok := strings.CutPrefix(value, dir+"/")
		if ok && !slices.ContainsFunc(strings.Split(rest, "/"), looksGenerated) {
			return true
		}
	}
	return false
}

// looksGenerated reports whether part of a path, split at dots, dashes and
// underscores, holds a run of 20 or more letters and digits, as keys and
// tokens do.
func looksGenerated(part string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(part, func(c rune) bool { return strings.ContainsRune("._-", c) }), func(run string) bool {
		return len(run) >= 20 && strings.ContainsAny(run, "0123456789") && strings.Trim(run, "0123456789") != ""
	})
}
