"use client";

import type { AuthSessionUser } from "@loyal-labs/auth-core";
import {
  type AnalyticsProperties,
  createWorkspaceProfileUpdate,
} from "@loyal-labs/shared";
import type { PostHog } from "posthog-js";

import type { PublicEnv } from "@/lib/core/config/public";
import {
  resetBrowserJourneys,
  restoreBrowserJourneys,
} from "@/features/observability/client";
import { identifyDatadogJourneyUser } from "@/features/observability/datadog.client";

import {
  type FrontendAnalyticsEventName,
  getFrontendPageViewEventName,
} from "./events";
import {
  inReplayCohort,
  resolvePostHogUiHost,
  sanitizeCapturedNetworkRequest,
} from "./replay";

export type AnalyticsFlagVariant = {
  key: string;
  value: unknown;
};

type PostHogClient = Pick<
  PostHog,
  | "capture"
  | "get_distinct_id"
  | "getFeatureFlagResult"
  | "has_opted_out_capturing"
  | "identify"
  | "init"
  | "on"
  | "onFeatureFlags"
  | "opt_in_capturing"
  | "opt_out_capturing"
  | "register"
  | "reset"
  | "setPersonProperties"
  | "startSessionRecording"
  | "stopSessionRecording"
>;

type PostHogLoader = () => Promise<PostHogClient>;

const WEBSITE_WORKSPACE = "website" as const;

let posthogLoader: PostHogLoader = async () => {
  const mod = await import("./posthog-sdk");
  return mod.default;
};

let posthogClient: PostHogClient | null = null;
let initializedKey: string | null = null;
let initPromise: Promise<PostHogClient | null> | null = null;
let operationQueue: Promise<void> = Promise.resolve();
let registeredSuperProperties: AnalyticsProperties | null = null;
let consentAllowed = true;
let authGeneration = 0;

let lastIdentifiedDistinctId: string | null = null;
let lastProfiledDistinctId: string | null = null;
let lastProfileFingerprint: string | null = null;
let replayWallet: string | null = null;

let flagsLoaded = false;
let flagsReloading = false;
let flagWaiters: Array<() => void> = [];
let unsubscribeFeatureFlags: (() => void) | null = null;
let unsubscribeFeatureFlagsReloading: (() => void) | null = null;

function isClientEnvironment(): boolean {
  return typeof window !== "undefined";
}

function getCurrentPathname(): string | undefined {
  if (!isClientEnvironment()) {
    return undefined;
  }

  return window.location.pathname;
}

function withPath(properties?: AnalyticsProperties): AnalyticsProperties {
  const path = getCurrentPathname();

  if (!path) {
    return properties ?? {};
  }

  return {
    path,
    ...(properties ?? {}),
  };
}

function getApiHost(publicEnv: PublicEnv): string | undefined {
  if (!isClientEnvironment()) {
    return undefined;
  }

  return `${window.location.origin}${publicEnv.posthogProxyPath}`;
}

function buildSuperProperties(publicEnv: PublicEnv): AnalyticsProperties {
  return {
    app_environment: publicEnv.appEnvironment,
    app_solana_env: publicEnv.solanaEnv,
    git_branch: publicEnv.gitBranch,
    git_commit_hash: publicEnv.gitCommitHash,
    workspace: WEBSITE_WORKSPACE,
  };
}

function getClientKey(publicEnv: PublicEnv): string {
  return JSON.stringify({
    key: publicEnv.posthogKey ?? null,
    host: publicEnv.posthogHost,
    proxyPath: publicEnv.posthogProxyPath,
    appEnvironment: publicEnv.appEnvironment,
    solanaEnv: publicEnv.solanaEnv,
    gitBranch: publicEnv.gitBranch,
    gitCommitHash: publicEnv.gitCommitHash,
  });
}

function flushFlagWaiters(): void {
  const waiters = flagWaiters;
  flagWaiters = [];
  for (const resolve of waiters) {
    resolve();
  }
}

function registerCurrentSuperProperties(client: PostHogClient): void {
  if (!registeredSuperProperties) {
    return;
  }

  try {
    client.register(registeredSuperProperties);
  } catch (error) {
    console.error("Failed to register PostHog super properties", error);
  }
}

function stopReplay(client: PostHogClient): void {
  if (!replayWallet) {
    return;
  }

  replayWallet = null;
  try {
    client.stopSessionRecording();
  } catch (error) {
    console.error("Failed to stop PostHog session recording", error);
  }
}

