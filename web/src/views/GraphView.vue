<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed, nextTick, ref, shallowRef, watch } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { MarkerType, VueFlow, useVueFlow, type Edge as FlowEdge, type Node as FlowNode } from "@vue-flow/core";
import { Background } from "@vue-flow/background";
import "@vue-flow/core/dist/style.css";
import { api, fmtWhen, type Impact } from "../api";
import { Braces, Crosshair, Maximize, Search, X } from "lucide-vue-next";
import {
  DEFAULT_HIDDEN_KINDS,
  PROVENANCES,
  kindLabel,
  nodeLabel,
  searchMatchIds,
  visibleIds,
} from "../graphview/elements";
import { ASSERTED_STROKE, toFlow, type EntityCardData } from "../graphview/flow";
import { layoutGraph } from "../graphview/layout";
import EntityCard from "../graphview/EntityCard.vue";
import RoutedEdge from "../graphview/RoutedEdge.vue";
import GroupFrame from "../graphview/GroupFrame.vue";
import KindIcon from "../graphview/KindIcon.vue";
import LiveIndicator from "../components/LiveIndicator.vue";

const { data, isLoading } = useQuery({ queryKey: ["graph"], queryFn: () => api.graph() });
const { fitView, viewport } = useVueFlow();

// Base elements carry layout positions; visual state (hidden/dim/faded/
// selection/impact) is layered on top in the display computeds so state
// changes never trigger a relayout.
const baseNodes = shallowRef<FlowNode<EntityCardData>[]>([]);
const baseEdges = shallowRef<FlowEdge[]>([]);
const renderedHash = ref("");

const hiddenKinds = ref(new Set<string>(DEFAULT_HIDDEN_KINDS));
const enabledProv = ref(new Set(PROVENANCES));
const minConfidence = ref(0);
const hideIsolated = ref(false);
const search = ref("");

const selectedId = ref("");
const impact = ref<Impact | null>(null);
const impactErr = ref("");

// Far zoom: fact rows become unreadable noise, so fade them and keep the box.
const far = computed(() => viewport.value.zoom < 0.55);

const kindsPresent = computed(() => {
  const s = new Set<string>();
  for (const n of data.value?.nodes ?? []) s.add(n.kind);
  return [...s].sort();
});

const labelById = computed(() => {
  const m = new Map<string, string>();
  for (const n of data.value?.nodes ?? []) m.set(n.id, nodeLabel(n));
  return m;
});

// The card under the pointer, else the selected one: its edges are drawn
// in the accent over the others, and everything it does not touch fades,
// so one card's connections read clearly in a crowded graph.
const hoveredId = ref("");
const focusId = computed(() => hoveredId.value || selectedId.value);
const neighbours = computed(() => {
  const id = focusId.value;
  if (!id || !data.value) return null;
  const set = new Set([id]);
  for (const e of data.value.edges) {
    if (e.kind === "MEMBER_OF") continue;
    if (e.src === id) set.add(e.dst);
    if (e.dst === id) set.add(e.src);
  }
  return set;
});
const LIT_MARKER = { type: MarkerType.ArrowClosed, color: ASSERTED_STROKE, width: 16, height: 16 };

const selected = computed(() => {
  if (!selectedId.value || !data.value) return null;
  const entity = data.value.nodes.find((n) => n.id === selectedId.value);
  if (!entity) return null;
  return {
    entity,
    outgoing: data.value.edges.filter((e) => e.src === entity.id),
    incoming: data.value.edges.filter((e) => e.dst === entity.id),
  };
});

const selectedAttrs = computed(() => {
  if (!selected.value) return [];
  return Object.entries(selected.value.entity.attrs ?? {})
    .filter(([, v]) => v !== null && v !== "" && v !== undefined)
    .map(([k, v]) => [k, typeof v === "string" ? v : JSON.stringify(v)] as const);
});

