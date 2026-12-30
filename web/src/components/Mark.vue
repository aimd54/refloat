<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
// The mark: a hull lifted clear of the water, an arrow rising above it.
// It takes the current text colour.
withDefaults(defineProps<{ size?: number }>(), { size: 26 });
</script>

<template>
  <svg :width="size" :height="size" viewBox="0 0 32 32" role="img" aria-label="Refloat">
    <path
      d="M16 3.5 V11.5 M12 7.5 L16 3.5 L20 7.5"
      fill="none"
      stroke="currentColor"
      stroke-width="2.6"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
    <path d="M5.5 14 H26.5 L22.8 20.2 Q22.3 21 21.4 21 H10.6 Q9.7 21 9.2 20.2 Z" fill="currentColor" />
    <path
      d="M3.5 26.5 C6.5 24.2 9.5 24.2 12.5 26.5 S18.5 28.8 21.5 26.5 S27 24.2 28.5 25.6"
      fill="none"
      stroke="currentColor"
      stroke-width="2.6"
      stroke-linecap="round"
    />
  </svg>
</template>
