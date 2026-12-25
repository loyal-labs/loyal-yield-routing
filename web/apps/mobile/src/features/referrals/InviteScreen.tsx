import {
  BottomSheetBackdrop,
  BottomSheetModal,
  BottomSheetScrollView,
} from "@gorhom/bottom-sheet";
import type { ReferralFriend, Referrals } from "@loyal-labs/api";
import * as Clipboard from "expo-clipboard";
import * as Haptics from "expo-haptics";
import { useFocusEffect } from "expo-router";
import { X } from "lucide-react-native";
import {
  memo,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  FlatList,
  RefreshControl,
  StyleSheet,
  useWindowDimensions,
} from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { Skeleton } from "@/components/Skeleton";
import { TAB_BAR_HEIGHT } from "@/components/TabBar";
import { withTapHaptic } from "@/lib/haptics";
import { Pressable, ScrollView, Text, View } from "@/tw";

import HelpIcon from "../../../assets/images/referrals/icon-help.svg";
import MascotBlue from "../../../assets/images/referrals/mascot-blue.svg";
import MascotPurple from "../../../assets/images/referrals/mascot-purple.svg";
import MascotYellow from "../../../assets/images/referrals/mascot-yellow.svg";
import StepDepositIcon from "../../../assets/images/referrals/step-deposit.svg";
import StepRewardsIcon from "../../../assets/images/referrals/step-rewards.svg";
import StepShareIcon from "../../../assets/images/referrals/step-share.svg";

import { referralAvatarComponent } from "./avatars";
import { REFERRAL_COPY } from "./copy";
import {
  displayReferralLink,
  formatFriendRewardAmount,
  formatJoinedDate,
  splitMicroUsdcUsd,
  sumFriendEarnedMicro,
  walletLabel,
} from "./format";
import { useReferrals } from "./use-referrals";

const COLOR_PRIMARY = "#000000";
const COLOR_SECONDARY = "#8A8A8E";
const COLOR_TERTIARY = "#AFADB3";
const COLOR_SURFACE_ALPHA = "rgba(0, 0, 0, 0.04)";
const REWARD_COL_WIDTH = 84;

const REFERRAL_STEPS = [
  {
    Icon: StepShareIcon,
    title: "Share your referral link",
    body: "Copy your link and share it with friends.",
  },
  {
    Icon: StepDepositIcon,
    title: "Your friends deposit into Earn MAX",
    body: "They join through your link and deposit funds. Your rewards are calculated on their deposits after the entry fee.",
  },
  {
    Icon: StepRewardsIcon,
    title: "Earn rewards in Earn MAX shares",
    body: "Your friends’ performance fees fund your payouts. Any unpaid rewards carry over for each friend.",
  },
] as const;

function ReferralArtwork() {
  return (
    <View style={styles.artwork} accessibilityElementsHidden>
      <View style={styles.artworkBlueWrap}>
        <View style={styles.artworkBlueTile}>
          <View style={styles.artworkBlueMascot}>
            <MascotBlue width={69.54} height={55.63} />
          </View>
        </View>
      </View>
      <View style={styles.artworkPurpleWrap}>
        <View style={styles.artworkPurpleTile}>
          <View style={styles.artworkPurpleMascot}>
            <MascotPurple width={70.54} height={59.36} />
          </View>
        </View>
      </View>
      <View style={styles.artworkYellowWrap}>
        <View style={styles.artworkYellowTile}>
          <View style={styles.artworkYellowMascot}>
            <MascotYellow width={70.54} height={59.36} />
          </View>
        </View>
      </View>
    </View>
  );
}

