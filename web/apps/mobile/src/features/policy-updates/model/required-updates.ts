import Constants from "expo-constants";

import { EarnApiError, fetchEarnState } from "@/lib/solana/earn/earn-api";
import { executeEarnPolicyRotation } from "@/lib/solana/earn/policy-rotation";
import { WalletRejectedError } from "@/lib/wallet/rejection";
import type { Signer } from "@/lib/wallet/signer";

// One on-chain policy change the owner has to sign before Loyal's automation
// may rely on it. Every source below feeds the same home-screen card and
// launch sheet, so a future policy migration only adds a source here.
export type RequiredPolicyUpdate = {
  id: string;
  // On-chain policies this update replaces; summed for the card's copy.
  policyCount: number;
  apply: (signer: Signer) => Promise<void>;
};

type PolicyUpdateSource = (
  walletAddress: string,
) => Promise<RequiredPolicyUpdate | null>;

// Earn policies that still name a retired router key (62JLk, BAqg, 9DAZ).
// The server detects them on chain and builds the rotation.
const earnPolicyRotation: PolicyUpdateSource = async (walletAddress) => {
  const state = await fetchEarnState(walletAddress);
  const retired = state.retiredPolicyAddresses ?? [];
  if (!state.policyRotationRequired && retired.length === 0) {
    return null;
  }
  return {
    id: "earn-policy-rotation",
    policyCount: Math.max(retired.length, 1),
    apply: async (signer) => {
      await executeEarnPolicyRotation(signer);
    },
  };
};

// Dev-only preview: EXPO_PUBLIC_PREVIEW_SECURITY_UPDATE=success|fail|decline
// adds a fake pending update so the card, sheet and dialog can be exercised on
// any wallet without touching the chain. Release bundles drop it (__DEV__).
type PreviewMode = "success" | "fail" | "decline";
const PREVIEW_MODE: PreviewMode | null = (() => {
  if (typeof __DEV__ === "undefined" || !__DEV__) return null;
  const raw = process.env.EXPO_PUBLIC_PREVIEW_SECURITY_UPDATE;
  if (raw === "1" || raw === "success") return "success";
  return raw === "fail" || raw === "decline" ? raw : null;
})();
let previewApplied = false;

const devPreview: PolicyUpdateSource = async () => {
  if (!PREVIEW_MODE || previewApplied) return null;
  return {
    id: "dev-preview",
    policyCount: 3,
    apply: async () => {
      await new Promise((resolve) => setTimeout(resolve, 1500));
      if (PREVIEW_MODE === "fail") {
        throw new Error("Preview: simulated security update failure.");
      }
      if (PREVIEW_MODE === "decline") {
        throw new WalletRejectedError();
      }
      previewApplied = true;
    },
  };
};

const SOURCES: readonly PolicyUpdateSource[] = [earnPolicyRotation, devPreview];

// No session yet, or no Earn account: nothing to update, not an incident.
function isExpectedRefusal(error: unknown): boolean {
  return (
    error instanceof EarnApiError &&
    error.status !== undefined &&
    error.status >= 400 &&
    error.status < 500
  );
}

// Under test: the card and sheet appear only in development variants
// ("Loyal (Dev)", com.loyal.app.dev) and Metro bundles, never in store builds.
// Deposits still rotate retired policies everywhere (see deposit.ts).
export function isSecurityUpdateEnabled(): boolean {
  if (typeof __DEV__ !== "undefined" && __DEV__) return true;
  return Constants.expoConfig?.extra?.isDevelopmentVariant === true;
}

// Read-only and prompt-free: sources must only use silent session reads. A
// source that fails is skipped so one unavailable backend can't hide the rest.
export async function detectRequiredPolicyUpdates(
  walletAddress: string,
): Promise<RequiredPolicyUpdate[]> {
  if (!isSecurityUpdateEnabled()) return [];
  const results = await Promise.allSettled(
    SOURCES.map((source) => source(walletAddress)),
  );
  const updates: RequiredPolicyUpdate[] = [];
  for (const result of results) {
    if (result.status === "fulfilled") {
      if (result.value) updates.push(result.value);
    } else if (!isExpectedRefusal(result.reason)) {
      console.warn("[policy-updates] detection failed", result.reason);
    }
  }
  return updates;
}
