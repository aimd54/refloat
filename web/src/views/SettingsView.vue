<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, reactive, ref, watch } from "vue";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { api, repoAddress, fmtWhen, levelNames } from "../api";
import LegalLinks from "../components/LegalLinks.vue";
import SectionCard from "../components/SectionCard.vue";
import { repoKind, repoKinds, type RepoKind } from "../repoKinds";
import { reposQuery } from "../repoStatus";
import RepoStatus from "../components/RepoStatus.vue";
import { runnerCheckQuery } from "../runnerStatus";
import RunnerStatus from "../components/RunnerStatus.vue";
import RpoCell from "../components/RpoCell.vue";
import StatusPill from "../components/StatusPill.vue";
import StateTag from "../components/StateTag.vue";
import StateGlyph from "../components/StateGlyph.vue";
import { useVersion } from "../version";

const version = useVersion();

const qc = useQueryClient();
const { data: settings } = useQuery({ queryKey: ["settings"], queryFn: api.settings });
const { data: repos } = useQuery(reposQuery);
const { data: notifications } = useQuery({ queryKey: ["notifications"], queryFn: api.notifications });
const { data: metricsStatus } = useQuery({ queryKey: ["metrics-status"], queryFn: api.metricsStatus });
const { data: selfDrill } = useQuery({ queryKey: ["self-drill"], queryFn: api.selfDrill });

// ---- Repositories ----
const repoKindSel = ref<RepoKind>("restic");
const kindInfo = computed(() => repoKind(repoKindSel.value));
const repoURI = ref("");
const repoPassword = ref("");
const repoMsg = ref("");
const addRepo = useMutation({
  mutationFn: () => api.createRepo(repoKindSel.value, repoURI.value, repoPassword.value),
  onSuccess: () => {
    repoMsg.value = "Repository added.";
    repoURI.value = "";
    repoPassword.value = "";
    qc.invalidateQueries({ queryKey: ["repos"] });
  },
  onError: (e) => (repoMsg.value = e instanceof Error ? e.message : "Failed."),
});
const dropRepo = useMutation({
  mutationFn: (id: string) => api.deleteRepo(id),
  onSuccess: () => qc.invalidateQueries({ queryKey: ["repos"] }),
});

// ---- Generic settings forms, hydrated from GET /settings ----
const lab = reactive({ name: "" });
const ntfy = reactive({ url: "", topic: "" });
const ntfyToken = ref("");
const emergency = reactive({
  system_overview: "",
  password_manager_location: "",
  direct_access_steps: "",
  contacts: "",
  extra_notes: "",
});
const rpoPolicy = reactive({ gold_hours: 24, silver_hours: 72, bronze_hours: 168 });
const retention = reactive({ observation_days: 14, evidence_days: 90, exports_keep: 10, change_days: 90 });
const metricsCfg = reactive({ enabled: false });
const metricsToken = ref("");

// Drill runners: named remote Docker engines for the drill plane.
interface RunnerProfile {
  name: string;
  docker_host: string;
}
const runnerProfiles = ref<RunnerProfile[]>([]);
const newRunnerName = ref("");
const newRunnerHost = ref("");
const runnerMsg = ref("");
const localRunnerHost = computed(
  () => (settings.value?.["drill.runner"] as { docker_host?: string } | undefined)?.docker_host ?? "",
);

watch(
  settings,
  (s) => {
    if (!s) return;
    Object.assign(lab, { name: "" }, (s["runbook.lab"] as object) ?? {});
    Object.assign(ntfy, { url: "", topic: "" }, (s["notify.ntfy"] as object) ?? {});
    Object.assign(emergency, (s["emergency.facts"] as object) ?? {});
    Object.assign(rpoPolicy, (s["rpo.policy"] as object) ?? {});
    Object.assign(retention, (s["retention.policy"] as object) ?? {});
    metricsCfg.enabled = Boolean(s["metrics.enabled"]);
    const dr = s["drill.runners"] as { profiles?: RunnerProfile[] } | undefined;
    runnerProfiles.value = dr?.profiles ?? [];
  },
  { immediate: true },
);

