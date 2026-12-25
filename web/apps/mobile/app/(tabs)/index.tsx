import { useUnshield } from "@loyal-labs/wallet-core/hooks";
import { useRouter } from "expo-router";
import { RefreshCcw, ShieldOff } from "lucide-react-native";
import {
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { ActivityIndicator, RefreshControl, StyleSheet } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { Skeleton } from "@/components/Skeleton";
import { TAB_BAR_HEIGHT } from "@/components/TabBar";
import { getLoyalApyBps } from "@/components/earn/earnForecastModel";
import { AddEmailNudge } from "@/components/wallet/AddEmailNudge";
import {
  ReceiveSheetModal,
  type ReceiveTab,
  useReceiveSheetBridge,
} from "@/components/wallet/ReceiveSheet";
import { SendSheet } from "@/components/wallet/SendSheet";
import { SwapSheet } from "@/components/wallet/SwapSheet";
import { UnshieldSheet } from "@/components/wallet/UnshieldSheet";
import { WalletHomeHeader } from "@/components/wallet/WalletHomeHeader";
import { BridgeOutSheet } from "@/features/bridge-out/BridgeOutSheet";
import { useEarnMax } from "@/features/earn-max/EarnMaxProvider";
import { SecurityUpdateCard } from "@/features/policy-updates";
import { IncomingBridge } from "@/features/receive/incoming/IncomingBridge";
import {
  holdingUsdValue,
  selectTopAssetHoldings,
  sumHoldingsUsd,
} from "@/features/wallet-categories/model/categorize";
import { splitUsd } from "@/features/wallet-categories/model/format";
import {
  buildAssetsHref,
  buildEarnHref,
} from "@/features/wallet-categories/routes";
import { WalletCategoryGrid } from "@/features/wallet-categories/ui/WalletCategoryGrid";
import { useEarnForecast } from "@/hooks/wallet/useEarnForecast";
import { useEarnPosition } from "@/hooks/wallet/useEarnPosition";
import { useSolPrice } from "@/hooks/wallet/useSolPrice";
import { useTokenDetails } from "@/hooks/wallet/useTokenDetails";
import { useTokenHoldings } from "@/hooks/wallet/useTokenHoldings";
import {
  useWalletAutoRefresh,
  type WalletRefreshReason,
} from "@/hooks/wallet/useWalletAutoRefresh";
import { useWalletBalance } from "@/hooks/wallet/useWalletBalance";
import { useWalletInit } from "@/hooks/wallet/useWalletInit";
import { track } from "@/lib/analytics/analytics";
import { BRIDGE_EVENTS } from "@/lib/analytics/bridge-events";
import { PORTFOLIO_EVENTS } from "@/lib/analytics/portfolio-events";
import { withTapHaptic } from "@/lib/haptics";
import {
  LOYAL_TOKEN_MINT,
  NATIVE_SOL_MINT,
  SOLANA_USDC_MINT_DEVNET,
  SOLANA_USDC_MINT_MAINNET,
} from "@/lib/solana/constants";
import { getSolanaEnv, onSolanaEnvChange } from "@/lib/solana/rpc/connection";
import { clearHoldingsCache } from "@/lib/solana/token-holdings/fetch-token-holdings";
import { resolveTokenIcon } from "@/lib/solana/token-holdings/resolve-token-info";
import {
  HIDDEN_BALANCE_MASK,
  useBalanceVisibility,
} from "@/lib/wallet/balance-visibility";
import { isWalletUnlocked, useWallet } from "@/lib/wallet/wallet-provider";
import { Pressable, ScrollView, Text, View } from "@/tw";

import BridgeIcon from "../../assets/images/receive/bridge.svg";
import ReceiveIcon from "../../assets/images/receive/receive.svg";
import SendIcon from "../../assets/images/receive/send.svg";
import SwapIcon from "../../assets/images/receive/swap.svg";
import EyeOffIcon from "../../assets/images/wallet/icon-eye-off.svg";
import EyeIcon from "../../assets/images/wallet/icon-eye.svg";

function WalletAction({
  label,
  icon,
  onPress,
}: {
  label: string;
  icon: ReactNode;
  onPress: () => void;
}) {
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={label}
      onPress={withTapHaptic(onPress)}
      style={({ pressed }) => [
        styles.actionItem,
        pressed && styles.pressed,
      ]}
    >
      <View style={styles.actionCircle}>{icon}</View>
      <Text style={styles.actionLabel} numberOfLines={1}>
        {label}
      </Text>
    </Pressable>
  );
}

