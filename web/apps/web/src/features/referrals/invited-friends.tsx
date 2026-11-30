"use client";

import type { ReferralFriend } from "@loyal-labs/api";

import {
  ScrambleText,
  useBalanceVisibility,
} from "@/components/wallet-workspace/facelift/balance-visibility";
import { referralAvatarSrc } from "./avatars";
import { formatFriendRewardAmount, formatJoinedDate } from "./format";

const truncatedWallet = /^[1-9A-HJ-NP-Za-km-z]{4}…[1-9A-HJ-NP-Za-km-z]{4}$/;

function walletLabel(friend: ReferralFriend) {
  const label = friend.wallet_label ?? friend.label;
  return truncatedWallet.test(label) ? label : "Wallet unavailable";
}

const RIGHT_COLUMNS_CLASS =
  "flex shrink-0 items-center sm:min-w-0 sm:flex-1";
const REWARD_COL_CLASS =
  "w-[76px] pl-2 text-right sm:w-auto sm:min-w-0 sm:flex-1 sm:pl-3";

export function InvitedFriends({
  friends,
  rewardsActive,
}: {
  friends: ReferralFriend[];
  rewardsActive: boolean;
}) {
  const { isBalanceHidden } = useBalanceVisibility();
  const hasEarnings = friends.some((friend) => friend.earnings);
  const hasHistoryGap = friends.some((friend) => friend.earnings?.has_history_gap);
  const showRewards = rewardsActive || hasEarnings;

  return (
    <section
      aria-labelledby="invited-friends-title"
      className="flex w-full flex-col p-2"
    >
      <div className="flex w-full items-end px-4 pt-1">
        <div className="min-w-0 flex-1 pt-3 pb-2">
          <h2
            className="font-medium text-[16px] text-foreground leading-5"
            id="invited-friends-title"
          >
            Invited friends
            <span className="text-tertiary">{` · ${friends.length}`}</span>
          </h2>
        </div>
        {showRewards ? (
          <div aria-hidden="true" className={RIGHT_COLUMNS_CLASS}>
            <span
              className={`${REWARD_COL_CLASS} pt-[15px] pb-2 font-medium text-[13px] text-muted-foreground leading-4 whitespace-nowrap`}
            >
              Pending
            </span>
            <span
              className={`${REWARD_COL_CLASS} pt-[15px] pb-2 font-medium text-[13px] text-muted-foreground leading-4 whitespace-nowrap`}
            >
              Received
            </span>
          </div>
        ) : null}
      </div>

      {showRewards && !hasEarnings ? (
        <p className="px-4 pb-2 text-[13px] text-muted-foreground leading-4">
          Referral earnings are unavailable.
        </p>
      ) : null}

      <ul className="flex w-full flex-col">
        {friends.map((friend, index) => {
          const wallet = walletLabel(friend);
          const joined = formatJoinedDate(friend.bound_at);
          const earnings = friend.earnings;
          const pendingText = earnings
            ? formatFriendRewardAmount(earnings.outstanding_micro_usdc, {
                minimum: Boolean(earnings.has_history_gap),
              })
            : "–";
          const receivedText = earnings
            ? formatFriendRewardAmount(earnings.paid_micro_usdc)
            : "–";
          const avatarSrc = referralAvatarSrc(`${wallet}:${friend.bound_at}`);

          return (
            <li
              className="t-hover flex w-full items-center rounded-2xl px-4 hover:bg-accent"
              key={`${friend.bound_at}:${wallet}:${index}`}
            >
              <div className="flex min-w-0 flex-1 items-center">
                <span className="flex shrink-0 items-center py-2 pr-3">
                  {/* eslint-disable-next-line @next/next/no-img-element */}
                  <img
                    alt=""
                    aria-hidden="true"
                    className="size-11 shrink-0 rounded-[11px]"
                    src={avatarSrc}
                  />
                </span>
                <div className="flex min-w-0 flex-1 flex-col gap-0.5 py-[11px]">
                  <span className="truncate font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
                    {wallet}
                  </span>
                  {joined ? (
                    <time
                      className="truncate text-[13px] text-muted-foreground leading-4 tracking-[-0.143px]"
                      dateTime={friend.bound_at}
                    >
                      {joined}
                    </time>
                  ) : null}
                </div>
              </div>

              {showRewards ? (
                <div className={RIGHT_COLUMNS_CLASS}>
                  <div className={`${REWARD_COL_CLASS} py-[11px]`}>
                    <span className="sr-only">Pending: </span>
                    <span className="text-[16px] text-muted-foreground leading-5 tracking-[-0.176px] tabular-nums">
                      {pendingText === "–" || pendingText === "Unverified" ? (
                        pendingText
                      ) : (
                        <ScrambleText
                          isHidden={isBalanceHidden}
                          text={pendingText}
                        />
                      )}
                    </span>
                  </div>
                  <div className={`${REWARD_COL_CLASS} py-[11px]`}>
                    <span className="sr-only">Received: </span>
                    <span
                      className={`text-[16px] leading-5 tracking-[-0.176px] tabular-nums ${
                        receivedText === "–"
                          ? "text-muted-foreground"
                          : "font-medium text-foreground"
                      }`}
                    >
                      {receivedText === "–" ? (
                        receivedText
                      ) : (
                        <ScrambleText
                          isHidden={isBalanceHidden}
                          text={receivedText}
                        />
                      )}
                    </span>
                  </div>
                </div>
              ) : null}
            </li>
          );
        })}
      </ul>

      {hasHistoryGap ? (
        <p className="px-4 pt-2 pb-1 text-[13px] text-muted-foreground leading-4">
          Some deposit history is missing. Pending shows verified minimums.
        </p>
      ) : null}
    </section>
  );
}
