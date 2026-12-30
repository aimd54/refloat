// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { midpoint, roundedPath } from "./route";

describe("roundedPath", () => {
  it("draws a straight route as one line", () => {
    expect(roundedPath([{ x: 0, y: 0 }, { x: 100, y: 0 }])).toBe("M 0 0 L 100 0");
  });
  it("rounds a bend with a quadratic curve", () => {
    const d = roundedPath([{ x: 0, y: 0 }, { x: 50, y: 0 }, { x: 50, y: 80 }], 10);
    expect(d).toBe("M 0 0 L 40 0 Q 50 0 50 10 L 50 80");
  });
  it("shrinks the radius to fit a short segment", () => {
    const d = roundedPath([{ x: 0, y: 0 }, { x: 6, y: 0 }, { x: 6, y: 50 }], 10);
    expect(d).toBe("M 0 0 L 3 0 Q 6 0 6 3 L 6 50");
  });
  it("is empty without points", () => {
    expect(roundedPath([])).toBe("");
  });
});

describe("midpoint", () => {
  it("finds the middle by length, not by point count", () => {
    expect(midpoint([{ x: 0, y: 0 }, { x: 0, y: 10 }, { x: 90, y: 10 }])).toEqual({ x: 40, y: 10 });
  });
});
