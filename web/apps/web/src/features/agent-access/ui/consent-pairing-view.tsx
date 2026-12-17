"use client";

import { Check, X } from "lucide-react";
import { useState } from "react";

import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import { SlidingTabs } from "@/components/wallet-workspace/facelift/sliding-tabs";
import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";

import type { ApiGuardrails } from "../data/agent-api";
import type { AssistantId } from "../types";

const MODE_TABS = ["OAuth", "Device pairing"] as const;

export type ConsentSubmission = {
  mode: "oauth" | "pairing";
  scopes: string[];
  guardrails: ApiGuardrails;
};

export function ConsentPairingView({
  initialMode = "oauth",
  assistant = "chatgpt",
  agentName,
  pairingCode = "ABCD-1234",
  allowModeSwitch = true,
  onApprove,
  onDeny,
  onClose,
  onComplete,
}: {
  initialMode?: "oauth" | "pairing";
  assistant?: AssistantId;
  agentName?: string;
  pairingCode?: string;
  allowModeSwitch?: boolean;
  onApprove?: (
    submission: ConsentSubmission
  ) => Promise<{ ok: true; redirectUrl?: string } | { ok: false; error: string }>;
  onDeny?: () => Promise<void> | void;
  onClose?: () => void;
  onComplete?: () => void;
}) {
  const [mode, setMode] = useState<"oauth" | "pairing">(initialMode);
  const [allowInternal, setAllowInternal] = useState(false);
  const [maxFeeBps, setMaxFeeBps] = useState(25);
  const [cooldownHours, setCooldownHours] = useState(24);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [step, setStep] = useState<"review" | "signing" | "connected">(
    "review"
  );

  const assistantLabel =
    agentName ||
    (mode === "pairing"
      ? "OpenClaw Agent"
      : assistant === "claude"
      ? "Claude"
      : assistant === "grok"
      ? "Grok"
      : "ChatGPT");

  const handleApprove = async () => {
    setErrorMsg(null);
    const scopes = allowInternal
      ? ["read", "withdraw:approve", "web3:swap", "web3:sign", "internal:write"]
      : ["read", "withdraw:approve", "web3:swap", "web3:sign"];
    const guardrails: ApiGuardrails = {
      maxEntryFeeBps: maxFeeBps,
      reversalCooldownSec: cooldownHours * 3600,
    };

    if (onApprove) {
      setStep("signing");
      const res = await onApprove({ mode, scopes, guardrails });
      if (!res.ok) {
        setStep("review");
        setErrorMsg(res.error);
        return;
      }
      if (res.redirectUrl) {
        window.location.assign(res.redirectUrl);
        return;
      }
      setStep("connected");
      return;
    }

    if (!allowInternal) {
      setStep("connected");
      return;
    }
    setStep("signing");
    window.setTimeout(() => {
      setStep("connected");
    }, 750);
  };

  const handleCancel = async () => {
    if (onDeny) {
      await onDeny();
    }
    (onClose ?? onComplete)?.();
  };

  return (
    <div className="flex min-h-0 w-full flex-1 flex-col">
      <header className="flex w-full shrink-0 items-center justify-between gap-2 p-2">
        <div className="pl-2">
          {allowModeSwitch ? (
            <SlidingTabs
              activeTab={mode === "pairing" ? "Device pairing" : "OAuth"}
              onSelect={(tab) => {
                setMode(tab === "Device pairing" ? "pairing" : "oauth");
                setStep("review");
                setErrorMsg(null);
              }}
              tabs={MODE_TABS}
            />
          ) : (
            <span className="inline-flex rounded-full bg-accent px-3 py-1.5 font-medium text-[13px] text-foreground">
              {mode === "pairing" ? "Device pairing" : "OAuth 2.1"}
            </span>
          )}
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
        {step === "connected" ? (
          <div className="flex flex-1 flex-col items-center justify-center px-4 py-10 text-center">
            <span className="flex size-14 items-center justify-center rounded-full bg-positive/[0.14] text-positive">
              <Check size={28} />
            </span>
            <h2 className="mt-4 font-bold text-[24px] text-foreground uppercase leading-7 tracking-[-0.24px]">
              {assistantLabel} connected
            </h2>
            <p className="mt-2 max-w-[280px] text-[14px] leading-5 text-muted-foreground">
              {allowInternal
                ? "Read access and Squads internal move rules are active. Pause or revoke anytime."
                : "Read-only access is active. Return to your assistant to check live balances."}
            </p>
            <div className="mt-6 flex w-full gap-2">
              <button
                className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-accent font-medium text-[15px] text-foreground hover:bg-accent-active"
                onClick={() => setStep("review")}
                type="button"
              >
                Reset
              </button>
              {onComplete ? (
                <button
                  className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-foreground font-medium text-[15px] text-background hover:bg-foreground/90"
                  onClick={onComplete}
                  type="button"
                >
                  Done
                </button>
              ) : null}
            </div>
          </div>
        ) : (
          <>
            <div className="flex items-start justify-between gap-3 px-2 pt-3 pb-5">
              <div>
                <p className="text-[13px] text-muted-foreground leading-4">
                  {mode === "pairing"
                    ? "Confirm pairing request"
                    : "OAuth 2.1 authorization"}
                </p>
                <h2 className="mt-1 font-semibold text-[24px] text-foreground leading-7">
                  {assistantLabel} wants to connect
                </h2>
              </div>
              {mode === "pairing" ? (
                <div className="shrink-0 whitespace-nowrap rounded-2xl bg-accent px-3 py-2 text-right">
                  <p className="text-[10px] font-medium text-muted-foreground uppercase">
                    Confirm code
                  </p>
                  <p className="font-mono font-semibold text-[15px] text-foreground tracking-wider">
                    {pairingCode}
                  </p>
                </div>
              ) : null}
            </div>

            <div className="flex flex-col gap-2">
              {/* Scope 1: Read */}
              <div className="flex items-center justify-between gap-3 rounded-2xl bg-accent px-4 py-3.5">
                <div className="min-w-0">
                  <p className="font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                    Watch balances &amp; yield
                  </p>
                  <p className="mt-0.5 text-[13px] text-muted-foreground leading-4">
                    Cash, Earn, Earn MAX, APYs, and bridge status
                  </p>
                </div>
                <span className="shrink-0 rounded-md bg-positive/[0.14] px-1.5 py-0.5 font-medium text-[11px] text-positive leading-[13px]">
                  Always on
                </span>
              </div>

              {/* Scope 2: Internal Moves */}
              <div className="rounded-2xl bg-accent px-4 py-3.5">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <p className="font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                        Move inside Loyal
                      </p>
                      <span className="rounded-md bg-positive/[0.14] px-1.5 py-0.5 font-medium text-[11px] text-positive leading-[13px]">
                        Stays in account
                      </span>
                    </div>
                    <p className="mt-1 text-[13px] text-muted-foreground leading-4">
                      Move USDC between Cash, Earn, and Earn MAX. Smart account
                      rules block external transfers.
                    </p>
                  </div>
                  <button
                    aria-checked={allowInternal}
                    aria-label="Allow moving funds inside Loyal"
                    className={`t-hover relative mt-0.5 inline-flex h-8 w-[52px] shrink-0 items-center rounded-full p-1 transition-colors ${
                      allowInternal ? "bg-foreground" : "bg-accent-selected"
                    }`}
                    onClick={() => setAllowInternal((v) => !v)}
                    role="switch"
                    type="button"
                  >
                    <span
                      className={`size-6 rounded-full bg-background shadow-sm transition-transform ${
                        allowInternal ? "translate-x-5" : "translate-x-0"
                      }`}
                    />
                  </button>
                </div>

                {allowInternal ? (
                  <div className="mt-3.5 grid grid-cols-2 gap-2 pt-3 border-t border-foreground/[0.06]">
                    <label className="rounded-xl bg-card px-3 py-2">
                      <span className="block text-[11px] text-muted-foreground leading-4">
                        Max entry fee (bps)
                      </span>
                      <div className="mt-0.5 flex items-baseline gap-1.5">
                        <input
                          className="w-12 bg-transparent font-semibold text-[16px] text-foreground outline-none tabular-nums"
                          max={100}
                          min={5}
                          onChange={(e) =>
                            setMaxFeeBps(Number(e.target.value) || 25)
                          }
                          type="number"
                          value={maxFeeBps}
                        />
                        <span className="text-[12px] text-muted-foreground">
                          ({(maxFeeBps / 100).toFixed(2)}%)
                        </span>
                      </div>
                    </label>
                    <label className="rounded-xl bg-card px-3 py-2">
                      <span className="block text-[11px] text-muted-foreground leading-4">
                        Cooldown (hours)
                      </span>
                      <div className="mt-0.5 flex items-baseline gap-1.5">
                        <input
                          className="w-12 bg-transparent font-semibold text-[16px] text-foreground outline-none tabular-nums"
                          max={168}
                          min={1}
                          onChange={(e) =>
                            setCooldownHours(Number(e.target.value) || 24)
                          }
                          type="number"
                          value={cooldownHours}
                        />
                        <span className="text-[12px] text-muted-foreground">
                          hrs
                        </span>
                      </div>
                    </label>
                  </div>
                ) : null}
              </div>

              <p className="px-2 pt-1 text-[13px] leading-4 text-muted-foreground">
                External sends, bridges, swaps, and custom Web3 actions always
                require your signature unless you add Spending Limits later.
                Expires in 30d (14d idle).
              </p>

              {errorMsg ? (
                <p
                  className="rounded-2xl bg-destructive/[0.12] px-4 py-3 text-[13px] leading-4 text-destructive"
                  role="alert"
                >
                  {errorMsg}
                </p>
              ) : null}
            </div>
          </>
        )}
      </div>

      {step !== "connected" ? (
        <div className="flex w-full shrink-0 gap-2 px-4 pt-2 pb-4">
          <button
            className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-accent font-medium text-[16px] text-foreground leading-5 hover:bg-accent-active"
            onClick={() => void handleCancel()}
            type="button"
          >
            Cancel
          </button>
          <button
            className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-foreground font-medium text-[16px] text-background leading-5 hover:-translate-y-0.5 hover:bg-foreground/90 active:translate-y-0 disabled:opacity-40"
            disabled={step === "signing"}
            onClick={() => void handleApprove()}
            type="button"
          >
            {step === "signing"
              ? "Signing…"
              : allowInternal
              ? "Allow & Sign"
              : "Allow"}
          </button>
        </div>
      ) : null}
    </div>
  );
}

export function AgentConsentSheet({
  isOpen,
  mode,
  assistant,
  pairingCode = "XY77-KP29",
  onClose,
  onComplete,
}: {
  isOpen: boolean;
  mode: "oauth" | "pairing";
  assistant: AssistantId;
  pairingCode?: string;
  onClose: () => void;
  onComplete?: () => void;
}) {
  useEscapeOverlay(isOpen, onClose);

  return (
    <SheetReveal
      isOpen={isOpen}
      label="Authorize AI assistant"
      onClose={onClose}
      scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:p-0"
      sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:max-h-[92dvh] max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
    >
      <ConsentPairingView
        assistant={assistant}
        initialMode={mode}
        key={`${mode}-${assistant}`}
        onClose={onClose}
        onComplete={onComplete ?? onClose}
        pairingCode={pairingCode}
      />
    </SheetReveal>
  );
}
