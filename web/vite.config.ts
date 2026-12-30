// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import tailwindcss from "@tailwindcss/vite";
import { thirdPartyNotices } from "./notices.mjs";

// Dev mode proxies the API to a locally running refloat backend; the
// production build is embedded into the Go binary and served same-origin.
// A package's font directory as a filesystem path (no @types/node here).
const files = (pkg: string) =>
  decodeURIComponent(new URL(`./node_modules/${pkg}/files`, import.meta.url).pathname);

export default defineConfig({
  plugins: [vue(), tailwindcss(), thirdPartyNotices()],
  resolve: {
    alias: {
      // The fonts' latin files only, referenced from tokens.css. Embedded,
      // so nothing is fetched from another origin (CSP default-src 'self').
      "@fonts-next": files("@fontsource-variable/atkinson-hyperlegible-next"),
      "@fonts-mono": files("@fontsource-variable/atkinson-hyperlegible-mono"),
    },
  },
  server: {
    proxy: {
      "/api": { target: "http://127.0.0.1:8080", changeOrigin: false },
      "/healthz": { target: "http://127.0.0.1:8080", changeOrigin: false },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // The graph stack (elkjs layout + Vue Flow) lives in the lazily-loaded
    // GraphView chunk (~500 kB gzip), fetched only when /graph is opened:
    // oversized by design; elk alone is most of it.
    chunkSizeWarningLimit: 1700,
  },
});
