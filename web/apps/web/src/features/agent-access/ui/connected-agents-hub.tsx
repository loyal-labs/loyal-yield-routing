"use client";

import {
  ArrowLeftRight,
  ChevronRight,
  Pause,
  Play,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  X,
} from "lucide-react";
import { useState } from "react";

import { GroupHeader } from "@/components/wallet-workspace/facelift/earn-activity-card";
import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { InfoTooltip } from "@/components/wallet-workspace/facelift/info-tooltip";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import {
  StaggerLine,
  StaggerReveal,
} from "@/components/wallet-workspace/facelift/stagger-reveal";
import { TextSwap } from "@/components/wallet-workspace/facelift/text-swap";
import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";
import { useLastValue } from "@/components/wallet-workspace/facelift/use-last-value";

import type {
  AgentActivityEvent,
  ApprovalScenario,
  AssistantId,
  ConnectedAgentGrant,
} from "../types";

const ASSET_BASE = "/wallet-workspace/facelift";

const SCOPE_LABELS: Record<ConnectedAgentGrant["scopes"][number], string> = {
  read: "Read",
  internal: "Inside Loyal",
  approve: "Approval Mode",
  spending_cap: "Daily Cap",
};

function AssistantBadgeTile({
  assistant,
  dimmed = false,
}: {
  assistant: AssistantId;
  dimmed?: boolean;
}) {
  const styles: Record<AssistantId, { bg: string; label: string }> = {
    chatgpt: { bg: "bg-foreground text-background", label: "GP" },
    claude: { bg: "bg-[#d97757] text-white", label: "CL" },
    grok: { bg: "bg-foreground text-background", label: "GK" },
    dot: { bg: "bg-[#4e49ff] text-white", label: "DT" },
    other: { bg: "bg-accent-selected text-foreground", label: "AI" },
  };
  const cfg = styles[assistant];
  return (
    <span
      className={`mr-3 flex size-11 shrink-0 items-center justify-center rounded-[11px] font-semibold text-[13px] tracking-tight ${
        cfg.bg
      } ${dimmed ? "opacity-40" : ""}`}
    >
      {cfg.label}
    </span>
  );
}

