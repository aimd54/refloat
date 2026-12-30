<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import type { State } from "../state";

// One shape per state, so a state never relies on colour alone: a filled
// dot, a triangle with "!", a diamond, a hollow ring and, for work in
// flight, a ring with a turning arc in the accent.
withDefaults(defineProps<{ state: State; size?: number }>(), { size: 11 });
</script>

<template>
  <svg
    :class="['rf-glyph', `rf-glyph-${state}`]"
    :width="size"
    :height="size"
    viewBox="0 0 12 12"
    aria-hidden="true"
    :data-glyph="state"
  >
    <circle v-if="state === 'ok'" cx="6" cy="6" r="4.3" class="rf-g-fill" />
    <template v-else-if="state === 'late'">
      <path d="M6 0.9 L11.3 10.6 H0.7 Z" class="rf-g-fill" stroke-linejoin="round" />
      <rect x="5.35" y="4" width="1.3" height="3.6" rx=".5" class="rf-g-cut" />
      <rect x="5.35" y="8.3" width="1.3" height="1.3" rx=".5" class="rf-g-cut" />
    </template>
    <path v-else-if="state === 'failed'" d="M6 0.3 L11.7 6 L6 11.7 L0.3 6 Z" class="rf-g-fill" />
    <template v-else-if="state === 'running'">
      <circle cx="6" cy="6" r="4" class="rf-g-ring" stroke-width="1.2" opacity="0.4" />
      <path d="M6 2 A4 4 0 0 1 10 6" class="rf-g-arc" stroke-width="1.8" stroke-linecap="round" />
    </template>
    <circle v-else cx="6" cy="6" r="4" class="rf-g-ring" stroke-width="1.6" />
  </svg>
</template>
