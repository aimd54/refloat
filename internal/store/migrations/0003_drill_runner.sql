-- Copyright The Refloat Authors
-- SPDX-License-Identifier: AGPL-3.0-only

-- Drills may target a named runner (a Docker engine connection profile
-- from the drill.runners setting). Empty means the default local runner,
-- so existing drills keep their behavior.

ALTER TABLE drills ADD COLUMN runner TEXT NOT NULL DEFAULT '';
