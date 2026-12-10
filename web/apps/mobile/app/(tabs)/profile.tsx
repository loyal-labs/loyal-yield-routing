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
  KeyRound,
  Lightbulb,
  Lock,
  LogOut,
  Mail,
  MessageSquare,
  RotateCcw,
  Trash2,
  UserPlus,
} from "lucide-react-native";
import { useCallback, useEffect, useRef, useState } from "react";
import { PostHogMaskView } from "posthog-react-native";
import {
  ActivityIndicator,
  Alert,
  Modal,
  Platform,
  StyleSheet,
  Switch,
  useWindowDimensions,
} from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { LogoHeader } from "@/components/LogoHeader";
import { REFERRAL_COPY } from "@/features/referrals/copy";
import { referralsEnabled } from "@/features/referrals/enabled";
import { ReferralClaimSetting } from "@/features/referrals/ReferralClaimSetting";
import { PrivyAccountCell } from "@/components/wallet/PrivyAccountCell";
import { PinPadInput } from "@/components/wallet/PinPadInput";
import { getShowTips, setShowTips } from "@/lib/settings";
import { analyticsEnabled, setAnalyticsEnabled } from "@/lib/analytics/analytics";
import { useReplayPause } from "@/lib/analytics/use-replay-pause";
import { isAppLockBiometricAvailable } from "@/lib/wallet/app-lock";
import { isBiometricAvailable } from "@/lib/wallet/biometrics";
import { PinLockedError } from "@/lib/wallet/keypair-storage";
import { WALLET_PIN_LENGTH } from "@/lib/wallet/pin";
import { getResetWalletCopy } from "@/lib/wallet/reset-copy";
import { isWalletUnlocked, useWallet } from "@/lib/wallet/wallet-provider";
import { Pressable, ScrollView, Text, View } from "@/tw";
import { TAB_BAR_HEIGHT } from "@/components/TabBar";

const SUPPORT_URL = "https://t.me/spacesymmetry";
const FEEDBACK_URL = "https://tally.so/r/ZjRpev";

