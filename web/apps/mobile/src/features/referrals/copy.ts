import type { ReferralClaim } from "@loyal-labs/api";

export const REFERRAL_COPY = {
  fieldLabel: "Invite code (optional)",
  fieldPlaceholder: "Invite code",
  depositVisibility:
    "The person who invited you will see how much you deposit.",
  haveCode: "Have an invite code?",
  settingsTitle: "Have an invite code?",
  settingsApply: "Apply",
  inviteCell: "Referral Program",
  inviteCellSubtitle: "View referrals and rewards",
  yourCode: "Your code",
  yourLink: "Your referral link",
  copy: "Copy link",
  copied: "Copied!",
  share: "Share link",
  emptyState:
    "Friends who sign up with your link show up here with their status and how much they have deposited.",
  joinedAnInvite: "You joined with an invite.",
  unavailable: "Couldn’t load referrals. Try again.",
  signInRequired: "Sign in with your wallet to view your referral link and rewards.",
  signIn: "Sign in",
  retry: "Try again",
} as const;

export const REFUSAL_COPY: Record<
  NonNullable<ReferralClaim["refusal"]>,
  string
> = {
  unknown_code: "That code does not match anyone. Check it and try again.",
  own_code: "That is your own code. Share it with a friend instead.",
  already_bound: "You already joined with an invite.",
  referrer_newer: "That code belongs to someone who joined after you.",
  window_closed: "Invite codes can only be added in the first 7 days.",
};

const PT_DATE_TIME = new Intl.DateTimeFormat("en-US", {
  timeZone: "America/Los_Angeles",
  month: "short",
  day: "numeric",
  hour: "numeric",
  minute: "2-digit",
});

export function formatClosesAt(iso: string): string {
  return `You can add a code until ${PT_DATE_TIME.format(new Date(iso))} PT.`;
}
