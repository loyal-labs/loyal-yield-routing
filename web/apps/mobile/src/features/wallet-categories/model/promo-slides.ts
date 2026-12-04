export type PromoSlideId =
  | "first-deposit"
  | "referrals"
  | "autodeposit"
  | "follow-x"
  | "join-telegram";

export type PromoSlideSpec = {
  id: PromoSlideId;
  title: string;
  accessibilityLabel: string;
};

const SLIDE_FIRST_DEPOSIT: PromoSlideSpec = {
  id: "first-deposit",
  title: "Make your first\ndeposit to get started",
  accessibilityLabel: "Make your first deposit to get started",
};

const SLIDE_REFERRALS: PromoSlideSpec = {
  id: "referrals",
  title: "Refer friends\nand earn a share\nof their yield",
  accessibilityLabel: "Refer friends and earn a share of their yield",
};

const SLIDE_AUTODEPOSIT: PromoSlideSpec = {
  id: "autodeposit",
  title: "Start earning the\nmoment your money arrives",
  accessibilityLabel: "Start earning the moment your money arrives",
};

const SLIDE_FOLLOW_X: PromoSlideSpec = {
  id: "follow-x",
  title: "Follow\nLoyal on X",
  accessibilityLabel: "Follow Loyal on X",
};

const SLIDE_JOIN_TELEGRAM: PromoSlideSpec = {
  id: "join-telegram",
  title: "Join Telegram\nCommunity",
  accessibilityLabel: "Join Telegram Community",
};

export function buildPromoSlides(hasAnyFunds: boolean): PromoSlideSpec[] {
  if (!hasAnyFunds) {
    return [
      SLIDE_FIRST_DEPOSIT,
      SLIDE_REFERRALS,
      SLIDE_FOLLOW_X,
      SLIDE_JOIN_TELEGRAM,
    ];
  }
  return [
    SLIDE_REFERRALS,
    SLIDE_AUTODEPOSIT,
    SLIDE_FOLLOW_X,
    SLIDE_JOIN_TELEGRAM,
  ];
}
