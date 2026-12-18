"use client";

import { useConnection, useWallet } from "@solana/wallet-adapter-react";
import { Transaction, VersionedTransaction } from "@solana/web3.js";
import { ArrowLeftRight, Eye, ShieldCheck, X } from "lucide-react";
import { useEffect, useState } from "react";

import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { MobileTabBar } from "@/components/wallet-workspace/facelift/mobile-tab-bar";
import {
  MiddlePaneSlide,
  PaneReveal,
} from "@/components/wallet-workspace/facelift/pane-transitions";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import type { WorkspacePage } from "@/components/wallet-workspace/facelift/shell";
import { useSignInModal } from "@/contexts/sign-in-modal-context";
import { useAuthCapability } from "@/lib/auth/capability";

import {
  confirmAgentPoliciesActivated,
  confirmAgentPoliciesRevoked,
  createAgentApiKey,
  createAgentTrustedDestination,
  deleteAgentTrustedDestination,
  fetchAgentGrants,
  fetchAgentPolicies,
  fetchAgentSpendingLimits,
  fetchPendingAgentIntents,
  inspectAgentIntent,
  prepareAgentPoliciesRevoke,
  prepareInternalMovesPolicySetup,
  prepareOpenCapPolicySetup,
  revokeAgentGrant,
  setAgentGrantPaused,
  setAllAgentGrantsPaused,
  updateAgentGrantGuardrails,
  type AgentSpendingLimitsSummary,
  type AgentSquadsPolicy,
  type LiveApprovalIntent,
} from "../data/agent-api";
import {
  fetchAgentBetaStatus,
  joinAgentBetaWaitlist,
  redeemAgentBetaCode,
} from "../data/beta-api";
import type {
  AgentActivityEvent,
  AgentBetaStatus,
  AssistantId,
  BetaRedeemResult,
  ConnectedAgentGrant,
  TrustedDestination,
} from "../types";
import { AgentApprovalSheet } from "./approval-screen-view";
import { AgentBetaInviteGate } from "./beta-invite-gate";
import { ConnectAiView } from "./connect-ai-view";
import { AgentDetailSheet, ConnectedAgentsHub } from "./connected-agents-hub";
import { SpendingLimitsView } from "./spending-limits-view";

const ASSET_BASE = "/wallet-workspace/facelift";
type MiddleSubView = "hub" | "connect" | "limits";

const SAFETY_STEPS = [
  {
    Icon: Eye,
    title: "Watch & advise",
    body: "Assistants read your Cash, Earn, and Earn MAX balances, live APYs, and bridge status without touching funds.",
  },
  {
    Icon: ArrowLeftRight,
    title: "Move inside Loyal",
    body: "Optional Squads smart account rules let your AI rebalance Cash ↔ Earn ↔ Earn MAX while keeping every dollar inside your account.",
  },
  {
    Icon: ShieldCheck,
    title: "Simulate & sign externally",
    body: "Bridges, Jupiter swaps, and custom Solana calls run on Loyal's RPC first and wait for your wallet signature — unless covered by a cap you set.",
  },
] as const;

function AgentExplainerCard() {
  return (
    <div className="flex max-h-full w-full flex-col overflow-hidden rounded-3xl bg-card">
      <div className="min-h-0 flex-1 overflow-y-auto pb-4">
        <div className="flex flex-col items-center">
          <div className="flex w-full flex-col items-center gap-3 px-6 pt-8 pb-3 text-center">
            {/* eslint-disable-next-line @next/next/no-img-element */}
            <img
              alt=""
              aria-hidden="true"
              className="size-16 rounded-2xl"
              src={`${ASSET_BASE}/sidebar/agents.svg`}
            />
            <h2 className="font-bold text-[28px] text-foreground uppercase leading-8 tracking-[-0.28px]">
              Your AI, your rules
            </h2>
            <p className="text-balance text-[15px] text-muted-foreground leading-5">
              Plug ChatGPT, Claude, Grok, or Dot into Loyal without ever handing
              over custody.
            </p>
          </div>

          <ol className="flex w-full flex-col p-2">
            {SAFETY_STEPS.map(({ Icon, title, body }) => (
              <li
                className="flex w-full items-start rounded-2xl px-4"
                key={title}
              >
                <span className="flex shrink-0 items-start py-[11px] pr-3">
                  <Icon className="text-positive" size={20} />
                </span>
                <div className="flex min-w-0 flex-1 flex-col gap-0.5 py-[11px]">
                  <p className="font-medium text-[16px] text-foreground leading-5">
                    {title}
                  </p>
                  <p className="text-balance text-[13px] text-muted-foreground leading-4">
                    {body}
                  </p>
                </div>
              </li>
            ))}
          </ol>
        </div>
      </div>
    </div>
  );
}

