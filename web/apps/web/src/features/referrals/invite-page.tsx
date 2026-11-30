"use client";

import { useState, type ReactNode } from "react";

import {
  ScrambledPopDigits,
  useBalanceVisibility,
} from "@/components/wallet-workspace/facelift/balance-visibility";
import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { MobileTabBar } from "@/components/wallet-workspace/facelift/mobile-tab-bar";
import { PaneReveal } from "@/components/wallet-workspace/facelift/pane-transitions";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import type { WorkspacePage } from "@/components/wallet-workspace/facelift/shell";
import {
  StaggerLine,
  StaggerReveal,
} from "@/components/wallet-workspace/facelift/stagger-reveal";
import { TextSwap } from "@/components/wallet-workspace/facelift/text-swap";
import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";
import {
  displayReferralLink,
  splitMicroUsdcUsd,
  sumFriendEarnedMicro,
} from "./format";
import { InvitedFriends } from "./invited-friends";
import { useInviteLink } from "./use-invite-link";

const ASSET_BASE = "/wallet-workspace/facelift";

const REFERRAL_STEPS = [
  {
    icon: `${ASSET_BASE}/referrals/step-share.svg`,
    title: "Share your referral link",
    body: "Copy your link and share it with friends.",
  },
  {
    icon: `${ASSET_BASE}/referrals/step-deposit.svg`,
    title: "Your friends deposit into Earn MAX",
    body: "They join through your link and deposit funds. Your rewards are calculated on their deposits after the entry fee.",
  },
  {
    icon: `${ASSET_BASE}/referrals/step-rewards.svg`,
    title: "Earn rewards in Earn MAX shares",
    body: "Your friends’ performance fees fund your payouts. Any unpaid rewards carry over for each friend.",
  },
] as const;

/* eslint-disable @next/next/no-img-element -- Original Loyal mascot tile illustrations at exact Figma coordinates. */
function InviteArtwork() {
  return (
    <div
      aria-hidden="true"
      className="relative h-32 w-48 shrink-0"
      data-invite-artwork
    >
      <div className="absolute top-[47.56px] left-[98.59px] flex size-[78.437px] items-center justify-center">
        <div className="relative size-[66.496px] rotate-[11.52deg] overflow-hidden rounded-[16.624px] bg-[#51b2f9]">
          <img
            alt=""
            className="absolute top-[15.05px] left-[8.312px] max-w-none"
            src={`${ASSET_BASE}/invite-mascot-blue.svg`}
          />
        </div>
      </div>
      <div className="absolute top-[44.44px] left-[15.47px] flex size-[79.478px] items-center justify-center">
        <div className="relative size-[66.5px] rotate-[-12.68deg] overflow-hidden rounded-[16.625px] bg-[#4e49ff]">
          <img
            alt=""
            className="absolute top-[11.36px] left-[8.324px] max-w-none"
            src={`${ASSET_BASE}/invite-mascot-purple.svg`}
          />
        </div>
      </div>
      <div className="absolute top-[6px] left-[60.15px] flex size-[72.449px] items-center justify-center">
        <div className="relative size-[66.5px] rotate-[5.39deg] overflow-hidden rounded-[16.625px] bg-[#ffd41b]">
          <img
            alt=""
            className="absolute top-[11.36px] left-[8.318px] max-w-none"
            src={`${ASSET_BASE}/invite-mascot-yellow.svg`}
          />
        </div>
      </div>
    </div>
  );
}
/* eslint-enable @next/next/no-img-element */

