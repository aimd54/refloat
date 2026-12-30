// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import type { Entity } from "../api";
import { cardFacts, statusLed } from "./cards";

function ent(kind: string, attrs: Record<string, unknown>): Entity {
  return {
    id: "x",
    kind,
    natural_key: "k",
    source: "docker:demo",
    attrs,
    first_seen: "2026-01-01T00:00:00Z",
    last_seen: "2026-01-01T00:00:00Z",
  };
}

describe("statusLed", () => {
  it("maps container state and health to a LED", () => {
    expect(statusLed(ent("Container", { state: "running", health: "" }))).toBe("green");
    expect(statusLed(ent("Container", { state: "running", health: "healthy" }))).toBe("green");
    expect(statusLed(ent("Container", { state: "running", health: "unhealthy" }))).toBe("amber");
    expect(statusLed(ent("Container", { state: "running", health: "starting" }))).toBe("amber");
    expect(statusLed(ent("Container", { state: "restarting" }))).toBe("amber");
    expect(statusLed(ent("Container", { state: "exited" }))).toBe("gray");
    expect(statusLed(ent("Container", {}))).toBe("gray");
  });
  it("gives non-containers no LED", () => {
    expect(statusLed(ent("Volume", { state: "running" }))).toBeNull();
  });
});

describe("cardFacts", () => {
  it("shows container state, health, and image basename", () => {
    const facts = cardFacts(
      ent("Container", {
        state: "running",
        health: "healthy",
        image: "lscr.io/linuxserver/socket-proxy:latest",
      }),
    );
    expect(facts).toEqual([
      { label: "state", value: "running · healthy" },
      { label: "image", value: "socket-proxy:latest" },
    ]);
  });

  it("shows endpoint bindings with wildcard host", () => {
    const facts = cardFacts(
      ent("Endpoint", { host_ip: "0.0.0.0", host_port: 8080, proto: "tcp", container_port: 80 }),
    );
    expect(facts[0]).toEqual({ label: "binds", value: "*:8080/tcp" });
    expect(facts[1]).toEqual({ label: "container", value: "80" });
  });

  it("shows repo uri and snapshot count", () => {
    const facts = cardFacts(ent("BackupRepo", { uri: "/backups/repo", snapshot_count: 12 }));
    expect(facts).toEqual([
      { label: "uri", value: "/backups/repo" },
      { label: "snapshots", value: "12" },
    ]);
  });

  it("truncates long values", () => {
    const facts = cardFacts(ent("BindMount", { source: "/srv/" + "a".repeat(60) }));
    expect(facts[0].value.length).toBeLessThanOrEqual(30);
    expect(facts[0].value.endsWith("…")).toBe(true);
  });

  it("yields nothing for unknown kinds or empty attrs", () => {
    expect(cardFacts(ent("Mystery", { foo: "bar" }))).toEqual([]);
    expect(cardFacts(ent("Volume", {}))).toEqual([]);
  });
});
