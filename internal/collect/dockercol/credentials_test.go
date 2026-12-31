// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// TestCollectionReplacesStoredCredentials starts from attributes stored
// with a password whose address has an e-mail user.
func TestCollectionReplacesStoredCredentials(t *testing.T) {
	const leaked = "smtp://me@example.com:hunter2@mail:587"
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g := graph.New(st)
	snap := func() *Snapshot {
		return &Snapshot{EngineID: "e", Containers: []ContainerInfo{{
			ID: "c1", Name: "app", Image: "app:1", State: "running",
			Env: []EnvVar{{Name: "MAILER", Value: leaked}},
			Cmd: []string{"serve", "--mailer=" + leaked}, HealthcheckTest: "CMD-SHELL check " + leaked,
			Labels: map[string]string{"mailer": leaked},
		}}}
	}
	col := NewWithClient(st, g, slog.New(slog.DiscardHandler), &fakeClient{build: snap})
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	nodes, err := g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer}})
	if err != nil || len(nodes) != 1 {
		t.Fatalf("containers = %v, %v", nodes, err)
	}
	masked := "smtp://me@example.com:" + secret.Redacted + "@mail:587"
	if n := strings.Count(string(nodes[0].Attrs), masked); n < 3 || strings.Contains(string(nodes[0].Attrs), "hunter2") {
		t.Fatalf("%d masked addresses in %s", n, nodes[0].Attrs)
	}

	old := strings.ReplaceAll(string(nodes[0].Attrs), secret.Redacted, "hunter2")
	if _, err := st.UpsertEntity(store.Now(), nodes[0].Kind, nodes[0].NaturalKey, "docker:e", json.RawMessage(old)); err != nil {
		t.Fatal(err)
	}
	col = NewWithClient(st, g, slog.New(slog.DiscardHandler), &fakeClient{build: snap})
	if _, err := col.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	node, err := g.NodeByID(nodes[0].ID)
	if err != nil || strings.Contains(string(node.Attrs), "hunter2") || !strings.Contains(string(node.Attrs), masked) {
		t.Errorf("after a collection: %v, %s", err, node.Attrs)
	}
}
