// The server refuses deposits whose Earn policies name a retired router key.
// In store builds the deposit is the only place the owner can sign the change
// (the home-screen card is limited to development builds), so every path out of
// that refusal is asserted here.

import { isSecurityUpdateEnabled } from "@/features/policy-updates/model/required-updates";
import { WalletRejectedError } from "@/lib/wallet/rejection";

import { executeEarnDeposit } from "../deposit";
import { EarnApiError } from "../earn-api";

const mockPrepareEarnDeposit = jest.fn();
const mockPrepareEarnPolicyRotation = jest.fn();
const mockFetchEarnState = jest.fn();
const mockSend = jest.fn();
const mockFlow = {
  start: jest.fn(),
  observe: jest.fn(),
  complete: jest.fn(),
  cancel: jest.fn(),
  failFrom: jest.fn(),
  setVariant: jest.fn(),
  flowId: "flow",
};

// A store build: neither a Metro bundle nor a development variant.
jest.mock("expo-constants", () => ({
  __esModule: true,
  default: { expoConfig: { extra: { isDevelopmentVariant: false } } },
}));
jest.mock("@loyal-labs/actions", () => ({
  normalizeLoyalCluster: (cluster: string) => cluster,
  resolveLoyalClusterForSolanaEnv: () => "mainnet-beta",
}));
jest.mock("@loyal-labs/smart-account-vaults", () => ({
  hydratePreparedEarnUsdcDeposit: (wire: unknown) => wire,
  hydratePreparedOperation: (wire: unknown) => wire,
}));
jest.mock("@/lib/analytics/analytics", () => ({ track: jest.fn() }));
jest.mock("@/lib/solana/rpc/connection", () => ({
  getConnection: () => ({}),
  getSolanaEnv: () => "mainnet",
}));
jest.mock("@/lib/wallet/insufficient-sol-error", () => ({
  assertNativeSolRequirement: jest.fn(),
}));
jest.mock("@/services/observability", () => ({
  startLifecycleFlow: () => mockFlow,
}));
jest.mock("../earn-product-mints", () => ({ EARN_PRODUCT_DECIMALS: 6 }));
jest.mock("../connection-retry", () => ({
  withConnectionRetry: (_label: string, _message: string, run: () => unknown) =>
    run(),
}));
jest.mock("../earn-session", () => ({ ensureEarnSession: jest.fn() }));
jest.mock("../send-prepared", () => ({
  signAndSendPreparedOperations: (args: unknown) => mockSend(args),
}));
jest.mock("../earn-api", () => {
  class MockEarnApiError extends Error {
    constructor(
      message: string,
      readonly code?: string,
      readonly status?: number,
    ) {
      super(message);
    }
  }
  return {
    EarnApiError: MockEarnApiError,
    confirmEarnDeposit: jest.fn(),
    confirmEarnPolicy: jest.fn(),
    fetchEarnState: () => mockFetchEarnState(),
    prepareEarnDeposit: () => mockPrepareEarnDeposit(),
    prepareEarnPolicy: jest.fn(),
    prepareEarnPolicyRotation: () => mockPrepareEarnPolicyRotation(),
  };
});

const WALLET = "Wallet1111111111111111111111111111111111111";
const signer = {
  kind: "mwa",
  publicKey: { toBase58: () => WALLET },
} as unknown as Parameters<typeof executeEarnDeposit>[0]["signer"];

const PREPARED = {
  preparedDeposit: {
    persistence: {},
    prepared: { name: "deposit" },
    vault: { pubkey: { toBase58: () => "vault" } },
  },
};
const rotationRequired = () =>
  new EarnApiError("rotate first", "earn_policy_rotation_required", 409);

function rotation(...stages: string[]) {
  return {
    persistence: { cluster: "mainnet-beta" },
    transactions: stages.map((name) => ({
      operation: { name, payer: WALLET },
    })),
  };
}

const deposit = () =>
  executeEarnDeposit({ signer, amountUsd: 5, mint: "usdc" });

function sentOperations(): string[] {
  return mockSend.mock.calls.flatMap(([args]) =>
    (args as { operations: { name: string }[] }).operations.map((op) => op.name),
  );
}

beforeEach(() => {
  jest.resetAllMocks();
  jest.useFakeTimers();
  mockSend.mockImplementation(
    async ({ operations }: { operations: { name: string }[] }) =>
      operations.map((op) => ({ signature: op.name, confirmedSlot: "1" })),
  );
});
afterEach(() => jest.useRealTimers());

it("rotates the refused policies and then deposits in a store build", async () => {
  expect(isSecurityUpdateEnabled()).toBe(false);
  mockPrepareEarnDeposit
    .mockRejectedValueOnce(rotationRequired())
    .mockResolvedValueOnce(PREPARED);
  mockPrepareEarnPolicyRotation.mockResolvedValue(rotation("route", "setup"));

  await expect(deposit()).resolves.toEqual({ depositSignature: "deposit" });
  expect(sentOperations()).toEqual(["route", "setup", "deposit"]);
});

