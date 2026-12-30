<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { BaseEdge, getBezierPath, type EdgeProps } from "@vue-flow/core";
import { midpoint, roundedPath, type Point } from "./route";

// An edge drawn along the route elk computed around the cards, with
// rounded bends. Without a route (a layout still running), it falls
// back to a plain curve between the handles.
const props = defineProps<EdgeProps<{ points?: Point[] }>>();

const drawn = computed(() => {
  const pts = props.data?.points;
  if (pts && pts.length >= 2) {
    const mid = midpoint(pts);
    return { path: roundedPath(pts), x: mid.x, y: mid.y };
  }
  const [path, x, y] = getBezierPath(props);
  return { path, x, y };
});
</script>

<template>
  <BaseEdge
    :id="id"
    :path="drawn.path"
    :marker-end="markerEnd"
    :style="style"
    :label="label"
    :label-x="drawn.x"
    :label-y="drawn.y"
    :interaction-width="14"
  />
</template>
