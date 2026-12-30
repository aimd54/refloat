<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { Handle, Position } from "@vue-flow/core";
import type { EntityCardData } from "./flow";
import KindIcon from "./KindIcon.vue";
import { kindLabel } from "./elements";

// Frame node: a quiet dashed boundary around a compose project's or
// backup repo's members. Sized by the layout (elk), not by content.
defineProps<{ data: EntityCardData }>();
</script>

<template>
  <div class="rf-frame">
    <Handle type="target" :position="Position.Left" />
    <div class="rf-frame-head">
      <KindIcon :kind="data.kind" :size="11" />
      <span class="rf-frame-kind">{{ kindLabel(data.kind) }}</span>
      <span class="rf-frame-name truncate">{{ data.label }}</span>
    </div>
    <Handle type="source" :position="Position.Right" />
  </div>
</template>
