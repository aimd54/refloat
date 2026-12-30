// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { createRouter, createWebHistory } from "vue-router";
import { api } from "./api";

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: "/auth", name: "auth", component: () => import("./views/AuthView.vue"), meta: { public: true } },
    { path: "/", name: "services", component: () => import("./views/ServicesView.vue") },
    { path: "/graph", name: "graph", component: () => import("./views/GraphView.vue") },
    { path: "/timeline", name: "timeline", component: () => import("./views/TimelineView.vue") },
    { path: "/services/:id", name: "service", component: () => import("./views/ServiceDetailView.vue") },
    { path: "/wizard", name: "wizard", component: () => import("./views/WizardView.vue") },
    { path: "/triage", name: "triage", component: () => import("./views/TriageView.vue") },
    { path: "/drills", name: "drills", component: () => import("./views/DrillsView.vue") },
    { path: "/runbook", name: "runbook", component: () => import("./views/RunbookView.vue") },
    { path: "/settings", name: "settings", component: () => import("./views/SettingsView.vue") },
    { path: "/:pathMatch(.*)*", redirect: "/" },
  ],
});

// Session gate: anything non-public needs a live session; the auth view
// itself decides between first-run setup and login.
router.beforeEach(async (to) => {
  if (to.meta.public) return true;
  try {
    await api.me();
    return true;
  } catch {
    return { name: "auth", query: to.fullPath !== "/" ? { next: to.fullPath } : {} };
  }
});

export default router;
