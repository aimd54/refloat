-- Copyright The Refloat Authors
-- SPDX-License-Identifier: AGPL-3.0-only

-- Drift timeline (M18): every collection cycle records the entities and
-- edges that appeared, changed, or disappeared, so the graph's evolution
-- is queryable over time. Rows are written best-effort by the graph
-- upsert/reconcile path and pruned by the retention janitor. A 'changed'
-- row uses the same stable-attribute normalization as the graph hash, so
-- a container restart (state/health/uptime churn) is never recorded as
-- drift.
CREATE TABLE graph_changes (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    cycle_ts     TEXT NOT NULL,
    source       TEXT NOT NULL,
    object_type  TEXT NOT NULL CHECK (object_type IN ('entity','edge')),
    change_type  TEXT NOT NULL CHECK (change_type IN ('appeared','changed','disappeared')),
    kind         TEXT NOT NULL,
    label        TEXT NOT NULL,
    ref_id       TEXT NOT NULL DEFAULT '',
    detail       TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL
);

CREATE INDEX idx_graph_changes_cycle ON graph_changes (cycle_ts DESC, id);
CREATE INDEX idx_graph_changes_created ON graph_changes (created_at);
CREATE INDEX idx_graph_changes_ref ON graph_changes (ref_id);
CREATE INDEX idx_graph_changes_kind ON graph_changes (kind);
