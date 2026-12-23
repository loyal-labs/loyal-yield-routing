import {
  afterEach,
  beforeEach,
  describe,
  expect,
  mock,
  test,
} from "bun:test";
import type { AuthSessionUser } from "@loyal-labs/auth-core";
import type { CapturedNetworkRequest } from "posthog-js";

import type { PublicEnv } from "@/lib/core/config/public";

import {
  __resetAnalyticsStateForTests,
  __setPostHogLoaderForTests,
  getFlagVariant,
  identifyAuthenticatedUser,
  initAnalytics,
  resetAuthenticatedUser,
  setAnalyticsConsent,
  track,
} from "./client";
import {
  inReplayCohort,
  resolvePostHogUiHost,
  sanitizeCapturedNetworkRequest,
} from "./replay";

function makePublicEnv(overrides: Partial<PublicEnv> = {}): PublicEnv {
  return {
    appEnvironment: "prod",
    loyalAppUrl: "https://app.askloyal.com",
    captcha: { mode: "disabled" },
    flagsManifestUrl: undefined,
    solanaEnv: "mainnet",
    solanaRpcEndpoint: "https://api.mainnet-beta.solana.com",
    swap: { mode: "disabled", reason: "test" },
    skillsEnabled: true,
    demoRecipeEnabled: false,
    posthogKey: "phc_test_key",
    posthogHost: "https://us.i.posthog.com",
    posthogProxyPath: "/ingest",
    usercentricsSettingsId: undefined,
    privyAppId: undefined,
    gitBranch: "main",
    gitCommitHash: "abcdef1234567890",
    ...overrides,
  };
}

function makeUser(walletAddress: string): AuthSessionUser {
  return {
    subjectAddress: walletAddress,
    walletAddress,
    displayAddress: walletAddress,
    authMethod: "wallet",
    provider: "phantom",
    smartAccountAddress: undefined,
    settingsPda: undefined,
  };
}

function findWalletByCohort(sampled: boolean): string {
  for (let i = 0; ; i++) {
    const wallet = `wallet-${i}`;
    if (inReplayCohort(`wallet:${wallet}`) === sampled) {
      return wallet;
    }
  }
}

const flushQueue = () => new Promise((resolve) => setTimeout(resolve, 0));

function createFakePostHog(initialDistinctId = "anon-1") {
  let distinctId = initialDistinctId;
  let optedOut = false;
  let flagListeners: Array<() => void> = [];
  let reloadingListeners: Array<() => void> = [];
  const flags = new Map<
    string,
    { enabled: boolean; variant?: string; payload?: unknown }
  >();

  const initCalls: Array<{ token: string; config: Record<string, unknown> }> = [];
  const captureCalls: Array<{ event: string; props?: Record<string, unknown> }> =
    [];
  const identifyCalls: Array<{
    id: string;
    set?: Record<string, unknown>;
    setOnce?: Record<string, unknown>;
  }> = [];
  const registerCalls: Array<Record<string, unknown>> = [];
  const startReplayCalls: Array<unknown> = [];
  const stopReplayCalls: number[] = [];
  let resetCalls = 0;
  let optOutCalls = 0;
  let optInCalls = 0;

  const client = {
    init(token: string, config?: Record<string, unknown>) {
      initCalls.push({ token, config: config ?? {} });
    },
    capture(event: string, props?: Record<string, unknown>) {
      captureCalls.push({ event, props });
    },
    identify(
      id?: string,
      set?: Record<string, unknown>,
      setOnce?: Record<string, unknown>
    ) {
      if (id) {
        distinctId = id;
      }
      identifyCalls.push({ id: id ?? "", set, setOnce });
    },
    get_distinct_id() {
      return distinctId;
    },
    reset() {
      resetCalls += 1;
      distinctId = `anon-reset-${resetCalls}`;
    },
    register(props: Record<string, unknown>) {
      registerCalls.push(props);
    },
    setPersonProperties: mock(),
    opt_out_capturing() {
      optedOut = true;
      optOutCalls += 1;
    },
    opt_in_capturing() {
      optedOut = false;
      optInCalls += 1;
    },
    has_opted_out_capturing() {
      return optedOut;
    },
    startSessionRecording(override?: unknown) {
      startReplayCalls.push(override);
    },
    stopSessionRecording() {
      stopReplayCalls.push(1);
    },
    on(event: string, cb: () => void) {
      if (event === "featureFlagsReloading") {
        reloadingListeners.push(cb);
        return () => {
          reloadingListeners = reloadingListeners.filter((fn) => fn !== cb);
        };
      }
      return () => undefined;
    },
    onFeatureFlags(cb: () => void) {
      flagListeners.push(cb);
      return () => {
        flagListeners = flagListeners.filter((fn) => fn !== cb);
      };
    },
    getFeatureFlagResult(key: string) {
      const value = flags.get(key);
      if (!value) {
        return undefined;
      }
      return { key, ...value };
    },
  };

  return {
    client,
    emitFlagsLoaded() {
      for (const listener of [...flagListeners]) {
        listener();
      }
    },
    setFlag(
      key: string,
      value: { enabled: boolean; variant?: string; payload?: unknown }
    ) {
      flags.set(key, value);
    },
    initCalls,
    captureCalls,
    identifyCalls,
    registerCalls,
    startReplayCalls,
    stopReplayCalls,
    get resetCalls() {
      return resetCalls;
    },
    get optOutCalls() {
      return optOutCalls;
    },
    get optInCalls() {
      return optInCalls;
    },
  };
}

