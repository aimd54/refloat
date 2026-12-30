// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"strings"

	refloat "github.com/aimd54/refloat"
	"github.com/aimd54/refloat/web"
)

// licenseParts lists the texts served at /licenses.txt, in order.
var licenseParts = []struct {
	title, path string
	fsys        fs.FS
}{
	{"Refloat: what is under which licence", "LICENSING.md", refloat.LicensesFS},
	{"Refloat: GNU AGPL version 3", "LICENSE", refloat.LicensesFS},
	{"Refloat probe specs: Apache License 2.0", "probes/LICENSE", refloat.LicensesFS},
	{"Third party: web interface", "dist/licenses/web.txt", web.DistFS},
	{"Third party: refloat binary", "third_party/go-modules.txt", refloat.LicensesFS},
	{"Third party: restic and kopia", "third_party/restic-kopia.txt", refloat.LicensesFS},
	{"Third party: borg", "third_party/borg.txt", refloat.LicensesFS},
}

// licensesText joins the parts behind a table of contents.
func licensesText() ([]byte, error) {
	var head, body bytes.Buffer
	head.WriteString("Licences of Refloat and of the software distributed with it\n\n")
	for i, p := range licenseParts {
		text, err := fs.ReadFile(p.fsys, p.path)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&head, "%d. %s\n", i+1, p.title)
		rule := strings.Repeat("#", 72)
		fmt.Fprintf(&body, "\n%s\n# %d. %s\n%s\n\n%s\n", rule, i+1, p.title, rule, bytes.TrimSpace(text))
	}
	return append(head.Bytes(), body.Bytes()...), nil
}

func (s *Server) handleLicenses(w http.ResponseWriter, _ *http.Request) {
	text, err := licensesText()
	if err != nil {
		s.log.Error("licence texts missing", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(text)
}
