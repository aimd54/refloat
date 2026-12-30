<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { ArrowLeft, FileText, Package } from "lucide-vue-next";
import { api, repoAddress, fmtWhen, fmtDuration, levelNames, type Entity } from "../api";
import ScoreBadge from "../components/ScoreBadge.vue";
import TierBadge from "../components/TierBadge.vue";
import RpoCell from "../components/RpoCell.vue";
import StatusPill from "../components/StatusPill.vue";
import SectionCard from "../components/SectionCard.vue";
import ChangeTypeBadge from "../components/ChangeTypeBadge.vue";
import TranscriptModal from "../components/TranscriptModal.vue";
import StateGlyph from "../components/StateGlyph.vue";
import { runState } from "../state";

const route = useRoute();
const qc = useQueryClient();
const id = computed(() => route.params.id as string);

const { data, isError, error } = useQuery({
  queryKey: ["services", id],
  queryFn: () => api.service(id.value),
});
const { data: repos } = useQuery({ queryKey: ["repos"], queryFn: api.repos });

// A mapping's subject is {"repo_id", "path"}: show the path, and the
// repository by its URI.
function subject(raw: string): { path: string; repo: string } {
  try {
    const s = JSON.parse(raw) as { repo_id?: string; path?: string };
    if (typeof s.path === "string") {
      const found = repos.value?.find((r) => r.id === s.repo_id);
      const repo = found ? repoAddress(found) : (s.repo_id ?? "");
      return { path: s.path, repo };
    }
  } catch {
    /* not a structured subject */
  }
  return { path: raw, repo: "" };
}

const { data: runs } = useQuery({
  queryKey: ["drill-runs", id],
  queryFn: () => api.drillRuns({ service_id: id.value }),
});
const { data: timeline } = useQuery({
  queryKey: ["timeline", "service", id],
  queryFn: () => api.timeline({ service: id.value, limit: 20 }),
});
const recentChanges = computed(() => (timeline.value?.cycles ?? []).flatMap((c) => c.changes));

// The last runs as bars, oldest left: height is
// the restore time, and a run that was not ok carries its glyph too.
const bars = computed(() =>
  [...(runs.value ?? [])]
    .slice(0, 16)
    .reverse()
    .map((r) => ({ id: r.id, state: runState(r.status), h: r.rto_ms ? Math.min(24, Math.max(6, Math.sqrt(r.rto_ms / 1000) * 2)) : 6 })),
);

// Editable fields (tier / display name / notes).
const editTier = ref("");
const editDisplay = ref("");
const editNotes = ref("");
watch(
  data,
  (d) => {
    if (!d) return;
    editTier.value = d.service.tier;
    editDisplay.value = d.service.display_name ?? "";
    editNotes.value = d.service.notes ?? "";
  },
  { immediate: true },
);

const save = useMutation({
  mutationFn: () =>
    api.updateService(id.value, {
      display_name: editDisplay.value,
      tier: editTier.value,
      notes: editNotes.value,
    }),
  onSuccess: () => {
    qc.invalidateQueries({ queryKey: ["services"] });
  },
});

interface MountRow {
  text: string;
}
function mounts(e: Entity): MountRow[] {
  const raw = (e.attrs?.mounts as { type?: string; name?: string; source?: string; destination?: string; rw?: boolean }[]) ?? [];
  return raw
    .filter((m) => m.rw)
    .map((m) => ({
      text: m.type === "volume" ? `${m.name} → ${m.destination}` : `${m.source} → ${m.destination}`,
    }));
}

const containers = computed(() => (data.value?.members ?? []).filter((m) => m.kind === "Container"));

const transcriptRun = ref<string | null>(null);
</script>

