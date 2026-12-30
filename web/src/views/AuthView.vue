<!--
  Copyright The Refloat Authors
  SPDX-License-Identifier: AGPL-3.0-only
-->
<script setup lang="ts">
import { onMounted, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { Moon, Sun } from "lucide-vue-next";
import { api, ApiError } from "../api";
import { useTheme } from "../theme";
import LegalLinks from "../components/LegalLinks.vue";
import Mark from "../components/Mark.vue";

const router = useRouter();
const route = useRoute();
const { theme, toggle } = useTheme();

const setupRequired = ref(false);
const username = ref("");
const password = ref("");
const error = ref("");
const busy = ref(false);

onMounted(async () => {
  try {
    const status = await api.authStatus();
    // The demo needs no sign-in.
    if (status.demo) {
      router.replace("/");
      return;
    }
    setupRequired.value = status.setup_required;
  } catch {
    error.value = "Cannot reach the Refloat API.";
  }
});

async function submit() {
  error.value = "";
  busy.value = true;
  try {
    if (setupRequired.value) {
      await api.setup(username.value, password.value);
    } else {
      await api.login(username.value, password.value);
    }
    const next = typeof route.query.next === "string" ? route.query.next : "/";
    router.push(setupRequired.value ? "/wizard" : next);
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : "Request failed.";
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="min-h-full flex items-center justify-center p-6 relative">
    <button
      type="button"
      class="rf-btn rf-btn-quiet absolute top-4 right-4"
      :aria-label="theme === 'dark' ? 'Light theme' : 'Dark theme'"
      @click="toggle"
    >
      <Sun v-if="theme === 'dark'" :size="16" aria-hidden="true" />
      <Moon v-else :size="16" aria-hidden="true" />
    </button>
    <div class="w-full max-w-[340px]">
      <div class="flex flex-col items-center text-center mb-6">
        <span class="text-accent mb-3"><Mark :size="40" /></span>
        <h1 class="rf-h1">Refloat</h1>
        <p class="rf-lede">
          {{ setupRequired ? "First run: create the admin account." : "Sign in to continue." }}
        </p>
      </div>
      <form class="rf-section rf-form p-5!" @submit.prevent="submit">
        <div class="rf-field">
          <label for="username">Username</label>
          <input id="username" v-model="username" autocomplete="username" required class="rf-input" />
        </div>
        <div class="rf-field">
          <label for="password">Password</label>
          <input
            id="password"
            v-model="password"
            type="password"
            :autocomplete="setupRequired ? 'new-password' : 'current-password'"
            required
            :minlength="setupRequired ? 10 : undefined"
            class="rf-input"
          />
          <p v-if="setupRequired" class="rf-hint m-0">At least 10 characters.</p>
        </div>
        <p v-if="error" role="alert" class="rf-msg-failed m-0">{{ error }}</p>
        <button type="submit" :disabled="busy" class="rf-btn rf-btn-primary w-full py-1.5!">
          {{ setupRequired ? "Create account" : "Sign in" }}
        </button>
      </form>
      <p class="rf-hint text-center mt-4"><LegalLinks /></p>
    </div>
  </div>
</template>
