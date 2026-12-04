import * as Clipboard from "expo-clipboard";
import Constants from "expo-constants";
import * as Haptics from "expo-haptics";
import * as Linking from "expo-linking";
import { useRouter } from "expo-router";
import * as Updates from "expo-updates";
import {
  Bell,
  ChevronRight,
  CircleHelp,
  Fingerprint,
  Globe,
  Heart,
  Key,
  Lightbulb,
  Mail,
  MessageSquare,
  RotateCcw,
  Trash2,
  UserPlus,
} from "lucide-react-native";
import { useCallback, useEffect, useState } from "react";
import { PostHogMaskView } from "posthog-react-native";
import { Alert, Modal, StyleSheet, Switch } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { LogoHeader } from "@/components/LogoHeader";
import { REFERRAL_COPY } from "@/features/referrals/copy";
import { referralsEnabled } from "@/features/referrals/enabled";
import { ReferralClaimSetting } from "@/features/referrals/ReferralClaimSetting";
import { PrivyAccountCell } from "@/components/wallet/PrivyAccountCell";
import { PinPadInput } from "@/components/wallet/PinPadInput";
import { getShowTips, setShowTips } from "@/lib/settings";
import { analyticsEnabled, setAnalyticsEnabled } from "@/lib/analytics/analytics";
import { isBiometricAvailable } from "@/lib/wallet/biometrics";
import { WALLET_PIN_LENGTH } from "@/lib/wallet/pin";
import { isWalletUnlocked, useWallet } from "@/lib/wallet/wallet-provider";
import { Pressable, ScrollView, Text, View } from "@/tw";
import { TAB_BAR_HEIGHT } from "@/components/TabBar";

const SUPPORT_URL = "https://t.me/spacesymmetry";
const FEEDBACK_URL = "https://tally.so/r/ZjRpev";

