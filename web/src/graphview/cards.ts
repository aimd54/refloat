// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Per-kind card content: which facts a node card shows and what its
// status LED means. Pure attr-reading logic, no rendering.

import type { Entity } from "../api";

export interface Fact {
  label: string;
  value: string;
}

export type Led = "green" | "amber" | "gray" | null;

function str(attrs: Record<string, unknown>, key: string): string {
  const v = attrs[key];
  if (typeof v === "string") return v;
  if (typeof v === "number" || typeof v === "boolean") return String(v);
  return "";
}

function basename(path: string): string {
  const parts = path.split("/").filter((p) => p !== "");
  return parts.length > 0 ? parts[parts.length - 1] : path;
}

// Live container state → LED. Green means running and healthy (or no
// healthcheck to contradict it); amber is running-but-suspect; gray is
// not running. Non-container kinds carry no LED.
export function statusLed(e: Entity): Led {
  if (e.kind !== "Container") return null;
  const attrs = e.attrs ?? {};
  const state = str(attrs, "state").toLowerCase();
  const health = str(attrs, "health").toLowerCase();
  if (state === "running") {
    if (health === "unhealthy" || health === "starting") return "amber";
    return "green";
  }
  if (state === "restarting") return "amber";
  return "gray";
}

const MAX_FACT = 30;

function fact(label: string, value: string): Fact {
  const v = value.length > MAX_FACT ? value.slice(0, MAX_FACT - 1) + "…" : value;
  return { label, value: v };
}

// The two or three facts worth canvas space per kind; everything else
// stays in the selection panel.
export function cardFacts(e: Entity): Fact[] {
  const attrs = e.attrs ?? {};
  const out: Fact[] = [];
  switch (e.kind) {
    case "Container": {
      const state = str(attrs, "state");
      const health = str(attrs, "health");
      if (state) out.push(fact("state", health ? `${state} · ${health}` : state));
      const image = str(attrs, "image");
      if (image) out.push(fact("image", basename(image)));
      break;
    }
    case "Endpoint": {
      const port = str(attrs, "host_port");
      const proto = str(attrs, "proto");
      const ip = str(attrs, "host_ip");
      const host = ip !== "" && ip !== "0.0.0.0" && ip !== "::" ? ip : "*";
      if (port) out.push(fact("binds", `${host}:${port}/${proto}`));
      const cport = str(attrs, "container_port");
      if (cport) out.push(fact("container", cport));
      break;
    }
    case "Volume": {
      const driver = str(attrs, "driver");
      if (driver) out.push(fact("driver", driver));
      const mp = str(attrs, "mountpoint");
      if (mp) out.push(fact("path", basename(mp)));
      break;
    }
    case "BindMount": {
      const source = str(attrs, "source");
      if (source) out.push(fact("source", source));
      break;
    }
    case "Network": {
      const driver = str(attrs, "driver");
      if (driver) out.push(fact("driver", driver));
      if (attrs["internal"] === true) out.push(fact("scope", "internal"));
      break;
    }
    case "BackupRepo": {
      const uri = str(attrs, "uri");
      if (uri) out.push(fact("uri", uri));
      const count = str(attrs, "snapshot_count");
      if (count) out.push(fact("snapshots", count));
      break;
    }
    case "BackupSnapshot": {
      const time = str(attrs, "time");
      if (time) out.push(fact("taken", time.slice(0, 16).replace("T", " ")));
      break;
    }
    case "Host": {
      const version = str(attrs, "server_version");
      if (version) out.push(fact("engine", version));
      const os = str(attrs, "os");
      if (os) out.push(fact("os", os));
      break;
    }
  }
  return out;
}
