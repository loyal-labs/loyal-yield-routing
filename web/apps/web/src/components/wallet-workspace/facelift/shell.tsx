"use client";

import { usePathname, useRouter } from "next/navigation";
import { Suspense, useEffect, useMemo, useRef, useState } from "react";

import { WalletReconnectPrompt } from "@/components/auth/wallet-reconnect-prompt";
import { ActivityPage } from "@/components/wallet-workspace/facelift/activity-page";
import { AutodepositPane } from "@/components/wallet-workspace/facelift/autodeposit-pane";
import { AutoswapPane } from "@/components/wallet-workspace/facelift/autoswap-pane";
import {
  BalanceVisibilityProvider,
  HiddenBalanceFilterDefs,
} from "@/components/wallet-workspace/facelift/balance-visibility";
import { ReceiveSheet } from "@/components/wallet-workspace/facelift/receive-sheet";
import {
  type AssetAction,
  CryptoPage,
} from "@/components/wallet-workspace/facelift/crypto-page";
import { DepositPane } from "@/components/wallet-workspace/facelift/deposit-pane";
import { EarnApprovalSheet } from "@/components/wallet-workspace/facelift/earn-approval-sheet";
import { EarnBanners } from "@/components/wallet-workspace/facelift/earn-banner";
import {
  EarnChartPane,
  type ChartTab,
} from "@/components/wallet-workspace/facelift/earn-chart-pane";
import { startEarnEarningsPrefetch } from "@/components/wallet-workspace/facelift/earn-earnings-prefetch";
import { EarnExplainerCard } from "@/components/wallet-workspace/facelift/earn-explainer";
import { EarnEmptyPane } from "@/components/wallet-workspace/facelift/earn-empty-pane";
import {
  buildEarnMaxEarnedBars,
  EarnMaxWorkspace,
  isEarnMaxUntouched,
} from "@/components/wallet-workspace/facelift/earn-max-pane";
import { useEarnEarnedData } from "@/components/wallet-workspace/facelift/earned-chart";
import { EarnToastHost } from "@/components/wallet-workspace/facelift/earn-toast";
import { EarnStatsPanel } from "@/components/wallet-workspace/facelift/earn-stats-panel";
import {
  AUTOSWAP_HIDDEN,
  EarnPositionPane,
} from "@/components/wallet-workspace/facelift/earn-position-pane";
import { EarnTransactionDetailPane } from "@/components/wallet-workspace/facelift/transaction-detail-pane";
import { PolicyUpdateBanner } from "./policy-update-banner";
import { usePolicyUpdates } from "@/components/wallet-workspace/facelift/use-policy-updates";
import { SettingsSheet } from "@/components/wallet-workspace/facelift/settings-sheet";
import {
  MiddlePaneSlide,
  PaneReveal,
} from "@/components/wallet-workspace/facelift/pane-transitions";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import { isTypingTarget } from "@/components/wallet-workspace/facelift/keyboard";
import { LifecycleOnboardingHost } from "@/components/wallet-workspace/facelift/lifecycle-onboarding";
import { FaceliftSidebar } from "@/components/wallet-workspace/facelift/sidebar";
import { useEarnPositionData } from "@/components/wallet-workspace/facelift/use-earn-position-data";
import {
  dispatchEscape,
  useEscapeOverlay,
  useEscapePage,
} from "@/components/wallet-workspace/facelift/escape-owner";
import { useLastValue } from "@/components/wallet-workspace/facelift/use-last-value";
import { useIsNarrowViewport } from "@/components/wallet-workspace/facelift/use-is-narrow-viewport";
import { WalletHomePage } from "@/components/wallet-workspace/facelift/wallet-home-page";
import { useIncomingTransfers } from "./use-bridge-move";
import { WithdrawPane } from "@/components/wallet-workspace/facelift/withdraw-pane";
import {
  WorkspacePaneSkeleton,
  WorkspaceSkeleton,
} from "@/components/wallet-workspace/facelift/workspace-skeleton";
import { usePublicEnv } from "@/contexts/public-env-context";
import { useSignInModal } from "@/contexts/sign-in-modal-context";
import { AgentAccessWorkspace } from "@/features/agent-access";
import { useEarnMax } from "@/features/earn-max";
import {
  SecurityUpdateCard,
  SecurityUpdateModal,
  useRequiredPolicyUpdates,
} from "@/features/policy-updates";
import { InvitePage } from "@/features/referrals/invite-page";
import { useAuthSession } from "@/contexts/auth-session-context";
import { useAuthCapability } from "@/lib/auth/capability";
import type { EarnTransactionItem } from "@/lib/yield-optimization/earn-transactions.client";

