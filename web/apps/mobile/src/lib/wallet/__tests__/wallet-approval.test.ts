// A wallet app that takes the approval and never answers used to hold a sign-in
// open with nothing on screen. These limits compile fine while broken.

import type { Signer } from "../signer";
import {
  APPROVAL_TIMEOUT_MS,
  awaitWalletApproval,
  RETURN_GRACE_MS,
} from "../wallet-approval";

let mockAppStateListener: ((state: string) => void) | null = null;

jest.mock("react-native", () => ({
  AppState: {
    addEventListener: (_event: string, listener: (state: string) => void) => {
      mockAppStateListener = listener;
      return {
        remove: () => {
          mockAppStateListener = null;
        },
      };
    },
  },
}));

const signer = (kind: Signer["kind"]) => ({ kind }) as Signer;
const never = () => new Promise<string>(() => {});

beforeEach(() => {
  mockAppStateListener = null;
  jest.useFakeTimers();
});
afterEach(() => jest.useRealTimers());

it("gives up shortly after the owner is back without an answer", async () => {
  const outcome = expect(
    awaitWalletApproval(signer("mwa"), never()),
  ).rejects.toMatchObject({ failure: "timeout" });

  mockAppStateListener?.("background");
  await jest.advanceTimersByTimeAsync(RETURN_GRACE_MS * 2);
  expect(mockAppStateListener).not.toBeNull();
  mockAppStateListener?.("active");
  await jest.advanceTimersByTimeAsync(RETURN_GRACE_MS);

  await outcome;
  expect(mockAppStateListener).toBeNull();
});

it("keeps an answer that arrives right after the return", async () => {
  let answer: (value: string) => void = () => {};
  const approval = awaitWalletApproval(
    signer("mwa"),
    new Promise<string>((resolve) => (answer = resolve)),
  );
  mockAppStateListener?.("background");
  mockAppStateListener?.("active");
  await jest.advanceTimersByTimeAsync(RETURN_GRACE_MS - 1);
  answer("signature");

  await expect(approval).resolves.toBe("signature");
});

it("ends without any app switch too", async () => {
  const outcome = expect(
    awaitWalletApproval(signer("local"), never()),
  ).rejects.toMatchObject({ failure: "timeout" });
  expect(mockAppStateListener).toBeNull();
  await jest.advanceTimersByTimeAsync(APPROVAL_TIMEOUT_MS);
  await outcome;
});