describe("PostHog replay cohort and network redaction", () => {
  test("inReplayCohort assigns a deterministic 20% bucket", () => {
    const ids = Array.from({ length: 10_000 }, (_, i) => `wallet:addr-${i}`);
    const cohort = ids.filter(inReplayCohort);
    expect(ids.slice().reverse().filter(inReplayCohort).reverse()).toEqual(
      cohort
    );
    expect(cohort.length).toBeGreaterThan(1900);
    expect(cohort.length).toBeLessThan(2100);
  });

  test("resolvePostHogUiHost maps regional ingest hosts to app hosts", () => {
    expect(resolvePostHogUiHost("https://us.i.posthog.com")).toBe(
      "https://us.posthog.com"
    );
    expect(resolvePostHogUiHost("https://eu.i.posthog.com")).toBe(
      "https://eu.posthog.com"
    );
  });

  test("sanitizeCapturedNetworkRequest strips Privy/auth payloads, redacts secrets, drops /ingest, and preserves initial navigation", () => {
    const privyReq = sanitizeCapturedNetworkRequest({
      name: "https://auth.privy.io/api/v1/sessions?code=abc123&state=xyz",
      entryType: "resource",
      startTime: 1,
      duration: 20,
      method: "POST",
      status: 200,
      requestHeaders: {
        "privy-id-token": "secret-token",
        "content-type": "application/json",
      },
      responseHeaders: { "set-cookie": "privy=1" },
      requestBody: '{"email":"alice@example.com","otp":"123456"}',
      responseBody: '{"identity_token":"eyJaaaaaaa.eyJbbbbbbb.cccccccc"}',
    } as CapturedNetworkRequest);

    expect(privyReq?.name).toBe("https://auth.privy.io/api/v1/sessions");
    expect(privyReq?.requestHeaders).toBeUndefined();
    expect(privyReq?.responseHeaders).toBeUndefined();
    expect(privyReq?.requestBody).toBeUndefined();
    expect(privyReq?.responseBody).toBeUndefined();

    const authApiReq = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/auth/privy/complete?token=raw",
      entryType: "resource",
      startTime: 2,
      duration: 15,
      method: "POST",
      status: 200,
      requestHeaders: { "privy-id-token": "secret" },
      requestBody: '{"signature":"sig-bytes"}',
      responseBody: '{"ok":true}',
    } as CapturedNetworkRequest);

    expect(authApiReq?.name).toBe(
      "https://app.askloyal.com/api/auth/privy/complete"
    );
    expect(authApiReq?.requestBody).toBeUndefined();
    expect(authApiReq?.responseBody).toBeUndefined();

    const realtimeTokenReq = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/smart-accounts/yield-optimization/realtime/token",
      entryType: "resource",
      startTime: 2.5,
      duration: 12,
      method: "POST",
      status: 200,
      responseBody: '{"token":"secret-realtime-jwt"}',
    } as CapturedNetworkRequest);
    expect(realtimeTokenReq?.responseBody).toBeUndefined();

    const rpcReq = sanitizeCapturedNetworkRequest({
      name: "https://mainnet.helius-rpc.com/?api-key=super-secret&cluster=mainnet",
      entryType: "resource",
      startTime: 3,
      duration: 40,
      method: "POST",
      status: 200,
      requestHeaders: {
        "content-type": "application/json",
        authorization: "Bearer raw-secret",
        "x-request-id": "req-1",
      },
      requestBody:
        '{"method":"getBalance","email":"alice@example.com","jwt":"eyJaaaaaaa.eyJbbbbbbb.cccccccc"}',
      responseBody: '{"result":{"value":42},"privateKey":"should-not-leak"}',
    } as CapturedNetworkRequest);

    expect(rpcReq?.name).toContain("api-key=%5BREDACTED%5D");
    expect(rpcReq?.name).toContain("cluster=mainnet");
    expect(rpcReq?.requestHeaders).toEqual({
      "content-type": "application/json",
      "x-request-id": "req-1",
    });
    expect(rpcReq?.requestBody).toContain('"[REDACTED]"');
    expect(rpcReq?.requestBody).not.toContain("alice@example.com");
    expect(rpcReq?.requestBody).not.toContain("eyJaaaaaaa");
    expect(rpcReq?.responseBody).toContain('"privateKey":"[REDACTED]"');

    const ingestReq = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/ingest/s/?v=2",
      entryType: "resource",
      startTime: 4,
      duration: 5,
    } as CapturedNetworkRequest);
    expect(ingestReq).toBeNull();

    const initialNav = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/app?code=oauth-code&tab=earn",
      entryType: "navigation",
      startTime: 0,
      duration: 120,
      isInitial: true,
    } as CapturedNetworkRequest);
    expect(initialNav).not.toBeNull();
    expect(initialNav?.name).toContain("code=%5BREDACTED%5D");
    expect(initialNav?.name).toContain("tab=earn");
  });

  test("sanitizeCapturedNetworkRequest never records agent keys, pairing codes, or OAuth approvals", () => {
    const createKey = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/agent/keys",
      entryType: "resource",
      startTime: 1,
      duration: 30,
      method: "POST",
      status: 200,
      requestBody: '{"name":"Dot","allowInternal":true}',
      responseBody: '{"plainKey":"loyal_ak_s3cretPart-1","keyPrefix":"loyal_ak_s3c"}',
    } as CapturedNetworkRequest);
    expect(createKey?.name).toBe("https://app.askloyal.com/api/agent/keys");
    expect(createKey?.requestBody).toBeUndefined();
    expect(createKey?.responseBody).toBeUndefined();

    const pairLookup = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/agent/pair/WXYZ-1234",
      entryType: "resource",
      startTime: 2,
      duration: 10,
      method: "GET",
      status: 200,
      responseBody: '{"userCode":"WXYZ-1234"}',
    } as CapturedNetworkRequest);
    expect(pairLookup?.name).not.toContain("WXYZ-1234");
    expect(pairLookup?.responseBody).toBeUndefined();

    const pairApprove = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/agent/pair/approve",
      entryType: "resource",
      startTime: 3,
      duration: 10,
      method: "POST",
      status: 200,
    } as CapturedNetworkRequest);
    expect(pairApprove?.name).toBe(
      "https://app.askloyal.com/api/agent/pair/approve"
    );

    const oauthApprove = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/agent/oauth/approve",
      entryType: "resource",
      startTime: 4,
      duration: 10,
      method: "POST",
      status: 200,
      responseBody: '{"redirectUrl":"https://claude.ai/cb?code=abc&state=xyz"}',
    } as CapturedNetworkRequest);
    expect(oauthApprove?.responseBody).toBeUndefined();

    const pairingPage = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/oauth/authorize?mode=pairing&user_code=WXYZ-1234",
      entryType: "navigation",
      startTime: 0,
      duration: 100,
      isInitial: true,
    } as CapturedNetworkRequest);
    expect(pairingPage?.name).not.toContain("WXYZ-1234");
    expect(pairingPage?.name).toContain("mode=pairing");

    const pairRedirectPage = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/app/agents/pair/WXYZ-1234",
      entryType: "navigation",
      startTime: 0,
      duration: 100,
      isInitial: true,
    } as CapturedNetworkRequest);
    expect(pairRedirectPage?.name).not.toContain("WXYZ-1234");

    const elsewhere = sanitizeCapturedNetworkRequest({
      name: "https://app.askloyal.com/api/portfolio",
      entryType: "resource",
      startTime: 5,
      duration: 10,
      method: "GET",
      status: 200,
      responseBody:
        '{"note":"loyal_ak_s3cretPart-1","plain_key":"x","user_code":"WXYZ-1234"}',
    } as CapturedNetworkRequest);
    expect(elsewhere?.responseBody).not.toContain("loyal_ak_s3cretPart-1");
    expect(elsewhere?.responseBody).not.toContain("WXYZ-1234");
    expect(elsewhere?.responseBody).toContain("[REDACTED_AGENT_KEY]");
  });
});

