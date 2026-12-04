import { ChevronRight } from "lucide-react-native";
import { type ComponentRef, useCallback, useRef } from "react";
import {
  Image as RNImage,
  Pressable,
  StyleSheet,
  Text,
  View,
} from "react-native";

import { Skeleton } from "@/components/Skeleton";
import { EarnMaxIcon } from "@/features/earn-max/EarnMaxIcon";
import { withTapHaptic } from "@/lib/haptics";
import { HIDDEN_BALANCE_MASK } from "@/lib/wallet/balance-visibility";

import ChevronSmallWhite from "../../../../assets/images/wallet/chevron-small-white.svg";
import { formatApyBps, splitUsd } from "../model/format";
import type { CardSourceRect } from "../routes";
import { AssetsGlyph, EarnGlyph } from "./CategoryGlyphs";
import { WalletPromoCarousel } from "./WalletPromoCarousel";

type ProductTone = "earn" | "earn-max";

function ProductApyPill({
  apy,
  tone,
  loading,
}: {
  apy: number | null;
  tone: ProductTone;
  loading?: boolean;
}) {
  if (loading && apy == null) {
    return (
      <Skeleton
        style={[
          styles.apySkeleton,
          tone === "earn"
            ? styles.earnSkeletonTint
            : styles.earnMaxSkeletonTint,
        ]}
      />
    );
  }
  return (
    <View
      style={[
        styles.apyPill,
        tone === "earn" ? styles.earnApyPill : styles.earnMaxApyPill,
      ]}
    >
      <Text
        style={[
          styles.apyText,
          tone === "earn" ? styles.earnApyText : styles.earnMaxApyText,
        ]}
        numberOfLines={1}
      >
        {apy == null ? "—" : `${formatApyBps(apy)} APY`}
      </Text>
    </View>
  );
}

function ProductCard({
  tone,
  label,
  value,
  apy,
  loading,
  error,
  isBalanceHidden,
  onPress,
}: {
  tone: ProductTone;
  label: string;
  value: number | null;
  apy: number | null;
  loading?: boolean;
  error?: string | null;
  isBalanceHidden: boolean;
  onPress: () => void;
}) {
  const hasBalance = value != null && value > 0;
  const formatted = hasBalance ? splitUsd(value) : null;

  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={label}
      onPress={withTapHaptic(onPress)}
      style={({ pressed }) => [
        styles.productCard,
        tone === "earn" ? styles.earnCard : styles.earnMaxCard,
        pressed && styles.pressed,
      ]}
    >
      <View style={styles.productTopRow}>
        {tone === "earn" ? <EarnGlyph size={28} /> : <EarnMaxIcon size={28} />}
        <Text style={styles.productLabel} numberOfLines={1}>
          {label}
        </Text>
      </View>

      <View style={styles.productBottom}>
        <ProductApyPill apy={apy} tone={tone} loading={loading} />

        {error ? (
          <View style={styles.errorWrap}>
            <Text style={styles.productErrorText} numberOfLines={2}>
              {error}
            </Text>
          </View>
        ) : loading ? (
          <Skeleton
            style={[
              styles.valueSkeleton,
              tone === "earn"
                ? styles.earnSkeletonTint
                : styles.earnMaxSkeletonTint,
            ]}
          />
        ) : hasBalance && formatted ? (
          <Text
            style={styles.productValue}
            numberOfLines={1}
            adjustsFontSizeToFit
            minimumFontScale={0.78}
            accessibilityLabel={isBalanceHidden ? "Balance hidden" : undefined}
          >
            {isBalanceHidden ? (
              `$${HIDDEN_BALANCE_MASK}`
            ) : (
              <>
                {formatted.whole}
                <Text style={styles.productValueCents}>{formatted.cents}</Text>
              </>
            )}
          </Text>
        ) : (
          <View style={styles.startEarningRow}>
            <Text style={styles.startEarningText} numberOfLines={1}>
              Start earning
            </Text>
            <ChevronSmallWhite width={20} height={20} />
          </View>
        )}
      </View>
    </Pressable>
  );
}

function AssetsIconStack({ icons }: { icons: string[] }) {
  if (icons.length === 0) {
    return <AssetsGlyph size={28} />;
  }

  return (
    <View style={styles.iconStack} accessibilityElementsHidden>
      {icons.map((uri, index) => (
        <View
          key={`${uri}-${index}`}
          style={[
            styles.tokenIconCircle,
            index < icons.length - 1 ? styles.tokenIconOverlap : null,
            { zIndex: icons.length - index },
          ]}
        >
          <RNImage source={{ uri }} style={styles.tokenIconImage} />
        </View>
      ))}
    </View>
  );
}

