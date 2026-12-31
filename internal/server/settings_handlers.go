// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
)

// settingsPrefixes are the user-editable configuration namespaces.
// Secrets never travel through these endpoints: they have their own
// flow and are stored encrypted.
var settingsPrefixes = []string{
	"collector.",
	"rpo.",
	"drill.",
	"notify.",
	"emergency.",
	"runbook.",
	"score.",
	"retention.",
	"metrics.",
}

func settingsKeyAllowed(key string) bool {
	for _, p := range settingsPrefixes {
		if strings.HasPrefix(key, p) && len(key) > len(p) {
			return true
		}
	}
	return false
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	out := map[string]json.RawMessage{}
	for _, prefix := range settingsPrefixes {
		m, err := s.st.SettingsByPrefix(prefix)
		if err != nil {
			s.internalErr(w, "read settings", err)
			return
		}
		maps.Copy(out, m)
	}
	for key, raw := range out {
		if shown, ok := shownSettings[key]; ok {
			out[key] = shown(raw)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePutSetting(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !settingsKeyAllowed(key) {
		writeErr(w, http.StatusForbidden, "forbidden_key", "settings key outside the editable namespaces")
		return
	}
	var value json.RawMessage
	if err := readJSON(w, r, &value); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if check, ok := checkedSettings[key]; ok {
		stored, err := s.st.SettingsByPrefix(key)
		if err != nil {
			s.internalErr(w, "read setting", err)
			return
		}
		if value, err = check(value, stored[key]); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	if err := s.st.PutSettingRaw(key, value); err != nil {
		s.internalErr(w, "write setting", err)
		return
	}
	s.bus.Publish("settings.changed", map[string]string{"key": key})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
