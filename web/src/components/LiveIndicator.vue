<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from "vue";
import { live } from "../sse";
import { fmtAgo } from "../time";

// The live dot beats once per event. Its words say how fresh the view is.
defineProps<{ compact?: boolean }>();

const now = ref(new Date());
const t = setInterval(() => (now.value = new Date()), 1000);
onBeforeUnmount(() => clearInterval(t));

const words = computed(() => {
  if (live.status === "live" && live.receivedAt) return `live · ${fmtAgo(live.receivedAt, now.value)}`;
  return live.status;
});
</script>

<template>
  <span :class="['rf-live', `rf-live-${live.status}`]" role="status" aria-live="polite" :title="words">
    <i class="rf-pulse"><i :key="live.beats" class="rf-beat" /></i>
    <span v-if="!compact">{{ words }}</span>
    <span v-else class="sr-only">{{ words }}</span>
  </span>
</template>
