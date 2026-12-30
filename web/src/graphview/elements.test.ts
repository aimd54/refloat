// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import type { Edge, Entity } from "../api";
import {
  DEFAULT_HIDDEN_KINDS,
  kindLabel,
  PROVENANCES,
  memberParents,
  nodeLabel,
  searchMatchIds,
  visibleIds,
} from "./elements";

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

function edge(id: string, src: string, dst: string, provenance = "observed", confidence = 1): Edge {
  return { id, src, dst, kind: "DEPENDS_ON", provenance, confidence };
}

function member(id: string, src: string, dst: string): Edge {
  return { id, src, dst, kind: "MEMBER_OF", provenance: "observed", confidence: 1 };
}

const nodes = [
  ent("c1", "Container", "engine/proj/app", { name: "app" }),
  ent("c2", "Container", "engine/proj/db", { name: "db" }),
  ent("v1", "Volume", "engine/vol/appdata", { name: "appdata" }),
  ent("s1", "BackupSnapshot", "restic/repo/abcd1234"),
];
const edges = [
  edge("e1", "c1", "c2", "inferred", 0.9),
  edge("e2", "c1", "v1", "observed", 1),
  edge("e3", "s1", "v1", "asserted", 1),
];

describe("nodeLabel", () => {
  it("prefers the name attribute", () => {
    expect(nodeLabel(nodes[0])).toBe("app");
  });
  it("falls back to the last natural-key segment", () => {
    expect(nodeLabel(nodes[3])).toBe("abcd1234");
  });
  it("truncates long labels", () => {
    const label = nodeLabel(ent("x", "Volume", "k", { name: "a".repeat(40) }));
    expect(label.length).toBe(24);
    expect(label.endsWith("…")).toBe(true);
  });
  it("labels endpoints with port and protocol", () => {
    const wildcard = ent("p1", "Endpoint", "engine/endpoint/*:8080/tcp", {
      host_ip: "0.0.0.0",
      host_port: 8080,
      proto: "tcp",
    });
    expect(nodeLabel(wildcard)).toBe(":8080/tcp");
    const bound = ent("p2", "Endpoint", "engine/endpoint/127.0.0.1:53/udp", {
      host_ip: "127.0.0.1",
      host_port: 53,
      proto: "udp",
    });
    expect(nodeLabel(bound)).toBe("127.0.0.1:53/udp");
  });
  it("labels bind mounts by path basename", () => {
    const bind = ent("b1", "BindMount", "engine/bind//srv/apps/gramps/data", {
      source: "/srv/apps/gramps/data",
    });
    expect(nodeLabel(bind)).toBe("data");
  });
});

describe("visibleIds", () => {
  const allKinds = new Set(["Container", "Volume", "BackupSnapshot"]);
  const allProv = new Set(PROVENANCES);

  it("shows everything with a permissive filter", () => {
    const { nodeIds, edgeIds } = visibleIds(nodes, edges, {
      kinds: allKinds,
      provenances: allProv,
      minConfidence: 0,
      hideIsolated: false,
    });
    expect(nodeIds.size).toBe(4);
    expect(edgeIds.size).toBe(3);
  });

  it("hides a node and takes its edges with it", () => {
    const { nodeIds, edgeIds } = visibleIds(nodes, edges, {
      kinds: new Set(["Container"]),
      provenances: allProv,
      minConfidence: 0,
      hideIsolated: false,
    });
    expect(nodeIds.has("v1")).toBe(false);
    expect(edgeIds.has("e2")).toBe(false); // c1→v1 lost its endpoint
    expect(edgeIds.has("e1")).toBe(true);
  });

  it("filters edges by provenance and confidence", () => {
    const byProv = visibleIds(nodes, edges, {
      kinds: allKinds,
      provenances: new Set(["observed"]),
      minConfidence: 0,
      hideIsolated: false,
    });
    expect([...byProv.edgeIds]).toEqual(["e2"]);

    const byConf = visibleIds(nodes, edges, {
      kinds: allKinds,
      provenances: allProv,
      minConfidence: 0.95,
      hideIsolated: false,
    });
    expect(byConf.edgeIds.has("e1")).toBe(false);
    expect(byConf.edgeIds.has("e2")).toBe(true);
  });

  it("hideIsolated drops floaters but keeps boxed and connected nodes", () => {
    const localNodes = [
      ent("c1", "Container", "engine/proj/app", { name: "app" }),
      ent("p1", "ComposeProject", "engine/compose/proj", { name: "proj" }),
      ent("v1", "Volume", "engine/vol/appdata", { name: "appdata" }),
      ent("dangling", "Volume", "engine/vol/393a67", { name: "393a67" }),
      ent("net", "Network", "engine/network/bridge", { name: "bridge" }),
    ];
    const localEdges = [member("m1", "c1", "p1"), edge("e1", "c1", "v1")];
    const { nodeIds } = visibleIds(localNodes, localEdges, {
      kinds: new Set(["Container", "ComposeProject", "Volume", "Network"]),
      provenances: new Set(PROVENANCES),
      minConfidence: 0,
      hideIsolated: true,
    });
    expect(nodeIds.has("c1")).toBe(true); // connected + boxed
    expect(nodeIds.has("p1")).toBe(true); // box with a member
    expect(nodeIds.has("v1")).toBe(true); // connected
    expect(nodeIds.has("dangling")).toBe(false); // floats
    expect(nodeIds.has("net")).toBe(false); // unused default network
  });
});

describe("memberParents", () => {
  const localNodes = [
    ent("c1", "Container", "engine/proj/app", { name: "app" }),
    ent("p1", "ComposeProject", "engine/compose/proj", { name: "proj" }),
  ];

  it("extracts MEMBER_OF as parent assignments", () => {
    expect(memberParents(localNodes, [member("m1", "c1", "p1")])).toEqual(new Map([["c1", "p1"]]));
  });

  it("ignores membership pointing at a missing parent", () => {
    expect(memberParents(localNodes.slice(0, 1), [member("m1", "c1", "ghost")]).size).toBe(0);
  });
});

describe("searchMatchIds", () => {
  it("returns null for a blank query", () => {
    expect(searchMatchIds(nodes, "")).toBeNull();
    expect(searchMatchIds(nodes, "   ")).toBeNull();
  });
  it("matches label, natural key, and kind, case-insensitively", () => {
    expect(searchMatchIds(nodes, "APP")).toEqual(new Set(["c1", "v1"]));
    expect(searchMatchIds(nodes, "restic")).toEqual(new Set(["s1"]));
    expect(searchMatchIds(nodes, "volume")).toEqual(new Set(["v1"]));
  });
});

describe("DEFAULT_HIDDEN_KINDS", () => {
  it("only hides snapshots", () => {
    expect(DEFAULT_HIDDEN_KINDS).toEqual(["BackupSnapshot"]);
  });
});

describe("kindLabel", () => {
  it("spells kinds as words", () => {
    expect(kindLabel("ComposeProject")).toBe("compose project");
    expect(kindLabel("BackupSnapshot")).toBe("backup snapshot");
    expect(kindLabel("Host")).toBe("host");
  });
});
