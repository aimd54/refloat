// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { flip, initialTheme } from "./theme";

function store(v: string | null): Storage {
  return { getItem: () => v } as unknown as Storage;
}

describe("initialTheme", () => {
  it("is dark by default", () => {
    expect(initialTheme(store(null))).toBe("dark");
    expect(initialTheme(undefined)).toBe("dark");
  });
  it("is light only when chosen", () => {
    expect(initialTheme(store("light"))).toBe("light");
    expect(initialTheme(store("auto"))).toBe("dark");
  });
  it("survives a storage that throws", () => {
    const s = { getItem: () => { throw new Error("denied"); } } as unknown as Storage;
    expect(initialTheme(s)).toBe("dark");
  });
});

describe("flip", () => {
  it("toggles between the two themes", () => {
    expect(flip("dark")).toBe("light");
    expect(flip("light")).toBe("dark");
  });
});