export default function WalletScreen() {
  const { summary: earnMaxSummary, hasLoaded: earnMaxLoaded } = useEarnMax();
  const { isBalanceHidden, toggleBalanceHidden } = useBalanceVisibility();
  const insets = useSafeAreaInsets();
  const router = useRouter();
  const { walletAddress, isLoading, walletError, retryWalletInit } =
    useWalletInit();
  const { solBalanceLamports, refreshBalance } =
    useWalletBalance(walletAddress);
  const { solPriceUsd } = useSolPrice();

  const { tokenHoldings, isHoldingsLoading, refreshTokenHoldings } =
    useTokenHoldings(walletAddress);
  const { signer, state } = useWallet();
  const {
    position: earnPosition,
    isLoading: isEarnLoading,
    hasLoaded: earnLoaded,
    error: earnError,
    needsSignIn: earnNeedsSignIn,
    refreshEarnPosition,
  } = useEarnPosition(walletAddress, signer);
  const earnLoading = walletAddress != null && (isEarnLoading || !earnLoaded);
  // Loyal APY forecast — the Earn card shows the same headline rate as the Earn
  // screen / APY chart / web, not the position's raw reserve supply APY.
  const forecastSummary = useEarnForecast();
  const {
    balances: shieldedBalances,
    executeUnshield,
    refreshBalances: refreshShieldedBalances,
  } = useUnshield(signer, getSolanaEnv());

  const doFullRefresh = useCallback(
    async (reason: WalletRefreshReason) => {
      const forceOnChainState =
        reason === "manual" ||
        reason === "mutation" ||
        reason === "network-switch";

      await Promise.allSettled([
        refreshBalance(forceOnChainState),
        refreshTokenHoldings(forceOnChainState),
        refreshEarnPosition({ signIn: reason === "manual" }),
      ]);
    },
    [refreshBalance, refreshTokenHoldings, refreshEarnPosition],
  );

  const { requestRefresh } = useWalletAutoRefresh({
    walletAddress,
    refresh: doFullRefresh,
  });

  const [networkLoading, setNetworkLoading] = useState(false);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [tokenMarketRefreshKey, setTokenMarketRefreshKey] = useState(0);

  const tokenDetailMints = useMemo(() => {
    const mints = new Set<string>();
    mints.add(NATIVE_SOL_MINT);
    mints.add(LOYAL_TOKEN_MINT);
    mints.add(
      getSolanaEnv() === "mainnet"
        ? SOLANA_USDC_MINT_MAINNET
        : SOLANA_USDC_MINT_DEVNET,
    );
    for (const holding of tokenHoldings) mints.add(holding.mint);
    for (const balance of shieldedBalances) mints.add(balance.tokenMint);
    return Array.from(mints);
  }, [tokenHoldings, shieldedBalances]);
  const tokenDetailsByMint = useTokenDetails(
    tokenDetailMints,
    tokenMarketRefreshKey,
  );

  useEffect(() => {
    return onSolanaEnvChange(() => {
      clearHoldingsCache();
      setNetworkLoading(true);
      setTokenMarketRefreshKey((k) => k + 1);

      Promise.resolve(requestRefresh("network-switch")).finally(() =>
        setNetworkLoading(false),
      );
    });
  }, [requestRefresh]);

  const totalPortfolioUsd = useMemo(() => {
    if (!earnLoaded || earnError) return null;
    let total = 0;
    let hasValuation = false;

    for (const holding of tokenHoldings) {
      const value = holdingUsdValue(holding);
      if (value != null) {
        total += value;
        hasValuation = true;
      }
    }

    // Earn lives in the vault, not in tokenHoldings — add it explicitly so the
    // headline balance reconciles with Assets + Earn + Earn MAX below.
    const earnRaw = Number(earnPosition?.currentTotalAmountRaw);
    if (Number.isFinite(earnRaw) && earnRaw > 0) {
      total += earnRaw / 1e6;
      hasValuation = true;
    }

    if (earnMaxSummary) {
      total +=
        earnMaxSummary.balanceUsd +
        Number(earnMaxSummary.withdrawal?.amountRaw ?? "0") / 1e6;
      hasValuation = true;
    }

    if (hasValuation) {
      return total;
    }
    const hasPositiveHoldings = tokenHoldings.some(
      (holding) => holding.balance > 0,
    );
    return !hasPositiveHoldings && earnMaxLoaded ? 0 : null;
  }, [
    tokenHoldings,
    earnPosition,
    earnMaxSummary,
    earnLoaded,
    earnError,
    earnMaxLoaded,
  ]);

  const assetsUsd = useMemo(
    () => sumHoldingsUsd(tokenHoldings),
    [tokenHoldings],
  );
  const topAssetHoldings = useMemo(
    () => selectTopAssetHoldings(tokenHoldings, 3),
    [tokenHoldings],
  );
  const topAssetIcons = useMemo(
    () =>
      topAssetHoldings.map((holding) =>
        resolveTokenIcon({
          mint: holding.mint,
          imageUrl: holding.imageUrl,
          detailLogoUrl: tokenDetailsByMint[holding.mint]?.token.logoUrl,
        }),
      ),
    [topAssetHoldings, tokenDetailsByMint],
  );
  const hasAssets = topAssetHoldings.length > 0;

  const earnUsd = useMemo(() => {
    if (!earnLoaded || earnError) return null;
    const raw = Number(earnPosition?.currentTotalAmountRaw);
    return Number.isFinite(raw) ? raw / 1e6 : 0;
  }, [earnPosition, earnLoaded, earnError]);
  const earnApyBps = useMemo(
    () => getLoyalApyBps(forecastSummary),
    [forecastSummary],
  );
  const earnMaxUsd = earnMaxSummary?.balanceUsd ?? null;
  const hasAnyFunds =
    hasAssets ||
    (earnUsd ?? 0) > 0 ||
    (earnMaxUsd ?? 0) > 0 ||
    (totalPortfolioUsd ?? 0) > 0;

  type ActiveWalletSheet =
    | { kind: "send"; nonce: number }
    | { kind: "receive"; tab: ReceiveTab; nonce: number }
    | { kind: "bridge"; wallet: string; nonce: number }
    | { kind: "swap"; nonce: number }
    | { kind: "unshield"; nonce: number }
    | null;

  const [activeSheet, setActiveSheet] = useState<ActiveWalletSheet>(null);
  const sheetNonceRef = useRef(0);
  const nextSheetNonce = useCallback(() => {
    sheetNonceRef.current += 1;
    return sheetNonceRef.current;
  }, []);

  const receiveTab: ReceiveTab | null =
    activeSheet?.kind === "receive" ? activeSheet.tab : null;
  const receiveBridge = useReceiveSheetBridge(walletAddress, receiveTab);
  const activeBridgeWallet =
    receiveBridge.launched && isWalletUnlocked(state) ? walletAddress : null;
  const bridgeHolding = tokenHoldings.find(
    (holding) => holding.mint === SOLANA_USDC_MINT_MAINNET,
  );
  const bridgePriceUsd =
    tokenDetailsByMint[SOLANA_USDC_MINT_MAINNET]?.market.priceUsd ??
    bridgeHolding?.priceUsd ??
    (bridgeHolding?.valueUsd != null && bridgeHolding.balance > 0
      ? bridgeHolding.valueUsd / bridgeHolding.balance
      : null);

  useEffect(() => {
    setActiveSheet((cur) => (cur?.kind === "bridge" ? null : cur));
  }, [activeBridgeWallet]);
  useEffect(() => {
    setActiveSheet((cur) => (cur?.kind === "receive" ? null : cur));
  }, [walletAddress]);

  const closeSheet = useCallback(
    (kind: NonNullable<ActiveWalletSheet>["kind"]) => {
      setActiveSheet((cur) => (cur?.kind === kind ? null : cur));
    },
    [],
  );

  const openSend = useCallback(() => {
    setActiveSheet({ kind: "send", nonce: nextSheetNonce() });
  }, [nextSheetNonce]);

  const openReceive = useCallback(() => {
    track(PORTFOLIO_EVENTS.openReceive);
    setActiveSheet({ kind: "receive", tab: "Solana", nonce: nextSheetNonce() });
  }, [nextSheetNonce]);

  const handleReceiveTabChange = useCallback((nextTab: ReceiveTab) => {
    setActiveSheet((cur) =>
      cur?.kind === "receive" ? { ...cur, tab: nextTab } : cur,
    );
  }, []);

  const handleRefresh = useCallback(async () => {
    setIsRefreshing(true);
    setTokenMarketRefreshKey((k) => k + 1);

    const REFRESH_DEADLINE_MS = 15_000;
    const work = requestRefresh("manual");
    const deadline = new Promise<"deadline">((resolve) =>
      setTimeout(() => resolve("deadline"), REFRESH_DEADLINE_MS),
    );

    try {
      const outcome = await Promise.race([
        Promise.resolve(work).then(() => "done" as const),
        deadline,
      ]);
      if (outcome === "deadline") {
        console.warn(
          "[wallet-refresh] deadline hit; some requests still pending",
        );
      }
    } finally {
      setIsRefreshing(false);
    }
  }, [requestRefresh]);

  const handleSendComplete = useCallback(() => {
    void requestRefresh("mutation");
  }, [requestRefresh]);

  const handleSwapComplete = useCallback(() => {
    void requestRefresh("mutation");
  }, [requestRefresh]);

  const balanceLoading =
    isLoading || networkLoading || solBalanceLamports === null;
  const formattedTotal =
    totalPortfolioUsd !== null ? splitUsd(totalPortfolioUsd) : null;

  if (isLoading && !walletAddress) {
    return (
      <View className="flex-1 bg-white">
        <WalletHomeHeader walletAddress={null} isLoading />
        <View className="flex-1 items-center justify-center py-20">
          <ActivityIndicator size="large" color="#000" />
          <Text
            className="mt-3 text-[15px]"
            style={{ color: "rgba(60, 60, 67, 0.6)" }}
          >
            Loading wallet...
          </Text>
        </View>
      </View>
    );
  }

  return (
    <View className="flex-1 bg-white">
      <WalletHomeHeader
        walletAddress={walletAddress}
        isLoading={isLoading || networkLoading}
      />
      {/* Fits the viewport and stretches (Earn / Earn MAX cards expand to fill
          available height on one page); the ScrollView stays for pull-to-refresh
          and as overflow fallback on compact screens or when nudges appear.
          alwaysBounceVertical keeps the refresh gesture working when content
          fits exactly and there is nothing to scroll. */}
      <ScrollView
        className="flex-1"
        contentContainerStyle={{
          flexGrow: 1,
          paddingBottom: Math.max(insets.bottom, 16) + TAB_BAR_HEIGHT + 8,
        }}
        alwaysBounceVertical
        showsVerticalScrollIndicator={false}
        refreshControl={
          <RefreshControl refreshing={isRefreshing} onRefresh={handleRefresh} />
        }
      >
        <View className="flex-1">
          <AddEmailNudge />

          <View style={styles.balanceCell}>
            {walletError ? (
              <View style={styles.walletErrorBox}>
                <Text style={styles.walletErrorText}>{walletError}</Text>
                <Pressable
                  accessibilityRole="button"
                  accessibilityLabel="Retry loading wallet"
                  onPress={withTapHaptic(retryWalletInit)}
                  style={({ pressed }) => [
                    styles.retryButton,
                    pressed && styles.pressed,
                  ]}
                >
                  <RefreshCcw size={15} strokeWidth={2} color="#FFFFFF" />
                  <Text style={styles.retryButtonText}>Retry</Text>
                </Pressable>
              </View>
            ) : (
              <View style={styles.balanceRow}>
                {balanceLoading ? (
                  <Skeleton style={styles.balanceSkeleton} />
                ) : (
                  <Text
                    style={styles.balanceText}
                    numberOfLines={1}
                    adjustsFontSizeToFit
                    minimumFontScale={0.72}
                    accessibilityLabel={
                      isBalanceHidden ? "Total balance hidden" : undefined
                    }
                  >
                    {isBalanceHidden ? (
                      `$${HIDDEN_BALANCE_MASK}`
                    ) : formattedTotal ? (
                      <>
                        {formattedTotal.whole}
                        <Text style={styles.balanceCents}>
                          {formattedTotal.cents}
                        </Text>
                      </>
                    ) : (
                      "—"
                    )}
                  </Text>
                )}

                <Pressable
                  accessibilityRole="button"
                  accessibilityLabel={
                    isBalanceHidden ? "Show balances" : "Hide balances"
                  }
                  hitSlop={6}
                  onPress={withTapHaptic(toggleBalanceHidden)}
                  style={({ pressed }) => [
                    styles.eyeButton,
                    pressed && styles.pressed,
                  ]}
                >
                  {isBalanceHidden ? (
                    <EyeOffIcon width={24} height={24} />
                  ) : (
                    <EyeIcon width={24} height={24} />
                  )}
                </Pressable>
              </View>
            )}
          </View>

          <SecurityUpdateCard />

          <View style={styles.actionsRow}>
            <WalletAction
              label="Send"
              icon={<SendIcon width={28} height={28} />}
              onPress={() => {
                track(PORTFOLIO_EVENTS.openSend);
                openSend();
              }}
            />
            <WalletAction
              label="Receive"
              icon={<ReceiveIcon width={28} height={28} />}
              onPress={openReceive}
            />
            <WalletAction
              label="Swap"
              icon={<SwapIcon width={28} height={28} />}
              onPress={() => {
                track(PORTFOLIO_EVENTS.openSwap);
                setActiveSheet({ kind: "swap", nonce: nextSheetNonce() });
              }}
            />
            {activeBridgeWallet ? (
              <WalletAction
                label="Bridge"
                icon={<BridgeIcon width={28} height={28} />}
                onPress={() => {
                  track(BRIDGE_EVENTS.outOpened);
                  setActiveSheet({
                    kind: "bridge",
                    wallet: activeBridgeWallet,
                    nonce: nextSheetNonce(),
                  });
                }}
              />
            ) : null}
            {shieldedBalances.length > 0 ? (
              <WalletAction
                label="Unshield"
                icon={<ShieldOff size={28} color="#000" />}
                onPress={() => {
                  void refreshShieldedBalances();
                  setActiveSheet({ kind: "unshield", nonce: nextSheetNonce() });
                }}
              />
            ) : null}
          </View>

          <IncomingBridge walletAddress={walletAddress} />

          <View style={{ flex: 1 }}>
            <WalletCategoryGrid
              earnUsd={earnUsd}
              earnLoading={earnLoading}
              // Two lines fit here; the Earn screen shows the full reason.
              earnError={
                earnNeedsSignIn ? "Sign in to view your balance." : earnError
              }
              earnApyBps={earnApyBps}
              earnMaxUsd={earnMaxUsd}
              earnMaxLoading={walletAddress != null && !earnMaxLoaded}
              earnMaxApyBps={
                earnMaxSummary?.realizedApyBps ??
                earnMaxSummary?.forecastApyBps ??
                null
              }
              assetsUsd={assetsUsd}
              topAssetIcons={topAssetIcons}
              hasAssets={hasAssets}
              assetsLoading={isHoldingsLoading && tokenHoldings.length === 0}
              hasAnyFunds={hasAnyFunds}
              isBalanceHidden={isBalanceHidden}
              onPressEarn={() => router.navigate(buildEarnHref())}
              onPressEarnMax={() => router.navigate("/(tabs)/earn-max")}
              onPressAssets={(rect) => router.push(buildAssetsHref(rect))}
              onPressReceive={openReceive}
              onPressReferrals={() => router.navigate("/(tabs)/referrals")}
            />
          </View>
        </View>
      </ScrollView>

      <SendSheet
        open={activeSheet?.kind === "send"}
        openNonce={activeSheet?.kind === "send" ? activeSheet.nonce : undefined}
        onClose={() => closeSheet("send")}
        solBalanceLamports={solBalanceLamports}
        solPriceUsd={solPriceUsd}
        tokenHoldings={tokenHoldings}
        tokenDetailsByMint={tokenDetailsByMint}
        onSendComplete={handleSendComplete}
      />

      <ReceiveSheetModal
        open={activeSheet?.kind === "receive"}
        openNonce={
          activeSheet?.kind === "receive" ? activeSheet.nonce : undefined
        }
        tab={receiveTab ?? "Solana"}
        onTabChange={handleReceiveTabChange}
        onClose={() => closeSheet("receive")}
        walletAddress={walletAddress}
        bridge={receiveBridge}
      />

      <BridgeOutSheet
        open={
          activeSheet?.kind === "bridge" &&
          activeSheet.wallet === activeBridgeWallet
        }
        openNonce={
          activeSheet?.kind === "bridge" ? activeSheet.nonce : undefined
        }
        walletAddress={activeBridgeWallet}
        priceUsd={bridgePriceUsd}
        onClose={(submitted) => {
          closeSheet("bridge");
          if (submitted) void requestRefresh("mutation");
        }}
      />

      <SwapSheet
        open={activeSheet?.kind === "swap"}
        openNonce={activeSheet?.kind === "swap" ? activeSheet.nonce : undefined}
        onClose={() => closeSheet("swap")}
        walletAddress={walletAddress}
        tokenHoldings={tokenHoldings}
        tokenDetailsByMint={tokenDetailsByMint}
        onSwapComplete={handleSwapComplete}
      />

      <UnshieldSheet
        open={activeSheet?.kind === "unshield"}
        openNonce={
          activeSheet?.kind === "unshield" ? activeSheet.nonce : undefined
        }
        onClose={() => closeSheet("unshield")}
        balances={shieldedBalances}
        executeUnshield={executeUnshield}
        tokenHoldings={tokenHoldings}
        tokenDetailsByMint={tokenDetailsByMint}
        onUnshieldComplete={() => void requestRefresh("mutation")}
      />
    </View>
  );
}

