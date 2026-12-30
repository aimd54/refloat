-- Copyright The Refloat Authors
-- SPDX-License-Identifier: AGPL-3.0-only

-- Initial schema: entity graph, observations, services and mappings,
-- backup repos, probes, drills, runbook exports, settings, auth.
-- Timestamps are RFC 3339 UTC strings (lexicographically ordered).

CREATE TABLE entities (
    id          TEXT PRIMARY KEY,
    kind        TEXT NOT NULL,
    natural_key TEXT NOT NULL,
    attrs       TEXT NOT NULL DEFAULT '{}',
    first_seen  TEXT NOT NULL,
    last_seen   TEXT NOT NULL,
    deleted_at  TEXT,
    UNIQUE (kind, natural_key)
);
CREATE INDEX idx_entities_kind ON entities(kind);

CREATE TABLE edges (
    id           TEXT PRIMARY KEY,
    src          TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
    dst          TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
    kind         TEXT NOT NULL,
    provenance   TEXT NOT NULL CHECK (provenance IN ('observed','inferred','asserted')),
    confidence   REAL NOT NULL DEFAULT 1.0,
    rule_id      TEXT,
    explanation  TEXT,
    evidence_ref TEXT,
    first_seen   TEXT NOT NULL,
    last_seen    TEXT NOT NULL,
    deleted_at   TEXT,
    UNIQUE (src, dst, kind, provenance)
);
CREATE INDEX idx_edges_src ON edges(src);
CREATE INDEX idx_edges_dst ON edges(dst);

CREATE TABLE observations (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    collector   TEXT NOT NULL,
    subject     TEXT,
    ts          TEXT NOT NULL,
    payload_zst BLOB NOT NULL
);
CREATE INDEX idx_observations_collector_ts ON observations(collector, ts);

CREATE TABLE graph_snapshots (
    hash       TEXT PRIMARY KEY,
    created_at TEXT NOT NULL,
    node_count INTEGER NOT NULL,
    edge_count INTEGER NOT NULL
);

CREATE TABLE services (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    display_name TEXT,
    tier         TEXT NOT NULL DEFAULT 'silver' CHECK (tier IN ('gold','silver','bronze')),
    origin       TEXT NOT NULL DEFAULT 'auto' CHECK (origin IN ('auto','user')),
    notes        TEXT,
    created_at   TEXT NOT NULL,
    deleted_at   TEXT
);

CREATE TABLE service_members (
    service_id TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    entity_id  TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
    PRIMARY KEY (service_id, entity_id)
);

CREATE TABLE mappings (
    id         TEXT PRIMARY KEY,
    service_id TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    subject    TEXT NOT NULL,
    status     TEXT NOT NULL CHECK (status IN ('suggested','confirmed','rejected')),
    provenance TEXT NOT NULL CHECK (provenance IN ('inferred','asserted')),
    confidence REAL NOT NULL DEFAULT 0,
    rationale  TEXT,
    created_at TEXT NOT NULL,
    decided_at TEXT,
    UNIQUE (service_id, kind, subject)
);

CREATE TABLE backup_repos (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL CHECK (kind IN ('restic')),
    uri             TEXT NOT NULL UNIQUE,
    password_secret TEXT,
    env             TEXT NOT NULL DEFAULT '{}',
    created_at      TEXT NOT NULL
);

CREATE TABLE probe_specs (
    name      TEXT PRIMARY KEY,
    source    TEXT NOT NULL CHECK (source IN ('embedded','user')),
    yaml      TEXT NOT NULL,
    loaded_at TEXT NOT NULL
);

CREATE TABLE drills (
    id           TEXT PRIMARY KEY,
    service_id   TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    level        INTEGER NOT NULL CHECK (level BETWEEN 0 AND 4),
    schedule     TEXT NOT NULL,
    enabled      INTEGER NOT NULL DEFAULT 1,
    budgets      TEXT NOT NULL DEFAULT '{}',
    window_start TEXT,
    window_end   TEXT,
    created_at   TEXT NOT NULL,
    UNIQUE (service_id, level)
);

CREATE TABLE drill_runs (
    id            TEXT PRIMARY KEY,
    drill_id      TEXT NOT NULL REFERENCES drills(id) ON DELETE CASCADE,
    started_at    TEXT NOT NULL,
    finished_at   TEXT,
    status        TEXT NOT NULL CHECK (status IN ('running','passed','failed')),
    failure_kind  TEXT,
    rto_ms        INTEGER,
    metrics       TEXT NOT NULL DEFAULT '{}',
    evidence_path TEXT,
    summary       TEXT
);
CREATE INDEX idx_drill_runs_drill ON drill_runs(drill_id, started_at);

CREATE TABLE runbook_exports (
    id         TEXT PRIMARY KEY,
    created_at TEXT NOT NULL,
    format     TEXT NOT NULL,
    path       TEXT NOT NULL,
    graph_hash TEXT NOT NULL
);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE settings_secrets (
    key        TEXT PRIMARY KEY,
    ciphertext BLOB NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE TABLE sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

CREATE TABLE notifications_log (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    ts        TEXT NOT NULL,
    kind      TEXT NOT NULL,
    payload   TEXT NOT NULL,
    delivered INTEGER NOT NULL DEFAULT 0,
    error     TEXT
);
