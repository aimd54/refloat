// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { createApp } from "vue";
import { VueQueryPlugin } from "@tanstack/vue-query";
import App from "./App.vue";
import router from "./router";
import { initTheme } from "./theme";
import "./style.css";

initTheme();

createApp(App)
  .use(router)
  .use(VueQueryPlugin, {
    queryClientConfig: {
      defaultOptions: {
        queries: { retry: 1, refetchOnWindowFocus: false, staleTime: 5_000 },
      },
    },
  })
  .mount("#app");