function ReferralLinkCard({
  link,
  topInset = false,
}: {
  link: string;
  topInset?: boolean;
}) {
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 1800);
    return () => clearTimeout(timer);
  }, [copied]);

  const handleCopy = useCallback(async () => {
    if (!link) return;
    await Clipboard.setStringAsync(link);
    void Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success);
    setCopied(true);
  }, [link]);

  return (
    <View style={[styles.linkOuter, topInset && styles.linkOuterTopInset]}>
      <View style={styles.linkCard}>
        <View style={styles.linkMiddle}>
          <Text style={styles.linkLabel}>{REFERRAL_COPY.yourLink}</Text>
          <Text
            style={styles.linkValue}
            numberOfLines={1}
            ellipsizeMode="tail"
            selectable
          >
            {displayReferralLink(link)}
          </Text>
        </View>
        <View style={styles.linkActionWrap}>
          <Pressable
            onPress={() => void handleCopy()}
            accessibilityRole="button"
            accessibilityLabel={copied ? REFERRAL_COPY.copied : REFERRAL_COPY.copy}
            hitSlop={6}
            style={({ pressed }) => [
              styles.copyButton,
              pressed && styles.copyButtonPressed,
            ]}
          >
            <Text style={styles.copyButtonText}>
              {copied ? REFERRAL_COPY.copied : REFERRAL_COPY.copy}
            </Text>
          </Pressable>
        </View>
      </View>
    </View>
  );
}

function ReferralExplainer({
  rewardsActive,
  linkSlot,
}: {
  rewardsActive: boolean;
  linkSlot?: ReactNode;
}) {
  const title = rewardsActive
    ? "Refer friends and earn rewards"
    : "Invite friends";
  const subtitle = rewardsActive
    ? "Earn 0.3% a year on your friends’ Earn MAX deposits after the entry fee. Get paid in Earn MAX shares."
    : "Share your link to invite someone to Loyal.";

  return (
    <View style={styles.explainer}>
      <View style={styles.heroBlock}>
        <ReferralArtwork />
        <View style={styles.heroCopy}>
          <Text style={styles.heroTitle}>{title}</Text>
          <Text style={styles.heroSubtitle}>{subtitle}</Text>
        </View>
      </View>

      {linkSlot}

      {rewardsActive ? (
        <View style={styles.stepsList}>
          {REFERRAL_STEPS.map(({ Icon, title: stepTitle, body }) => (
            <View key={stepTitle} style={styles.stepCell}>
              <View style={styles.stepIconWrap}>
                <Icon width={24} height={24} />
              </View>
              <View style={styles.stepBody}>
                <Text style={styles.stepTitle}>{stepTitle}</Text>
                <Text style={styles.stepDescription}>{body}</Text>
              </View>
            </View>
          ))}
        </View>
      ) : null}
    </View>
  );
}

function ReferralHelpSheet({
  open,
  onClose,
  rewardsActive,
}: {
  open: boolean;
  onClose: () => void;
  rewardsActive: boolean;
}) {
  const sheetRef = useRef<BottomSheetModal>(null);
  const insets = useSafeAreaInsets();
  const { height } = useWindowDimensions();
  const maxContentHeight = Math.floor(height - insets.top - 24);

  useEffect(() => {
    if (open) {
      sheetRef.current?.present();
    } else {
      sheetRef.current?.dismiss();
    }
  }, [open]);

  const handleClose = useCallback(() => {
    sheetRef.current?.dismiss();
  }, []);

  const renderBackdrop = useCallback(
    (props: React.ComponentProps<typeof BottomSheetBackdrop>) => (
      <BottomSheetBackdrop
        {...props}
        disappearsOnIndex={-1}
        appearsOnIndex={0}
        opacity={0.2}
      />
    ),
    [],
  );

  return (
    <BottomSheetModal
      ref={sheetRef}
      enableDynamicSizing
      maxDynamicContentSize={maxContentHeight}
      enablePanDownToClose
      backdropComponent={renderBackdrop}
      onDismiss={onClose}
      handleComponent={null}
      backgroundStyle={styles.sheetBackground}
    >
      <BottomSheetScrollView
        showsVerticalScrollIndicator={false}
        contentContainerStyle={[
          styles.sheetContent,
          { paddingBottom: Math.max(insets.bottom, 20) + 12 },
        ]}
      >
        <ReferralExplainer rewardsActive={rewardsActive} />
        <Pressable
          onPress={withTapHaptic(handleClose)}
          accessibilityRole="button"
          accessibilityLabel="Close"
          hitSlop={8}
          style={({ pressed }) => [
            styles.sheetCloseButton,
            pressed && styles.pressedFade,
          ]}
        >
          <X size={22} color="#1C1C1E" strokeWidth={2} />
        </Pressable>
      </BottomSheetScrollView>
    </BottomSheetModal>
  );
}

