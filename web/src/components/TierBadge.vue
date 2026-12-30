<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
// Criticality is not health, so it takes no state colour: a quiet chip,
// gold set in the text colour so the critical services read first.
defineProps<{ tier: string }>();
</script>

<template>
  <span :class="['rf-chip', `rf-chip-tier-${tier || 'silver'}`]">{{ tier || "silver" }}</span>
</template>
