"use client";

import { ArrowLeftRight, CheckCircle2, Plus, Trash2, Wallet } from "lucide-react";
import { useEffect, useState } from "react";

import { GroupHeader } from "@/components/wallet-workspace/facelift/earn-activity-card";
import { InfoTooltip } from "@/components/wallet-workspace/facelift/info-tooltip";
import { TextSwap } from "@/components/wallet-workspace/facelift/text-swap";
import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";

import type { AgentGuardrailsConfig, TrustedDestination } from "../types";

const ASSET_BASE = "/wallet-workspace/facelift";
const CAP_PRESETS = [50, 100, 250];
const MONO_FONT = "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, monospace";

function shortenAddress(address: string): string {
  if (address.length <= 12) return address;
  return `${address.slice(0, 6)}…${address.slice(-6)}`;
}

export function SpendingLimitsView({
  onBack,
  destinations,
  onAddDestination,
  onRemoveDestination,
  internalPolicyActive = false,
  onActivateInternalPolicy,
  guardrails,
  openCapEnabled,
  openPerTxUsd,
  openDailyUsd,
  openUsed24hUsd = 0,
  onSaveOpenCap,
  onSaveGuardrails,
}: {
  onBack?: () => void;
  destinations: TrustedDestination[];
  onAddDestination: (dest: Omit<TrustedDestination, "id">) => Promise<string | null> | void;
  onRemoveDestination: (id: string) => Promise<void> | void;
  internalPolicyActive?: boolean;
  onActivateInternalPolicy?: () => Promise<string | null>;
  guardrails?: AgentGuardrailsConfig;
  openCapEnabled: boolean;
  openPerTxUsd: number;
  openDailyUsd: number;
  openUsed24hUsd?: number;
  onSaveOpenCap: (next: {
    enabled: boolean;
    perTxUsd: number;
    dailyUsd: number;
  }) => Promise<string | null> | void;
  onSaveGuardrails?: (next: {
    maxEntryFeeBps: number;
    reversalCooldownSec: number;
    dailyInternalCapUsd: number;
  }) => Promise<string | null> | void;
}) {
  const [internalSaveState, setInternalSaveState] = useState<
    "idle" | "signing" | "saved"
  >("idle");
  const [internalError, setInternalError] = useState<string | null>(null);

  const [capEnabled, setCapEnabled] = useState(openCapEnabled);
  const [perTxUsd, setPerTxUsd] = useState(openPerTxUsd);
  const [dailyUsd, setDailyUsd] = useState(openDailyUsd);
  const [capSaveState, setCapSaveState] = useState<"idle" | "signing" | "saved">(
    "idle"
  );
  const [capNotice, setCapNotice] = useState<string | null>(null);
  const [capError, setCapError] = useState<string | null>(null);

  const [addingDest, setAddingDest] = useState(false);
  const [destLabel, setDestLabel] = useState("");
  const [destAddress, setDestAddress] = useState("");
  const [destPerTx, setDestPerTx] = useState(500);
  const [destDaily, setDestDaily] = useState(1500);
  const [destError, setDestError] = useState<string | null>(null);
  const [destSaving, setDestSaving] = useState(false);

  const savedFeeBps = guardrails?.maxEntryFeeBps || 25;
  const savedCooldownHours = Math.max(
    1,
    Math.round((guardrails?.reversalCooldownSec || 24 * 3600) / 3600)
  );
  const savedDailyInternalCap = guardrails?.dailyInternalCapUsd || 10000;

  const [maxFeeBps, setMaxFeeBps] = useState(savedFeeBps);
  const [cooldownHours, setCooldownHours] = useState(savedCooldownHours);
  const [dailyInternalCap, setDailyInternalCap] = useState(
    savedDailyInternalCap
  );
  const [guardrailState, setGuardrailState] = useState<
    "idle" | "saving" | "saved"
  >("idle");
  const [guardrailNotice, setGuardrailNotice] = useState<string | null>(null);
  const [guardrailError, setGuardrailError] = useState<string | null>(null);

  useEffect(() => {
    setCapEnabled(openCapEnabled);
    setPerTxUsd(openPerTxUsd);
    setDailyUsd(openDailyUsd);
  }, [openCapEnabled, openPerTxUsd, openDailyUsd]);

  useEffect(() => {
    setMaxFeeBps(savedFeeBps);
    setCooldownHours(savedCooldownHours);
    setDailyInternalCap(savedDailyInternalCap);
  }, [savedFeeBps, savedCooldownHours, savedDailyInternalCap]);

  const capMatchesOnChain =
    capEnabled &&
    openCapEnabled &&
    perTxUsd === openPerTxUsd &&
    dailyUsd === openDailyUsd;

  const guardrailsUnchanged =
    maxFeeBps === savedFeeBps &&
    cooldownHours === savedCooldownHours &&
    dailyInternalCap === savedDailyInternalCap;

  const handleActivateInternal = async () => {
    if (!onActivateInternalPolicy || internalSaveState === "signing") return;
    setInternalError(null);
    setInternalSaveState("signing");
    const err = await onActivateInternalPolicy();
    if (err) {
      setInternalError(err);
      setInternalSaveState("idle");
      return;
    }
    setInternalSaveState("saved");
  };

  const handleSaveOpenCap = async () => {
    const safeDaily = Math.max(10, Math.min(5000, Math.round(dailyUsd || 100)));
    const safePerTx = Math.max(
      5,
      Math.min(safeDaily, Math.round(perTxUsd || Math.min(50, safeDaily)))
    );
    setDailyUsd(safeDaily);
    setPerTxUsd(safePerTx);
    setCapError(null);
    setCapNotice(null);
    setCapSaveState("signing");
    const err = await onSaveOpenCap({
      enabled: capEnabled,
      perTxUsd: safePerTx,
      dailyUsd: safeDaily,
    });
    if (err) {
      setCapError(err);
      setCapSaveState("idle");
      return;
    }
    setCapSaveState("saved");
    setCapNotice(
      capEnabled
        ? `Saved on-chain: $${safePerTx}/transfer · $${safeDaily}/24h cap active.`
        : "Daily spending cap disabled on-chain."
    );
  };

  const handleCreateDestination = async () => {
    const label = destLabel.trim();
    const address = destAddress.trim();
    if (!label) {
      setDestError("Add a label so you recognize this address later.");
      return;
    }
    if (!/^[1-9A-HJ-NP-Za-km-z]{32,44}$/.test(address)) {
      setDestError("Enter a valid Solana base58 address.");
      return;
    }
    const safeDaily = Math.max(10, Math.round(destDaily || 500));
    const safePerTx = Math.max(
      5,
      Math.min(safeDaily, Math.round(destPerTx || 250))
    );
    setDestError(null);
    setDestSaving(true);
    const err = await onAddDestination({
      label,
      address,
      network: "Solana",
      perTxCapUsd: safePerTx,
      dailyCapUsd: safeDaily,
    });
    setDestSaving(false);
    if (err) {
      setDestError(err);
      return;
    }
    setDestLabel("");
    setDestAddress("");
    setDestPerTx(500);
    setDestDaily(1500);
    setAddingDest(false);
  };

  const handleSaveGuardrails = async () => {
    if (!onSaveGuardrails || guardrailState === "saving") return;
    const safeFee = Math.max(5, Math.min(100, Math.round(maxFeeBps || 25)));
    const safeHours = Math.max(
      1,
      Math.min(168, Math.round(cooldownHours || 24))
    );
    const safeCap = Math.max(100, Math.round(dailyInternalCap || 10000));
    setMaxFeeBps(safeFee);
    setCooldownHours(safeHours);
    setDailyInternalCap(safeCap);
    setGuardrailError(null);
    setGuardrailNotice(null);
    setGuardrailState("saving");
    const err = await onSaveGuardrails({
      maxEntryFeeBps: safeFee,
      reversalCooldownSec: safeHours * 3600,
      dailyInternalCapUsd: safeCap,
    });
    if (err) {
      setGuardrailError(err);
      setGuardrailState("idle");
      return;
    }
    setGuardrailState("saved");
    setGuardrailNotice(
      `Saved: ${(safeFee / 100).toFixed(2)}% max fee · ${safeHours}h cooldown · $${safeCap.toLocaleString()}/day.`
    );
  };

  return (
    <section className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-clip rounded-3xl bg-card max-[795px]:rounded-none">
      {/* Native Loyal sub-pane header matching AutodepositPane */}
      <header className="flex w-full shrink-0 items-center p-2">
        {onBack ? (
          <button
            aria-label="Back to AI Agents"
            className="t-hover flex size-11 shrink-0 items-center justify-center rounded-3xl hover:bg-accent"
            onClick={onBack}
            type="button"
          >
            <ThemedIcon
              className="size-6 text-muted-foreground"
              src={`${ASSET_BASE}/icon-arrow-left.svg`}
            />
          </button>
        ) : null}
        <div
          className={`flex min-w-0 flex-1 items-center gap-2 py-2 ${
            onBack ? "pl-1" : "pl-4"
          }`}
        >
          <h1 className="truncate whitespace-nowrap font-semibold text-[24px] text-foreground leading-7 max-[795px]:text-[20px] max-[795px]:leading-6">
            Spending limits
          </h1>
          <InfoTooltip
            iconClassName="size-6"
            placement="bottom"
            text="On-chain Squads limits enforced on Cash (Vault 0). Earn and Earn MAX vaults are never exposed to external spending caps."
          />
        </div>
      </header>

      <div className="flex min-h-0 w-full flex-1 flex-col overflow-y-auto px-2 pb-6">
        {/* Section 1: Internal Moves (Cash <-> Earn <-> Earn MAX) */}
        <GroupHeader label="Move inside Loyal" />
        <div className="px-2">
          <div className="rounded-2xl bg-accent p-4">
            <div className="flex items-start justify-between gap-3">
              <div className="flex min-w-0 items-start gap-3">
                <span
                  className={`flex size-10 shrink-0 items-center justify-center rounded-[11px] ${
                    internalPolicyActive
                      ? "bg-positive/[0.14] text-positive"
                      : "bg-card text-muted-foreground"
                  }`}
                >
                  <ArrowLeftRight size={18} />
                </span>
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                      Cash ↔ Earn ↔ Earn MAX
                    </p>
                    <span
                      className={`rounded-md px-1.5 py-0.5 font-medium text-[11px] leading-[13px] ${
                        internalPolicyActive
                          ? "bg-positive/[0.14] text-positive"
                          : "bg-card text-muted-foreground"
                      }`}
                    >
                      {internalPolicyActive ? "Active on-chain" : "Off"}
                    </span>
                  </div>
                  <p className="mt-1 text-[13px] text-muted-foreground leading-4">
                    {internalPolicyActive
                      ? "Smart Account rules are active. Your AI can move funds between your own Loyal vaults while keeping every dollar inside your account."
                      : "1 wallet signature enables autonomous Cash ↔ Earn ↔ Earn MAX moves inside your own Loyal vaults."}
                  </p>
                </div>
              </div>
              {!internalPolicyActive && onActivateInternalPolicy ? (
                <button
                  className="t-hover h-10 shrink-0 whitespace-nowrap rounded-full bg-foreground px-4 font-medium text-[14px] text-background leading-5 hover:bg-foreground/90 disabled:opacity-40"
                  disabled={internalSaveState === "signing"}
                  onClick={() => void handleActivateInternal()}
                  type="button"
                >
                  <TextSwap
                    text={
                      internalSaveState === "signing"
                        ? "Signing…"
                        : "Activate & Sign"
                    }
                  />
                </button>
              ) : null}
            </div>
            {internalSaveState === "saved" && internalPolicyActive ? (
              <p className="mt-3 flex items-center gap-1.5 text-[12.5px] text-positive leading-4">
                <CheckCircle2 size={14} />
                <span>Move inside Loyal activated on-chain.</span>
              </p>
            ) : null}
            {internalError ? (
              <p
                className="mt-3 text-[12.5px] text-destructive leading-4"
                role="alert"
              >
                {internalError}
              </p>
            ) : null}
          </div>
        </div>

        {/* Section 2: Earn MAX & Rebalance Guardrails */}
        <GroupHeader label="Earn MAX guardrails" />
        <div className="px-2">
          <div className="rounded-2xl bg-accent p-4">
            <div className="grid gap-2 sm:grid-cols-3">
              <label className="rounded-2xl bg-card px-3.5 py-3">
                <span className="block text-[12px] text-muted-foreground leading-4">
                  Max entry fee (bps)
                </span>
                <input
                  className="mt-1 w-full bg-transparent font-semibold text-[18px] text-foreground outline-none tabular-nums"
                  max={100}
                  min={5}
                  onChange={(e) => {
                    setMaxFeeBps(Number(e.target.value));
                    setGuardrailState("idle");
                    setGuardrailNotice(null);
                    setGuardrailError(null);
                  }}
                  type="number"
                  value={maxFeeBps}
                />
                <span className="text-[11px] text-tertiary">
                  {(maxFeeBps / 100).toFixed(2)}% cap
                </span>
              </label>

              <label className="rounded-2xl bg-card px-3.5 py-3">
                <span className="block text-[12px] text-muted-foreground leading-4">
                  Cooldown (hours)
                </span>
                <input
                  className="mt-1 w-full bg-transparent font-semibold text-[18px] text-foreground outline-none tabular-nums"
                  max={168}
                  min={1}
                  onChange={(e) => {
                    setCooldownHours(Number(e.target.value));
                    setGuardrailState("idle");
                    setGuardrailNotice(null);
                    setGuardrailError(null);
                  }}
                  type="number"
                  value={cooldownHours}
                />
                <span className="text-[11px] text-tertiary">
                  Anti-churn window
                </span>
              </label>

              <label className="rounded-2xl bg-card px-3.5 py-3">
                <span className="block text-[12px] text-muted-foreground leading-4">
                  Daily move cap ($)
                </span>
                <input
                  className="mt-1 w-full bg-transparent font-semibold text-[18px] text-foreground outline-none tabular-nums"
                  min={100}
                  onChange={(e) => {
                    setDailyInternalCap(Number(e.target.value));
                    setGuardrailState("idle");
                    setGuardrailNotice(null);
                    setGuardrailError(null);
                  }}
                  type="number"
                  value={dailyInternalCap}
                />
                <span className="text-[11px] text-tertiary">
                  Auto-expiry 30d / 14d
                </span>
              </label>
            </div>

            {guardrailNotice ? (
              <p className="mt-3 flex items-center gap-1.5 text-[12.5px] text-positive leading-4">
                <CheckCircle2 size={14} />
                <span>{guardrailNotice}</span>
              </p>
            ) : null}
            {guardrailError ? (
              <p
                className="mt-3 text-[12.5px] text-destructive leading-4"
                role="alert"
              >
                {guardrailError}
              </p>
            ) : null}

            <div className="mt-3 flex items-center justify-between gap-3">
              <p className="min-w-0 flex-1 text-[12px] text-muted-foreground leading-4">
                {internalPolicyActive
                  ? "Enforced automatically on every Earn MAX move."
                  : "Off-chain limits · Activate Move inside Loyal above to allow moves."}
              </p>
              <button
                className="t-hover h-10 shrink-0 whitespace-nowrap rounded-full bg-foreground px-5 font-medium text-[14px] text-background leading-5 hover:bg-foreground/90 disabled:opacity-40"
                disabled={
                  guardrailState === "saving" ||
                  (guardrailState === "saved" && guardrailsUnchanged)
                }
                onClick={() => void handleSaveGuardrails()}
                type="button"
              >
                <TextSwap
                  text={
                    guardrailState === "saving"
                      ? "Saving…"
                      : guardrailState === "saved" && guardrailsUnchanged
                      ? "Saved"
                      : "Save guardrails"
                  }
                />
              </button>
            </div>
          </div>
        </div>

        {/* Section 3: Open Daily Spending Cap (External Sends) */}
        <GroupHeader label="External spending cap" />
        <div className="px-2">
          <div className="rounded-2xl bg-accent p-4">
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <p className="font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                    Pocket-money cap (any external address)
                  </p>
                  {openCapEnabled ? (
                    <span className="rounded-md bg-positive/[0.14] px-1.5 py-0.5 font-medium text-[11px] text-positive leading-[13px] tabular-nums">
                      Active on-chain · ${openPerTxUsd}/tx · ${openDailyUsd}/day
                    </span>
                  ) : null}
                </div>
                <p className="mt-1 text-[13px] text-muted-foreground leading-4">
                  Optional Cash (Vault 0) limit for autonomous external sends or
                  bridges without per-tx approval. Not needed for Cash ↔ Earn ↔
                  Earn MAX moves.
                </p>
              </div>
              <button
                aria-checked={capEnabled}
                aria-label="Toggle daily spending cap"
                className={`t-hover relative inline-flex h-8 w-[52px] shrink-0 items-center rounded-full p-1 transition-colors ${
                  capEnabled ? "bg-foreground" : "bg-accent-selected"
                }`}
                onClick={() => {
                  setCapEnabled((prev) => !prev);
                  setCapSaveState("idle");
                  setCapNotice(null);
                  setCapError(null);
                }}
                role="switch"
                type="button"
              >
                <span
                  className={`size-6 rounded-full bg-background shadow-sm transition-transform ${
                    capEnabled ? "translate-x-5" : "translate-x-0"
                  }`}
                />
              </button>
            </div>

            {capEnabled ? (
              <div className="mt-4 flex flex-col gap-3 border-t border-foreground/[0.06] pt-4">
                <div className="flex flex-wrap gap-1.5">
                  {CAP_PRESETS.map((amount) => (
                    <button
                      className={`t-hover rounded-full px-3.5 py-1.5 font-medium text-[13px] leading-4 tabular-nums ${
                        dailyUsd === amount
                          ? "bg-foreground text-background"
                          : "bg-card text-foreground hover:bg-accent-selected"
                      }`}
                      key={amount}
                      onClick={() => {
                        setDailyUsd(amount);
                        setPerTxUsd(Math.min(perTxUsd, amount));
                        setCapSaveState("idle");
                        setCapNotice(null);
                        setCapError(null);
                      }}
                      type="button"
                    >
                      ${amount}/day
                    </button>
                  ))}
                </div>

                <div className="grid grid-cols-2 gap-2">
                  <label className="rounded-2xl bg-card px-3.5 py-3">
                    <span className="block text-[12px] text-muted-foreground leading-4">
                      Max per transfer
                    </span>
                    <div className="mt-1 flex items-baseline gap-1">
                      <span className="text-[18px] text-tertiary">$</span>
                      <input
                        className="w-full bg-transparent font-semibold text-[20px] text-foreground outline-none tabular-nums"
                        max={dailyUsd}
                        min={5}
                        onChange={(e) => {
                          setPerTxUsd(Number(e.target.value));
                          setCapSaveState("idle");
                          setCapNotice(null);
                          setCapError(null);
                        }}
                        type="number"
                        value={perTxUsd}
                      />
                    </div>
                  </label>
                  <label className="rounded-2xl bg-card px-3.5 py-3">
                    <span className="block text-[12px] text-muted-foreground leading-4">
                      Rolling 24h cap
                    </span>
                    <div className="mt-1 flex items-baseline gap-1">
                      <span className="text-[18px] text-tertiary">$</span>
                      <input
                        className="w-full bg-transparent font-semibold text-[20px] text-foreground outline-none tabular-nums"
                        max={5000}
                        min={10}
                        onChange={(e) => {
                          setDailyUsd(Number(e.target.value));
                          setCapSaveState("idle");
                          setCapNotice(null);
                          setCapError(null);
                        }}
                        type="number"
                        value={dailyUsd}
                      />
                    </div>
                  </label>
                </div>

                {openCapEnabled && openDailyUsd > 0 ? (
                  <div className="rounded-xl bg-card px-3.5 py-2.5">
                    <div className="flex items-center justify-between text-[12px] leading-4 tabular-nums">
                      <span className="text-muted-foreground">
                        Rolling 24h usage
                      </span>
                      <span className="font-medium text-foreground">
                        ${openUsed24hUsd.toFixed(2)} / ${openDailyUsd}
                      </span>
                    </div>
                    <div className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-accent">
                      <div
                        className="h-full rounded-full bg-foreground transition-all"
                        style={{
                          width: `${Math.min(
                            100,
                            Math.round((openUsed24hUsd / openDailyUsd) * 100)
                          )}%`,
                        }}
                      />
                    </div>
                  </div>
                ) : null}

                {capNotice ? (
                  <p className="flex items-center gap-1.5 text-[12.5px] text-positive leading-4">
                    <CheckCircle2 size={14} />
                    <span>{capNotice}</span>
                  </p>
                ) : null}
                {capError ? (
                  <p
                    className="text-[12.5px] text-destructive leading-4"
                    role="alert"
                  >
                    {capError}
                  </p>
                ) : null}

                <div className="flex items-center justify-between gap-3 pt-0.5">
                  <p className="min-w-0 flex-1 text-[12px] text-muted-foreground leading-4">
                    Squads SpendingLimit · Vault 0 USDC only
                  </p>
                  <button
                    className="t-hover h-10 shrink-0 whitespace-nowrap rounded-full bg-foreground px-5 font-medium text-[14px] text-background leading-5 hover:bg-foreground/90 disabled:opacity-40"
                    disabled={capSaveState === "signing" || capMatchesOnChain}
                    onClick={handleSaveOpenCap}
                    type="button"
                  >
                    <TextSwap
                      text={
                        capSaveState === "signing"
                          ? "Signing…"
                          : capMatchesOnChain
                          ? "Saved on-chain"
                          : openCapEnabled
                          ? "Update & Sign"
                          : "Save & Sign"
                      }
                    />
                  </button>
                </div>
              </div>
            ) : openCapEnabled ? (
              <div className="mt-3 flex flex-col gap-2 border-t border-foreground/[0.06] pt-3">
                {capError ? (
                  <p
                    className="text-[12.5px] text-destructive leading-4"
                    role="alert"
                  >
                    {capError}
                  </p>
                ) : null}
                <div className="flex items-center justify-between gap-3">
                  <p className="min-w-0 flex-1 text-[12px] text-muted-foreground leading-4">
                    Removes the active Squads SpendingLimit on-chain
                  </p>
                  <button
                    className="t-hover h-10 shrink-0 whitespace-nowrap rounded-full bg-foreground px-5 font-medium text-[14px] text-background leading-5 hover:bg-foreground/90 disabled:opacity-40"
                    disabled={capSaveState === "signing"}
                    onClick={handleSaveOpenCap}
                    type="button"
                  >
                    {capSaveState === "signing" ? "Signing…" : "Disable & Sign"}
                  </button>
                </div>
              </div>
            ) : capNotice ? (
              <p className="mt-3 flex items-center gap-1.5 border-t border-foreground/[0.06] pt-3 text-[12.5px] text-positive leading-4">
                <CheckCircle2 size={14} />
                <span>{capNotice}</span>
              </p>
            ) : null}
          </div>
        </div>

        {/* Section 2: Trusted Addresses */}
        <div className="mt-2 flex items-center justify-between pr-2">
          <GroupHeader label="Trusted addresses" />
          {!addingDest ? (
            <button
              className="t-hover mt-2 inline-flex shrink-0 items-center gap-1 rounded-full bg-accent px-3.5 py-2 font-medium text-[13px] text-foreground leading-4 hover:bg-accent-selected"
              onClick={() => {
                setAddingDest(true);
                setDestError(null);
              }}
              type="button"
            >
              <Plus size={14} />
              <span>Add</span>
            </button>
          ) : null}
        </div>

        {addingDest ? (
          <div className="mx-2 mb-2 flex flex-col gap-2.5 rounded-2xl bg-accent p-4">
            <div className="flex items-center justify-between gap-2">
              <p className="font-medium text-[15px] text-foreground leading-5">
                Add trusted destination
              </p>
              <span className="text-[12px] text-muted-foreground">
                Root wallet signature required
              </span>
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              <label className="rounded-xl bg-card px-3 py-2">
                <span className="block text-[11px] text-muted-foreground">
                  Label
                </span>
                <input
                  className="mt-0.5 w-full bg-transparent text-[14px] text-foreground outline-none"
                  onChange={(e) => setDestLabel(e.target.value)}
                  placeholder="My Coinbase USDC"
                  value={destLabel}
                />
              </label>
              <label className="rounded-xl bg-card px-3 py-2">
                <span className="block text-[11px] text-muted-foreground">
                  Solana address
                </span>
                <input
                  className="mt-0.5 w-full bg-transparent text-[13px] text-foreground outline-none"
                  onChange={(e) => setDestAddress(e.target.value)}
                  placeholder="9xQeWv…VFin"
                  style={{ fontFamily: MONO_FONT }}
                  value={destAddress}
                />
              </label>
              <label className="rounded-xl bg-card px-3 py-2">
                <span className="block text-[11px] text-muted-foreground">
                  Max per transfer ($)
                </span>
                <input
                  className="mt-0.5 w-full bg-transparent font-medium text-[14px] text-foreground outline-none tabular-nums"
                  min={5}
                  onChange={(e) => setDestPerTx(Number(e.target.value))}
                  type="number"
                  value={destPerTx}
                />
              </label>
              <label className="rounded-xl bg-card px-3 py-2">
                <span className="block text-[11px] text-muted-foreground">
                  Daily cap ($)
                </span>
                <input
                  className="mt-0.5 w-full bg-transparent font-medium text-[14px] text-foreground outline-none tabular-nums"
                  min={10}
                  onChange={(e) => setDestDaily(Number(e.target.value))}
                  type="number"
                  value={destDaily}
                />
              </label>
            </div>
            {destError ? (
              <p className="text-[13px] text-destructive" role="alert">
                {destError}
              </p>
            ) : null}
            <div className="flex justify-end gap-2 pt-1">
              <button
                className="t-hover h-10 rounded-full bg-card px-4 font-medium text-[14px] text-foreground hover:bg-accent-selected"
                onClick={() => setAddingDest(false)}
                type="button"
              >
                Cancel
              </button>
              <button
                className="t-hover h-10 rounded-full bg-foreground px-5 font-medium text-[14px] text-background hover:bg-foreground/90 disabled:opacity-40"
                disabled={destSaving}
                onClick={handleCreateDestination}
                type="button"
              >
                {destSaving ? "Signing…" : "Sign & Save"}
              </button>
            </div>
          </div>
        ) : null}

        <div className="flex flex-col">
          {destinations.length === 0 ? (
            <p className="px-4 py-4 text-[14px] text-muted-foreground">
              No trusted addresses saved yet.
            </p>
          ) : (
            destinations.map((dest) => (
              <div
                className="t-hover flex min-h-[60px] w-full items-center rounded-2xl px-4 hover:bg-accent"
                key={dest.id}
              >
                <span className="mr-3 flex size-11 shrink-0 items-center justify-center rounded-[11px] bg-accent">
                  <Wallet className="text-foreground" size={20} />
                </span>
                <div className="min-w-0 flex-1 py-2">
                  <div className="flex items-center gap-1.5">
                    <span className="truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                      {dest.label}
                    </span>
                    <span className="rounded-md bg-positive/[0.14] px-1.5 py-0.5 font-medium text-[11px] text-positive leading-[13px]">
                      On-chain
                    </span>
                  </div>
                  <p
                    className="mt-0.5 text-[13px] text-muted-foreground leading-4"
                    style={{ fontFamily: MONO_FONT }}
                  >
                    {shortenAddress(dest.address)}
                  </p>
                </div>
                <div className="mr-2 text-right tabular-nums">
                  <p className="font-medium text-[14px] text-foreground leading-5">
                    ${dest.perTxCapUsd.toLocaleString()}/tx
                  </p>
                  <p className="text-[12px] text-muted-foreground leading-4">
                    ${dest.dailyCapUsd.toLocaleString()}/day
                  </p>
                </div>
                <button
                  aria-label={`Remove ${dest.label}`}
                  className="t-hover flex size-9 shrink-0 items-center justify-center rounded-full text-tertiary hover:bg-destructive/[0.14] hover:text-destructive"
                  onClick={() => onRemoveDestination(dest.id)}
                  type="button"
                >
                  <Trash2 size={16} />
                </button>
              </div>
            ))
          )}
        </div>

      </div>
    </section>
  );
}
