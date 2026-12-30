<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { ref } from "vue";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { Check, X } from "lucide-vue-next";
import { api, repoAddress } from "../api";
import SectionCard from "../components/SectionCard.vue";
import StateGlyph from "../components/StateGlyph.vue";

const qc = useQueryClient();

const { data: items, isLoading } = useQuery({ queryKey: ["triage"], queryFn: api.triage });
const { data: services } = useQuery({ queryKey: ["services"], queryFn: api.services });
const { data: repos } = useQuery({ queryKey: ["repos"], queryFn: api.repos });

const decide = useMutation({
  mutationFn: ({ id, decision }: { id: string; decision: "confirm" | "reject" }) => api.decide(id, decision),
  onSuccess: () => {
    qc.invalidateQueries({ queryKey: ["triage"] });
    qc.invalidateQueries({ queryKey: ["services"] });
  },
});

// Manual mapping form.
const manualService = ref("");
const manualRepo = ref("");
const manualPath = ref("");
const manualMsg = ref("");
const createManual = useMutation({
  mutationFn: () => api.createMapping(manualService.value, manualRepo.value, manualPath.value),
  onSuccess: () => {
    manualMsg.value = "Mapping created.";
    manualPath.value = "";
    qc.invalidateQueries({ queryKey: ["services"] });
  },
  onError: (e) => {
    manualMsg.value = e instanceof Error ? e.message : "Failed.";
  },
});

function repoURI(repoId: string): string {
  const found = repos.value?.find((r) => r.id === repoId);
  return found ? repoAddress(found) : repoId;
}
</script>

<template>
  <section class="rf-page">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Triage</h1>
        <p class="rf-lede">
          Suggested backup mappings from the heuristics. Confirming records your decision as an
          assertion: it survives re-scans and feeds measured RPO and drill target selection.
        </p>
      </div>
    </div>

    <p v-if="isLoading" class="rf-status" role="status">Loading the queue…</p>

    <div v-else-if="!items || items.length === 0" class="rf-empty mb-4">
      <p class="inline-flex items-center gap-2 justify-center">
        <StateGlyph state="ok" />Queue is empty, nothing waiting for a decision.
      </p>
    </div>

    <ul v-else class="list-none p-0 m-0 mb-4 space-y-2">
      <li
        v-for="item in items"
        :key="item.id"
        class="rf-section flex items-center justify-between gap-4 flex-wrap py-3!"
      >
        <div class="min-w-0 flex items-start gap-2.5">
          <StateGlyph state="late" class="mt-1" />
          <div class="min-w-0">
            <div>
              <span class="font-semibold">{{ item.service_name }}</span>
              <span class="text-muted"> is backed up at </span>
              <code class="break-all">{{ item.parsed_subject.path }}</code>
            </div>
            <div class="text-muted text-xs mt-1">
              repo <code>{{ repoURI(item.parsed_subject.repo_id) }}</code> · confidence
              <b class="text-ink">{{ (item.confidence * 100).toFixed(0) }}%</b>
              <span v-if="item.rationale"> · {{ item.rationale }}</span>
            </div>
          </div>
        </div>
        <div class="flex gap-1.5 shrink-0">
          <button
            class="rf-btn rf-btn-primary"
            :disabled="decide.isPending.value"
            @click="decide.mutate({ id: item.id, decision: 'confirm' })"
          >
            <Check :size="13" aria-hidden="true" />Confirm
          </button>
          <button
            class="rf-btn"
            :disabled="decide.isPending.value"
            @click="decide.mutate({ id: item.id, decision: 'reject' })"
          >
            <X :size="13" aria-hidden="true" />Reject
          </button>
        </div>
      </li>
    </ul>

    <SectionCard title="Add a mapping manually">
      <form class="grid gap-3 sm:grid-cols-[1fr_1fr_1fr_auto] items-end" @submit.prevent="createManual.mutate()">
        <div class="rf-field">
          <label for="m-svc">Service</label>
          <select id="m-svc" v-model="manualService" required class="rf-input">
            <option v-for="s in services" :key="s.id" :value="s.id">{{ s.name }}</option>
          </select>
        </div>
        <div class="rf-field">
          <label for="m-repo">Repository</label>
          <select id="m-repo" v-model="manualRepo" required class="rf-input">
            <option v-for="r in repos" :key="r.id" :value="r.id">{{ r.kind }} · {{ repoAddress(r) }}</option>
          </select>
        </div>
        <div class="rf-field">
          <label for="m-path">Backed-up path</label>
          <input id="m-path" v-model="manualPath" required placeholder="/srv/app/data" class="rf-input rf-mono" />
        </div>
        <button type="submit" :disabled="createManual.isPending.value" class="rf-btn rf-btn-primary">Add mapping</button>
      </form>
      <p v-if="manualMsg" class="mt-2 mb-0" :class="createManual.isError.value ? 'rf-msg-failed' : 'rf-msg-ok'">
        {{ manualMsg }}
      </p>
    </SectionCard>
  </section>
</template>