const saveRunners = useMutation({
  mutationFn: (_added?: RunnerProfile) => api.putSetting("drill.runners", { profiles: runnerProfiles.value }),
  onSuccess: (_data, added) => {
    runnerMsg.value = "";
    if (added) void qc.prefetchQuery(runnerCheckQuery(added.name, added.docker_host));
    qc.invalidateQueries({ queryKey: ["settings"] });
    qc.invalidateQueries({ queryKey: ["drill-runners"] });
  },
  onError: (e) => (runnerMsg.value = e instanceof Error ? e.message : "Failed."),
});
function addRunner() {
  const name = newRunnerName.value.trim();
  const host = newRunnerHost.value.trim();
  if (name === "" || host === "") return;
  if (name === "local" || runnerProfiles.value.some((p) => p.name === name)) {
    runnerMsg.value = "That runner name is already taken.";
    return;
  }
  const added = { name, docker_host: host };
  runnerProfiles.value = [...runnerProfiles.value, added];
  newRunnerName.value = "";
  newRunnerHost.value = "";
  saveRunners.mutate(added);
}
function removeRunner(name: string) {
  runnerProfiles.value = runnerProfiles.value.filter((p) => p.name !== name);
  saveRunners.mutate(undefined);
}

const saveMsg = ref("");
const saveSettings = useMutation({
  mutationFn: async () => {
    await api.putSetting("runbook.lab", lab);
    await api.putSetting("notify.ntfy", ntfy);
    await api.putSetting("emergency.facts", emergency);
    await api.putSetting("rpo.policy", rpoPolicy);
    await api.putSetting("retention.policy", retention);
    await api.putSetting("metrics.enabled", metricsCfg.enabled);
    if (ntfyToken.value.trim() !== "") {
      await api.putNtfyToken(ntfyToken.value.trim());
      ntfyToken.value = "";
    }
    if (metricsToken.value.trim() !== "") {
      await api.putMetricsToken(metricsToken.value.trim());
      metricsToken.value = "";
    }
  },
  onSuccess: () => {
    saveMsg.value = "Saved.";
    qc.invalidateQueries({ queryKey: ["settings"] });
    qc.invalidateQueries({ queryKey: ["metrics-status"] });
  },
  onError: (e) => (saveMsg.value = e instanceof Error ? e.message : "Failed."),
});

const clearMetricsToken = useMutation({
  mutationFn: api.deleteMetricsToken,
  onSuccess: () => qc.invalidateQueries({ queryKey: ["metrics-status"] }),
});

// ---- Self-protection (Refloat drills its own backup) ----
const selfRepo = ref("");
const selfPath = ref("");
const selfMsg = ref("");
watch(
  selfDrill,
  (s) => {
    if (!s) return;
    selfRepo.value = s.repo_id ?? selfRepo.value;
    selfPath.value = s.path || selfPath.value || s.data_dir;
  },
  { immediate: true },
);
function repoUri(id?: string): string {
  const found = repos.value?.find((r) => r.id === id);
  return found ? repoAddress(found) : (id ?? "");
}
const setupSelf = useMutation({
  mutationFn: () => api.setupSelfDrill(selfRepo.value, selfPath.value.trim()),
  onSuccess: () => {
    selfMsg.value = "Self-protection configured. L1 and L2 drills are scheduled for the refloat service.";
    qc.invalidateQueries({ queryKey: ["self-drill"] });
    qc.invalidateQueries({ queryKey: ["services"] });
    qc.invalidateQueries({ queryKey: ["drills"] });
  },
  onError: (e) => (selfMsg.value = e instanceof Error ? e.message : "Failed."),
});