const styles = StyleSheet.create({
  balanceCell: {
    paddingTop: 16,
    paddingBottom: 8,
    paddingHorizontal: 16,
  },
  balanceRow: {
    flexDirection: "row",
    alignItems: "center",
    paddingVertical: 8,
  },
  balanceSkeleton: {
    width: 176,
    height: 48,
    borderRadius: 12,
  },
  balanceText: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 40,
    lineHeight: 48,
    letterSpacing: -0.44,
    color: "#000000",
    fontVariant: ["tabular-nums"],
    flexShrink: 1,
  },
  balanceCents: {
    color: "#AFADB3",
  },
  eyeButton: {
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: "center",
    justifyContent: "center",
    marginLeft: 2,
  },
  walletErrorBox: {
    backgroundColor: "rgba(0, 0, 0, 0.04)",
    borderRadius: 20,
    padding: 16,
    gap: 12,
    alignItems: "flex-start",
  },
  walletErrorText: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: "#000000",
  },
  retryButton: {
    flexDirection: "row",
    alignItems: "center",
    gap: 6,
    backgroundColor: "#000000",
    borderRadius: 9999,
    paddingHorizontal: 16,
    paddingVertical: 8,
  },
  retryButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#FFFFFF",
  },
  actionsRow: {
    flexDirection: "row",
    alignItems: "flex-start",
    paddingTop: 8,
    paddingBottom: 16,
  },
  actionItem: {
    flex: 1,
    alignItems: "center",
    justifyContent: "center",
    gap: 8,
  },
  actionCircle: {
    width: 60,
    height: 60,
    borderRadius: 30,
    backgroundColor: "rgba(0, 0, 0, 0.04)",
    alignItems: "center",
    justifyContent: "center",
  },
  actionLabel: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: "#8A8A8E",
    textAlign: "center",
  },
  pressed: {
    opacity: 0.65,
  },
});
