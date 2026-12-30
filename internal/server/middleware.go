// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

type ctxKey int

const ctxUserID ctxKey = iota

// userID returns the authenticated user id for a request, or "".
func userID(r *http.Request) string {
	id, _ := r.Context().Value(ctxUserID).(string)
	return id
}

func (s *Server) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("panic in handler", "path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
				writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		// SSE requests block for their lifetime; logging them on exit is fine.
		s.log.Debug("http", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start).Round(time.Millisecond))
	})
}

// withSecurityHeaders applies the stance in the design doc's
// "Security model and threat considerations": self-contained UI, no
// third-party assets, conservative defaults.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// publicPaths need no session. Everything else under /api/ does.
var publicPaths = map[string]bool{
	"/healthz":             true,
	"/api/v1/version":      true,
	"/api/v1/openapi.yaml": true,
	"/api/v1/auth/status":  true,
	"/api/v1/auth/setup":   true,
	"/api/v1/auth/login":   true,
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || publicPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		if s.demoUser != "" {
			if msg, blocked := demoBlocked(r); blocked {
				writeErr(w, http.StatusForbidden, "demo", msg)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUserID, s.demoUser)))
			return
		}
		cookie, err := r.Cookie(sessionCookie)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
			return
		}
		uid, ok, err := s.st.SessionUserID(hashToken(cookie.Value), time.Now())
		if err != nil {
			s.log.Error("session lookup failed", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
		if !ok {
			writeErr(w, http.StatusUnauthorized, "unauthenticated", "session expired or invalid")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUserID, uid)))
	})
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
