// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"regexp"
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
