-- Copyright The Refloat Authors
-- SPDX-License-Identifier: AGPL-3.0-only

-- Backup repositories may be borg or kopia as well as restic. SQLite
-- cannot alter a CHECK constraint, so the table is rebuilt; nothing
-- references it by foreign key.

CREATE TABLE backup_repos_new (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL CHECK (kind IN ('restic', 'borg', 'kopia')),
    uri             TEXT NOT NULL UNIQUE,
    password_secret TEXT,
    env             TEXT NOT NULL DEFAULT '{}',
    created_at      TEXT NOT NULL
);
INSERT INTO backup_repos_new (id, kind, uri, password_secret, env, created_at)
    SELECT id, kind, uri, password_secret, env, created_at FROM backup_repos;
DROP TABLE backup_repos;
ALTER TABLE backup_repos_new RENAME TO backup_repos;
