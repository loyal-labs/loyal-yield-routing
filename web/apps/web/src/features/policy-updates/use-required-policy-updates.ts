"use client";

import { useEffect, useRef, useState } from "react";

import type { EarnPositionData } from "@/components/wallet-workspace/facelift/use-earn-position-data";
import { useAuthSession } from "@/contexts/auth-session-context";
import { usePublicEnv } from "@/contexts/public-env-context";

import { readSecurityUpdateOptIn } from "./dev-gate";
import { resolvePendingPolicyUpdates } from "./required-updates";

type ApplyStatus =
  | { kind: "idle" }
  | { kind: "applying" }
  /** Everything was signed; waiting for the server to catch up. */
  | { kind: "settling" }
  | { kind: "error"; message: string };

export type RequiredPolicyUpdates = {
  apply: () => Promise<void>;
  close: () => void;
  /** Another wallet action is running, so signing has to wait. */
  isBlocked: boolean;
  isOpen: boolean;
  open: () => void;
  /** On-chain policies across every pending update; 0 hides the UI. */
  policyCount: number;
  status: ApplyStatus;
};

// Module scope on purpose: it survives shell remounts and in-app navigation
// but resets on reload, so "Update later" lasts until the next page load.
const promptedAccounts = new Set<string>();

// A read right after the last transaction can miss it and look exactly like a
// rotation that stopped halfway. Reports are ignored only this long, then
// read again and shown as they are, so a real leftover can't stay hidden.
const SETTLE_MS = 2500;

export function useRequiredPolicyUpdates(
  data: EarnPositionData
): RequiredPolicyUpdates {
  const { user } = useAuthSession();
  const account = user?.settingsPda ?? null;
  const { actions, smartAccountData } = data;
  const context = { earn: smartAccountData };
  const latestRef = useRef({ account, context });
  latestRef.current = { account, context };

  const { appEnvironment } = usePublicEnv();
  // Read after mount: the server render cannot see the opt-in.
  const [isEnabled, setIsEnabled] = useState(false);
  useEffect(() => {
    setIsEnabled(
      readSecurityUpdateOptIn(
        appEnvironment,
        window.location,
        window.localStorage
      )
    );
  }, [appEnvironment]);

  const [status, setStatus] = useState<ApplyStatus>({ kind: "idle" });
  const [isRequested, setIsRequested] = useState(false);
  const [replaced, setReplaced] = useState<ReadonlySet<string>>(new Set());

  const pending =
    isEnabled && account && status.kind !== "settling"
      ? resolvePendingPolicyUpdates(context, replaced)
      : [];
  const policyCount = pending.reduce(
    (sum, update) => sum + Math.max(update.policyAddresses.length, 1),
    0
  );
  const isApplying = status.kind === "applying";
  const isBlocked =
    !isApplying &&
    (smartAccountData.isActionPending ||
      actions.isDepositPending ||
      actions.pendingApproval !== null);

  useEffect(() => {
    setStatus({ kind: "idle" });
    setIsRequested(false);
  }, [account]);

  useEffect(() => {
    if (policyCount === 0) {
      setIsRequested(false);
      return;
    }
    if (!account || isBlocked || promptedAccounts.has(account)) {
      return;
    }
    promptedAccounts.add(account);
    setIsRequested(true);
  }, [account, isBlocked, policyCount]);

  const refresh = () =>
    latestRef.current.context.earn
      .refreshMutationPlan({
        accountIndexes: [],
        groups: ["earn", "policies"],
        refreshAuthenticatedWallet: false,
        signerAddresses: [],
      })
      .catch((error: unknown) => {
        console.warn("[policy-updates] refresh failed", error);
      });

  const apply = async () => {
    if (
      !account ||
      isApplying ||
      isBlocked ||
      !actions.ensureCanSignAccountAction()
    ) {
      return;
    }
    setStatus({ kind: "applying" });

    let nextStatus: ApplyStatus = { kind: "settling" };
    for (const update of pending) {
      const result = await update.source.apply(latestRef.current.context);
      if (latestRef.current.account !== account) {
        return;
      }
      if (!result.success) {
        // Declining in the wallet is a choice; stay on the modal quietly.
        nextStatus = result.canceled
          ? { kind: "idle" }
          : {
              kind: "error",
              message:
                result.error || "The security update failed. Please try again.",
            };
        break;
      }
      setReplaced(
        (current) => new Set([...current, ...update.policyAddresses])
      );
    }

    setStatus(nextStatus);
    // Also after a failure: some transactions may have landed before it.
    void refresh();
    if (nextStatus.kind !== "settling") {
      return;
    }
    await new Promise((resolve) => setTimeout(resolve, SETTLE_MS));
    if (latestRef.current.account !== account) {
      return;
    }
    await refresh();
    if (latestRef.current.account === account) {
      setStatus({ kind: "idle" });
    }
  };

  return {
    apply,
    close: () => setIsRequested(false),
    isBlocked,
    // The reconnect prompt takes over the screen; come back once it closes.
    isOpen: isRequested && policyCount > 0 && !actions.isReconnectPromptOpen,
    open: () => {
      setStatus((current) =>
        current.kind === "error" ? { kind: "idle" } : current
      );
      setIsRequested(true);
    },
    policyCount,
    status,
  };
}