function syncReplayForWallet(client: PostHogClient, distinctId: string): void {
  if (!consentAllowed || client.has_opted_out_capturing()) {
    stopReplay(client);
    return;
  }

  if (inReplayCohort(distinctId)) {
    if (replayWallet !== distinctId) {
      replayWallet = distinctId;
      try {
        client.startSessionRecording({ sampling: true });
      } catch (error) {
        replayWallet = null;
        console.error("Failed to start PostHog session recording", error);
      }
    }
    return;
  }

  stopReplay(client);
}

function canTrack(publicEnv: PublicEnv): boolean {
  return (
    isClientEnvironment() &&
    consentAllowed &&
    Boolean(publicEnv.posthogKey)
  );
}

async function ensureClient(
  publicEnv: PublicEnv
): Promise<PostHogClient | null> {
  if (!canTrack(publicEnv)) {
    return null;
  }

  const nextKey = getClientKey(publicEnv);
  if (posthogClient && initializedKey === nextKey) {
    return posthogClient;
  }

  if (initPromise && initializedKey === nextKey) {
    return initPromise;
  }

  const token = publicEnv.posthogKey;
  const apiHost = getApiHost(publicEnv);
  if (!token || !apiHost) {
    return null;
  }

  const proxyPath = publicEnv.posthogProxyPath;
  const superProperties = buildSuperProperties(publicEnv);
  initializedKey = nextKey;
  registeredSuperProperties = superProperties;

  initPromise = (async () => {
    try {
      const sdk = await posthogLoader();
      if (!consentAllowed) {
        initPromise = null;
        return null;
      }

      unsubscribeFeatureFlags?.();
      unsubscribeFeatureFlagsReloading?.();
      flagsLoaded = false;
      flagsReloading = false;

      sdk.init(token, {
        api_host: apiHost,
        ui_host: resolvePostHogUiHost(publicEnv.posthogHost),
        persistence: "localStorage",
        person_profiles: "identified_only",
        capture_pageview: false,
        capture_pageleave: false,
        autocapture: false,
        capture_dead_clicks: false,
        capture_exceptions: false,
        disable_surveys: true,
        // Wait for an identified wallet in the 20% cohort before recording.
        disable_session_recording: true,
        enable_recording_console_log: true,
        capture_performance: {
          network_timing: true,
          web_vitals: true,
        },
        session_recording: {
          maskAllInputs: true,
          blockClass: "ph-no-capture",
          maskTextClass: "ph-mask",
          recordHeaders: true,
          recordBody: true,
          streamNetworkBody: true,
          maskCapturedNetworkRequestFn: (request) =>
            sanitizeCapturedNetworkRequest(request, proxyPath),
        },
        debug: publicEnv.appEnvironment !== "prod",
      });

      if (sdk.has_opted_out_capturing()) {
        sdk.opt_in_capturing({ captureEventName: false });
      }

      registerCurrentSuperProperties(sdk);

      unsubscribeFeatureFlagsReloading = sdk.on("featureFlagsReloading", () => {
        flagsReloading = true;
      });
      unsubscribeFeatureFlags = sdk.onFeatureFlags(() => {
        flagsLoaded = true;
        flagsReloading = false;
        flushFlagWaiters();
      });

      posthogClient = sdk;
      return sdk;
    } catch (error) {
      console.error("Failed to initialize PostHog", error);
      initializedKey = null;
      initPromise = null;
      flushFlagWaiters();
      return null;
    }
  })();

  return initPromise;
}

function enqueue(action: () => Promise<void> | void): Promise<void> {
  const next = operationQueue.then(action).catch((error) => {
    console.error("PostHog analytics operation failed", error);
  });
  operationQueue = next;
  return next;
}

function buildFrontendProfileProperties(
  user: AuthSessionUser
): AnalyticsProperties {
  const profileProperties: AnalyticsProperties = {
    auth_method: user.authMethod,
  };

  if (user.provider) {
    profileProperties.provider = user.provider;
  }
  if (user.displayAddress) {
    profileProperties.display_address = user.displayAddress;
  }
  if (user.walletAddress) {
    profileProperties.wallet_address = user.walletAddress;
  }
  if (user.smartAccountAddress) {
    profileProperties.smart_account_address = user.smartAccountAddress;
  }
  if (user.settingsPda) {
    profileProperties.settings_pda = user.settingsPda;
  }

  return profileProperties;
}

