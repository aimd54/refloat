// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createSSRApp, shallowRef } from "vue";
import { useRunnerList } from "./runnerList";

const a = { name: "a", docker_host: "tcp://bob:[REDACTED]@h:1" };
const b = { name: "b", docker_host: "tcp://h:2" };

afterEach(() => vi.unstubAllGlobals());

/** The list over a server that answers each save with the next response. */
function setup(profiles: unknown[], ...answers: Response[]) {
  const saved: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    if (init?.method !== "PUT") return new Response("{}");
    expect(url).toBe("/api/v1/settings/drill.runners");
    saved.push(JSON.parse(String(init.body)).profiles);
    return answers.shift()!;
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const settings = shallowRef<Record<string, unknown> | undefined>({ "drill.runners": { profiles } });
  queryClient.setQueryData(["settings"], settings.value);
  queryClient.getQueryCache().subscribe(() => (settings.value = queryClient.getQueryData(["settings"])));
  const list = createSSRApp({}).use(VueQueryPlugin, { queryClient }).runWithContext(() => useRunnerList(settings));
  return { list, saved };
}
const ok = () => new Response('{"status":"ok"}');
const refused = () => new Response('{"error":{"code":"bad_request","message":"runner 2: no port"}}', { status: 400 });

describe("useRunnerList", () => {
  it("does not list a runner whose save fails, and keeps what was typed", async () => {
    const { list, saved } = setup([a], refused(), ok());
    list.name.value = "b";
    list.host.value = "tcp://h";
    list.add();
    await vi.waitFor(() => expect(list.message.value).toBe("runner 2: no port"));
    expect(list.profiles.value).toEqual([a]);
    expect([list.name.value, list.host.value]).toEqual(["b", "tcp://h"]);

    list.host.value = " tcp://h:2 ";
    list.add();
    await vi.waitFor(() => expect(list.profiles.value).toEqual([a, b]));
    expect(list.message.value).toBe("");
    expect([list.name.value, list.host.value]).toEqual(["", ""]);
    expect(saved[1]).toEqual([a, b]);
  });

  it("keeps a runner whose removal fails", async () => {
    const { list, saved } = setup([a, b], refused(), ok());
    list.remove(0);
    await vi.waitFor(() => expect(list.message.value).not.toBe(""));
    expect(list.profiles.value).toEqual([a, b]);
    list.remove(0);
    await vi.waitFor(() => expect(list.profiles.value).toEqual([b]));
    expect(saved).toEqual([[b], [b]]);
  });

  it("saves one change at a time", async () => {
    const { list, saved } = setup([a, b], ok(), ok());
    list.remove(1);
    list.remove(0);
    await vi.waitFor(() => expect(list.profiles.value).toEqual([a]));
    expect(saved).toEqual([[a]]);
  });

  it("removes one of two runners with the same name", async () => {
    const { list, saved } = setup([b, { ...b, docker_host: "x" }], ok());
    list.remove(1);
    await vi.waitFor(() => expect(saved).toEqual([[b]]));
  });

  it("refuses a name in use without a request", () => {
    const { list, saved } = setup([b]);
    for (const name of ["b", "local"]) {
      list.name.value = name;
      list.host.value = "tcp://h:3";
      list.message.value = "";
      list.add();
      expect(list.message.value).toBe("That runner name is already taken.");
    }
    expect(saved).toEqual([]);
  });
});
