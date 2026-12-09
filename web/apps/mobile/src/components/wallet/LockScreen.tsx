import { Fingerprint, Scan } from "lucide-react-native";
import { useCallback, useEffect, useRef, useState } from "react";
import { ActivityIndicator, Alert, AppState, StyleSheet } from "react-native";
import Animated, { FadeIn, FadeOut } from "react-native-reanimated";

import { LogoHeader } from "@/components/LogoHeader";
import { ImportWalletScreen } from "@/components/wallet/ImportWalletScreen";
import { PinPadInput } from "@/components/wallet/PinPadInput";
import { getBiometricType } from "@/lib/wallet/biometrics";
import { PinLockedError, WalletKeyReadError, WalletKeyUnavailableError } from "@/lib/wallet/keypair-storage";
import { WALLET_PIN_LENGTH } from "@/lib/wallet/pin";
import { getForgotPasscodeCopy } from "@/lib/wallet/reset-copy";
import { useWallet } from "@/lib/wallet/wallet-provider";
import { Pressable, Text, View } from "@/tw";

export function LockScreen() {
  const {
    unlock,
    unlockWithBiometrics,
    biometricEnabled,
    publicKey,
    finalizeSigner,
    lockedWalletKind,
    resetWallet,
  } = useWallet();
  const [pin, setPin] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [unlocking, setUnlocking] = useState(false);
  const [biometricType, setBiometricType] = useState<
    "faceid" | "fingerprint" | "none"
  >("none");
  const [biometricFailed, setBiometricFailed] = useState(false);
  const [lockCountdown, setLockCountdown] = useState(0);
  const [keyUnavailable, setKeyUnavailable] = useState(false);
  const [recovering, setRecovering] = useState(false);

  const didAttemptBiometric = useRef(false);

  // Set only on a real background transition, so returning from the system
  // biometric sheet (inactive -> active) does not count as a re-entry.
  const wasBackgrounded = useRef(false);

  const biometricInFlight = useRef(false);

  useEffect(() => {
    if (biometricEnabled) {
      getBiometricType().then(setBiometricType);
    }
  }, [biometricEnabled]);

  useEffect(() => {
    if (!biometricEnabled || didAttemptBiometric.current) return;

    if (AppState.currentState !== "active") return;

    didAttemptBiometric.current = true;
    biometricInFlight.current = true;
    setUnlocking(true);
    unlockWithBiometrics()
      .then((ok) => {
        if (!ok) {
          setBiometricFailed(true);
          setUnlocking(false);
        }
      })
      .finally(() => {
        biometricInFlight.current = false;
      });
  }, [biometricEnabled, unlockWithBiometrics]);

  // Re-trigger biometric when the app becomes active.
  //
  // Two legitimate triggers, nothing else:
  //  - The FIRST activation. An iOS cold start runs JS while the app is
  //    still "inactive", so the mount effect's currentState check bails and
  //    the first inactive -> active transition must own the attempt —
  //    otherwise biometric unlock never fires on launch and users always
  //    land on the PIN pad.
  //  - A real background -> active return.
  // Never a bare inactive -> active after the first: on iOS the keychain's
  // own Face ID sheet drives that transition, so re-arming on every "active"
  // re-prompts each time the user dismisses the sheet, and the `unlocking`
  // overlay hides the PIN pad with no way out of the loop. Android's
  // BiometricPrompt keeps the activity resumed, so neither quirk exists.
  useEffect(() => {
    if (!biometricEnabled || recovering || keyUnavailable) return;

    const subscription = AppState.addEventListener("change", (next) => {
      if (next === "background") {
        wasBackgrounded.current = true;
        return;
      }
      if (next !== "active") return;
      const firstActivation = !didAttemptBiometric.current;
      if (!firstActivation && !wasBackgrounded.current) return;
      wasBackgrounded.current = false;
      didAttemptBiometric.current = true;

      if (biometricInFlight.current) return;
      biometricInFlight.current = true;

      setUnlocking(true);
      unlockWithBiometrics()
        .then((ok) => {
          if (!ok) {
            setBiometricFailed(true);
            setUnlocking(false);
          }
        })
        .finally(() => {
          biometricInFlight.current = false;
        });
    });
    return () => subscription.remove();
  }, [biometricEnabled, unlockWithBiometrics, recovering, keyUnavailable]);

  useEffect(() => {
    if (lockCountdown <= 0) return;
    const interval = setInterval(() => {
      setLockCountdown((prev) => {
        if (prev <= 1) {
          setError(null);
          return 0;
        }
        return prev - 1;
      });
    }, 1000);
    return () => clearInterval(interval);
  }, [lockCountdown]);

  const tryUnlock = useCallback(async (value: string) => {
    setUnlocking(true);
    setError(null);
    try {
      await unlock(value);
    } catch (e) {
      if (e instanceof PinLockedError) {
        const seconds = Math.ceil(e.remainingMs / 1000);
        setLockCountdown(seconds);
        setError(`Wallet locked for ${seconds}s`);
      } else if (e instanceof WalletKeyUnavailableError) {
        setKeyUnavailable(true);
      } else if (e instanceof WalletKeyReadError) {
        setError(e.message);
      } else {
        setError("Incorrect PIN");
      }
      setPin("");
      setUnlocking(false);
    }
  }, [unlock]);

  const handleUnlock = useCallback(async () => {
    if (pin.length !== WALLET_PIN_LENGTH || lockCountdown > 0) return;
    await tryUnlock(pin);
  }, [pin, lockCountdown, tryUnlock]);

  const handlePinComplete = useCallback(
    async (value: string) => {
      if (lockCountdown > 0) return;
      await tryUnlock(value);
    },
    [lockCountdown, tryUnlock],
  );

  const handleBiometricRetry = useCallback(async () => {
    setUnlocking(true);
    const ok = await unlockWithBiometrics();
    if (!ok) {
      setBiometricFailed(true);
      setUnlocking(false);
    }
  }, [unlockWithBiometrics]);

  const forgotPasscodeCopy =
    lockedWalletKind && lockedWalletKind !== "local"
      ? getForgotPasscodeCopy(lockedWalletKind)
      : null;

  const handleForgotPasscode = useCallback(() => {
    if (!forgotPasscodeCopy) return;
    Alert.alert(
      forgotPasscodeCopy.alertTitle,
      forgotPasscodeCopy.alertMessage,
      [
        { text: "Cancel", style: "cancel" },
        {
          text: forgotPasscodeCopy.confirmLabel,
          style: "destructive",
          onPress: () => void resetWallet(),
        },
      ],
    );
  }, [forgotPasscodeCopy, resetWallet]);

  const isLocked = lockCountdown > 0;
  const showBiometricButton =
    biometricEnabled && biometricFailed && biometricType !== "none" && !unlocking;
  const isFaceId = biometricType === "faceid";
  const BiometricIcon = isFaceId ? Scan : Fingerprint;

  if (recovering && publicKey) {
    return (
      <ImportWalletScreen
        expectedPublicKey={publicKey}
        onBack={() => setRecovering(false)}
        onComplete={(keypair, nextPin) =>
          finalizeSigner(keypair, nextPin, { alreadyStored: true })
        }
      />
    );
  }

  if (keyUnavailable) {
    return (
      <Animated.View entering={FadeIn.duration(200)} style={styles.container}>
        <LogoHeader />
        <View className="flex-1 items-center justify-center px-6">
          <Text style={styles.title}>Key not usable</Text>
          <Text style={styles.subtitle}>
            This wallet&apos;s key is not usable on this phone. Import your secret
            key.
          </Text>
          <View style={{ width: "100%", marginTop: 32 }}>
            <Pressable
              style={styles.primaryButton}
              onPress={() => setRecovering(true)}
              accessibilityRole="button"
              disabled={!publicKey}
            >
              <Text style={styles.primaryButtonText}>Import secret key</Text>
            </Pressable>
            <Pressable
              style={styles.biometricButton}
              onPress={() => setKeyUnavailable(false)}
              accessibilityRole="button"
            >
              <Text style={styles.biometricButtonText}>Try unlocking again</Text>
            </Pressable>
          </View>
        </View>
      </Animated.View>
    );
  }

  if (unlocking) {
    return (
      <Animated.View
        entering={FadeIn.duration(150)}
        exiting={FadeOut.duration(200)}
        style={styles.loadingContainer}
      >
        <ActivityIndicator size="large" color="#000" />
        <Text style={styles.loadingText}>Unlocking...</Text>
      </Animated.View>
    );
  }

  return (
    <Animated.View
      entering={FadeIn.duration(200)}
      style={styles.container}
    >
      <LogoHeader />
      <View className="flex-1 items-center justify-center px-6">
        <Text style={styles.title}>Welcome back</Text>
        <Text style={styles.subtitle}>
          Enter your 4-digit PIN to unlock your wallet
        </Text>

        <View style={{ width: "100%", gap: 16, marginTop: 32 }}>
          <PinPadInput
            value={pin}
            onChange={(value) => {
              setPin(value);
              if (error) setError(null);
            }}
            onComplete={handlePinComplete}
            error={isLocked ? `Wallet locked for ${lockCountdown}s` : error}
            disabled={isLocked}
          />

          <Pressable
            style={[
              styles.primaryButton,
              (isLocked || pin.length !== WALLET_PIN_LENGTH) &&
                styles.primaryButtonDisabled,
            ]}
            onPress={handleUnlock}
            disabled={isLocked || pin.length !== WALLET_PIN_LENGTH}
          >
            <Text style={styles.primaryButtonText}>Unlock</Text>
          </Pressable>

          {showBiometricButton && (
            <Pressable
              style={styles.biometricButton}
              onPress={handleBiometricRetry}
            >
              <BiometricIcon size={24} color="#000" strokeWidth={1.5} />
              <Text style={styles.biometricButtonText}>
                Use {isFaceId ? "Face ID" : "Fingerprint"}
              </Text>
            </Pressable>
          )}

          {forgotPasscodeCopy && (
            <Pressable
              style={styles.forgotButton}
              onPress={handleForgotPasscode}
              accessibilityRole="button"
            >
              <Text style={styles.forgotButtonText}>
                {forgotPasscodeCopy.buttonLabel}
              </Text>
            </Pressable>
          )}
        </View>
      </View>
    </Animated.View>
  );
}

