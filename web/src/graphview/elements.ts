// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Pure graph-payload logic shared by the card view: labels, filtering,
// and search. Plain data in, plain data out: no
// canvas dependency, so it unit-tests directly.

import type { Edge, Entity } from "../api";

// Kinds take no colour of their own: colour means state, and the one
// accent means flow (asserted edges, the selection). A card says its kind
// with an icon and a small uppercase label instead (see EntityCard.vue).

/** A kind as words: "ComposeProject" → "compose project". */
export function kindLabel(kind: string): string {
  return kind.replace(/([a-z0-9])([A-Z])/g, "$1 $2").toLowerCase();
}

// Snapshot nodes swamp the topology (one per restic snapshot), so their
// kind chip starts toggled off.
export const DEFAULT_HIDDEN_KINDS = ["BackupSnapshot"];

export function nodeLabel(e: Entity): string {
  const label = rawLabel(e).replace(/^\//, "");
  return label.length > 24 ? label.slice(0, 23) + "…" : label;
}

// Kind-aware short names: the generic last-segment fallback yields
// useless labels for endpoints ("tcp") and paths for bind mounts.
function rawLabel(e: Entity): string {
  const attrs = e.attrs ?? {};
  switch (e.kind) {
    case "Endpoint": {
      const port = attrs["host_port"];
      const proto = attrs["proto"];
      if (typeof port === "number" && typeof proto === "string") {
        const ip = attrs["host_ip"];
        const host = typeof ip === "string" && ip !== "" && ip !== "0.0.0.0" && ip !== "::" ? ip : "";
        return `${host}:${port}/${proto}`;
      }
      const [, ep] = e.natural_key.split("/endpoint/");
      return ep ?? e.natural_key;
    }
    case "BindMount": {
      const source = attrs["source"];
      return lastSegment(typeof source === "string" && source !== "" ? source : e.natural_key);
    }
    default: {
      const name = attrs["name"];
      return typeof name === "string" && name !== "" ? name : lastSegment(e.natural_key);
    }
  }
}

function lastSegment(key: string): string {
  const parts = key.split("/").filter((p) => p !== "");
  return parts.length > 0 ? parts[parts.length - 1] : key;
}

// MEMBER_OF is containment, not a dependency: containers belong to their
// compose project, snapshots to their repo. Rendered as compound
// parent/child boxes instead of edges.
export function memberParents(nodes: Entity[], edges: Edge[]): Map<string, string> {
  const ids = new Set(nodes.map((n) => n.id));
  const parents = new Map<string, string>();
  for (const e of edges) {
    if (e.kind === "MEMBER_OF" && ids.has(e.src) && ids.has(e.dst) && !parents.has(e.src)) {
      parents.set(e.src, e.dst);
    }
  }
  return parents;
}

export interface GraphFilter {
  kinds: Set<string>; // node kinds to show
  provenances: Set<string>; // edge provenances to show
  minConfidence: number;
  hideIsolated: boolean; // drop nodes that would float unconnected
}

// Which elements survive the current filter. Hidden nodes take their
// edges with them; edges additionally answer to provenance + confidence.
// With hideIsolated, a node also needs a surviving edge or a place in a
// compound box (parent or child): dangling volumes and unused default
// networks are the usual casualties.
export function visibleIds(
  nodes: Entity[],
  edges: Edge[],
  f: GraphFilter,
): { nodeIds: Set<string>; edgeIds: Set<string> } {
  const nodeIds = new Set<string>();
  for (const n of nodes) {
    if (f.kinds.has(n.kind)) nodeIds.add(n.id);
  }
  const edgeIds = new Set<string>();
  const connected = new Set<string>();
  for (const e of edges) {
    if (e.kind === "MEMBER_OF") continue; // not rendered; containment instead
    if (!nodeIds.has(e.src) || !nodeIds.has(e.dst)) continue;
    if (!f.provenances.has(e.provenance)) continue;
    if (e.confidence < f.minConfidence) continue;
    edgeIds.add(e.id);
    connected.add(e.src);
    connected.add(e.dst);
  }
  if (f.hideIsolated) {
    const parents = memberParents(nodes, edges);
    const hasChildren = new Set(parents.values());
    for (const id of [...nodeIds]) {
      if (!connected.has(id) && !parents.has(id) && !hasChildren.has(id)) {
        nodeIds.delete(id);
      }
    }
  }
  return { nodeIds, edgeIds };
}

// Substring search over label + natural key + kind. Returns null when the
// query is blank (no active search), so the view can clear the dimming.
export function searchMatchIds(nodes: Entity[], query: string): Set<string> | null {
  const q = query.trim().toLowerCase();
  if (q === "") return null;
  const out = new Set<string>();
  for (const n of nodes) {
    if (
      nodeLabel(n).toLowerCase().includes(q) ||
      n.natural_key.toLowerCase().includes(q) ||
      n.kind.toLowerCase().includes(q)
    ) {
      out.add(n.id);
    }
  }
  return out;
}
export const PROVENANCES = ["observed", "inferred", "asserted"];
