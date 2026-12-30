// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

/** A short relative age: "now", "12s ago", "4m ago", "3h ago", "2d ago". */
export function fmtAgo(then: Date | string, now: Date = new Date()): string {
  const t = typeof then === "string" ? new Date(then) : then;
  const s = Math.max(0, Math.round((now.getTime() - t.getTime()) / 1000));
  if (s < 5) return "now";
  if (s < 60) return `${s}s ago`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ago`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ago`;
  return `${Math.floor(h / 24)}d ago`;
}