async function rebuild() {
  const d = data.value;
  if (!d) return;
  const flow = toFlow(d.nodes, d.edges);
  // Hidden kinds take no room: a repository frame full of hidden
  // snapshots would otherwise stay tall and empty. Frames always stay,
  // since their members may still show.
  const hidden = hiddenKinds.value;
  const fn = flow.nodes.filter((n) => n.type === "frame" || !hidden.has(n.data?.kind ?? ""));
  const kept = new Set(fn.map((n) => n.id));
  const fe = flow.edges.filter((e) => kept.has(e.source) && kept.has(e.target));
  const { placements: laid, routes } = await layoutGraph(fn, fe);
  baseNodes.value = fn.map((n) => {
    const p = laid.get(n.id);
    if (!p) return n;
    return {
      ...n,
      position: { x: p.x, y: p.y },
      style: p.width !== undefined ? { width: `${p.width}px`, height: `${p.height}px` } : n.style,
    };
  });
  baseEdges.value = fe.map((e) => {
    const points = routes.get(e.id);
    // Unrouted edges are a hub's: drawn as quiet curves until focused.
    const cls = points ? (e.class as string) : `${e.class as string} unrouted`;
    return { ...e, type: "routed", class: cls, data: { points } };
  });
  const first = renderedHash.value === "";
  renderedHash.value = d.hash;
  if (first) fitPending = true;
  if (first) {
    await nextTick();
    void fitView({ padding: 0.12 });
  }
}

// On first load the canvas mounts with the data, so its nodes are not
// measured yet when rebuild() asks to fit; fit again once they are.
let fitPending = false;
function onNodesInitialized() {
  if (!fitPending) return;
  fitPending = false;
  void fitView({ padding: 0.12 });
}

watch(data, (d) => {
  if (d && d.hash !== renderedHash.value) void rebuild();
});

const displayNodes = computed<FlowNode<EntityCardData>[]>(() => {
  const d = data.value;
  if (!d) return [];
  const kinds = new Set(kindsPresent.value.filter((k) => !hiddenKinds.value.has(k)));
  const { nodeIds } = visibleIds(d.nodes, d.edges, {
    kinds,
    provenances: enabledProv.value,
    minConfidence: minConfidence.value,
    hideIsolated: hideIsolated.value,
  });
  const matches = searchMatchIds(d.nodes, search.value);
  const affected = new Set((impact.value?.affected ?? []).map((a) => a.id));
  const rootId = impact.value?.root.id;

  return baseNodes.value.map((n) => {
    const out = !nodeIds.has(n.id);
    const classes: string[] = [];
    // A hidden frame would take its members down with it: ghost it.
    if (out && n.type === "frame") classes.push("ghost");
    if (n.id === selectedId.value) classes.push("sel");
    if (impact.value) {
      if (n.id === rootId) classes.push("impact-root");
      else if (affected.has(n.id)) classes.push("impact");
      else classes.push("faded");
    }
    if (matches !== null && !matches.has(n.id)) classes.push("dim");
    // Frames hold the cards, so they never fade with focus.
    if (!impact.value && n.type !== "frame" && neighbours.value && !neighbours.value.has(n.id)) classes.push("quiet");
    return { ...n, hidden: out && n.type !== "frame", class: classes.join(" ") };
  });
});

const displayEdges = computed<FlowEdge[]>(() => {
  const d = data.value;
  if (!d) return [];
  const kinds = new Set(kindsPresent.value.filter((k) => !hiddenKinds.value.has(k)));
  const { edgeIds } = visibleIds(d.nodes, d.edges, {
    kinds,
    provenances: enabledProv.value,
    minConfidence: minConfidence.value,
    hideIsolated: hideIsolated.value,
  });
  const matches = searchMatchIds(d.nodes, search.value);
  const affected = new Set((impact.value?.affected ?? []).map((a) => a.id));
  if (impact.value) affected.add(impact.value.root.id);

  return baseEdges.value.map((e) => {
    const classes = [e.class as string];
    if (impact.value && !(affected.has(e.source) && affected.has(e.target))) {
      classes.push("faded");
    }
    if (matches !== null && (!matches.has(e.source) || !matches.has(e.target))) {
      classes.push("dim");
    }
    const focus = focusId.value;
    if (focus && !impact.value) {
      if (e.source === focus || e.target === focus) {
        classes.push("lit");
        const style = { ...(e.style as Record<string, unknown>), stroke: ASSERTED_STROKE, strokeWidth: 2.2 };
        return { ...e, hidden: !edgeIds.has(e.id), class: classes.join(" "), style, markerEnd: LIT_MARKER, zIndex: 5 };
      }
      classes.push("quiet");
    }
    return { ...e, hidden: !edgeIds.has(e.id), class: classes.join(" ") };
  });
});

