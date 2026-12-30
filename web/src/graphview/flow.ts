// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Pure transform: /api/v1/graph payload → Vue Flow node/edge arrays.
// Positions are attached separately by layout.ts; visual state (hidden,
// dim, faded, selected) is applied by the view on top of these bases.

import { MarkerType, type Edge as FlowEdge, type Node as FlowNode } from "@vue-flow/core";
import type { Edge, Entity } from "../api";
import { memberParents, nodeLabel } from "./elements";
import { cardFacts, statusLed, type Fact, type Led } from "./cards";

export interface EntityCardData {
  kind: string;
  label: string;
  facts: Fact[];
  led: Led;
  [key: string]: unknown; // Vue Flow's Node data constraint
}

export const EDGE_STROKE = "var(--rf-edge)";
export const ASSERTED_STROKE = "var(--rf-accent)";

// Kinds that hold members as a frame when MEMBER_OF edges point at them.
const FRAME_KINDS = new Set(["ComposeProject", "BackupRepo"]);

export function toFlow(
  nodes: Entity[],
  edges: Edge[],
): { nodes: FlowNode<EntityCardData>[]; edges: FlowEdge[] } {
  const ids = new Set(nodes.map((n) => n.id));
  const parents = memberParents(nodes, edges);
  const frameIds = new Set(
    [...parents.values()].filter((id) => {
      const ent = nodes.find((n) => n.id === id);
      return ent !== undefined && FRAME_KINDS.has(ent.kind);
    }),
  );

  const flowNodes: FlowNode<EntityCardData>[] = nodes.map((n) => {
    const parent = parents.get(n.id);
    return {
      id: n.id,
      type: frameIds.has(n.id) ? "frame" : "entity",
      position: { x: 0, y: 0 }, // layout.ts fills these in
      // Only frame parents participate in relative positioning.
      parentNode: parent !== undefined && frameIds.has(parent) ? parent : undefined,
      draggable: false,
      connectable: false,
      data: {
        kind: n.kind,
        label: nodeLabel(n),
        facts: cardFacts(n),
        led: statusLed(n),
      },
    };
  });

  const flowEdges: FlowEdge[] = [];
  for (const e of edges) {
    if (e.kind === "MEMBER_OF") continue; // rendered as containment
    if (!ids.has(e.src) || !ids.has(e.dst)) continue;
    // Token-driven, so edges follow the theme: grey for what was observed
    // or inferred, the accent for what you asserted.
    const stroke = e.provenance === "asserted" ? ASSERTED_STROKE : EDGE_STROKE;
    flowEdges.push({
      id: e.id,
      source: e.src,
      target: e.dst,
      label: e.kind,
      class: `prov-${e.provenance}`,
      style: { strokeWidth: 1 + e.confidence * 1.5, stroke },
      markerEnd: { type: MarkerType.ArrowClosed, color: stroke, width: 16, height: 16 },
    });
  }
  // Vue Flow needs compound parents to appear before their children.
  flowNodes.sort((a, b) => Number(b.type === "frame") - Number(a.type === "frame"));
  return { nodes: flowNodes, edges: flowEdges };
}
