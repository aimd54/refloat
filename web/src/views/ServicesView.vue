<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, ref } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { ArrowRight, Search } from "lucide-vue-next";
import { api, type ServiceListItem } from "../api";
import { rpoState, scoreState, type State } from "../state";
import ScoreBadge from "../components/ScoreBadge.vue";
import TierBadge from "../components/TierBadge.vue";
import RpoCell from "../components/RpoCell.vue";
import StateGlyph from "../components/StateGlyph.vue";

const { data: services, isLoading, isError, error } = useQuery({ queryKey: ["services"], queryFn: api.services });

const q = ref("");
const empty = computed(() => !isLoading.value && (services.value?.length ?? 0) === 0);
const pendingTotal = computed(() => services.value?.reduce((acc, s) => acc + s.pending_triage, 0) ?? 0);

// Worst first: a breached RPO or a weak score
// is what someone opening this page needs to see.
const RANK: Record<State, number> = { failed: 0, late: 1, unknown: 2, running: 3, ok: 4 };
function worst(s: ServiceListItem): State {
  const a = rpoState(s.rpo);
  const b = scoreState(s.score.score);
  return RANK[a] <= RANK[b] ? a : b;
}

const shown = computed(() => {
  const needle = q.value.trim().toLowerCase();
  return (services.value ?? [])
    .filter(
      (s) =>
        !needle ||
        s.name.toLowerCase().includes(needle) ||
        (s.display_name ?? "").toLowerCase().includes(needle) ||
        s.tier.toLowerCase().includes(needle),
    )
    .map((s) => ({ svc: s, state: worst(s) }))
    .sort((a, b) => RANK[a.state] - RANK[b.state] || a.svc.score.score - b.svc.score.score);
});

const counts = computed(() => {
  const c = { ok: 0, late: 0, failed: 0, unknown: 0 };
  for (const { state } of shown.value) if (state in c) c[state as keyof typeof c]++;
  return c;
});
</script>

<template>
  <section class="rf-page">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Services</h1>
        <p class="rf-lede">How sure you can be that each service comes back: restore confidence, measured RPO, and what still needs a decision.</p>
      </div>
    </div>

    <router-link v-if="pendingTotal > 0" to="/triage" class="rf-banner rf-st-late mb-4">
      <StateGlyph state="late" />
      <span>
        <b class="rf-word">{{ pendingTotal }} mapping{{ pendingTotal > 1 ? "s" : "" }}</b> awaiting a decision in Triage
      </span>
      <ArrowRight :size="13" class="ml-auto text-muted" aria-hidden="true" />
    </router-link>

    <p v-if="isLoading" class="rf-status" role="status">Loading the services…</p>
    <p v-else-if="isError" class="rf-status rf-status-failed" role="status">
      The services could not be loaded: {{ error instanceof Error ? error.message : "request failed" }}
    </p>

    <div v-else-if="empty" class="rf-empty">
      <p>No services yet. Run the setup wizard to connect Docker and discover your lab.</p>
      <router-link to="/wizard" class="rf-btn rf-btn-primary">Open the wizard</router-link>
    </div>

    <template v-else>
      <div class="flex items-center gap-4 flex-wrap mb-3">
        <label class="relative w-full max-w-[340px]">
          <Search :size="13" class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted" aria-hidden="true" />
          <input v-model="q" type="search" aria-label="Search services" placeholder="Search services" class="rf-input pl-8" />
        </label>
        <span class="flex items-center gap-3 text-muted text-xs">
          <span v-if="counts.failed" class="rf-state rf-st-failed"><StateGlyph state="failed" />{{ counts.failed }} at risk</span>
          <span v-if="counts.late" class="rf-state rf-st-late"><StateGlyph state="late" />{{ counts.late }} weak</span>
          <span v-if="counts.unknown" class="rf-state rf-st-unknown"><StateGlyph state="unknown" />{{ counts.unknown }} unmapped</span>
          <span v-if="counts.ok" class="rf-state rf-st-ok"><StateGlyph state="ok" />{{ counts.ok }} sound</span>
        </span>
      </div>

      <p v-if="shown.length === 0" class="rf-status">No service matches “{{ q }}”.</p>
      <div v-else class="rf-section p-0! rf-table-wrap">
        <table class="rf-table rf-table-rows">
          <thead>
            <tr>
              <th scope="col">Service</th>
              <th scope="col">Tier</th>
              <th scope="col">Confidence</th>
              <th scope="col">Measured RPO</th>
              <th scope="col">Members</th>
              <th scope="col">Triage</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="{ svc } in shown" :key="svc.id">
              <td>
                <router-link :to="`/services/${svc.id}`" class="font-semibold text-ink hover:text-accent no-underline">
                  {{ svc.display_name || svc.name }}
                </router-link>
                <span v-if="svc.display_name" class="text-muted text-xs ml-2 rf-mono">{{ svc.name }}</span>
              </td>
              <td><TierBadge :tier="svc.tier" /></td>
              <td><ScoreBadge :score="svc.score" /></td>
              <td><RpoCell :rpo="svc.rpo" /></td>
              <td class="rf-num">
                {{ svc.live_members }}<span v-if="svc.member_count !== svc.live_members">/{{ svc.member_count }}</span>
              </td>
              <td>
                <router-link v-if="svc.pending_triage > 0" to="/triage" class="rf-state rf-st-late no-underline">
                  <StateGlyph state="late" /><b class="rf-word">{{ svc.pending_triage }} pending</b>
                </router-link>
                <span v-else class="text-muted">none</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </section>
</template>