it("opens no wallet when the owner has too little SOL for the rotation", async () => {
  const refusal = new EarnApiError(
    "The Earn security update needs about 0.0033 SOL in your wallet.",
    "insufficient_native_sol",
    409,
  );
  mockPrepareEarnDeposit.mockRejectedValue(rotationRequired());
  mockPrepareEarnPolicyRotation.mockRejectedValue(refusal);

  await expect(deposit()).rejects.toBe(refusal);
  expect(mockSend).not.toHaveBeenCalled();
});

it("deposits nothing when the owner declines the rotation", async () => {
  mockPrepareEarnDeposit.mockRejectedValue(rotationRequired());
  mockPrepareEarnPolicyRotation.mockResolvedValue(rotation("route", "setup"));
  mockSend.mockRejectedValue(new WalletRejectedError());

  await expect(deposit()).rejects.toBeInstanceOf(WalletRejectedError);
  expect(mockPrepareEarnDeposit).toHaveBeenCalledTimes(1);
  expect(mockFlow.failFrom.mock.calls[0][0]).toBe("policy");
});

it("finishes a rotation that stopped halfway on the next deposit", async () => {
  mockPrepareEarnDeposit.mockRejectedValueOnce(rotationRequired());
  mockPrepareEarnPolicyRotation.mockResolvedValueOnce(rotation("route", "setup"));
  mockSend.mockRejectedValueOnce(new WalletRejectedError("declined", ["route"]));
  await expect(deposit()).rejects.toThrow("declined");

  // The server now adds the missing half to the deposit itself.
  mockPrepareEarnDeposit.mockResolvedValueOnce({
    preparedDeposit: {
      ...PREPARED.preparedDeposit,
      policyFinalizePrepared: { name: "setup" },
    },
  });
  mockSend.mockClear();
  await expect(deposit()).resolves.toEqual({ depositSignature: "deposit" });
  expect(sentOperations()).toEqual(["setup", "deposit"]);
});

it("resumes a halfway rotation the server can only report as a failure", async () => {
  mockPrepareEarnDeposit
    .mockRejectedValueOnce(new EarnApiError("seed advanced", "prepare_failed", 500))
    .mockResolvedValueOnce(PREPARED);
  mockFetchEarnState.mockResolvedValue({ policyRotationRequired: true });
  mockPrepareEarnPolicyRotation.mockResolvedValue(rotation("route", "setup"));

  await expect(deposit()).resolves.toEqual({ depositSignature: "deposit" });
  expect(sentOperations()).toEqual(["route", "setup", "deposit"]);
});

it("reports an ordinary server failure without signing anything", async () => {
  mockPrepareEarnDeposit.mockRejectedValue(
    new EarnApiError("Kamino is down", "prepare_failed", 500),
  );
  mockFetchEarnState.mockResolvedValue({ policyRotationRequired: false });

  await expect(deposit()).rejects.toThrow("Kamino is down");
  expect(mockSend).not.toHaveBeenCalled();
});

it("continues when the server finds nothing left to rotate", async () => {
  mockPrepareEarnDeposit
    .mockRejectedValueOnce(rotationRequired())
    .mockResolvedValueOnce(PREPARED);
  mockPrepareEarnPolicyRotation.mockResolvedValue(null);

  await expect(deposit()).resolves.toEqual({ depositSignature: "deposit" });
  expect(sentOperations()).toEqual(["deposit"]);
});

it("waits for a landed rotation to become visible instead of signing it twice", async () => {
  mockPrepareEarnDeposit
    .mockRejectedValueOnce(rotationRequired())
    .mockRejectedValueOnce(rotationRequired())
    .mockRejectedValueOnce(rotationRequired())
    .mockResolvedValueOnce(PREPARED);
  mockPrepareEarnPolicyRotation.mockResolvedValue(rotation("route", "setup"));

  const depositing = deposit();
  await jest.advanceTimersByTimeAsync(10_000);
  await expect(depositing).resolves.toEqual({ depositSignature: "deposit" });
  expect(mockPrepareEarnPolicyRotation).toHaveBeenCalledTimes(1);
});

it("stops with a clear message when the rotation never becomes visible", async () => {
  mockPrepareEarnDeposit.mockRejectedValue(rotationRequired());
  mockPrepareEarnPolicyRotation.mockResolvedValue(rotation("route", "setup"));

  const outcome = expect(deposit()).rejects.toThrow("No USDC was deposited yet");
  await jest.advanceTimersByTimeAsync(20_000);
  await outcome;
  expect(sentOperations()).toEqual(["route", "setup"]);
});
