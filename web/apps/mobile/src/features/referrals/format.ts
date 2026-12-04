import type { ReferralFriend } from "@loyal-labs/api";

const ZERO = BigInt(0);
const MICRO_PER_CENT = BigInt(10000);
const CENTS_PER_DOLLAR = BigInt(100);
const TRUNCATED_WALLET = /^[1-9A-HJ-NP-Za-km-z]{4}…[1-9A-HJ-NP-Za-km-z]{4}$/;

const monthDayFormat = new Intl.DateTimeFormat("en-US", {
  day: "numeric",
  month: "short",
});

const monthDayYearFormat = new Intl.DateTimeFormat("en-US", {
  day: "numeric",
  month: "short",
  year: "numeric",
});

export function parseMicroUsdc(raw: string): bigint {
  try {
    const value = BigInt(raw);
    return value > ZERO ? value : ZERO;
  } catch {
    return ZERO;
  }
}

export function splitMicroUsdcUsd(micro: bigint): {
  fraction: string;
  whole: string;
} {
  const safeMicro = micro > ZERO ? micro : ZERO;
  const totalCents = safeMicro / MICRO_PER_CENT;
  const dollars = totalCents / CENTS_PER_DOLLAR;
  const cents = totalCents % CENTS_PER_DOLLAR;
  const wholeFormatted = dollars
    .toString()
    .replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return {
    whole: `$${wholeFormatted}`,
    fraction: `.${cents.toString().padStart(2, "0")}`,
  };
}

export function formatFriendRewardAmount(
  raw: string,
  { minimum = false }: { minimum?: boolean } = {},
): string {
  if (minimum && raw === "0") {
    return "Unverified";
  }
  const micro = parseMicroUsdc(raw);
  if (micro === ZERO) {
    return "–";
  }
  const prefix = minimum ? "≥ " : "";
  if (micro < MICRO_PER_CENT) {
    return `${prefix}<$0.01`;
  }
  const { whole, fraction } = splitMicroUsdcUsd(micro);
  return `${prefix}${whole}${fraction}`;
}

export function sumFriendEarnedMicro(friends: readonly ReferralFriend[]): {
  hasEarnings: boolean;
  hasHistoryGap: boolean;
  totalMicro: bigint;
} {
  let totalMicro = ZERO;
  let hasEarnings = false;
  let hasHistoryGap = false;
  for (const friend of friends) {
    if (!friend.earnings) continue;
    hasEarnings = true;
    totalMicro += parseMicroUsdc(friend.earnings.earned_micro_usdc);
    if (friend.earnings.has_history_gap) {
      hasHistoryGap = true;
    }
  }
  return { hasEarnings, hasHistoryGap, totalMicro };
}

export function formatJoinedDate(
  boundAt: string,
  now: Date = new Date(),
): string | null {
  const date = new Date(boundAt);
  if (Number.isNaN(date.getTime())) {
    return null;
  }
  const formatted =
    date.getFullYear() === now.getFullYear()
      ? monthDayFormat.format(date)
      : monthDayYearFormat.format(date);
  return `Joined ${formatted}`;
}

export function displayReferralLink(link: string): string {
  return link.replace(/^https?:\/\//, "");
}

export function walletLabel(friend: ReferralFriend): string {
  const label = friend.wallet_label ?? friend.label;
  return TRUNCATED_WALLET.test(label) ? label : "Wallet unavailable";
}
