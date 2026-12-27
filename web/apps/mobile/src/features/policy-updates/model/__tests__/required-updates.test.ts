// The card must stay up until the rotation is complete on chain, including
// after a half-finished run whose retired policies are already gone.

import { detectRequiredPolicyUpdates } from "../required-updates";

const fetchEarnStateMock = jest.fn();
const executeEarnPolicyRotationMock = jest.fn();

jest.mock("@/lib/solana/earn/earn-api", () => ({
  EarnApiError: class EarnApiError extends Error {},
  fetchEarnState: (...args: unknown[]) => fetchEarnStateMock(...args),
}));
jest.mock("@/lib/solana/earn/policy-rotation", () => ({
  executeEarnPolicyRotation: (...args: unknown[]) =>
    executeEarnPolicyRotationMock(...args),
}));
jest.mock("@/lib/wallet/rejection", () => ({
  WalletRejectedError: class WalletRejectedError extends Error {},
}));
const WALLET = "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV";

const globals = globalThis as { __DEV__?: boolean };

describe("detectRequiredPolicyUpdates", () => {
  beforeEach(() => {
    fetchEarnStateMock.mockReset();
    globals.__DEV__ = false;
  });

  it("counts the retired policies the server reports", async () => {
    fetchEarnStateMock.mockResolvedValue({
      policyRotationRequired: true,
      retiredPolicyAddresses: ["a", "b"],
    });
    const updates = await detectRequiredPolicyUpdates(WALLET);
    expect(updates.map((u) => [u.id, u.policyCount])).toEqual([
      ["earn-policy-rotation", 2],
    ]);
  });

  // A rotation stopped after its first transaction: the retired policies are
  // gone, but the new setup policy is missing. The server keeps the flag on.
  it("keeps a half-finished rotation pending with no retired addresses", async () => {
    fetchEarnStateMock.mockResolvedValue({ policyRotationRequired: true });
    const updates = await detectRequiredPolicyUpdates(WALLET);
    expect(updates.map((u) => [u.id, u.policyCount])).toEqual([
      ["earn-policy-rotation", 1],
    ]);
  });

  // Money moves on this answer, so the switch must reach the server as it was.
  it("passes on the offer and the owner's choice", async () => {
    const idleReturn = { amountRaw: "250000000", default: true };
    fetchEarnStateMock.mockResolvedValue({
      policyRotationRequired: true,
      idleReturn,
    });
    const [update] = await detectRequiredPolicyUpdates(WALLET);
    expect(update?.idleReturn).toEqual(idleReturn);

    const signer = {} as Parameters<NonNullable<typeof update>["apply"]>[0];
    await update?.apply(signer, { returnIdle: true });
    await update?.apply(signer, { returnIdle: false });
    expect(
      executeEarnPolicyRotationMock.mock.calls.map(([, choice]) => choice),
    ).toEqual(["return", "keep"]);
  });

  it("reports nothing once the rotation is complete", async () => {
    fetchEarnStateMock.mockResolvedValue({});
    await expect(detectRequiredPolicyUpdates(WALLET)).resolves.toEqual([]);
  });
});
