// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createSSRApp } from "vue";
import { renderToString } from "vue/server-renderer";
import type { RunnerCheck } from "./api";
import RunnerStatus from "./components/RunnerStatus.vue";
import { runnerCheckQuery, runnerStatusView } from "./runnerStatus";

const at = "2026-01-01T00:00:00Z";
const host = "tcp://192.0.2.50:2375";
const engine = { version: "28.3.2", os: "linux", arch: "arm64" };

afterEach(() => vi.unstubAllGlobals());

function render(check?: RunnerCheck, checkedHost = host) {
  const queryClient = new QueryClient();
  if (check) queryClient.setQueryData(runnerCheckQuery("drill-box", checkedHost).queryKey, check);
  return renderToString(createSSRApp(RunnerStatus, { name: "drill-box", host }).use(VueQueryPlugin, { queryClient }));
}

describe("RunnerStatus", () => {
  it("contacts nothing before a check is asked for", async () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    const html = await render();
    expect(html).toContain("Not checked yet");
    expect(html).toContain('data-glyph="unknown"');
    expect(html).toContain('aria-label="Check now: drill-box"');
    expect(fetch).not.toHaveBeenCalled();
  });

  it("shows the engine and what was not tested", async () => {
    const html = await render({ state: "ok", engine, checked_at: at });
    expect(html).toContain('data-glyph="ok"');
    expect(html).toContain("Docker 28.3.2, linux/arm64");
    expect(html).toContain("Not tested: creating containers");
    expect(html).toContain("Last checked");
  });

  it("shows what to correct in an announced region and offers to try again", async () => {
    const html = await render({ state: "failed", error: "Set POST=1 on the drill proxy.", engine, checked_at: at });
    expect(html).toMatch(/role="status"[^]*Drills cannot use it[^]*Set POST=1 on the drill proxy\.[^]*<button/);
    expect(html).toContain('data-glyph="failed"');
    expect(html).toContain('aria-label="Try again: drill-box"');
    expect(html).not.toContain("Not tested");
  });

  it("does not show the outcome of another address", async () => {
    const html = await render({ state: "ok", engine, checked_at: at }, "tcp://192.0.2.99:2375");
    expect(html).toContain("Not checked yet");
  });
});

describe("runnerStatusView", () => {
  it("words each state", () => {
    expect(runnerStatusView(undefined, true)).toMatchObject({ state: "running", label: "Checking the runner" });
    expect(runnerStatusView({ state: "limited", engine, checked_at: at }, false).state).toBe("late");
    expect(runnerStatusView({ state: "ok", checked_at: at }, false).detail).toBe("version hidden by the proxy");
    expect(runnerStatusView({ state: "ok", engine: { ...engine, version: "" }, checked_at: at }, false).detail).toBe("linux/arm64");
  });
});

describe("runnerCheckQuery", () => {
  it("asks for the runner by name", async () => {
    const fetch = vi.fn(async () => new Response(JSON.stringify({ state: "ok", checked_at: at })));
    vi.stubGlobal("fetch", fetch);
    await runnerCheckQuery("drill box/1", host).queryFn();
    expect(fetch).toHaveBeenCalledWith("/api/v1/drill-runners/drill%20box%2F1/check", expect.objectContaining({ method: "POST" }));
  });
});
