import { floorToDecimals, formatMaxWithdrawLabel } from "@loyal-labs/shared";

import type { EarnWithdrawSourceInfo } from "@/lib/solana/earn/earn-api";

export function sourceBalanceUsd(
  source: Pick<EarnWithdrawSourceInfo, "amountRaw">
): number {
  const raw = Number(source.amountRaw);
  return Number.isFinite(raw) ? raw / 1_000_000 : 0;
}

export type MobileWithdrawState = {
  amountInput: string;
  amountToWithdraw: number;
  available: number;
  ctaLabel: string;
  disabled: boolean;
  enteredUsd: number;
  hasError: boolean;
  insufficientFunds: boolean;
  isEmpty: boolean;
  isSourceMax: boolean;
  mode: "full" | "partial";
};

function parseAmountUsd(raw: string): number {
  if (!raw) return 0;
  const parsed = Number(raw);
  return Number.isFinite(parsed) ? parsed : 0;
}

export function resolveMobileWithdrawState(args: {
  amount: string;
  availableUsdc?: number | null;
  earnMax: boolean;
  maxSelected: boolean;
  selectedSource: Pick<EarnWithdrawSourceInfo, "amountRaw"> | null;
  sources: readonly Pick<EarnWithdrawSourceInfo, "amountRaw">[];
  sourcesLoading?: boolean;
}): MobileWithdrawState {
  const liveTotal = Number.isFinite(args.availableUsdc ?? NaN)
    ? Math.max(0, args.availableUsdc as number)
    : null;
  const selectedBalanceUsd = args.selectedSource
    ? sourceBalanceUsd(args.selectedSource)
    : 0;

  // For multi-source Earn accounts, always cap to the selected source's balance
  // so a stale or optimistic total never lets one coin display or submit the
  // combined balance across multiple coins.
  const available = args.earnMax
    ? (liveTotal ?? 0)
    : args.sources.length > 1 && args.selectedSource
      ? selectedBalanceUsd
      : (liveTotal ?? selectedBalanceUsd);

  const isMaxButtonSelected = args.maxSelected && available > 0;
  const amountInput = isMaxButtonSelected
    ? formatMaxWithdrawLabel(available, 6)
    : args.amount;
  const enteredUsd = parseAmountUsd(amountInput);
  const flooredCents = floorToDecimals(available, 2);
  const roundedCents = Math.round(Number((available * 100).toFixed(4))) / 100;

  let isTypedSourceMax = false;
  if (!isMaxButtonSelected && available > 0 && enteredUsd > 0) {
    if (enteredUsd > available) {
      // Allow typing the exact 2-decimal rounded balance shown in the sheet
      // (e.g. "1.00" for $0.9998 or "51.03" for $51.028).
      isTypedSourceMax = roundedCents > 0 && enteredUsd === roundedCents;
    } else if (flooredCents > 0) {
      isTypedSourceMax = enteredUsd >= flooredCents;
    } else {
      isTypedSourceMax = enteredUsd >= available;
    }
  }

  const isSourceMax = available > 0 && (isMaxButtonSelected || isTypedSourceMax);
  const isEmpty = isSourceMax ? false : enteredUsd <= 0;
  const insufficientFunds = !isEmpty && !isSourceMax && enteredUsd > available;
  const missingEarnSource = !args.earnMax && args.sources.length === 0;
  const hasError = insufficientFunds;
  const disabled = isEmpty || hasError || missingEarnSource;

  const ctaLabel = missingEarnSource
    ? args.sourcesLoading
      ? "Loading position…"
      : "Position unavailable"
    : insufficientFunds
      ? "Insufficient balance"
      : "Withdraw";

  // Full-account exit (which triggers policy/vault cleanup on Earn) only applies
  // when there is no other positive Earn source remaining. Maxing one coin out
  // of several keeps mode="partial" while preserving isSourceMax=true so the
  // wire request still sends amountRaw: "max".
  const mode: "full" | "partial" = args.earnMax
    ? isSourceMax
      ? "full"
      : "partial"
    : isSourceMax && args.sources.length === 1
      ? "full"
      : "partial";

  return {
    amountInput,
    amountToWithdraw: isSourceMax ? available : enteredUsd,
    available,
    ctaLabel,
    disabled,
    enteredUsd,
    hasError,
    insufficientFunds,
    isEmpty,
    isSourceMax,
    mode,
  };
}
