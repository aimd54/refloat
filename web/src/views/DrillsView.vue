<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, ref } from "vue";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { ArrowLeftRight, FileText, Pause, Play, Trash2 } from "lucide-vue-next";
import { api, evidenceNote, fmtWhen, fmtDuration, levelNames } from "../api";
import StatusPill from "../components/StatusPill.vue";
import SectionCard from "../components/SectionCard.vue";
import TranscriptModal from "../components/TranscriptModal.vue";
import StateTag from "../components/StateTag.vue";

const qc = useQueryClient();

const { data: drills } = useQuery({ queryKey: ["drills"], queryFn: api.drills });
const { data: services } = useQuery({ queryKey: ["services"], queryFn: api.services });
const { data: runs } = useQuery({ queryKey: ["drill-runs"], queryFn: () => api.drillRuns() });
const { data: runnersResp } = useQuery({ queryKey: ["drill-runners"], queryFn: api.drillRunners });

// Only offer a runner choice when more than the default local one exists.
const runners = computed(() => runnersResp.value?.runners ?? ["local"]);
const hasRemoteRunners = computed(() => runners.value.length > 1);

const svcName = computed(() => {
  const m = new Map<string, string>();
  services.value?.forEach((s) => m.set(s.id, s.display_name || s.name));
  return m;
});
const drillLabel = computed(() => {
  const m = new Map<string, string>();
  drills.value?.forEach((d) => m.set(d.id, `${svcName.value.get(d.service_id) ?? "?"} · L${d.level}`));
  return m;
});

const newService = ref("");
const newLevel = ref(1);
const newSchedule = ref("");
const newRunner = ref("local");
const formError = ref("");

const create = useMutation({
  mutationFn: () =>
    api.createDrill({
      service_id: newService.value,
      level: newLevel.value,
      schedule: newSchedule.value || undefined,
      runner: newRunner.value !== "local" ? newRunner.value : undefined,
    }),
  onSuccess: () => {
    formError.value = "";
    newSchedule.value = "";
    qc.invalidateQueries({ queryKey: ["drills"] });
  },
  onError: (e) => {
    formError.value = e instanceof Error ? e.message : "Failed.";
  },
});

const runNow = useMutation({
  mutationFn: (id: string) => api.runDrill(id),
  onSuccess: () => qc.invalidateQueries({ queryKey: ["drill-runs"] }),
});
const toggle = useMutation({
  mutationFn: ({ id, enabled, schedule }: { id: string; enabled: boolean; schedule: string }) =>
    api.updateDrill(id, { enabled, schedule }),
  onSuccess: () => qc.invalidateQueries({ queryKey: ["drills"] }),
});
const remove = useMutation({
  mutationFn: (id: string) => api.deleteDrill(id),
  onSuccess: () => qc.invalidateQueries({ queryKey: ["drills"] }),
});

const transcriptRun = ref<string | null>(null);
</script>