async function showImpact() {
  if (!selectedId.value) return;
  impactErr.value = "";
  try {
    impact.value = await api.impact(selectedId.value);
  } catch (e) {
    impactErr.value = e instanceof Error ? e.message : "Impact lookup failed.";
  }
}

function clearImpact() {
  impact.value = null;
  impactErr.value = "";
}

// A new selection means a new question: stale impact highlighting would
// mislead.
watch(selectedId, clearImpact);

const provHint: Record<string, string> = {
  observed: "Observed: seen directly by a collector (solid)",
  inferred: "Inferred: matched by the heuristics; width follows confidence (dashed)",
  asserted: "Asserted: confirmed by you (long dash, in the accent)",
};

function toggleKind(kind: string) {
  const next = new Set(hiddenKinds.value);
  if (next.has(kind)) next.delete(kind);
  else next.add(kind);
  hiddenKinds.value = next;
  // Showing or hiding a kind changes what takes room: lay out again,
  // keeping cards near where they were.
  void rebuild();
}

function toggleProv(prov: string) {
  const next = new Set(enabledProv.value);
  if (next.has(prov)) next.delete(prov);
  else next.add(prov);
  enabledProv.value = next;
}

function exportJSON() {
  if (!data.value) return;
  const blob = new Blob([JSON.stringify(data.value, null, 2)], { type: "application/json" });
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = `refloat-graph-${data.value.hash.slice(0, 12)}.json`;
  a.click();
  URL.revokeObjectURL(a.href);
}
</script>

