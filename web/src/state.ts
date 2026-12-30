// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// One vocabulary for health across the interface: four
// states plus "running" (work in flight, drawn in the accent). Every
// view maps its own domain values here, so a colour always means the
// same thing, and StateGlyph gives each state its own shape, so a
// state never rests on colour alone.

import type { ChangeType, RPO } from "./api";

export type State = "ok" | "late" | "failed" | "unknown" | "running";

/** Drill runs: passed / failed / running, anything else unknown. */
export function runState(status: string): State {
  switch (status) {
    case "passed":
      return "ok";
    case "failed":
      return "failed";
    case "running":
      return "running";
    default:
      return "unknown";
  }
}

/** Backup mappings: confirmed holds, suggested waits for a decision. */
export function mappingState(status: string): State {
  switch (status) {
    case "confirmed":
      return "ok";
    case "suggested":
      return "late";
    case "rejected":
      return "failed";
    default:
      return "unknown";
  }
}

/** Restore confidence: the same bands the score has always used. */
export function scoreState(score: number): State {
  if (score >= 70) return "ok";
  if (score >= 40) return "late";
  return "failed";
}

/** Measured RPO: unmapped is unknown; a breach (or no covering
 *  snapshot, which the API reports as a breach) is failed. */
export function rpoState(rpo: RPO): State {
  if (!rpo.mapped) return "unknown";
  if (rpo.breach || rpo.measured_seconds === undefined) return "failed";
  return "ok";
}

/** Drift: something new, something different, something gone. */
export function changeState(t: ChangeType): State {
  return t === "appeared" ? "ok" : t === "changed" ? "late" : "failed";
}
