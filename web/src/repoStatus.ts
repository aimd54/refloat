// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Whether each backup repository can be read, in words and as a state.

import { api, type BackupRepo, type RepoStatus } from "./api";
import type { State } from "./state";

export interface RepoStatusView {
  state: State;
  label: string;
  /** Follows the label; empty when there is nothing to add. */
  detail: string;
  /** The button that asks for another read. */
  action: string;
}

export function repoStatusView(s: RepoStatus): RepoStatusView {
  switch (s.state) {
    case "ok":
      return { state: "ok", label: "Readable", detail: snapshotDetail(s), action: "Check again" };
    case "failed":
      return { state: "failed", label: "Could not be read", detail: "", action: "Try again" };
    case "pending":
      return { state: "running", label: "Reading the repository", detail: "", action: "Reading" };
    default:
      return { state: "unknown", label: "Not checked yet", detail: "", action: "Check now" };
  }
}

function snapshotDetail(s: RepoStatus): string {
  if (!s.unfinished) return snapshotCount(s);
  const last = s.unfinished === 1 ? "the newest backup is" : `the ${s.unfinished} newest backups are`;
  return `${s.snapshots ? snapshotCount(s) : "no full snapshot"}; ${last} unfinished and not counted`;
}

function snapshotCount(s: RepoStatus): string {
  const n = s.snapshots ?? 0;
  if (n === 0) return "no snapshots yet";
  if (s.partial) return `${n} snapshots or more`;
  return n === 1 ? "1 snapshot" : `${n} snapshots`;
}

/** How long to wait before asking again: only while a read is awaited. */
export function reposRefetch(repos: BackupRepo[] | undefined): number | false {
  return repos?.some((r) => r.status.state === "pending") ? 1500 : false;
}

export const reposQuery = {
  queryKey: ["repos"],
  queryFn: api.repos,
  refetchInterval: (query: { state: { data?: BackupRepo[] } }) => reposRefetch(query.state.data),
};
