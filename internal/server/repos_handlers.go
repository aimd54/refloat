// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type repoResponse struct {
	store.BackupRepo
	URI        string     `json:"uri"`         // masked
	DisplayURI string     `json:"display_uri"` // same as URI
	Status     repoStatus `json:"status"`
}

// repoStatus tells whether a repository can be read. State is
// "unchecked" before the first attempt, "pending" while one is awaited,
// then "ok" or "failed".
type repoStatus struct {
	State     string `json:"state"`
	CheckedAt string `json:"checked_at,omitempty"`
	Error     string `json:"error,omitempty"`
	Snapshots *int   `json:"snapshots,omitempty"`
	Partial   bool   `json:"partial,omitempty"`
	// Unfinished counts partial snapshots newer than the last full one.
	Unfinished int `json:"unfinished,omitempty"`
}

// backupCollector inventories every repository, whatever its kind.
const backupCollector = "restic"

func (s *Server) toRepoResponse(r store.BackupRepo) (repoResponse, error) {
	// URIs can embed credentials (rest:https://user:pw@host/); never
	// echo them back unmasked.
	masked := secret.MaskAddress(r.URI)
	resp := repoResponse{BackupRepo: r, URI: masked, DisplayURI: masked}
	last, err := s.st.RepoStatus(r.ID)
	if err != nil {
		return resp, err
	}
	if s.collect.Awaited(backupCollector, last.CheckedAt) {
		resp.Status.State = "pending"
		return resp, nil
	}
	// A run may have ended since the first read: its outcome is stored by
	// now.
	if last, err = s.st.RepoStatus(r.ID); err != nil {
		return resp, err
	}
	switch {
	case last.CheckedAt == "":
		resp.Status.State = "unchecked"
	case last.OK:
		resp.Status = repoStatus{State: "ok", CheckedAt: last.CheckedAt, Snapshots: &last.Snapshots, Partial: last.Partial, Unfinished: last.Unfinished}
	default:
		resp.Status = repoStatus{State: "failed", CheckedAt: last.CheckedAt, Error: last.Error}
	}
	return resp, nil
}

func (s *Server) handleListRepos(w http.ResponseWriter, _ *http.Request) {
	repos, err := s.st.ListBackupRepos()
	if err != nil {
		s.internalErr(w, "list repos", err)
		return
	}
	out := make([]repoResponse, 0, len(repos))
	for _, r := range repos {
		resp, err := s.toRepoResponse(r)
		if err != nil {
			s.internalErr(w, "read repo status", err)
			return
		}
		out = append(out, resp)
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
	if errors.Is(err, store.ErrRepoExists) {
		writeErr(w, http.StatusConflict, "repo_exists",
			"This repository is already in the list. To change its password, remove it in Settings and add it again.")
		return
	}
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

	// Kick off an inventory run so the wizard sees snapshots quickly.
	_ = s.collect.RunNow(backupCollector)

	resp, err := s.toRepoResponse(repo)
	if err != nil {
		s.internalErr(w, "read repo status", err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteBackupRepo(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
