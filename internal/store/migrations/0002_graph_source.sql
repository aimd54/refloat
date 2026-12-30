-- Copyright The Refloat Authors
-- SPDX-License-Identifier: AGPL-3.0-only

-- Entities and edges record which source (collector instance, inference
-- pass, or user) produced them, so each collection cycle can reconcile:
-- anything a source stops reporting gets soft-deleted, never erased.

ALTER TABLE entities ADD COLUMN source TEXT NOT NULL DEFAULT '';
ALTER TABLE edges ADD COLUMN source TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_entities_source ON entities(source);
CREATE INDEX idx_edges_source ON edges(source);
