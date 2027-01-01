// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// observe runs the docker collector once against the source engine and
// turns the project's containers into the service to rehearse. The
// collector sees the whole engine except drill sandboxes; only containers
// labelled with the project join the service, which is all L4 reads.
func observe(ctx context.Context, ws *workspace, opts Options, source dockerEndpoint, log *slog.Logger) (store.Service, []store.Entity, error) {
	if source.host != "" {
		if err := ws.st.PutSetting("collector.docker", map[string]string{"host": source.host}); err != nil {
			return store.Service{}, nil, err
		}
	}
	collector := dockercol.New(ws.st, ws.g, log)
	if source.certDir != "" {
		cli, err := dockercol.NewTLSClient(source.host, source.certDir)
		if err != nil {
			return store.Service{}, nil, fmt.Errorf("source Docker engine: %w", err)
		}
		collector = dockercol.NewWithClient(ws.st, ws.g, log, cli)
	}
	if _, err := collector.Run(ctx); err != nil {
		return store.Service{}, nil, fmt.Errorf("source Docker engine: %w", err)
	}
	containers, err := ws.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer}})
	if err != nil {
		return store.Service{}, nil, err
	}
	members, others := projectMembers(containers, opts.Project)
	if len(members) == 0 {
		seen := "none"
		if len(others) > 0 {
			seen = strings.Join(others, ", ")
		}
		return store.Service{}, nil, fmt.Errorf(
			"no container on the source engine carries the label com.docker.compose.project=%s (compose projects seen: %s); "+
				"the stack must exist there: running, stopped or created", opts.Project, seen)
	}
	svc, _, err := ws.st.EnsureServiceAuto(strings.ToLower(opts.Project))
	if err != nil {
		return store.Service{}, nil, err
	}
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.ID)
	}
	if err := ws.st.ReplaceServiceMembers(svc.ID, ids); err != nil {
		return store.Service{}, nil, err
	}
	return svc, members, nil
}

// projectMembers picks the containers of one compose project (compared
// case-insensitively) and lists the other projects seen, sorted.
func projectMembers(containers []store.Entity, project string) (members []store.Entity, others []string) {
	seen := map[string]bool{}
	for _, ct := range containers {
		var attrs struct {
			ComposeProject string `json:"compose_project"`
		}
		if err := json.Unmarshal(ct.Attrs, &attrs); err != nil || attrs.ComposeProject == "" {
			continue
		}
		if strings.EqualFold(attrs.ComposeProject, project) {
			members = append(members, ct)
		} else if !seen[attrs.ComposeProject] {
			seen[attrs.ComposeProject] = true
			others = append(others, attrs.ComposeProject)
		}
	}
	sort.Strings(others)
	return members, others
}
