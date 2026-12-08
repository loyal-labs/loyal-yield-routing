import { useEffect, useRef, useState } from "react";

import {
  fetchEarnEarningsSnapshot,
  type EarnEarningsFreshness,
  type EarnEarningsResponse,
} from "@/lib/solana/earn/earn-api";

export type EarnEarningsStatus = "loading" | "ready" | "unavailable";

type CachedEarnings = {
  earnings: EarnEarningsResponse | null;
  fetchedAtMs: number;
  freshness: EarnEarningsFreshness | null;
  generatedAt: string | null;
  status: Exclude<EarnEarningsStatus, "loading">;
};

let cacheAddress: string | null = null;
let cached: CachedEarnings | null = null;
let inFlight: { address: string; promise: Promise<boolean> } | null = null;
const pushListeners = new Set<() => void>();

const BACKGROUND_MAX_AGE_MS = 60_000;
const STALE_RETRY_DELAYS_MS = [5_000, 5_000, 10_000, 15_000, 30_000, 60_000];

function latestBarStart(earnings: EarnEarningsResponse | null): string | null {
  const bars = earnings?.bars;
  if (!bars || bars.length === 0) {
    return null;
  }
  return bars[bars.length - 1]?.startAt ?? null;
}

function notifyPushListeners() {
  for (const listener of pushListeners) {
    listener();
  }
}

function shouldPushUpdate(
  prev: CachedEarnings | null,
  next: CachedEarnings,
): boolean {
  if (!prev || prev.status !== "ready") {
    return true;
  }
  if (prev.freshness !== next.freshness) {
    return true;
  }
  if (next.freshness === "stale" && prev.generatedAt !== next.generatedAt) {
    return true;
  }
  return latestBarStart(prev.earnings) !== latestBarStart(next.earnings);
}

function fetchIntoCache(walletAddress: string): Promise<boolean> {
  if (inFlight?.address === walletAddress) {
    return inFlight.promise;
  }
  const entry: { address: string; promise: Promise<boolean> } = {
    address: walletAddress,
    promise: Promise.resolve(false),
  };
  entry.promise = (async () => {
    const prev = cacheAddress === walletAddress ? cached : null;
    try {
      const res = await fetchEarnEarningsSnapshot(walletAddress);
      const next: CachedEarnings = {
        earnings: res.earnings,
        fetchedAtMs: Date.now(),
        freshness: res.freshness,
        generatedAt: res.generatedAt,
        status: "ready",
      };
      cacheAddress = walletAddress;
      cached = next;
      if (shouldPushUpdate(prev, next)) {
        notifyPushListeners();
        return true;
      }
      return false;
    } catch (error) {
      console.error("Failed to fetch Earn earnings", error);
      if (cacheAddress !== walletAddress || cached?.status !== "ready") {
        cacheAddress = walletAddress;
        cached = {
          earnings: null,
          fetchedAtMs: Date.now(),
          freshness: null,
          generatedAt: null,
          status: "unavailable",
        };
      }
      return false;
    } finally {
      if (inFlight === entry) {
        inFlight = null;
      }
    }
  })();
  inFlight = entry;
  return entry.promise;
}

// Refreshes the cache. Silent by default when fresh data already covers the
// current day (mounted charts keep their live odometer anchor); pushes into
// mounted charts whenever a stale/unavailable snapshot resolves, the day rolls
// over, or `notify: true` is passed after a balance change.
export async function refreshEarnEarningsCache(
  walletAddress: string,
  { notify = false }: { notify?: boolean } = {},
): Promise<void> {
  const fresh =
    cacheAddress === walletAddress &&
    cached !== null &&
    cached.status === "ready" &&
    cached.freshness === "fresh" &&
    Date.now() - cached.fetchedAtMs < BACKGROUND_MAX_AGE_MS;
  if (!notify && fresh) {
    return;
  }
  const pushed = await fetchIntoCache(walletAddress);
  if (notify && !pushed) {
    notifyPushListeners();
  }
}

export function clearEarnEarningsCache(): void {
  cacheAddress = null;
  cached = null;
  inFlight = null;
}

export function getCachedEarnEarnings(
  walletAddress: string | null,
): EarnEarningsSnapshot | null {
  if (!walletAddress || cacheAddress !== walletAddress || !cached) {
    return null;
  }
  return snapshotFromCache(cached);
}

