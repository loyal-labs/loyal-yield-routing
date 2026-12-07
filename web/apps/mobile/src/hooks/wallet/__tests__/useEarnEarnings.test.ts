import { fetchEarnEarningsSnapshot } from "@/lib/solana/earn/earn-api";

import {
  clearEarnEarningsCache,
  getCachedEarnEarnings,
  refreshEarnEarningsCache,
  subscribeEarnEarningsCache,
} from "../useEarnEarnings";

jest.mock("@/lib/solana/earn/earn-api", () => ({
  fetchEarnEarningsSnapshot: jest.fn(),
}));

const mockFetchEarnEarningsSnapshot = jest.mocked(fetchEarnEarningsSnapshot);

const WALLET = "wallet-earn-1";

function earningsForDay(day: string, earnedUsd: number) {
  return {
    bars: [
      {
        apyBps: 800,
        avgPrincipalUsd: 1000,
        earnedUsd,
        endAt: `${day}T12:00:00.000Z`,
        isCurrent: true,
        label: day,
        principalAmountRaw: "1000000000",
        principalUsd: 1000,
        startAt: `${day}T00:00:00.000Z`,
      },
    ],
    currentApyBps: 800,
    lastDepositAt: "2026-06-30T12:00:00.000Z",
    lifetimeEarnedUsd: 50,
    principalAmountRaw: "1000000000",
    principalUsd: 1000,
    rangeEarnedUsd: 10,
    sinceLastDepositEarnedUsd: 50,
    todayEarnedUsd: earnedUsd,
  };
}

describe("Earn earnings cache stale revalidation", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearEarnEarningsCache();
  });

  it("revalidates stale responses immediately and pushes fresh updates to mounted charts", async () => {
    const staleNov3 = earningsForDay("2026-11-03", 0.2);
    const freshDec7 = earningsForDay("2026-12-07", 0.25);

    mockFetchEarnEarningsSnapshot
      .mockResolvedValueOnce({
        earnings: staleNov3,
        freshness: "stale",
        generatedAt: "2026-11-03T12:00:00.000Z",
      })
      .mockResolvedValueOnce({
        earnings: freshDec7,
        freshness: "fresh",
        generatedAt: "2026-12-07T10:15:00.000Z",
      });

    await refreshEarnEarningsCache(WALLET);
    expect(getCachedEarnEarnings(WALLET)).toMatchObject({
      earnings: staleNov3,
      freshness: "stale",
      status: "ready",
    });

    const listener = jest.fn();
    const unsubscribe = subscribeEarnEarningsCache(listener);
    try {
      // Must NOT skip refresh within the 60s window while cached data is stale,
      // and must push the fresh update into mounted charts without notify: true.
      await refreshEarnEarningsCache(WALLET);
      expect(mockFetchEarnEarningsSnapshot).toHaveBeenCalledTimes(2);
      expect(listener).toHaveBeenCalledTimes(1);
      expect(getCachedEarnEarnings(WALLET)).toMatchObject({
        earnings: freshDec7,
        freshness: "fresh",
        status: "ready",
      });

      // Once fresh, another silent refresh inside 60s is suppressed.
      await refreshEarnEarningsCache(WALLET);
      expect(mockFetchEarnEarningsSnapshot).toHaveBeenCalledTimes(2);
    } finally {
      unsubscribe();
    }
  });

  it("pushes updates across calendar day rollover even on silent background refreshes", async () => {
    const dec6 = earningsForDay("2026-12-06", 0.2);
    const dec7 = earningsForDay("2026-12-07", 0.22);

    mockFetchEarnEarningsSnapshot
      .mockResolvedValueOnce({
        earnings: dec6,
        freshness: "fresh",
        generatedAt: "2026-12-06T23:59:00.000Z",
      })
      .mockResolvedValueOnce({
        earnings: dec7,
        freshness: "fresh",
        generatedAt: "2026-12-07T00:02:00.000Z",
      });

    const nowSpy = jest.spyOn(Date, "now");
    try {
      nowSpy.mockReturnValue(1_000_000);
      await refreshEarnEarningsCache(WALLET);

      const listener = jest.fn();
      const unsubscribe = subscribeEarnEarningsCache(listener);
      try {
        nowSpy.mockReturnValue(1_070_000);
        await refreshEarnEarningsCache(WALLET);
        expect(mockFetchEarnEarningsSnapshot).toHaveBeenCalledTimes(2);
        expect(listener).toHaveBeenCalledTimes(1);
        expect(getCachedEarnEarnings(WALLET)?.earnings).toBe(dec7);
      } finally {
        unsubscribe();
      }
    } finally {
      nowSpy.mockRestore();
    }
  });
});
