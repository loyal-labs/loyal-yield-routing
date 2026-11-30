"use client";

import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";

const ASSET_BASE = "/wallet-workspace/facelift";

// Mobile-only bottom tab bar (Figma 6652:55181): Referrals · Quests · Wallet · Activity · Settings.
// Earn, Earn MAX, and Assets are subscreens behind the home's product cards, not tabs. Input screens
// (deposit/withdraw/autodeposit, send/swap) hide the bar under the keyboard.
export function MobileTabBar({
  activeTab,
  isSettingsOpen = false,
  onOpenSettings,
  onSelect,
  showActivityBadge = false,
  showReferrals = true,
  showSettingsBadge = false,
}: {
  activeTab: "activity" | "invite" | "wallet" | "quests";
  isSettingsOpen?: boolean;
  onOpenSettings: () => void;
  onSelect: (tab: "activity" | "invite" | "wallet") => void;
  showActivityBadge?: boolean;
  showReferrals?: boolean;
  showSettingsBadge?: boolean;
}) {
  return (
    <nav
      aria-label="Primary navigation"
      className="cherry-mobile-tab-bar w-full shrink-0 bg-card px-4 pb-[max(0.5rem,env(safe-area-inset-bottom,0px))] min-[796px]:hidden"
    >
      <div className="flex w-full items-center gap-4">
        {showReferrals ? (
          <button
            aria-current={
              !isSettingsOpen && activeTab === "invite" ? "page" : undefined
            }
            aria-label="Referral Program"
            className="t-hover flex flex-1 items-center justify-center rounded-2xl py-4"
            onClick={() => onSelect("invite")}
            type="button"
          >
            <ThemedIcon
              className={`size-7 ${
                !isSettingsOpen && activeTab === "invite"
                  ? "text-foreground"
                  : "text-tertiary"
              }`}
              src={`${ASSET_BASE}/icon-tab-referrals.svg`}
            />
          </button>
        ) : null}
        <button
          aria-label="Quests — Coming soon"
          className="flex flex-1 cursor-default items-center justify-center py-4 text-tertiary"
          disabled
          title="Quests — Coming soon"
          type="button"
        >
          <ThemedIcon className="size-7" src={`${ASSET_BASE}/icon-bone.svg`} />
        </button>
        <button
          aria-current={
            !isSettingsOpen && activeTab === "wallet" ? "page" : undefined
          }
          aria-label="Wallet"
          className="t-hover flex flex-1 items-center justify-center rounded-2xl py-4"
          onClick={() => onSelect("wallet")}
          type="button"
        >
          <ThemedIcon
            className={`size-7 ${
              !isSettingsOpen && activeTab === "wallet"
                ? "text-foreground"
                : "text-tertiary"
            }`}
            src={`${ASSET_BASE}/icon-tab-wallet.svg`}
          />
        </button>
        <button
          aria-current={
            !isSettingsOpen && activeTab === "activity" ? "page" : undefined
          }
          aria-label="Activity"
          className="t-hover flex flex-1 items-center justify-center rounded-2xl py-4"
          onClick={() => onSelect("activity")}
          type="button"
        >
          <span className="relative">
            <ThemedIcon
              className={`size-7 ${
                !isSettingsOpen && activeTab === "activity"
                  ? "text-foreground"
                  : "text-tertiary"
              }`}
              src={`${ASSET_BASE}/icon-clock-history.svg`}
            />
            <span
              className="t-badge t-badge-tab"
              data-open={showActivityBadge ? "true" : "false"}
            >
              <span className="t-badge-dot size-1.5 rounded-full bg-primary" />
            </span>
          </span>
        </button>
        <button
          aria-label="Settings"
          aria-pressed={isSettingsOpen}
          className="t-hover flex flex-1 items-center justify-center rounded-2xl py-4"
          onClick={onOpenSettings}
          type="button"
        >
          <span className="relative">
            <ThemedIcon
              className={`size-7 ${
                isSettingsOpen ? "text-foreground" : "text-tertiary"
              }`}
              src={`${ASSET_BASE}/icon-tab-gear.svg`}
            />
            <span
              className="t-badge t-badge-tab"
              data-open={showSettingsBadge ? "true" : "false"}
            >
              <span className="t-badge-dot size-1.5 rounded-full bg-primary" />
            </span>
          </span>
        </button>
      </div>
    </nav>
  );
}
