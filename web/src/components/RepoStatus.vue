<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { useMutation, useQueryClient } from "@tanstack/vue-query";
import { api, fmtWhen, repoAddress, type BackupRepo } from "../api";
import { repoStatusView } from "../repoStatus";
import StateTag from "./StateTag.vue";

// Whether a repository can be read, what the backup tool said if not,
// and a button to read it again.
const props = defineProps<{ repo: BackupRepo }>();
const status = computed(() => props.repo.status);
const view = computed(() => repoStatusView(status.value));

const qc = useQueryClient();
// The "restic" collector reads the repositories of every tool.
const check = useMutation({
  mutationFn: () => api.collectNow("restic"),
  onSuccess: () => qc.invalidateQueries({ queryKey: ["repos"] }),
});
const busy = computed(() => check.isPending.value || status.value.state === "pending");
</script>

<template>
  <div class="text-xs">
    <div class="flex items-start justify-between gap-2">
      <div role="status" class="min-w-0">
        <StateTag :state="view.state" :label="view.label">
          <span v-if="view.detail" class="text-muted">{{ view.detail }}</span>
        </StateTag>
        <p v-if="status.state === 'failed'" class="m-0 mt-1 whitespace-pre-wrap break-words">{{ status.error }}</p>
      </div>
      <!-- aria-disabled keeps the focus on the button during a read. -->
      <button
        type="button"
        class="rf-btn rf-btn-sm shrink-0"
        :aria-disabled="busy"
        :aria-label="`${view.action}: ${repoAddress(repo)}`"
        @click="busy || check.mutate()"
      >
        {{ view.action }}
      </button>
    </div>
    <p v-if="status.checked_at" class="m-0 text-muted">Last checked {{ fmtWhen(status.checked_at) }}</p>
    <p v-if="check.isError.value" role="alert" class="m-0 text-failed">{{ check.error.value?.message }}</p>
  </div>
</template>
