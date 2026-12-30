<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";
import AppShell from "./components/AppShell.vue";

const route = useRoute();
const onAuth = computed(() => route.name === "auth");
</script>

<template>
  <!-- Nothing until the first navigation resolves, so the shell (and its
       live connection) never starts ahead of the session gate. -->
  <template v-if="route.name">
    <router-view v-if="onAuth" />
    <AppShell v-else />
  </template>
</template>
