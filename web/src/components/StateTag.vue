<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import type { State } from "../state";
import StateGlyph from "./StateGlyph.vue";

// A state said once: its glyph, then its word in the state's colour.
// `tint` sets it on the state's tint, for a tag that must stand out in
// a dense row.
withDefaults(defineProps<{ state: State; label: string; tint?: boolean; size?: number }>(), {
  tint: false,
  size: 11,
});
</script>

<template>
  <span :class="['rf-state', `rf-st-${state}`, { 'rf-state-tint': tint }]">
    <StateGlyph :state="state" :size="size" />
    <b class="rf-word">{{ label }}</b>
    <slot />
  </span>
</template>
