"use client";

import { useEffect, useId, useRef, useState } from "react";

import { InfoTooltip } from "@/components/wallet-workspace/facelift/info-tooltip";
import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";
import styles from "@/components/wallet-workspace/facelift/earn-max-invite-pane.module.css";

import { ASSISTANT_PRESETS } from "../data/assistants";
import type {
  AssistantId,
  BetaRedeemResult,
  BetaWaitlistJoinResult,
} from "../types";

const ASSET_BASE = "/wallet-workspace/facelift";
const CODE_LENGTH = 6;
const BASIC_EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]{2,}$/;
const AGENT_TOOLTIP =
  "Connect ChatGPT, Claude, Grok, or Dot to monitor balances and act within your smart account rules.";

const ERROR_COPY: Record<Exclude<BetaRedeemResult, "admitted">, string> = {
  invalid: "Invalid code",
  used: "Code already used",
  expired: "Code has expired",
  disabled: "Code is no longer active",
  revoked: "Beta access revoked for this account",
  rate_limited: "Too many attempts. Try again shortly",
  error: "Could not check code. Press Enter to retry",
};

export function AgentBetaInviteGate({
  onBack,
  onOpenInfo,
  requiresSignIn = false,
  onSignIn,
  waitlisted,
  hasEmail = false,
  initialAssistant = "chatgpt",
  onRedeem,
  onJoinWaitlist,
  standalone = false,
}: {
  onBack?: () => void;
  onOpenInfo?: () => void;
  requiresSignIn?: boolean;
  onSignIn?: () => void;
  waitlisted: boolean;
  hasEmail?: boolean;
  initialAssistant?: AssistantId;
  onRedeem: (code: string) => Promise<BetaRedeemResult>;
  onJoinWaitlist: (
    assistant: AssistantId,
    email?: string
  ) => Promise<BetaWaitlistJoinResult>;
  standalone?: boolean;
}) {
  const [code, setCode] = useState("");
  const [error, setError] = useState<Exclude<
    BetaRedeemResult,
    "admitted"
  > | null>(null);
  const [isChecking, setIsChecking] = useState(false);
  const [isFocused, setIsFocused] = useState(false);
  const [caret, setCaret] = useState(0);
  const [showWaitlist, setShowWaitlist] = useState(waitlisted);
  const [preferredAssistant, setPreferredAssistant] =
    useState<AssistantId>(initialAssistant);
  const [waitlistSaved, setWaitlistSaved] = useState(waitlisted);
  const [emailOnFile, setEmailOnFile] = useState(hasEmail);
  const [waitlistEmail, setWaitlistEmail] = useState("");
  const [waitlistError, setWaitlistError] = useState<string | null>(null);
  const [isJoiningWaitlist, setIsJoiningWaitlist] = useState(false);

  const inputRef = useRef<HTMLInputElement>(null);
  const rowRef = useRef<HTMLSpanElement>(null);
  const submittingRef = useRef(false);
  const errorId = useId();
  const emailInputId = useId();
  const emailErrorId = useId();

  useEffect(() => {
    if (waitlisted) {
      setWaitlistSaved(true);
      setShowWaitlist(true);
    }
  }, [waitlisted]);

  useEffect(() => {
    setEmailOnFile(hasEmail);
  }, [hasEmail]);

  useEffect(() => {
    if (!requiresSignIn && !waitlisted) {
      inputRef.current?.focus();
    }
  }, [requiresSignIn, waitlisted]);

  const triggerShake = () => {
    if (!rowRef.current) return;
    rowRef.current.classList.remove(styles.shaking);
    void rowRef.current.offsetWidth;
    rowRef.current.classList.add(styles.shaking);
  };

  const submit = async (value: string) => {
    if (submittingRef.current || value.length !== CODE_LENGTH) return;
    submittingRef.current = true;
    setIsChecking(true);
    try {
      const result = await onRedeem(value);
      if (result === "admitted") return;
      setError(result);
      if (result !== "error") triggerShake();
    } catch {
      setError("error");
    } finally {
      submittingRef.current = false;
      setIsChecking(false);
    }
  };

  const handleChange = (raw: string) => {
    if (submittingRef.current) return;
    const next = raw
      .toUpperCase()
      .replace(/[^A-Z0-9]/g, "")
      .slice(0, CODE_LENGTH);
    if (next === code) return;
    setCode(next);
    setError(null);
    rowRef.current?.classList.remove(styles.shaking);
    if (next.length === CODE_LENGTH) void submit(next);
  };

  const handleJoinWaitlist = async (event?: React.FormEvent) => {
    event?.preventDefault();
    setWaitlistError(null);
    const trimmedEmail = waitlistEmail.trim();
    if (!emailOnFile) {
      if (!trimmedEmail) {
        setWaitlistError(
          "Enter an email address so we can notify you when invites open."
        );
        return;
      }
      if (!BASIC_EMAIL_PATTERN.test(trimmedEmail)) {
        setWaitlistError("Enter a valid email address.");
        return;
      }
    }
    setIsJoiningWaitlist(true);
    try {
      const result = await onJoinWaitlist(
        preferredAssistant,
        emailOnFile ? undefined : trimmedEmail
      );
      if (result.ok) {
        setWaitlistSaved(true);
        setEmailOnFile(result.hasEmail);
        setWaitlistError(null);
      } else {
        setWaitlistError(result.error);
      }
    } finally {
      setIsJoiningWaitlist(false);
    }
  };

  const assistantLabel =
    ASSISTANT_PRESETS.find((preset) => preset.id === preferredAssistant)
      ?.shortLabel ?? preferredAssistant;

  const isInvalid = error !== null && error !== "error";
  const focusIndex = isFocused ? Math.min(caret, CODE_LENGTH - 1) : -1;

  return (
    <section
      className={
        standalone
          ? "flex w-full flex-col items-center rounded-3xl bg-card px-2 py-6"
          : "relative flex h-full min-w-0 flex-1 flex-col items-center overflow-y-auto rounded-3xl bg-card max-[795px]:rounded-none"
      }
    >
      {!standalone ? (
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
                text={AGENT_TOOLTIP}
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
        </header>
      ) : null}

      <div className="flex w-full flex-1 flex-col items-center justify-center px-4 pb-12 max-[795px]:justify-start max-[795px]:pt-4">
        <div className="flex w-full flex-col items-center gap-3 px-6 pt-6 pb-8 text-center">
          <h2 className="max-w-[260px] font-bold text-[28px] text-foreground uppercase leading-8 tracking-[-0.28px]">
            AI Agents are invite only
          </h2>
          <p className="max-w-[280px] text-[16px] text-muted-foreground leading-5 tracking-[-0.16px]">
            {requiresSignIn
              ? "Connect your wallet to enter a private beta code or join the waitlist"
              : "If you have a private beta code, enter it below"}
          </p>
        </div>

        {requiresSignIn ? (
          <button
            className="t-hover flex h-12 items-center justify-center rounded-full bg-foreground px-7 font-medium text-[16px] text-background leading-5 hover:-translate-y-0.5 hover:bg-foreground/90 active:translate-y-0"
            onClick={onSignIn}
            type="button"
          >
            Connect wallet
          </button>
        ) : (
          <>
            {/* One real input under six drawn cells — exact EarnMaxInvitePane pattern */}
        <label
          className={`${styles.field} relative flex w-full flex-col items-center`}
        >
          <input
            aria-busy={isChecking}
            aria-describedby={error ? errorId : undefined}
            aria-invalid={isInvalid}
            aria-label="Invite code"
            autoCapitalize="characters"
            autoComplete="one-time-code"
            autoCorrect="off"
            className="absolute top-0 h-[60px] w-[284px] cursor-text text-[20px] opacity-0"
            enterKeyHint="go"
            onBlur={() => setIsFocused(false)}
            onChange={(event) => handleChange(event.target.value)}
            onFocus={() => setIsFocused(true)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                event.preventDefault();
                void submit(code);
              }
            }}
            onSelect={(event) =>
              setCaret(event.currentTarget.selectionStart ?? code.length)
            }
            readOnly={isChecking}
            ref={inputRef}
            spellCheck={false}
            value={code}
          />
          <span
            aria-hidden="true"
            className="pointer-events-none flex justify-center gap-1"
            onAnimationEnd={(event) => {
              if (event.target === event.currentTarget) {
                event.currentTarget.classList.remove(styles.shaking);
              }
            }}
            ref={rowRef}
          >
            {Array.from({ length: CODE_LENGTH }, (_, index) => (
              <span
                className={`${
                  styles.cell
                } flex h-[60px] w-11 items-center justify-center rounded-3xl border font-semibold text-[20px] uppercase leading-5 tracking-[-0.2px] ${
                  isInvalid
                    ? "bg-destructive/[0.14] text-destructive"
                    : isChecking
                    ? "bg-foreground/[0.04] text-muted-foreground"
                    : "bg-foreground/[0.04] text-foreground"
                } ${
                  index === focusIndex
                    ? "border-foreground"
                    : "border-transparent"
                }`}
                key={index}
              >
                <span className="t-digit-group is-animating">
                  <span className="t-digit" key={code[index] ?? ""}>
                    {code[index] ?? ""}
                  </span>
                </span>
              </span>
            ))}
          </span>
          <span
            className={`${styles.message} flex min-h-[52px] w-full items-center justify-center px-6 py-4 text-[16px] text-destructive leading-5 tracking-[-0.16px]`}
            data-visible={error !== null}
            id={errorId}
            role="alert"
          >
            {error ? ERROR_COPY[error] : ""}
          </span>
          <span className="sr-only" role="status">
            {isChecking ? "Checking code" : ""}
          </span>
        </label>

        <div className="mt-2 flex w-full max-w-[340px] flex-col items-center">
          {!showWaitlist ? (
            <button
              className="t-hover rounded-full px-4 py-2 text-[14px] font-medium text-muted-foreground hover:bg-accent hover:text-foreground"
              onClick={() => setShowWaitlist(true)}
              type="button"
            >
              No code yet? Join the waitlist
            </button>
          ) : waitlistSaved && emailOnFile ? (
            <div className="w-full rounded-2xl bg-positive/[0.12] px-4 py-3 text-center text-[14px] leading-5 text-positive">
              You&apos;re on the waitlist for{" "}
              <span className="font-semibold">{assistantLabel}</span>.
              We&apos;ll email you when your access is ready.
            </div>
          ) : waitlistSaved ? (
            <form
              className="flex w-full flex-col gap-3 rounded-2xl bg-accent p-4"
              noValidate
              onSubmit={(event) => void handleJoinWaitlist(event)}
            >
              <p className="text-center text-[13px] leading-4 text-positive font-medium">
                You&apos;re on the waitlist for {assistantLabel}.
              </p>
              <div className="flex flex-col gap-1.5 text-left">
                <label
                  className="text-[13px] font-medium leading-4 text-foreground"
                  htmlFor={emailInputId}
                >
                  Email for your invite
                </label>
                <input
                  aria-describedby={waitlistError ? emailErrorId : undefined}
                  aria-invalid={waitlistError !== null}
                  autoComplete="email"
                  className="h-11 w-full rounded-xl border border-border bg-card px-3.5 text-[16px] text-foreground placeholder:text-muted-foreground focus:border-foreground focus:outline-none"
                  id={emailInputId}
                  inputMode="email"
                  onChange={(event) => {
                    setWaitlistEmail(event.target.value);
                    if (waitlistError) setWaitlistError(null);
                  }}
                  placeholder="name@example.com"
                  type="email"
                  value={waitlistEmail}
                />
                {waitlistError ? (
                  <p
                    className="text-[13px] leading-4 text-destructive"
                    id={emailErrorId}
                    role="alert"
                  >
                    {waitlistError}
                  </p>
                ) : (
                  <p className="text-[12px] leading-4 text-muted-foreground">
                    Add your email so we can notify you when access opens.
                  </p>
                )}
              </div>
              <button
                className="t-hover flex h-11 w-full items-center justify-center rounded-full bg-foreground font-medium text-[15px] text-background leading-5 hover:bg-foreground/90 disabled:opacity-40"
                disabled={isJoiningWaitlist}
                type="submit"
              >
                {isJoiningWaitlist ? "Saving…" : "Save email"}
              </button>
            </form>
          ) : (
            <form
              className="flex w-full flex-col items-center gap-3 rounded-2xl bg-accent p-4"
              noValidate
              onSubmit={(event) => void handleJoinWaitlist(event)}
            >
              <p className="text-[13px] text-muted-foreground leading-4">
                Which assistant do you want to connect first?
              </p>
              <div className="flex flex-wrap justify-center gap-1.5">
                {ASSISTANT_PRESETS.map((preset) => (
                  <button
                    className={`t-hover rounded-full px-3 py-1.5 text-[13px] font-medium leading-4 ${
                      preferredAssistant === preset.id
                        ? "bg-foreground text-background"
                        : "bg-card text-foreground hover:bg-accent-selected"
                    }`}
                    key={preset.id}
                    onClick={() => setPreferredAssistant(preset.id)}
                    type="button"
                  >
                    {preset.shortLabel}
                  </button>
                ))}
              </div>
              {!emailOnFile ? (
                <div className="flex w-full flex-col gap-1.5 pt-1 text-left">
                  <label
                    className="text-[13px] font-medium leading-4 text-foreground"
                    htmlFor={emailInputId}
                  >
                    Email for your invite
                  </label>
                  <input
                    aria-describedby={waitlistError ? emailErrorId : undefined}
                    aria-invalid={waitlistError !== null}
                    autoComplete="email"
                    className="h-11 w-full rounded-xl border border-border bg-card px-3.5 text-[16px] text-foreground placeholder:text-muted-foreground focus:border-foreground focus:outline-none"
                    id={emailInputId}
                    inputMode="email"
                    onChange={(event) => {
                      setWaitlistEmail(event.target.value);
                      if (waitlistError) setWaitlistError(null);
                    }}
                    placeholder="name@example.com"
                    type="email"
                    value={waitlistEmail}
                  />
                  {waitlistError ? (
                    <p
                      className="text-[13px] leading-4 text-destructive"
                      id={emailErrorId}
                      role="alert"
                    >
                      {waitlistError}
                    </p>
                  ) : null}
                </div>
              ) : waitlistError ? (
                <p
                  className="w-full text-center text-[13px] leading-4 text-destructive"
                  role="alert"
                >
                  {waitlistError}
                </p>
              ) : null}
              <button
                className="t-hover mt-1 flex h-11 w-full items-center justify-center rounded-full bg-foreground font-medium text-[15px] text-background leading-5 hover:bg-foreground/90 disabled:opacity-40"
                disabled={isJoiningWaitlist}
                type="submit"
              >
                {isJoiningWaitlist ? "Joining…" : "Request beta invite"}
              </button>
            </form>
          )}
        </div>

          </>
        )}
      </div>
    </section>
  );
}
