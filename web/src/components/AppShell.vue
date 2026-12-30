<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { useEvents } from "../sse";
import { useDemo } from "../demo";
import AppRail from "./AppRail.vue";
import DemoBanner from "./DemoBanner.vue";

// The signed-in shell holds the one live connection for every page.
useEvents();
const demo = useDemo();
</script>

<template>
  <div class="rf-app">
    <AppRail />
    <main class="rf-main">
      <DemoBanner v-if="demo" />
      <router-view />
    </main>
  </div>
</template>
