"use client";

import {
  ChevronDown,
  ChevronRight,
  ChevronUp,
  ExternalLink,
  KeyRound,
  ShieldCheck,
  X,
} from "lucide-react";
import { useState } from "react";

import { copyTextToClipboard } from "@/components/wallet-workspace/facelift/copy-text";
import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { InfoTooltip } from "@/components/wallet-workspace/facelift/info-tooltip";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import { SlidingTabs } from "@/components/wallet-workspace/facelift/sliding-tabs";
import { TextSwap } from "@/components/wallet-workspace/facelift/text-swap";
import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";

import {
  ASSISTANT_PRESETS,
  LOYAL_CONNECT_SPEC_URL,
  LOYAL_MCP_URL,
} from "../data/assistants";
import type { AssistantId } from "../types";

const ASSET_BASE = "/wallet-workspace/facelift";
const MONO_FONT = "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, monospace";

export function ConnectAiView({
  onBack,
  onPreviewConsent,
  onPreviewPairing,
  onKeyCreated,
  onCreateKey,
}: {
  onBack?: () => void;
  onPreviewConsent?: (assistant: AssistantId) => void;
  onPreviewPairing?: () => void;
  onKeyCreated?: (name: string) => void;
  onCreateKey?: (input: {
    name: string;
    assistant: AssistantId;
    scopes: string[];
  }) => Promise<{ ok: true; plainKey: string } | { ok: false; error: string }>;
}) {
  const [selected, setSelected] = useState<AssistantId>("chatgpt");
  const [copiedPrompt, setCopiedPrompt] = useState(false);
  const [copiedUrl, setCopiedUrl] = useState(false);
  const [manualOpen, setManualOpen] = useState(false);

  // Scoped Agent Key Sheet (400px native Loyal SheetReveal)
  const [keySheetOpen, setKeySheetOpen] = useState(false);
  const [keyName, setKeyName] = useState("Dot");
  const [keyAllowInternal, setKeyAllowInternal] = useState(false);
  const [generatedKey, setGeneratedKey] = useState<string | null>(null);
  const [keySubmitting, setKeySubmitting] = useState(false);
  const [keyError, setKeyError] = useState<string | null>(null);
  const [copiedKey, setCopiedKey] = useState(false);

  useEscapeOverlay(keySheetOpen, () => setKeySheetOpen(false));

  const preset =
    ASSISTANT_PRESETS.find((item) => item.id === selected) ??
    ASSISTANT_PRESETS[0];

  const tabLabels = ASSISTANT_PRESETS.map((p) => p.shortLabel);
  const handleSelectTab = (label: string) => {
    const found = ASSISTANT_PRESETS.find((p) => p.shortLabel === label);
    if (!found) return;
    setSelected(found.id);
    setCopiedPrompt(false);
  };

  const handleCopyPrompt = async () => {
    const ok = await copyTextToClipboard(preset.setupPrompt);
    if (ok) {
      setCopiedPrompt(true);
      window.setTimeout(() => setCopiedPrompt(false), 2000);
    }
  };

  const handleCopyUrl = async () => {
    const ok = await copyTextToClipboard(
      selected === "other" ? LOYAL_CONNECT_SPEC_URL : LOYAL_MCP_URL
    );
    if (ok) {
      setCopiedUrl(true);
      window.setTimeout(() => setCopiedUrl(false), 2000);
    }
  };

  const openKeySheet = (defaultName: string) => {
    setKeyName(defaultName);
    setGeneratedKey(null);
    setKeyError(null);
    setCopiedKey(false);
    setKeySheetOpen(true);
  };

  const handleCreateKey = async () => {
    const trimmedName = keyName.trim() || "Dot";
    const scopes = keyAllowInternal
      ? ["read", "withdraw:approve", "web3:swap", "web3:sign", "internal:write"]
      : ["read", "withdraw:approve", "web3:swap", "web3:sign"];
    if (onCreateKey) {
      setKeySubmitting(true);
      setKeyError(null);
      const res = await onCreateKey({
        name: trimmedName,
        assistant: selected,
        scopes,
      });
      setKeySubmitting(false);
      if (!res.ok) {
        setKeyError(res.error);
        return;
      }
      setGeneratedKey(res.plainKey);
      setCopiedKey(false);
      return;
    }

    const randomPart = Array.from({ length: 24 }, (_, idx) =>
      "abcdefghjkmnpqrstuvwxyz23456789"[(idx * 7 + Date.now()) % 31]
    ).join("");
    setGeneratedKey(`loyal_ak_beta_${randomPart}`);
    setCopiedKey(false);
    onKeyCreated?.(trimmedName);
  };

  const handleCopyKey = async () => {
    if (!generatedKey) return;
    const ok = await copyTextToClipboard(generatedKey);
    if (ok) {
      setCopiedKey(true);
      window.setTimeout(() => setCopiedKey(false), 2000);
    }
  };

  return (
    <>
      <section className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-clip rounded-3xl bg-card max-[795px]:rounded-none">
        {/* Native Loyal sub-pane header matching WithdrawPane / AutodepositPane */}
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
              Connect AI
            </h1>
            <InfoTooltip
              iconClassName="size-6"
              placement="bottom"
              text="Copy one setup prompt into your assistant. It guides you through connecting Loyal with zero seed phrases or passwords."
            />
          </div>
        </header>

        <div className="flex min-h-0 w-full flex-1 flex-col overflow-y-auto pb-6">
          {/* Assistant selector using Loyal's native SlidingTabs */}
          <div className="px-4 pt-1 pb-3">
            <div className="overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
              <SlidingTabs
                activeTab={preset.shortLabel}
                onSelect={handleSelectTab}
                tabs={tabLabels}
              />
            </div>
          </div>

          {/* Prompt card modeled after InvitePage's ReferralLinkCard (borderless bg-accent well) */}
          <div className="px-4">
            <div className="flex flex-col gap-3 rounded-2xl bg-accent p-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                  <p className="font-semibold text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                    {preset.name} setup prompt
                  </p>
                  <p className="mt-0.5 text-[13px] text-muted-foreground leading-4">
                    {preset.tagline}
                  </p>
                </div>
                <span className="shrink-0 whitespace-nowrap rounded-md bg-card px-2 py-1 font-medium text-[11px] text-muted-foreground leading-[13px]">
                  {preset.authMode}
                </span>
              </div>

              <pre className="whitespace-pre-wrap rounded-2xl bg-card p-3.5 font-sans text-[13.5px] text-foreground leading-5">
                {preset.setupPrompt}
              </pre>

              <div className="flex flex-wrap items-center gap-2">
                <button
                  className="t-hover inline-grid h-11 min-w-[144px] place-items-center rounded-full bg-foreground px-5 font-medium text-[15px] text-background leading-5 hover:-translate-y-0.5 hover:bg-foreground/90 active:translate-y-0"
                  onClick={() => void handleCopyPrompt()}
                  type="button"
                >
                  <span
                    aria-hidden="true"
                    className="invisible col-start-1 row-start-1"
                  >
                    Copy prompt
                  </span>
                  <span
                    aria-hidden="true"
                    className="invisible col-start-1 row-start-1"
                  >
                    Copied!
                  </span>
                  <span aria-live="polite" className="col-start-1 row-start-1">
                    <TextSwap
                      text={copiedPrompt ? "Copied!" : "Copy prompt"}
                    />
                  </span>
                </button>

                {preset.deepLinkUrl && preset.deepLinkLabel ? (
                  <a
                    className="t-hover inline-flex h-11 items-center gap-1.5 rounded-full bg-card px-4 font-medium text-[15px] text-foreground leading-5 hover:bg-accent-selected"
                    href={preset.deepLinkUrl(preset.setupPrompt)}
                    rel="noopener noreferrer"
                    target="_blank"
                  >
                    <span>{preset.deepLinkLabel}</span>
                    <ExternalLink className="text-muted-foreground" size={15} />
                  </a>
                ) : null}

                {selected === "dot" ? (
                  <button
                    className="t-hover inline-flex h-11 items-center gap-1.5 rounded-full bg-card px-4 font-medium text-[15px] text-foreground leading-5 hover:bg-accent-selected"
                    onClick={() => openKeySheet("Dot")}
                    type="button"
                  >
                    <KeyRound className="text-muted-foreground" size={15} />
                    <span>Create Dot key</span>
                  </button>
                ) : null}
              </div>

              <p className="flex items-start gap-2 pt-0.5 text-[12.5px] leading-4 text-muted-foreground">
                <ShieldCheck
                  className="mt-0.5 shrink-0 text-positive"
                  size={15}
                />
                <span>
                  Never paste passwords, recovery phrases, or API keys into an
                  AI chat message.
                </span>
              </p>
            </div>
          </div>

          {/* Steps list matching ReferralExplainer's clean icon + text rows */}
          <ol className="flex w-full flex-col p-2 pt-3">
            {preset.stepsSummary.map((step, index) => (
              <li
                className="flex w-full items-center gap-3 rounded-2xl px-4 py-2.5"
                key={step}
              >
                <span className="flex size-8 shrink-0 items-center justify-center rounded-full bg-accent font-semibold text-[13px] text-foreground tabular-nums">
                  {index + 1}
                </span>
                <span className="min-w-0 flex-1 text-[15px] text-foreground leading-5 tracking-[-0.15px]">
                  {step}
                </span>
              </li>
            ))}
          </ol>

          {/* Action rows matching SettingsRow rhythm */}
          <div className="flex flex-col px-2 pt-1">
            {selected !== "dot" &&
            ((selected === "other" && onPreviewPairing) ||
              (selected !== "other" && onPreviewConsent)) ? (
              <button
                className="t-hover flex min-h-[60px] w-full items-center rounded-2xl px-4 text-left hover:bg-accent"
                onClick={() =>
                  selected === "other"
                    ? onPreviewPairing?.()
                    : onPreviewConsent?.(selected)
                }
                type="button"
              >
                <span className="mr-3 flex size-10 shrink-0 items-center justify-center rounded-[11px] bg-accent">
                  <ThemedIcon
                    className="size-5 text-foreground"
                    src={`${ASSET_BASE}/settings/shield.svg`}
                  />
                </span>
                <span className="min-w-0 flex-1 py-2">
                  <span className="block font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                    {selected === "other"
                      ? "Preview device pairing"
                      : `Preview ${preset.shortLabel} consent`}
                  </span>
                  <span className="mt-0.5 block text-[13px] text-muted-foreground leading-4">
                    See the exact permission sheet you&apos;ll approve in Loyal
                  </span>
                </span>
                <ChevronRight
                  className="ml-2 shrink-0 text-tertiary"
                  size={20}
                />
              </button>
            ) : null}

            <button
              aria-expanded={manualOpen}
              className="t-hover flex min-h-[60px] w-full items-center rounded-2xl px-4 text-left hover:bg-accent"
              onClick={() => setManualOpen((open) => !open)}
              type="button"
            >
              <span className="mr-3 flex size-10 shrink-0 items-center justify-center rounded-[11px] bg-accent">
                <ThemedIcon
                  className="size-5 text-foreground"
                  src={`${ASSET_BASE}/settings/key.svg`}
                />
              </span>
              <span className="min-w-0 flex-1 py-2">
                <span className="block font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                  Manual setup
                </span>
                <span className="mt-0.5 block text-[13px] text-muted-foreground leading-4">
                  MCP URL, connect.md &amp; scoped API keys
                </span>
              </span>
              {manualOpen ? (
                <ChevronUp className="ml-2 shrink-0 text-tertiary" size={20} />
              ) : (
                <ChevronDown className="ml-2 shrink-0 text-tertiary" size={20} />
              )}
            </button>

            {manualOpen ? (
              <div className="mx-2 mt-1 flex flex-col gap-2">
                <div className="flex items-center justify-between gap-3 rounded-2xl bg-accent px-4 py-3">
                  <div className="min-w-0">
                    <p className="text-[13px] text-muted-foreground leading-4">
                      {selected === "other"
                        ? "Agent onboarding spec"
                        : "Remote MCP endpoint"}
                    </p>
                    <p
                      className="mt-0.5 truncate text-[14px] text-foreground leading-5"
                      style={{ fontFamily: MONO_FONT }}
                    >
                      {selected === "other"
                        ? LOYAL_CONNECT_SPEC_URL
                        : LOYAL_MCP_URL}
                    </p>
                  </div>
                  <button
                    className="t-hover shrink-0 rounded-full bg-foreground px-4 py-2 font-medium text-[13px] text-background leading-4 hover:bg-foreground/90"
                    onClick={() => void handleCopyUrl()}
                    type="button"
                  >
                    <TextSwap text={copiedUrl ? "Copied!" : "Copy"} />
                  </button>
                </div>

                <div className="flex items-center justify-between gap-3 rounded-2xl bg-accent px-4 py-3">
                  <div className="min-w-0">
                    <p className="font-medium text-[15px] text-foreground leading-5">
                      Scoped Agent API key
                    </p>
                    <p className="mt-0.5 text-[13px] text-muted-foreground leading-4">
                      For Dot or headless MCP · 30d max / 14d idle
                    </p>
                  </div>
                  <button
                    className="t-hover shrink-0 rounded-full bg-card px-4 py-2 font-medium text-[13px] text-foreground leading-4 hover:bg-accent-selected"
                    onClick={() => openKeySheet(preset.shortLabel)}
                    type="button"
                  >
                    Create key
                  </button>
                </div>
              </div>
            ) : null}
          </div>
        </div>
      </section>

      {/* Native 400px Loyal SheetReveal for Scoped Agent API Key creation */}
      <SheetReveal
        isOpen={keySheetOpen}
        label="Create Agent API Key"
        onClose={() => setKeySheetOpen(false)}
        scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:p-0"
        sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:max-h-[90dvh] max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
      >
        <header className="flex w-full shrink-0 items-center p-2">
          <h2 className="min-w-0 flex-1 truncate py-2.5 pl-4 font-semibold text-[20px] text-foreground leading-6">
            {generatedKey ? "Save agent key" : "Create agent key"}
          </h2>
          <button
            aria-label="Close"
            className="t-hover flex size-11 shrink-0 items-center justify-center rounded-full hover:bg-accent"
            onClick={() => setKeySheetOpen(false)}
            type="button"
          >
            <X className="text-foreground" size={24} />
          </button>
        </header>

        {!generatedKey ? (
          <>
            <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-4 pt-2 pb-4">
              <label className="rounded-2xl bg-accent px-4 py-3">
                <span className="block text-[13px] text-muted-foreground leading-4">
                  Connection name
                </span>
                <input
                  className="mt-1 w-full bg-transparent font-medium text-[16px] text-foreground leading-5 outline-none"
                  onChange={(e) => setKeyName(e.target.value)}
                  placeholder="Dot"
                  value={keyName}
                />
              </label>

              <div className="flex flex-col gap-2 rounded-2xl bg-accent p-4">
                <div className="flex items-center justify-between gap-2">
                  <div>
                    <p className="font-medium text-[15px] text-foreground leading-5">
                      Watch balances &amp; yield
                    </p>
                    <p className="text-[13px] text-muted-foreground leading-4">
                      Read-only monitoring
                    </p>
                  </div>
                  <span className="rounded-md bg-positive/[0.14] px-1.5 py-0.5 font-medium text-[11px] text-positive leading-[13px]">
                    Included
                  </span>
                </div>

                <div className="flex items-center justify-between gap-3 border-t border-foreground/[0.06] pt-3">
                  <div>
                    <p className="font-medium text-[15px] text-foreground leading-5">
                      Move inside Loyal
                    </p>
                    <p className="text-[13px] text-muted-foreground leading-4">
                      Cash ↔ Earn ↔ Earn MAX
                    </p>
                  </div>
                  <button
                    aria-checked={keyAllowInternal}
                    aria-label="Allow internal moves"
                    className={`t-hover relative inline-flex h-8 w-[52px] shrink-0 items-center rounded-full p-1 transition-colors ${
                      keyAllowInternal ? "bg-foreground" : "bg-accent-selected"
                    }`}
                    onClick={() => setKeyAllowInternal((v) => !v)}
                    role="switch"
                    type="button"
                  >
                    <span
                      className={`size-6 rounded-full bg-background shadow-sm transition-transform ${
                        keyAllowInternal ? "translate-x-5" : "translate-x-0"
                      }`}
                    />
                  </button>
                </div>
              </div>

              <p className="px-2 text-[13px] text-muted-foreground leading-4">
                Expires automatically in 30 days (or 14 days idle). Only a
                SHA-256 hash is stored by Loyal.
              </p>

              {keyError ? (
                <p
                  className="rounded-2xl bg-destructive/[0.12] px-4 py-3 text-[13px] leading-4 text-destructive"
                  role="alert"
                >
                  {keyError}
                </p>
              ) : null}
            </div>

            <div className="flex shrink-0 gap-2 px-4 pt-2 pb-4">
              <button
                className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-accent font-medium text-[16px] text-foreground hover:bg-accent-active"
                onClick={() => setKeySheetOpen(false)}
                type="button"
              >
                Cancel
              </button>
              <button
                className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-foreground font-medium text-[16px] text-background hover:bg-foreground/90 disabled:opacity-40"
                disabled={keySubmitting}
                onClick={() => void handleCreateKey()}
                type="button"
              >
                {keySubmitting ? "Creating…" : "Generate key"}
              </button>
            </div>
          </>
        ) : (
          <>
            <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-4 pt-2 pb-4">
              <div className="rounded-2xl bg-destructive/[0.12] px-4 py-3 text-[13px] leading-5 text-destructive">
                <p className="font-semibold">
                  Paste into {keyName}&apos;s Connection Settings — never into
                  chat.
                </p>
                <p className="mt-0.5">
                  Shown once. Revoke anytime from Connected Agents.
                </p>
              </div>

              <div className="flex items-center justify-between gap-3 rounded-2xl bg-accent px-4 py-3.5">
                <span
                  className="truncate text-[13px] text-foreground"
                  style={{ fontFamily: MONO_FONT }}
                >
                  {generatedKey}
                </span>
                <button
                  className="t-hover shrink-0 rounded-full bg-foreground px-4 py-2 font-medium text-[13px] text-background leading-4"
                  onClick={() => void handleCopyKey()}
                  type="button"
                >
                  <TextSwap text={copiedKey ? "Copied!" : "Copy"} />
                </button>
              </div>
            </div>

            <div className="flex shrink-0 px-4 pt-2 pb-4">
              <button
                className="t-hover flex h-12 w-full items-center justify-center rounded-full bg-foreground font-medium text-[16px] text-background hover:bg-foreground/90"
                onClick={() => setKeySheetOpen(false)}
                type="button"
              >
                Done
              </button>
            </div>
          </>
        )}
      </SheetReveal>
    </>
  );
}