<template>
  <section class="rf-graph">
    <header class="rf-toolbar">
      <span class="rf-crumb">Graph<template v-if="data">
        · <b>{{ data.nodes.length }}</b> nodes · <b>{{ data.edges.length }}</b> edges</template></span>
      <code v-if="data" class="rf-chip" :title="`graph hash ${data.hash}`">{{ data.hash.slice(0, 12) }}</code>
      <label class="relative">
        <Search :size="12" class="absolute left-2 top-1/2 -translate-y-1/2 text-muted" aria-hidden="true" />
        <input v-model="search" type="search" placeholder="Search nodes" aria-label="Search nodes" class="rf-input py-0.5 pl-7 w-48" />
      </label>
      <span class="flex items-center gap-1.5">
        <button class="rf-btn rf-btn-sm" title="Fit the graph to the view" @click="fitView({ padding: 0.12 })">
          <Maximize :size="11" aria-hidden="true" />Fit
        </button>
        <button class="rf-btn rf-btn-sm" title="Download the graph as JSON" @click="exportJSON">
          <Braces :size="11" aria-hidden="true" />Export JSON
        </button>
      </span>
      <span class="ml-auto"><LiveIndicator /></span>
    </header>

    <div v-if="data && data.nodes.length > 0" class="rf-graph-filters">
      <div class="flex flex-wrap items-center gap-1.5" role="group" aria-label="Kinds">
        <button
          v-for="kind in kindsPresent"
          :key="kind"
          type="button"
          class="rf-toggle"
          :aria-pressed="!hiddenKinds.has(kind)"
          @click="toggleKind(kind)"
        >
          <KindIcon :kind="kind" :size="11" />{{ kindLabel(kind) }}
        </button>
      </div>
      <span class="rf-toolbar-sep" aria-hidden="true" />
      <div class="rf-seg" role="group" aria-label="Edge provenance">
        <button
          v-for="prov in PROVENANCES"
          :key="prov"
          type="button"
          :aria-pressed="enabledProv.has(prov)"
          :title="provHint[prov]"
          @click="toggleProv(prov)"
        >
          <svg width="18" height="6" aria-hidden="true" :class="`rf-prov-sample rf-prov-${prov}`"><line x1="1" y1="3" x2="17" y2="3" /></svg>
          {{ prov }}
        </button>
      </div>
      <label class="inline-flex items-center gap-1.5">
        min confidence
        <input v-model.number="minConfidence" type="range" min="0" max="1" step="0.05" class="w-20" />
        <span class="w-8 text-ink">{{ (minConfidence * 100).toFixed(0) }}%</span>
      </label>
      <label class="inline-flex items-center gap-1.5">
        <input v-model="hideIsolated" type="checkbox" />
        hide isolated
      </label>
    </div>

    <div class="rf-graph-body">
      <p v-if="isLoading" class="rf-status px-6 py-5" role="status">Loading the graph…</p>

      <div v-else-if="!data || data.nodes.length === 0" class="rf-empty m-6 flex-1">
        <p>No entities yet. Run a collection from Settings or the wizard first.</p>
      </div>

      <template v-else>
        <div class="rf-canvas" :class="{ far }">
          <VueFlow
            :nodes="displayNodes"
            :edges="displayEdges"
            :nodes-draggable="false"
            :nodes-connectable="false"
            :edges-updatable="false"
            :elements-selectable="false"
            :min-zoom="0.1"
            :max-zoom="2.5"
            @nodes-initialized="onNodesInitialized"
            @node-mouse-enter="hoveredId = $event.node.id"
            @node-mouse-leave="hoveredId = ''"
            @node-click="selectedId = $event.node.id"
            @pane-click="selectedId = ''"
          >
            <Background variant="dots" :gap="22" :size="1.1" />
            <template #node-entity="props">
              <EntityCard :data="props.data" />
            </template>
            <template #node-frame="props">
              <GroupFrame :data="props.data" />
            </template>
            <template #edge-routed="props">
              <RoutedEdge v-bind="props" />
            </template>
          </VueFlow>
          <p class="rf-legend rf-glass">
            Frames group compose projects and backup repos. Select a card for its evidence, then trace what breaks if it dies.
          </p>
        </div>

        <aside v-if="selected" class="rf-inspector" aria-label="Selected entity">
          <div class="flex items-center justify-between gap-2">
            <span class="rf-label inline-flex items-center gap-1.5">
              <KindIcon :kind="selected.entity.kind" :size="12" />{{ kindLabel(selected.entity.kind) }}
            </span>
            <button class="rf-btn rf-btn-quiet rf-btn-sm" aria-label="Close the inspector" @click="selectedId = ''">
              <X :size="13" aria-hidden="true" />
            </button>
          </div>
          <h2 class="rf-inspector-name">{{ labelById.get(selected.entity.id) }}</h2>
          <code class="rf-reason">{{ selected.entity.natural_key }}</code>

          <dl class="rf-numbers">
            <div>
              <dt>source</dt>
              <dd class="rf-mono">{{ selected.entity.source }}</dd>
            </div>
            <div>
              <dt>first seen</dt>
              <dd>{{ fmtWhen(selected.entity.first_seen) }}</dd>
            </div>
            <div>
              <dt>last seen</dt>
              <dd>{{ fmtWhen(selected.entity.last_seen) }}</dd>
            </div>
          </dl>

          <div>
            <div class="flex items-center gap-2">
              <button class="rf-btn rf-btn-primary" @click="showImpact">
                <Crosshair :size="12" aria-hidden="true" />Show impact
              </button>
              <button v-if="impact" class="rf-btn" @click="clearImpact">Clear</button>
            </div>
            <p v-if="impactErr" class="rf-msg-failed mt-2 mb-0">{{ impactErr }}</p>
            <div v-if="impact" class="rf-impact">
              <p class="m-0">
                <b>{{ impact.count }}</b>
                {{ impact.count === 1 ? "entity depends" : "entities depend" }} on this, transitively:
                outlined on the canvas, the root in the failed colour.
              </p>
              <ul class="text-muted mt-1 mb-0 p-0 list-none">
                <li v-for="(items, kind) in impact.by_kind" :key="kind">{{ items.length }} × {{ kindLabel(String(kind)) }}</li>
              </ul>
            </div>
          </div>

          <section v-if="selectedAttrs.length">
            <h3 class="rf-label mb-1.5">Attributes</h3>
            <dl class="rf-kv">
              <div v-for="[k, v] in selectedAttrs" :key="k">
                <dt>{{ k }}</dt>
                <dd class="rf-mono" :title="v">{{ v.length > 80 ? v.slice(0, 79) + "…" : v }}</dd>
              </div>
            </dl>
          </section>

          <section v-if="selected.outgoing.length">
            <h3 class="rf-label mb-1.5">Outgoing</h3>
            <ul class="rf-rel">
              <li v-for="e in selected.outgoing" :key="e.id">
                <span class="font-semibold">{{ e.kind }}</span>
                <span class="text-muted"> → </span>
                <button class="rf-link break-all text-left" @click="selectedId = e.dst">
                  {{ labelById.get(e.dst) ?? e.dst }}
                </button>
                <span class="block text-muted">
                  {{ e.provenance }} · {{ (e.confidence * 100).toFixed(0) }}%<template v-if="e.explanation">
                    · {{ e.explanation }}</template
                  >
                </span>
              </li>
            </ul>
          </section>

          <section v-if="selected.incoming.length">
            <h3 class="rf-label mb-1.5">Incoming</h3>
            <ul class="rf-rel">
              <li v-for="e in selected.incoming" :key="e.id">
                <button class="rf-link break-all text-left" @click="selectedId = e.src">
                  {{ labelById.get(e.src) ?? e.src }}
                </button>
                <span class="text-muted"> → </span>
                <span class="font-semibold">{{ e.kind }}</span>
                <span class="block text-muted">
                  {{ e.provenance }} · {{ (e.confidence * 100).toFixed(0) }}%<template v-if="e.explanation">
                    · {{ e.explanation }}</template
                  >
                </span>
              </li>
            </ul>
          </section>
        </aside>
      </template>
    </div>
  </section>
