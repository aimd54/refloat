<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import type { Score } from "../api";
import { scoreState } from "../state";
import StateGlyph from "./StateGlyph.vue";

const props = defineProps<{ score: Score }>();

const state = computed(() => scoreState(props.score.score));

const title = computed(() => {
  const i = props.score.inputs;
  if (i.deepest_level < 0) return "No restore drill has ever passed";
  return (
    `Deepest passed level: L${i.deepest_level} (W=${i.w_depth.toFixed(2)}) · ` +
    `recency ${i.recency_decay.toFixed(2)} · RPO factor ${i.rpo_factor.toFixed(2)} · ` +
    `volume coverage ${i.volume_coverage.toFixed(2)}`
  );
});
</script>

<template>
  <span
    :class="['rf-state', `rf-st-${state}`]"
    :title="title"
    :aria-label="`confidence ${score.score} of 100`"
  >
    <StateGlyph :state="state" />
    <b class="rf-word">{{ score.score }}</b>
  </span>
</template>
