<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { fmtDuration, type RPO } from "../api";
import { rpoState } from "../state";
import StateGlyph from "./StateGlyph.vue";

const props = defineProps<{ rpo: RPO }>();

const state = computed(() => rpoState(props.rpo));
const text = computed(() => {
  if (!props.rpo.mapped) return "unknown";
  if (props.rpo.measured_seconds === undefined) return "no snapshot";
  return fmtDuration(props.rpo.measured_seconds);
});
const title = computed(() => {
  if (!props.rpo.mapped) return "No confirmed backup mapping: resolve in Triage";
  if (props.rpo.measured_seconds === undefined)
    return "Mapped, but no snapshot covers the mapped path: treated as a breach";
  return `Newest covering backup is ${fmtDuration(props.rpo.measured_seconds)} old (policy ${fmtDuration(props.rpo.policy_seconds)})`;
});
</script>

<template>
  <span :class="['rf-state', `rf-st-${state}`]" :title="title">
    <StateGlyph :state="state" />
    <span :class="state === 'ok' ? '' : 'rf-word'">{{ text }}</span>
    <span v-if="rpo.mapped && rpo.breach" class="rf-word">· breach</span>
  </span>
</template>
