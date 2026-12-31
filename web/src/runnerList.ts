// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// The drill runners in the settings, and the changes to them.

import { useMutation, useQueryClient } from "@tanstack/vue-query";
import { computed, ref } from "vue";
import { api } from "./api";
import { runnerCheckQuery } from "./runnerStatus";

export interface RunnerProfile {
  name: string;
  docker_host: string;
}

type Settings = Record<string, unknown>;

/** The list is what the server holds: a change shows once it is saved. */
export function useRunnerList(settings: { readonly value: Settings | undefined }) {
  const qc = useQueryClient();
  const profiles = computed(
    () => (settings.value?.["drill.runners"] as { profiles?: RunnerProfile[] } | undefined)?.profiles ?? [],
  );
  const name = ref("");
  const host = ref("");
  const message = ref("");

  const save = useMutation({
    mutationFn: (change: { next: RunnerProfile[]; added?: RunnerProfile }) =>
      api.putSetting("drill.runners", { profiles: change.next }),
    onSuccess: (_data, { next, added }) => {
      message.value = "";
      if (added) {
        name.value = "";
        host.value = "";
        void qc.prefetchQuery(runnerCheckQuery(added.name, added.docker_host));
      }
      qc.setQueryData<Settings>(["settings"], (s) => ({ ...s, "drill.runners": { profiles: next } }));
      void qc.invalidateQueries({ queryKey: ["settings"] });
      void qc.invalidateQueries({ queryKey: ["drill-runners"] });
    },
    onError: (e) => (message.value = e instanceof Error ? e.message : "Failed."),
  });

  function add() {
    const added = { name: name.value.trim(), docker_host: host.value.trim() };
    if (save.isPending.value || added.name === "" || added.docker_host === "") return;
    if (added.name === "local" || profiles.value.some((p) => p.name === added.name)) {
      message.value = "That runner name is already taken.";
      return;
    }
    save.mutate({ next: [...profiles.value, added], added });
  }
  function remove(index: number) {
    if (save.isPending.value) return;
    save.mutate({ next: profiles.value.filter((_, i) => i !== index) });
  }
  return { profiles, name, host, message, saving: save.isPending, add, remove };
}
