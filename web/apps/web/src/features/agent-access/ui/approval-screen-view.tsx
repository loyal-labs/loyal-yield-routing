"use client";

import { useConnection, useWallet } from "@solana/wallet-adapter-react";
import { Transaction, VersionedTransaction } from "@solana/web3.js";
import { ChevronDown, ChevronUp, X } from "lucide-react";
import { useEffect, useState } from "react";

import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import { SlidingTabs } from "@/components/wallet-workspace/facelift/sliding-tabs";
import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { useLastValue } from "@/components/wallet-workspace/facelift/use-last-value";

import {
  rejectAgentIntent,
  submitSignedAgentIntent,
  type LiveApprovalIntent,
} from "../data/agent-api";
import { APPROVAL_SCENARIOS } from "../data/assistants";
import type { ApprovalScenario } from "../types";

function decodeBase64Bytes(b64: string): Uint8Array {
  const binary = window.atob(b64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

function deserializeSolanaTx(b64: string): Transaction | VersionedTransaction {
  const raw = decodeBase64Bytes(b64);
  try {
    return Transaction.from(raw);
  } catch {
    return VersionedTransaction.deserialize(raw);
  }
}

function remainingSeconds(expiresAt?: string): number {
  if (!expiresAt) return 582;
  const ms = Date.parse(expiresAt);
  if (Number.isNaN(ms)) return 582;
  return Math.max(0, Math.floor((ms - Date.now()) / 1000));
}

const MONO_FONT = "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, monospace";

function ReviewRow({
  label,
  value,
  badge,
  badgeTone = "neutral",
  mono = false,
}: {
  label: string;
  value: string;
  badge?: string;
  badgeTone?: "positive" | "destructive" | "warning" | "neutral";
  mono?: boolean;
}) {
  const badgeStyle =
    badgeTone === "positive"
      ? "bg-positive/[0.14] text-positive"
      : badgeTone === "destructive"
      ? "bg-destructive/[0.14] text-destructive"
      : badgeTone === "warning"
      ? "bg-amber-500/15 text-amber-700 dark:text-amber-300"
      : "bg-accent-selected text-muted-foreground";

  return (
    <div className="px-3 py-[9px]">
      <div className="flex items-center justify-between gap-2">
        <p className="text-[13px] leading-4 text-muted-foreground">{label}</p>
        {badge ? (
          <span
            className={`shrink-0 whitespace-nowrap rounded-md px-1.5 py-0.5 font-medium text-[11px] leading-[13px] ${badgeStyle}`}
          >
            {badge}
          </span>
        ) : null}
      </div>
      <p
        className={`mt-0.5 break-all text-foreground ${
          mono ? "text-[13px] leading-[18px]" : "text-[16px] leading-5"
        }`}
        style={mono ? { fontFamily: MONO_FONT } : undefined}
      >
        {value}
      </p>
    </div>
  );
}

export function ApprovalScreenView({
  initialScenarioId,
  liveIntent,
  onClose,
  showScenarioSwitcher = true,
  onApproved,
  onRejected,
}: {
  initialScenarioId?: string;
  liveIntent?: LiveApprovalIntent | null;
  onClose?: () => void;
  showScenarioSwitcher?: boolean;
  onApproved?: (scenario: ApprovalScenario) => void;
  onRejected?: (scenario: ApprovalScenario) => void;
}) {
  const { connection } = useConnection();
  const { publicKey, sendTransaction } = useWallet();
  const [scenarioId, setScenarioId] = useState(
    initialScenarioId &&
      APPROVAL_SCENARIOS.some((s) => s.id === initialScenarioId)
      ? initialScenarioId
      : APPROVAL_SCENARIOS[0].id
  );
  const [secondsLeft, setSecondsLeft] = useState(() =>
    remainingSeconds(liveIntent?.expiresAt)
  );
  const [simulateDrift, setSimulateDrift] = useState(false);
  const [noteOpen, setNoteOpen] = useState(false);
  const [signError, setSignError] = useState<string | null>(null);
  const [decision, setDecision] = useState<
    "pending" | "signing" | "approved" | "rejected"
  >(() => {
    if (liveIntent?.status === "completed" || liveIntent?.status === "submitted") {
      return "approved";
    }
    if (liveIntent?.status === "rejected") {
      return "rejected";
    }
    return "pending";
  });

  useEffect(() => {
    if (liveIntent) {
      setSecondsLeft(remainingSeconds(liveIntent.expiresAt));
      setSimulateDrift(liveIntent.simulationDrifted);
      setSignError(null);
      if (liveIntent.status === "completed" || liveIntent.status === "submitted") {
        setDecision("approved");
      } else if (liveIntent.status === "rejected") {
        setDecision("rejected");
      } else {
        setDecision("pending");
      }
      return;
    }
    if (
      initialScenarioId &&
      APPROVAL_SCENARIOS.some((s) => s.id === initialScenarioId)
    ) {
      setScenarioId(initialScenarioId);
      setSimulateDrift(false);
      setSignError(null);
      setDecision("pending");
      setSecondsLeft(582);
    }
  }, [initialScenarioId, liveIntent]);

  useEffect(() => {
    if (decision !== "pending") return;
    const id = window.setInterval(() => {
      setSecondsLeft((prev) => (prev > 0 ? prev - 1 : 0));
    }, 1000);
    return () => window.clearInterval(id);
  }, [decision]);

  const scenario: ApprovalScenario = liveIntent
    ? liveIntent.scenario
    : APPROVAL_SCENARIOS.find((item) => item.id === scenarioId) ??
      APPROVAL_SCENARIOS[0];

  const mins = Math.floor(secondsLeft / 60);
  const secs = String(secondsLeft % 60).padStart(2, "0");

  const scenarioLabels = APPROVAL_SCENARIOS.map((s) => s.label);
  const handleSelectLabel = (label: string) => {
    const found = APPROVAL_SCENARIOS.find((s) => s.label === label);
    if (!found) return;
    setScenarioId(found.id);
    setSimulateDrift(false);
    setSignError(null);
    setDecision("pending");
    setSecondsLeft(582);
    setNoteOpen(false);
  };

  const handleApprove = async () => {
    setSignError(null);
    if (liveIntent) {
      if (!publicKey || !sendTransaction) {
        setSignError("Connect or sign in to your Loyal wallet to sign this transaction.");
        return;
      }
      if (!liveIntent.wrappedTxBase64) {
        setSignError("Prepared Vault 0 transaction payload is missing.");
        return;
      }
      setDecision("signing");
      try {
        const tx = deserializeSolanaTx(liveIntent.wrappedTxBase64);
        const signature = await sendTransaction(tx, connection);
        const ok = await submitSignedAgentIntent(liveIntent.id, signature);
        if (!ok) {
          setSignError("Transaction broadcast succeeded, but recording status failed.");
        }
        setDecision("approved");
        onApproved?.(scenario);
      } catch (err) {
        setDecision("pending");
        setSignError(
          err instanceof Error
            ? err.message
            : "Wallet signature cancelled or failed."
        );
      }
      return;
    }

    setDecision("signing");
    window.setTimeout(() => {
      setDecision("approved");
      onApproved?.(scenario);
    }, 750);
  };

  const handleReject = async () => {
    setSignError(null);
    if (liveIntent) {
      await rejectAgentIntent(liveIntent.id);
    }
    setDecision("rejected");
    onRejected?.(scenario);
  };

  return (
    <div className="flex min-h-0 w-full flex-1 flex-col">
      {/* Header matching EarnApprovalSheet */}
      <header className="flex w-full shrink-0 items-center justify-between gap-2 p-2">
        <div className="flex min-w-0 items-center gap-2 pl-2">
          <span className="inline-flex items-center gap-1.5 rounded-full bg-accent px-2.5 py-1 font-medium text-[12px] text-foreground leading-4">
            <span className="size-1.5 rounded-full bg-positive" />
            {scenario.agentName}
          </span>
          <span className="whitespace-nowrap font-mono text-[12px] text-muted-foreground tabular-nums">
            {decision === "pending"
              ? `${mins}:${secs}`
              : decision === "approved"
              ? "Signed"
              : decision === "rejected"
              ? "Rejected"
              : "Signing…"}
          </span>
        </div>

        {onClose ? (
          <button
            aria-label="Close"
            className="t-hover flex size-11 shrink-0 items-center justify-center rounded-full hover:bg-accent"
            onClick={onClose}
            type="button"
          >
            <X className="text-foreground" size={24} />
          </button>
        ) : null}
      </header>

      <div className="flex min-h-0 w-full flex-1 flex-col overflow-y-auto px-4 pb-2">
        {showScenarioSwitcher && !liveIntent ? (
          <div className="pb-2">
            <div className="overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
              <SlidingTabs
                activeTab={scenario.label}
                onSelect={handleSelectLabel}
                tabs={scenarioLabels}
              />
            </div>
          </div>
        ) : null}

        {/* Hero simulated balance diff — exact EarnApprovalSheet typography */}
        <div className="flex w-full flex-col gap-1 px-2 pt-3 pb-5">
          <div className="flex items-center gap-2 pb-1">
            <span className="text-[13px] font-medium text-muted-foreground leading-4">
              Loyal simulated balance
            </span>
            <span className="rounded-md bg-positive/[0.14] px-1.5 py-0.5 font-medium text-[11px] text-positive leading-[13px]">
              RPC verified
            </span>
          </div>

          <div className="space-y-1">
            {scenario.balanceDeltas.map((delta) => (
              <div
                className="flex flex-wrap items-baseline gap-x-2"
                key={`${delta.direction}-${delta.symbol}`}
              >
                <span
                  className={`whitespace-nowrap font-semibold text-[36px] leading-[42px] tabular-nums ${
                    delta.direction === "in"
                      ? "text-positive"
                      : "text-foreground"
                  }`}
                >
                  {delta.amount}
                </span>
                <span className="whitespace-nowrap font-semibold text-[24px] leading-7 tracking-[0.2px] text-tertiary">
                  {delta.symbol}
                </span>
                {!delta.verified ? (
                  <span className="rounded-md bg-amber-500/15 px-1.5 py-0.5 font-medium text-[11px] text-amber-700 leading-[13px] dark:text-amber-300">
                    Unverified mint
                  </span>
                ) : null}
              </div>
            ))}
          </div>

          <p className="mt-1 text-[16px] leading-5 text-muted-foreground">
            {scenario.actionTitle}
          </p>
          <p className="text-[13px] leading-4 text-tertiary">
            From {scenario.vaultSource} · Earn &amp; Earn MAX untouched
          </p>
        </div>

        {/* Warnings */}
        {!scenario.programVerified ? (
          <div className="mb-2 rounded-2xl bg-amber-500/12 px-3.5 py-3 text-[13px] leading-5 text-amber-800 dark:text-amber-200">
            <p className="font-semibold">Unverified Solana program</p>
            <p className="mt-0.5 opacity-90">
              Calls{" "}
              <span
                className="rounded bg-amber-500/20 px-1 py-0.5 text-[12px]"
                style={{ fontFamily: MONO_FONT }}
              >
                {scenario.programIdShort}
              </span>
              , outside Loyal&apos;s verified program list. Review simulated
              balance changes before signing.
            </p>
          </div>
        ) : null}

        {(simulateDrift || liveIntent?.simulationDrifted) &&
        scenario.driftedDeltaLabel ? (
          <div className="mb-2 rounded-2xl bg-destructive/[0.12] px-3.5 py-3 text-[13px] leading-5 text-destructive">
            <p className="font-semibold">Simulation changed since submission</p>
            <p className="mt-0.5">
              Fresh RPC check: {scenario.driftedDeltaLabel}
            </p>
          </div>
        ) : null}

        {signError ? (
          <div
            className="mb-2 rounded-2xl bg-destructive/[0.12] px-3.5 py-3 text-[13px] leading-5 text-destructive"
            role="alert"
          >
            {signError}
          </div>
        ) : null}

        {/* Borderless detail well — exact EarnApprovalSheet bg-accent pattern */}
        <div className="flex w-full flex-col gap-2">
          <div className="flex w-full flex-col rounded-2xl bg-accent py-1">
            {scenario.recipientAddress ? (
              <ReviewRow
                badge={scenario.isNewAddress ? "New address" : "Trusted"}
                badgeTone={scenario.isNewAddress ? "destructive" : "positive"}
                label="Recipient"
                mono
                value={scenario.recipientAddress}
              />
            ) : null}
            {scenario.targetChain ? (
              <ReviewRow
                label="Destination network"
                value={
                  scenario.arrivalLabel
                    ? `${scenario.targetChain} · ${scenario.arrivalLabel}`
                    : scenario.targetChain
                }
              />
            ) : null}
            <ReviewRow
              badge={scenario.programVerified ? "Verified" : "Unverified"}
              badgeTone={scenario.programVerified ? "positive" : "warning"}
              label="Program"
              value={`${scenario.programName} (${scenario.programIdShort})`}
            />
            <ReviewRow label="Fees" value={scenario.feeLabel} />
          </div>

          {/* Collapsible unverified AI note — matches EarnApprovalSheet CollapsibleRows */}
          <div className="overflow-hidden rounded-2xl bg-accent">
            <button
              className="flex w-full items-center justify-between gap-2 px-3 py-[13px] text-left font-medium text-[14px] text-foreground leading-5"
              onClick={() => setNoteOpen((open) => !open)}
              type="button"
            >
              <span>Note from {scenario.agentName} (unverified)</span>
              {noteOpen ? (
                <ChevronUp className="shrink-0 text-muted-foreground" size={16} />
              ) : (
                <ChevronDown
                  className="shrink-0 text-muted-foreground"
                  size={16}
                />
              )}
            </button>
            {noteOpen ? (
              <p className="px-3 pb-3 text-[13px] leading-5 text-muted-foreground">
                &ldquo;{scenario.aiSummaryNote}&rdquo;
              </p>
            ) : null}
          </div>

          {scenario.canSimulateDrift ? (
            <label className="flex cursor-pointer items-center justify-between rounded-2xl bg-accent px-3 py-2.5 text-[13px] text-muted-foreground">
              <span>Simulate RPC drift on open</span>
              <input
                checked={simulateDrift}
                className="size-4 accent-foreground"
                onChange={(e) => setSimulateDrift(e.target.checked)}
                type="checkbox"
              />
            </label>
          ) : null}
        </div>
      </div>

      {/* Footer matching EarnApprovalSheet */}
      {decision === "approved" ? (
        <div className="flex w-full shrink-0 items-center justify-between gap-2 px-4 pt-2 pb-4">
          <div className="flex h-12 flex-1 items-center justify-between rounded-full bg-positive/[0.14] px-5 text-[14px] font-medium text-positive">
            <span>Signed &amp; sent · {scenario.agentName} notified</span>
            <button
              className="underline"
              onClick={() => setDecision("pending")}
              type="button"
            >
              Reset
            </button>
          </div>
        </div>
      ) : decision === "rejected" ? (
        <div className="flex w-full shrink-0 items-center justify-between gap-2 px-4 pt-2 pb-4">
          <div className="flex h-12 flex-1 items-center justify-between rounded-full bg-accent px-5 text-[14px] font-medium text-foreground">
            <span>Rejected · No funds moved</span>
            <button
              className="text-muted-foreground underline"
              onClick={() => setDecision("pending")}
              type="button"
            >
              Reset
            </button>
          </div>
        </div>
      ) : (
        <div className="flex w-full shrink-0 gap-2 px-4 pt-2 pb-4">
          <button
            className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-accent font-medium text-[16px] text-foreground leading-5 hover:bg-accent-active disabled:opacity-40"
            disabled={decision === "signing"}
            onClick={() => void handleReject()}
            type="button"
          >
            Reject
          </button>
          <button
            className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-foreground font-medium text-[16px] text-background leading-5 hover:-translate-y-0.5 hover:bg-foreground/90 active:translate-y-0 disabled:opacity-40"
            disabled={decision === "signing" || secondsLeft === 0}
            onClick={() => void handleApprove()}
            type="button"
          >
            {decision === "signing" ? "Signing…" : "Approve & Sign"}
          </button>
        </div>
      )}
    </div>
  );
}

export function AgentApprovalSheet({
  scenarioId,
  liveIntent,
  onClose,
  onApproved,
  onRejected,
}: {
  scenarioId: string | null;
  liveIntent?: LiveApprovalIntent | null;
  onClose: () => void;
  onApproved?: (scenario: ApprovalScenario) => void;
  onRejected?: (scenario: ApprovalScenario) => void;
}) {
  const activeId = useLastValue(scenarioId);
  const activeLive = useLastValue(liveIntent ?? null);
  useEscapeOverlay(scenarioId !== null, onClose);

  return (
    <SheetReveal
      isOpen={scenarioId !== null}
      label="Review AI action"
      onClose={onClose}
      scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:p-0"
      sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:max-h-[92dvh] max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
    >
      {activeId ? (
        <ApprovalScreenView
          initialScenarioId={activeId}
          liveIntent={liveIntent ? activeLive : undefined}
          onApproved={onApproved}
          onClose={onClose}
          onRejected={onRejected}
        />
      ) : null}
    </SheetReveal>
  );
}