const FriendRow = memo(function FriendRow({
  friend,
  showRewards,
}: {
  friend: ReferralFriend;
  showRewards: boolean;
}) {
  const wallet = walletLabel(friend);
  const joined = formatJoinedDate(friend.bound_at);
  const Avatar = referralAvatarComponent(`${wallet}:${friend.bound_at}`);
  const earnings = friend.earnings;
  const pendingText = earnings
    ? formatFriendRewardAmount(earnings.outstanding_micro_usdc, {
        minimum: Boolean(earnings.has_history_gap),
      })
    : "–";
  const receivedText = earnings
    ? formatFriendRewardAmount(earnings.paid_micro_usdc)
    : "–";
  const receivedMuted = receivedText === "–";

  return (
    <View style={styles.friendRow}>
      <View style={styles.friendLeft}>
        <View style={styles.avatarWrap}>
          <View style={styles.avatarBox}>
            <Avatar width={48} height={48} />
          </View>
        </View>
        <View style={styles.friendMeta}>
          <Text style={styles.friendWallet} numberOfLines={1}>
            {wallet}
          </Text>
          {joined ? (
            <Text style={styles.friendDate} numberOfLines={1}>
              {joined}
            </Text>
          ) : null}
        </View>
      </View>

      {showRewards ? (
        <View style={styles.rewardColumns}>
          <View style={styles.rewardCell}>
            <Text
              style={styles.pendingAmount}
              numberOfLines={1}
              adjustsFontSizeToFit
              minimumFontScale={0.78}
            >
              {pendingText}
            </Text>
          </View>
          <View style={styles.rewardCell}>
            <Text
              style={
                receivedMuted ? styles.receivedAmountMuted : styles.receivedAmount
              }
              numberOfLines={1}
              adjustsFontSizeToFit
              minimumFontScale={0.78}
            >
              {receivedText}
            </Text>
          </View>
        </View>
      ) : null}
    </View>
  );
});

function ReferralSkeleton({ topInset }: { topInset: number }) {
  return (
    <View style={[styles.skeletonContainer, { paddingTop: topInset + 32 }]}>
      <Skeleton style={styles.skeletonArtwork} />
      <Skeleton style={styles.skeletonTitle} />
      <Skeleton style={styles.skeletonSubtitle} />
      <Skeleton style={styles.skeletonLinkCard} />
      <View style={styles.skeletonSteps}>
        <Skeleton style={styles.skeletonStepRow} />
        <Skeleton style={styles.skeletonStepRow} />
        <Skeleton style={styles.skeletonStepRow} />
      </View>
    </View>
  );
}