function ExportSecretKeyCell({ readKey }: { readKey: () => string | null }) {
  const { height: windowHeight } = useWindowDimensions();
  const [key, setKey] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);
  useReplayPause(key !== null);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const close = useCallback(() => {
    if (copyTimerRef.current) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
    setKey(null);
    setCopied(false);
  }, []);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    };
  }, []);

  const handleCopy = useCallback(async () => {
    if (!key) return;
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    await Clipboard.setStringAsync(key);
    setCopied(true);
    if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    copyTimerRef.current = setTimeout(() => {
      close();
    }, 600);
  }, [key, close]);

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
          if (hex) {
            setCopied(false);
            setKey(hex);
          } else {
            Alert.alert("Error", "Unable to export secret key");
          }
        }}
      />
      {key !== null && (
        <Modal
          visible
          transparent
          statusBarTranslucent
          animationType="fade"
          onRequestClose={close}
        >
          <View style={styles.exportBackdrop}>
            <PostHogMaskView
              accessibilityViewIsModal
              onAccessibilityEscape={close}
              style={[
                styles.exportCard,
                { maxHeight: Math.round(windowHeight * 0.85) },
              ]}
            >
              <ScrollView
                style={styles.exportScroll}
                contentContainerStyle={styles.exportContent}
                bounces={false}
              >
                <Text accessibilityRole="header" style={styles.exportTitle}>
                  Secret Key
                </Text>
                <Text style={styles.exportWarning}>
                  Anyone with this key can access your funds. Keep it private
                  and never share it.
                </Text>
                <View style={styles.exportKeyBox}>
                  <Text selectable style={styles.exportKeyText}>
                    {key}
                  </Text>
                </View>
                <View style={styles.exportActions}>
                  <Pressable
                    accessibilityRole="button"
                    style={styles.exportPrimaryButton}
                    onPress={() => void handleCopy()}
                  >
                    <Text style={styles.exportPrimaryButtonText}>
                      {copied ? "Copied" : "Copy"}
                    </Text>
                  </Pressable>
                  <Pressable
                    accessibilityRole="button"
                    style={styles.exportSecondaryButton}
                    onPress={close}
                  >
                    <Text style={styles.exportSecondaryButtonText}>Done</Text>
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

type PinFlow =
  | { kind: "enable-biometrics" }
  | { kind: "enable-passcode"; stage: "enter"; alsoEnableBiometrics: boolean }
  | {
      kind: "enable-passcode";
      stage: "confirm";
      firstPin: string;
      alsoEnableBiometrics: boolean;
    }
  | { kind: "disable-passcode" }
  | { kind: "change-passcode"; stage: "current" }
  | { kind: "change-passcode"; stage: "new"; currentPin: string }
  | {
      kind: "change-passcode";
      stage: "confirm";
      currentPin: string;
      newPin: string;
    };

function getPinFlowCopy(flow: PinFlow): { title: string; subtitle: string } {
  switch (flow.kind) {
    case "enable-biometrics":
      return {
        title: "Biometric Unlock",
        subtitle: "Enter your 4-digit PIN to enable biometric unlock",
      };
    case "enable-passcode":
      if (flow.stage === "confirm") {
        return {
          title: "Confirm Passcode",
          subtitle: "Re-enter your 4-digit PIN to confirm",
        };
      }
      return {
        title: "Set Passcode",
        subtitle: flow.alsoEnableBiometrics
          ? "Create a 4-digit PIN to enable biometric unlock"
          : "Create a 4-digit PIN to lock Loyal",
      };
    case "disable-passcode":
      return {
        title: "Turn Off Passcode",
        subtitle: "Enter your current 4-digit PIN",
      };
    case "change-passcode":
      if (flow.stage === "current") {
        return {
          title: "Change Passcode",
          subtitle: "Enter your current 4-digit PIN",
        };
      }
      if (flow.stage === "new") {
        return {
          title: "New Passcode",
          subtitle: "Enter a new 4-digit PIN",
        };
      }
      return {
        title: "Confirm New Passcode",
        subtitle: "Re-enter your new 4-digit PIN",
      };
  }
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
  const [pinFlow, setPinFlow] = useState<PinFlow | null>(null);
  const [pinValue, setPinValue] = useState("");
  const [pinError, setPinError] = useState<string | null>(null);
  const [pinSubmitting, setPinSubmitting] = useState(false);
  const [versionCopied, setVersionCopied] = useState(false);
  const buildInfo = getBuildInfo();

  const wallet = useWallet();
  const router = useRouter();
  const isUnlocked = isWalletUnlocked(wallet.state);
  const isVaultBacked = wallet.state === "vault-unlocked";
  const resetCopy = getResetWalletCopy(wallet.signer?.kind);
  const isLocalWallet = wallet.signer?.kind === "local";

  useEffect(() => {
    let active = true;
    const check = isVaultBacked
      ? isAppLockBiometricAvailable()
      : isBiometricAvailable();
    void check.then((available) => {
      if (active) setBiometricsAvailable(available);
    });
    return () => {
      active = false;
    };
  }, [isVaultBacked]);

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

  const openPinFlow = useCallback((next: PinFlow) => {
    setPinValue("");
    setPinError(null);
    setPinSubmitting(false);
    setPinFlow(next);
  }, []);

  const closePinFlow = useCallback(() => {
    if (pinSubmitting) return;
    setPinFlow(null);
    setPinValue("");
    setPinError(null);
  }, [pinSubmitting]);

  const handlePasscodeToggle = useCallback(
    (value: boolean) => {
      if (process.env.EXPO_OS !== "web") {
        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
      }
      if (value) {
        openPinFlow({
          kind: "enable-passcode",
          stage: "enter",
          alsoEnableBiometrics: false,
        });
      } else {
        openPinFlow({ kind: "disable-passcode" });
      }
    },
    [openPinFlow],
  );

  const handleChangePasscode = useCallback(() => {
    if (process.env.EXPO_OS !== "web") {
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
    }
    openPinFlow({ kind: "change-passcode", stage: "current" });
  }, [openPinFlow]);

  const handleBiometricToggle = useCallback(
    (value: boolean) => {
      if (process.env.EXPO_OS !== "web") {
        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
      }
      if (!value) {
        void wallet.setBiometricEnabled("", false);
        return;
      }
      if (isVaultBacked && !wallet.hasPasscode) {
        openPinFlow({
          kind: "enable-passcode",
          stage: "enter",
          alsoEnableBiometrics: true,
        });
        return;
      }
      openPinFlow({ kind: "enable-biometrics" });
    },
    [wallet, isVaultBacked, openPinFlow],
  );

  const handlePinFlowComplete = useCallback(
    async (enteredPin: string) => {
      if (!pinFlow || pinSubmitting) return;
      if (enteredPin.length !== WALLET_PIN_LENGTH) {
        setPinError("PIN must be 4 digits");
        return;
      }

      const formatPinError = (error: unknown, fallback: string) => {
        if (error instanceof PinLockedError) {
          return `Wallet locked for ${Math.ceil(error.remainingMs / 1000)}s`;
        }
        return fallback;
      };

      if (pinFlow.kind === "enable-passcode") {
        if (pinFlow.stage === "enter") {
          setPinValue("");
          setPinError(null);
          setPinFlow({
            kind: "enable-passcode",
            stage: "confirm",
            firstPin: enteredPin,
            alsoEnableBiometrics: pinFlow.alsoEnableBiometrics,
          });
          return;
        }
        if (enteredPin !== pinFlow.firstPin) {
          setPinValue("");
          setPinError("PINs did not match. Try again.");
          setPinFlow({
            kind: "enable-passcode",
            stage: "enter",
            alsoEnableBiometrics: pinFlow.alsoEnableBiometrics,
          });
          return;
        }
        setPinSubmitting(true);
        try {
          await wallet.setAppPasscode(enteredPin, {
            enableBiometrics: pinFlow.alsoEnableBiometrics,
          });
          setPinFlow(null);
          setPinValue("");
          setPinError(null);
        } catch (error) {
          setPinValue("");
          setPinError(formatPinError(error, "Unable to set passcode"));
        } finally {
          setPinSubmitting(false);
        }
        return;
      }

      if (pinFlow.kind === "disable-passcode") {
        setPinSubmitting(true);
        try {
          await wallet.removeAppPasscode(enteredPin);
          setPinFlow(null);
          setPinValue("");
          setPinError(null);
        } catch (error) {
          setPinValue("");
          setPinError(formatPinError(error, "Incorrect PIN"));
        } finally {
          setPinSubmitting(false);
        }
        return;
      }

      if (pinFlow.kind === "enable-biometrics") {
        setPinSubmitting(true);
        try {
          await wallet.setBiometricEnabled(enteredPin, true);
          setPinFlow(null);
          setPinValue("");
          setPinError(null);
        } catch (error) {
          setPinValue("");
          setPinError(
            formatPinError(error, "Incorrect PIN or biometric setup failed"),
          );
        } finally {
          setPinSubmitting(false);
        }
        return;
      }

      if (pinFlow.kind === "change-passcode") {
        if (pinFlow.stage === "current") {
          setPinSubmitting(true);
          try {
            const valid = await wallet.verifyPin(enteredPin);
            if (!valid) {
              setPinValue("");
              setPinError("Incorrect PIN");
              return;
            }
            setPinValue("");
            setPinError(null);
            setPinFlow({
              kind: "change-passcode",
              stage: "new",
              currentPin: enteredPin,
            });
          } catch (error) {
            setPinValue("");
            setPinError(formatPinError(error, "Incorrect PIN"));
          } finally {
            setPinSubmitting(false);
          }
          return;
        }
        if (pinFlow.stage === "new") {
          setPinValue("");
          setPinError(null);
          setPinFlow({
            kind: "change-passcode",
            stage: "confirm",
            currentPin: pinFlow.currentPin,
            newPin: enteredPin,
          });
          return;
        }
        if (enteredPin !== pinFlow.newPin) {
          setPinValue("");
          setPinError("PINs did not match. Try again.");
          setPinFlow({
            kind: "change-passcode",
            stage: "new",
            currentPin: pinFlow.currentPin,
          });
          return;
        }
        setPinSubmitting(true);
        try {
          await wallet.changePin(pinFlow.currentPin, enteredPin);
          setPinFlow(null);
          setPinValue("");
          setPinError(null);
        } catch (error) {
          setPinValue("");
          setPinError(formatPinError(error, "Unable to change passcode"));
        } finally {
          setPinSubmitting(false);
        }
      }
    },
    [pinFlow, pinSubmitting, wallet],
  );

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
    Alert.alert(resetCopy.alertTitle, resetCopy.alertMessage, [
      { text: "Cancel", style: "cancel" },
      {
        text: resetCopy.confirmLabel,
        style: "destructive",
        onPress: () => void finishReset(),
      },
    ]);
  }, [router, wallet, resetCopy]);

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
            {isVaultBacked && (
              <ProfileCell
                icon={
                  <Lock size={28} strokeWidth={1.5} color="rgba(0,0,0,0.6)" />
                }
                title="Passcode Lock"
                subtitle="Require a 4-digit PIN to open Loyal"
                toggle={{
                  value: wallet.hasPasscode,
                  onValueChange: handlePasscodeToggle,
                }}
              />
            )}

            {wallet.hasPasscode && (
              <ProfileCell
                icon={
                  <KeyRound
                    size={28}
                    strokeWidth={1.5}
                    color="rgba(0,0,0,0.6)"
                  />
                }
                title="Change Passcode"
                showChevron
                onPress={handleChangePasscode}
              />
            )}

            {biometricsAvailable && (
              <ProfileCell
                icon={
                  <Fingerprint
                    size={28}
                    strokeWidth={1.5}
                    color="rgba(0,0,0,0.6)"
                  />
                }
                title="Biometric Unlock"
                toggle={{
                  value: wallet.biometricEnabled,
                  onValueChange: handleBiometricToggle,
                }}
              />
            )}

            {!isVaultBacked && (
              <ExportSecretKeyCell key={wallet.publicKey} readKey={wallet.getSecretKeyHex} />
            )}

            <ProfileCell
              icon={
                isLocalWallet ? (
                  <Trash2 size={28} strokeWidth={1.5} color="#f9363c" />
                ) : (
                  <LogOut size={28} strokeWidth={1.5} color="#f9363c" />
                )
              }
              title={resetCopy.cellTitle}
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
      {pinFlow && (
        <Modal
          visible
          animationType="slide"
          statusBarTranslucent
          onRequestClose={closePinFlow}
        >
          <View
            style={[
              styles.pinModalContainer,
              {
                paddingTop: Math.max(insets.top, 16),
                paddingBottom: Math.max(insets.bottom, 24),
              },
            ]}
          >
            <View style={styles.pinModalHeader}>
              <Pressable
                accessibilityRole="button"
                onPress={closePinFlow}
                disabled={pinSubmitting}
                style={styles.pinModalCancelButton}
              >
                <Text style={styles.pinModalCancelText}>Cancel</Text>
              </Pressable>
            </View>
            <View style={styles.pinModalBody}>
              <Text style={styles.pinModalTitle}>
                {getPinFlowCopy(pinFlow).title}
              </Text>
              <Text style={styles.pinModalSubtitle}>
                {getPinFlowCopy(pinFlow).subtitle}
              </Text>
              <View style={styles.pinModalPad}>
                <PinPadInput
                  value={pinValue}
                  onChange={(value) => {
                    setPinValue(value);
                    if (pinError) setPinError(null);
                  }}
                  onComplete={(value) => void handlePinFlowComplete(value)}
                  error={pinError}
                  disabled={pinSubmitting}
                />
              </View>
              {pinSubmitting && (
                <ActivityIndicator
                  size="small"
                  color="#000"
                  style={styles.pinModalSpinner}
                />
              )}
            </View>
          </View>
        </Modal>
      )}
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
  exportBackdrop: {
    flex: 1,
    alignItems: "center",
    justifyContent: "center",
    backgroundColor: "rgba(0,0,0,0.45)",
    paddingHorizontal: 24,
  },
  exportCard: {
    width: "100%",
    maxWidth: 360,
    borderRadius: 20,
    backgroundColor: "#fff",
    overflow: "hidden",
  },
  exportScroll: {
    flexGrow: 0,
  },
  exportContent: {
    padding: 20,
    gap: 14,
  },
  exportTitle: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 18,
    lineHeight: 24,
    color: "#000",
  },
  exportWarning: {
    fontFamily: "Geist_400Regular",
    fontSize: 14,
    lineHeight: 20,
    color: "rgba(60,60,67,0.7)",
  },
  exportKeyBox: {
    backgroundColor: "#f2f2f7",
    borderRadius: 12,
    padding: 14,
  },
  exportKeyText: {
    fontFamily: Platform.select({
      ios: "Menlo",
      android: "monospace",
      default: "monospace",
    }),
    fontSize: 13,
    lineHeight: 20,
    color: "#000",
  },
  exportActions: {
    flexDirection: "row",
    gap: 10,
    paddingTop: 4,
  },
  exportPrimaryButton: {
    flex: 1,
    minHeight: 44,
    borderRadius: 12,
    backgroundColor: "#000",
    alignItems: "center",
    justifyContent: "center",
    paddingHorizontal: 16,
  },
  exportPrimaryButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#fff",
  },
  exportSecondaryButton: {
    flex: 1,
    minHeight: 44,
    borderRadius: 12,
    backgroundColor: "rgba(0,0,0,0.06)",
    alignItems: "center",
    justifyContent: "center",
    paddingHorizontal: 16,
  },
  exportSecondaryButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#000",
  },
  pinModalContainer: {
    flex: 1,
    backgroundColor: "#fff",
  },
  pinModalHeader: {
    flexDirection: "row",
    justifyContent: "flex-end",
    paddingHorizontal: 16,
    paddingVertical: 8,
  },
  pinModalCancelButton: {
    minHeight: 44,
    minWidth: 44,
    justifyContent: "center",
    alignItems: "center",
    paddingHorizontal: 8,
  },
  pinModalCancelText: {
    fontFamily: "Geist_500Medium",
    fontSize: 16,
    lineHeight: 22,
    color: "rgba(60,60,67,0.7)",
  },
  pinModalBody: {
    flex: 1,
    alignItems: "center",
    justifyContent: "center",
    paddingHorizontal: 24,
  },
  pinModalTitle: {
    fontFamily: "Geist_700Bold",
    fontSize: 24,
    lineHeight: 30,
    color: "#000",
    textAlign: "center",
  },
  pinModalSubtitle: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 22,
    color: "rgba(0,0,0,0.5)",
    textAlign: "center",
    marginTop: 8,
  },
  pinModalPad: {
    width: "100%",
    marginTop: 28,
  },
  pinModalSpinner: {
    marginTop: 16,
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