describe("PostHog browser analytics client boundaries", () => {
  beforeEach(() => {
    __resetAnalyticsStateForTests();
    (globalThis as { window?: unknown }).window = {
      location: {
        origin: "https://app.askloyal.com",
        pathname: "/app",
      },
    };
  });

  afterEach(() => {
    __resetAnalyticsStateForTests();
    delete (globalThis as { window?: unknown }).window;
  });

  test("stays inert when posthogKey is unset", async () => {
    let loaderCalled = false;
    __setPostHogLoaderForTests(async () => {
      loaderCalled = true;
      return createFakePostHog().client as never;
    });

    const env = makePublicEnv({ posthogKey: undefined });
    await initAnalytics(env);
    track(env, "wallet_send_pressed");
    identifyAuthenticatedUser(env, makeUser(findWalletByCohort(true)));
    const flag = await getFlagVariant(env, "onboarding_popup_welcome", null);

    expect(loaderCalled).toBe(false);
    expect(flag).toEqual({ key: "fallback", value: null });
  });

  test("enforces 20% replay cohort, wallet switch reset, consent revocation, and flag resolution", async () => {
    const fake = createFakePostHog("wallet:stale-previous-wallet");
    __setPostHogLoaderForTests(async () => fake.client as never);

    const env = makePublicEnv();
    const sampledWallet = findWalletByCohort(true);
    const unsampledWallet = findWalletByCohort(false);

    await initAnalytics(env);
    expect(fake.initCalls).toHaveLength(1);
    expect(fake.initCalls[0]?.config).toMatchObject({
      api_host: "https://app.askloyal.com/ingest",
      ui_host: "https://us.posthog.com",
      disable_session_recording: true,
      enable_recording_console_log: true,
      capture_pageview: false,
      autocapture: false,
      capture_performance: { network_timing: true, web_vitals: true },
      session_recording: {
        maskAllInputs: true,
        recordHeaders: true,
        recordBody: true,
        streamNetworkBody: true,
      },
    });
    expect(fake.startReplayCalls).toHaveLength(0);

    // Identifying a sampled wallet resets the stale persisted wallet first and starts replay.
    identifyAuthenticatedUser(env, makeUser(sampledWallet));
    fake.setFlag("onboarding_popup_welcome", {
      enabled: true,
      variant: "copy-v2",
      payload: { title: "Start earning" },
    });

    const flagPromise = getFlagVariant(env, "onboarding_popup_welcome", null);
    // Let the queued identify run, then simulate PostHog returning flags for the identified user.
    await flushQueue();
    fake.emitFlagsLoaded();

    const flagResult = await flagPromise;
    expect(fake.resetCalls).toBe(1);
    expect(fake.identifyCalls[0]?.id).toBe(`wallet:${sampledWallet}`);
    expect(fake.startReplayCalls).toEqual([{ sampling: true }]);
    expect(flagResult).toEqual({
      key: "copy-v2",
      value: { title: "Start earning" },
    });

    // Switching to an unsampled wallet resets PostHog, re-registers super properties, and stops replay.
    identifyAuthenticatedUser(env, makeUser(unsampledWallet));
    await flushQueue();
    expect(fake.resetCalls).toBe(2);
    expect(fake.stopReplayCalls.length).toBeGreaterThanOrEqual(1);
    expect(fake.registerCalls.length).toBeGreaterThanOrEqual(3);
    expect(fake.startReplayCalls).toHaveLength(1);

    // Revoking consent stops replay and opts out; further tracks and flags do not fire.
    identifyAuthenticatedUser(env, makeUser(sampledWallet));
    await flushQueue();
    expect(fake.startReplayCalls).toHaveLength(2);

    const capturesBeforeOptOut = fake.captureCalls.length;
    setAnalyticsConsent(env, false);
    expect(fake.optOutCalls).toBe(1);
    track(env, "wallet_swap_pressed");
    await flushQueue();
    expect(fake.captureCalls.length).toBe(capturesBeforeOptOut);
    expect(await getFlagVariant(env, "onboarding_popup_welcome", null)).toEqual(
      { key: "fallback", value: null }
    );

    // Re-enabling consent opts back in and resumes tracking + cohort replay.
    setAnalyticsConsent(env, true);
    track(env, "wallet_swap_pressed", { amount: 10 });
    await flushQueue();
    expect(fake.optInCalls).toBe(1);
    expect(fake.captureCalls.at(-1)).toMatchObject({
      event: "wallet_swap_pressed",
      props: {
        workspace: "website",
        path: "/app",
        amount: 10,
      },
    });

    // Logout resets PostHog and stops replay.
    const resetsBeforeLogout = fake.resetCalls;
    const stopsBeforeLogout = fake.stopReplayCalls.length;
    resetAuthenticatedUser();
    await flushQueue();
    expect(fake.resetCalls).toBe(resetsBeforeLogout + 1);
    expect(fake.stopReplayCalls.length).toBeGreaterThan(stopsBeforeLogout);
  });
});
