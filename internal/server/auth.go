// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

const (
	sessionCookie  = "refloat_session"
	sessionTTL     = 7 * 24 * time.Hour
	minPasswordLen = 10
)

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, _ *http.Request) {
	n, err := s.st.CountUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if s.demoUser != "" {
		writeJSON(w, http.StatusOK, map[string]bool{"setup_required": false, "demo": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"setup_required": n == 0})
}

// handleAuthSetup creates the first (and in v0.1, only) admin account.
// It is public but one-shot: it refuses once any user exists.
func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	if s.demoUser != "" {
		writeErr(w, http.StatusForbidden, "demo", demoMessage)
		return
	}
	var creds credentials
	if err := readJSON(w, r, &creds); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	creds.Username = strings.TrimSpace(creds.Username)
	if creds.Username == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "username is required")
		return
	}
	if len(creds.Password) < minPasswordLen {
		writeErr(w, http.StatusBadRequest, "weak_password", "password must be at least 10 characters")
		return
	}
	n, err := s.st.CountUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if n > 0 {
		writeErr(w, http.StatusConflict, "already_setup", "an account already exists")
		return
	}
	hash, err := hashPassword(creds.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	user, err := s.st.CreateUser(creds.Username, hash)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if err := s.issueSession(w, r, user.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	s.log.Info("initial admin account created", "username", user.Username)
	writeJSON(w, http.StatusCreated, user)
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var creds credentials
	if err := readJSON(w, r, &creds); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	user, err := s.st.UserByUsername(strings.TrimSpace(creds.Username))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if user == nil {
		// Hash anyway so missing and existing usernames cost the same time.
		_, _ = hashPassword(creds.Password)
		writeErr(w, http.StatusUnauthorized, "bad_credentials", "invalid username or password")
		return
	}
	ok, err := verifyPassword(creds.Password, user.PasswordHash)
	if err != nil || !ok {
		writeErr(w, http.StatusUnauthorized, "bad_credentials", "invalid username or password")
		return
	}
	if err := s.issueSession(w, r, user.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		_ = s.st.DeleteSession(hashToken(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	user, err := s.st.UserByID(userID(r))
	if err != nil || user == nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, uid string) error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Now().Add(sessionTTL)
	if err := s.st.CreateSession(hashToken(token), uid, expires); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
	})
	return nil
}
