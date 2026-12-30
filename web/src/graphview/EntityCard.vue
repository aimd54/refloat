<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { Handle, Position } from "@vue-flow/core";
import type { EntityCardData } from "./flow";
import type { State } from "../state";
import KindIcon from "./KindIcon.vue";
import { kindLabel } from "./elements";
import StateGlyph from "../components/StateGlyph.vue";

// Card node: the kind as a small uppercase line with
// its icon, the name, then a few key facts. A container's live state is a
// glyph, never a colour alone. Width/row-height must stay in sync with
// layout.ts's estimator; every row truncates so the estimate holds.
const props = defineProps<{ data: EntityCardData }>();

const LED_STATE: Record<string, State> = { green: "ok", amber: "late", gray: "unknown" };
const LED_WORD: Record<string, string> = { green: "running", amber: "degraded", gray: "stopped" };
const state = computed(() => (props.data.led ? LED_STATE[props.data.led] : undefined));
</script>

<template>
  <div class="rf-card" :class="state && `rf-st-${state}`" :aria-label="`${kindLabel(data.kind)} ${data.label}`">
    <Handle type="target" :position="Position.Left" />
    <div class="rf-card-kind">
      <KindIcon :kind="data.kind" :size="11" />
      <span class="truncate">{{ kindLabel(data.kind) }}</span>
      <span v-if="state && data.led" class="rf-card-led" :title="`container ${LED_WORD[data.led]}`">
        <StateGlyph :state="state" :size="9" />
        <span class="rf-word">{{ LED_WORD[data.led] }}</span>
      </span>
    </div>
    <div class="rf-card-name" :title="data.label">{{ data.label }}</div>
    <dl v-if="data.facts.length > 0" class="rf-facts">
      <div v-for="f in data.facts" :key="f.label">
        <dt>{{ f.label }}</dt>
        <dd :title="f.value">{{ f.value }}</dd>
      </div>
    </dl>
    <Handle type="source" :position="Position.Right" />
  </div>
</template>