</template>

<style>
/* The graph page fills the main column: toolbar, filters, then the
   canvas beside the inspector. */
.rf-main > .rf-graph { display: flex; flex-direction: column; flex: 1 1 auto; min-height: 0; min-width: 0; }
.rf-graph-filters {
  display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; padding: 7px 12px;
  border-bottom: 1px solid var(--rf-border); font-size: 12px; color: var(--rf-muted);
}
.rf-graph-body { position: relative; flex: 1; min-height: 0; display: flex; }
.rf-canvas { position: relative; flex: 1; min-width: 0; background: var(--rf-canvas); }
.rf-legend {
  position: absolute; left: 12px; bottom: 12px; margin: 0; max-width: 420px; padding: 5px 10px; border-radius: 6px;
  font-size: 11.5px; color: var(--rf-muted); pointer-events: none;
}

.rf-toggle {
  display: inline-flex; align-items: center; gap: 5px; font: inherit; font-size: 11.5px; line-height: 18px;
  color: var(--rf-muted); background: transparent; border: 1px dashed var(--rf-border); border-radius: 999px;
  padding: 0 8px; cursor: pointer;
}
.rf-toggle[aria-pressed="true"] { color: var(--rf-text); background: var(--rf-surface); border-style: solid; }

.rf-prov-sample line { stroke: var(--rf-edge); stroke-width: 1.6; }
.rf-prov-inferred line { stroke-dasharray: 4 3; }
.rf-prov-asserted line { stroke: var(--rf-accent); stroke-dasharray: 8 3; }

