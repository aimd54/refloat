// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"errors"
	"net/http"

	"github.com/aimd54/refloat/internal/drill"
)

// handleCheckDrillRunner tries a configured runner. It takes a name, not
// an address, so a request cannot choose what is contacted.
func (s *Server) handleCheckDrillRunner(w http.ResponseWriter, r *http.Request) {
	res, err := s.drills.CheckRunner(r.Context(), r.PathValue("name"))
	if errors.Is(err, drill.ErrUnknownRunner) {
		writeErr(w, http.StatusNotFound, "not_found", "This runner is not in the list.")
		return
	}
	if err != nil {
		s.internalErr(w, "check drill runner", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
