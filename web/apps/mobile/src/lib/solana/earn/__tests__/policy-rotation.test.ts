// The rotation is signed by the owner but built by the server, so the device
// must refuse a payload it would not have built itself: another fee payer or
// another network. These guards compile fine while broken, hence the tests.

import { executeEarnPolicyRotation } from "../policy-rotation";

const prepareEarnPolicyRotation = jest.fn();
const signAndSendPreparedOperations = jest.fn();
let solanaEnv = "mainnet";

jest.mock(
  "@loyal-labs/actions",
  () => ({
    normalizeLoyalCluster: (cluster: string) => cluster,
    resolveLoyalClusterForSolanaEnv: (env: string) =>
      env === "mainnet" ? "mainnet-beta" : "devnet",
  }),
  { virtual: true },
);

jest.mock(
  "@loyal-labs/smart-account-vaults",
  () => ({
    hydratePreparedOperation: (wire: unknown) => wire,
    KaminoUpstreamError: class extends Error {},
  }),
  { virtual: true },
);

jest.mock("@/lib/solana/rpc/connection", () => ({
  getConnection: () => ({ rpc: true }),
  getSolanaEnv: () => solanaEnv,
}));

jest.mock("../earn-api", () => ({
  prepareEarnPolicyRotation: (...args: unknown[]) =>
    prepareEarnPolicyRotation(...args),
}));

jest.mock("../send-prepared", () => ({
  signAndSendPreparedOperations: (...args: unknown[]) =>
    signAndSendPreparedOperations(...args),
}));

const WALLET = "Wallet1111111111111111111111111111111111111";
const signer = {
  kind: "privy",
  publicKey: { toBase58: () => WALLET },
} as unknown as Parameters<typeof executeEarnPolicyRotation>[0];

function rotation(overrides: {
  payer?: string;
  cluster?: string;
  count?: number;
}) {
  return {
    persistence: { cluster: overrides.cluster ?? "mainnet-beta" },
    transactions: Array.from({ length: overrides.count ?? 2 }, (_, index) => ({
      operation: { payer: overrides.payer ?? WALLET, operation: `op-${index}` },
      removedPolicyAccounts: [],
      stage: `stage-${index}`,
    })),
  };
}

beforeEach(() => {
  jest.clearAllMocks();
  solanaEnv = "mainnet";
});

it("signs every server-built transaction in order", async () => {
  prepareEarnPolicyRotation.mockResolvedValue(rotation({ count: 2 }));
  signAndSendPreparedOperations.mockResolvedValue([
    { signature: "sig-0", confirmedSlot: "1" },
    { signature: "sig-1", confirmedSlot: "2" },
  ]);

  await expect(executeEarnPolicyRotation(signer)).resolves.toEqual({
    signatures: ["sig-0", "sig-1"],
  });
  const [{ operations }] = signAndSendPreparedOperations.mock.calls[0];
  expect(operations.map((op: { operation: string }) => op.operation)).toEqual([
    "op-0",
    "op-1",
  ]);
});

it("tells the server what the owner chose for the idle USDC", async () => {
  prepareEarnPolicyRotation.mockResolvedValue(null);

  await executeEarnPolicyRotation(signer, "keep");
  expect(prepareEarnPolicyRotation).toHaveBeenCalledWith(WALLET, "keep");
});

it("signs nothing when the server has nothing left to rotate", async () => {
  prepareEarnPolicyRotation.mockResolvedValue(null);

  await expect(executeEarnPolicyRotation(signer)).resolves.toEqual({
    signatures: [],
  });
  expect(signAndSendPreparedOperations).not.toHaveBeenCalled();
});

// The security card shows this message, so it must reach it word for word.
it("signs nothing and keeps the server's words when it refuses", async () => {
  const refusal = Object.assign(
    new Error(
      "The Earn security update needs about 0.0033 SOL in your wallet for network fees and account rent. Add at least 0.0021 SOL and try again. Nothing was changed.",
    ),
    { code: "insufficient_native_sol" },
  );
  prepareEarnPolicyRotation.mockRejectedValue(refusal);

  await expect(executeEarnPolicyRotation(signer)).rejects.toBe(refusal);
  expect(signAndSendPreparedOperations).not.toHaveBeenCalled();
});

it("refuses a rotation that names another fee payer", async () => {
  prepareEarnPolicyRotation.mockResolvedValue(
    rotation({ payer: "Attacker111111111111111111111111111111111111" }),
  );

  await expect(executeEarnPolicyRotation(signer)).rejects.toThrow(
    "another fee payer",
  );
  expect(signAndSendPreparedOperations).not.toHaveBeenCalled();
});

it("refuses a rotation prepared for another network", async () => {
  prepareEarnPolicyRotation.mockResolvedValue(rotation({ cluster: "devnet" }));

  await expect(executeEarnPolicyRotation(signer)).rejects.toThrow(
    "another network",
  );
  expect(signAndSendPreparedOperations).not.toHaveBeenCalled();
});