export type WalletCategoryGridProps = {
  earnUsd: number | null;
  earnLoading?: boolean;
  earnError?: string | null;
  earnApyBps: number | null;
  earnMaxUsd: number | null;
  earnMaxLoading?: boolean;
  earnMaxApyBps: number | null;
  assetsUsd: number;
  topAssetIcons: string[];
  hasAssets: boolean;
  assetsLoading?: boolean;
  hasAnyFunds: boolean;
  isBalanceHidden: boolean;
  onPressEarn: () => void;
  onPressEarnMax: () => void;
  onPressAssets: (rect?: CardSourceRect) => void;
  onPressReceive: () => void;
  onPressReferrals: () => void;
};

export function WalletCategoryGrid({
  earnUsd,
  earnLoading,
  earnError,
  earnApyBps,
  earnMaxUsd,
  earnMaxLoading,
  earnMaxApyBps,
  assetsUsd,
  topAssetIcons,
  hasAssets,
  assetsLoading,
  hasAnyFunds,
  isBalanceHidden,
  onPressEarn,
  onPressEarnMax,
  onPressAssets,
  onPressReceive,
  onPressReferrals,
}: WalletCategoryGridProps) {
  const assetsCardRef = useRef<ComponentRef<typeof View>>(null);

  const handlePressAssets = useCallback(() => {
    const node = assetsCardRef.current;
    if (!node || typeof node.measureInWindow !== "function") {
      onPressAssets();
      return;
    }
    node.measureInWindow((x, y, width, height) => {
      if (width > 0 && height > 0) {
        onPressAssets({ x, y, width, height, usd: assetsUsd });
      } else {
        onPressAssets();
      }
    });
  }, [assetsUsd, onPressAssets]);

  const assetsFormatted = splitUsd(assetsUsd);
  const showReceiveCta = !hasAssets && !assetsLoading;

  return (
    <View style={styles.container}>
      <View style={styles.productsRow}>
        <ProductCard
          tone="earn"
          label="Earn"
          value={earnUsd}
          apy={earnApyBps}
          loading={earnLoading}
          error={earnError}
          isBalanceHidden={isBalanceHidden}
          onPress={onPressEarn}
        />
        <ProductCard
          tone="earn-max"
          label="Earn MAX"
          value={earnMaxUsd}
          apy={earnMaxApyBps}
          loading={earnMaxLoading}
          isBalanceHidden={isBalanceHidden}
          onPress={onPressEarnMax}
        />
      </View>

      <View ref={assetsCardRef} collapsable={false}>
        <Pressable
          accessibilityRole="button"
          accessibilityLabel="Assets"
          onPress={withTapHaptic(handlePressAssets)}
          style={({ pressed }) => [
            styles.assetsCard,
            pressed && styles.pressed,
          ]}
        >
          <View style={styles.assetsTopRow}>
            <AssetsIconStack icons={hasAssets ? topAssetIcons : []} />
            <View style={styles.assetsLabelRow}>
              <Text style={styles.assetsLabel}>Assets</Text>
              <ChevronRight size={16} color="#AFADB3" strokeWidth={2} />
            </View>
          </View>

          <View style={styles.assetsBottomRow}>
            {assetsLoading ? (
              <Skeleton style={styles.assetsSkeleton} />
            ) : (
              <Text
                style={styles.assetsValue}
                numberOfLines={1}
                accessibilityLabel={
                  isBalanceHidden ? "Assets balance hidden" : undefined
                }
              >
                {isBalanceHidden ? (
                  `$${HIDDEN_BALANCE_MASK}`
                ) : (
                  <>
                    {assetsFormatted.whole}
                    <Text style={styles.assetsValueCents}>
                      {assetsFormatted.cents}
                    </Text>
                  </>
                )}
              </Text>
            )}

            {showReceiveCta ? (
              <Pressable
                accessibilityRole="button"
                accessibilityLabel="Receive"
                onPress={(event) => {
                  event.stopPropagation?.();
                  withTapHaptic(onPressReceive)();
                }}
                style={({ pressed }) => [
                  styles.receiveButton,
                  pressed && styles.pressed,
                ]}
              >
                <Text style={styles.receiveButtonText}>Receive</Text>
              </Pressable>
            ) : null}
          </View>
        </Pressable>
      </View>

      <WalletPromoCarousel
        hasAnyFunds={hasAnyFunds}
        onPressReceive={onPressReceive}
        onPressReferrals={onPressReferrals}
        onPressEarn={onPressEarn}
      />
    </View>
  );
}

