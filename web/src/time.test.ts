// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { fmtAgo } from "./time";

describe("fmtAgo", () => {
  const now = new Date("2026-01-10T12:00:00Z");
  const ago = (s: number) => fmtAgo(new Date(now.getTime() - s * 1000), now);
  it("reads short ages", () => {
    expect(ago(0)).toBe("now");
    expect(ago(-30)).toBe("now");
    expect(ago(12)).toBe("12s ago");
    expect(ago(4 * 60)).toBe("4m ago");
    expect(ago(3 * 3600)).toBe("3h ago");
    expect(ago(3 * 86400)).toBe("3d ago");
  });
  it("accepts ISO strings", () => {
    expect(fmtAgo("2026-01-10T11:59:00Z", now)).toBe("1m ago");
  });
});
