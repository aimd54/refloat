<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, onMounted, onBeforeUnmount, ref } from "vue";
import { X } from "lucide-vue-next";
import { api, closureSeverityClass, type ClosureReport } from "../api";

const props = defineProps<{ runId: string }>();
const emit = defineEmits<{ close: [] }>();

interface Line {
  ts?: string;
  step?: string;
  detail?: string;
  output?: string;
  error?: string;
  [k: string]: unknown;
}

const raw = ref("");
const error = ref("");
const closeBtn = ref<HTMLButtonElement | null>(null);
onMounted(async () => {
  closeBtn.value?.focus();
  try {
    raw.value = await api.transcript(props.runId);
  } catch {
    error.value = "Transcript unavailable.";
  }
});

// Only L4 runs carry a recovery closure report; a 404 just hides it.
const closure = ref<ClosureReport | null>(null);
onMounted(async () => {
  try {
    closure.value = await api.closure(props.runId);
  } catch {
    closure.value = null;
  }
});

const lines = computed<Line[]>(() =>
  raw.value
    .split("\n")
    .filter((l) => l.trim() !== "")
    .map((l) => {
      try {
        return JSON.parse(l) as Line;
      } catch {
        return { detail: l };
      }
    }),
);

function onKey(e: KeyboardEvent) {
  if (e.key === "Escape") emit("close");
}
onMounted(() => window.addEventListener("keydown", onKey));
onBeforeUnmount(() => window.removeEventListener("keydown", onKey));
</script>

<template>
  <div class="rf-scrim" role="dialog" aria-modal="true" aria-label="Drill transcript" @click.self="emit('close')">
    <div class="rf-dialog">
      <div class="rf-dialog-head">
        <h2>
          Transcript <span class="text-muted font-normal">· run <code>{{ runId.slice(0, 8) }}</code></span>
        </h2>
        <button ref="closeBtn" class="rf-btn rf-btn-quiet rf-btn-sm" aria-label="Close" @click="emit('close')">
          <X :size="14" aria-hidden="true" />
        </button>
      </div>
      <div class="overflow-auto px-4 py-3 rf-mono space-y-1">
        <section
          v-if="closure && closure.findings.length"
          class="mb-3 pb-3 border-b border-border font-sans space-y-2"
          aria-label="Recovery closure"
        >
          <h3 class="rf-label">Recovery closure</h3>
          <div v-for="(f, i) in closure.findings" :key="'closure-' + i">
            <span :class="closureSeverityClass(f.severity)" class="uppercase text-[10px] font-semibold mr-2">{{
              f.severity
            }}</span>
            {{ f.detail }}
            <p class="rf-hint ml-4">Fix: {{ f.fix }}</p>
          </div>
        </section>
        <p v-if="error" class="rf-msg-failed">{{ error }}</p>
        <p v-else-if="lines.length === 0" class="text-muted">Loading…</p>
        <div v-for="(l, i) in lines" :key="i" class="flex gap-3">
          <span class="text-muted shrink-0 w-44 truncate" :title="l.step">
            {{ l.ts?.slice(11, 19) }} {{ l.step }}
          </span>
          <span :class="l.error ? 'text-failed' : ''" class="break-all whitespace-pre-wrap">{{
            [l.detail, l.output, l.error].filter(Boolean).join(" · ") || "·"
          }}</span>
        </div>
      </div>
    </div>
  </div>
</template>
