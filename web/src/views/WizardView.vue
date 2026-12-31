<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, ref } from "vue";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { api, repoAddress } from "../api";
import { Check, X } from "lucide-vue-next";
import SectionCard from "../components/SectionCard.vue";
import { repoKind, repoKinds, type RepoKind } from "../repoKinds";
import { reposQuery } from "../repoStatus";
import RepoStatus from "../components/RepoStatus.vue";

const qc = useQueryClient();
const step = ref(1);

// Step 1: Docker source.
const { data: collectors } = useQuery({
  queryKey: ["collectors"],
  queryFn: api.collectors,
  refetchInterval: 3000,
});
const docker = computed(() => collectors.value?.["docker"]);
const collectNow = useMutation({
  mutationFn: () => api.collectNow("docker"),
});

// Step 2: a backup repository (restic, borg or kopia).
const { data: repos } = useQuery(reposQuery);
const repoKindSel = ref<RepoKind>("restic");
const kindInfo = computed(() => repoKind(repoKindSel.value));
const repoURI = ref("");
const repoPassword = ref("");
const repoErr = ref("");
const addRepo = useMutation({
  mutationFn: () => api.createRepo(repoKindSel.value, repoURI.value, repoPassword.value),
  onSuccess: () => {
    repoErr.value = "";
    repoURI.value = "";
    repoPassword.value = "";
    qc.invalidateQueries({ queryKey: ["repos"] });
  },
  onError: (e) => (repoErr.value = e instanceof Error ? e.message : "Failed."),
});

const reposPending = computed(() => repos.value?.some((r) => r.status.state === "pending") ?? false);
const reposFailed = computed(() => repos.value?.some((r) => r.status.state === "failed") ?? false);

// Step 3: live inventory.
const { data: services } = useQuery({
  queryKey: ["services"],
  queryFn: api.services,
  refetchInterval: 3000,
});

// Step 4: triage.
const { data: triage } = useQuery({
  queryKey: ["triage"],
  queryFn: api.triage,
  refetchInterval: 3000,
});
const decide = useMutation({
  mutationFn: ({ id, decision }: { id: string; decision: "confirm" | "reject" }) => api.decide(id, decision),
  onSuccess: () => {
    qc.invalidateQueries({ queryKey: ["triage"] });
    qc.invalidateQueries({ queryKey: ["services"] });
  },
});

// Step 5: first runbook + drills.
const exported = ref(false);
const exportRunbook = useMutation({
  mutationFn: api.exportRunbook,
  onSuccess: () => {
    exported.value = true;
    qc.invalidateQueries({ queryKey: ["runbook-exports"] });
  },
});
const scheduled = ref(false);
const scheduleDefaults = useMutation({
  mutationFn: async () => {
    const svcs = services.value ?? [];
    for (const svc of svcs.filter((s) => s.rpo.mapped)) {
      await api.createDrill({ service_id: svc.id, level: 1 }).catch(() => {});
      await api.createDrill({ service_id: svc.id, level: 2 }).catch(() => {});
    }
  },
  onSuccess: () => (scheduled.value = true),
});

const steps = [
  "Connect Docker",
  "Add a backup repository",
  "Watch the inventory",
  "Confirm mappings",
  "First runbook",
];

const socketProxySnippet = `services:
  socket-proxy:
    image: lscr.io/linuxserver/socket-proxy:3.4.11@sha256:82cd81286ce9b7378d33ed21163fab119dbd36682d165a9e6eff4355ab5fde59
    environment:
      - CONTAINERS=1
      - IMAGES=1
      - NETWORKS=1
      - VOLUMES=1
      - INFO=1
      - POST=0        # observation plane: GET only
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs: [/run]`;
</script>