const styles = StyleSheet.create({
  container: {
    flex: 1,
    backgroundColor: "#fff",
  },
  loadingContainer: {
    flex: 1,
    backgroundColor: "#fff",
    alignItems: "center",
    justifyContent: "center",
  },
  loadingText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    color: "rgba(0,0,0,0.5)",
    marginTop: 16,
  },
  title: {
    fontFamily: "Geist_700Bold",
    fontSize: 24,
    color: "#000",
    textAlign: "center",
  },
  subtitle: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    color: "rgba(0,0,0,0.5)",
    marginTop: 8,
    textAlign: "center",
    lineHeight: 22,
  },
  primaryButton: {
    height: 52,
    borderRadius: 16,
    backgroundColor: "#000",
    alignItems: "center",
    justifyContent: "center",
  },
  primaryButtonDisabled: {
    opacity: 0.4,
  },
  primaryButtonText: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 16,
    color: "#fff",
  },
  biometricButton: {
    height: 52,
    borderRadius: 16,
    backgroundColor: "rgba(0,0,0,0.04)",
    alignItems: "center",
    justifyContent: "center",
    flexDirection: "row",
    gap: 8,
  },
  biometricButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 16,
    color: "#000",
  },
  forgotButton: {
    minHeight: 44,
    alignItems: "center",
    justifyContent: "center",
    paddingHorizontal: 12,
  },
  forgotButtonText: {
    fontFamily: "Geist_500Medium",
    fontSize: 14,
    lineHeight: 20,
    color: "rgba(0,0,0,0.5)",
  },
});
