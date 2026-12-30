// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// elk layered layout for the card graph. Vue Flow brings no layout of its
// own; elk gets estimated card boxes up front and returns positions:
// children relative to their frame, which is exactly Vue Flow's
// parentNode coordinate model.

import ELK from "elkjs/lib/elk.bundled.js";
import type { ElkNode } from "elkjs/lib/elk-api";
import type { Edge as FlowEdge, Node as FlowNode } from "@vue-flow/core";
import type { EntityCardData } from "./flow";
import type { Point } from "./route";

export const CARD_WIDTH = 208;

// Header block (1px borders, 8px padding, a 13px kind line, 2px gap, a
// 17px name) + the facts block (6px margin, 1px rule, 5px padding, one
// 15px line per fact). EntityCard truncates every row, so the estimate is
// reliable. Keep in sync with .rf-card in GraphView.vue.
export function cardHeight(factCount: number): number {
  return 50 + (factCount > 0 ? 12 + factCount * 15 : 0);
}

export interface Placement {
  x: number;
  y: number;
  width?: number; // frames only: elk decides their box
  height?: number;
}

// Edges are routed by elk too: orthogonally, around the cards, each with
// its own attachment point on the card's side, so a card with many
// edges fans them out instead of piling them onto one spot. Routes come
// back in root coordinates, ready to draw.
const ROOT_OPTIONS: Record<string, string> = {
  "elk.algorithm": "layered",
  "elk.direction": "RIGHT",
  "elk.hierarchyHandling": "INCLUDE_CHILDREN",
  "elk.edgeRouting": "ORTHOGONAL",
  "elk.json.edgeCoords": "ROOT",
  "elk.layered.mergeEdges": "false",
  "elk.layered.unnecessaryBendpoints": "false",
  "elk.spacing.edgeEdge": "8",
  "elk.spacing.edgeNode": "14",
  "elk.layered.spacing.edgeEdgeBetweenLayers": "8",
  "elk.layered.spacing.edgeNodeBetweenLayers": "18",
  "elk.spacing.nodeNode": "36",
  "elk.layered.spacing.nodeNodeBetweenLayers": "96",
  "elk.spacing.componentComponent": "56",
  "elk.separateConnectedComponents": "true",
};

// Components are packed into rows this far apart, aiming for a drawing
// about this much wider than tall.
const COMPONENT_GAP = 64;
const PACK_ASPECT = 1.6;

// A frame with nothing shown inside: just its label.
const EMPTY_FRAME_HEIGHT = 40;

// Room for the frame label above its members.
const FRAME_PADDING = "[top=40,left=16,bottom=16,right=16]";

// A hub is a card many others point to: the host every container runs
// on, a network every service joins. Laid out with its edges, a hub pulls
// the whole lab into one tall pair of columns; laid out without them,
// each service forms its own block and the blocks pack into a grid. A
// hub's edges are then drawn as plain curves (see RoutedEdge.vue).
// Only what many cards point to counts: a container with many mounts
// keeps them beside it.
export const HUB_DEGREE = 5;

export function hubIds(nodes: FlowNode<EntityCardData>[], edges: FlowEdge[]): Set<string> {
  const frames = new Set(nodes.filter((n) => n.type === "frame").map((n) => n.id));
  const pointing = new Map<string, Set<string>>();
  for (const e of edges) {
    if (!pointing.has(e.target)) pointing.set(e.target, new Set());
    pointing.get(e.target)!.add(e.source);
  }
  const hubs = new Set<string>();
  for (const [id, from] of pointing) if (from.size >= HUB_DEGREE && !frames.has(id)) hubs.add(id);
  return hubs;
}

export interface Layout {
  placements: Map<string, Placement>;
  /** Each routed edge's points, start to end, in canvas coordinates. */
  routes: Map<string, Point[]>;
}