function ActiveReferralsView({
  data,
  isRefreshing,
  onRefresh,
  bottomPadding,
}: {
  data: Referrals;
  isRefreshing: boolean;
  onRefresh: () => void;
  bottomPadding: number;
}) {
  const insets = useSafeAreaInsets();
  const [helpOpen, setHelpOpen] = useState(false);

  const rewardsActive = data.rewards_active === true;
  const totals = useMemo(
    () => sumFriendEarnedMicro(data.friends),
    [data.friends],
  );
  const showRewards = rewardsActive || totals.hasEarnings;
  const totalEarned = useMemo(
    () => splitMicroUsdcUsd(totals.totalMicro),
    [totals.totalMicro],
  );
  const totalPrefix =
    totals.hasHistoryGap && totals.totalMicro > BigInt(0) ? "≥ " : "";

  const renderItem = useCallback(
    ({ item }: { item: ReferralFriend }) => (
      <FriendRow friend={item} showRewards={showRewards} />
    ),
    [showRewards],
  );

  const keyExtractor = useCallback(
    (friend: ReferralFriend, index: number) =>
      `${friend.bound_at}:${walletLabel(friend)}:${index}`,
    [],
  );

  const listHeader = useMemo(
    () => (
      <View>
        {showRewards ? (
          <View style={styles.totalBlock}>
            <Text style={styles.totalLabel}>Total earned</Text>
            {totals.hasEarnings ? (
              <Text style={styles.totalAmount}>
                {`${totalPrefix}${totalEarned.whole}`}
                <Text style={styles.totalFraction}>{totalEarned.fraction}</Text>
              </Text>
            ) : (
              <Text style={styles.totalPlaceholder}>–</Text>
            )}
          </View>
        ) : null}

        <ReferralLinkCard link={data.link} topInset />

        <View style={styles.groupHeader}>
          <View style={styles.groupTitleWrap}>
            <Text style={styles.groupTitle} numberOfLines={1}>
              Invited friends
              <Text style={styles.groupCount}>{` · ${data.friends.length}`}</Text>
            </Text>
          </View>
          {showRewards ? (
            <View style={styles.rewardColumns}>
              <Text style={styles.columnHeader}>Pending</Text>
              <Text style={styles.columnHeader}>Received</Text>
            </View>
          ) : null}
        </View>

        {showRewards && !totals.hasEarnings ? (
          <Text style={styles.noticeText}>
            Referral earnings are unavailable.
          </Text>
        ) : null}
      </View>
    ),
    [
      data.friends.length,
      data.link,
      showRewards,
      totalEarned.fraction,
      totalEarned.whole,
      totalPrefix,
      totals.hasEarnings,
    ],
  );

  const listFooter = totals.hasHistoryGap ? (
    <Text style={styles.footerNotice}>
      Some deposit history is missing. Pending shows verified minimums.
    </Text>
  ) : null;

  return (
    <View className="flex-1 bg-white">
      <View style={[styles.appBar, { paddingTop: insets.top + 8 }]}>
        <Text style={styles.appBarTitle} numberOfLines={1}>
          Referral Program
        </Text>
        <Pressable
          onPress={withTapHaptic(() => setHelpOpen(true))}
          accessibilityRole="button"
          accessibilityLabel="How referrals work"
          hitSlop={6}
          style={({ pressed }) => [
            styles.helpButton,
            pressed && styles.pressedFade,
          ]}
        >
          <HelpIcon width={44} height={44} />
        </Pressable>
      </View>

      <FlatList
        data={data.friends}
        keyExtractor={keyExtractor}
        renderItem={renderItem}
        ListHeaderComponent={listHeader}
        ListFooterComponent={listFooter}
        showsVerticalScrollIndicator={false}
        refreshControl={
          <RefreshControl refreshing={isRefreshing} onRefresh={onRefresh} />
        }
        contentContainerStyle={{ paddingBottom: bottomPadding }}
      />

      <ReferralHelpSheet
        open={helpOpen}
        onClose={() => setHelpOpen(false)}
        rewardsActive={rewardsActive}
      />
    </View>
  );
}

