import type { EarnEarningsBar } from "@/lib/solana/earn/earn-api";

import {
  buildDailyEarnedValues,
  resolveLiveAnchorMs,
  wholeDigitFactors,
} from "../earnChartModel";

function bar(day: string, earnedUsd: number, isCurrent = false): EarnEarningsBar {
  return {
    apyBps: 400,
    avgPrincipalUsd: 1000,
    earnedUsd,
    endAt: `${day}T21:00:00.000Z`,
    isCurrent,
    label: day,
    principalAmountRaw: "1000000000",
    principalUsd: 1000,
    startAt: `${day}T21:00:00.000Z`,
  };
}

describe("earnChartModel", () => {
  it("uses todayEarnedUsd for the current bar instead of dumping pre-30d earnings into today", () => {
    // Mirrors J4dwgp9a on Dec 8: lastDepositAt was 33 days earlier (Nov 5), so
    // sinceLastDepositEarnedUsd ($165.45) exceeded the 30-day bar sum ($147.54)
    // by $17.91, which previously inflated today's $1.10 bar to $19.01.
    const bars: EarnEarningsBar[] = [
      bar("2026-12-05", 2.677005),
      bar("2026-12-06", 2.970041),
      bar("2026-12-07", 2.792229),
      bar("2026-12-08", 1.101722, true),
    ];

    expect(buildDailyEarnedValues(bars, 1.101722)).toEqual([
      2.677005,
      2.970041,
      2.792229,
      1.101722,
    ]);
  });

  it("preserves small daily earnings accurately for small balances", () => {
    // Mirrors HfWgk8cc on Dec 8: server today is $0.000314 while
    // sinceLastDepositEarnedUsd ($0.022242) exceeded the 29-day sum ($0.020366).
    const bars: EarnEarningsBar[] = [
      bar("2026-12-06", 0.000741),
      bar("2026-12-07", 0.000716),
      bar("2026-12-08", 0.000314, true),
    ];

    expect(buildDailyEarnedValues(bars, 0.000314)).toEqual([
      0.000741,
      0.000716,
      0.000314,
    ]);
  });

  it("floors current bar to todayEarnedUsd and clamps negative/non-finite inputs to zero", () => {
    const bars: EarnEarningsBar[] = [
      bar("2026-12-07", -0.01),
      bar("2026-12-08", 0.05, true),
    ];

    expect(buildDailyEarnedValues(bars, 0.06)).toEqual([0, 0.06]);
    expect(buildDailyEarnedValues(bars, Number.NaN)).toEqual([0, 0.05]);
  });

  it("prefers server generatedAt for live odometer anchoring and falls back to fetchedAtMs", () => {
    expect(resolveLiveAnchorMs("2026-12-08T09:23:33.730Z", 1234)).toBe(
      Date.parse("2026-12-08T09:23:33.730Z")
    );
    expect(resolveLiveAnchorMs("not-a-date", 1234)).toBe(1234);
    expect(resolveLiveAnchorMs(null, 1234)).toBe(1234);
    expect(resolveLiveAnchorMs(undefined, null)).toBeNull();
  });

  it("builds whole-dollar digit factors without modulo-10 truncation", () => {
    const WHOLE_FACTOR = 100_000;
    expect(wholeDigitFactors(1, WHOLE_FACTOR)).toEqual([100_000]);
    expect(wholeDigitFactors(2, WHOLE_FACTOR)).toEqual([1_000_000, 100_000]);
    expect(wholeDigitFactors(3, WHOLE_FACTOR)).toEqual([
      10_000_000,
      1_000_000,
      100_000,
    ]);
    expect(wholeDigitFactors(0, WHOLE_FACTOR)).toEqual([100_000]);
  });
});
