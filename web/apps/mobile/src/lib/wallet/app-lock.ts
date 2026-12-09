import * as LocalAuthentication from "expo-local-authentication";
import * as SecureStore from "expo-secure-store";

import { decryptSecret, encryptSecret } from "./crypto";
import { PinLockedError } from "./keypair-storage";
import { isValidWalletPin } from "./pin";

const KEYCHAIN_OPTIONS: SecureStore.SecureStoreOptions = {
  keychainAccessible: SecureStore.WHEN_UNLOCKED_THIS_DEVICE_ONLY,
};

const APP_LOCK_VERIFIER_KEY = "wallet_app_lock_verifier";
const APP_LOCK_BIOMETRIC_KEY = "wallet_app_lock_biometric";
const APP_LOCK_FAILED_ATTEMPTS_KEY = "wallet_app_lock_failed_attempts";
const APP_LOCK_LOCKED_UNTIL_KEY = "wallet_app_lock_locked_until";

const APP_LOCK_SENTINEL = "loyal-app-lock-v1";

const LOCKOUT_DURATIONS_MS = [
  30_000,
  60_000, // 5th failure  -> 1 min
  300_000, // 6th failure  -> 5 min
  900_000, // 7th failure  -> 15 min
  3_600_000, // 8th failure  -> 1 hour
  14_400_000, // 9th failure  -> 4 hours
  86_400_000, // 10th+ failure -> 24 hours
];

function getLockoutDuration(attempts: number): number {
  if (attempts < 4) return 0;
  const index = Math.min(attempts - 4, LOCKOUT_DURATIONS_MS.length - 1);
  return LOCKOUT_DURATIONS_MS[index];
}

export async function getAppLockLockoutRemaining(): Promise<number> {
  const raw = await SecureStore.getItemAsync(APP_LOCK_LOCKED_UNTIL_KEY);
  if (!raw) return 0;
  return Math.max(0, Number(raw) - Date.now());
}

async function recordAppLockFailedAttempt(): Promise<void> {
  const raw = await SecureStore.getItemAsync(APP_LOCK_FAILED_ATTEMPTS_KEY);
  const attempts = (raw ? Number(raw) : 0) + 1;
  await SecureStore.setItemAsync(APP_LOCK_FAILED_ATTEMPTS_KEY, String(attempts));
  const duration = getLockoutDuration(attempts);
  if (duration > 0) {
    await SecureStore.setItemAsync(
      APP_LOCK_LOCKED_UNTIL_KEY,
      String(Date.now() + duration),
    );
  }
}

export async function resetAppLockAttempts(): Promise<void> {
  await SecureStore.deleteItemAsync(APP_LOCK_FAILED_ATTEMPTS_KEY);
  await SecureStore.deleteItemAsync(APP_LOCK_LOCKED_UNTIL_KEY);
}

export async function hasAppLockPin(): Promise<boolean> {
  return (await SecureStore.getItemAsync(APP_LOCK_VERIFIER_KEY)) !== null;
}

export async function setAppLockPin(pin: string): Promise<void> {
  if (!isValidWalletPin(pin)) {
    throw new Error("PIN must be 4 digits");
  }
  const verifier = await encryptSecret(APP_LOCK_SENTINEL, pin);
  await SecureStore.setItemAsync(
    APP_LOCK_VERIFIER_KEY,
    verifier,
    KEYCHAIN_OPTIONS,
  );
  await resetAppLockAttempts();
}

export async function verifyAppLockPin(pin: string): Promise<boolean> {
  const remaining = await getAppLockLockoutRemaining();
  if (remaining > 0) throw new PinLockedError(remaining);

  const verifier = await SecureStore.getItemAsync(APP_LOCK_VERIFIER_KEY);
  if (!verifier) return false;

  const plaintext = await decryptSecret(verifier, pin);
  if (plaintext !== APP_LOCK_SENTINEL) {
    await recordAppLockFailedAttempt();
    return false;
  }

  await resetAppLockAttempts();
  return true;
}

export async function isAppLockBiometricAvailable(): Promise<boolean> {
  const compatible = await LocalAuthentication.hasHardwareAsync();
  if (!compatible) return false;
  return LocalAuthentication.isEnrolledAsync();
}

export async function isAppLockBiometricEnabled(): Promise<boolean> {
  if (!(await hasAppLockPin())) return false;
  return (await SecureStore.getItemAsync(APP_LOCK_BIOMETRIC_KEY)) === "true";
}

export async function enableAppLockBiometrics(): Promise<boolean> {
  if (!(await hasAppLockPin())) return false;
  if (!(await isAppLockBiometricAvailable())) return false;
  try {
    const result = await LocalAuthentication.authenticateAsync({
      promptMessage: "Enable biometric unlock",
      cancelLabel: "Cancel",
      fallbackLabel: "Cancel",
      disableDeviceFallback: true,
    });
    if (!result.success) return false;
    await SecureStore.setItemAsync(
      APP_LOCK_BIOMETRIC_KEY,
      "true",
      KEYCHAIN_OPTIONS,
    );
    return true;
  } catch {
    return false;
  }
}

export async function disableAppLockBiometrics(): Promise<void> {
  await SecureStore.deleteItemAsync(APP_LOCK_BIOMETRIC_KEY);
}

export async function authenticateAppLockWithBiometrics(): Promise<boolean> {
  if ((await getAppLockLockoutRemaining()) > 0) return false;
  if (!(await isAppLockBiometricEnabled())) return false;
  try {
    const result = await LocalAuthentication.authenticateAsync({
      promptMessage: "Unlock your wallet",
      cancelLabel: "Use PIN",
      fallbackLabel: "Use PIN",
      disableDeviceFallback: true,
    });
    if (!result.success) return false;
    await resetAppLockAttempts();
    return true;
  } catch {
    return false;
  }
}

export async function clearAppLock(): Promise<void> {
  await SecureStore.deleteItemAsync(APP_LOCK_VERIFIER_KEY);
  await SecureStore.deleteItemAsync(APP_LOCK_BIOMETRIC_KEY);
  await resetAppLockAttempts();
}
