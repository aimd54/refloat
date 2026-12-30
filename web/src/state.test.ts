// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { changeState, mappingState, rpoState, runState, scoreState } from "./state";

describe("state mappings", () => {
  it("maps drill run statuses", () => {
    expect(runState("passed")).toBe("ok");
    expect(runState("failed")).toBe("failed");
    expect(runState("running")).toBe("running");
    expect(runState("queued")).toBe("unknown");
  });
  it("maps mapping statuses", () => {
    expect(mappingState("confirmed")).toBe("ok");
    expect(mappingState("suggested")).toBe("late");
    expect(mappingState("rejected")).toBe("failed");
  });
  it("bands the confidence score", () => {
    expect(scoreState(100)).toBe("ok");
    expect(scoreState(70)).toBe("ok");
    expect(scoreState(69)).toBe("late");
    expect(scoreState(40)).toBe("late");
    expect(scoreState(39)).toBe("failed");
    expect(scoreState(0)).toBe("failed");
  });
  it("reads RPO", () => {
    const base = { policy_seconds: 86400 };
    expect(rpoState({ ...base, mapped: false, breach: false } as never)).toBe("unknown");
    expect(rpoState({ ...base, mapped: true, breach: false } as never)).toBe("failed");
    expect(rpoState({ ...base, mapped: true, breach: true, measured_seconds: 9e5 } as never)).toBe("failed");
    expect(rpoState({ ...base, mapped: true, breach: false, measured_seconds: 60 } as never)).toBe("ok");
  });
  it("maps change types", () => {
    expect(changeState("appeared")).toBe("ok");
    expect(changeState("changed")).toBe("late");
    expect(changeState("disappeared")).toBe("failed");
  });
});
