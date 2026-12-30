// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import type { Edge, Entity } from "../api";
import { toFlow } from "./flow";
import { CARD_WIDTH, HUB_DEGREE, cardHeight, hubIds, layoutGraph } from "./layout";

function ent(id: string, kind: string, attrs: Record<string, unknown> = {}): Entity {
  return {
    id,
    kind,
    natural_key: id,
    source: "docker:demo",
    attrs,
    first_seen: "2026-01-01T00:00:00Z",
    last_seen: "2026-01-01T00:00:00Z",
  };
}

function edge(id: string, src: string, dst: string, kind = "DEPENDS_ON"): Edge {
  return { id, src, dst, kind, provenance: "observed", confidence: 1 };
}

// elkjs is pure JS, so the layout runs for real in the test.
describe("layoutGraph", () => {
  const nodes = [
    ent("c1", "Container", { name: "app", state: "running", image: "app:1" }),
    ent("c2", "Container", { name: "db", state: "running" }),
    ent("p1", "ComposeProject", { name: "proj" }),
    ent("v1", "Volume", { name: "data", driver: "local" }),
  ];
  const edges = [
    edge("m1", "c1", "p1", "MEMBER_OF"),
    edge("m2", "c2", "p1", "MEMBER_OF"),
    edge("e1", "c1", "c2"),
    edge("e2", "c1", "v1", "MOUNTS"),
  ];

  it("places every node with finite coordinates and sizes frames", async () => {
    const { nodes: fn, edges: fe } = toFlow(nodes, edges);
    const { placements: placed } = await layoutGraph(fn, fe);

    expect(placed.size).toBe(4);
    for (const p of placed.values()) {
      expect(Number.isFinite(p.x)).toBe(true);
      expect(Number.isFinite(p.y)).toBe(true);
    }
    const frame = placed.get("p1")!;
    expect(frame.width).toBeGreaterThanOrEqual(CARD_WIDTH);
    expect(frame.height).toBeGreaterThanOrEqual(cardHeight(0));
    // Children are positioned relative to the frame, inside its padding.
    for (const child of ["c1", "c2"]) {
      const p = placed.get(child)!;
      expect(p.x).toBeGreaterThan(0);
      expect(p.y).toBeGreaterThan(0);
      expect(p.x + CARD_WIDTH).toBeLessThanOrEqual(frame.width!);
      expect(p.y).toBeLessThanOrEqual(frame.height!);
    }
  });

  it("separates non-overlapping top-level nodes", async () => {
    const local = [ent("a", "Volume", { name: "a" }), ent("b", "Volume", { name: "b" })];
    const { placements: placed } = await layoutGraph(toFlow(local, []).nodes, []);
    const a = placed.get("a")!;
    const b = placed.get("b")!;
    const apart =
      Math.abs(a.x - b.x) >= CARD_WIDTH || Math.abs(a.y - b.y) >= cardHeight(0);
    expect(apart).toBe(true);
  });

  it("routes every edge from its source card to its target card", async () => {
    const { nodes: fn, edges: fe } = toFlow(nodes, edges);
    const { placements, routes } = await layoutGraph(fn, fe);
    const abs = (id: string) => {
      const p = placements.get(id)!;
      const parent = fn.find((n) => n.id === id)?.parentNode;
      const off = parent ? placements.get(parent)! : { x: 0, y: 0 };
      return { x: p.x + off.x, y: p.y + off.y };
    };
    for (const e of fe) {
      const pts = routes.get(e.id);
      expect(pts, e.id).toBeDefined();
      expect(pts!.length).toBeGreaterThanOrEqual(2);
      const start = pts![0];
      const end = pts![pts!.length - 1];
      const src = abs(e.source);
      const dst = abs(e.target);
      // Left to right: leave the source's right side, enter the target's left.
      expect(Math.abs(start.x - (src.x + CARD_WIDTH))).toBeLessThan(1);
      expect(Math.abs(end.x - dst.x)).toBeLessThan(1);
      // Orthogonal: every segment is horizontal or vertical.
      for (let i = 1; i < pts!.length; i++) {
        const dx = Math.abs(pts![i].x - pts![i - 1].x);
        const dy = Math.abs(pts![i].y - pts![i - 1].y);
        expect(Math.min(dx, dy)).toBeLessThan(0.5);
      }
    }
  });

  it("lays hubs out without their edges, so services pack side by side", async () => {
    const host = ent("h", "Host", { name: "lab-host" });
    const apps = Array.from({ length: HUB_DEGREE }, (_, i) => ent(`a${i}`, "Container", { name: `app${i}` }));
    // Each app mounts three volumes, so each service is a block of four.
    const vols = apps.flatMap((_, i) => [0, 1, 2].map((j) => ent(`v${i}-${j}`, "Volume", { name: `vol${i}-${j}` })));
    const es = [
      ...apps.map((a) => edge(`r${a.id}`, a.id, "h", "RUNS_ON")),
      ...apps.flatMap((a, i) => [0, 1, 2].map((j) => edge(`m${i}-${j}`, a.id, `v${i}-${j}`, "MOUNTS"))),
    ];
    const { nodes: fn, edges: fe } = toFlow([host, ...apps, ...vols], es);
    expect([...hubIds(fn, fe)]).toEqual(["h"]);
    const { placements, routes } = await layoutGraph(fn, fe);
    // The hub's edges get no route; the others do.
    expect(routes.has("ra0")).toBe(false);
    expect(routes.has("m0-0")).toBe(true);
    expect(placements.has("h")).toBe(true);
    // Without the hub pulling them into one column, the pairs pack into rows.
    const xs = new Set(apps.map((a) => Math.round(placements.get(a.id)!.x)));
    expect(xs.size).toBeGreaterThan(1);
  });

  it("gives a frame with no members shown a size of its own", async () => {
    const repo = ent("r", "BackupRepo", { name: "repo" });
    const snap = ent("s", "BackupSnapshot", {});
    const { nodes: fn } = toFlow([repo, snap], [edge("ms", "s", "r", "MEMBER_OF")]);
    // The snapshot kind is hidden: lay out the frame alone.
    const { placements } = await layoutGraph(fn.filter((n) => n.id === "r"), []);
    const frame = placements.get("r")!;
    expect(frame.width).toBeGreaterThan(0);
    expect(frame.height).toBeGreaterThan(0);
  });

  it("does not count a card's own many edges as a hub", async () => {
    const app = ent("a", "Container", { name: "app" });
    const mounts = Array.from({ length: HUB_DEGREE + 2 }, (_, i) => ent(`b${i}`, "BindMount", { source: `/srv/${i}` }));
    const { nodes: fn, edges: fe } = toFlow(
      [app, ...mounts],
      mounts.map((m) => edge(`e${m.id}`, "a", m.id, "MOUNTS")),
    );
    expect(hubIds(fn, fe).size).toBe(0);
  });
});