/* The inspector: the selected entity as one tall card. */
.rf-inspector {
  width: 320px; flex: none; overflow-y: auto; box-sizing: border-box; padding: 14px 16px 24px;
  background: var(--rf-raised); border-left: 1px solid var(--rf-border);
  display: flex; flex-direction: column; gap: 14px; animation: rf-fade-in var(--rf-dur-fast) var(--rf-ease-out);
}
.rf-inspector-name { font-size: 17px; font-weight: 650; line-height: 21px; margin: -8px 0 0; overflow-wrap: anywhere; }
.rf-reason {
  display: block; margin-top: -6px; background: var(--rf-canvas); border-radius: 6px; padding: 6px 9px;
  line-height: 1.4; overflow-wrap: anywhere;
}
.rf-numbers {
  display: grid; grid-template-columns: 1fr 1fr; gap: 8px 16px; border-top: 1px solid var(--rf-border);
  padding-top: 10px; margin: 0;
}
.rf-numbers div { display: flex; flex-direction: column; min-width: 0; }
.rf-numbers div:first-child { grid-column: 1 / -1; }
.rf-numbers dt { font-size: 11px; color: var(--rf-muted); }
.rf-numbers dd { margin: 0; overflow-wrap: anywhere; }
.rf-impact {
  margin-top: 10px; padding: 8px 10px; border-radius: 6px; background: var(--rf-late-tint);
  border: 1px solid color-mix(in oklab, var(--rf-late) 40%, transparent); font-size: 12px;
}
.rf-kv { margin: 0; font-size: 12px; }
.rf-kv div { display: flex; justify-content: space-between; gap: 12px; padding: 2px 0; }
.rf-kv dt { color: var(--rf-muted); flex: none; }
.rf-kv dd { margin: 0; text-align: right; overflow-wrap: anywhere; min-width: 0; }
.rf-rel { list-style: none; margin: 0; padding: 0; font-size: 12px; display: flex; flex-direction: column; gap: 8px; }

@media (max-width: 900px) {
  .rf-inspector { position: absolute; right: 0; top: 0; bottom: 0; z-index: 10; box-shadow: -12px 0 32px rgb(0 0 0 / 0.25); }
}

