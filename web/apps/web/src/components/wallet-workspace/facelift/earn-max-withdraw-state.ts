import { floorToDecimals, formatMaxWithdrawLabel } from "@loyal-labs/shared";

export type EarnMaxWithdrawState = {
  amountInputValue: string;
  amountLabel: string;
  effectiveAmountUsd: number;
  isInsufficient: boolean;
  isValidAmount: boolean;
  useMax: boolean;
};

export function resolveEarnMaxWithdrawState(args: {
  amount: string;
  balanceUsd: number;
  hasPendingWithdrawal: boolean;
  isMaxSelected: boolean;
}): EarnMaxWithdrawState {
  const balanceUsd =
    Number.isFinite(args.balanceUsd) && args.balanceUsd > 0
      ? args.balanceUsd
      : 0;
  const isMaxButtonSelected = args.isMaxSelected && balanceUsd > 0;
  const amountInputValue = isMaxButtonSelected
    ? formatMaxWithdrawLabel(balanceUsd, 6)
    : args.amount;
  const typedAmountUsd =
    Number.parseFloat(amountInputValue.replace(/,/g, "")) || 0;
  const flooredCentsUsd = floorToDecimals(balanceUsd, 2);
  const roundedCentsUsd =
    Math.round(Number((balanceUsd * 100).toFixed(4))) / 100;

  let isTypedMax = false;
  if (!isMaxButtonSelected && balanceUsd > 0 && typedAmountUsd > 0) {
    if (typedAmountUsd > balanceUsd) {
      // Allow typing the exact 2-decimal rounded display balance (e.g. "1.00"
      // for $0.9998 or "100.01" for $100.006) without triggering Insufficient.
      isTypedMax = roundedCentsUsd > 0 && typedAmountUsd === roundedCentsUsd;
    } else if (flooredCentsUsd > 0) {
      // A cent-floored full fill (e.g. "100.00" on $100.006) means "everything"
      // so dust and accrued yield unwind together.
      isTypedMax = typedAmountUsd >= flooredCentsUsd;
    } else {
      isTypedMax = typedAmountUsd >= balanceUsd;
    }
  }

  const useMax = isMaxButtonSelected || isTypedMax;
  const effectiveAmountUsd = useMax ? balanceUsd : typedAmountUsd;
  const isInsufficient = !useMax && typedAmountUsd > balanceUsd;
  const isValidAmount =
    !args.hasPendingWithdrawal &&
    balanceUsd > 0 &&
    (useMax || (typedAmountUsd > 0 && !isInsufficient));
  const amountLabel =
    effectiveAmountUsd > 0 && effectiveAmountUsd < 0.01
      ? formatMaxWithdrawLabel(effectiveAmountUsd, 6)
      : effectiveAmountUsd.toLocaleString("en-US", {
          maximumFractionDigits: 2,
        });

  return {
    amountInputValue,
    amountLabel,
    effectiveAmountUsd,
    isInsufficient,
    isValidAmount,
    useMax,
  };
}