const styles = StyleSheet.create({
  container: {
    flex: 1,
    paddingHorizontal: 16,
    paddingVertical: 8,
    gap: 12,
  },
  productsRow: {
    flex: 1,
    minHeight: 132,
    flexDirection: "row",
    gap: 12,
  },
  productCard: {
    flex: 1,
    borderRadius: 26,
    padding: 16,
    justifyContent: "space-between",
    overflow: "hidden",
  },
  earnCard: {
    backgroundColor: "#0F0D13",
  },
  earnMaxCard: {
    backgroundColor: "#0088FF",
  },
  productTopRow: {
    flexDirection: "row",
    alignItems: "center",
    gap: 12,
  },
  productLabel: {
    flexShrink: 1,
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#FFFFFF",
  },
  productBottom: {
    gap: 4,
    alignItems: "flex-start",
    width: "100%",
  },
  apyPill: {
    borderRadius: 44,
    paddingHorizontal: 8,
    paddingVertical: 3,
    alignItems: "center",
    justifyContent: "center",
  },
  earnApyPill: {
    backgroundColor: "#00BF76",
  },
  earnMaxApyPill: {
    backgroundColor: "#FFFFFF",
  },
  apyText: {
    fontFamily: "Geist_500Medium",
    fontSize: 11,
    lineHeight: 13,
    letterSpacing: 0.06,
    paddingTop: 1,
  },
  earnApyText: {
    color: "#FFFFFF",
  },
  earnMaxApyText: {
    color: "#0088FF",
  },
  apySkeleton: {
    width: 72,
    height: 19,
    borderRadius: 44,
  },
  valueSkeleton: {
    width: 96,
    height: 24,
    borderRadius: 8,
  },
  earnSkeletonTint: {
    backgroundColor: "rgba(255, 255, 255, 0.16)",
  },
  earnMaxSkeletonTint: {
    backgroundColor: "rgba(255, 255, 255, 0.28)",
  },
  productValue: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 20,
    lineHeight: 24,
    color: "#FFFFFF",
    fontVariant: ["tabular-nums"],
  },
  productValueCents: {
    color: "rgba(255, 255, 255, 0.6)",
  },
  startEarningRow: {
    flexDirection: "row",
    alignItems: "center",
    paddingTop: 4,
  },
  startEarningText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#FFFFFF",
  },
  errorWrap: {
    paddingTop: 2,
  },
  productErrorText: {
    fontFamily: "Geist_400Regular",
    fontSize: 13,
    lineHeight: 17,
    color: "rgba(255, 255, 255, 0.78)",
  },
  assetsCard: {
    height: 96,
    borderRadius: 26,
    padding: 16,
    backgroundColor: "rgba(0, 0, 0, 0.04)",
    justifyContent: "space-between",
    overflow: "hidden",
  },
  assetsTopRow: {
    flexDirection: "row",
    alignItems: "center",
    gap: 8,
  },
  iconStack: {
    flexDirection: "row",
    alignItems: "center",
  },
  tokenIconCircle: {
    width: 28,
    height: 28,
    borderRadius: 14,
    overflow: "hidden",
    backgroundColor: "#FFFFFF",
    borderWidth: 0.5,
    borderColor: "rgba(0, 0, 0, 0.08)",
  },
  tokenIconOverlap: {
    marginRight: -12,
  },
  tokenIconImage: {
    width: "100%",
    height: "100%",
  },
  assetsLabelRow: {
    flexDirection: "row",
    alignItems: "center",
  },
  assetsLabel: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#8A8A8E",
  },
  assetsBottomRow: {
    flexDirection: "row",
    alignItems: "flex-end",
    justifyContent: "space-between",
  },
  assetsValue: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 20,
    lineHeight: 24,
    color: "#000000",
    fontVariant: ["tabular-nums"],
  },
  assetsValueCents: {
    color: "#AFADB3",
  },
  assetsSkeleton: {
    width: 96,
    height: 24,
    borderRadius: 8,
  },
  receiveButton: {
    backgroundColor: "#000000",
    borderRadius: 9999,
    paddingHorizontal: 16,
    paddingVertical: 8,
    alignItems: "center",
    justifyContent: "center",
  },
  receiveButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#FFFFFF",
  },
  pressed: {
    opacity: 0.72,
  },
});