<template>
  <section class="rf-page">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Drill Center</h1>
        <p class="rf-lede">
          Drills restore real backups into isolated, budgeted sandboxes and measure the result.
          Passed drills stamp the runbook; failures notify.
        </p>
      </div>
    </div>

    <div class="rf-grid rf-grid-2 mb-3">
      <SectionCard title="Scheduled drills">
        <ul class="m-0 p-0 list-none">
          <li
            v-for="d in drills"
            :key="d.id"
            class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-2 border-b last:border-0 border-border first:pt-0"
          >
            <div class="min-w-0">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="font-semibold">{{ svcName.get(d.service_id) ?? d.service_id }}</span>
                <span class="text-muted">{{ levelNames[d.level] ?? "L" + d.level }}</span>
                <span v-if="d.runner && d.runner !== 'local'" class="rf-chip">
                  <ArrowLeftRight :size="10" aria-hidden="true" />{{ d.runner }}
                </span>
              </div>
              <div class="flex items-center gap-2 mt-0.5">
                <code class="text-muted whitespace-nowrap">{{ d.schedule }}</code>
                <StateTag v-if="!d.enabled" state="unknown" label="paused" />
              </div>
            </div>
            <div class="flex gap-1.5 shrink-0">
              <button
                class="rf-btn rf-btn-primary rf-btn-sm"
                :disabled="runNow.isPending.value"
                @click="runNow.mutate(d.id)"
              >
                <Play :size="11" aria-hidden="true" />Run now
              </button>
              <button
                class="rf-btn rf-btn-sm"
                @click="toggle.mutate({ id: d.id, enabled: !d.enabled, schedule: d.schedule })"
              >
                <component :is="d.enabled ? Pause : Play" :size="11" aria-hidden="true" />{{ d.enabled ? "Pause" : "Resume" }}
              </button>
              <button class="rf-btn rf-btn-danger rf-btn-sm" :aria-label="`Delete drill ${drillLabel.get(d.id)}`" @click="remove.mutate(d.id)">
                <Trash2 :size="11" aria-hidden="true" />
              </button>
            </div>
          </li>
          <li v-if="!drills || drills.length === 0" class="text-muted">No drills scheduled yet.</li>
        </ul>
      </SectionCard>

      <SectionCard title="Schedule a drill">
        <form class="rf-form" @submit.prevent="create.mutate()">
          <div class="rf-field">
            <label for="d-svc">Service</label>
            <select id="d-svc" v-model="newService" required class="rf-input">
              <option v-for="s in services" :key="s.id" :value="s.id">{{ s.display_name || s.name }}</option>
            </select>
          </div>
          <div class="rf-field">
            <label for="d-level">Level</label>
            <select id="d-level" v-model.number="newLevel" class="rf-input">
              <option :value="0">{{ levelNames[0] }}</option>
              <option :value="1">{{ levelNames[1] }}</option>
              <option :value="2">{{ levelNames[2] }}</option>
              <option :value="3">{{ levelNames[3] }} (PostgreSQL)</option>
              <option :value="4">{{ levelNames[4] }}</option>
            </select>
            <p v-if="newLevel === 4" class="rf-hint m-0">
              Boots the whole stack from restored data in an isolated sandbox and probes it. This is the deepest, slowest drill.
            </p>
          </div>
          <div v-if="hasRemoteRunners" class="rf-field">
            <label for="d-runner">Runner</label>
            <select id="d-runner" v-model="newRunner" class="rf-input">
              <option v-for="rn in runners" :key="rn" :value="rn">{{ rn }}</option>
            </select>
            <p class="rf-hint m-0">
              Which Docker engine builds the sandbox. Remote runners need the backup repo reachable from this host.
            </p>
          </div>
          <div class="rf-field">
            <label for="d-cron">Cron schedule <span class="opacity-70">(blank = sensible default)</span></label>
            <input id="d-cron" v-model="newSchedule" placeholder="0 3 * * 1" class="rf-input rf-mono" />
          </div>
          <p v-if="formError" class="rf-msg-failed m-0">{{ formError }}</p>
          <div>
            <button type="submit" :disabled="create.isPending.value || !newService" class="rf-btn rf-btn-primary">
              Schedule
            </button>
          </div>
        </form>
      </SectionCard>
    </div>

    <SectionCard title="Recent runs">
      <div class="rf-table-wrap">
        <table class="rf-table">
          <thead>
            <tr>
              <th scope="col">Drill</th>
              <th scope="col">Started</th>
              <th scope="col">Status</th>
              <th scope="col">Failure</th>
              <th scope="col">RTO</th>
              <th scope="col">Evidence</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in runs" :key="r.id">
              <td class="font-semibold">{{ drillLabel.get(r.drill_id) ?? r.drill_id.slice(0, 8) }}</td>
              <td class="whitespace-nowrap">{{ fmtWhen(r.started_at) }}</td>
              <td>
                <StatusPill :status="r.status" />
                <span v-if="evidenceNote(r)" class="block text-muted text-xs mt-0.5">{{ evidenceNote(r) }}</span>
              </td>
              <td><code>{{ r.failure_kind || "none" }}</code></td>
              <td>{{ r.rto_ms ? fmtDuration(r.rto_ms / 1000) : "none" }}</td>
              <td class="whitespace-nowrap">
                <button class="rf-link inline-flex items-center gap-1" @click="transcriptRun = r.id">
                  <FileText :size="12" aria-hidden="true" />transcript
                </button>
                <a v-if="r.evidence_path" :href="`/api/v1/drill-runs/${r.id}/evidence`" class="rf-link ml-3">bundle</a>
              </td>
            </tr>
            <tr v-if="!runs || runs.length === 0">
              <td colspan="6" class="text-muted">No runs yet.</td>
            </tr>
          </tbody>
        </table>
      </div>
    </SectionCard>

    <TranscriptModal v-if="transcriptRun" :run-id="transcriptRun" @close="transcriptRun = null" />
  </section>
</template>
