<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";
import { useQuery } from "@tanstack/vue-query";
import {
  BookOpen,
  CodeXml,
  FlaskConical,
  History,
  Inbox,
  LayoutList,
  LogOut,
  Moon,
  Settings,
  Sun,
  Wand2,
  Waypoints,
  type LucideIcon,
} from "lucide-vue-next";
import { api } from "../api";
import { useTheme } from "../theme";
import { useDemo } from "../demo";
import { useVersion } from "../version";
import LiveIndicator from "./LiveIndicator.vue";
import Mark from "./Mark.vue";

// The rail: the mark, the pages as icons (named by tips and aria labels),
// and at its foot the live dot, the theme and the session.
const route = useRoute();
const router = useRouter();
const { theme, toggle } = useTheme();
const demo = useDemo();
const version = useVersion();

const { data: triage } = useQuery({ queryKey: ["triage"], queryFn: api.triage });
const pending = computed(() => triage.value?.length ?? 0);

interface Item {
  name: string;
  label: string;
  to: string;
  icon: LucideIcon;
  also?: string[];
}

const pages: Item[] = [
  { name: "services", label: "Services", to: "/", icon: LayoutList, also: ["service"] },
  { name: "graph", label: "Graph", to: "/graph", icon: Waypoints },
  { name: "timeline", label: "Timeline", to: "/timeline", icon: History },
  { name: "triage", label: "Triage", to: "/triage", icon: Inbox },
  { name: "drills", label: "Drill Center", to: "/drills", icon: FlaskConical },
  { name: "runbook", label: "Runbook", to: "/runbook", icon: BookOpen },
];
const tools: Item[] = [
  { name: "wizard", label: "Setup wizard", to: "/wizard", icon: Wand2 },
  { name: "settings", label: "Settings", to: "/settings", icon: Settings },
];

const current = (i: Item) =>
  route.name === i.name || (i.also?.includes(String(route.name)) ?? false) ? "page" : undefined;

function label(i: Item): string {
  return i.name === "triage" && pending.value > 0 ? `${i.label} · ${pending.value} waiting` : i.label;
}

async function logout() {
  await api.logout();
  router.push({ name: "auth" });
}
</script>

<template>
  <nav class="rf-rail" aria-label="Refloat">
    <router-link to="/" class="rf-rail-mark" aria-label="Refloat home"><Mark :size="26" /></router-link>
    <div class="rf-rail-group">
      <router-link
        v-for="i in pages"
        :key="i.name"
        :to="i.to"
        class="rf-rail-item"
        :aria-label="label(i)"
        :data-tip="label(i)"
        :aria-current="current(i)"
      >
        <component :is="i.icon" :size="17" aria-hidden="true" />
        <span v-if="i.name === 'triage' && pending > 0" class="rf-rail-count" aria-hidden="true">{{
          pending > 99 ? "99+" : pending
        }}</span>
      </router-link>
    </div>
    <div class="rf-rail-group rf-rail-end">
      <router-link
        v-for="i in tools"
        :key="i.name"
        :to="i.to"
        class="rf-rail-item"
        :aria-label="i.label"
        :data-tip="i.label"
        :aria-current="current(i)"
      >
        <component :is="i.icon" :size="17" aria-hidden="true" />
      </router-link>
      <a
        v-if="version"
        :href="version.source_url"
        target="_blank"
        rel="noopener"
        class="rf-rail-item"
        aria-label="Source code"
        data-tip="Source code"
      >
        <CodeXml :size="17" aria-hidden="true" />
      </a>
      <button
        type="button"
        class="rf-rail-item"
        :aria-label="theme === 'dark' ? 'Light theme' : 'Dark theme'"
        :data-tip="theme === 'dark' ? 'Light theme' : 'Dark theme'"
        @click="toggle"
      >
        <Sun v-if="theme === 'dark'" :size="17" aria-hidden="true" />
        <Moon v-else :size="17" aria-hidden="true" />
      </button>
      <button v-if="!demo" type="button" class="rf-rail-item" aria-label="Sign out" data-tip="Sign out" @click="logout">
        <LogOut :size="17" aria-hidden="true" />
      </button>
      <span class="py-2"><LiveIndicator compact /></span>
    </div>
  </nav>
</template>
