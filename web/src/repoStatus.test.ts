// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { describe, expect, it } from "vitest";
import { createSSRApp } from "vue";
import { renderToString } from "vue/server-renderer";
import type { BackupRepo, RepoStatus as Status } from "./api";
import RepoStatus from "./components/RepoStatus.vue";
import { reposRefetch, repoStatusView } from "./repoStatus";
import { invalidations } from "./sse";

const repo = (status: Status): BackupRepo => ({
  id: "r1",
  kind: "restic",
  uri: "/backups/restic",
  created_at: "2026-01-01T00:00:00Z",
  status,
});

const render = (status: Status) =>
  renderToString(createSSRApp(RepoStatus, { repo: repo(status) }).use(VueQueryPlugin, { queryClient: new QueryClient() }));

describe("RepoStatus", () => {
  it("shows a read in flight, never as fine", async () => {
    const html = await render({ state: "pending" });
    expect(html).toContain("Reading the repository");
    expect(html).toContain('data-glyph="running"');
    expect(html).toContain('aria-disabled="true"');
    expect(html).not.toContain('data-glyph="ok"');
  });

  it("shows the tool's error in an announced region and offers to try again", async () => {
    const html = await render({ state: "failed", error: "wrong password or no key found", checked_at: "2026-01-01T00:00:00Z" });
    expect(html).toMatch(/role="status"[^]*Could not be read[^]*wrong password or no key found[^]*<button/);
    expect(html).toContain('data-glyph="failed"');
    expect(html).toContain('aria-label="Try again: /backups/restic"');
    expect(html).toContain('aria-disabled="false"');
    expect(html).toContain("Last checked");
  });

  it("shows the number of snapshots of a readable repository", async () => {
    const html = await render({ state: "ok", snapshots: 12 });
    expect(html).toContain('data-glyph="ok"');
    expect(html).toContain("12 snapshots");
  });

  it("says that a repository was never read", async () => {
    const html = await render({ state: "unchecked" });
    expect(html).toContain("Not checked yet");
    expect(html).toContain('data-glyph="unknown"');
  });
});

describe("repoStatusView", () => {
  it("words the snapshot count", () => {
    const detail = (snapshots: number, partial?: boolean) => repoStatusView({ state: "ok", snapshots, partial }).detail;
    expect(detail(0)).toBe("no snapshots yet");
    expect(detail(1)).toBe("1 snapshot");
    expect(detail(50, true)).toBe("50 snapshots or more");
  });

  it("tells when the newest backups did not finish", () => {
    const detail = (snapshots: number, unfinished: number) => repoStatusView({ state: "ok", snapshots, unfinished }).detail;
    expect(detail(12, 2)).toBe("12 snapshots; the 2 newest backups are unfinished and not counted");
    expect(detail(0, 1)).toBe("no full snapshot; the newest backup is unfinished and not counted");
    expect(detail(12, 0)).toBe("12 snapshots");
  });
});

describe("refreshing the list", () => {
  it("asks again only while a read is awaited", () => {
    expect(reposRefetch([repo({ state: "ok", snapshots: 1 }), repo({ state: "pending" })])).toBe(1500);
    expect(reposRefetch([repo({ state: "failed", error: "x" })])).toBe(false);
    expect(reposRefetch(undefined)).toBe(false);
  });
  it("follows the collector's runs", () => {
    expect(invalidations["collector.finished"]).toContainEqual(["repos"]);
  });
});