function buildFrontendProfileFingerprint(user: AuthSessionUser): string {
  return JSON.stringify({
    authMethod: user.authMethod,
    provider: user.provider ?? null,
    displayAddress: user.displayAddress ?? null,
    walletAddress: user.walletAddress ?? null,
    smartAccountAddress: user.smartAccountAddress ?? null,
    settingsPda: user.settingsPda ?? null,
  });
}

function getWalletDistinctId(user: AuthSessionUser): string | null {
  if (!user.walletAddress) {
    return null;
  }

  return `wallet:${user.walletAddress}`;
}

export function initAnalytics(publicEnv: PublicEnv): Promise<void> {
  if (!canTrack(publicEnv)) {
    return Promise.resolve();
  }

  return enqueue(async () => {
    await ensureClient(publicEnv);
  });
}

export function setAnalyticsConsent(
  publicEnv: PublicEnv,
  hasConsent: boolean
): void {
  consentAllowed = hasConsent;

  if (!hasConsent) {
    if (posthogClient) {
      stopReplay(posthogClient);
      try {
        posthogClient.opt_out_capturing();
      } catch (error) {
        console.error("Failed to opt out of PostHog capturing", error);
      }
    }
    return;
  }

  if (!publicEnv.posthogKey || !isClientEnvironment()) {
    return;
  }

  void enqueue(async () => {
    if (!consentAllowed) {
      return;
    }

    const client = await ensureClient(publicEnv);
    if (!client || !consentAllowed) {
      return;
    }

    try {
      if (client.has_opted_out_capturing()) {
        client.opt_in_capturing({ captureEventName: false });
      }
      if (lastIdentifiedDistinctId) {
        syncReplayForWallet(client, lastIdentifiedDistinctId);
      }
    } catch (error) {
      console.error("Failed to opt in to PostHog capturing", error);
    }
  });
}

export function track(
  publicEnv: PublicEnv,
  event: string,
  properties?: AnalyticsProperties
): void {
  if (!canTrack(publicEnv)) {
    return;
  }

  const eventProperties: AnalyticsProperties = {
    workspace: WEBSITE_WORKSPACE,
    ...withPath(properties),
  };

  void enqueue(async () => {
    const client = await ensureClient(publicEnv);
    if (!client || !consentAllowed || client.has_opted_out_capturing()) {
      return;
    }

    try {
      client.capture(event, eventProperties);
    } catch (error) {
      console.error("Failed to capture PostHog event", error);
    }
  });
}

export function trackFrontendAnalyticsEvent(
  publicEnv: PublicEnv,
  event: FrontendAnalyticsEventName,
  properties?: AnalyticsProperties
): void {
  track(publicEnv, event, properties);
}

export function trackPageView(publicEnv: PublicEnv, pathname: string): void {
  track(publicEnv, getFrontendPageViewEventName(pathname), { path: pathname });
}

// Resolves a PostHog feature-flag variant ({ key, value }); resolves the
// fallback (key "fallback") when flags are unavailable or the flag is
// missing/disabled. Calling this counts as a feature-flag exposure, so only
// call it when the flagged surface is actually about to show.
export async function getFlagVariant(
  publicEnv: PublicEnv,
  flagKey: string,
  fallbackValue: unknown
): Promise<AnalyticsFlagVariant> {
  const fallback: AnalyticsFlagVariant = {
    key: "fallback",
    value: fallbackValue,
  };

  if (!canTrack(publicEnv)) {
    return fallback;
  }

  try {
    await enqueue(async () => {
      await ensureClient(publicEnv);
    });

    const client = posthogClient;
    if (!client || !consentAllowed || client.has_opted_out_capturing()) {
      return fallback;
    }

    if (!flagsLoaded || flagsReloading) {
      await new Promise<void>((resolve) => {
        flagWaiters.push(resolve);
      });
    }

    if (!consentAllowed || client.has_opted_out_capturing()) {
      return fallback;
    }

    const result = client.getFeatureFlagResult(flagKey);
    if (!result || !result.enabled) {
      return fallback;
    }

    return {
      key: typeof result.variant === "string" ? result.variant : "true",
      value: result.payload !== undefined ? result.payload : fallbackValue,
    };
  } catch (error) {
    console.error("Failed to get PostHog feature flag variant", error);
    return fallback;
  }
}

