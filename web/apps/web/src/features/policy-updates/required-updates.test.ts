import { describe, expect, test } from "bun:test";

import {
  type PolicyUpdateContext,
  resolvePendingPolicyUpdates,
} from "./required-updates";

// The card must stay up until the rotation is complete on chain, including a
// rotation that stopped halfway (no retired policy left, flag still on), and
// must not come back for a lagging read of policies already replaced.

function context(
  earnPolicyRotationRequired: boolean,
  earnRetiredPolicyAddresses: string[]
): PolicyUpdateContext {
  return {
    earn: {
      earnPolicyRotationRequired,
      earnRetiredPolicyAddresses,
      executeEarnPolicyRotation: async () => ({ success: true }),
    },
  };
}

function pending(ctx: PolicyUpdateContext, replaced: string[] = []) {
  return resolvePendingPolicyUpdates(ctx, new Set(replaced)).map(
    (update) => [update.source.id, update.policyAddresses] as const
  );
}

describe("resolvePendingPolicyUpdates", () => {
  test("reports the retired policies the server names", () => {
    expect(pending(context(true, ["a", "b"]))).toEqual([
      ["earn-policy-rotation", ["a", "b"]],
    ]);
  });

  test("keeps a half-finished rotation pending with no retired policies", () => {
    expect(pending(context(true, []))).toEqual([
      ["earn-policy-rotation", []],
    ]);
  });

  test("does not let the replaced filter hide a half-finished rotation", () => {
    expect(pending(context(true, []), ["a", "b"])).toEqual([
      ["earn-policy-rotation", []],
    ]);
  });

  test("drops a lagging read that names only replaced policies", () => {
    expect(pending(context(true, ["a", "b"]), ["a", "b"])).toEqual([]);
  });

  test("keeps policies the session has not replaced yet", () => {
    expect(pending(context(true, ["a", "c"]), ["a"])).toEqual([
      ["earn-policy-rotation", ["c"]],
    ]);
  });

  test("reports nothing once the rotation is complete", () => {
    expect(pending(context(false, []))).toEqual([]);
  });
});