function ReferralLinkCard({
  copied,
  copy,
  error,
  link,
  retry,
}: {
  copied: boolean;
  copy: () => void;
  error: string | null;
  link: string | undefined;
  retry: () => void;
}) {
  return (
    <div className="w-full px-2 pb-2">
      <div className="flex w-full items-center overflow-clip rounded-2xl bg-accent px-4">
        <div className="flex min-w-0 flex-1 flex-col gap-0.5 py-[11px]">
          <span
            className="text-[13px] text-muted-foreground leading-4"
            id="invite-link-title"
          >
            Your referral link
          </span>
          <p
            className="truncate select-all text-[16px] text-foreground leading-5 tracking-[-0.176px]"
            data-invite-link
          >
            {link ? displayReferralLink(link) : "Link unavailable"}
          </p>
        </div>
        <div className="flex shrink-0 items-center pl-3">
          <button
            className="t-hover inline-grid min-w-16 place-items-center rounded-full bg-foreground px-4 py-2.5 text-center font-medium text-[13px] text-background leading-4 whitespace-nowrap enabled:hover:bg-foreground/90 disabled:opacity-40"
            onClick={link ? copy : retry}
            type="button"
          >
            <span
              aria-hidden="true"
              className="invisible col-start-1 row-start-1"
            >
              Copy link
            </span>
            <span
              aria-hidden="true"
              className="invisible col-start-1 row-start-1"
            >
              Try again
            </span>
            <span
              aria-hidden="true"
              className="invisible col-start-1 row-start-1"
            >
              Copied!
            </span>
            <span aria-live="polite" className="col-start-1 row-start-1">
              <TextSwap
                text={copied ? "Copied!" : link ? "Copy link" : "Try again"}
              />
            </span>
          </button>
        </div>
      </div>
      {error ? (
        <p
          className="px-4 pt-2 text-[13px] text-destructive leading-4"
          role="alert"
        >
          {error}
        </p>
      ) : null}
    </div>
  );
}

function ReferralExplainer({
  headingAs = "h2",
  headingId,
  linkSlot,
  rewardsActive,
  stagger = false,
}: {
  headingAs?: "h1" | "h2";
  headingId?: string;
  linkSlot?: ReactNode;
  rewardsActive: boolean;
  stagger?: boolean;
}) {
  const Heading = headingAs;
  const title = rewardsActive
    ? "Refer friends and earn rewards"
    : "Invite friends";
  const subtitle = rewardsActive
    ? "Earn 0.3% a year on your friends’ Earn MAX deposits after the entry fee. Get paid in Earn MAX shares."
    : "Share your link to invite someone to Loyal.";

  const headerBlock = (
    <div className="flex w-full flex-col items-center gap-5 px-6 pt-6 pb-5">
      <InviteArtwork />
      <div className="flex w-full flex-col items-center gap-3 px-4 text-center">
        <Heading
          className="font-bold text-[28px] text-foreground leading-8 uppercase"
          id={headingId}
        >
          {title}
        </Heading>
        <p className="text-balance text-[16px] text-muted-foreground leading-5">
          {subtitle}
        </p>
      </div>
    </div>
  );

  const stepsBlock = rewardsActive ? (
    <ol className="flex w-full flex-col items-start p-2">
      {REFERRAL_STEPS.map((step) => (
        <li
          className="flex w-full items-start rounded-2xl px-4"
          key={step.title}
        >
          <span className="flex shrink-0 items-start py-[9px] pr-3">
            <ThemedIcon className="size-6 text-primary" src={step.icon} />
          </span>
          <div className="flex min-w-0 flex-1 flex-col gap-0.5 py-[11px]">
            <p className="font-medium text-[16px] text-foreground leading-5">
              {step.title}
            </p>
            <p className="text-balance text-[13px] text-muted-foreground leading-4">
              {step.body}
            </p>
          </div>
        </li>
      ))}
    </ol>
  ) : null;

  if (stagger) {
    return (
      <StaggerReveal className="flex w-full flex-col items-stretch">
        <StaggerLine index={0}>{headerBlock}</StaggerLine>
        {linkSlot ? <StaggerLine index={1}>{linkSlot}</StaggerLine> : null}
        {stepsBlock ? <StaggerLine index={2}>{stepsBlock}</StaggerLine> : null}
      </StaggerReveal>
    );
  }

  return (
    <div className="flex w-full flex-col items-center">
      {headerBlock}
      {linkSlot}
      {stepsBlock}
    </div>
  );
}

