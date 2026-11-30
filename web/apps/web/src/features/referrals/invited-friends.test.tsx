import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import type { ReferralFriend } from "@loyal-labs/api";

import {
  REFERRAL_AVATAR_COUNT,
  referralAvatarIndex,
  referralAvatarSrc,
} from "./avatars";
import {
  displayReferralLink,
  formatFriendRewardAmount,
  formatJoinedDate,
  splitMicroUsdcUsd,
  sumFriendEarnedMicro,
} from "./format";
import { InvitedFriends } from "./invited-friends";

const friend: ReferralFriend = {
  bound_at: "2026-11-19T12:00:00Z",
  deposited_micro: 5000000000,
  label: "f…@example.invalid",
  status: "deposited",
  wallet_label: "3vKk…T6XP",
};

test("a partially paid referral shows pending, received, join date, and a random avatar", () => {
  const earnings = {
    earned_micro_usdc: "15000000",
    paid_micro_usdc: "9000000",
    outstanding_micro_usdc: "6000000",
    through: friend.bound_at,
  };
  const render = (row: ReferralFriend) =>
    renderToStaticMarkup(<InvitedFriends friends={[row]} rewardsActive />);

  const html = render({ ...friend, earnings });
  expect(html).toContain(friend.wallet_label);
  expect(html).not.toContain(friend.label);
  expect(html).toContain("Invited friends");
  expect(html).toContain("· 1");
  expect(html).toContain("Joined Nov 19");
  expect(html).toContain("Pending: </span>");
  expect(html).toContain("$6.00");
  expect(html).toContain("Received: </span>");
  expect(html).toContain("$9.00");
  expect(html).toMatch(
    /\/wallet-workspace\/facelift\/referrals\/avatars\/avatar-(0[1-9]|1\d|2[0-4])\.svg/
  );

  expect(render(friend)).toContain("Referral earnings are unavailable.");

  const paidInFull = render({
    ...friend,
    earnings: {
      ...earnings,
      paid_micro_usdc: "15000000",
      outstanding_micro_usdc: "0",
    },
  });
  expect(paidInFull).toContain("–");
  expect(paidInFull).toContain("$15.00");

  const incomplete = render({
    ...friend,
    earnings: {
      ...earnings,
      has_history_gap: true,
      earned_micro_usdc: "9000000",
      outstanding_micro_usdc: "0",
    },
  });
  expect(incomplete).toContain("Unverified");
  expect(incomplete).toContain("verified minimums");

  const incompleteNonZero = render({
    ...friend,
    earnings: {
      ...earnings,
      has_history_gap: true,
      outstanding_micro_usdc: "6500000",
    },
  });
  expect(incompleteNonZero).toContain("≥ $6.50");
});

test("before reward launch the signup list shows the wallet without promising rewards", () => {
  const html = renderToStaticMarkup(
    <InvitedFriends friends={[friend]} rewardsActive={false} />
  );
  expect(html).toContain(friend.wallet_label);
  expect(html).not.toContain("Pending");
  expect(html).not.toContain("Received");
  expect(html).not.toContain("earnings are unavailable");
});

test("avatar assignment is deterministic per friend and spreads across the 24 Figma avatars", () => {
  const first = referralAvatarSrc("3vKk…T6XP:2026-11-19T12:00:00Z");
  const repeat = referralAvatarSrc("3vKk…T6XP:2026-11-19T12:00:00Z");
  expect(first).toBe(repeat);

  const seen = new Set<number>();
  for (let i = 0; i < 64; i += 1) {
    const idx = referralAvatarIndex(`w${i}Aa…Zz${i}:2026-11-${String((i % 28) + 1).padStart(2, "0")}T00:00:00Z`);
    expect(idx).toBeGreaterThanOrEqual(0);
    expect(idx).toBeLessThan(REFERRAL_AVATAR_COUNT);
    seen.add(idx);
  }
  expect(seen.size).toBeGreaterThanOrEqual(16);
});

test("referral formatting helpers handle USD splitting, sub-cent amounts, dates, and link display", () => {
  expect(splitMicroUsdcUsd(BigInt(122_660_000))).toEqual({
    whole: "$122",
    fraction: ".66",
  });
  expect(splitMicroUsdcUsd(BigInt(1_234_569_999))).toEqual({
    whole: "$1,234",
    fraction: ".56",
  });
  expect(formatFriendRewardAmount("0")).toBe("–");
  expect(formatFriendRewardAmount("4500")).toBe("<$0.01");
  expect(formatFriendRewardAmount("16750000")).toBe("$16.75");
  expect(displayReferralLink("https://app.askloyal.com/invite/7Kp9Xm2Q")).toBe(
    "app.askloyal.com/invite/7Kp9Xm2Q"
  );
  expect(
    formatJoinedDate("2026-11-12T12:00:00Z", new Date("2026-11-30T12:00:00Z"))
  ).toBe("Joined Nov 12");
  expect(
    formatJoinedDate("2025-11-12T12:00:00Z", new Date("2026-11-30T12:00:00Z"))
  ).toBe("Joined Nov 12, 2025");

  const totals = sumFriendEarnedMicro([
    {
      ...friend,
      earnings: {
        earned_micro_usdc: "46000000",
        paid_micro_usdc: "29250000",
        outstanding_micro_usdc: "16750000",
        through: friend.bound_at,
      },
    },
    {
      ...friend,
      wallet_label: "2Lzb…UQUu",
      earnings: {
        earned_micro_usdc: "76660000",
        paid_micro_usdc: "50000000",
        outstanding_micro_usdc: "26660000",
        through: friend.bound_at,
      },
    },
  ]);
  expect(totals).toEqual({
    hasEarnings: true,
    hasHistoryGap: false,
    totalMicro: BigInt(122_660_000),
  });
});