export function AgentAccessWorkspace({
  isSettingsOpen = false,
  onBack,
  onOpenSettings,
  onSelectPage,
  showActivityBadge = false,
  showReferrals = false,
  showSettingsBadge = false,
}: {
  isSettingsOpen?: boolean;
  onBack?: () => void;
  onOpenSettings?: () => void;
  onSelectPage?: (page: WorkspacePage) => void;
  showActivityBadge?: boolean;
  showReferrals?: boolean;
  showSettingsBadge?: boolean;
}) {
  const { connection } = useConnection();
  const { publicKey, sendTransaction } = useWallet();
  const { isHydrated, isSignedIn } = useAuthCapability();
  const { open: openSignIn } = useSignInModal();

  const [loadingStatus, setLoadingStatus] = useState(true);
  const [betaStatus, setBetaStatus] = useState<AgentBetaStatus>({
    admitted: false,
    gateMode: "invite_only",
    waitlisted: false,
    hasEmail: false,
    preferredAssistant: null,
  });

  const [subView, setSubView] = useState<MiddleSubView>("hub");
  const [liveIntents, setLiveIntents] = useState<LiveApprovalIntent[]>([]);
  const [livePolicies, setLivePolicies] = useState<AgentSquadsPolicy[]>([]);
  const [activeLiveIntent, setActiveLiveIntent] =
    useState<LiveApprovalIntent | null>(null);
  const [selectedGrantId, setSelectedGrantId] = useState<string | null>(null);
  const [infoSheetOpen, setInfoSheetOpen] = useState(false);

  const [grants, setGrants] = useState<ConnectedAgentGrant[]>([]);
  const [activity, setActivity] = useState<AgentActivityEvent[]>([]);
  const [allPaused, setAllPaused] = useState(false);
  const [destinations, setDestinations] = useState<TrustedDestination[]>([]);
  const [openCapEnabled, setOpenCapEnabled] = useState(false);
  const [openPerTxUsd, setOpenPerTxUsd] = useState(50);
  const [openDailyUsd, setOpenDailyUsd] = useState(100);
  const [openUsed24hUsd, setOpenUsed24hUsd] = useState(0);

  const applySpendingSummary = (summary: AgentSpendingLimitsSummary) => {
    setOpenCapEnabled(summary.openCapEnabled);
    if (summary.openPerTxCapUsd > 0) setOpenPerTxUsd(summary.openPerTxCapUsd);
    if (summary.openDailyCapUsd > 0) setOpenDailyUsd(summary.openDailyCapUsd);
    setOpenUsed24hUsd(summary.openUsed24hUsd ?? 0);
    setDestinations(
      summary.trustedDestinations.map((d) => ({
        id: d.id,
        label: d.label,
        address: d.address,
        network: "Solana" as const,
        perTxCapUsd: d.perTxCapUsd,
        dailyCapUsd: d.dailyCapUsd,
      }))
    );
  };

  const signAndSendBase64Tx = async (
    unsignedTxBase64: string
  ): Promise<string> => {
    if (!publicKey || !sendTransaction) {
      throw new Error(
        "Connect your Loyal root wallet to sign this Smart Account policy."
      );
    }
    const bin = window.atob(unsignedTxBase64);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i += 1) bytes[i] = bin.charCodeAt(i);
    let tx: Transaction | VersionedTransaction;
    try {
      tx = Transaction.from(bytes);
    } catch {
      tx = VersionedTransaction.deserialize(bytes);
    }
    return sendTransaction(tx, connection);
  };

  useEscapeOverlay(infoSheetOpen, () => setInfoSheetOpen(false));

  useEffect(() => {
    if (!isHydrated) {
      setLoadingStatus(true);
      return;
    }
    if (!isSignedIn) {
      setBetaStatus({
        admitted: false,
        gateMode: "invite_only",
        waitlisted: false,
        hasEmail: false,
        preferredAssistant: null,
      });
      setGrants([]);
      setActivity([]);
      setLiveIntents([]);
      setLivePolicies([]);
      setDestinations([]);
      setActiveLiveIntent(null);
      setLoadingStatus(false);
      return;
    }

    let cancelled = false;
    setLoadingStatus(true);
    void fetchAgentBetaStatus().then((status) => {
      if (cancelled) return;
      if (status) {
        setBetaStatus(status);
        if (status.admitted || status.gateMode === "open") {
          void fetchAgentGrants().then((snapshot) => {
            if (cancelled || !snapshot) return;
            setGrants(snapshot.grants);
            setActivity(snapshot.activity);
            setAllPaused(snapshot.allPaused);
          });
          void fetchPendingAgentIntents().then((intents) => {
            if (cancelled || !intents) return;
            setLiveIntents(intents);
          });
          void fetchAgentPolicies().then((pols) => {
            if (cancelled || !pols) return;
            setLivePolicies(pols);
          });
          void fetchAgentSpendingLimits().then((summary) => {
            if (cancelled || !summary) return;
            applySpendingSummary(summary);
          });
        }
      } else {
        setBetaStatus({
          admitted: false,
          gateMode: "invite_only",
          waitlisted: false,
          hasEmail: false,
          preferredAssistant: null,
        });
      }
      setLoadingStatus(false);
    });
    return () => {
      cancelled = true;
    };
  }, [isHydrated, isSignedIn]);

  const refreshLiveGrants = async () => {
    const [snapshot, intents, pols, summary] = await Promise.all([
      fetchAgentGrants(),
      fetchPendingAgentIntents(),
      fetchAgentPolicies(),
      fetchAgentSpendingLimits(),
    ]);
    if (snapshot) {
      setGrants(snapshot.grants);
      setActivity(snapshot.activity);
      setAllPaused(snapshot.allPaused);
    }
    if (intents) {
      setLiveIntents(intents);
    }
    if (pols) {
      setLivePolicies(pols);
    }
    if (summary) {
      applySpendingSummary(summary);
    }
  };

  const handleSaveGuardrails = async (next: {
    maxEntryFeeBps: number;
    reversalCooldownSec: number;
    dailyInternalCapUsd: number;
  }): Promise<string | null> => {
    if (grants.length === 0) {
      return "Connect an AI assistant first to save Earn MAX guardrails.";
    }
    const results = await Promise.all(
      grants.map((g) => updateAgentGrantGuardrails(g.id, next))
    );
    const failed = results.find((r) => !r.ok);
    if (failed && !failed.ok) {
      return failed.error;
    }
    await refreshLiveGrants();
    return null;
  };

  const handleActivateInternalMovesPolicy = async (): Promise<
    string | null
  > => {
    const prep = await prepareInternalMovesPolicySetup();
    if (!prep.ok) return prep.error;
    if (prep.data.unsignedTxBase64) {
      try {
        const sig = await signAndSendBase64Tx(prep.data.unsignedTxBase64);
        const pdas = prep.data.policies.map((p) => p.policyPda);
        if (pdas.length > 0) {
          const confirmed = await confirmAgentPoliciesActivated(pdas, sig);
          if (!confirmed.ok) return confirmed.error;
        }
      } catch (err) {
        return err instanceof Error
          ? err.message
          : "Wallet signature cancelled";
      }
    }
    await refreshLiveGrants();
    return null;
  };

  const handleRevokeOnChainPolicies = async () => {
    const activePdas = livePolicies
      .filter((p) => p.status === "active")
      .map((p) => p.policyPda);
    if (activePdas.length === 0 || !publicKey || !sendTransaction) return;
    const prep = await prepareAgentPoliciesRevoke(activePdas);
    if (!prep.ok || !prep.unsignedTxBase64) return;
    const sig = await signAndSendBase64Tx(prep.unsignedTxBase64);
    await confirmAgentPoliciesRevoked(activePdas, sig);
    void refreshLiveGrants();
  };

  const handleOpenApproval = (id: string) => {
    const existing = liveIntents.find((item) => item.id === id) ?? null;
    setActiveLiveIntent(existing);
    void inspectAgentIntent(id).then((fresh) => {
      if (fresh) setActiveLiveIntent(fresh);
    });
  };

  const handleRedeem = async (code: string): Promise<BetaRedeemResult> => {
    const result = await redeemAgentBetaCode(code);
    if (result === "admitted") {
      setBetaStatus((prev) => ({ ...prev, admitted: true }));
      setSubView("connect");
      void refreshLiveGrants();
    }
    return result;
  };

  const handleJoinWaitlist = async (
    assistant: AssistantId,
    email?: string
  ) => {
    const result = await joinAgentBetaWaitlist(assistant, email);
    if (result.ok) {
      setBetaStatus((prev) => ({
        ...prev,
        waitlisted: true,
        hasEmail: result.hasEmail,
        preferredAssistant: assistant,
      }));
    }
    return result;
  };

  const handleCreateLiveKey = async (input: {
    name: string;
    assistant: AssistantId;
    scopes: string[];
  }): Promise<
    { ok: true; plainKey: string } | { ok: false; error: string }
  > => {
    const res = await createAgentApiKey(input);
    if (!res.ok) return res;
    void refreshLiveGrants();
    return { ok: true, plainKey: res.plainKey };
  };

  const handleTogglePauseGrant = (id: string) => {
    const existing = grants.find((item) => item.id === id);
    const shouldPause = existing ? existing.status !== "paused" : true;
    setGrants((prev) =>
      prev.map((item) =>
        item.id === id
          ? {
              ...item,
              status: shouldPause ? "paused" : "active",
            }
          : item
      )
    );
    void setAgentGrantPaused(id, shouldPause).then(() => {
      void refreshLiveGrants();
    });
  };

  const handleDisconnectGrant = (id: string) => {
    setGrants((prev) => prev.filter((item) => item.id !== id));
    void revokeAgentGrant(id).then(() => {
      void refreshLiveGrants();
    });
  };

  const handleTogglePauseAll = () => {
    const nextPaused = !allPaused;
    setAllPaused(nextPaused);
    void setAllAgentGrantsPaused(nextPaused).then(() => {
      void refreshLiveGrants();
    });
  };

  const handleAddDestination = async (
    dest: Omit<TrustedDestination, "id">
  ): Promise<string | null> => {
    const created = await createAgentTrustedDestination({
      label: dest.label,
      address: dest.address,
      network: dest.network.toLowerCase(),
      perTxCapUsd: dest.perTxCapUsd,
      dailyCapUsd: dest.dailyCapUsd,
    });
    if (!created.ok) return created.error;
    if (created.policyTx.unsignedTxBase64) {
      try {
        const sig = await signAndSendBase64Tx(
          created.policyTx.unsignedTxBase64
        );
        const pdas = created.policyTx.policies.map((p) => p.policyPda);
        if (pdas.length > 0) {
          const confirmed = await confirmAgentPoliciesActivated(pdas, sig);
          if (!confirmed.ok) return confirmed.error;
        }
      } catch (err) {
        return err instanceof Error
          ? err.message
          : "Wallet signature cancelled";
      }
    }
    await refreshLiveGrants();
    return null;
  };

  const handleRemoveDestination = async (id: string) => {
    setDestinations((prev) => prev.filter((item) => item.id !== id));
    const res = await deleteAgentTrustedDestination(id);
    if (res.ok && res.policyTx.unsignedTxBase64 && publicKey) {
      try {
        const sig = await signAndSendBase64Tx(res.policyTx.unsignedTxBase64);
        const pdas = res.policyTx.policies.map((p) => p.policyPda);
        const revoked = res.policyTx.revokedPolicyPdas ?? [];
        if (pdas.length > 0) {
          await confirmAgentPoliciesActivated(pdas, sig);
        } else if (revoked.length > 0) {
          await confirmAgentPoliciesRevoked(revoked, sig);
        }
      } catch {
        // Ignore if user cancels optional on-chain policy sync
      }
    }
    await refreshLiveGrants();
  };

  const handleSaveOpenCap = async (next: {
    enabled: boolean;
    perTxUsd: number;
    dailyUsd: number;
  }): Promise<string | null> => {
    const prep = await prepareOpenCapPolicySetup({
      enabled: next.enabled,
      perTxCapUsd: next.perTxUsd,
      dailyCapUsd: next.dailyUsd,
    });
    if (!prep.ok) return prep.error;
    if (prep.data.unsignedTxBase64) {
      try {
        const sig = await signAndSendBase64Tx(prep.data.unsignedTxBase64);
        const pdas = prep.data.policies.map((p) => p.policyPda);
        const revoked = prep.data.revokedPolicyPdas ?? [];
        if (pdas.length > 0) {
          const confirmed = await confirmAgentPoliciesActivated(pdas, sig);
          if (!confirmed.ok) return confirmed.error;
        } else if (revoked.length > 0) {
          const confirmed = await confirmAgentPoliciesRevoked(revoked, sig);
          if (!confirmed.ok) return confirmed.error;
        }
      } catch (err) {
        return err instanceof Error
          ? err.message
          : "Wallet signature cancelled";
      }
    }
    setOpenCapEnabled(next.enabled);
    setOpenPerTxUsd(next.perTxUsd);
    setOpenDailyUsd(next.dailyUsd);
    await refreshLiveGrants();
    return null;
  };

  const isUnlocked =
    isSignedIn && (betaStatus.admitted || betaStatus.gateMode === "open");
  const selectedGrant =
    grants.find((item) => item.id === selectedGrantId) ?? null;
  const hasInternalScopeGrant = grants.some((g) =>
    g.scopes.includes("internal")
  );
  const hasActiveInternalTransferPolicy = livePolicies.some(
    (p) => p.status === "active" && p.policyKind === "internal_transfer"
  );
  const hasActiveEarnMaxPolicy = livePolicies.some(
    (p) => p.status === "active" && p.policyKind === "earn_max_voltr"
  );
  const internalMovesPolicyActive =
    hasActiveInternalTransferPolicy && hasActiveEarnMaxPolicy;
  const needsInternalMovesPolicySetup =
    hasInternalScopeGrant && !internalMovesPolicyActive;
  const savedGuardrails = grants[0]?.guardrails ?? {
    maxEntryFeeBps: 25,
    reversalCooldownSec: 24 * 3600,
    dailyInternalCapUsd: 10000,
  };

  return (
    <>
      <div className="flex h-full min-h-0 min-w-0 flex-1 gap-2 p-2 max-[795px]:gap-0 max-[795px]:p-0">
        {loadingStatus ? (
          <section className="flex h-full min-w-0 flex-1 items-center justify-center rounded-3xl bg-card max-[795px]:rounded-none">
            <p className="text-[15px] text-muted-foreground">
              Checking beta access…
            </p>
          </section>
        ) : !isUnlocked ? (
          <PaneReveal>
            <AgentBetaInviteGate
              hasEmail={betaStatus.hasEmail}
              initialAssistant={betaStatus.preferredAssistant ?? "chatgpt"}
              onBack={onBack}
              onJoinWaitlist={handleJoinWaitlist}
              onOpenInfo={() => setInfoSheetOpen(true)}
              onRedeem={handleRedeem}
              onSignIn={openSignIn}
              requiresSignIn={isHydrated && !isSignedIn}
              waitlisted={betaStatus.waitlisted}
            />
          </PaneReveal>
        ) : (
          <MiddlePaneSlide
            actionPane={
              subView === "connect" ? (
                <ConnectAiView
                  onBack={() => setSubView("hub")}
                  onCreateKey={handleCreateLiveKey}
                />
              ) : subView === "limits" ? (
                <SpendingLimitsView
                  destinations={destinations}
                  guardrails={savedGuardrails}
                  internalPolicyActive={internalMovesPolicyActive}
                  onActivateInternalPolicy={handleActivateInternalMovesPolicy}
                  onAddDestination={handleAddDestination}
                  onBack={() => setSubView("hub")}
                  onRemoveDestination={handleRemoveDestination}
                  onSaveGuardrails={handleSaveGuardrails}
                  onSaveOpenCap={handleSaveOpenCap}
                  openCapEnabled={openCapEnabled}
                  openDailyUsd={openDailyUsd}
                  openPerTxUsd={openPerTxUsd}
                  openUsed24hUsd={openUsed24hUsd}
                />
              ) : null
            }
          >
            <PaneReveal>
              <ConnectedAgentsHub
                activity={activity}
                allPaused={allPaused}
                grants={grants}
                needsInternalPolicySetup={needsInternalMovesPolicySetup}
                onActivateInternalPolicy={handleActivateInternalMovesPolicy}
                onBack={onBack}
                onOpenConnect={() => setSubView("connect")}
                onOpenInfo={() => setInfoSheetOpen(true)}
                onOpenLimits={() => setSubView("limits")}
                onSelectApproval={handleOpenApproval}
                onSelectGrant={(grant) => setSelectedGrantId(grant.id)}
                onTogglePauseAll={handleTogglePauseAll}
                pendingApprovals={liveIntents.map((item) => item.scenario)}
              />
            </PaneReveal>
          </MiddlePaneSlide>
        )}

        {/* Native 400px Loyal Right Rail — exact InvitePage / EarnChartPane geometry */}
        <aside className="hidden h-full w-[400px] shrink-0 flex-col gap-2 min-[1204px]:flex">
          <AgentExplainerCard />
        </aside>
      </div>

      {/* Mobile bottom tab bar matching InvitePage / ActivityPage */}
      {onSelectPage && onOpenSettings ? (
        <MobileTabBar
          activeTab="wallet"
          isSettingsOpen={isSettingsOpen}
          onOpenSettings={onOpenSettings}
          onSelect={onSelectPage}
          showActivityBadge={showActivityBadge}
          showReferrals={showReferrals}
          showSettingsBadge={showSettingsBadge}
        />
      ) : null}

      {/* Native 400px Right-Hand Overlays (bottom sheets on mobile) */}
      <AgentApprovalSheet
        liveIntent={activeLiveIntent}
        onApproved={() => {
          void refreshLiveGrants();
        }}
        onClose={() => {
          setActiveLiveIntent(null);
        }}
        onRejected={() => {
          void refreshLiveGrants();
        }}
      />

      <AgentDetailSheet
        allPaused={allPaused}
        grant={selectedGrant}
        hasOnChainPolicies={livePolicies.some((p) => p.status === "active")}
        onClose={() => setSelectedGrantId(null)}
        onDisconnect={handleDisconnectGrant}
        onRevokeOnChain={handleRevokeOnChainPolicies}
        onTogglePause={handleTogglePauseGrant}
      />

      {/* Narrow-viewport Info Drawer (matching InvitePage) */}
      <SheetReveal
        isOpen={infoSheetOpen}
        label="About AI Agents"
        onClose={() => setInfoSheetOpen(false)}
        scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:p-0 min-[1204px]:hidden"
        sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:h-auto max-[795px]:max-h-[90dvh] max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
      >
        <div className="relative flex min-h-0 flex-1 flex-col">
          <button
            aria-label="Close"
            className="t-hover absolute top-2 right-2 z-10 flex size-11 shrink-0 items-center justify-center rounded-full hover:bg-accent"
            onClick={() => setInfoSheetOpen(false)}
            type="button"
          >
            <X className="text-muted-foreground" size={24} />
          </button>
          <div className="min-h-0 flex-1 overflow-y-auto pt-2">
            <AgentExplainerCard />
          </div>
        </div>
      </SheetReveal>
    </>
  );
}
