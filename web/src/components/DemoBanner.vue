<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { FlaskConical } from "lucide-vue-next";
</script>

<template>
  <div class="rf-demo" role="note">
    <FlaskConical :size="13" aria-hidden="true" />
    <span>
      <b>Demo</b> · a simulated lab. Drills act out their steps, nothing touches a real system,
      and every change is gone when the server stops.
    </span>
  </div>
</template>
