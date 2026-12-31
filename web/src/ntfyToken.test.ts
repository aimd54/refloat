// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { tokenHint } from "./ntfyToken";

describe("tokenHint", () => {
  const saved = "https://bob:[REDACTED]@ntfy.internal";
  it("says that a blank field keeps the token of the same server", () => {
    for (const typed of [saved, "https://ntfy.internal", "https://NTFY.internal:443/base"]) {
      expect(tokenHint(saved, typed)).toContain("blank keeps the current one");
    }
    expect(tokenHint("", "https://ntfy.internal")).toContain("blank keeps the current one");
  });
  it("asks for the token of another server", () => {
    for (const typed of ["https://other.internal", "http://ntfy.internal", "https://ntfy.internal:8443", "", "ntfy.internal"]) {
      expect(tokenHint(saved, typed)).toContain("the saved one will be deleted");
    }
  });
});
