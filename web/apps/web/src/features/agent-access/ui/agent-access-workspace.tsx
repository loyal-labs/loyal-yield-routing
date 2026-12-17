"use client";

import { useConnection, useWallet } from "@solana/wallet-adapter-react";
import { Transaction, VersionedTransaction } from "@solana/web3.js";
import {
  ArrowLeftRight,
  ChevronRight,
  Eye,
  Lock,
  ShieldCheck,
  X,
} from "lucide-react";
import { useSearchParams } from "next/navigation";
import { useEffect, useState } from "react";

import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { MobileTabBar } from "@/components/wallet-workspace/facelift/mobile-tab-bar";
import {
  MiddlePaneSlide,
  PaneReveal,
} from "@/components/wallet-workspace/facelift/pane-transitions";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import type { WorkspacePage } from "@/components/wallet-workspace/facelift/shell";
import { SlidingTabs } from "@/components/wallet-workspace/facelift/sliding-tabs";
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
  APPROVAL_SCENARIOS,
  INITIAL_AGENT_ACTIVITY,
  INITIAL_CONNECTED_GRANTS,
  INITIAL_TRUSTED_DESTINATIONS,
  PREVIEW_INVITE_CODE,
} from "../data/assistants";
import {
  fetchAgentBetaStatus,
  joinAgentBetaWaitlist,
  redeemAgentBetaCode,
} from "../data/beta-api";
import type {
  AgentActivityEvent,
  AgentBetaStatus,
  ApprovalScenario,
  AssistantId,
  BetaRedeemResult,
  ConnectedAgentGrant,
  TrustedDestination,
} from "../types";
import { AgentApprovalSheet } from "./approval-screen-view";
import { AgentBetaInviteGate } from "./beta-invite-gate";
import { ConnectAiView } from "./connect-ai-view";
import { AgentDetailSheet, ConnectedAgentsHub } from "./connected-agents-hub";
import { AgentConsentSheet } from "./consent-pairing-view";
import { SpendingLimitsView } from "./spending-limits-view";

const ASSET_BASE = "/wallet-workspace/facelift";
const RIGHT_TABS = ["How it works", "Preview flows"] as const;
type RightTab = (typeof RIGHT_TABS)[number];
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

