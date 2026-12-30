// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { useQuery } from "@tanstack/vue-query";
import { api } from "./api";

/** The running build. Fetched once per page load. */
export function useVersion() {
  const { data } = useQuery({ queryKey: ["version"], queryFn: api.version, staleTime: Infinity });
  return data;
}
