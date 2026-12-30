-- Copyright The Refloat Authors
-- SPDX-License-Identifier: AGPL-3.0-only

-- The Docker collector recorded the sandboxes of running drills. This
-- removes them with their services and timeline rows. A service stays,
-- with its containers and what they use, when a user edited it, confirmed
-- a mapping on it, or when it has any other member. Foreign keys cascade
-- to edges, memberships, mappings and drills.

CREATE TEMP TABLE sandbox_containers AS
    SELECT id FROM entities
    WHERE kind = 'Container' AND natural_key GLOB '*/container/rf-drill-*'
      AND CASE WHEN json_valid(attrs) THEN json_extract(attrs, '$.labels."app.refloat.io/drill"') END = 'true';

CREATE TEMP TABLE sandbox_services AS
    SELECT id FROM services s
    WHERE origin = 'auto'
      AND EXISTS (SELECT 1 FROM service_members WHERE service_id = s.id)
      AND NOT EXISTS (SELECT 1 FROM service_members WHERE service_id = s.id
                      AND entity_id NOT IN (SELECT id FROM sandbox_containers))
      AND NOT EXISTS (SELECT 1 FROM mappings WHERE service_id = s.id
                      AND status = 'confirmed' AND provenance = 'asserted');

CREATE TEMP TABLE kept_containers AS
    SELECT DISTINCT entity_id AS id FROM service_members
    WHERE entity_id IN (SELECT id FROM sandbox_containers)
      AND service_id NOT IN (SELECT id FROM sandbox_services);

DELETE FROM sandbox_containers WHERE id IN (SELECT id FROM kept_containers);

-- Networks were stored without their labels, and the anonymous volumes of
-- a sandbox container never had a drill label.
CREATE TEMP TABLE sandbox_entities AS
    SELECT id FROM sandbox_containers
    UNION
    SELECT id FROM entities
    WHERE ((kind = 'Volume' AND natural_key GLOB '*/volume/rf-drill-*'
            AND CASE WHEN json_valid(attrs) THEN json_extract(attrs, '$.labels."app.refloat.io/drill"') END = 'true')
        OR (kind = 'Network' AND natural_key GLOB '*/network/rf-drill-*-net'
            AND CASE WHEN json_valid(attrs) THEN json_extract(attrs, '$.internal') END = 1))
      AND id NOT IN (SELECT dst FROM edges WHERE src IN (SELECT id FROM kept_containers))
    UNION
    SELECT id FROM entities
    WHERE kind = 'Volume'
      AND id IN (SELECT dst FROM edges WHERE src IN (SELECT id FROM sandbox_containers))
      AND id NOT IN (SELECT dst FROM edges WHERE src NOT IN (SELECT id FROM sandbox_containers));

DELETE FROM graph_changes WHERE ref_id IN (
    SELECT id FROM sandbox_entities
    UNION
    SELECT id FROM edges
    WHERE src IN (SELECT id FROM sandbox_entities) OR dst IN (SELECT id FROM sandbox_entities));

DELETE FROM services WHERE id IN (SELECT id FROM sandbox_services);
DELETE FROM entities WHERE id IN (SELECT id FROM sandbox_entities);

DROP TABLE sandbox_entities;
DROP TABLE kept_containers;
DROP TABLE sandbox_services;
DROP TABLE sandbox_containers;