export function InvitePage({
  isSettingsOpen = false,
  onOpenSettings,
  onSelectPage,
  showActivityBadge = false,
  showSettingsBadge = false,
}: {
  isSettingsOpen?: boolean;
  onOpenSettings: () => void;
  onSelectPage: (page: WorkspacePage) => void;
  showActivityBadge?: boolean;
  showSettingsBadge?: boolean;
}) {
  const { link, rewardsActive, friends, error, copied, copy, retry } =
    useInviteLink(true);
  const { isBalanceHidden } = useBalanceVisibility();
  const [isHowItWorksOpen, setIsHowItWorksOpen] = useState(false);

  useEscapeOverlay(isHowItWorksOpen, () => setIsHowItWorksOpen(false));

  const isLoading = !link && !error;
  const hasFriends = Boolean(friends && friends.length > 0);
  const totals = sumFriendEarnedMicro(friends ?? []);
  const totalEarned = splitMicroUsdcUsd(totals.totalMicro);
  const showRewardsSummary = rewardsActive || totals.hasEarnings;
  const totalPrefix =
    totals.hasHistoryGap && totals.totalMicro > BigInt(0) ? "≥ " : "";

  const mobileBar = (
    <MobileTabBar
      activeTab="invite"
      isSettingsOpen={isSettingsOpen}
      onOpenSettings={onOpenSettings}
      onSelect={onSelectPage}
      showActivityBadge={showActivityBadge}
      showReferrals
      showSettingsBadge={showSettingsBadge}
    />
  );

  if (isLoading) {
    return (
      <>
        <div className="flex h-full min-h-0 min-w-0 flex-1 gap-2 p-2 max-[795px]:gap-0 max-[795px]:p-0">
          <main
            aria-labelledby="invite-title"
            className="flex min-h-0 min-w-0 flex-1 flex-col items-center overflow-y-auto rounded-3xl bg-card max-[795px]:rounded-none"
          >
            <div
              aria-busy="true"
              className="flex w-full max-w-[400px] flex-col items-center px-6 pt-6 pb-8"
              role="status"
            >
              <span className="sr-only" id="invite-title">
                Loading Referral Program
              </span>
              <div
                aria-hidden="true"
                className="flex w-full flex-col items-center"
              >
                <div className="h-32 w-48 rounded-3xl bg-accent motion-safe:animate-pulse" />
                <div className="mt-5 h-8 w-64 rounded-lg bg-accent motion-safe:animate-pulse" />
                <div className="mt-3 h-10 w-72 rounded-lg bg-accent motion-safe:animate-pulse" />
                <div className="mt-6 h-[64px] w-full rounded-2xl bg-accent motion-safe:animate-pulse" />
                <div className="mt-4 flex w-full flex-col gap-3">
                  {[0, 1, 2].map((index) => (
                    <div
                      className="h-14 w-full rounded-2xl bg-accent motion-safe:animate-pulse"
                      key={index}
                    />
                  ))}
                </div>
              </div>
            </div>
          </main>
          <div
            aria-hidden="true"
            className="hidden h-full w-[400px] shrink-0 min-[1204px]:block"
          />
        </div>
        {mobileBar}
      </>
    );
  }

  if (!hasFriends) {
    return (
      <>
        <div className="flex h-full min-h-0 min-w-0 flex-1 gap-2 p-2 max-[795px]:gap-0 max-[795px]:p-0">
          <PaneReveal>
            <main
              aria-labelledby="invite-title"
              className="flex min-h-0 min-w-0 flex-1 flex-col items-center overflow-y-auto rounded-3xl bg-card max-[795px]:rounded-none"
            >
              <div className="flex w-full max-w-[400px] flex-1 flex-col items-start pb-6">
                <ReferralExplainer
                  headingAs="h1"
                  headingId="invite-title"
                  linkSlot={
                    <ReferralLinkCard
                      copied={copied}
                      copy={copy}
                      error={error}
                      link={link}
                      retry={retry}
                    />
                  }
                  rewardsActive={rewardsActive}
                  stagger
                />
              </div>
            </main>
          </PaneReveal>
          <div
            aria-hidden="true"
            className="hidden h-full w-[400px] shrink-0 min-[1204px]:block"
          />
        </div>
        {mobileBar}
      </>
    );
  }

  return (
    <>
      <div className="flex h-full min-h-0 min-w-0 flex-1 gap-2 p-2 max-[795px]:gap-0 max-[795px]:p-0">
        <PaneReveal>
          <main
            aria-labelledby="invite-title"
            className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto rounded-3xl bg-card max-[795px]:rounded-none"
          >
            <header className="flex w-full shrink-0 items-center p-2">
              <div className="flex min-w-0 flex-1 items-center py-2 pl-4">
                <h1
                  className="truncate whitespace-nowrap font-semibold text-[24px] text-foreground leading-7"
                  id="invite-title"
                >
                  Referral Program
                </h1>
              </div>
              <button
                aria-label="How referrals work"
                className="t-hover flex size-11 shrink-0 items-center justify-center rounded-3xl hover:bg-accent min-[1204px]:hidden"
                onClick={() => setIsHowItWorksOpen(true)}
                type="button"
              >
                <ThemedIcon
                  className="size-6 text-tertiary"
                  src={`${ASSET_BASE}/icon-circle-info.svg`}
                />
              </button>
            </header>

            <StaggerReveal className="flex w-full flex-col pb-4">
              {showRewardsSummary ? (
                <StaggerLine index={0}>
                  <div className="w-full p-2">
                    <div className="flex w-full flex-col gap-0.5 rounded-[20px] px-4 py-2">
                      <p className="whitespace-nowrap text-[16px] text-muted-foreground leading-5">
                        Total earned
                      </p>
                      <p className="whitespace-nowrap font-semibold text-[40px] text-foreground leading-[48px] tabular-nums">
                        {totals.hasEarnings ? (
                          <ScrambledPopDigits
                            isHidden={isBalanceHidden}
                            segments={[
                              { text: `${totalPrefix}${totalEarned.whole}` },
                              {
                                color: "var(--tertiary)",
                                text: totalEarned.fraction,
                              },
                            ]}
                          />
                        ) : (
                          <span className="text-tertiary">–</span>
                        )}
                      </p>
                    </div>
                  </div>
                </StaggerLine>
              ) : null}

              <StaggerLine index={1}>
                <ReferralLinkCard
                  copied={copied}
                  copy={copy}
                  error={error}
                  link={link}
                  retry={retry}
                />
              </StaggerLine>

              <StaggerLine index={2}>
                <InvitedFriends
                  friends={friends ?? []}
                  rewardsActive={rewardsActive}
                />
              </StaggerLine>
            </StaggerReveal>
          </main>
        </PaneReveal>

        <aside className="hidden h-full w-[400px] shrink-0 flex-col items-center min-[1204px]:flex">
          <div className="flex max-h-full w-full flex-col items-center overflow-y-auto rounded-3xl bg-card pb-2">
            <ReferralExplainer
              headingAs="h2"
              rewardsActive={rewardsActive}
            />
          </div>
        </aside>
      </div>

      {mobileBar}

      <SheetReveal
        isOpen={isHowItWorksOpen}
        label="How referrals work"
        onClose={() => setIsHowItWorksOpen(false)}
        scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:p-0 min-[1204px]:hidden"
        sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:h-auto max-[795px]:max-h-[90dvh] max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
      >
        <div className="relative flex min-h-0 flex-1 flex-col">
          <button
            aria-label="Close"
            className="t-hover absolute top-2 right-2 z-10 flex size-11 shrink-0 items-center justify-center rounded-full hover:bg-accent"
            onClick={() => setIsHowItWorksOpen(false)}
            type="button"
          >
            <ThemedIcon
              className="size-6 text-muted-foreground"
              src={`${ASSET_BASE}/icon-cross.svg`}
            />
          </button>
          <div className="min-h-0 flex-1 overflow-y-auto pt-2 pb-4">
            <ReferralExplainer
              headingAs="h2"
              rewardsActive={rewardsActive}
            />
          </div>
        </div>
      </SheetReveal>
    </>
  );
}
