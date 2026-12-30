// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { onBeforeUnmount, reactive, readonly } from "vue";
import { useQueryClient, type QueryClient } from "@tanstack/vue-query";

// Live updates: the backend publishes domain events over SSE; rather
// than duplicating state, each event just invalidates the queries it
// touches and vue-query refetches. One connection is shared by every
// component that asks for it, and closed when the last one unmounts.
export const invalidations: Record<string, string[][]> = {
  "collector.finished": [["services"], ["collectors"], ["repos"], ["graph"], ["timeline"]],
  "mapping.updated": [["services"], ["triage"], ["timeline"]],
  "triage.decided": [["services"], ["triage"]],
  "service.updated": [["services"]],
  "drill.started": [["drill-runs"]],
  "drill.finished": [["drill-runs"], ["drills"], ["services"]],
  "runbook.exported": [["runbook-exports"]],
  "notification.sent": [["notifications"]],
};

export type LiveStatus = "connecting" | "live" | "reconnecting";

const state = reactive({
  status: "connecting" as LiveStatus,
  /** When the connection last opened or carried an event. */
  receivedAt: null as Date | null,
  /** Bumped per event, so the live dot can beat once for each. */
  beats: 0,
});

/** The shared connection's state, for the live indicator. */
export const live = readonly(state);

let es: EventSource | null = null;
let users = 0;

function open(qc: QueryClient) {
  es = new EventSource("/api/v1/events");
  es.onopen = () => {
    state.status = "live";
    state.receivedAt = new Date();
  };
  // EventSource reconnects by itself; the indicator only says so.
  es.onerror = () => {
    state.status = "reconnecting";
  };
  for (const [event, keys] of Object.entries(invalidations)) {
    es.addEventListener(event, () => {
      state.status = "live";
      state.receivedAt = new Date();
      state.beats++;
      for (const key of keys) qc.invalidateQueries({ queryKey: key });
    });
  }
}

export function useEvents() {
  const qc = useQueryClient();
  if (users++ === 0) open(qc);
  onBeforeUnmount(() => {
    if (--users === 0) {
      es?.close();
      es = null;
      state.status = "connecting";
    }
  });
}
