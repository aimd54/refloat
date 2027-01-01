// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

// Forms lists the texts that give v away: as written, URL-encoded or
// decoded, in a Go or JSON string, or without the space around it. The forms
// that can be shorter than v need at least minPart characters.
func Forms(v string, minPart int) []string {
	forms := []string{v, url.QueryEscape(v), url.PathEscape(v), url.UserPassword("", v).String()[1:], Quoted(v)}
	part := func(values ...string) {
		for _, p := range values {
			if len(p) >= minPart {
				forms = append(forms, p)
			}
		}
	}
	part(strings.TrimSpace(v), jsonEscaped(v))
	if d, err := url.PathUnescape(v); err == nil {
		part(d, Quoted(d), jsonEscaped(d))
	}
	return forms
}

// Base64Forms lists the texts that v leaves in a base64 text, alone or
// inside a longer value such as user:password, in both alphabets. The
// characters that v shares with its neighbours are left out, and so are
// forms shorter than minPart.
func Base64Forms(v string, minPart int) []string {
	var forms []string
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for before := range 3 {
			text := enc.EncodeToString([]byte(strings.Repeat("\x00", before) + v))
			first := (before*8 + 5) / 6
			last := (before + len(v)) * 8 / 6
			if last-first >= minPart {
				forms = append(forms, text[first:last])
			}
		}
	}
	return forms
}

// Quoted returns v as it stands inside a Go string literal.
func Quoted(v string) string {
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
