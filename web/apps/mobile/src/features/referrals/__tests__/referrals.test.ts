import type { ReferralFriend } from "@loyal-labs/api";

import {
  REFERRAL_AVATAR_COUNT,
  referralAvatarComponent,
  referralAvatarIndex,
} from "../avatars";
import { referralsEnabled } from "../enabled";
import {
  displayReferralLink,
  formatFriendRewardAmount,
  formatJoinedDate,
  splitMicroUsdcUsd,
  sumFriendEarnedMicro,
  walletLabel,
} from "../format";

const baseFriend: ReferralFriend = {
  bound_at: "2026-11-19T12:00:00Z",
  deposited_micro: 5_000_000_000,
  label: "f…@example.invalid",
  status: "deposited",
  wallet_label: "3vKk…T6XP",
};

describe("mobile referrals", () => {
  test("referrals are enabled by default", () => {
    expect(referralsEnabled()).toBe(true);
  });

  test("walletLabel prefers shortened wallet and hides emails", () => {
    expect(walletLabel(baseFriend)).toBe("3vKk…T6XP");
    expect(
      walletLabel({
        ...baseFriend,
        wallet_label: "",
        label: "user@example.com",
      }),
    ).toBe("Wallet unavailable");
  });

  test("formats USD totals, reward cells, dates, and display links", () => {
    expect(splitMicroUsdcUsd(BigInt(122_670_000))).toEqual({
      whole: "$122",
      fraction: ".67",
    });
    expect(splitMicroUsdcUsd(BigInt(1_234_569_999))).toEqual({
      whole: "$1,234",
      fraction: ".56",
    });
    expect(formatFriendRewardAmount("0")).toBe("–");
    expect(formatFriendRewardAmount("4500")).toBe("<$0.01");
    expect(formatFriendRewardAmount("16750000")).toBe("$16.75");
    expect(
      formatFriendRewardAmount("0", { minimum: true }),
    ).toBe("Unverified");
    expect(
      formatFriendRewardAmount("6500000", { minimum: true }),
    ).toBe("≥ $6.50");
    expect(displayReferralLink("https://askloyal.com/i/4TV6WE7")).toBe(
      "askloyal.com/i/4TV6WE7",
    );
    expect(
      formatJoinedDate(
        "2026-11-12T12:00:00Z",
        new Date("2026-11-30T12:00:00Z"),
      ),
    ).toBe("Joined Nov 12");
    expect(
      formatJoinedDate(
        "2025-11-12T12:00:00Z",
        new Date("2026-11-30T12:00:00Z"),
      ),
    ).toBe("Joined Nov 12, 2025");
  });

  test("sums friend earned micro USDC and detects history gaps", () => {
    const totals = sumFriendEarnedMicro([
      {
        ...baseFriend,
        earnings: {
          earned_micro_usdc: "46000000",
          paid_micro_usdc: "29250000",
          outstanding_micro_usdc: "16750000",
          through: baseFriend.bound_at,
        },
      },
      {
        ...baseFriend,
        wallet_label: "2Lzb…UQUu",
        earnings: {
          earned_micro_usdc: "76670000",
          paid_micro_usdc: "50000000",
          outstanding_micro_usdc: "26670000",
          has_history_gap: true,
          through: baseFriend.bound_at,
        },
      },
    ]);
    expect(totals).toEqual({
      hasEarnings: true,
      hasHistoryGap: true,
      totalMicro: BigInt(122_670_000),
    });
  });

  test("deterministic avatar assignment spreads uniformly across all 24 avatars", () => {
    expect(REFERRAL_AVATAR_COUNT).toBe(24);
    const seed = "3vKk…T6XP:2026-11-19T12:00:00Z";
    const first = referralAvatarIndex(seed);
    expect(referralAvatarIndex(seed)).toBe(first);
    expect(referralAvatarComponent(seed)).toBeDefined();

    const seen = new Set<number>();
    for (let i = 0; i < 64; i += 1) {
      const idx = referralAvatarIndex(
        `w${i}Aa…Zz${i}:2026-11-${String((i % 28) + 1).padStart(2, "0")}T00:00:00Z`,
      );
      expect(idx).toBeGreaterThanOrEqual(0);
      expect(idx).toBeLessThan(REFERRAL_AVATAR_COUNT);
      seen.add(idx);
    }
    expect(seen.size).toBeGreaterThanOrEqual(16);
  });
});