// The layout is deterministic: the same visible graph always gets the
// same drawing, so hiding a kind and showing it again puts every card
// back, and a live update moves only the blocks it changes.
export async function layoutGraph(nodes: FlowNode<EntityCardData>[], edges: FlowEdge[]): Promise<Layout> {
  const frames = nodes.filter((n) => n.type === "frame");
  const frameIds = new Set(frames.map((f) => f.id));
  const isChild = (n: FlowNode<EntityCardData>) => n.parentNode !== undefined && frameIds.has(n.parentNode);

  // A unit is what sits at the top level: a frame with its members, or a
  // lone card. unitOf maps every node to its unit.
  const unitOf = new Map<string, string>();
  for (const n of nodes) unitOf.set(n.id, isChild(n) ? n.parentNode! : n.id);
  const units = nodes.filter((n) => !isChild(n));

  const visible = edges.filter((e) => !e.hidden && unitOf.has(e.source) && unitOf.has(e.target));
  const hubs = hubIds(nodes, visible);
  const laid = visible.filter((e) => !hubs.has(e.source) && !hubs.has(e.target));

  // Components: units joined by the edges that are laid out.
  const root = new Map<string, string>(units.map((u) => [u.id, u.id]));
  const find = (id: string): string => {
    let r = id;
    while (root.get(r) !== r) r = root.get(r)!;
    root.set(id, r);
    return r;
  };
  for (const e of laid) {
    const a = find(unitOf.get(e.source)!);
    const b = find(unitOf.get(e.target)!);
    if (a !== b) root.set(a, b);
  }
  const groups = new Map<string, FlowNode<EntityCardData>[]>();
  for (const u of units) {
    const key = find(u.id);
    groups.set(key, [...(groups.get(key) ?? []), u]);
  }

  // Each component gets its own elk run, so components can then be packed
  // side by side (elk will not separate components of a hierarchical
  // graph itself).
  const elk = new ELK();
  const parts = await Promise.all(
    [...groups.values()].map(async (members) => {
      const ids = new Set(members.map((m) => m.id));
      const elkChild = (n: FlowNode<EntityCardData>): ElkNode => ({
        id: n.id,
        width: CARD_WIDTH,
        height: cardHeight(n.data?.facts.length ?? 0),
      });
      const children: ElkNode[] = members.map((m) => {
        if (!frameIds.has(m.id)) return elkChild(m);
        const inner = nodes.filter((n) => n.parentNode === m.id).map(elkChild);
        // A frame whose members are all hidden still needs a size: elk
        // would make it zero, and the canvas never finishes measuring.
        if (inner.length === 0) return { id: m.id, width: CARD_WIDTH, height: EMPTY_FRAME_HEIGHT };
        return { id: m.id, layoutOptions: { "elk.padding": FRAME_PADDING }, children: inner };
      });
      const result: ElkNode = await elk.layout({
        id: "root",
        layoutOptions: ROOT_OPTIONS,
        children,
        edges: laid
          .filter((e) => ids.has(unitOf.get(e.source)!))
          .map((e) => ({ id: e.id, sources: [e.source], targets: [e.target] })),
      });
      return { members, result };
    }),
  );

  // Pack the components into rows, tallest first. Heights are compared in
  // coarse steps, so a block growing by a card does not reshuffle the rows.
  const step = (h: number | undefined) => Math.round((h ?? 0) / 120);
  const key = (p: { members: FlowNode<EntityCardData>[] }) => p.members.map((m) => m.id).sort()[0];
  parts.sort((a, b) => step(b.result.height) - step(a.result.height) || key(a).localeCompare(key(b)));
  const area = parts.reduce((sum, p) => sum + ((p.result.width ?? 0) + COMPONENT_GAP) * ((p.result.height ?? 0) + COMPONENT_GAP), 0);
  const widest = Math.max(0, ...parts.map((p) => p.result.width ?? 0));
  const rowWidth = Math.max(widest, Math.sqrt(area * PACK_ASPECT));

  const placements = new Map<string, Placement>();
  const routes = new Map<string, Point[]>();
  let x = 0;
  let y = 0;
  let rowHeight = 0;
  for (const { result } of parts) {
    const w = result.width ?? 0;
    const h = result.height ?? 0;
    if (x > 0 && x + w > rowWidth) {
      x = 0;
      y += rowHeight + COMPONENT_GAP;
      rowHeight = 0;
    }
    const walk = (elkNodes: ElkNode[] | undefined, top: boolean) => {
      for (const n of elkNodes ?? []) {
        placements.set(n.id, {
          x: (n.x ?? 0) + (top ? x : 0),
          y: (n.y ?? 0) + (top ? y : 0),
          ...(top && frameIds.has(n.id) ? { width: n.width, height: n.height } : {}),
        });
        walk(n.children, false);
      }
    };
    walk(result.children, true);
    const collect = (n: ElkNode) => {
      for (const e of n.edges ?? []) {
        const sec = (e as { sections?: { startPoint: Point; endPoint: Point; bendPoints?: Point[] }[] }).sections?.[0];
        if (sec) {
          routes.set(
            e.id,
            [sec.startPoint, ...(sec.bendPoints ?? []), sec.endPoint].map((p) => ({ x: p.x + x, y: p.y + y })),
          );
        }
      }
      for (const c of n.children ?? []) collect(c);
    };
    collect(result);
    x += w + COMPONENT_GAP;
    rowHeight = Math.max(rowHeight, h);
  }
  return { placements, routes };
}
