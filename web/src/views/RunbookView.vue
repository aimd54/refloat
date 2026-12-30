<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { FileDown, Printer } from "lucide-vue-next";
import { api, fmtWhen } from "../api";
import SectionCard from "../components/SectionCard.vue";
import StateTag from "../components/StateTag.vue";

const qc = useQueryClient();

const { data: exports } = useQuery({ queryKey: ["runbook-exports"], queryFn: api.runbookExports });

const generate = useMutation({
  mutationFn: api.exportRunbook,
  onSuccess: () => qc.invalidateQueries({ queryKey: ["runbook-exports"] }),
});
</script>

<template>
  <section class="rf-page">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Runbook Studio</h1>
        <p class="rf-lede">
          The runbook is a self-contained document built from the live graph: emergency card,
          boot order, and per-service restore procedures stamped with the last drill that proved them.
          Each export ships as Markdown and as print-ready HTML: open the HTML and “Save as PDF” to keep
          a copy outside the lab it describes. The emergency card prints as its own first page.
        </p>
      </div>
      <button class="rf-btn rf-btn-primary" :disabled="generate.isPending.value" @click="generate.mutate()">
        {{ generate.isPending.value ? "Generating…" : "Generate runbook" }}
      </button>
    </div>

    <p v-if="generate.isError.value" role="alert" class="rf-msg-failed mb-4">
      {{ generate.error.value instanceof Error ? generate.error.value.message : "Export failed." }}
    </p>

    <SectionCard title="Export history">
      <div class="rf-table-wrap">
        <table class="rf-table">
          <thead>
            <tr>
              <th scope="col">Generated</th>
              <th scope="col">Graph</th>
              <th scope="col">Freshness</th>
              <th scope="col">Formats</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="e in exports" :key="e.id">
              <td class="whitespace-nowrap">{{ fmtWhen(e.created_at) }}</td>
              <td><code class="text-muted">{{ e.graph_hash.slice(0, 12) }}</code></td>
              <td>
                <StateTag v-if="e.stale" state="late" label="stale" tint>
                  <span class="text-muted">· the lab has changed</span>
                </StateTag>
                <StateTag v-else state="ok" label="current" tint />
              </td>
              <td class="whitespace-nowrap">
                <a
                  :href="`/api/v1/runbook/exports/${e.id}/html`"
                  target="_blank"
                  rel="noopener"
                  class="rf-link inline-flex items-center gap-1 font-semibold"
                  ><Printer :size="12" aria-hidden="true" />print / PDF</a
                >
                <a :href="`/api/v1/runbook/exports/${e.id}/download`" class="rf-link inline-flex items-center gap-1 ml-3"
                  ><FileDown :size="12" aria-hidden="true" />runbook.md</a
                >
                <a :href="`/api/v1/runbook/exports/${e.id}/graph`" class="rf-link ml-3">graph.json</a>
              </td>
            </tr>
            <tr v-if="!exports || exports.length === 0">
              <td colspan="4" class="text-muted">Nothing exported yet. Generate one. It takes seconds.</td>
            </tr>
          </tbody>
        </table>
      </div>
    </SectionCard>
  </section>
</template>
