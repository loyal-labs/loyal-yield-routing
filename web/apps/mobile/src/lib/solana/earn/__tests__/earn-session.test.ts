const store = new Map<string, string>();
const mockGetWalletSigner = jest.fn();

jest.mock("@/config/env", () => ({
  env: { apiBaseUrl: "https://example.test", vercelProtectionBypass: "" },
}));
jest.mock("@/lib/solana/wallet/wallet-details", () => ({
  getWalletSigner: () => mockGetWalletSigner(),
}));
jest.mock(
  "expo-secure-store",
  () => ({
    getItemAsync: async (key: string) => store.get(key) ?? null,
    setItemAsync: async (key: string, value: string) => {
      store.set(key, value);
    },
    deleteItemAsync: async (key: string) => {
      store.delete(key);
    },
  }),
  { virtual: true },
);

const mockFlow = {
  start: jest.fn(),
  observe: jest.fn(),
  complete: jest.fn(),
  cancel: jest.fn(),
  failFrom: jest.fn(),
};
const mockStartLifecycleFlow = jest.fn((_args: unknown) => mockFlow);
jest.mock("@/services/observability", () => ({
  startLifecycleFlow: (args: unknown) => mockStartLifecycleFlow(args),
}));

import type { Signer, WalletStep } from "@/lib/wallet/signer";

const WALLET = "wallet-privy";
const SESSIONS_KEY = "earn.sessions.v2";

function privySigner(): Signer {
  return {
    kind: "privy",
    publicKey: { toBase58: () => WALLET },
    signMessage: async () => new Uint8Array(64),
  } as unknown as Signer;
}

function session(token: string) {
  return {
    token,
    expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
  };
}

