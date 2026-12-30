// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import type { Edge, Entity } from "../api";
import { ASSERTED_STROKE, EDGE_STROKE, toFlow } from "./flow";

function ent(id: string, kind: string, naturalKey: string, attrs: Record<string, unknown> = {}): Entity {
  return {
    id,
    kind,
    natural_key: naturalKey,
    source: "docker:demo",
    attrs,
    first_seen: "2026-01-01T00:00:00Z",
    last_seen: "2026-01-01T00:00:00Z",
  };
}

function edge(
  id: string,
  src: string,
  dst: string,
  kind = "DEPENDS_ON",
  provenance = "observed",
  confidence = 1,
): Edge {
  return { id, src, dst, kind, provenance, confidence };
}

const nodes = [
  ent("c1", "Container", "engine/proj/app", { name: "app", state: "running" }),
  ent("c2", "Container", "engine/proj/db", { name: "db", state: "exited" }),
  ent("p1", "ComposeProject", "engine/compose/proj", { name: "proj" }),
  ent("v1", "Volume", "engine/vol/appdata", { name: "appdata" }),
];
const edges = [
  edge("m1", "c1", "p1", "MEMBER_OF"),
  edge("m2", "c2", "p1", "MEMBER_OF"),
  edge("e1", "c1", "c2", "DEPENDS_ON", "inferred", 0.9),
  edge("e2", "c1", "v1", "MOUNTS", "observed", 1),
  edge("e3", "c1", "v1", "DEPENDS_ON", "asserted", 1),
];

describe("toFlow", () => {
  const { nodes: fn, edges: fe } = toFlow(nodes, edges);

  it("renders MEMBER_OF as parent frames, never as edges", () => {
    const p1 = fn.find((n) => n.id === "p1")!;
    expect(p1.type).toBe("frame");
    expect(fn.find((n) => n.id === "c1")!.parentNode).toBe("p1");
    expect(fn.find((n) => n.id === "v1")!.parentNode).toBeUndefined();
    expect(fe.find((e) => e.id === "m1")).toBeUndefined();
  });

  it("orders frames before their children", () => {
    const frameIdx = fn.findIndex((n) => n.id === "p1");
    const childIdx = fn.findIndex((n) => n.id === "c1");
    expect(frameIdx).toBeLessThan(childIdx);
  });

  it("fills card data: label, facts, led", () => {
    const c1 = fn.find((n) => n.id === "c1")!;
    expect(c1.data!.label).toBe("app");
    expect(c1.data!.led).toBe("green");
    expect(c1.data!.facts.length).toBeGreaterThan(0);
    expect(fn.find((n) => n.id === "c2")!.data!.led).toBe("gray");
  });

  it("styles edges by provenance and confidence", () => {
    const inferred = fe.find((e) => e.id === "e1")!;
    expect(inferred.class).toBe("prov-inferred");
    const asserted = fe.find((e) => e.id === "e3")!;
    expect((asserted.style as Record<string, unknown>).stroke).toBe(ASSERTED_STROKE);
    expect((inferred.style as Record<string, unknown>).stroke).toBe(EDGE_STROKE);
    const w1 = (inferred.style as Record<string, number>).strokeWidth;
    const w2 = (fe.find((e) => e.id === "e2")!.style as Record<string, number>).strokeWidth;
    expect(w2).toBeGreaterThan(w1);
    expect(inferred.label).toBe("DEPENDS_ON");
  });

  it("drops edges with a missing endpoint", () => {
    const { edges: dangling } = toFlow(nodes, [edge("dx", "c1", "ghost")]);
    expect(dangling).toHaveLength(0);
  });

  it("does not parent into non-frame kinds", () => {
    // MEMBER_OF pointing at a kind that is not a frame (defensive).
    const local = [ent("a", "Container", "k1", {}), ent("b", "Volume", "k2", {})];
    const { nodes: out } = toFlow(local, [edge("m", "a", "b", "MEMBER_OF")]);
    expect(out.find((n) => n.id === "a")!.parentNode).toBeUndefined();
    expect(out.find((n) => n.id === "b")!.type).toBe("entity");
  });
});
