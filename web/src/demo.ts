// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { computed } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { api } from "./api";

/** Whether the server runs the demo lab. Fetched once per page load. */
export function useDemo() {
  const { data } = useQuery({ queryKey: ["auth-status"], queryFn: api.authStatus, staleTime: Infinity });
  return computed(() => data.value?.demo === true);
}