describe("earn session", () => {
  let mints: number;
  let earn: typeof import("../earn-session");

  beforeEach(() => {
    jest.resetModules();
    store.clear();
    mints = 0;
    mockGetWalletSigner.mockResolvedValue(privySigner());
    earn = require("../earn-session");
  });

  it("mints once across reads when the server keeps rejecting the fresh token", async () => {
    store.set(SESSIONS_KEY, JSON.stringify({ [WALLET]: session("stale") }));
    global.fetch = jest.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        mints += 1;
        return new Response(JSON.stringify(session(`fresh-${mints}`)), {
          status: 200,
        });
      }
      return new Response(
        JSON.stringify({ error: { code: "invalid_mobile_session" } }),
        { status: 401 },
      );
    }) as unknown as typeof fetch;

    await earn.earnWalletRead(WALLET, "https://example.test/read");
    await earn.earnWalletRead(WALLET, "https://example.test/read");

    expect(mints).toBe(1);
  });

  it.each(["seed-vault", "mwa", "deeplink"] as const)(
    "authenticates %s only on an explicit sign-in, including a retry after cancellation",
    async (kind) => {
      const signer = {
        ...privySigner(),
        kind,
        signMessage: jest.fn()
          .mockRejectedValueOnce(new Error("User declined"))
          .mockResolvedValue(new Uint8Array(64)),
      };
      mockGetWalletSigner.mockResolvedValue(signer);
      global.fetch = jest.fn(async (_url: string, init?: RequestInit) => {
        if (init?.method === "POST") {
          return new Response(JSON.stringify(session("signed-in")));
        }
        const authorized = (init?.headers as Record<string, string>)?.Authorization === "Bearer signed-in";
        return new Response(
          JSON.stringify(authorized ? { balance: 25.28 } : { error: { code: "unauthenticated" } }),
          { status: authorized ? 200 : 401 },
        );
      }) as unknown as typeof fetch;

      expect((await earn.earnWalletRead(WALLET, "https://example.test/earn-state")).status).toBe(401);
      expect(signer.signMessage).not.toHaveBeenCalled();
      await expect(earn.deliberateSession(signer)).rejects.toThrow("User declined");
      await earn.earnWalletRead(WALLET, "https://example.test/earn-state");
      expect(signer.signMessage).toHaveBeenCalledTimes(1);
      expect(await earn.deliberateSession(signer)).toBe("signed-in");
      expect((await earn.earnWalletRead(WALLET, "https://example.test/earn-state")).status).toBe(200);
      expect(signer.signMessage).toHaveBeenCalledTimes(2);
    },
  );

  it("binds an interactive funding request and its retry to the selected mobile wallet", async () => {
    const signer = { ...privySigner(), kind: "mwa", signMessage: jest.fn(async () => new Uint8Array(64)) };
    mockGetWalletSigner.mockResolvedValue(signer);
    const used: string[] = [];
    global.fetch = jest.fn(async (url: string, init?: RequestInit) => {
      if (url.endsWith("/session")) return Response.json(session(`token-${++mints}`));
      expect(init?.credentials).toBe("omit");
      expect(init?.body).toBe('{"signature":"preview"}');
      const bearer = (init?.headers as Record<string, string>).Authorization;
      used.push(bearer);
      return bearer === "Bearer token-2"
        ? Response.json({ ok: true })
        : Response.json({ error: { code: "invalid_mobile_session" } }, { status: 401 });
    }) as unknown as typeof fetch;
    const options = { method: "POST", body: '{"signature":"preview"}', credentials: "omit", interactive: true } as const;
    const path = "https://example.test/api/funding/evm-deposit-address";
    await expect(earn.earnWalletRead("another-wallet", path, options)).rejects.toThrow("Authorize this wallet");
    expect(signer.signMessage).not.toHaveBeenCalled();
    expect((await earn.earnWalletRead(WALLET, path, options)).ok).toBe(true);
    expect(used).toEqual(["Bearer token-1", "Bearer token-2"]);
  });

  it("keeps storage empty when a logout lands while a rejected token is dropped", async () => {
    store.set(
      SESSIONS_KEY,
      JSON.stringify({ [WALLET]: session("stale"), other: session("kept") }),
    );

    await earn.getEarnSessionToken(WALLET);

    const dropping = earn.dropRejectedToken(WALLET, "stale");
    const clearing = earn.clearEarnSession();
    await Promise.all([dropping, clearing]);

    expect(store.has(SESSIONS_KEY)).toBe(false);
  });

  it("leaves no mint cooldown when a logout lands during the rejected retry", async () => {
    store.set(SESSIONS_KEY, JSON.stringify({ [WALLET]: session("stale") }));
    let retryStarted: () => void = () => {};
    const started = new Promise<void>((resolve) => (retryStarted = resolve));
    let releaseRetry: () => void = () => {};
    const gate = new Promise<void>((resolve) => (releaseRetry = resolve));
    let gets = 0;
    global.fetch = jest.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        mints += 1;
        return new Response(JSON.stringify(session(`fresh-${mints}`)), {
          status: 200,
        });
      }
      gets += 1;
      if (gets === 2) {
        retryStarted();
        await gate;
      }
      return new Response(
        JSON.stringify({ error: { code: "invalid_mobile_session" } }),
        { status: 401 },
      );
    }) as unknown as typeof fetch;

    const reading = earn.earnWalletRead(WALLET, "https://example.test/read");
    await started;
    await earn.clearEarnSession();
    releaseRetry();
    await reading;
    await earn.silentSession(privySigner());

    expect(mints).toBe(2);
  });
});