const testMsg = ref("");
const testNtfy = useMutation({
  mutationFn: api.testNotification,
  onSuccess: () => (testMsg.value = "Test message delivered."),
  onError: (e) => (testMsg.value = e instanceof Error ? e.message : "Delivery failed."),
});

const inputCls =
  "rf-input";
</script>

<template>
  <section class="rf-page">
    <div class="rf-page-head">
      <div>
        <h1 class="rf-h1">Settings</h1>
        <p class="rf-lede">Repositories and runners save on their own; everything else saves together from the bar below.</p>
      </div>
    </div>

    <div class="rf-grid rf-grid-2">
      <SectionCard title="Backup repositories (read-only observation)">
        <ul class="space-y-2 mb-4">
          <li v-for="r in repos" :key="r.id" class="space-y-1">
            <div class="flex items-center justify-between gap-2">
              <span class="flex items-center gap-2 min-w-0">
                <span class="rf-chip shrink-0">{{ r.kind }}</span>
                <code class="text-xs break-all">{{ repoAddress(r) }}</code>
              </span>
              <button
                class="rf-btn rf-btn-danger rf-btn-sm shrink-0"
                @click="dropRepo.mutate(r.id)"
              >
                Remove
              </button>
            </div>
            <RepoStatus :repo="r" />
          </li>
          <li v-if="!repos || repos.length === 0" class="text-muted">No repositories yet.</li>
        </ul>
        <form class="space-y-3" @submit.prevent="addRepo.mutate()">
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
          <div>
            <label for="r-uri" class="block text-xs text-muted mb-1">Repository URI</label>
            <input id="r-uri" v-model="repoURI" required :placeholder="kindInfo.placeholder" :class="inputCls + ' rf-mono'" />
            <p class="rf-hint mt-1 mb-0">{{ kindInfo.hint }}</p>
          </div>
          <div>
            <label for="r-pass" class="block text-xs text-muted mb-1">
              {{ repoKindSel === "borg" ? "Passphrase" : "Repository password" }}
              <span class="text-muted">(stored age-encrypted{{ kindInfo.passwordRequired ? "" : "; optional" }})</span>
            </label>
            <input id="r-pass" v-model="repoPassword" type="password" :required="kindInfo.passwordRequired" autocomplete="off" :class="inputCls" />
          </div>
          <button type="submit" :disabled="addRepo.isPending.value" class="rf-btn rf-btn-primary">
            Add repository
          </button>
          <p v-if="repoMsg" :role="addRepo.isError.value ? 'alert' : 'status'" class="text-xs" :class="addRepo.isError.value ? 'text-failed' : 'text-ok'">{{ repoMsg }}</p>
        </form>
      </SectionCard>

      <SectionCard title="Self-protection (Refloat drills itself)">
        <p class="text-xs text-muted mb-3">
          Point Refloat at the repository that backs up its own data directory
          (<code class="text-xs">{{ selfDrill?.data_dir }}</code>: the SQLite database and age key).
          It creates a <code>refloat</code> service and schedules weekly L1 + monthly L2 drills, so it
          continuously proves you could restore Refloat itself after losing the box.
        </p>

        <div v-if="selfDrill?.configured" class="mb-4 space-y-2">
          <div class="flex items-center gap-2">
            <StateTag state="ok" label="configured" tint />
            <RpoCell v-if="selfDrill.rpo" :rpo="selfDrill.rpo" />
          </div>
          <p class="text-xs text-muted">
            Backup: <code class="break-all">{{ repoUri(selfDrill.repo_id) }}</code> · <code class="break-all">{{ selfDrill.path }}</code>
          </p>
          <ul class="text-xs text-muted space-y-1">
            <li v-for="d in selfDrill.drills" :key="d.id" class="flex items-center gap-2 flex-wrap">
              <span class="font-medium text-ink">{{ levelNames[d.level] }}</span>
              <span class="text-muted">{{ d.schedule }}</span>
              <StatusPill v-if="d.last_run" :status="d.last_run.status" />
              <span v-else class="text-muted">never run</span>
            </li>
          </ul>
          <router-link to="/drills" class="text-xs rf-link">Manage in the Drill Center →</router-link>
        </div>

        <form class="space-y-3" @submit.prevent="setupSelf.mutate()">
          <div>
            <label for="self-repo" class="block text-xs text-muted mb-1">Repository holding the backup</label>
            <select id="self-repo" v-model="selfRepo" required :class="inputCls">
              <option value="" disabled>Select a repository…</option>
              <option v-for="r in repos" :key="r.id" :value="r.id">{{ r.kind }} · {{ repoAddress(r) }}</option>
            </select>
          </div>
          <div>
            <label for="self-path" class="block text-xs text-muted mb-1">
              Backed-up path <span class="text-muted">(as recorded in your snapshots)</span>
            </label>
            <input id="self-path" v-model="selfPath" required :class="inputCls + ' rf-mono'" />
          </div>
          <button
            type="submit"
            :disabled="setupSelf.isPending.value || !repos || repos.length === 0"
            class="rf-btn rf-btn-primary"
          >
            {{ selfDrill?.configured ? "Update self-protection" : "Set up self-protection" }}
          </button>
          <p v-if="!repos || repos.length === 0" class="text-xs text-muted">Add a repository above first.</p>
          <p v-if="selfMsg" class="text-xs" :class="setupSelf.isError.value ? 'text-failed' : 'text-ok'">{{ selfMsg }}</p>
          <p v-if="selfDrill && !selfDrill.age_key_in_data_dir" class="rf-msg-late flex gap-1.5 items-start">
            <StateGlyph state="late" class="mt-0.5" />Your age key lives outside the data directory: make sure your backup includes it too, or restored credentials are unrecoverable.
          </p>
        </form>
      </SectionCard>

      <SectionCard title="Drill runners (remote engines)">
        <ul class="space-y-2 mb-4">
          <li class="space-y-1">
            <div class="flex items-center justify-between gap-2 text-muted">
              <span><span class="font-medium text-ink">local</span> · this host's drill engine</span>
              <span class="text-xs text-muted">default</span>
            </div>
            <RunnerStatus name="local" :host="localRunnerHost" />
          </li>
          <li v-for="p in runnerProfiles" :key="p.name" class="space-y-1">
            <div class="flex items-center justify-between gap-2">
              <span>
                <span class="font-medium">{{ p.name }}</span>
                <code class="ml-1 text-xs text-muted break-all">{{ p.docker_host }}</code>
              </span>
              <button
                class="rf-btn rf-btn-danger rf-btn-sm shrink-0"
                @click="removeRunner(p.name)"
              >
                Remove
              </button>
            </div>
            <RunnerStatus :name="p.name" :host="p.docker_host" />
          </li>
        </ul>
        <form class="space-y-3" @submit.prevent="addRunner()">
          <div>
            <label for="rn-name" class="block text-xs text-muted mb-1">Name</label>
            <input id="rn-name" v-model="newRunnerName" placeholder="drill-box" :class="inputCls" />
          </div>
          <div>
            <label for="rn-host" class="block text-xs text-muted mb-1">Docker host</label>
            <input id="rn-host" v-model="newRunnerHost" placeholder="tcp://192.0.2.50:2375" :class="inputCls + ' rf-mono'" />
          </div>
          <button type="submit" class="rf-btn rf-btn-primary">
            Add runner
          </button>
          <p v-if="runnerMsg" class="text-xs text-failed">{{ runnerMsg }}</p>
          <p class="text-xs text-muted">
            A second Docker engine that builds drill sandboxes. Point it at a write-capable
            <code>drill-proxy</code>. The backup repo must be reachable from this host; see docs/socket-proxy.md.
          </p>
        </form>
      </SectionCard>

      <SectionCard title="Notifications (ntfy)">
        <div class="space-y-3">
          <div>
            <label for="n-url" class="block text-xs text-muted mb-1">Server URL</label>
            <input id="n-url" v-model="ntfy.url" placeholder="https://ntfy.example.net" :class="inputCls + ' rf-mono'" />
          </div>
          <div>
            <label for="n-topic" class="block text-xs text-muted mb-1">Topic</label>
            <input id="n-topic" v-model="ntfy.topic" placeholder="refloat" :class="inputCls + ' rf-mono'" />
          </div>
          <div>
            <label for="n-token" class="block text-xs text-muted mb-1">
              Access token <span class="text-muted">(optional; stored encrypted; blank keeps the current one)</span>
            </label>
            <input id="n-token" v-model="ntfyToken" type="password" autocomplete="off" :class="inputCls" />
          </div>
          <div class="flex items-center gap-3">
            <button type="button" class="rf-btn" @click="testNtfy.mutate()">
              Send test message
            </button>
            <span v-if="testMsg" class="text-xs" :class="testNtfy.isError.value ? 'text-failed' : 'text-ok'">{{ testMsg }}</span>
          </div>
          <p class="text-xs text-muted">
            Events: drill failures, daily RPO-breach report, and a calm weekly digest.
          </p>
        </div>
      </SectionCard>

      <SectionCard title="Metrics (Prometheus)">
        <div class="space-y-3">
          <label class="flex items-center gap-2">
            <input type="checkbox" v-model="metricsCfg.enabled" class="rounded" />
            Expose a Prometheus <code class="text-xs">/metrics</code> endpoint
          </label>
          <p class="text-xs text-muted">
            Off by default. The endpoint sits outside the login session, so bind Refloat to
            localhost or a trusted network, and optionally require a scrape token below.
          </p>
          <div>
            <label for="m-token" class="block text-xs text-muted mb-1">
              Scrape token
              <span class="text-muted">(optional; stored encrypted; blank keeps the current one)</span>
            </label>
            <input id="m-token" v-model="metricsToken" type="password" autocomplete="off" :class="inputCls" />
          </div>
          <div class="flex items-center gap-3 text-xs">
            <span v-if="metricsStatus?.token_configured" class="text-ok">A scrape token is set.</span>
            <span v-else class="text-muted">No token: the endpoint is open when enabled.</span>
            <button
              v-if="metricsStatus?.token_configured"
              type="button"
              class="rf-btn rf-btn-sm"
              @click="clearMetricsToken.mutate()"
            >
              Clear token
            </button>
          </div>
          <p class="text-xs text-muted">
            Exposes RPO age, restore confidence, drill outcomes, and collector health.
            See <code class="text-xs">docs/metrics.md</code> for a scrape config.
          </p>
        </div>
      </SectionCard>

      <SectionCard title="Emergency card facts">
        <p class="text-xs text-muted mb-3">
          These go on the first page of the runbook: the things observation cannot know.
        </p>
        <div class="space-y-3">
          <div>
            <label for="e-overview" class="block text-xs text-muted mb-1">What this system is</label>
            <input id="e-overview" v-model="emergency.system_overview" :class="inputCls" />
          </div>
          <div>
            <label for="e-pw" class="block text-xs text-muted mb-1">Where the password manager lives</label>
            <input id="e-pw" v-model="emergency.password_manager_location" :class="inputCls" />
          </div>
          <div>
            <label for="e-direct" class="block text-xs text-muted mb-1">Direct access to the data (no services needed)</label>
            <textarea id="e-direct" v-model="emergency.direct_access_steps" rows="2" :class="inputCls"></textarea>
          </div>
          <div>
            <label for="e-contacts" class="block text-xs text-muted mb-1">Who to call</label>
            <input id="e-contacts" v-model="emergency.contacts" :class="inputCls" />
          </div>
          <div>
            <label for="e-notes" class="block text-xs text-muted mb-1">Extra notes</label>
            <textarea id="e-notes" v-model="emergency.extra_notes" rows="2" :class="inputCls"></textarea>
          </div>
        </div>
      </SectionCard>

      <SectionCard title="General">
        <div class="space-y-3">
          <div>
            <label for="g-lab" class="block text-xs text-muted mb-1">Lab name (runbook title)</label>
            <input id="g-lab" v-model="lab.name" placeholder="Homelab" :class="inputCls" />
          </div>
          <fieldset>
            <legend class="block text-xs text-muted mb-1">RPO policy per tier (hours)</legend>
            <div class="grid grid-cols-3 gap-3">
              <div>
                <label for="rpo-g" class="block text-xs text-muted mb-1">gold</label>
                <input id="rpo-g" v-model.number="rpoPolicy.gold_hours" type="number" min="1" :class="inputCls" />
              </div>
              <div>
                <label for="rpo-s" class="block text-xs text-muted mb-1">silver</label>
                <input id="rpo-s" v-model.number="rpoPolicy.silver_hours" type="number" min="1" :class="inputCls" />
              </div>
              <div>
                <label for="rpo-b" class="block text-xs text-muted mb-1">bronze</label>
                <input id="rpo-b" v-model.number="rpoPolicy.bronze_hours" type="number" min="1" :class="inputCls" />
              </div>
            </div>
          </fieldset>
          <fieldset>
            <legend class="block text-xs text-muted mb-1">
              Retention <span class="text-muted">(drill results are never deleted, only bulky artifacts)</span>
            </legend>
            <div class="grid grid-cols-3 gap-3">
              <div>
                <label for="ret-obs" class="block text-xs text-muted mb-1">observations (days)</label>
                <input id="ret-obs" v-model.number="retention.observation_days" type="number" min="1" :class="inputCls" />
              </div>
              <div>
                <label for="ret-ev" class="block text-xs text-muted mb-1">evidence (days)</label>
                <input id="ret-ev" v-model.number="retention.evidence_days" type="number" min="1" :class="inputCls" />
              </div>
              <div>
                <label for="ret-exp" class="block text-xs text-muted mb-1">exports (keep)</label>
                <input id="ret-exp" v-model.number="retention.exports_keep" type="number" min="1" :class="inputCls" />
              </div>
            </div>
          </fieldset>
        </div>
      </SectionCard>
    </div>

    <div class="rf-savebar">
      <button
        class="rf-btn rf-btn-primary"
        :disabled="saveSettings.isPending.value"
        @click="saveSettings.mutate()"
      >
        Save settings
      </button>
      <span v-if="saveMsg" :class="saveSettings.isError.value ? 'rf-msg-failed' : 'rf-msg-ok'">{{ saveMsg }}</span>
    </div>

    <SectionCard title="Notification log" class="mt-3">
      <ul class="space-y-1 rf-mono">
        <li v-for="n in notifications" :key="n.id" class="flex items-center gap-3">
          <span class="text-muted shrink-0">{{ fmtWhen(n.ts) }}</span>
          <StateTag class="shrink-0" :state="n.delivered ? 'ok' : 'failed'" :label="n.kind" />
          <span class="text-muted truncate">{{ n.payload?.title }}</span>
          <span v-if="n.error" class="text-failed truncate">{{ n.error }}</span>
        </li>
        <li v-if="!notifications || notifications.length === 0" class="text-muted" style="font-family: var(--rf-font-ui)">
          Nothing sent yet.
        </li>
      </ul>
    </SectionCard>

    <SectionCard title="About" class="mt-3">
      <p v-if="version" class="text-muted">
        Refloat {{ version.version }}, commit <span class="rf-mono">{{ version.commit.slice(0, 12) }}</span>
      </p>
      <p class="mt-1"><LegalLinks /></p>
    </SectionCard>
  </section>
</template>