export function ConnectedAgentsHub({
  grants,
  activity,
  pendingApprovals,
  allPaused,
  needsInternalPolicySetup = false,
  onActivateInternalPolicy,
  onBack,
  onOpenInfo,
  onTogglePauseAll,
  onSelectGrant,
  onSelectApproval,
  onOpenConnect,
  onOpenLimits,
}: {
  grants: ConnectedAgentGrant[];
  activity: AgentActivityEvent[];
  pendingApprovals: readonly ApprovalScenario[];
  allPaused: boolean;
  needsInternalPolicySetup?: boolean;
  onActivateInternalPolicy?: () => Promise<string | null>;
  onBack?: () => void;
  onOpenInfo?: () => void;
  onTogglePauseAll: () => void;
  onSelectGrant: (grant: ConnectedAgentGrant) => void;
  onSelectApproval: (scenarioId: string) => void;
  onOpenConnect: () => void;
  onOpenLimits: () => void;
}) {
  const [activatingPolicy, setActivatingPolicy] = useState(false);
  const [policyError, setPolicyError] = useState<string | null>(null);
  const activeCount = grants.filter(
    (g) => !allPaused && g.status !== "paused"
  ).length;

  const handleActivatePolicy = async () => {
    if (!onActivateInternalPolicy || activatingPolicy) return;
    setActivatingPolicy(true);
    setPolicyError(null);
    const err = await onActivateInternalPolicy();
    setActivatingPolicy(false);
    if (err) {
      setPolicyError(err);
    }
  };

  return (
    <section className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-clip rounded-3xl bg-card max-[795px]:rounded-none">
      {/* Native Loyal pane header matching EarnPositionPane */}
      <header className="flex w-full shrink-0 items-center p-2">
        {onBack ? (
          <button
            aria-label="Back"
            className="t-hover hidden size-11 shrink-0 items-center justify-center rounded-3xl hover:bg-accent max-[795px]:flex"
            onClick={onBack}
            type="button"
          >
            <ThemedIcon
              className="size-6 text-muted-foreground"
              src={`${ASSET_BASE}/icon-arrow-left.svg`}
            />
          </button>
        ) : null}
        <div className="flex min-w-0 flex-1 items-center gap-2 py-2 pl-4 max-[795px]:pl-1">
          <h1 className="whitespace-nowrap font-semibold text-[24px] text-foreground leading-7 max-[795px]:text-[20px] max-[795px]:leading-6">
            AI Agents
          </h1>
          <span className="max-[795px]:hidden">
            <InfoTooltip
              iconClassName="size-6"
              placement="bottom"
              text="External assistants connected to Loyal with Squads smart account guardrails."
            />
          </span>
        </div>

        {onOpenInfo ? (
          <button
            aria-label="How AI Agents work"
            className="t-hover flex size-11 shrink-0 items-center justify-center rounded-3xl hover:bg-accent min-[1204px]:hidden"
            onClick={onOpenInfo}
            type="button"
          >
            <ThemedIcon
              className="size-6 text-tertiary"
              src={`${ASSET_BASE}/icon-circle-info.svg`}
            />
          </button>
        ) : null}

        <div className="flex shrink-0 items-start gap-2 pl-3 max-[795px]:hidden">
          <button
            className="t-hover flex items-center justify-center gap-2 rounded-full bg-accent p-2.5 hover:-translate-y-0.5 hover:bg-accent-active active:translate-y-0"
            onClick={onOpenLimits}
            type="button"
          >
            <SlidersHorizontal
              className="ml-1 text-muted-foreground"
              size={18}
            />
            <span className="whitespace-nowrap pr-2.5 font-medium text-[16px] text-foreground leading-5">
              Limits
            </span>
          </button>
          <button
            className="t-hover flex items-center justify-center gap-2 rounded-full bg-foreground p-2.5 hover:-translate-y-0.5 hover:bg-foreground/90 active:translate-y-0"
            onClick={onOpenConnect}
            type="button"
          >
            <ThemedIcon
              className="size-6 text-background"
              src={`${ASSET_BASE}/icon-plus.svg`}
            />
            <span className="whitespace-nowrap pr-2.5 font-medium text-[16px] text-background leading-5">
              Connect AI
            </span>
          </button>
        </div>
      </header>

      {/* Mobile primary actions bar */}
      <div className="hidden gap-2 px-4 pt-1 pb-2 max-[795px]:flex">
        <button
          className="t-hover flex h-11 flex-1 items-center justify-center gap-2 rounded-full bg-accent font-medium text-[15px] text-foreground leading-5"
          onClick={onOpenLimits}
          type="button"
        >
          <SlidersHorizontal className="text-muted-foreground" size={16} />
          <span>Limits</span>
        </button>
        <button
          className="t-hover flex h-11 flex-1 items-center justify-center gap-1.5 rounded-full bg-foreground font-medium text-[15px] text-background leading-5"
          onClick={onOpenConnect}
          type="button"
        >
          <ThemedIcon
            className="size-5 text-background"
            src={`${ASSET_BASE}/icon-plus.svg`}
          />
          <span>Connect AI</span>
        </button>
      </div>

      <div className="flex min-h-0 w-full flex-1 flex-col overflow-y-auto px-2 pb-6">
        <StaggerReveal className="flex w-full flex-col">
          {/* Status / Global Kill Switch row matching EarnPositionPane's Autodeposit row */}
          <StaggerLine index={0}>
            <div className="px-2 pt-1 pb-2">
              <div
                className={`flex w-full items-center rounded-2xl px-4 py-2 ${
                  allPaused ? "bg-destructive/[0.10]" : "bg-accent"
                }`}
              >
                <span
                  className={`mr-3 flex size-11 shrink-0 items-center justify-center rounded-[11px] ${
                    allPaused
                      ? "bg-destructive/[0.16] text-destructive"
                      : "bg-positive/[0.14] text-positive"
                  }`}
                >
                  {allPaused ? (
                    <Pause size={20} />
                  ) : (
                    <ShieldCheck size={20} />
                  )}
                </span>
                <div className="min-w-0 flex-1 py-1">
                  <p className="truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                    {allPaused
                      ? "All agents paused"
                      : `${activeCount} ${
                          activeCount === 1 ? "assistant" : "assistants"
                        } active`}
                  </p>
                  <p className="mt-0.5 truncate text-[13px] text-muted-foreground leading-4">
                    {allPaused
                      ? "Co-signing halted · Read-only until resumed"
                      : "Real-time alerts on every autonomous action"}
                  </p>
                </div>
                <button
                  className={`t-hover ml-3 shrink-0 rounded-full px-4 py-2 font-medium text-[13px] leading-4 ${
                    allPaused
                      ? "bg-foreground text-background hover:bg-foreground/90"
                      : "bg-card text-foreground hover:bg-accent-selected"
                  }`}
                  onClick={onTogglePauseAll}
                  type="button"
                >
                  <TextSwap text={allPaused ? "Resume all" : "Pause all"} />
                </button>
              </div>
            </div>
          </StaggerLine>

          {/* One-signature on-chain Internal Moves Squads policy activation */}
          {needsInternalPolicySetup && onActivateInternalPolicy ? (
            <StaggerLine index={1}>
              <div className="px-2 pb-2">
                <div className="flex flex-col gap-2 rounded-2xl bg-accent px-4 py-3">
                  <div className="flex items-center">
                    <span className="mr-3 flex size-11 shrink-0 items-center justify-center rounded-[11px] bg-positive/[0.14] text-positive">
                      <ArrowLeftRight size={20} />
                    </span>
                    <div className="min-w-0 flex-1 py-0.5">
                      <p className="truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                        Activate Move Inside Loyal
                      </p>
                      <p className="mt-0.5 text-[13px] text-muted-foreground leading-4">
                        1 wallet signature enables autonomous Cash ↔ Earn ↔ Earn
                        MAX rules
                      </p>
                    </div>
                    <button
                      className="t-hover ml-3 shrink-0 rounded-full bg-foreground px-4 py-2 font-medium text-[13px] text-background leading-4 hover:bg-foreground/90 disabled:opacity-40"
                      disabled={activatingPolicy}
                      onClick={() => void handleActivatePolicy()}
                      type="button"
                    >
                      {activatingPolicy ? "Signing…" : "Sign"}
                    </button>
                  </div>
                  {policyError ? (
                    <p
                      className="text-[12px] text-destructive leading-4"
                      role="alert"
                    >
                      {policyError}
                    </p>
                  ) : null}
                </div>
              </div>
            </StaggerLine>
          ) : null}

          {/* Pending Approvals — tapping opens native 400px AgentApprovalSheet */}
          {pendingApprovals.length > 0 ? (
            <StaggerLine index={1}>
              <GroupHeader label="Pending approval" />
              <div className="flex flex-col">
                {pendingApprovals.map((item) => {
                  const primaryDelta = item.balanceDeltas[0];
                  return (
                    <button
                      className="t-hover flex min-h-[60px] w-full items-center rounded-2xl px-4 text-left hover:bg-accent"
                      key={item.id}
                      onClick={() => onSelectApproval(item.id)}
                      type="button"
                    >
                      <AssistantBadgeTile assistant={item.assistant} />
                      <span className="min-w-0 flex-1 py-2">
                        <span className="block truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                          {item.actionTitle}
                        </span>
                        <span className="mt-0.5 flex items-center gap-1.5 text-[13px] text-muted-foreground leading-4">
                          <span className="truncate">{item.agentName}</span>
                          {!item.programVerified ? (
                            <span className="shrink-0 rounded-md bg-amber-500/15 px-1.5 py-0.5 font-medium text-[11px] text-amber-700 leading-[13px] dark:text-amber-300">
                              Unverified
                            </span>
                          ) : (
                            <span className="truncate text-tertiary">
                              · Review
                            </span>
                          )}
                        </span>
                      </span>
                      <span className="ml-3 shrink-0 text-right tabular-nums">
                        <span className="block font-semibold text-[15px] text-foreground leading-5">
                          {primaryDelta
                            ? `${primaryDelta.amount.replace(/\.00$/, "")} ${primaryDelta.symbol}`
                            : "Review"}
                        </span>
                        <span className="mt-0.5 block font-medium text-[12px] text-positive leading-4">
                          Sign
                        </span>
                      </span>
                      <ChevronRight
                        className="ml-1.5 shrink-0 text-tertiary"
                        size={18}
                      />
                    </button>
                  );
                })}
              </div>
            </StaggerLine>
          ) : null}

          {/* Connected Assistants */}
          <StaggerLine index={2}>
            <GroupHeader label="Connected assistants" />
            {grants.length === 0 ? (
              <div className="mx-2 flex flex-col items-center rounded-2xl bg-accent px-6 py-8 text-center">
                <p className="font-semibold text-[16px] text-foreground">
                  No assistants connected yet
                </p>
                <p className="mt-1 max-w-[260px] text-[13px] text-muted-foreground leading-4">
                  Connect ChatGPT, Claude, Grok, or Dot in one guided prompt.
                </p>
                <button
                  className="t-hover mt-4 h-11 rounded-full bg-foreground px-5 font-medium text-[15px] text-background hover:bg-foreground/90"
                  onClick={onOpenConnect}
                  type="button"
                >
                  Connect AI
                </button>
              </div>
            ) : (
              <div className="flex flex-col">
                {grants.map((grant) => {
                  const paused = allPaused || grant.status === "paused";
                  const scopeSummary = grant.scopes
                    .map((s) => SCOPE_LABELS[s])
                    .join(" · ");
                  return (
                    <button
                      className="t-hover flex min-h-[60px] w-full items-center rounded-2xl px-4 text-left hover:bg-accent"
                      key={grant.id}
                      onClick={() => onSelectGrant(grant)}
                      type="button"
                    >
                      <AssistantBadgeTile
                        assistant={grant.assistant}
                        dimmed={paused}
                      />
                      <span className="min-w-0 flex-1 py-2">
                        <span className="flex items-center gap-1.5">
                          <span className="truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                            {grant.name}
                          </span>
                          <span
                            className={`shrink-0 rounded-md px-1.5 py-0.5 font-medium text-[11px] leading-[13px] ${
                              paused
                                ? "bg-destructive/[0.14] text-destructive"
                                : grant.status === "expiring"
                                ? "bg-amber-500/15 text-amber-700 dark:text-amber-300"
                                : "bg-positive/[0.14] text-positive"
                            }`}
                          >
                            {paused
                              ? "Paused"
                              : grant.status === "expiring"
                              ? `${grant.expiresInDays}d left`
                              : "Active"}
                          </span>
                        </span>
                        <span className="mt-0.5 block truncate text-[13px] text-muted-foreground leading-4">
                          {scopeSummary} · {grant.lastActiveLabel}
                        </span>
                      </span>
                      {grant.dailyCapUsd !== null ? (
                        <span className="ml-3 shrink-0 text-right tabular-nums">
                          <span className="block font-medium text-[14px] text-foreground leading-5">
                            ${grant.dailyCapUsd - grant.dailySpentUsd}
                          </span>
                          <span className="block text-[12px] text-muted-foreground leading-4">
                            of ${grant.dailyCapUsd}/d
                          </span>
                        </span>
                      ) : null}
                      <ChevronRight
                        className="ml-1.5 shrink-0 text-tertiary"
                        size={18}
                      />
                    </button>
                  );
                })}
              </div>
            )}
          </StaggerLine>

          {/* Activity & Blocked Attempts */}
          <StaggerLine index={3}>
            <GroupHeader label="Recent activity" />
            <div className="flex flex-col">
              {activity.map((item) => {
                const blocked = item.status === "blocked";
                return (
                  <div
                    className="flex min-h-[60px] w-full items-center rounded-2xl px-4"
                    key={item.id}
                  >
                    <span
                      className={`mr-3 flex size-11 shrink-0 items-center justify-center rounded-[11px] ${
                        blocked
                          ? "bg-destructive/[0.12] text-destructive"
                          : "bg-accent text-foreground"
                      }`}
                    >
                      {blocked ? (
                        <ShieldAlert size={20} />
                      ) : (
                        <ArrowLeftRight size={18} />
                      )}
                    </span>
                    <div className="min-w-0 flex-1 py-2">
                      <p className="truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                        {item.title}
                      </p>
                      <p className="mt-0.5 truncate text-[13px] text-muted-foreground leading-4">
                        {item.agentName} · {item.detail}
                      </p>
                    </div>
                    <div className="ml-3 shrink-0 text-right tabular-nums">
                      <p
                        className={`font-medium text-[15px] leading-5 ${
                          blocked
                            ? "text-destructive"
                            : item.status === "bridging"
                            ? "text-amber-600 dark:text-amber-400"
                            : "text-foreground"
                        }`}
                      >
                        {item.amountLabel}
                      </p>
                      <p className="mt-0.5 text-[12px] text-muted-foreground leading-4">
                        {item.timeLabel}
                      </p>
                    </div>
                  </div>
                );
              })}
            </div>
          </StaggerLine>
        </StaggerReveal>
      </div>
    </section>
  );
}

