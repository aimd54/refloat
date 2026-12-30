<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import type { ChangeType } from "../api";
import { changeState } from "../state";
import StateTag from "./StateTag.vue";

const props = defineProps<{ type: ChangeType; count?: number }>();
const state = computed(() => changeState(props.type));
</script>

<template>
  <StateTag :state="state" :label="count !== undefined ? `${count} ${type}` : type" tint />
</template>
