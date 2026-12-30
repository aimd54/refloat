// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { closureSeverityClass, evidenceNote, fmtDuration, fmtWhen, levelNames, parseError } from "./api";

describe("fmtDuration", () => {
  it("picks sensible units", () => {
    expect(fmtDuration(45)).toBe("45s");
    expect(fmtDuration(300)).toBe("5m");
    expect(fmtDuration(7200)).toBe("2.0h");
    expect(fmtDuration(3 * 86400)).toBe("3.0d");
  });
});

describe("fmtWhen", () => {
  it("handles missing timestamps", () => {
    expect(fmtWhen(undefined)).toBe("never");
    expect(fmtWhen("")).toBe("never");
  });
  it("passes through unparseable strings", () => {
    expect(fmtWhen("not-a-date")).toBe("not-a-date");
  });
});

describe("levelNames", () => {
  it("covers every drill level, L0 through L4", () => {
    expect(Object.keys(levelNames)).toEqual(["0", "1", "2", "3", "4"]);
  });
});

describe("parseError", () => {
  it("reads the server's error envelope", () => {
    expect(parseError('{"error":{"code":"demo","message":"not here"}}', "Forbidden")).toEqual({
      code: "demo",
      message: "not here",
    });
  });
  it("falls back to the body, then the status text", () => {
    expect(parseError("boom", "Bad Gateway")).toEqual({ code: "error", message: "boom" });
    expect(parseError("", "Bad Gateway")).toEqual({ code: "error", message: "Bad Gateway" });
  });
});

describe("evidenceNote", () => {
  const run = { id: "r", drill_id: "d", started_at: "", status: "passed" };
  it("shows what a passed run rests on", () => {
    expect(evidenceNote({ ...run, metrics: { evidence_note: "open port only: web (port 1883)" } })).toBe(
      "open port only: web (port 1883)",
    );
  });
  it("is empty for failed runs and runs without a note", () => {
    expect(evidenceNote({ ...run, status: "failed", metrics: { evidence_note: "x" } })).toBe("");
    expect(evidenceNote(run)).toBe("");
  });
});

describe("closureSeverityClass", () => {
  it("ranks blockers red, gaps amber, notes muted", () => {
    expect(closureSeverityClass("blocker")).toBe("text-failed");
    expect(closureSeverityClass("gap")).toBe("text-late");
    expect(closureSeverityClass("info")).toBe("text-muted");
  });
});
