import { useRouter } from "expo-router";
import { Check } from "lucide-react-native";
import { StyleSheet } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { Skeleton } from "@/components/Skeleton";
import { useCopyAddress } from "@/features/receive/ReceiveAddress";
import { withTapHaptic } from "@/lib/haptics";
import { getSolanaEnv } from "@/lib/solana/rpc/connection";
import { Pressable, Text, View } from "@/tw";

import HeaderAvatar from "../../../assets/images/wallet/header-avatar.svg";
import CopyIcon from "../../../assets/images/wallet/icon-copy.svg";
import LibraryIcon from "../../../assets/images/wallet/icon-library.svg";
import SettingsIcon from "../../../assets/images/wallet/icon-settings.svg";

export function formatHeaderAddress(address: string | null): string {
  if (!address) return "";
  if (address.length <= 10) return address;
  return `${address.slice(0, 4)}…${address.slice(-4)}`;
}

type WalletHomeHeaderProps = {
  walletAddress: string | null;
  isLoading?: boolean;
};

export function WalletHomeHeader({
  walletAddress,
  isLoading = false,
}: WalletHomeHeaderProps) {
  const insets = useSafeAreaInsets();
  const router = useRouter();
  const { copied, copy } = useCopyAddress(walletAddress);
  const solanaEnv = getSolanaEnv();

  const addressLabel = formatHeaderAddress(walletAddress);

  return (
    <View style={[styles.container, { paddingTop: insets.top + 8 }]}>
      <View style={styles.controls}>
        <View style={styles.left}>
          <HeaderAvatar width={44} height={44} />

          {isLoading && !walletAddress ? (
            <Skeleton style={styles.addressSkeleton} />
          ) : walletAddress ? (
            <Pressable
              accessibilityRole="button"
              accessibilityLabel={
                copied ? "Wallet address copied" : "Copy wallet address"
              }
              hitSlop={8}
              onPress={copy}
              style={({ pressed }) => [
                styles.addressButton,
                pressed && styles.pressed,
              ]}
            >
              <Text style={styles.addressText} numberOfLines={1}>
                {copied ? "Copied!" : addressLabel}
              </Text>
              {copied ? (
                <Check size={18} color="#00BF76" strokeWidth={2.2} />
              ) : (
                <CopyIcon width={22} height={22} />
              )}
              {solanaEnv !== "mainnet" ? (
                <View style={styles.networkBadge}>
                  <Text style={styles.networkBadgeText}>{solanaEnv}</Text>
                </View>
              ) : null}
            </Pressable>
          ) : null}
        </View>

        <View style={styles.right}>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel="Library"
            hitSlop={6}
            onPress={withTapHaptic(() => router.navigate("/(tabs)/library"))}
            style={({ pressed }) => [
              styles.circleButton,
              pressed && styles.pressed,
            ]}
          >
            <LibraryIcon width={28} height={28} />
          </Pressable>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel="Settings"
            hitSlop={6}
            onPress={withTapHaptic(() => router.navigate("/(tabs)/profile"))}
            style={({ pressed }) => [
              styles.circleButton,
              pressed && styles.pressed,
            ]}
          >
            <SettingsIcon width={24} height={24} />
          </Pressable>
        </View>
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  container: {
    backgroundColor: "#FFFFFF",
    paddingBottom: 8,
    paddingHorizontal: 16,
  },
  controls: {
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "space-between",
  },
  left: {
    flex: 1,
    minWidth: 0,
    flexDirection: "row",
    alignItems: "center",
    gap: 12,
  },
  addressSkeleton: {
    width: 112,
    height: 22,
    borderRadius: 6,
  },
  addressButton: {
    flexDirection: "row",
    alignItems: "center",
    gap: 4,
    flexShrink: 1,
    minHeight: 36,
  },
  addressText: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    color: "#000000",
  },
  networkBadge: {
    marginLeft: 4,
    paddingHorizontal: 6,
    paddingVertical: 2,
    borderRadius: 999,
    backgroundColor: "rgba(0, 0, 0, 0.06)",
  },
  networkBadgeText: {
    fontFamily: "Geist_500Medium",
    fontSize: 11,
    lineHeight: 13,
    color: "#8A8A8E",
    textTransform: "capitalize",
  },
  right: {
    flexDirection: "row",
    alignItems: "center",
    gap: 8,
    paddingLeft: 12,
  },
  circleButton: {
    width: 44,
    height: 44,
    borderRadius: 22,
    backgroundColor: "rgba(0, 0, 0, 0.04)",
    alignItems: "center",
    justifyContent: "center",
  },
  pressed: {
    opacity: 0.65,
  },
});
