// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/store"
)

func (s *Server) handleGraph(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	ef := store.EntityFilter{}
	if kinds := q.Get("kinds"); kinds != "" {
		ef.Kinds = strings.Split(kinds, ",")
	}
	nodes, err := s.graph.Nodes(ef)
	if err != nil {
		s.internalErr(w, "list nodes", err)
		return
	}

	edf := store.EdgeFilter{}
	if prov := q.Get("provenance"); prov != "" {
		edf.Provenances = strings.Split(prov, ",")
	}
	if mc := q.Get("min_confidence"); mc != "" {
		if f, err := strconv.ParseFloat(mc, 64); err == nil {
			edf.MinConfidence = f
		}
	}
	edges, err := s.graph.Edges(edf)
	if err != nil {
		s.internalErr(w, "list edges", err)
		return
	}

	hash, _, _, err := s.graph.ComputeHash()
	if err != nil {
		s.internalErr(w, "graph hash", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"nodes": nodes,
		"edges": edges,
		"hash":  hash,
	})
}

func (s *Server) handleEntity(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ent, err := s.graph.NodeByID(id)
	if err != nil {
		s.internalErr(w, "load entity", err)
		return
	}
	if ent == nil {
		writeErr(w, http.StatusNotFound, "not_found", "entity not found")
		return
	}
	edges, err := s.graph.Edges(store.EdgeFilter{EntityID: id})
	if err != nil {
		s.internalErr(w, "load edges", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entity": ent, "edges": edges})
}

// handleEntityObservations returns recent decompressed observation
// payloads from the collector that owns the entity: the evidence view.
func (s *Server) handleEntityObservations(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ent, err := s.graph.NodeByID(id)
	if err != nil {
		s.internalErr(w, "load entity", err)
		return
	}
	if ent == nil {
		writeErr(w, http.StatusNotFound, "not_found", "entity not found")
		return
	}
	collector, subject, _ := strings.Cut(ent.Source, ":")
	metas, err := s.st.Observations(collector, subject, 3)
	if err != nil {
		s.internalErr(w, "list observations", err)
		return
	}
	type obs struct {
		store.ObservationMeta
		Payload json.RawMessage `json:"payload"`
	}
	out := make([]obs, 0, len(metas))
	for _, m := range metas {
		compressed, err := s.st.ObservationPayload(m.ID)
		if err != nil {
			continue
		}
		payload, err := collect.Decompress(compressed)
		if err != nil {
			continue
		}
		out = append(out, obs{ObservationMeta: m, Payload: payload})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleImpact(w http.ResponseWriter, r *http.Request) {
	imp, err := s.graph.Impact(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, imp)
}

func (s *Server) handleCollectors(w http.ResponseWriter, _ *http.Request) {
	statuses, err := s.collect.Statuses()
	if err != nil {
		s.internalErr(w, "collector statuses", err)
		return
	}
	writeJSON(w, http.StatusOK, statuses)
}

func (s *Server) handleCollectNow(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.collect.RunNow(name); errors.Is(err, collect.ErrDisabled) {
		writeErr(w, http.StatusConflict, "collector_disabled", err.Error())
		return
	} else if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "triggered", "collector": name})
}

func (s *Server) internalErr(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
}