function AgentExplainerCard({
  isPreview,
  isUnlocked,
  onToggleGate,
  onOpenConnect,
  onOpenLimits,
  onOpenConsent,
  onOpenApproval,
}: {
  isPreview: boolean;
  isUnlocked: boolean;
  onToggleGate: () => void;
  onOpenConnect: () => void;
  onOpenLimits: () => void;
  onOpenConsent: (mode: "oauth" | "pairing", assistant: AssistantId) => void;
  onOpenApproval: (scenarioId: string) => void;
}) {
  const [tab, setTab] = useState<RightTab>("How it works");

  return (
    <div className="flex max-h-full w-full flex-col overflow-hidden rounded-3xl bg-card">
      {isPreview ? (
        <header className="flex w-full shrink-0 items-center p-2">
          <SlidingTabs activeTab={tab} onSelect={setTab} tabs={RIGHT_TABS} />
        </header>
      ) : null}

      <div className="min-h-0 flex-1 overflow-y-auto pb-4">
        {tab === "How it works" || !isPreview ? (
          <div className="flex flex-col items-center">
            <div
              className={`flex w-full flex-col items-center gap-3 px-6 pb-3 text-center ${
                isPreview ? "pt-5" : "pt-8"
              }`}
            >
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
                Plug ChatGPT, Claude, Grok, or Dot into Loyal without ever
                handing over custody.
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
        ) : (
          <div className="flex flex-col px-2 pt-1">
            <p className="px-4 pb-2 text-[13px] text-muted-foreground leading-4">
              Jump directly to any screen or sheet for design review.
            </p>
            {[
              {
                title: isUnlocked
                  ? "Show Private Beta Gate"
                  : "Unlock workspace (LOYAL1)",
                subtitle: "6-character invite code & waitlist",
                onClick: onToggleGate,
                icon: Lock,
              },
              {
                title: "Connect AI prompt flow",
                subtitle: "ChatGPT, Claude, Grok, Dot, Other AI",
                onClick: onOpenConnect,
                icon: ArrowLeftRight,
              },
              {
                title: "Spending limits & trusted addresses",
                subtitle: "Open daily cap, allowlist & guardrails",
                onClick: onOpenLimits,
                icon: ShieldCheck,
              },
              {
                title: "OAuth 2.1 consent sheet",
                subtitle: "Read-only or move inside Loyal step-up",
                onClick: () => onOpenConsent("oauth", "chatgpt"),
                icon: ShieldCheck,
              },
              {
                title: "Device pairing sheet",
                subtitle: "OpenClaw / autonomous agent code check",
                onClick: () => onOpenConsent("pairing", "other"),
                icon: ShieldCheck,
              },
              {
                title: "Approval: Tron bridge ($300)",
                subtitle: "New address warning + RPC balance diff",
                onClick: () => onOpenApproval("approve-tron-bridge"),
                icon: ArrowLeftRight,
              },
              {
                title: "Approval: Buy NVDAx (Jupiter)",
                subtitle: "Verified stock token + drift simulation",
                onClick: () => onOpenApproval("approve-jupiter-nvda"),
                icon: ArrowLeftRight,
              },
              {
                title: "Approval: Custom Web3 tx",
                subtitle: "Unverified Solana program warning",
                onClick: () => onOpenApproval("approve-custom-web3"),
                icon: ShieldCheck,
              },
            ].map((row) => (
              <button
                className="t-hover flex min-h-[56px] w-full items-center rounded-2xl px-4 text-left hover:bg-accent"
                key={row.title}
                onClick={row.onClick}
                type="button"
              >
                <span className="min-w-0 flex-1 py-2">
                  <span className="block font-medium text-[15px] text-foreground leading-5 tracking-[-0.15px]">
                    {row.title}
                  </span>
                  <span className="mt-0.5 block text-[12.5px] text-muted-foreground leading-4">
                    {row.subtitle}
                  </span>
                </span>
                <ChevronRight
                  className="ml-2 shrink-0 text-tertiary"
                  size={18}
                />
              </button>
            ))}
          </div>
        )}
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
  const searchParams = useSearchParams();
  const { connection } = useConnection();
  const { publicKey, sendTransaction } = useWallet();
  const { isHydrated, isSignedIn } = useAuthCapability();
  const { open: openSignIn } = useSignInModal();
  const requestedView = searchParams.get("view");
  const requestedScenario = searchParams.get("scenario");
  const forcePreview = searchParams.get("preview") === "1";
  const isProdHost =
    typeof window !== "undefined" &&
    window.location.hostname === "app.askloyal.com";
  const isPreview = forcePreview && !isProdHost;

  const initialUnlocked =
    isPreview && requestedView !== null && requestedView !== "gate";

  const [loadingStatus, setLoadingStatus] = useState(!isPreview);
  const [betaStatus, setBetaStatus] = useState<AgentBetaStatus>({
    admitted: initialUnlocked,
    gateMode: "invite_only",
    waitlisted: false,
    preferredAssistant: null,
  });

  const [subView, setSubView] = useState<MiddleSubView>(
    isPreview && requestedView === "connect"
      ? "connect"
      : isPreview && requestedView === "limits"
      ? "limits"
      : "hub"
  );

  // Native 400px Loyal SheetReveal overlays
  const [approvalScenarioId, setApprovalScenarioId] = useState<string | null>(
    isPreview && requestedView === "approve"
      ? requestedScenario ?? APPROVAL_SCENARIOS[0].id
      : null
  );
  const [liveIntents, setLiveIntents] = useState<LiveApprovalIntent[]>([]);
  const [livePolicies, setLivePolicies] = useState<AgentSquadsPolicy[]>([]);
  const [activeLiveIntent, setActiveLiveIntent] =
    useState<LiveApprovalIntent | null>(null);
  const [consentSheet, setConsentSheet] = useState<{
    open: boolean;
    mode: "oauth" | "pairing";
    assistant: AssistantId;
  }>({
    open: isPreview && requestedView === "consent",
    mode: searchParams.get("mode") === "pairing" ? "pairing" : "oauth",
    assistant: "chatgpt",
  });
  const [selectedGrantId, setSelectedGrantId] = useState<string | null>(null);
  const [infoSheetOpen, setInfoSheetOpen] = useState(false);

  // Workspace data
  const [grants, setGrants] = useState<ConnectedAgentGrant[]>(
    isPreview ? INITIAL_CONNECTED_GRANTS : []
  );
  const [activity, setActivity] = useState<AgentActivityEvent[]>(
    isPreview ? INITIAL_AGENT_ACTIVITY : []
  );
  const [allPaused, setAllPaused] = useState(false);
  const [destinations, setDestinations] = useState<TrustedDestination[]>(
    isPreview ? INITIAL_TRUSTED_DESTINATIONS : []
  );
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

  const signAndSendBase64Tx = async (unsignedTxBase64: string): Promise<string> => {
    if (!publicKey || !sendTransaction) {
      throw new Error("Connect your Loyal root wallet to sign this Smart Account policy.");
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
    if (isPreview) {
      setLoadingStatus(false);
      return;
    }
    if (!isHydrated) {
      setLoadingStatus(true);
      return;
    }
    if (!isSignedIn) {
      setBetaStatus({
        admitted: false,
        gateMode: "invite_only",
        waitlisted: false,
        preferredAssistant: null,
      });
      setGrants([]);
      setActivity([]);
      setLiveIntents([]);
      setLivePolicies([]);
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
          preferredAssistant: null,
        });
      }
      setLoadingStatus(false);
    });
    return () => {
      cancelled = true;
    };
  }, [isPreview, isHydrated, isSignedIn]);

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
  }) => {
    if (isPreview) return;
    await Promise.all(
      grants.map((g) => updateAgentGrantGuardrails(g.id, next))
    );
    void refreshLiveGrants();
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
    setApprovalScenarioId(id);
    if (!isPreview) {
      const existing = liveIntents.find((item) => item.id === id) ?? null;
      setActiveLiveIntent(existing);
      void inspectAgentIntent(id).then((fresh) => {
        if (fresh) setActiveLiveIntent(fresh);
      });
    } else {
      setActiveLiveIntent(null);
    }
  };

  const handleRedeem = async (code: string): Promise<BetaRedeemResult> => {
    if (isPreview) {
      await new Promise((resolve) => window.setTimeout(resolve, 300));
      if (code.toUpperCase() === PREVIEW_INVITE_CODE) {
        setBetaStatus((prev) => ({ ...prev, admitted: true }));
        setSubView("connect");
        return "admitted";
      }
      return "invalid";
    }
    const result = await redeemAgentBetaCode(code);
    if (result === "admitted") {
      setBetaStatus((prev) => ({ ...prev, admitted: true }));
      setSubView("connect");
      void refreshLiveGrants();
    }
    return result;
  };

  const handleJoinWaitlist = async (
    assistant: AssistantId
  ): Promise<boolean> => {
    if (isPreview) {
      await new Promise((resolve) => window.setTimeout(resolve, 250));
      setBetaStatus((prev) => ({
        ...prev,
        waitlisted: true,
        preferredAssistant: assistant,
      }));
      return true;
    }
    const ok = await joinAgentBetaWaitlist(assistant);
    if (ok) {
      setBetaStatus((prev) => ({
        ...prev,
        waitlisted: true,
        preferredAssistant: assistant,
      }));
    }
    return ok;
  };

  const handleKeyCreated = (name: string) => {
    const newGrant: ConnectedAgentGrant = {
      id: `grant-${Date.now()}`,
      assistant: "dot",
      name,
      authKind: "api_key",
      status: "active",
      scopes: ["read", "approve"],
      dailySpentUsd: 0,
      dailyCapUsd: openCapEnabled ? openDailyUsd : null,
      expiresInDays: 30,
      lastActiveLabel: "Just now",
    };
    setGrants((prev) => [newGrant, ...prev]);
    setActivity((prev) => [
      {
        id: `act-${Date.now()}`,
        agentName: name,
        assistant: "dot",
        kind: "internal",
        title: "Scoped Agent API key created",
        detail: "30d max · 14d idle · SHA-256 stored",
        amountLabel: "Active",
        status: "completed",
        timeLabel: "Just now",
      },
      ...prev,
    ]);
  };

  const handleCreateLiveKey = async (input: {
    name: string;
    assistant: AssistantId;
    scopes: string[];
  }): Promise<{ ok: true; plainKey: string } | { ok: false; error: string }> => {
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
    if (!isPreview) {
      void setAgentGrantPaused(id, shouldPause).then(() => {
        void refreshLiveGrants();
      });
    }
  };

  const handleDisconnectGrant = (id: string) => {
    setGrants((prev) => prev.filter((item) => item.id !== id));
    if (!isPreview) {
      void revokeAgentGrant(id).then(() => {
        void refreshLiveGrants();
      });
    }
  };

  const handleTogglePauseAll = () => {
    const nextPaused = !allPaused;
    setAllPaused(nextPaused);
    if (!isPreview) {
      void setAllAgentGrantsPaused(nextPaused).then(() => {
        void refreshLiveGrants();
      });
    }
  };

  const handleAddDestination = async (
    dest: Omit<TrustedDestination, "id">
  ): Promise<string | null> => {
    if (isPreview) {
      setDestinations((prev) => [
        { ...dest, id: `dest-${Date.now()}` },
        ...prev,
      ]);
      return null;
    }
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
        const sig = await signAndSendBase64Tx(created.policyTx.unsignedTxBase64);
        const pdas = created.policyTx.policies.map((p) => p.policyPda);
        if (pdas.length > 0) {
          await confirmAgentPoliciesActivated(pdas, sig);
        }
      } catch (err) {
        return err instanceof Error ? err.message : "Wallet signature cancelled";
      }
    }
    void refreshLiveGrants();
    return null;
  };

  const handleRemoveDestination = async (id: string) => {
    setDestinations((prev) => prev.filter((item) => item.id !== id));
    if (isPreview) return;
    const res = await deleteAgentTrustedDestination(id);
    if (res.ok && res.policyTx.unsignedTxBase64 && publicKey) {
      try {
        const sig = await signAndSendBase64Tx(res.policyTx.unsignedTxBase64);
        const pdas = res.policyTx.policies.map((p) => p.policyPda);
        if (pdas.length > 0) {
          await confirmAgentPoliciesActivated(pdas, sig);
        }
      } catch {
        // Ignore if user cancels optional on-chain policy sync
      }
    }
    void refreshLiveGrants();
  };

  const handleSaveOpenCap = async (next: {
    enabled: boolean;
    perTxUsd: number;
    dailyUsd: number;
  }): Promise<string | null> => {
    if (isPreview) {
      setOpenCapEnabled(next.enabled);
      setOpenPerTxUsd(next.perTxUsd);
      setOpenDailyUsd(next.dailyUsd);
      setGrants((prev) =>
        prev.map((grant) => ({
          ...grant,
          dailyCapUsd: next.enabled ? next.dailyUsd : null,
        }))
      );
      return null;
    }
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
        if (pdas.length > 0) {
          await confirmAgentPoliciesActivated(pdas, sig);
        }
      } catch (err) {
        return err instanceof Error ? err.message : "Wallet signature cancelled";
      }
    }
    setOpenCapEnabled(next.enabled);
    setOpenPerTxUsd(next.perTxUsd);
    setOpenDailyUsd(next.dailyUsd);
    void refreshLiveGrants();
    return null;
  };

  const handleApprovalDone = (scenario: ApprovalScenario) => {
    const primary = scenario.balanceDeltas[0];
    setActivity((prev) => [
      {
        id: `act-${Date.now()}`,
        agentName: scenario.agentName,
        assistant: scenario.assistant,
        kind: scenario.kind === "bridge" ? "bridge" : "swap",
        title: scenario.actionTitle,
        detail: `${scenario.programName} · Signed by you`,
        amountLabel: primary ? `${primary.amount} ${primary.symbol}` : "Signed",
        status: scenario.kind === "bridge" ? "bridging" : "completed",
        timeLabel: "Just now",
      },
      ...prev,
    ]);
  };

  const isUnlocked = betaStatus.admitted || betaStatus.gateMode === "open";
  const selectedGrant =
    grants.find((item) => item.id === selectedGrantId) ?? null;

  const explainerProps = {
    isPreview,
    isUnlocked,
    onToggleGate: () => {
      setBetaStatus((prev) => ({ ...prev, admitted: !prev.admitted }));
      setSubView("hub");
      setInfoSheetOpen(false);
    },
    onOpenConnect: () => {
      setBetaStatus((prev) => ({ ...prev, admitted: true }));
      setSubView("connect");
      setInfoSheetOpen(false);
    },
    onOpenLimits: () => {
      setBetaStatus((prev) => ({ ...prev, admitted: true }));
      setSubView("limits");
      setInfoSheetOpen(false);
    },
    onOpenConsent: (mode: "oauth" | "pairing", assistant: AssistantId) => {
      setBetaStatus((prev) => ({ ...prev, admitted: true }));
      setConsentSheet({ open: true, mode, assistant });
      setInfoSheetOpen(false);
    },
    onOpenApproval: (scenarioId: string) => {
      setBetaStatus((prev) => ({ ...prev, admitted: true }));
      setApprovalScenarioId(scenarioId);
      setInfoSheetOpen(false);
    },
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
              initialAssistant={betaStatus.preferredAssistant ?? "chatgpt"}
              isPreview={isPreview}
              onBack={onBack}
              onJoinWaitlist={handleJoinWaitlist}
              onOpenInfo={() => setInfoSheetOpen(true)}
              onRedeem={handleRedeem}
              onSignIn={openSignIn}
              requiresSignIn={!isPreview && isHydrated && !isSignedIn}
              waitlisted={betaStatus.waitlisted}
            />
          </PaneReveal>
        ) : (
          <MiddlePaneSlide
            actionPane={
              subView === "connect" ? (
                <ConnectAiView
                  onBack={() => setSubView("hub")}
                  onCreateKey={isPreview ? undefined : handleCreateLiveKey}
                  onKeyCreated={handleKeyCreated}
                  onPreviewConsent={
                    isPreview
                      ? (assistant) =>
                          setConsentSheet({ open: true, mode: "oauth", assistant })
                      : undefined
                  }
                  onPreviewPairing={
                    isPreview
                      ? () =>
                          setConsentSheet({
                            open: true,
                            mode: "pairing",
                            assistant: "other",
                          })
                      : undefined
                  }
                />
              ) : subView === "limits" ? (
                <SpendingLimitsView
                  destinations={destinations}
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
                onBack={onBack}
                onOpenConnect={() => setSubView("connect")}
                onOpenInfo={() => setInfoSheetOpen(true)}
                onOpenLimits={() => setSubView("limits")}
                onSelectApproval={handleOpenApproval}
                onSelectGrant={(grant) => setSelectedGrantId(grant.id)}
                onTogglePauseAll={handleTogglePauseAll}
                pendingApprovals={
                  isPreview
                    ? APPROVAL_SCENARIOS
                    : liveIntents.map((item) => item.scenario)
                }
              />
            </PaneReveal>
          </MiddlePaneSlide>
        )}

        {/* Native 400px Loyal Right Rail — exact InvitePage / EarnChartPane geometry */}
        <aside className="hidden h-full w-[400px] shrink-0 flex-col gap-2 min-[1204px]:flex">
          <AgentExplainerCard {...explainerProps} />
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
        liveIntent={isPreview ? undefined : activeLiveIntent}
        onApproved={(scenario) => {
          handleApprovalDone(scenario);
          if (!isPreview) void refreshLiveGrants();
        }}
        onClose={() => {
          setApprovalScenarioId(null);
          setActiveLiveIntent(null);
        }}
        onRejected={() => {
          if (!isPreview) void refreshLiveGrants();
        }}
        scenarioId={approvalScenarioId}
      />

      <AgentConsentSheet
        assistant={consentSheet.assistant}
        isOpen={consentSheet.open}
        mode={consentSheet.mode}
        onClose={() => setConsentSheet((prev) => ({ ...prev, open: false }))}
        onComplete={() => {
          setConsentSheet((prev) => ({ ...prev, open: false }));
          setSubView("hub");
        }}
      />

      <AgentDetailSheet
        allPaused={allPaused}
        grant={selectedGrant}
        hasOnChainPolicies={
          !isPreview && livePolicies.some((p) => p.status === "active")
        }
        onClose={() => setSelectedGrantId(null)}
        onDisconnect={handleDisconnectGrant}
        onRevokeOnChain={handleRevokeOnChainPolicies}
        onTogglePause={handleTogglePauseGrant}
      />

      {/* Narrow-viewport Info / Flow Launcher Drawer (matching InvitePage) */}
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
            <AgentExplainerCard {...explainerProps} />
          </div>
        </div>
      </SheetReveal>
    </>
  );
}
