// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"strings"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type repoResponse struct {
	store.BackupRepo
	DisplayURI string `json:"display_uri"`
}

func toRepoResponse(r store.BackupRepo) repoResponse {
	// URIs can embed credentials (rest:https://user:pw@host/); never
	// echo them back unmasked.
	return repoResponse{BackupRepo: r, DisplayURI: secret.SanitizeValue(r.URI)}
}

func (s *Server) handleListRepos(w http.ResponseWriter, _ *http.Request) {
	repos, err := s.st.ListBackupRepos()
	if err != nil {
		s.internalErr(w, "list repos", err)
		return
	}
	out := make([]repoResponse, 0, len(repos))
	for _, r := range repos {
		out = append(out, toRepoResponse(r))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind     string            `json:"kind"`
		URI      string            `json:"uri"`
		Password string            `json:"password"`
		Env      map[string]string `json:"env,omitempty"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Kind == "" {
		req.Kind = backup.KindRestic
	}
	if !backup.Known(req.Kind) {
		writeErr(w, http.StatusBadRequest, "unsupported_kind", "kind must be one of: "+strings.Join(backup.Kinds, ", "))
		return
	}
	req.URI = strings.TrimSpace(req.URI)
	if req.URI == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "uri is required")
		return
	}
	if req.Kind == backup.KindKopia {
		if _, err := kopia.ParseURI(req.URI); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_uri", err.Error())
			return
		}
	}
	// A borg repository may be unencrypted; restic and kopia always are.
	if req.Password == "" && req.Kind != backup.KindBorg {
		writeErr(w, http.StatusBadRequest, "bad_request", "password is required")
		return
	}

	envKeys := make([]string, 0, len(req.Env))
	for name := range req.Env {
		envKeys = append(envKeys, name)
	}

	repo, err := s.st.CreateBackupRepo(req.Kind, req.URI, envKeys)
	if err != nil {
		s.internalErr(w, "create repo", err)
		return
	}

	storeSecret := func(key, value string) bool {
		ct, err := s.box.Encrypt([]byte(value))
		if err == nil {
			err = s.st.PutSecret(key, ct)
		}
		if err != nil {
			s.internalErr(w, "store secret", err)
			return false
		}
		return true
	}
	if req.Password != "" && !storeSecret(repo.PasswordSecret, req.Password) {
		return
	}
	for name, value := range req.Env {
		if !storeSecret(repo.SecretKeyPrefix()+"env."+name, value) {
			return
		}
	}

	// Kick off an inventory run so the wizard sees snapshots quickly. (The
	// backup collector is named "restic" but inventories every kind.)
	_ = s.collect.RunNow("restic")

	writeJSON(w, http.StatusCreated, toRepoResponse(repo))
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteBackupRepo(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