export function subscribeEarnEarningsCache(listener: () => void): () => void {
  pushListeners.add(listener);
  return () => {
    pushListeners.delete(listener);
  };
}

type EarnEarningsSnapshot = {
  earnings: EarnEarningsResponse | null;
  fetchedAtMs: number | null;
  freshness: EarnEarningsFreshness | null;
  generatedAt: string | null;
  status: EarnEarningsStatus;
};

const LOADING: EarnEarningsSnapshot = {
  earnings: null,
  fetchedAtMs: null,
  freshness: null,
  generatedAt: null,
  status: "loading",
};

function snapshotFromCache(entry: CachedEarnings): EarnEarningsSnapshot {
  return {
    earnings: entry.earnings,
    fetchedAtMs: entry.fetchedAtMs,
    freshness: entry.freshness,
    generatedAt: entry.generatedAt,
    status: entry.status,
  };
}

export function useEarnEarnings(walletAddress: string | null) {
  const [snapshot, setSnapshot] = useState<EarnEarningsSnapshot>(() =>
    walletAddress && cacheAddress === walletAddress && cached
      ? snapshotFromCache(cached)
      : LOADING,
  );
  const staleRetryAttemptRef = useRef(0);
  const lastStaleGeneratedAtRef = useRef<string | null>(null);

  useEffect(() => {
    staleRetryAttemptRef.current = 0;
    lastStaleGeneratedAtRef.current = null;
    if (!walletAddress) {
      setSnapshot(LOADING);
      return;
    }
    let alive = true;
    const syncFromCache = () => {
      if (!alive || cacheAddress !== walletAddress || !cached) {
        return;
      }
      const next = snapshotFromCache(cached);
      setSnapshot((prev) =>
        prev.earnings === next.earnings &&
        prev.fetchedAtMs === next.fetchedAtMs &&
        prev.freshness === next.freshness &&
        prev.generatedAt === next.generatedAt &&
        prev.status === next.status
          ? prev
          : next,
      );
    };
    if (cacheAddress === walletAddress && cached) {
      syncFromCache();
    } else {
      void fetchIntoCache(walletAddress).then(syncFromCache);
    }
    pushListeners.add(syncFromCache);
    return () => {
      alive = false;
      pushListeners.delete(syncFromCache);
    };
  }, [walletAddress]);

  useEffect(() => {
    if (
      !walletAddress ||
      snapshot.status !== "ready" ||
      snapshot.freshness !== "stale"
    ) {
      staleRetryAttemptRef.current = 0;
      lastStaleGeneratedAtRef.current = null;
      return;
    }
    const generatedAt =
      cacheAddress === walletAddress ? (cached?.generatedAt ?? null) : null;
    if (generatedAt !== lastStaleGeneratedAtRef.current) {
      staleRetryAttemptRef.current = 0;
      lastStaleGeneratedAtRef.current = generatedAt;
    }
    let alive = true;
    let timer: ReturnType<typeof setTimeout> | null = null;

    const scheduleRetry = () => {
      if (!alive) {
        return;
      }
      const attempt = staleRetryAttemptRef.current;
      const baseDelay =
        STALE_RETRY_DELAYS_MS[
          Math.min(attempt, STALE_RETRY_DELAYS_MS.length - 1)
        ];
      const elapsed =
        attempt === 0 && snapshot.fetchedAtMs !== null
          ? Math.max(0, Date.now() - snapshot.fetchedAtMs)
          : 0;
      const delay = Math.max(0, baseDelay - elapsed);
      timer = setTimeout(() => {
        if (!alive) {
          return;
        }
        staleRetryAttemptRef.current += 1;
        void fetchIntoCache(walletAddress).then(() => {
          if (!alive || cacheAddress !== walletAddress || !cached) {
            return;
          }
          if (cached.status === "ready" && cached.freshness === "stale") {
            if (cached.generatedAt !== lastStaleGeneratedAtRef.current) {
              staleRetryAttemptRef.current = 0;
              lastStaleGeneratedAtRef.current = cached.generatedAt;
            }
            scheduleRetry();
          }
        });
      }, delay);
    };

    scheduleRetry();
    return () => {
      alive = false;
      if (timer !== null) {
        clearTimeout(timer);
      }
    };
  }, [walletAddress, snapshot.status, snapshot.freshness, snapshot.fetchedAtMs]);

  return snapshot;
}
