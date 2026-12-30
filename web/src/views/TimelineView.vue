<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, reactive } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { api, fmtWhen, type ChangeType } from "../api";
import { changeState } from "../state";
import ChangeTypeBadge from "../components/ChangeTypeBadge.vue";
import StateGlyph from "../components/StateGlyph.vue";

const ALL_TYPES: ChangeType[] = ["appeared", "changed", "disappeared"];

const filters = reactive({
  types: new Set<ChangeType>(ALL_TYPES),
  days: 30 as number | 0, // 0 = all time
});

function toggleType(t: ChangeType) {
  if (filters.types.has(t)) filters.types.delete(t);
  else filters.types.add(t);
}

const typeParam = computed(() =>
  filters.types.size === ALL_TYPES.length ? undefined : ALL_TYPES.filter((t) => filters.types.has(t)).join(","),
);

const { data, isLoading } = useQuery({
  queryKey: computed(() => ["timeline", typeParam.value ?? "all", filters.days]),
  queryFn: () =>
    api.timeline({
      type: typeParam.value,
      days: filters.days || undefined,
      limit: 1000,
    }),
  enabled: computed(() => filters.types.size > 0),
});

const cycles = computed(() => data.value?.cycles ?? []);
const empty = computed(() => !isLoading.value && cycles.value.length === 0);

function sourceLabel(source: string): string {
  return source.split(":")[0];
}
</script>

<template>
  <section class="rf-page">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Timeline</h1>
        <p class="rf-lede">How the lab's shape changed over time, grouped by collection cycle.</p>
      </div>
      <div class="flex items-center gap-3 flex-wrap">
        <div class="rf-seg" role="group" aria-label="Filter by change type">
          <button
            v-for="t in ALL_TYPES"
            :key="t"
            type="button"
            :aria-pressed="filters.types.has(t)"
            :class="filters.types.has(t) ? `rf-st-${changeState(t)}` : ''"
            @click="toggleType(t)"
          >
            <StateGlyph :state="filters.types.has(t) ? changeState(t) : 'unknown'" :size="9" />{{ t }}
          </button>
        </div>
        <label>
          <span class="sr-only">Time window</span>
          <select v-model.number="filters.days" class="rf-input w-auto! py-0.5!">
            <option :value="7">Last 7 days</option>
            <option :value="30">Last 30 days</option>
            <option :value="90">Last 90 days</option>
            <option :value="0">All time</option>
          </select>
        </label>
      </div>
    </div>

    <p v-if="isLoading" class="rf-status" role="status">Loading the timeline…</p>

    <p v-else-if="filters.types.size === 0" class="rf-status">Select at least one change type.</p>

    <div v-else-if="empty" class="rf-empty">
      <p>
        No changes in this window. Drift shows up here after the collectors have run a few
        cycles: a container appearing, an image being updated, a volume going away.
      </p>
    </div>

    <ol v-else class="rf-timeline">
      <li v-for="cy in cycles" :key="cy.cycle_ts">
        <span class="rf-timeline-dot" aria-hidden="true"></span>
        <div class="flex items-center gap-2 flex-wrap mb-2">
          <time class="font-semibold" :datetime="cy.cycle_ts">{{ fmtWhen(cy.cycle_ts) }}</time>
          <span v-for="src in cy.sources" :key="src" class="rf-chip">{{ sourceLabel(src) }}</span>
          <span class="flex items-center gap-1.5 ml-auto">
            <ChangeTypeBadge v-for="t in ALL_TYPES" v-show="cy.counts[t]" :key="t" :type="t" :count="cy.counts[t]" />
          </span>
        </div>
        <div class="rf-section py-0!">
        <ul class="rf-changes">
          <li v-for="c in cy.changes" :key="c.id">
            <ChangeTypeBadge :type="c.change_type" />
            <span class="rf-chip shrink-0">{{ c.kind }}</span>
            <code class="break-all">{{ c.label }}</code>
            <span v-if="c.detail?.fields?.length" class="text-muted text-xs ml-auto shrink-0 hidden sm:block">{{
              c.detail.fields.join(", ")
            }}</span>
          </li>
        </ul>
        </div>
      </li>
    </ol>
  </section>
</template>