export function AgentDetailSheet({
  grant,
  allPaused,
  hasOnChainPolicies = false,
  onClose,
  onTogglePause,
  onDisconnect,
  onRevokeOnChain,
}: {
  grant: ConnectedAgentGrant | null;
  allPaused: boolean;
  hasOnChainPolicies?: boolean;
  onClose: () => void;
  onTogglePause: (id: string) => void;
  onDisconnect: (id: string) => void;
  onRevokeOnChain?: () => Promise<void> | void;
}) {
  const activeGrant = useLastValue(grant);
  useEscapeOverlay(grant !== null, onClose);

  const paused =
    activeGrant !== null && (allPaused || activeGrant.status === "paused");
  const pct =
    activeGrant?.dailyCapUsd && activeGrant.dailyCapUsd > 0
      ? Math.min(100, (activeGrant.dailySpentUsd / activeGrant.dailyCapUsd) * 100)
      : 0;

  return (
    <SheetReveal
      isOpen={grant !== null}
      label={activeGrant?.name ?? "Assistant details"}
      onClose={onClose}
      scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:p-0"
      sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:max-h-[90dvh] max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
    >
      {activeGrant ? (
        <>
          <header className="flex w-full shrink-0 items-center p-2">
            <h2 className="min-w-0 flex-1 truncate py-2.5 pl-4 font-semibold text-[20px] text-foreground leading-6">
              {activeGrant.name}
            </h2>
            <button
              aria-label="Close"
              className="t-hover flex size-11 shrink-0 items-center justify-center rounded-full hover:bg-accent"
              onClick={onClose}
              type="button"
            >
              <X className="text-foreground" size={24} />
            </button>
          </header>

          <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-4 pt-2 pb-4">
            <div className="flex flex-col rounded-2xl bg-accent py-1">
              <div className="px-3 py-[9px]">
                <p className="text-[13px] text-muted-foreground leading-4">
                  Status
                </p>
                <p className="mt-0.5 text-[16px] text-foreground leading-5">
                  {paused
                    ? "Paused (read-only)"
                    : `Active · expires in ${activeGrant.expiresInDays} days`}
                </p>
              </div>
              <div className="px-3 py-[9px]">
                <p className="text-[13px] text-muted-foreground leading-4">
                  Authentication
                </p>
                <p className="mt-0.5 text-[16px] text-foreground leading-5">
                  {activeGrant.authKind === "oauth"
                    ? "OAuth 2.1 (zero keys)"
                    : activeGrant.authKind === "api_key"
                    ? "Scoped Agent API key"
                    : "Device pairing"}
                </p>
              </div>
              <div className="px-3 py-[9px]">
                <p className="text-[13px] text-muted-foreground leading-4">
                  Permissions
                </p>
                <p className="mt-0.5 text-[16px] text-foreground leading-5">
                  {activeGrant.scopes.map((s) => SCOPE_LABELS[s]).join(", ")}
                </p>
              </div>
              <div className="px-3 py-[9px]">
                <p className="text-[13px] text-muted-foreground leading-4">
                  Last active
                </p>
                <p className="mt-0.5 text-[16px] text-foreground leading-5">
                  {activeGrant.lastActiveLabel}
                </p>
              </div>
            </div>

            {activeGrant.dailyCapUsd !== null ? (
              <div className="rounded-2xl bg-accent p-4">
                <div className="flex items-center justify-between text-[13px]">
                  <span className="text-muted-foreground">
                    Daily spending cap
                  </span>
                  <span className="font-medium text-foreground tabular-nums">
                    ${activeGrant.dailyCapUsd - activeGrant.dailySpentUsd} / $
                    {activeGrant.dailyCapUsd} left
                  </span>
                </div>
                <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-accent-selected">
                  <div
                    className="h-full rounded-full bg-foreground transition-all"
                    style={{ width: `${pct}%` }}
                  />
                </div>
              </div>
            ) : null}
          </div>

          <div className="flex shrink-0 flex-col gap-2 px-4 pt-2 pb-4">
            {hasOnChainPolicies && onRevokeOnChain ? (
              <button
                className="t-hover flex h-11 w-full items-center justify-center rounded-full bg-accent font-medium text-[14px] text-foreground hover:bg-accent-active"
                onClick={() => void onRevokeOnChain()}
                type="button"
              >
                Revoke Smart Account policy on-chain
              </button>
            ) : null}
            <div className="flex gap-2">
              <button
                className="t-hover flex h-12 flex-1 items-center justify-center gap-2 rounded-full bg-accent font-medium text-[16px] text-foreground hover:bg-accent-active disabled:opacity-40"
                disabled={allPaused}
                onClick={() => onTogglePause(activeGrant.id)}
                type="button"
              >
                {activeGrant.status === "paused" ? (
                  <>
                    <Play size={16} />
                    <span>Resume</span>
                  </>
                ) : (
                  <>
                    <Pause size={16} />
                    <span>Pause</span>
                  </>
                )}
              </button>
              <button
                className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-destructive/[0.14] font-medium text-[16px] text-destructive hover:bg-destructive/20"
                onClick={() => {
                  onDisconnect(activeGrant.id);
                  onClose();
                }}
                type="button"
              >
                Disconnect
              </button>
            </div>
          </div>
        </>
      ) : null}
    </SheetReveal>
  );
}