<template>
  <section class="rf-page rf-page-narrow">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Setup wizard</h1>
        <p class="rf-lede">From zero to a verified restore procedure.</p>
      </div>
    </div>

    <ol class="rf-steps" aria-label="Progress">
      <li
        v-for="(label, i) in steps"
        :key="label"
        :class="i + 1 === step ? 'rf-step-now' : i + 1 < step ? 'rf-step-done' : ''"
        :aria-current="i + 1 === step ? 'step' : undefined"
      >
        <span class="rf-step-n">
          <Check v-if="i + 1 < step" :size="11" aria-hidden="true" />
          <template v-else>{{ i + 1 }}</template>
        </span>
        <span class="rf-step-label">{{ label }}</span>
      </li>
    </ol>

    <!-- Step 1 -->
    <SectionCard v-if="step === 1" title="Connect the Docker observation plane">
      <p class="text-muted mb-3">
        Refloat reads containers, volumes, networks, and Compose labels, never writes. For
        defense in depth, point it at a GET-only socket proxy instead of the raw socket:
      </p>
      <pre class="bg-canvas border border-border rounded-md p-3 overflow-x-auto mb-4"><code>{{ socketProxySnippet }}</code></pre>
      <div class="flex items-center gap-3 mb-4">
        <button
          class="rf-btn rf-btn-primary"
          :disabled="collectNow.isPending.value"
          @click="collectNow.mutate()"
        >
          Run the collector now
        </button>
        <span v-if="docker?.ok" class="text-ok">
          Connected: {{ docker.entities }} entities observed.
        </span>
        <span v-else-if="docker?.error" class="text-failed">{{ docker.error }}</span>
      </div>
      <button class="rf-btn rf-btn-primary" :disabled="!docker?.ok" @click="step = 2">
        Continue
      </button>
    </SectionCard>

    <!-- Step 2 -->
    <SectionCard v-if="step === 2" title="Add your backup repository">
      <p class="text-muted mb-3">
        Read-only access: Refloat lists snapshots and measures real backup age. The password is
        stored age-encrypted and only ever passed to the backup tool.
      </p>
      <form class="space-y-3 mb-4" @submit.prevent="addRepo.mutate()">
        <div class="rf-seg" role="group" aria-label="Backup tool">
          <button
            v-for="k in repoKinds"
            :key="k.kind"
            type="button"
            :aria-pressed="repoKindSel === k.kind"
            @click="repoKindSel = k.kind"
          >
            {{ k.label }}
          </button>
        </div>
        <input v-model="repoURI" required :placeholder="kindInfo.placeholder" aria-label="Repository URI" class="rf-input rf-mono" />
        <p class="rf-hint m-0">{{ kindInfo.hint }}</p>
        <input
          v-model="repoPassword"
          :required="kindInfo.passwordRequired"
          type="password"
          :placeholder="kindInfo.passwordRequired ? 'repository password' : 'passphrase (optional)'"
          aria-label="Repository password"
          autocomplete="off"
          class="rf-input"
        />
        <button type="submit" :disabled="addRepo.isPending.value" class="rf-btn rf-btn-primary">Add repository</button>
        <p v-if="repoErr" role="alert" class="text-xs text-failed">{{ repoErr }}</p>
      </form>
      <ul class="space-y-3 mb-4" aria-label="Repositories">
        <li v-for="r in repos" :key="r.id" class="space-y-1">
          <div class="flex items-center gap-2 min-w-0">
            <span class="rf-chip shrink-0">{{ r.kind }}</span>
            <code class="text-xs break-all">{{ repoAddress(r) }}</code>
          </div>
          <RepoStatus :repo="r" />
        </li>
      </ul>
      <p v-if="reposFailed" class="rf-hint mb-4">
        You can continue and correct this later: remove the repository in Settings and add it again.
      </p>
      <div class="flex gap-2">
        <button class="rf-btn" @click="step = 1">Back</button>
        <button class="rf-btn rf-btn-primary" :disabled="!repos || repos.length === 0 || reposPending" @click="step = 3">Continue</button>
        <button class="rf-btn rf-btn-quiet" @click="step = 3">Skip for now</button>
      </div>
    </SectionCard>

    <!-- Step 3 -->
    <SectionCard v-if="step === 3" title="Your lab, as observed">
      <p class="text-muted mb-3">
        Services are synthesized from Compose projects and containers; this list updates live.
      </p>
      <ul class="space-y-1 mb-4">
        <li v-for="s in services" :key="s.id" class="flex justify-between">
          <span>{{ s.name }}</span>
          <span class="text-muted tabular-nums">{{ s.live_members }} container(s)</span>
        </li>
        <li v-if="!services || services.length === 0" class="text-muted">Nothing yet: waiting for the collector…</li>
      </ul>
      <div class="flex gap-2">
        <button class="rf-btn" @click="step = 2">Back</button>
        <button class="rf-btn rf-btn-primary" :disabled="!services || services.length === 0" @click="step = 4">Continue</button>
      </div>
    </SectionCard>

    <!-- Step 4 -->
    <SectionCard v-if="step === 4" title="Confirm what backs up what">
      <p class="text-muted mb-3">
        The heuristics matched backup paths to services. Confirm the right ones: this is what
        turns "probably backed up" into a measured RPO.
      </p>
      <ul class="space-y-2 mb-4">
        <li v-for="item in triage" :key="item.id" class="flex items-center justify-between gap-3 border-b last:border-0 border-border pb-2">
          <div class="min-w-0">
            <span class="font-medium">{{ item.service_name }}</span>
            <span class="text-muted"> ← </span>
            <code class="text-xs break-all">{{ item.parsed_subject.path }}</code>
            <span class="text-muted text-xs"> ({{ (item.confidence * 100).toFixed(0) }}%)</span>
          </div>
          <div class="flex gap-1 shrink-0">
            <button class="rf-btn rf-btn-primary rf-btn-sm" aria-label="Confirm" @click="decide.mutate({ id: item.id, decision: 'confirm' })"><Check :size="12" aria-hidden="true" /></button>
            <button class="rf-btn rf-btn-sm" aria-label="Reject" @click="decide.mutate({ id: item.id, decision: 'reject' })"><X :size="12" aria-hidden="true" /></button>
          </div>
        </li>
        <li v-if="!triage || triage.length === 0" class="text-muted">Queue is empty.</li>
      </ul>
      <div class="flex gap-2">
        <button class="rf-btn" @click="step = 3">Back</button>
        <button class="rf-btn rf-btn-primary" @click="step = 5">Continue</button>
      </div>
    </SectionCard>

    <!-- Step 5 -->
    <SectionCard v-if="step === 5" title="Export your first runbook">
      <p class="text-muted mb-4">
        Everything observed and confirmed so far becomes a printable recovery document. Then let
        the drills start proving it.
      </p>
      <div class="space-y-3 mb-4">
        <div class="flex items-center gap-3">
          <button class="rf-btn rf-btn-primary" :disabled="exportRunbook.isPending.value" @click="exportRunbook.mutate()">
            Generate runbook
          </button>
          <span v-if="exported" class="text-ok">
            Done: download it in the
            <router-link to="/runbook" class="rf-link">Runbook Studio</router-link>.
          </span>
        </div>
        <div class="flex items-center gap-3">
          <button class="rf-btn" :disabled="scheduleDefaults.isPending.value" @click="scheduleDefaults.mutate()">
            Schedule daily L1 and weekly L2 drills for mapped services
          </button>
          <span v-if="scheduled" class="text-ok">Scheduled.</span>
        </div>
      </div>
      <div class="flex gap-2">
        <button class="rf-btn" @click="step = 4">Back</button>
        <router-link to="/" class="rf-btn rf-btn-primary">Finish</router-link>
      </div>
    </SectionCard>
  </section>
</template>