function ExportSecretKeyCell({ readKey }: { readKey: () => string | null }) {
  const [key, setKey] = useState<string | null>(null);
  const close = () => setKey(null);
  return (
    <>
      <ProfileCell
        icon={<Key size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
        title="Export Secret Key"
        showChevron
        onPress={() => {
          if (process.env.EXPO_OS !== "web") {
            Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
          }
          const hex = readKey();
          if (hex) setKey(hex);
          else Alert.alert("Error", "Unable to export secret key");
        }}
      />
      {key && (
        <Modal transparent animationType="fade" onRequestClose={close}>
          <View className="flex-1 items-center justify-center bg-black/40 px-8">
            <PostHogMaskView
              accessibilityViewIsModal
              onAccessibilityEscape={close}
              style={{ width: "100%", maxWidth: 360, maxHeight: "90%" }}
            >
              <ScrollView
                className="rounded-2xl bg-white"
                contentContainerClassName="gap-4 p-5"
                bounces={false}
              >
                <Text accessibilityRole="header" className="text-lg font-semibold">
                  Secret Key
                </Text>
                <Text className="font-mono text-sm">{key}</Text>
                <View className="flex-row justify-end gap-4">
                  <Pressable
                    accessibilityRole="button"
                    className="min-h-11 min-w-11 items-center justify-center"
                    onPress={() => {
                      void Clipboard.setStringAsync(key);
                      close();
                    }}
                  >
                    <Text>Copy</Text>
                  </Pressable>
                  <Pressable
                    accessibilityRole="button"
                    className="min-h-11 min-w-11 items-center justify-center"
                    onPress={close}
                  >
                    <Text>Done</Text>
                  </Pressable>
                </View>
              </ScrollView>
            </PostHogMaskView>
          </View>
        </Modal>
      )}
    </>
  );
}

function SettingsSection({ children }: { children: React.ReactNode }) {
  return <View style={styles.section}>{children}</View>;
}

type CellProps = {
  icon: React.ReactNode;
  title: string;
  subtitle?: string;
  rightDetail?: string;
  showChevron?: boolean;
  toggle?: {
    value: boolean;
    onValueChange: (v: boolean) => void;
  };
  onPress?: () => void;
  disabled?: boolean;
  danger?: boolean;
};

function ProfileCell({
  icon,
  title,
  subtitle,
  rightDetail,
  showChevron,
  toggle,
  onPress,
  disabled,
  danger,
}: CellProps) {
  const content = (
    <View style={[styles.cell, disabled && styles.cellDisabled]}>
      <View style={styles.cellLeft}>
        <View style={styles.cellIconWrap}>{icon}</View>
      </View>

      <View style={[styles.cellMiddle, subtitle ? styles.cellMiddleCompact : undefined]}>
        <Text style={[styles.cellTitle, danger && styles.cellTitleDanger]}>{title}</Text>
        {subtitle && <Text style={styles.cellSubtitle}>{subtitle}</Text>}
      </View>

      {rightDetail != null && (
        <View style={styles.cellRight}>
          <Text style={styles.cellDetail}>{rightDetail}</Text>
        </View>
      )}

      {toggle && (
        <View style={styles.cellRight}>
          <Switch
            value={toggle.value}
            onValueChange={toggle.onValueChange}
            trackColor={{ false: "rgba(120,120,128,0.16)", true: "#f9363c" }}
            thumbColor="#fff"
            disabled={disabled}
          />
        </View>
      )}

      {showChevron && (
        <View style={styles.cellChevron}>
          <ChevronRight size={16} color="rgba(60,60,67,0.3)" strokeWidth={2} />
        </View>
      )}
    </View>
  );

  if (onPress && !disabled) {
    return (
      <Pressable onPress={onPress} style={styles.cellPressable}>
        {content}
      </Pressable>
    );
  }

  return content;
}

type BuildInfo = {
  short: string;
  full: string;
};

function getBuildInfo(): BuildInfo {
  const version =
    Constants.expoConfig?.version ??
    Constants.nativeApplicationVersion ??
    "?";
  const nativeBuild = Constants.nativeBuildVersion;
  const runtime = Updates.runtimeVersion ?? "embedded";
  const channel = Updates.channel || "dev";
  const updateId = Updates.updateId ?? "embedded";

  const buildLabel =
    nativeBuild ??
    (updateId !== "embedded" ? updateId.slice(0, 7) : channel);

  return {
    short: `Loyal Mobile v${version} · build ${buildLabel}`,
    full: [
      `Loyal Mobile v${version}`,
      `build ${buildLabel}`,
      `runtime ${runtime}`,
      `channel ${channel}`,
      `update ${updateId}`,
    ].join(" · "),
  };
}

export default function ProfileScreen() {
  const insets = useSafeAreaInsets();
  const [pushNotifications, setPushNotifications] = useState(true);
  const [analyticsOptIn, setAnalyticsOptIn] = useState(analyticsEnabled);
  const [showTips, setShowTipsState] = useState(getShowTips);
  const [biometricsAvailable, setBiometricsAvailable] = useState(false);
  const [showBioPinInput, setShowBioPinInput] = useState(false);
  const [bioPin, setBioPin] = useState("");
  const [bioPinError, setBioPinError] = useState<string | null>(null);
  const [versionCopied, setVersionCopied] = useState(false);
  const buildInfo = getBuildInfo();

  const wallet = useWallet();
  const router = useRouter();
  const isUnlocked = isWalletUnlocked(wallet.state);
  const isVaultBacked = wallet.state === "vault-unlocked";

  useEffect(() => {
    isBiometricAvailable().then(setBiometricsAvailable);
  }, []);

  const handleSupport = useCallback(() => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    Linking.openURL(SUPPORT_URL);
  }, []);

  const handleSendFeedback = useCallback(() => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    Linking.openURL(FEEDBACK_URL);
  }, []);

  const handleReplayOnboarding = useCallback(() => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    wallet.startOnboardingReplay();
  }, [wallet]);

  const handleNotificationToggle = useCallback((value: boolean) => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    setPushNotifications(value);
  }, []);

  const handleAnalyticsToggle = useCallback((value: boolean) => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    setAnalyticsOptIn(value);
    setAnalyticsEnabled(value);
  }, []);

  const handleShowTipsToggle = useCallback((value: boolean) => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    setShowTipsState(value);
    setShowTips(value);
  }, []);

  const handleBiometricToggle = useCallback(
    (value: boolean) => {
      if (process.env.EXPO_OS !== "web") {
        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
      }
      if (!value) {
        wallet.setBiometricEnabled("", false);
        return;
      }
      setBioPin("");
      setBioPinError(null);
      setShowBioPinInput(true);
    },
    [wallet],
  );

  const handleBioPinSubmit = useCallback(async () => {
    if (bioPin.length !== WALLET_PIN_LENGTH) {
      setBioPinError("PIN must be 4 digits");
      return;
    }
    try {
      await wallet.setBiometricEnabled(bioPin, true);
      setShowBioPinInput(false);
      setBioPin("");
      setBioPinError(null);
    } catch {
      setBioPinError("Incorrect PIN or biometric setup failed");
    }
  }, [bioPin, wallet]);

  const handleBioPinCancel = useCallback(() => {
    setShowBioPinInput(false);
    setBioPin("");
    setBioPinError(null);
  }, []);

  const handleCopyBuildInfo = useCallback(async () => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    await Clipboard.setStringAsync(buildInfo.full);
    setVersionCopied(true);
    setTimeout(() => setVersionCopied(false), 1500);
  }, [buildInfo.full]);

  const handleResetWallet = useCallback(() => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Heavy);
    }
    const finishReset = async () => {
      await wallet.resetWallet();
      router.replace("/");
    };
    Alert.alert(
      "Reset Wallet",
      "This will permanently delete your wallet from this device. Make sure you have backed up your secret key. This action cannot be undone.",
      [
        { text: "Cancel", style: "cancel" },
        {
          text: "Reset",
          style: "destructive",
          onPress: () => void finishReset(),
        },
      ],
    );
  }, [router, wallet]);

  return (
    <View className="flex-1 bg-white">
      <LogoHeader showSettings={false} />
      <ScrollView
        className="flex-1"
        contentContainerStyle={{
          paddingBottom: TAB_BAR_HEIGHT + Math.max(insets.bottom, 12) + 20,
        }}
      >
        <View style={styles.container}>
        <SettingsSection>
          <ProfileCell
            icon={<Globe size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
            title="Language"
            rightDetail="English"
            disabled
          />
          <ProfileCell
            icon={<Bell size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
            title="Push Notifications"
            toggle={{
              value: pushNotifications,
              onValueChange: handleNotificationToggle,
            }}
          />
        </SettingsSection>

        <SettingsSection>
          <ProfileCell
            icon={
              <Lightbulb size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />
            }
            title="Show tips"
            subtitle="Show in-app hints, like the chart swipe hint"
            toggle={{
              value: showTips,
              onValueChange: handleShowTipsToggle,
            }}
          />
        </SettingsSection>

        <SettingsSection>
          <ProfileCell
            icon={<CircleHelp size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
            title="Support"
            subtitle="Report a bug or ask any question"
            showChevron
            onPress={handleSupport}
          />
          <ProfileCell
            icon={<MessageSquare size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
            title="Send feedback"
            subtitle="Share what you think about Loyal"
            showChevron
            onPress={handleSendFeedback}
          />
          <ProfileCell
            icon={<RotateCcw size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
            title="Replay Onboarding"
            subtitle="View intro slides again"
            showChevron
            onPress={handleReplayOnboarding}
          />
        </SettingsSection>

        {isUnlocked && referralsEnabled() && (
          <SettingsSection>
            <ProfileCell
              icon={<UserPlus size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
              title={REFERRAL_COPY.inviteCell}
              subtitle={REFERRAL_COPY.inviteCellSubtitle}
              showChevron
              onPress={() => router.navigate("/(tabs)/referrals")}
            />
            <ReferralClaimSetting />
          </SettingsSection>
        )}

        {isUnlocked && (
          <SettingsSection>
            <PrivyAccountCell
              render={(props) => (
                <ProfileCell
                  icon={<Mail size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
                  {...props}
                />
              )}
            />
            {biometricsAvailable && !isVaultBacked && (
              <>
                <ProfileCell
                  icon={
                    <Fingerprint size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />
                  }
                  title="Biometric Unlock"
                  toggle={{
                    value: wallet.biometricEnabled,
                    onValueChange: handleBiometricToggle,
                  }}
                />
                {showBioPinInput && (
                  <View style={styles.bioPinContainer}>
                    <Text style={styles.bioPinLabel}>
                      Enter PIN to enable biometrics
                    </Text>
                    <PinPadInput
                      value={bioPin}
                      onChange={(value) => {
                        setBioPin(value);
                        if (bioPinError) setBioPinError(null);
                      }}
                      error={bioPinError}
                    />
                    <View style={styles.bioPinActions}>
                      <Pressable
                        onPress={handleBioPinSubmit}
                        style={[
                          styles.bioPinButton,
                          bioPin.length !== WALLET_PIN_LENGTH &&
                            styles.bioPinButtonDisabled,
                        ]}
                        disabled={bioPin.length !== WALLET_PIN_LENGTH}
                      >
                        <Text style={styles.bioPinButtonText}>Confirm</Text>
                      </Pressable>
                      <Pressable
                        onPress={handleBioPinCancel}
                        style={styles.bioPinCancelButton}
                      >
                        <Text style={styles.bioPinCancelText}>Cancel</Text>
                      </Pressable>
                    </View>
                  </View>
                )}
              </>
            )}

            {!isVaultBacked && (
              <ExportSecretKeyCell key={wallet.publicKey} readKey={wallet.getSecretKeyHex} />
            )}

            <ProfileCell
              icon={<Trash2 size={28} strokeWidth={1.5} color="#f9363c" />}
              title="Reset Wallet"
              danger
              onPress={handleResetWallet}
            />
          </SettingsSection>
        )}
        <SettingsSection>
          <ProfileCell
            icon={<Heart size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />}
            title="Anonymously improve Loyal for everyone"
            toggle={{
              value: analyticsOptIn,
              onValueChange: handleAnalyticsToggle,
            }}
          />
        </SettingsSection>

        <Pressable onPress={handleCopyBuildInfo} style={styles.versionRow}>
          <Text style={styles.versionText}>
            {versionCopied ? "Copied" : buildInfo.short}
          </Text>
        </Pressable>
        </View>
      </ScrollView>
    </View>
  );
}

const styles = StyleSheet.create({
  container: {
    paddingTop: 20,
    paddingHorizontal: 16,
    gap: 16,
  },
  section: {
    backgroundColor: "#f2f2f7",
    borderRadius: 20,
    paddingVertical: 4,
  },
  cell: {
    flexDirection: "row",
    alignItems: "center",
    paddingHorizontal: 16,
    overflow: "hidden",
  },
  cellDisabled: {
    opacity: 0.5,
  },
  cellPressable: {
  },
  cellLeft: {
    flexDirection: "row",
    alignItems: "center",
    paddingRight: 12,
    paddingVertical: 6,
  },
  cellIconWrap: {
    alignItems: "center",
    justifyContent: "center",
    paddingRight: 4,
    paddingVertical: 10,
  },
  cellMiddle: {
    flex: 1,
    paddingVertical: 13,
  },
  cellMiddleCompact: {
    paddingVertical: 9,
  },
  cellTitle: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.187,
    color: "#000",
  },
  cellSubtitle: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: "rgba(60,60,67,0.6)",
  },
  cellRight: {
    paddingLeft: 12,
    flexDirection: "row",
    alignItems: "center",
  },
  cellDetail: {
    fontFamily: "Geist_400Regular",
    fontSize: 17,
    lineHeight: 22,
    color: "rgba(60,60,67,0.6)",
    textAlign: "right",
  },
  cellTitleDanger: {
    color: "#f9363c",
  },
  cellChevron: {
    paddingLeft: 12,
    justifyContent: "center",
    alignItems: "center",
    height: 40,
    paddingVertical: 8,
  },
  bioPinContainer: {
    paddingHorizontal: 16,
    paddingBottom: 12,
    gap: 8,
  },
  bioPinLabel: {
    fontFamily: "Geist_400Regular",
    fontSize: 14,
    lineHeight: 18,
    color: "rgba(60,60,67,0.6)",
  },
  bioPinActions: {
    flexDirection: "row",
    alignItems: "center",
    gap: 8,
  },
  bioPinButton: {
    flex: 1,
    backgroundColor: "#f9363c",
    borderRadius: 12,
    paddingHorizontal: 16,
    paddingVertical: 10,
    alignItems: "center",
  },
  bioPinButtonDisabled: {
    opacity: 0.5,
  },
  bioPinButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 22,
    color: "#fff",
  },
  bioPinCancelButton: {
    paddingHorizontal: 12,
    paddingVertical: 10,
  },
  bioPinCancelText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 22,
    color: "rgba(60,60,67,0.6)",
  },
  versionRow: {
    alignItems: "center",
    paddingTop: 12,
    paddingBottom: 8,
  },
  versionText: {
    fontFamily: "Geist_400Regular",
    fontSize: 12,
    lineHeight: 16,
    color: "rgba(60,60,67,0.35)",
  },
});