// A phone behind a dead connection used to leave the owner with no answer: the
// mint had no timeout, every later tap joined it, and failures had no reason.
describe("a sign-in that does not finish", () => {
  let earn: typeof import("../earn-session");

  function mwaSigner() {
    return {
      ...privySigner(),
      kind: "mwa",
      signMessage: jest.fn(
        async (_bytes: Uint8Array, onStep?: (step: WalletStep) => void) => {
          onStep?.("connected");
          onStep?.("authorized");
          return new Uint8Array(64);
        },
      ),
    } as unknown as Signer & { signMessage: jest.Mock };
  }

  function stalledFetch() {
    return jest.fn(
      (_url: string, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () =>
            reject(Object.assign(new Error("Aborted"), { name: "AbortError" })),
          );
        }),
    ) as unknown as typeof fetch;
  }

  beforeEach(() => {
    jest.resetModules();
    jest.clearAllMocks();
    jest.useFakeTimers();
    store.clear();
    earn = require("../earn-session");
  });
  afterEach(() => jest.useRealTimers());

  it("ends a stalled mint and resends the same approval on the next attempt", async () => {
    const signer = mwaSigner();
    global.fetch = stalledFetch();

    const first = earn.deliberateSession(signer);
    const joined = earn.deliberateSession(signer);
    const outcomes = Promise.allSettled([first, joined]);
    await jest.advanceTimersByTimeAsync(20_000);
    for (const outcome of await outcomes) {
      expect(outcome).toMatchObject({
        status: "rejected",
        reason: { name: "EarnSignInError", detail: "request_timeout" },
      });
    }
    expect(mockFlow.failFrom).toHaveBeenCalledTimes(1);
    expect(mockFlow.failFrom.mock.calls[0][0]).toBe("backend_session_valid");

    global.fetch = jest.fn(async () =>
      Response.json(session("recovered")),
    ) as unknown as typeof fetch;
    await expect(earn.deliberateSession(signer)).resolves.toBe("recovered");
    expect(signer.signMessage).toHaveBeenCalledTimes(1);
    expect(mockFlow.complete).toHaveBeenCalledWith("completion", {
      authProofKind: "message",
    });
  });

  it("asks the wallet again once the old approval is too old for the server", async () => {
    const signer = mwaSigner();
    global.fetch = jest.fn(async () => {
      throw new TypeError("Network request failed");
    }) as unknown as typeof fetch;
    await expect(earn.deliberateSession(signer)).rejects.toMatchObject({
      detail: "network_unreachable",
    });

    await jest.advanceTimersByTimeAsync(5 * 60_000);
    global.fetch = jest.fn(async () =>
      Response.json(session("recovered")),
    ) as unknown as typeof fetch;
    await expect(earn.deliberateSession(signer)).resolves.toBe("recovered");
    expect(signer.signMessage).toHaveBeenCalledTimes(2);
  });

  it("ends when the wallet never answers, and a later attempt still works", async () => {
    const signer = mwaSigner();
    signer.signMessage.mockImplementationOnce(
      (_bytes: Uint8Array, onStep?: (step: WalletStep) => void) => {
        onStep?.("connected");
        return new Promise(() => {});
      },
    );
    global.fetch = jest.fn(async () =>
      Response.json(session("signed-in")),
    ) as unknown as typeof fetch;

    const outcome = expect(earn.deliberateSession(signer)).rejects.toMatchObject(
      { name: "WalletSessionError", failure: "timeout" },
    );
    await jest.advanceTimersByTimeAsync(120_000);
    await outcome;
    expect(global.fetch).not.toHaveBeenCalled();
    // Stopped while the wallet was reauthorizing the app.
    expect(mockFlow.failFrom.mock.calls[0][0]).toBe("signer_ready");

    await expect(earn.deliberateSession(signer)).resolves.toBe("signed-in");
  });

  it("says why the server refused and does not resend a refused approval", async () => {
    const signer = mwaSigner();
    global.fetch = jest.fn(async () =>
      Response.json({ error: { code: "stale_mobile_auth" } }, { status: 401 }),
    ) as unknown as typeof fetch;

    await expect(earn.deliberateSession(signer)).rejects.toMatchObject({
      status: 401,
      message: expect.stringContaining("automatic date and time"),
    });
    await expect(earn.deliberateSession(signer)).rejects.toThrow();
    expect(signer.signMessage).toHaveBeenCalledTimes(2);
  });

  it("keeps background renewals silent and unreported", async () => {
    global.fetch = jest.fn(async () => {
      throw new TypeError("Network request failed");
    }) as unknown as typeof fetch;

    await expect(earn.silentSession(privySigner())).resolves.toBeNull();
    expect(mockStartLifecycleFlow).not.toHaveBeenCalled();
  });
});
