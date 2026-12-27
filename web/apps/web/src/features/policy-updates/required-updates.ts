import type { SmartAccountSidebarData } from "@/hooks/use-smart-account-sidebar-data";

/** Workspace data the sources read and act through. */
export type PolicyUpdateContext = {
  earn: Pick<
    SmartAccountSidebarData,
    | "earnIdleReturn"
    | "earnPolicyRotationRequired"
    | "earnRetiredPolicyAddresses"
    | "executeEarnPolicyRotation"
  >;
};

export type PolicyUpdateResult = {
  success: boolean;
  /** Transactions that confirmed, also when a later one failed. */
  signatures?: string[];
  /** The owner declined in the wallet. */
  canceled?: boolean;
  error?: string;
};

/**
 * One on-chain policy change the owner has to sign before Loyal's automation
 * may rely on it. Every source feeds the same card and modal, so a future
 * policy migration only adds an entry to POLICY_UPDATE_SOURCES.
 */
export type PolicyUpdateSource = {
  id: string;
  /**
   * Policies this update replaces, or null when there is nothing to sign. An
   * empty list is still an update: it is owed, but names no old policy.
   */
  detect: (context: PolicyUpdateContext) => readonly string[] | null;
  /** Must be safe to call again after a run that stopped halfway. */
  apply: (
    context: PolicyUpdateContext,
    options: { returnIdle: boolean }
  ) => Promise<PolicyUpdateResult>;
};

export type PendingPolicyUpdate = {
  policyAddresses: readonly string[];
  source: PolicyUpdateSource;
};

// Earn policies that still name a retired router key (62JLk, BAqg, 9DAZ). The
// server finds them on chain and builds the rotation.
const earnPolicyRotation: PolicyUpdateSource = {
  id: "earn-policy-rotation",
  detect: ({ earn }) =>
    earn.earnPolicyRotationRequired ||
    earn.earnRetiredPolicyAddresses.length > 0
      ? earn.earnRetiredPolicyAddresses
      : null,
  apply: ({ earn }, { returnIdle }) =>
    earn.executeEarnPolicyRotation(returnIdle ? "return" : "keep"),
};

// Applied in order: a later update may assume an earlier one landed.
const POLICY_UPDATE_SOURCES: readonly PolicyUpdateSource[] = [
  earnPolicyRotation,
];

/**
 * @param replaced policies already replaced in this session. A report that
 * names only these is a lagging read. A report that names none is never
 * filtered: it is a rotation that stopped halfway.
 */
export function resolvePendingPolicyUpdates(
  context: PolicyUpdateContext,
  replaced: ReadonlySet<string>
): PendingPolicyUpdate[] {
  return POLICY_UPDATE_SOURCES.flatMap((source) => {
    const reported = source.detect(context);
    if (!reported) {
      return [];
    }
    const policyAddresses = reported.filter(
      (address) => !replaced.has(address)
    );
    if (reported.length > 0 && policyAddresses.length === 0) {
      return [];
    }
    return [{ policyAddresses, source }];
  });
}
