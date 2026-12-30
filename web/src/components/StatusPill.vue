<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { mappingState, runState } from "../state";
import StateTag from "./StateTag.vue";

// Drill-run and mapping statuses, spoken in the shared state vocabulary.
const props = withDefaults(defineProps<{ status: string; of?: "run" | "mapping" }>(), { of: "run" });
const state = computed(() => (props.of === "mapping" ? mappingState(props.status) : runState(props.status)));
</script>

<template>
  <StateTag :state="state" :label="status" />
</template>
