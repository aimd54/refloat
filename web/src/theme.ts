// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// The theme: dark by default, light only when the person chose it. The
// choice is stamped as data-theme on <html>;
// every token and the Tailwind dark: variant key off that attribute
// (see tokens.css). index.html ships data-theme="dark", so the default
// never flashes.

import { ref, type Ref } from "vue";

export type Theme = "dark" | "light";

const KEY = "refloat-theme";

function storage(): Storage | undefined {
  try {
    return localStorage;
  } catch {
    return undefined;
  }
}

/** Dark unless the person chose light. */
export function initialTheme(s: Storage | undefined = storage()): Theme {
  try {
    return s?.getItem(KEY) === "light" ? "light" : "dark";
  } catch {
    return "dark";
  }
}

export function flip(t: Theme): Theme {
  return t === "dark" ? "light" : "dark";
}

const theme: Ref<Theme> = ref("dark");

function apply() {
  document.documentElement.dataset.theme = theme.value;
}

// Called once from main.ts before mount.
export function initTheme() {
  theme.value = initialTheme();
  apply();
}

export function useTheme() {
  return {
    theme,
    toggle() {
      theme.value = flip(theme.value);
      try {
        storage()?.setItem(KEY, theme.value);
      } catch {
        /* storage unavailable: the choice lasts for this page only */
      }
      apply();
    },
  };
}
