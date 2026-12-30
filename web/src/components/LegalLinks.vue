<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { useVersion } from "../version";

// The running code's source and the licences, offered to every visitor.
const version = useVersion();
</script>

<template>
  <span class="inline-flex gap-4">
    <a v-if="version" :href="version.source_url" target="_blank" rel="noopener" class="rf-link">Source code</a>
    <a href="/licenses.txt" target="_blank" rel="noopener" class="rf-link">Licences</a>
  </span>
</template>
