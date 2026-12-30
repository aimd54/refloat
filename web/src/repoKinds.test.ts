// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { repoKind, repoKinds } from "./repoKinds";

describe("repoKinds", () => {
  it("offers the three tools the server accepts", () => {
    expect(repoKinds.map((k) => k.kind)).toEqual(["restic", "borg", "kopia"]);
  });
  it("lets only borg go without a password", () => {
    expect(repoKinds.filter((k) => !k.passwordRequired).map((k) => k.kind)).toEqual(["borg"]);
  });
  it("falls back to restic for an unknown kind", () => {
    expect(repoKind("duplicati").kind).toBe("restic");
  });
});
