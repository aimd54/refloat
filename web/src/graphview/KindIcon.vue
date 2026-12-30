<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
// Tiny stroke icons per entity kind, hand-rolled for the graph. They take
// the current text colour unless the caller passes one.
defineProps<{ kind: string; color?: string; size?: number }>();
</script>

<template>
  <svg
    :width="size ?? 14"
    :height="size ?? 14"
    viewBox="0 0 16 16"
    fill="none"
    :stroke="color ?? 'currentColor'"
    stroke-width="1.5"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
  >
    <!-- Container: box with lid line -->
    <template v-if="kind === 'Container'">
      <rect x="2.5" y="4" width="11" height="9" rx="1.5" />
      <path d="M2.5 7h11" />
    </template>
    <!-- ComposeProject: two stacked panels -->
    <template v-else-if="kind === 'ComposeProject'">
      <rect x="2.5" y="2.5" width="8.5" height="8.5" rx="1.5" />
      <path d="M13.5 6v5.5a2 2 0 0 1-2 2H6" />
    </template>
    <!-- Volume: cylinder -->
    <template v-else-if="kind === 'Volume'">
      <ellipse cx="8" cy="4.5" rx="5.5" ry="2" />
      <path d="M2.5 4.5v7c0 1.1 2.46 2 5.5 2s5.5-.9 5.5-2v-7" />
    </template>
    <!-- BindMount: folder -->
    <template v-else-if="kind === 'BindMount'">
      <path d="M2.5 4a1.5 1.5 0 0 1 1.5-1.5h2.8L8.4 4h4.1A1.5 1.5 0 0 1 14 5.5V11a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 11V4h.5Z" />
    </template>
    <!-- Network: three linked nodes -->
    <template v-else-if="kind === 'Network'">
      <circle cx="8" cy="3.5" r="1.8" />
      <circle cx="3.5" cy="12" r="1.8" />
      <circle cx="12.5" cy="12" r="1.8" />
      <path d="M7 5.1 4.4 10.4M9 5.1l2.6 5.3M5.3 12h5.4" />
    </template>
    <!-- Endpoint: plug/port arrow -->
    <template v-else-if="kind === 'Endpoint'">
      <circle cx="8" cy="8" r="5.5" />
      <path d="M8 5v6M5.5 8.5 8 11l2.5-2.5" />
    </template>
    <!-- Host: server chassis -->
    <template v-else-if="kind === 'Host'">
      <rect x="2.5" y="3" width="11" height="4.5" rx="1" />
      <rect x="2.5" y="8.5" width="11" height="4.5" rx="1" />
      <path d="M5 5.25h.01M5 10.75h.01" stroke-width="2" />
    </template>
    <!-- BackupRepo: archive box -->
    <template v-else-if="kind === 'BackupRepo'">
      <rect x="2.5" y="3" width="11" height="3.5" rx="1" />
      <path d="M3.5 6.5V12a1.5 1.5 0 0 0 1.5 1.5h6A1.5 1.5 0 0 0 12.5 12V6.5M6.5 9h3" />
    </template>
    <!-- BackupSnapshot: clock -->
    <template v-else-if="kind === 'BackupSnapshot'">
      <circle cx="8" cy="8" r="5.5" />
      <path d="M8 5v3l2 1.5" />
    </template>
    <!-- Service: gear-ish -->
    <template v-else-if="kind === 'Service'">
      <circle cx="8" cy="8" r="2" />
      <path d="M8 2.5v2M8 11.5v2M2.5 8h2M11.5 8h2M4.2 4.2l1.4 1.4M10.4 10.4l1.4 1.4M11.8 4.2l-1.4 1.4M5.6 10.4l-1.4 1.4" />
    </template>
    <!-- Disk / fallback: dot -->
    <template v-else>
      <circle cx="8" cy="8" r="5" />
      <circle cx="8" cy="8" r="1" />
    </template>
  </svg>
</template>