<template>
  <section class="rf-page">
    <router-link to="/" class="rf-link inline-flex items-center gap-1 mb-3 text-xs">
      <ArrowLeft :size="12" aria-hidden="true" />Services
    </router-link>

    <p v-if="isError" class="rf-status rf-status-failed" role="status">
      This service could not be loaded: {{ error instanceof Error ? error.message : "request failed" }}
    </p>

    <template v-if="data">
      <div class="rf-page-head">
        <div class="min-w-0">
          <div class="flex items-center gap-3 flex-wrap">
            <h1 class="rf-h1">{{ data.service.display_name || data.service.name }}</h1>
            <TierBadge :tier="data.service.tier" />
          </div>
          <p class="rf-lede">
            <code>{{ data.service.name }}</code> · origin {{ data.service.origin }}
          </p>
        </div>
        <dl class="flex gap-6 m-0">
          <div>
            <dt class="rf-label">Confidence</dt>
            <dd class="m-0 mt-1 text-[15px]"><ScoreBadge :score="data.score" /></dd>
          </div>
          <div>
            <dt class="rf-label">Measured RPO</dt>
            <dd class="m-0 mt-1 text-[15px]"><RpoCell :rpo="data.rpo" /></dd>
          </div>
          <div v-if="bars.length">
            <dt class="rf-label">Last {{ bars.length }} drills</dt>
            <dd class="m-0 mt-1">
              <span
                class="rf-bars"
                role="img"
                :aria-label="`last ${bars.length} drills: ${bars.map((b) => b.state).join(', ')}`"
              >
                <span v-for="b in bars" :key="b.id" class="rf-run">
                  <StateGlyph v-if="b.state !== 'ok'" :state="b.state" :size="8" />
                  <i :class="['rf-bar', `rf-bar-${b.state}`]" :style="{ height: `${b.h}px` }" />
                </span>
              </span>
            </dd>
          </div>
        </dl>
      </div>

      <div class="rf-grid rf-grid-2">
        <SectionCard title="Confidence inputs">
          <dl class="rf-dl">
            <dt>Deepest passed level</dt>
            <dd>
              {{ data.score.inputs.deepest_level >= 0 ? "L" + data.score.inputs.deepest_level : "never" }}
              <span class="text-muted">(W={{ data.score.inputs.w_depth.toFixed(2) }})</span>
            </dd>
            <dt>Last pass</dt>
            <dd>{{ fmtWhen(data.score.inputs.last_pass) }}</dd>
            <dt>Recency decay</dt>
            <dd>{{ data.score.inputs.recency_decay.toFixed(2) }}</dd>
            <dt>RPO factor</dt>
            <dd>{{ data.score.inputs.rpo_factor.toFixed(2) }}</dd>
            <dt>Volume coverage</dt>
            <dd>{{ data.score.inputs.volume_coverage.toFixed(2) }}</dd>
          </dl>
        </SectionCard>

        <SectionCard title="Service settings">
          <form class="rf-form" @submit.prevent="save.mutate()">
            <div class="grid grid-cols-2 gap-3">
              <div class="rf-field">
                <label for="display">Display name</label>
                <input id="display" v-model="editDisplay" class="rf-input" />
              </div>
              <div class="rf-field">
                <label for="tier">Criticality tier</label>
                <select id="tier" v-model="editTier" class="rf-input">
                  <option value="gold">gold</option>
                  <option value="silver">silver</option>
                  <option value="bronze">bronze</option>
                </select>
              </div>
            </div>
            <div class="rf-field">
              <label for="notes">Notes</label>
              <textarea id="notes" v-model="editNotes" rows="2" class="rf-input"></textarea>
            </div>
            <div class="flex items-center gap-3">
              <button type="submit" :disabled="save.isPending.value" class="rf-btn rf-btn-primary">Save</button>
              <span v-if="save.isSuccess.value" class="rf-msg-ok">Saved.</span>
              <span v-if="save.isError.value" class="rf-msg-failed">{{
                save.error.value instanceof Error ? save.error.value.message : "Failed."
              }}</span>
            </div>
          </form>
        </SectionCard>

        <SectionCard title="Containers">
          <ul class="space-y-3 m-0 p-0 list-none">
            <li v-for="c in containers" :key="c.id">
              <div class="font-semibold flex items-center gap-2">
                <Package :size="13" class="text-muted" aria-hidden="true" />
                {{ (c.attrs.compose_service as string) || (c.attrs.name as string) }}
                <span v-if="c.deleted_at" class="rf-state rf-st-failed text-xs"><StateGlyph state="failed" :size="9" /><b class="rf-word">gone</b></span>
              </div>
              <div class="text-muted rf-mono break-all mt-0.5">
                {{ (c.attrs.repo_digest as string) || (c.attrs.image as string) }}
              </div>
              <ul v-if="mounts(c).length" class="mt-1 text-muted list-none p-0">
                <li v-for="m in mounts(c)" :key="m.text" class="rf-mono">{{ m.text }}</li>
              </ul>
            </li>
            <li v-if="containers.length === 0" class="text-muted">No containers.</li>
          </ul>
        </SectionCard>

        <SectionCard title="Backup mappings">
          <ul class="space-y-2 m-0 p-0 list-none">
            <li v-for="m in data.mappings" :key="m.id" class="flex items-center justify-between gap-3">
              <span class="min-w-0">
                <code class="break-all">{{ subject(m.subject).path }}</code>
                <span v-if="subject(m.subject).repo" class="block text-muted text-xs break-all">in {{ subject(m.subject).repo }}</span>
              </span>
              <StatusPill :status="m.status" of="mapping" />
            </li>
            <li v-if="data.mappings.length === 0" class="text-muted">
              None. Add repositories in Settings; suggestions appear in Triage.
            </li>
          </ul>
        </SectionCard>
      </div>

      <SectionCard title="Drill history" class="mt-3">
        <div class="rf-table-wrap">
          <table class="rf-table">
            <thead>
              <tr>
                <th scope="col">Started</th>
                <th scope="col">Status</th>
                <th scope="col">Failure</th>
                <th scope="col">Measured RTO</th>
                <th scope="col">Summary</th>
                <th scope="col">Evidence</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in runs" :key="r.id">
                <td class="whitespace-nowrap">{{ fmtWhen(r.started_at) }}</td>
                <td><StatusPill :status="r.status" /></td>
                <td><code>{{ r.failure_kind || "none" }}</code></td>
                <td>{{ r.rto_ms ? fmtDuration(r.rto_ms / 1000) : "none" }}</td>
                <td class="text-muted max-w-md truncate" :title="r.summary">{{ r.summary || "none" }}</td>
                <td class="whitespace-nowrap">
                  <button class="rf-link inline-flex items-center gap-1" @click="transcriptRun = r.id">
                    <FileText :size="12" aria-hidden="true" />transcript
                  </button>
                  <a v-if="r.evidence_path" :href="`/api/v1/drill-runs/${r.id}/evidence`" class="rf-link ml-3">bundle</a>
                </td>
              </tr>
              <tr v-if="!runs || runs.length === 0">
                <td colspan="6" class="text-muted">
                  No drills yet: schedule one in the
                  <router-link to="/drills" class="rf-link">Drill Center</router-link>.
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <p class="rf-hint mt-3 mb-0">Levels: {{ Object.values(levelNames).join(" · ") }}</p>
      </SectionCard>

      <SectionCard title="Recent changes" class="mt-3">
        <ul v-if="recentChanges.length" class="rf-changes">
          <li v-for="c in recentChanges" :key="c.id">
            <ChangeTypeBadge :type="c.change_type" />
            <span class="rf-chip">{{ c.kind }}</span>
            <code class="break-all">{{ c.label }}</code>
            <span v-if="c.detail?.fields?.length" class="text-muted text-xs hidden sm:block">
              {{ c.detail.fields.join(", ") }}
            </span>
            <span class="text-muted text-xs ml-auto shrink-0 whitespace-nowrap">{{ fmtWhen(c.created_at) }}</span>
          </li>
        </ul>
        <p v-else class="text-muted m-0">
          No recorded changes yet. Drift for this service's containers and volumes will appear here
          after a few collection cycles; see the full
          <router-link to="/timeline" class="rf-link">Timeline</router-link>.
        </p>
      </SectionCard>
    </template>

    <TranscriptModal v-if="transcriptRun" :run-id="transcriptRun" @close="transcriptRun = null" />
  </section>
</template>