export function InviteScreen() {
  const insets = useSafeAreaInsets();
  const { data, failed, authRequired, signInError, refresh } = useReferrals();
  const [isRefreshing, setIsRefreshing] = useState(false);
  const hasMountedRef = useRef(false);

  const bottomPadding = TAB_BAR_HEIGHT + Math.max(insets.bottom, 12) + 24;

  useFocusEffect(
    useCallback(() => {
      if (!hasMountedRef.current) {
        hasMountedRef.current = true;
        return;
      }
      void refresh();
    }, [refresh]),
  );

  const handleRefresh = useCallback(async () => {
    setIsRefreshing(true);
    try {
      await refresh({ signIn: authRequired });
    } finally {
      setIsRefreshing(false);
    }
  }, [authRequired, refresh]);

  const handleRetry = useCallback(() => {
    void refresh({ signIn: true });
  }, [refresh]);

  if (!data) {
    if (failed) {
      return (
        <View
          className="flex-1 bg-white"
          style={[
            styles.centerState,
            { paddingTop: insets.top, paddingBottom: bottomPadding },
          ]}
        >
          <Text style={styles.errorMessage}>
            {authRequired
              ? signInError ?? REFERRAL_COPY.signInRequired
              : REFERRAL_COPY.unavailable}
          </Text>
          <Pressable
            onPress={withTapHaptic(handleRetry)}
            accessibilityRole="button"
            accessibilityLabel={
              authRequired ? REFERRAL_COPY.signIn : REFERRAL_COPY.retry
            }
            style={({ pressed }) => [
              styles.retryButton,
              pressed && styles.copyButtonPressed,
            ]}
          >
            <Text style={styles.retryButtonText}>
              {authRequired ? REFERRAL_COPY.signIn : REFERRAL_COPY.retry}
            </Text>
          </Pressable>
        </View>
      );
    }

    return (
      <View className="flex-1 bg-white">
        <ReferralSkeleton topInset={insets.top} />
      </View>
    );
  }

  if (data.friends.length > 0) {
    return (
      <ActiveReferralsView
        data={data}
        isRefreshing={isRefreshing}
        onRefresh={() => void handleRefresh()}
        bottomPadding={bottomPadding}
      />
    );
  }

  const rewardsActive = data.rewards_active === true;

  return (
    <View className="flex-1 bg-white">
      <ScrollView
        className="flex-1"
        showsVerticalScrollIndicator={false}
        alwaysBounceVertical
        refreshControl={
          <RefreshControl
            refreshing={isRefreshing}
            onRefresh={() => void handleRefresh()}
          />
        }
        contentContainerStyle={{
          paddingTop: insets.top,
          paddingBottom: bottomPadding,
        }}
      >
        <ReferralExplainer
          rewardsActive={rewardsActive}
          linkSlot={<ReferralLinkCard link={data.link} />}
        />
      </ScrollView>
    </View>
  );
}

