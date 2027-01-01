// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"regexp"
	"slices"
	"strings"
)

// secretStartRes match the text of a shell script up to a secret value: the
// places where SanitizeText redacts one.
var secretStartRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)` + sensitiveWord + `=`),
	regexp.MustCompile(`(?i)(?:^|\s)-{1,2}` + sensitiveWord + `\s+`),
	regexp.MustCompile(`\bredis-cli\b[^;&|\n]*?\s-a\s+`),
	regexp.MustCompile(`\b(?:mysql|mysqladmin|mysqldump|mariadb|mariadb-admin|mariadb-dump)\b[^;&|\n]*?\s-p`),
}

var (
	// shellRefRe matches a variable reference, or the output of cat for one
	// file named by a plain path or a variable.
	shellRefRe = regexp.MustCompile(`^(?:\$(\w+)|\$\{(\w+)\}|\$\((?:cat |< ?)(?:(/[A-Za-z0-9._/-]+)|"?\$(\w+)"?|"?\$\{(\w+)\}"?)\))$`)
	// fileRefRe matches the output of cat alone.
	fileRefRe = regexp.MustCompile(`^\$\((?:cat |<)`)
	// formatVerbRe matches the verb that stands for a value in printf, and
	// the escape sequence that ends it.
	formatVerbRe = regexp.MustCompile(`^(?:%[sbq]|"%[sbq]")(?:\\[nrt]|$)`)
)

// SanitizeScript is SanitizeText for a text that a shell runs. A secret value
// stays when it is surely not written there: a variable reference, $(cat
// FILE) or a printf verb. Any other value is replaced whole.
func SanitizeScript(script string) string {
	script = SanitizeValue(script)
	var starts []int
	for i, re := range secretStartRes {
		for _, m := range re.FindAllStringIndex(script, -1) {
			if i == 1 && strings.HasPrefix(script[m[1]:], "-") {
				continue // another flag, as in "--no-password -h db"
			}
			starts = append(starts, m[1])
		}
	}
	slices.Sort(starts)
	var out strings.Builder
	done := 0
	for _, at := range starts {
		if at < done || at == len(script) {
			continue
		}
		outer, inner := openQuotes(script[:at])
		end, closed := valueEnd(script, at, outer, inner)
		value := script[at:end]
		if value == "" || isReference(value, outer == '\'' || inner == '\'') {
			continue
		}
		out.WriteString(script[done:at])
		out.WriteString(Redacted)
		if closed {
			out.WriteByte(inner)
		}
		done = end
	}
	out.WriteString(script[done:])
	return out.String()
}

// isReference reports whether a value names a secret without holding it.
// literal tells that the value stands between single quotes.
func isReference(value string, literal bool) bool {
	if n := len(value); n > 1 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
		literal = literal || value[0] == '\''
		value = value[1 : n-1]
	}
	if formatVerbRe.MatchString(value) {
		return true
	}
	// Between single quotes, $x is plain text unless another shell reads it.
	if literal && !fileRefRe.MatchString(value) {
		return false
	}
	m := shellRefRe.FindStringSubmatch(value)
	return m != nil && !slices.ContainsFunc(strings.Split(strings.Join(m[1:], ""), "/"), looksGenerated)
}

// openQuotes returns the quote that is open at the end of text and the one
// open inside it, as in sh -c 'echo "...'. Both are the same when only one is
// open, and 0 when none is.
func openQuotes(text string) (outer, inner byte) {
	outer, at := openQuote(text)
	if outer != 0 {
		if inner, _ = openQuote(text[at+1:]); inner == 0 {
			inner = outer
		}
	}
	return outer, inner
}

// openQuote returns the quote that is open at the end of text, 0 for none,
// and its offset.
func openQuote(text string) (quote byte, at int) {
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\' && quote != '\'':
			i++
		case quote == 0 && (c == '"' || c == '\''):
			quote, at = c, i
		case c == quote:
			quote = 0
		}
	}
	return quote, at
}

// valueEnd returns where the value that starts at i inside the given quotes
// ends: at a quote, a space or, outside quotes, a shell operator. A word that
// goes on after the quote is part of the value, and closed then tells that
// the value includes the quote.
func valueEnd(text string, i int, outer, quote byte) (end int, closed bool) {
	ends := func(i int) bool {
		return i >= len(text) || strings.IndexByte(" \t\r\n;&|)<>", text[i]) >= 0 || outer != quote && text[i] == outer
	}
	for i < len(text) {
		c := text[i]
		switch {
		case c == '\\' && quote != '\'':
			i += 2
		case strings.HasPrefix(text[i:], "$("):
			i = skipNested(text, i+2, '(', ')')
		case strings.HasPrefix(text[i:], "${"):
			i = skipNested(text, i+2, '{', '}')
		case c == '`':
			i = skipTo(text, i+1, c)
		case quote != 0 && c == quote:
			if ends(i + 1) {
				return i, closed
			}
			i, quote, closed = i+1, 0, true
		case c == '"' || c == '\'':
			i = skipTo(text, i+1, c)
		case strings.IndexByte(" \t\r\n", c) >= 0, quote == 0 && ends(i):
			return i, closed
		default:
			i++
		}
	}
	return min(i, len(text)), closed
}

// skipTo returns the offset after the next c, or the end of the text.
func skipTo(text string, i int, c byte) int {
	for ; i < len(text); i++ {
		if text[i] == '\\' && c != '\'' {
			i++
		} else if text[i] == c {
			return i + 1
		}
	}
	return len(text)
}

// skipNested returns the offset after the bracket that closes the one before
// i, or the end of the text.
func skipNested(text string, i int, opening, closing byte) int {
	for depth := 1; i < len(text); {
		switch c := text[i]; c {
		case '\\':
			i += 2
			continue
		case '"', '\'':
			i = skipTo(text, i+1, c)
			continue
		case opening:
			depth++
		case closing:
			if depth--; depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return len(text)
}
