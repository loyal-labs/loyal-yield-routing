import * as LocalAuthentication from "expo-local-authentication";

import {
  authenticateAppLockWithBiometrics,
  clearAppLock,
  disableAppLockBiometrics,
  enableAppLockBiometrics,
  getAppLockLockoutRemaining,
  hasAppLockPin,
  isAppLockBiometricAvailable,
  isAppLockBiometricEnabled,
  setAppLockPin,
  verifyAppLockPin,
} from "../app-lock";
import { PinLockedError } from "../keypair-storage";

const store = new Map<string, string>();

jest.mock("expo-secure-store", () => ({
  WHEN_UNLOCKED_THIS_DEVICE_ONLY: 0,
  getItemAsync: jest.fn((key: string) => Promise.resolve(store.get(key) ?? null)),
  setItemAsync: jest.fn((key: string, value: string) => {
    store.set(key, value);
    return Promise.resolve();
  }),
  deleteItemAsync: jest.fn((key: string) => {
    store.delete(key);
    return Promise.resolve();
  }),
}));

jest.mock("expo-local-authentication", () => ({
  hasHardwareAsync: jest.fn(async () => true),
  isEnrolledAsync: jest.fn(async () => true),
  authenticateAsync: jest.fn(async () => ({ success: true })),
}));

const mockHasHardware = jest.mocked(LocalAuthentication.hasHardwareAsync);
const mockIsEnrolled = jest.mocked(LocalAuthentication.isEnrolledAsync);
const mockAuthenticate = jest.mocked(LocalAuthentication.authenticateAsync);

beforeEach(() => {
  store.clear();
  jest.clearAllMocks();
  mockHasHardware.mockResolvedValue(true);
  mockIsEnrolled.mockResolvedValue(true);
  mockAuthenticate.mockResolvedValue({ success: true });
});

describe("app-lock", () => {
  it("stores and verifies a 4-digit PIN", async () => {
    expect(await hasAppLockPin()).toBe(false);

    await setAppLockPin("4829");
    expect(await hasAppLockPin()).toBe(true);
    expect(await verifyAppLockPin("4829")).toBe(true);
    expect(await verifyAppLockPin("0000")).toBe(false);
  });

  it("rejects non-4-digit PINs", async () => {
    await expect(setAppLockPin("123")).rejects.toThrow("PIN must be 4 digits");
    await expect(setAppLockPin("abcd")).rejects.toThrow("PIN must be 4 digits");
    expect(await hasAppLockPin()).toBe(false);
  });

  it("locks out after 4 consecutive wrong PIN attempts and resets after success", async () => {
    await setAppLockPin("1234");

    for (let i = 0; i < 4; i++) {
      expect(await verifyAppLockPin("9999")).toBe(false);
    }

    expect(await getAppLockLockoutRemaining()).toBeGreaterThan(0);
    await expect(verifyAppLockPin("1234")).rejects.toThrow(PinLockedError);
    expect(await authenticateAppLockWithBiometrics()).toBe(false);
  });

  it("requires an app PIN before enabling biometrics", async () => {
    expect(await enableAppLockBiometrics()).toBe(false);
    expect(await isAppLockBiometricEnabled()).toBe(false);

    await setAppLockPin("2580");
    expect(await enableAppLockBiometrics()).toBe(true);
    expect(await isAppLockBiometricEnabled()).toBe(true);
    expect(await authenticateAppLockWithBiometrics()).toBe(true);
  });

  it("does not enable biometrics if the user cancels the enrollment prompt", async () => {
    await setAppLockPin("2580");
    mockAuthenticate.mockResolvedValueOnce({
      success: false,
      error: "user_cancel",
    });

    expect(await enableAppLockBiometrics()).toBe(false);
    expect(await isAppLockBiometricEnabled()).toBe(false);
  });

  it("reports biometric availability without requiring hardware key wrapping", async () => {
    expect(await isAppLockBiometricAvailable()).toBe(true);
    mockIsEnrolled.mockResolvedValueOnce(false);
    expect(await isAppLockBiometricAvailable()).toBe(false);
  });

  it("disables biometrics without removing the PIN", async () => {
    await setAppLockPin("1357");
    await enableAppLockBiometrics();
    await disableAppLockBiometrics();

    expect(await hasAppLockPin()).toBe(true);
    expect(await isAppLockBiometricEnabled()).toBe(false);
    expect(await authenticateAppLockWithBiometrics()).toBe(false);
  });

  it("clears PIN, biometrics, and lockout state on clearAppLock", async () => {
    await setAppLockPin("1357");
    await enableAppLockBiometrics();
    await clearAppLock();

    expect(await hasAppLockPin()).toBe(false);
    expect(await isAppLockBiometricEnabled()).toBe(false);
    expect(await getAppLockLockoutRemaining()).toBe(0);
  });
});
