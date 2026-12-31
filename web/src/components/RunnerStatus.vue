<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { fmtWhen } from "../api";
import { runnerCheckQuery, runnerStatusView } from "../runnerStatus";
import StateTag from "./StateTag.vue";

// Whether a drill can use a runner, what to correct if not, and a button
// to check it. Nothing is contacted until a check is asked for.
const props = defineProps<{ name: string; host: string }>();
const { data, error, isFetching, refetch } = useQuery(
  computed(() => ({ ...runnerCheckQuery(props.name, props.host), enabled: false })),
);
// After a request that failed, the outcome of an earlier check is stale.
const check = computed(() => (error.value ? undefined : data.value));
const view = computed(() => runnerStatusView(check.value, isFetching.value));
</script>

<template>
  <div class="text-xs">
    <div class="flex items-start justify-between gap-2">
      <div role="status" class="min-w-0">
        <StateTag :state="view.state" :label="view.label">
          <span v-if="view.detail" class="text-muted">{{ view.detail }}</span>
        </StateTag>
        <template v-if="check && !isFetching">
          <p v-if="check.error" class="m-0 mt-1 break-words">{{ check.error }}</p>
          <p v-if="check.state !== 'failed'" class="m-0 mt-1 text-muted">
            Not tested: creating containers, networks and volumes, copying files, pulling images.
          </p>
        </template>
      </div>
      <!-- aria-disabled keeps the focus on the button during a check. -->
      <button
        type="button"
        class="rf-btn rf-btn-sm shrink-0"
        :aria-disabled="isFetching"
        :aria-label="`${view.action}: ${name}`"
        @click="isFetching || refetch()"
      >
        {{ view.action }}
      </button>
    </div>
    <p v-if="check && !isFetching" class="m-0 text-muted">Last checked {{ fmtWhen(check.checked_at) }}</p>
    <p v-if="error && !isFetching" role="alert" class="m-0 text-failed">{{ error.message }}</p>
  </div>
</template>