const styles = StyleSheet.create({
  explainer: {
    width: "100%",
    alignItems: "center",
  },
  heroBlock: {
    width: "100%",
    alignItems: "center",
    paddingHorizontal: 24,
    paddingVertical: 32,
    gap: 20,
  },
  artwork: {
    width: 192,
    height: 128,
    position: "relative",
  },
  artworkBlueWrap: {
    position: "absolute",
    left: 98.6,
    top: 47.56,
    width: 78.44,
    height: 78.44,
    alignItems: "center",
    justifyContent: "center",
  },
  artworkBlueTile: {
    width: 66.5,
    height: 66.5,
    borderRadius: 16.62,
    borderCurve: "continuous",
    backgroundColor: "#51B2F9",
    overflow: "hidden",
    transform: [{ rotate: "11.52deg" }],
  },
  artworkBlueMascot: {
    position: "absolute",
    left: 8.31,
    top: 15.05,
  },
  artworkPurpleWrap: {
    position: "absolute",
    left: 15.47,
    top: 44.44,
    width: 79.48,
    height: 79.48,
    alignItems: "center",
    justifyContent: "center",
  },
  artworkPurpleTile: {
    width: 66.5,
    height: 66.5,
    borderRadius: 16.625,
    borderCurve: "continuous",
    backgroundColor: "#4E49FF",
    overflow: "hidden",
    transform: [{ rotate: "-12.68deg" }],
  },
  artworkPurpleMascot: {
    position: "absolute",
    left: 8.32,
    top: 11.36,
  },
  artworkYellowWrap: {
    position: "absolute",
    left: 60.15,
    top: 6,
    width: 72.45,
    height: 72.45,
    alignItems: "center",
    justifyContent: "center",
  },
  artworkYellowTile: {
    width: 66.5,
    height: 66.5,
    borderRadius: 16.625,
    borderCurve: "continuous",
    backgroundColor: "#FFD41B",
    overflow: "hidden",
    transform: [{ rotate: "5.39deg" }],
  },
  artworkYellowMascot: {
    position: "absolute",
    left: 8.32,
    top: 11.36,
  },
  heroCopy: {
    width: "100%",
    alignItems: "center",
    gap: 12,
  },
  heroTitle: {
    fontFamily: "Geist_700Bold",
    fontSize: 28,
    lineHeight: 32,
    color: COLOR_PRIMARY,
    textAlign: "center",
    textTransform: "uppercase",
  },
  heroSubtitle: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    color: COLOR_SECONDARY,
    textAlign: "center",
  },
  linkOuter: {
    width: "100%",
    paddingHorizontal: 16,
    paddingBottom: 16,
  },
  linkOuterTopInset: {
    paddingTop: 8,
  },
  linkCard: {
    width: "100%",
    flexDirection: "row",
    alignItems: "center",
    backgroundColor: COLOR_SURFACE_ALPHA,
    borderRadius: 16,
    borderCurve: "continuous",
    paddingHorizontal: 16,
  },
  linkMiddle: {
    flex: 1,
    minWidth: 0,
    paddingVertical: 8,
    gap: 2,
  },
  linkLabel: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_SECONDARY,
  },
  linkValue: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.187,
    color: COLOR_PRIMARY,
  },
  linkActionWrap: {
    paddingLeft: 12,
    justifyContent: "center",
  },
  copyButton: {
    backgroundColor: COLOR_PRIMARY,
    borderRadius: 40,
    minWidth: 88,
    paddingHorizontal: 16,
    paddingVertical: 10,
    alignItems: "center",
    justifyContent: "center",
  },
  copyButtonPressed: {
    opacity: 0.85,
    transform: [{ scale: 0.97 }],
  },
  copyButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 13,
    lineHeight: 16,
    color: "#FFFFFF",
    textAlign: "center",
  },
  stepsList: {
    width: "100%",
    paddingVertical: 8,
  },
  stepCell: {
    width: "100%",
    flexDirection: "row",
    alignItems: "flex-start",
    paddingHorizontal: 16,
  },
  stepIconWrap: {
    paddingRight: 12,
    paddingVertical: 9,
  },
  stepBody: {
    flex: 1,
    minWidth: 0,
    paddingVertical: 8,
    gap: 2,
  },
  stepTitle: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: COLOR_PRIMARY,
  },
  stepDescription: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_SECONDARY,
  },
  appBar: {
    flexDirection: "row",
    alignItems: "center",
    paddingLeft: 16,
    paddingRight: 8,
    paddingBottom: 8,
    backgroundColor: "#FFFFFF",
  },
  appBarTitle: {
    flex: 1,
    fontFamily: "Geist_600SemiBold",
    fontSize: 22,
    lineHeight: 28,
    color: COLOR_PRIMARY,
    paddingVertical: 8,
  },
  helpButton: {
    width: 44,
    height: 44,
    alignItems: "center",
    justifyContent: "center",
    marginLeft: 12,
  },
  pressedFade: {
    opacity: 0.65,
  },
  totalBlock: {
    paddingHorizontal: 16,
    paddingVertical: 8,
    gap: 2,
  },
  totalLabel: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    color: COLOR_SECONDARY,
  },
  totalAmount: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 40,
    lineHeight: 48,
    letterSpacing: -0.44,
    color: COLOR_PRIMARY,
    fontVariant: ["tabular-nums"],
  },
  totalFraction: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 40,
    lineHeight: 48,
    letterSpacing: -0.44,
    color: COLOR_TERTIARY,
    fontVariant: ["tabular-nums"],
  },
  totalPlaceholder: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 40,
    lineHeight: 48,
    letterSpacing: -0.44,
    color: COLOR_TERTIARY,
  },
  groupHeader: {
    flexDirection: "row",
    alignItems: "flex-end",
    paddingHorizontal: 16,
    paddingTop: 4,
  },
  groupTitleWrap: {
    flex: 1,
    minWidth: 0,
    paddingTop: 10,
    paddingBottom: 8,
  },
  groupTitle: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: COLOR_PRIMARY,
  },
  groupCount: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: COLOR_TERTIARY,
  },
  rewardColumns: {
    flexDirection: "row",
    alignItems: "center",
    width: REWARD_COL_WIDTH * 2,
  },
  columnHeader: {
    width: REWARD_COL_WIDTH,
    paddingLeft: 8,
    paddingTop: 12,
    paddingBottom: 8,
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_SECONDARY,
    textAlign: "right",
  },
  friendRow: {
    flexDirection: "row",
    alignItems: "center",
    paddingHorizontal: 16,
  },
  friendLeft: {
    flex: 1,
    minWidth: 0,
    flexDirection: "row",
    alignItems: "center",
  },
  avatarWrap: {
    paddingVertical: 6,
    paddingRight: 12,
  },
  avatarBox: {
    width: 48,
    height: 48,
    borderRadius: 12,
    borderCurve: "continuous",
    overflow: "hidden",
  },
  friendMeta: {
    flex: 1,
    minWidth: 0,
    paddingVertical: 8,
    gap: 2,
  },
  friendWallet: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.187,
    color: COLOR_PRIMARY,
  },
  friendDate: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    letterSpacing: -0.165,
    color: COLOR_SECONDARY,
  },
  rewardCell: {
    width: REWARD_COL_WIDTH,
    paddingLeft: 8,
    paddingVertical: 11,
    alignItems: "flex-end",
  },
  pendingAmount: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.187,
    color: COLOR_SECONDARY,
    textAlign: "right",
    fontVariant: ["tabular-nums"],
  },
  receivedAmount: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.187,
    color: COLOR_PRIMARY,
    textAlign: "right",
    fontVariant: ["tabular-nums"],
  },
  receivedAmountMuted: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.187,
    color: COLOR_SECONDARY,
    textAlign: "right",
    fontVariant: ["tabular-nums"],
  },
  noticeText: {
    fontFamily: "Geist_400Regular",
    fontSize: 13,
    lineHeight: 18,
    color: COLOR_SECONDARY,
    paddingHorizontal: 16,
    paddingBottom: 8,
  },
  footerNotice: {
    fontFamily: "Geist_400Regular",
    fontSize: 13,
    lineHeight: 18,
    color: COLOR_SECONDARY,
    paddingHorizontal: 16,
    paddingTop: 8,
  },
  sheetBackground: {
    backgroundColor: "#FFFFFF",
    borderTopLeftRadius: 32,
    borderTopRightRadius: 32,
  },
  sheetContent: {
    paddingTop: 8,
    position: "relative",
  },
  sheetCloseButton: {
    position: "absolute",
    top: 12,
    right: 12,
    zIndex: 10,
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: "center",
    justifyContent: "center",
  },
  centerState: {
    flex: 1,
    alignItems: "center",
    justifyContent: "center",
    paddingHorizontal: 32,
    gap: 16,
  },
  errorMessage: {
    fontFamily: "Geist_400Regular",
    fontSize: 16,
    lineHeight: 22,
    color: COLOR_SECONDARY,
    textAlign: "center",
  },
  retryButton: {
    backgroundColor: COLOR_PRIMARY,
    borderRadius: 40,
    paddingHorizontal: 24,
    paddingVertical: 12,
  },
  retryButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#FFFFFF",
  },
  skeletonContainer: {
    flex: 1,
    alignItems: "center",
    paddingHorizontal: 16,
  },
  skeletonArtwork: {
    width: 192,
    height: 128,
    borderRadius: 24,
  },
  skeletonTitle: {
    width: 240,
    height: 32,
    borderRadius: 8,
    marginTop: 20,
  },
  skeletonSubtitle: {
    width: 280,
    height: 44,
    borderRadius: 8,
    marginTop: 12,
  },
  skeletonLinkCard: {
    width: "100%",
    height: 60,
    borderRadius: 16,
    marginTop: 32,
  },
  skeletonSteps: {
    width: "100%",
    gap: 12,
    marginTop: 24,
  },
  skeletonStepRow: {
    width: "100%",
    height: 56,
    borderRadius: 16,
  },
});