export function identifyAuthenticatedUser(
  publicEnv: PublicEnv,
  user: AuthSessionUser | null
): void {
  if (!user) {
    return;
  }

  const distinctId = getWalletDistinctId(user);
  if (!distinctId) {
    return;
  }

  identifyDatadogJourneyUser(user.walletAddress ?? null);
  const profileFingerprint = buildFrontendProfileFingerprint(user);
  const profileProperties = buildFrontendProfileProperties(user);
  const shouldRefreshWorkspaceProfile = lastIdentifiedDistinctId !== distinctId;
  const shouldResetPrevious =
    shouldRefreshWorkspaceProfile && lastIdentifiedDistinctId !== null;
  const shouldUpdateProfile =
    lastProfiledDistinctId !== distinctId ||
    lastProfileFingerprint !== profileFingerprint;

  if (shouldRefreshWorkspaceProfile) {
    if (shouldResetPrevious) {
      authGeneration += 1;
      resetBrowserJourneys();
    }
    void restoreBrowserJourneys(user.walletAddress ?? null);
    lastIdentifiedDistinctId = distinctId;
  }

  if (shouldUpdateProfile) {
    lastProfiledDistinctId = distinctId;
    lastProfileFingerprint = profileFingerprint;
  }

  if (!canTrack(publicEnv)) {
    return;
  }

  const generation = authGeneration;
  const workspaceUpdate = shouldRefreshWorkspaceProfile
    ? createWorkspaceProfileUpdate(WEBSITE_WORKSPACE)
    : null;

  void enqueue(async () => {
    if (generation !== authGeneration || !consentAllowed) {
      return;
    }

    const client = await ensureClient(publicEnv);
    if (
      !client ||
      generation !== authGeneration ||
      !consentAllowed ||
      client.has_opted_out_capturing()
    ) {
      return;
    }

    try {
      if (shouldRefreshWorkspaceProfile) {
        const persistedDistinctId = client.get_distinct_id();
        const switchingPersistedWallet =
          typeof persistedDistinctId === "string" &&
          persistedDistinctId.startsWith("wallet:") &&
          persistedDistinctId !== distinctId;

        if (shouldResetPrevious || switchingPersistedWallet) {
          stopReplay(client);
          client.reset();
          registerCurrentSuperProperties(client);
        }

        const setProps: AnalyticsProperties = {
          ...(shouldUpdateProfile ? profileProperties : {}),
          ...(workspaceUpdate?.set ?? {}),
        };
        const setOnceProps = workspaceUpdate?.setOnce;

        // PostHog reloads flags asynchronously whenever distinct_id changes.
        if (client.get_distinct_id() !== distinctId) {
          flagsLoaded = false;
          flagsReloading = true;
        }
        client.identify(distinctId, setProps, setOnceProps);
      } else if (shouldUpdateProfile) {
        client.setPersonProperties(profileProperties);
      }

      syncReplayForWallet(client, distinctId);
    } catch (error) {
      console.error("Failed to identify PostHog user", error);
    }
  });
}

export function resetAuthenticatedUser(): void {
  authGeneration += 1;
  identifyDatadogJourneyUser(null);
  resetBrowserJourneys();
  lastIdentifiedDistinctId = null;
  lastProfiledDistinctId = null;
  lastProfileFingerprint = null;

  if (!posthogClient && !initPromise) {
    replayWallet = null;
    return;
  }

  void enqueue(() => {
    const client = posthogClient;
    if (!client) {
      replayWallet = null;
      return;
    }

    try {
      stopReplay(client);
      flagsLoaded = false;
      flagsReloading = false;
      client.reset();
      registerCurrentSuperProperties(client);
    } catch (error) {
      console.error("Failed to reset PostHog user", error);
    }
  });
}

export function __setPostHogLoaderForTests(loader: PostHogLoader): void {
  posthogLoader = loader;
}

export function __resetAnalyticsStateForTests(): void {
  unsubscribeFeatureFlags?.();
  unsubscribeFeatureFlagsReloading?.();
  unsubscribeFeatureFlags = null;
  unsubscribeFeatureFlagsReloading = null;
  posthogLoader = async () => {
    const mod = await import("./posthog-sdk");
    return mod.default;
  };
  posthogClient = null;
  initializedKey = null;
  initPromise = null;
  operationQueue = Promise.resolve();
  registeredSuperProperties = null;
  consentAllowed = true;
  authGeneration = 0;
  lastIdentifiedDistinctId = null;
  lastProfiledDistinctId = null;
  lastProfileFingerprint = null;
  replayWallet = null;
  flagsLoaded = false;
  flagsReloading = false;
  flushFlagWaiters();
}
