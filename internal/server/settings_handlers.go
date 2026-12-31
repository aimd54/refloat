// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/aimd54/refloat/internal/notify"
	"github.com/aimd54/refloat/internal/secret"
)

// editableSettings are the settings that the API shows and writes.
// Secrets never travel through these endpoints: they have their own flow
// and are stored encrypted.
var editableSettings = []string{
	"collector.docker",
	"collector.restic",
	"drill.gc",
	"drill.l3",
	"drill.l4",
	"drill.runner",
	"drill.runners",
	"emergency.facts",
	"metrics.enabled",
	"notify.ntfy",
	"notify.schedule",
	"retention.policy",
	"rpo.policy",
	"runbook.lab",
	"score.weights",
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	out := map[string]json.RawMessage{}
	for _, key := range editableSettings {
		var raw json.RawMessage
		ok, err := s.st.GetSetting(key, &raw)
		if err != nil {
			s.internalErr(w, "read settings", err)
			return
		}
		if !ok {
			continue
		}
		if shown, ok := shownSettings[key]; ok {
			raw = shown(raw)
		}
		out[key] = raw
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePutSetting(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !slices.Contains(editableSettings, key) {
		writeErr(w, http.StatusForbidden, "forbidden_key", "this is not a setting that can be edited")
		return
	}
	var value, stored json.RawMessage
	if err := readJSON(w, r, &value); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if check, ok := checkedSettings[key]; ok {
		if _, err := s.st.GetSetting(key, &stored); err != nil {
			s.internalErr(w, "read setting", err)
			return
		}
		var err error
		if value, err = check(value, stored); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	answer := map[string]any{"status": "ok"}
	var err error
	if key == "notify.ntfy" && ntfyServerChanged(stored, value) {
		// The access token belongs to the previous server.
		answer["token_deleted"], err = s.st.PutSettingDropSecret(key, value, notify.TokenSecretKey)
	} else {
		err = s.st.PutSettingRaw(key, value)
	}
	if err != nil {
		s.internalErr(w, "write setting", err)
		return
	}
	s.bus.Publish("settings.changed", map[string]string{"key": key})
	writeJSON(w, http.StatusOK, answer)
}

// DeleteStrayTokens removes the settings that hold a token or a password in
// plain text: names that no part of Refloat reads, written by mistake.
func (s *Server) DeleteStrayTokens() error {
	for _, prefix := range []string{"collector.", "drill.", "emergency.", "metrics.", "notify.", "retention.", "rpo.", "runbook.", "score."} {
		stored, err := s.st.SettingsByPrefix(prefix)
		if err != nil {
			return err
		}
		for key := range stored {
			if slices.Contains(editableSettings, key) || !secret.IsSensitiveName(key) {
				continue
			}
			if err := s.st.DeleteSetting(key); err != nil {
				return err
			}
			s.log.Warn("deleted a setting that held a credential in plain text and was not used: replace that credential", "key", key)
		}
	}
	return nil
}
