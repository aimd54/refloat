<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
defineProps<{ title?: string }>();
</script>

<template>
  <section class="rf-section">
    <h2 v-if="title" class="rf-label">{{ title }}</h2>
    <slot />
  </section>
</template>