export type WorkspacePage =
  | "assets"
  | "activity"
  | "agents"
  | "earn"
  | "earnmax"
  | "invite"
  | "wallet";

type MiddleView = "earn" | "deposit" | "withdraw" | "autodeposit" | "autoswap";

const PAGE_STORAGE_KEY = "loyal:workspace-page";
const EARN_MAX_VISIBLE = true;
const WORKSPACE_PAGES: WorkspacePage[] = [
  "assets",
  "activity",
  "agents",
  "earn",
  "earnmax",
  "invite",
  "wallet",
];

function readStoredPage(key: string): WorkspacePage | null {
  const stored = localStorage.getItem(key);
  if (stored === "crypto" || stored === "stables") return "assets";
  return WORKSPACE_PAGES.find((page) => page === stored) ?? null;
}

const SHORTCUT_PAGES: Partial<Record<string, WorkspacePage>> = {
  a: "assets",
  h: "activity",
  e: "earn",
  m: "earnmax",
};

// Figma 4693:64818 — fixed 3-pane workspace: 360px sidebar on the gray shell,
// fluid middle panel, 400px right panel. Panes are intentionally not resizable.
// Below 1204px the right pane would force the dog under its 420px natural size,
// so it hides (Figma 4693:65423) and the middle header shows a chart button
// that opens the expanded chart overlay instead. Below 796px the sidebar goes
// too: screens run full-bleed with a bottom tab bar (Figma 4693:69948 et al.),
// and only the Earn screen with a position keeps the gray card background
// (Figma 4693:70364).
export function WorkspaceFaceliftShell() {
  const publicEnv = usePublicEnv();
  const [isChartExpanded, setIsChartExpanded] = useState(false);
  // Settings shares the desktop rail overlay and mobile sheet entrypoints.
  const [isSettingsOpen, setIsSettingsOpen] = useState(false);
  const router = useRouter();
  const pathname = usePathname();
  const inviteRoute = pathname === "/app/invite" || pathname === "/app/invite/";
  const agentsRoute = pathname === "/app/agents" || pathname === "/app/agents/";
  const [settingsView, setSettingsView] = useState<"settings" | "policies">("settings");
  const openSettings = () => { setSettingsView("settings"); setIsSettingsOpen(true); };
  const openPolicies = () => { setSettingsView("policies"); setIsSettingsOpen(true); };
  // One shared tab choice for every chart card (compact right pane, mobile
  // inline card, enlarged overlay) — enlarging must not reset the tab.
  const [chartTab, setChartTab] = useState<ChartTab | null>(null);
  const [workspacePage, setActivePage] =
    useState<Exclude<WorkspacePage, "invite" | "agents">>("earn");
  const { isHydrated, isSignedIn } = useAuthCapability();
  const { launched, launchChecked, user } = useAuthSession();
  const isNarrowViewport = useIsNarrowViewport();
  const pageStorageKey = `${PAGE_STORAGE_KEY}:${user?.subjectAddress ?? "guest"}`;
  const [restoredPageKey, setRestoredPageKey] = useState<string | null>(null);
  const activePage: WorkspacePage = agentsRoute
    ? "agents"
    : inviteRoute && isSignedIn && launched
    ? "invite"
    : workspacePage;
  const { open: openSignIn } = useSignInModal();
  useEffect(() => {
    if (!isHydrated || restoredPageKey === pageStorageKey) return;
    const storedPage =
      readStoredPage(pageStorageKey) ?? readStoredPage(PAGE_STORAGE_KEY);
    let page: Exclude<WorkspacePage, "invite" | "agents"> =
      isSignedIn && isNarrowViewport ? "wallet" : "earn";
    if (storedPage === "invite") {
      if (isSignedIn && !launchChecked) return;
      if (launched && !inviteRoute && !agentsRoute) router.replace("/app/invite");
    } else if (storedPage === "agents") {
      page = isSignedIn && isNarrowViewport ? "wallet" : "earn";
    } else if (storedPage && (isSignedIn || storedPage === "earnmax")) {
      page = storedPage;
    }
    setActivePage(page === "wallet" && !isNarrowViewport ? "earn" : page);
    setRestoredPageKey(pageStorageKey);
  }, [
    agentsRoute, inviteRoute, isHydrated, isNarrowViewport, isSignedIn,
    launchChecked, launched, pageStorageKey, restoredPageKey, router,
  ]);
  useEffect(() => {
    if (
      inviteRoute && isHydrated &&
      (!isSignedIn || (launchChecked && !launched))
    ) {
      router.replace("/app");
    }
  }, [inviteRoute, isHydrated, isSignedIn, launchChecked, launched, router]);
  useEffect(() => {
    if (restoredPageKey !== pageStorageKey) return;
    localStorage.setItem(pageStorageKey, workspacePage);
    // Older versions shared one page preference across guests and wallets.
    localStorage.removeItem(PAGE_STORAGE_KEY);
  }, [pageStorageKey, restoredPageKey, workspacePage]);
  useEffect(() => {
    if (!isNarrowViewport && activePage === "wallet") {
      setActivePage("earn");
    }
  }, [activePage, isNarrowViewport]);
  const [middleView, setMiddleView] = useState<MiddleView>("earn");
  const [selectedEarnTransaction, setSelectedEarnTransaction] =
    useState<EarnTransactionItem | null>(null);
  const earnTransactionDetail = useLastValue(selectedEarnTransaction);
  const [withdrawSourceKey, setWithdrawSourceKey] = useState<string | null>(
    null
  );
  const [depositSourceKey, setDepositSourceKey] = useState<string | null>(null);
  const [hasUnseenActivity, setHasUnseenActivity] = useState(false);
  const earnData = useEarnPositionData();
  const policyUpdates = usePolicyUpdates(earnData);
  const securityUpdates = useRequiredPolicyUpdates(earnData);
  const securityNotice =
    securityUpdates.policyCount > 0 ? (
      <SecurityUpdateCard
        onReview={securityUpdates.open}
        policyCount={securityUpdates.policyCount}
      />
    ) : null;
  const earnMaxAvailable = EARN_MAX_VISIBLE && isSignedIn;
  const { actions: earnMaxRawActions, view: earnMaxView } = useEarnMax({
    settingsPda: earnMaxAvailable ? earnData.settingsPda : undefined,
    walletAddress: earnMaxAvailable ? earnData.walletAddress : null,
  });
  const { ensureCanSignAccountAction } = earnData.actions;
  const earnMax = useMemo(() => {
    const signed =
      <A extends unknown[]>(run: (...args: A) => Promise<boolean>) =>
      (...args: A) =>
        ensureCanSignAccountAction() ? run(...args) : Promise.resolve(false);
    const actions = earnMaxRawActions;
    return {
      view: earnMaxView,
      actions: {
        ...actions,
        claim: signed(actions.claim),
        deposit: signed(actions.deposit),
        requestWithdrawal: signed(actions.requestWithdrawal),
      },
    };
  }, [earnMaxRawActions, earnMaxView, ensureCanSignAccountAction]);
  const earnEarned = useEarnEarnedData(earnData);
  const earnEarned30dUsd =
    earnEarned.showEarningsLoader || earnEarned.earningsUnavailable
      ? null
      : earnEarned.dailyBars.reduce((sum, bar) => sum + bar.earnedUsd, 0);
  const earnMaxEarned30dUsd = useMemo(
    () =>
      earnMax.view.isLoading || earnMax.view.earnings?.days.length !== 30
        ? null
        : buildEarnMaxEarnedBars(earnMax.view).reduce(
            (sum, bar) => sum + (bar.netEarnedUsd ?? 0),
            0
          ),
    [earnMax.view]
  );
  const [navigationNonce, setNavigationNonce] = useState(0);
  const [assetAction, setAssetAction] = useState<AssetAction | null>(null);
  const [isReceiveOpen, setIsReceiveOpen] = useState(false);
  const incoming = useIncomingTransfers(
    isSignedIn && launched ? earnData.walletAddress ?? null : null
  );
  useEffect(() => {
    const walletAddress = earnData.walletAddress;
    const settingsPda = earnData.settingsPda;
    if (!(walletAddress && settingsPda)) {
      return;
    }

    startEarnEarningsPrefetch({
      enabled:
        isHydrated &&
        isSignedIn &&
        earnData.hasResolvedPosition &&
        earnData.hasPosition &&
        earnData.earnBalanceUsd > 0,
      revalidationKey: earnData.position?.principalAmountRaw ?? "0",
      settingsPda,
      solanaEnv: publicEnv.solanaEnv,
      timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC",
      walletAddress,
    });
  }, [
    earnData.earnBalanceUsd,
    earnData.hasPosition,
    earnData.hasResolvedPosition,
    earnData.position?.principalAmountRaw,
    earnData.settingsPda,
    earnData.walletAddress,
    isHydrated,
    isSignedIn,
    publicEnv.solanaEnv,
  ]);
  const handleSelectPage = (page: WorkspacePage) => {
    if (!EARN_MAX_VISIBLE && page === "earnmax") {
      return;
    }
    if (!isSignedIn && page !== "earn" && page !== "earnmax" && page !== "agents") {
      openSignIn();
      return;
    }
    if (page === "agents") {
      if (!agentsRoute) {
        router.push("/app/agents");
      }
      return;
    }
    if (page === "invite") {
      if (launched && !inviteRoute) {
        router.push("/app/invite");
      }
      return;
    }
    if (inviteRoute || agentsRoute) router.push("/app");
    setActivePage(
      page === "activity" && activePage === "activity" ? "earn" : page
    );
    setAssetAction(null);
    setMiddleView("earn");
    setSelectedEarnTransaction(null);
    setNavigationNonce((nonce) => nonce + 1);
  };
  const [flashedShortcut, setFlashedShortcut] = useState<WorkspacePage | null>(
    null
  );
  const flashTimerRef = useRef<number | null>(null);
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        dispatchEscape(event);
        return;
      }
      if (
        event.metaKey ||
        event.ctrlKey ||
        event.altKey ||
        isNarrowViewport
      ) {
        return;
      }
      if (!isSignedIn || isTypingTarget(event.target)) {
        return;
      }
      const page = SHORTCUT_PAGES[event.key.toLowerCase()];
      if (!page) {
        return;
      }
      handleSelectPage(page);
      setFlashedShortcut(page);
      if (flashTimerRef.current !== null) {
        window.clearTimeout(flashTimerRef.current);
      }
      flashTimerRef.current = window.setTimeout(
        () => setFlashedShortcut(null),
        800
      );
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  });
  const activeMiddleView: MiddleView = isSignedIn ? middleView : "earn";
  const { isReconnectPromptOpen, pendingApproval } = earnData.actions;
  const isShellEscapeActive =
    activePage === "activity" ||
    (activePage === "earn" &&
      activeMiddleView !== "earn" &&
      !pendingApproval &&
      !isReconnectPromptOpen);
  useEscapePage(isShellEscapeActive, (event) => {
    if (event.metaKey || event.ctrlKey || event.altKey || isNarrowViewport) {
      return;
    }
    if (activePage === "activity") {
      setActivePage("earn");
    } else {
      setMiddleView("earn");
    }
  });

  useEscapeOverlay(selectedEarnTransaction !== null, () => {
    if (document.activeElement instanceof HTMLElement) {
      document.activeElement.blur();
    }
    setSelectedEarnTransaction(null);
  });

  useEffect(() => {
    if (
      selectedEarnTransaction &&
      (activePage !== "earn" || activeMiddleView !== "earn")
    ) {
      setSelectedEarnTransaction(null);
    }
  }, [activeMiddleView, activePage, selectedEarnTransaction]);

  const isPositionLoading =
    !isHydrated || (isSignedIn && !earnData.hasResolvedPosition);
  const isEarnRootView = activeMiddleView === "earn";
  const isMobileGrayBackground =
    (activePage === "earn" &&
      isEarnRootView &&
      earnData.hasPosition &&
      !isPositionLoading) ||
    (EARN_MAX_VISIBLE &&
      activePage === "earnmax" &&
      isSignedIn &&
      !earnMax.view.isLoading &&
      !isEarnMaxUntouched(earnMax.view));

  const showEarnBanners =
    activePage === "earn" ||
    activePage === "activity" ||
    (EARN_MAX_VISIBLE && activePage === "earnmax");
  const isWorkspaceReady =
    isHydrated &&
    restoredPageKey === pageStorageKey &&
    (!inviteRoute || !isSignedIn || launchChecked);
  const contentColumnRef = useRef<HTMLDivElement>(null);
  const bannerSlotRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const column = contentColumnRef.current;
    const slot = bannerSlotRef.current;
    if (!column || !slot) return;
    const observer = new ResizeObserver(() => {
      column.style.setProperty(
        "--earn-banner-room",
        `${slot.offsetHeight + 8}px`
      );
    });
    observer.observe(slot);
    return () => {
      observer.disconnect();
      column.style.removeProperty("--earn-banner-room");
    };
  }, [showEarnBanners, isWorkspaceReady]);

  if (!isWorkspaceReady) {
    return <WorkspaceSkeleton />;
  }

  return (
    <BalanceVisibilityProvider>
      {/* facelift-shell marks the workspace for globals.css's sign-in modal
          optical centering (the shell's side rails are asymmetric). */}
      <div className="cherry-mobile-workspace facelift-shell flex h-dvh w-full overflow-clip bg-muted text-foreground">
        <HiddenBalanceFilterDefs />
        <WalletReconnectPrompt
          expectedWalletAddress={earnData.actions.authenticatedWalletAddress}
          onClose={earnData.actions.closeReconnectPrompt}
          onReady={earnData.actions.closeReconnectPrompt}
          open={earnData.actions.isReconnectPromptOpen}
        />
        <EarnApprovalSheet approval={earnData.actions.pendingApproval} />
        <SecurityUpdateModal updates={securityUpdates} />
        <EarnToastHost />
        <ReceiveSheet
          isOpen={isReceiveOpen}
          onClose={() => {
            setIsReceiveOpen(false);
            incoming.reload();
          }}
          walletAddress={earnData.walletAddress ?? null}
        />
        <SettingsSheet
          data={earnData}
          updates={policyUpdates}
          initialView={settingsView}
          isOpen={isSettingsOpen}
          onClose={() => setIsSettingsOpen(false)}
          onOpenInvites={() => {
            setIsSettingsOpen(false);
            handleSelectPage("invite");
          }}
        />
        <LifecycleOnboardingHost
          hasAutodeposit={earnData.autodepositConfig !== null}
          hasPosition={earnData.hasPosition}
          isAtEarnRoot={
            activePage === "earn" &&
            activeMiddleView === "earn" &&
            !isChartExpanded
          }
          isReady={
            isSignedIn && !isPositionLoading && !securityUpdates.isOpen
          }
          onOpenAutodeposit={() => {
            setActivePage("earn");
            setMiddleView("autodeposit");
          }}
          onOpenDeposit={() => {
            setDepositSourceKey(null);
            setActivePage("earn");
            setMiddleView("deposit");
          }}
          walletAddress={earnData.walletAddress ?? null}
        />
        <FaceliftSidebar
          onAssetAction={(action) => {
            if (action === "receive") {
              setIsReceiveOpen(true);
            } else {
              handleSelectPage("assets");
              setAssetAction({ type: action });
            }
          }}
          onOpenSettings={openSettings}
          earnPolicyUpdates={policyUpdates.earnCount}
          earnMaxPolicyUpdates={policyUpdates.earnMaxCount}
          activePage={activePage}
          earnBalanceUsd={earnData.earnBalanceUsd}
          earnMaxBalanceUsd={earnMax.view.balanceUsd}
          flashedShortcut={flashedShortcut}
          incomingTransfers={
            incoming.items.filter((i) => i.status.kind === "waiting").length
          }
          isEarnBalanceLoading={isPositionLoading}
          isEarnMaxBalanceLoading={earnMax.view.isLoading}
          onSelectPage={handleSelectPage}
          onUnseenActivityChange={setHasUnseenActivity}
          showEarnMax={EARN_MAX_VISIBLE}
        />
        <div
          className={`relative flex h-full min-w-0 flex-1 flex-col min-[1204px]:[&_[data-earn-banner-room]]:pb-[var(--earn-banner-room,0px)] ${
            isMobileGrayBackground ? "" : "max-[795px]:bg-card"
          }`}
          ref={contentColumnRef}
        >
          {showEarnBanners ? (
            <div
              className="absolute right-2 bottom-2 z-10 hidden w-[400px] min-[1204px]:block"
              ref={bannerSlotRef}
            >
              <EarnBanners
                onSetUpAutodeposit={() => {
                  setActivePage("earn");
                  setMiddleView("autodeposit");
                }}
              />
            </div>
          ) : null}
          {activePage === "agents" ? (
            <Suspense fallback={null}>
              <AgentAccessWorkspace
                isSettingsOpen={isSettingsOpen}
                onBack={() => handleSelectPage(isSignedIn ? "wallet" : "earn")}
                onOpenSettings={openSettings}
                onSelectPage={handleSelectPage}
                showActivityBadge={hasUnseenActivity}
                showReferrals={isSignedIn && launched}
                showSettingsBadge={
                  policyUpdates.earnCount + policyUpdates.earnMaxCount > 0
                }
              />
            </Suspense>
          ) : activePage === "invite" ? (
            <InvitePage
              isSettingsOpen={isSettingsOpen}
              onOpenSettings={openSettings}
              onSelectPage={handleSelectPage}
              showActivityBadge={hasUnseenActivity}
              showSettingsBadge={
                policyUpdates.earnCount + policyUpdates.earnMaxCount > 0
              }
            />
          ) : activePage === "wallet" ? (
            <WalletHomePage
              earnBalanceUsd={earnData.earnBalanceUsd}
              earnEarned30dUsd={earnEarned30dUsd}
              earnMaxBalanceUsd={earnMax.view.balanceUsd}
              earnMaxEarned30dUsd={earnMaxEarned30dUsd}
              earnMaxForecastApyBps={
                earnMax.view.realizedApyBps ?? earnMax.view.forecastApyBps
              }
              isEarnBalanceLoading={isPositionLoading}
              isEarnMaxBalanceLoading={earnMax.view.isLoading}
              isSettingsOpen={isSettingsOpen}
              onSelectPage={handleSelectPage}
              onSetUpAutodeposit={() => {
                setActivePage("earn");
                setMiddleView("autodeposit");
              }}
              onOpenSettings={openSettings}
              securityNotice={securityNotice}
              showActivityBadge={hasUnseenActivity}
              showEarnMax={EARN_MAX_VISIBLE}
              showSettingsBadge={
                policyUpdates.earnCount + policyUpdates.earnMaxCount > 0
              }
            />
          ) : activePage === "activity" ? (
            <ActivityPage
              earnMaxActivity={earnMax.view.activity}
              isSettingsOpen={isSettingsOpen}
              onOpenSettings={openSettings}
              onSelectPage={handleSelectPage}
              refreshKey={earnData.actions.earnTransactionsRefreshKey}
              settingsPda={earnData.settingsPda}
              showReferrals={isSignedIn && launched}
              showSettingsBadge={
                policyUpdates.earnCount + policyUpdates.earnMaxCount > 0
              }
              walletAddress={earnData.walletAddress}
            />
          ) : EARN_MAX_VISIBLE && activePage === "earnmax" ? (
            <EarnMaxWorkspace
              policyUpdateCount={policyUpdates.earnMaxCount}
              onReviewPolicies={openPolicies}
              earnData={earnData}
              earnMax={earnMax}
              onBack={() => handleSelectPage("wallet")}
              onOpenSettings={openSettings}
              onViewAllActivity={() => handleSelectPage("activity")}
            />
          ) : activePage !== "earn" && activePage !== "earnmax" ? (
            <CryptoPage
              incoming={incoming}
              navigationNonce={navigationNonce}
              onBack={() => handleSelectPage("wallet")}
              onEarn={(sourceMint) => {
                setDepositSourceKey(sourceMint ?? null);
                setActivePage("earn");
                setMiddleView("deposit");
              }}
              requestedAction={assetAction}
              onReceive={() => {
                setIsReceiveOpen(true);
              }}
            />
          ) : (
            <>
              <div className="flex h-full min-h-0 min-w-0 flex-1 gap-2 p-2 max-[795px]:gap-0 max-[795px]:p-0">
                <MiddlePaneSlide
                  actionPane={
                    activeMiddleView === "withdraw" ? (
                      <WithdrawPane
                        data={earnData}
                        initialSourceKey={withdrawSourceKey}
                        onBack={() => setMiddleView("earn")}
                      />
                    ) : activeMiddleView === "autodeposit" ? (
                      <AutodepositPane
                        data={earnData}
                        onBack={() => setMiddleView("earn")}
                      />
                    ) : activeMiddleView === "autoswap" ? (
                      <AutoswapPane
                        data={earnData}
                        onBack={() => setMiddleView("earn")}
                      />
                    ) : activeMiddleView === "deposit" ? (
                      <DepositPane
                        data={earnData}
                        initialSourceKey={depositSourceKey}
                        onBack={() => setMiddleView("earn")}
                        onOpenChart={() => setIsChartExpanded(true)}
                      />
                    ) : null
                  }
                >
                  {isPositionLoading ? (
                    <WorkspacePaneSkeleton />
                  ) : earnData.hasPosition ? (
                    <PaneReveal>
                      <EarnPositionPane
                        policyUpdateCount={policyUpdates.earnCount}
                        onReviewPolicies={openPolicies}
                        securityNotice={securityNotice}
                        data={earnData}
                        onBack={() => handleSelectPage("wallet")}
                        onDeposit={() => {
                          setDepositSourceKey(null);
                          setMiddleView("deposit");
                        }}
                        onOpenAutodeposit={() => setMiddleView("autodeposit")}
                        onOpenAutoswap={() => setMiddleView("autoswap")}
                        onOpenChart={() => setIsChartExpanded(true)}
                        onSelectChartTab={setChartTab}
                        onSelectTransaction={setSelectedEarnTransaction}
                        onViewAllActivity={() => handleSelectPage("activity")}
                        onWithdraw={(sourceKey) => {
                          setWithdrawSourceKey(sourceKey ?? null);
                          setMiddleView("withdraw");
                        }}
                        selectedChartTab={chartTab}
                        selectedTransactionId={
                          selectedEarnTransaction?.id ?? null
                        }
                      />
                    </PaneReveal>
                  ) : (
                    <PaneReveal>
                      <EarnEmptyPane
                        policyNotice={
                          <>
                            <PolicyUpdateBanner count={policyUpdates.earnCount} onReview={openPolicies} />
                            {securityNotice && <div className="p-2">{securityNotice}</div>}
                          </>
                        }
                        onBack={() => handleSelectPage("wallet")}
                        onDeposit={() => {
                          setDepositSourceKey(null);
                          setMiddleView("deposit");
                        }}
                        onOpenSettings={openSettings}
                        onManageAutoswap={
                          earnData.autoswapConfig && !AUTOSWAP_HIDDEN
                            ? () => setMiddleView("autoswap")
                            : undefined
                        }
                        onOpenChart={() => setIsChartExpanded(true)}
                      />
                    </PaneReveal>
                  )}
                </MiddlePaneSlide>
                <EarnChartPane
                  earnData={earnData}
                  isExpanded={isChartExpanded}
                  isLoggedOut={isHydrated && !isSignedIn}
                  onExpandedChange={setIsChartExpanded}
                  onSelectTab={setChartTab}
                  selectedTab={chartTab}
                  statsPanel={
                    <>
                      <EarnExplainerCard />
                      <EarnStatsPanel />
                    </>
                  }
                />
              </div>
              {earnData.hasPosition ? (
                <SheetReveal
                  isOpen={selectedEarnTransaction !== null && isEarnRootView}
                  onClose={() => setSelectedEarnTransaction(null)}
                  scrimClassName="fixed inset-0 z-50 flex bg-black/20 p-2 backdrop-blur-[4px] max-[795px]:bg-white/60 max-[795px]:p-0 max-[795px]:pt-8"
                  sheetClassName="ml-auto flex h-full w-[400px] min-w-0 flex-col overflow-clip rounded-3xl bg-card max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
                >
                  {earnTransactionDetail ? (
                    <EarnTransactionDetailPane
                      item={earnTransactionDetail}
                      key={earnTransactionDetail.id}
                      onClose={() => setSelectedEarnTransaction(null)}
                      walletAddress={earnData.walletAddress}
                    />
                  ) : null}
                </SheetReveal>
              ) : null}
            </>
          )}
        </div>
      </div>
    </BalanceVisibilityProvider>
  );
}
