// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/aimd54/refloat/internal/notify"
)

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	log, err := s.st.ListNotifications(limit)
	if err != nil {
		s.internalErr(w, "list notifications", err)
		return
	}
	writeJSON(w, http.StatusOK, log)
}

func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	if err := s.notify.SendTest(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, "delivery_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

// handlePutNotifyToken stores the ntfy access token encrypted; it never
// travels through the plain settings endpoints.
func (s *Server) handlePutNotifyToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	if req.Token == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "token is required (use DELETE to remove it)")
		return
	}
	ct, err := s.box.Encrypt([]byte(req.Token))
	if err != nil {
		s.internalErr(w, "encrypt token", err)
		return
	}
	if err := s.st.PutSecret(notify.TokenSecretKey, ct); err != nil {
		s.internalErr(w, "store token", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stored"})
}

func (s *Server) handleDeleteNotifyToken(w http.ResponseWriter, _ *http.Request) {
	if err := s.st.DeleteSecret(notify.TokenSecretKey); err != nil {
		s.internalErr(w, "delete token", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
