// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Whether a drill can use each runner, in words and as a state.

import { api, type RunnerCheck } from "./api";
import type { State } from "./state";

export interface RunnerStatusView {
  state: State;
  label: string;
  /** Follows the label; empty when there is nothing to add. */
  detail: string;
  /** The button that asks for another check. */
  action: string;
}

export function runnerStatusView(c: RunnerCheck | undefined, checking: boolean): RunnerStatusView {
  if (checking) return { state: "running", label: "Checking the runner", detail: "", action: "Checking" };
  switch (c?.state) {
    case "ok":
      return { state: "ok", label: "Engine answers", detail: engine(c), action: "Check again" };
    case "limited":
      return { state: "late", label: "Engine answers, with limits", detail: engine(c), action: "Check again" };
    case "failed":
      return { state: "failed", label: "Drills cannot use it", detail: engine(c), action: "Try again" };
    default:
      return { state: "unknown", label: "Not checked yet", detail: "", action: "Check now" };
  }
}

function engine(c: RunnerCheck): string {
  if (!c.engine) return c.state === "failed" ? "" : "version hidden by the proxy";
  const { version, os, arch } = c.engine;
  return [version && `Docker ${version}`, [os, arch].filter(Boolean).join("/")].filter(Boolean).join(", ");
}

/** The outcome belongs to an address: a runner added again under the
 *  same name starts unchecked. */
export const runnerCheckQuery = (name: string, host: string) => ({
  queryKey: ["runner-check", name, host],
  queryFn: () => api.checkRunner(name),
  retry: false,
  staleTime: 0,
});