/* Cards: the box follows layout.ts's estimate (see cardHeight). */
.rf-card {
  width: 208px; box-sizing: border-box; text-align: left; padding: 8px 10px; border-radius: 8px;
  background: var(--rf-surface); border: 1px solid var(--rf-border); cursor: pointer;
  transition: border-color var(--rf-dur-fast), background var(--rf-dur-fast), box-shadow var(--rf-dur-fast);
}
.rf-card:hover { border-color: var(--rf-edge); }
.rf-card-kind {
  display: flex; align-items: center; gap: 5px; height: 13px; font-size: 10px; line-height: 13px; font-weight: 500;
  letter-spacing: 0.06em; text-transform: uppercase; color: var(--rf-muted); white-space: nowrap; min-width: 0;
}
.rf-card-led { margin-left: auto; display: inline-flex; align-items: center; gap: 3px; letter-spacing: 0.02em; text-transform: none; }
.rf-card-name {
  margin-top: 2px; font-size: 13px; line-height: 17px; font-weight: 600; color: var(--rf-text);
  white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
.rf-facts { margin: 6px 0 0; padding-top: 5px; border-top: 1px solid var(--rf-border); }
.rf-facts div { display: flex; gap: 8px; font-size: 10.5px; line-height: 15px; min-width: 0; }
.rf-facts dt { color: var(--rf-muted); flex: none; }
.rf-facts dd {
  margin: 0 0 0 auto; min-width: 0; font-family: var(--rf-font-mono); font-size: 10.5px; color: var(--rf-text);
  white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}

.rf-frame {
  width: 100%; height: 100%; box-sizing: border-box; border-radius: 12px; border: 1.25px dashed var(--rf-edge);
  background: color-mix(in oklab, var(--rf-surface) 45%, transparent);
}
.rf-frame-head {
  display: flex; align-items: center; gap: 6px; padding: 9px 12px 0; color: var(--rf-muted); min-width: 0;
}
.rf-frame-kind { font-size: 10px; font-weight: 500; letter-spacing: 0.06em; text-transform: uppercase; flex: none; }
.rf-frame-name { font-size: 12px; font-weight: 600; color: var(--rf-text); min-width: 0; }

/* Visual-state classes land on the Vue Flow node wrappers; the cards and
   frames inside inherit. Kept global (not scoped) because Vue Flow owns
   these wrapper elements. */
.rf-canvas .vue-flow__node.dim,
.rf-canvas .vue-flow__node.faded,
.rf-canvas .vue-flow__edge.dim,
.rf-canvas .vue-flow__edge.faded {
  opacity: 0.15;
  transition: opacity var(--rf-dur-fast);
}
/* Focus: what the hovered or selected card does not touch steps back. */
.rf-canvas .vue-flow__node.quiet {
  opacity: 0.45;
  transition: opacity var(--rf-dur-fast);
}
.rf-canvas .vue-flow__edge.quiet {
  opacity: 0.18;
  transition: opacity var(--rf-dur-fast);
}
.rf-canvas .vue-flow__edge.unrouted:not(.lit) {
  opacity: 0.3;
}
.rf-canvas .vue-flow__edge.lit .vue-flow__edge-textwrapper {
  opacity: 1;
}
.rf-canvas .vue-flow__node.ghost {
  opacity: 0;
  pointer-events: none;
}
.rf-canvas .vue-flow__node.sel .rf-card {
  border-color: var(--rf-accent);
  box-shadow: 0 0 0 1px var(--rf-accent);
}
/* Impact: what depends on the selection reads late, the root failed:
   tint, heavier outline, never colour alone (the inspector lists them). */
.rf-canvas .vue-flow__node.impact .rf-card {
  background: var(--rf-late-tint);
  border-color: var(--rf-late);
  box-shadow: 0 0 0 0.5px var(--rf-late);
}
.rf-canvas .vue-flow__node.impact .rf-frame { border-color: var(--rf-late); border-style: solid; }
.rf-canvas .vue-flow__node.impact-root .rf-card {
  background: var(--rf-failed-tint);
  border-color: var(--rf-failed);
  box-shadow: 0 0 0 1.5px var(--rf-failed);
}
.rf-canvas .vue-flow__node.impact-root .rf-frame { border-color: var(--rf-failed); border-style: solid; border-width: 2.5px; }

/* Read-only graph: handles are anchors, never controls. */
.rf-canvas .vue-flow__handle {
  opacity: 0;
  pointer-events: none;
  width: 1px;
  height: 1px;
  min-width: 0;
  min-height: 0;
}

/* Edge provenance: observed solid, inferred dashed, asserted long-dash
   (its accent stroke is set per-edge). */
.rf-canvas .vue-flow__edge.prov-inferred .vue-flow__edge-path {
  stroke-dasharray: 6 4;
}
.rf-canvas .vue-flow__edge.prov-asserted .vue-flow__edge-path {
  stroke-dasharray: 12 5;
}

/* Edge-kind pills only on hover: permanent labels are clutter. */
.rf-canvas .vue-flow__edge-textwrapper {
  opacity: 0;
  transition: opacity 0.12s;
}
.rf-canvas .vue-flow__edge:hover .vue-flow__edge-textwrapper {
  opacity: 1;
}
.rf-canvas .vue-flow__edge text {
  fill: var(--rf-muted);
  font-size: 9px;
  font-family: var(--rf-font-mono);
}
.rf-canvas .vue-flow__edge-textbg {
  fill: var(--rf-canvas);
}

/* Far zoom: keep card boxes, drop the fine print. */
.rf-canvas.far .rf-facts,
.rf-canvas.far .rf-card-led .rf-word {
  visibility: hidden;
}

/* Dot grid, quiet in both themes (token-driven). */
.rf-canvas .vue-flow__background circle {
  fill: var(--rf-grid);
}
</style>
