import type { EarnEarningsBar } from "@/lib/solana/earn/earn-api";

/**
 * Derive per-day bar values for the 30-day Earn chart.
 *
 * Each historical bar renders its server-computed daily earned amount. The
 * current (in-progress) day bar uses the server's `todayEarnedUsd` floor so it
 * matches web (`deriveEarnEarningsDisplayAmounts`) without folding earnings
 * from before the 30-day window into today.
 */
export function buildDailyEarnedValues(
  bars: EarnEarningsBar[],
  todayEarnedUsd: number
): number[] {
  const safeToday = Number.isFinite(todayEarnedUsd)
    ? Math.max(0, todayEarnedUsd)
    : 0;
  return bars.map((bar) =>
    bar.isCurrent
      ? Math.max(0, bar.earnedUsd, safeToday)
      : Math.max(0, bar.earnedUsd)
  );
}

/**
 * Prefer the server snapshot's `generatedAt` timestamp as the live odometer
 * accrual anchor (matching web), falling back to client `fetchedAtMs`.
 */
export function resolveLiveAnchorMs(
  generatedAt: string | null | undefined,
  fetchedAtMs: number | null
): number | null {
  if (generatedAt) {
    const parsed = Date.parse(generatedAt);
    if (Number.isFinite(parsed)) {
      return parsed;
    }
  }
  return fetchedAtMs;
}

/**
 * Build descending place-value factors for the whole-dollar digits of the live
 * odometer (e.g. 2 digits -> `[10 * wholeFactor, wholeFactor]`).
 */
export function wholeDigitFactors(
  wholeDigits: number,
  wholeFactor: number
): number[] {
  const count = Math.max(1, Math.floor(wholeDigits));
  const factors: number[] = [];
  for (let i = count - 1; i >= 0; i -= 1) {
    factors.push(wholeFactor * 10 ** i);
  }
  return factors;
}
