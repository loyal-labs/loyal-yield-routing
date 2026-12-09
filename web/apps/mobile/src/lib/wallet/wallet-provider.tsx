import {
  getAllUserEmbeddedSolanaWallets,
  getEntropyDetailsFromAccount,
  getUserEmbeddedEthereumWallet,
  useEmbeddedSolanaWallet,
  useIdentityToken,
  useLoginWithSiws,
  usePrivy,
  usePrivyClient,
} from "@privy-io/expo";
import type { User as PrivyUser } from "@privy-io/expo";
import { Keypair } from "@solana/web3.js";
import * as SeedVault from "expo-seed-vault";
import type { VaultAccount } from "expo-seed-vault";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { ReactNode } from "react";
import { AppState } from "react-native";

import { isPrivyConfigured } from "@/components/wallet/PrivyProviderRoot";
import {
  clearPending,
  notifyPending,
} from "@/features/referrals/pending-code";
import {
  identifyWallet,
  resetAnalytics,
  track,
} from "@/lib/analytics/analytics";
import { WALLET_SETUP_EVENTS } from "@/lib/analytics/wallet-setup-events";
import { mmkv } from "@/lib/storage";
import { clearEarnSession } from "@/lib/solana/earn/earn-session";
import {
  clearWalletSignerCache,
  setWalletSigner,
} from "@/lib/solana/wallet/wallet-details";

import {
  authenticateAppLockWithBiometrics,
  clearAppLock,
  disableAppLockBiometrics,
  enableAppLockBiometrics,
  hasAppLockPin,
  isAppLockBiometricEnabled,
  setAppLockPin,
  verifyAppLockPin,
} from "./app-lock";
import {
  authenticateWithBiometrics,
  disableBiometrics,
  enableBiometrics,
  isBiometricEnabled,
} from "./biometrics";
import {
  clearStoredKeypair,
  resetAttempts,
  getLockoutRemaining,
  getStoredPublicKey,
  hasStoredKeypair,
  importKeypair,
  loadKeypair,
  storeKeypair,
  changePin as changeKeypairPin,
} from "./keypair-storage";
import {
  clearDeeplinkSession,
  loadDeeplinkSession,
  storeDeeplinkSession,
  type StoredDeeplinkSession,
} from "./deeplink-session-storage";
import { DeeplinkSigner } from "./deeplink-signer";
import {
  clearMwaAccount,
  loadMwaAccount,
  storeMwaAccount,
  type StoredMwaAccount,
} from "./mwa-account-storage";
import { MwaSigner } from "./mwa-signer";
import {
  migrateSignerToPrivy,
  PRIVY_MIGRATION_DONE_KEY,
  type PrivyMigrationResult,
} from "./privy-migration";
import { exchangePrivySession } from "./privy-session";
import { PrivyEmbeddedSigner, PrivyExternalWalletError } from "./privy-signer";
import { SeedVaultSigner } from "./seed-vault-signer";
import { LocalKeypairSigner, Signer } from "./signer";
import {
  clearVaultAccount,
  hasVaultAccount,
  loadVaultAccount,
  storeVaultAccount,
} from "./vault-account-storage";

export type WalletState =
  | "loading"
  | "noWallet"
  | "locked"
  | "unlocked"
  | "vault-unlocked";

export function isWalletUnlocked(state: WalletState): boolean {
  return state === "unlocked" || state === "vault-unlocked";
}

interface WalletContextValue {
  state: WalletState;
  signer: Signer | null;
  publicKey: string | null;
  onboardingReplayActive: boolean;

  importWallet: (secretKey: Uint8Array, pin: string, expectedPublicKey?: string) => Promise<Keypair>;
  finalizeSigner: (
    keypair: Keypair,
    pin: string,
    opts?: { alreadyStored?: boolean },
  ) => Promise<void>;
  finalizeMwaSigner: (account: StoredMwaAccount) => Promise<void>;
  finalizeDeeplinkSigner: (session: StoredDeeplinkSession) => Promise<void>;
  finalizeVaultSigner: (account: VaultAccount) => Promise<void>;
  finalizePrivySigner: (
    user: PrivyUser,
    opts?: { useEmbedded?: boolean },
  ) => Promise<void>;
  privyMigrationStatus: "idle" | PrivyMigrationResult;

  unlock: (pin: string) => Promise<void>;
  unlockWithBiometrics: () => Promise<boolean>;
  lock: () => void;

  hasPasscode: boolean;
  lockedWalletKind: Signer["kind"] | null;
  biometricEnabled: boolean;
  setBiometricEnabled: (pin: string, enabled: boolean) => Promise<void>;
  verifyPin: (pin: string) => Promise<boolean>;
  setAppPasscode: (
    pin: string,
    opts?: { enableBiometrics?: boolean },
  ) => Promise<void>;
  removeAppPasscode: (currentPin: string) => Promise<void>;

  changePin: (currentPin: string, newPin: string) => Promise<void>;
  resetWallet: () => Promise<void>;
  getSecretKeyHex: () => string | null;
  startOnboardingReplay: () => void;
  finishOnboardingReplay: () => void;
}

const WalletContext = createContext<WalletContextValue | null>(null);

const PRIVY_EMBEDDED_KEY = "loyal:privy-embedded-wallet";

export function useWallet(): WalletContextValue {
  const ctx = useContext(WalletContext);
  if (!ctx) throw new Error("useWallet must be used within WalletProvider");
  return ctx;
}

type PrivyBindings = {
  isReady: boolean;
  user: PrivyUser | null;
  logout: () => Promise<void>;
  wallet: ReturnType<typeof useEmbeddedSolanaWallet>;
  client: ReturnType<typeof usePrivyClient>;
  siws: ReturnType<typeof useLoginWithSiws>;
  getIdentityToken: () => Promise<string | null>;
};

export function WalletProvider({ children }: { children: ReactNode }) {
  if (!isPrivyConfigured()) {
    return <WalletProviderCore privy={null}>{children}</WalletProviderCore>;
  }
  return <WalletProviderWithPrivy>{children}</WalletProviderWithPrivy>;
}

function WalletProviderWithPrivy({ children }: { children: ReactNode }) {
  const { isReady, user, logout } = usePrivy();
  const wallet = useEmbeddedSolanaWallet();
  const client = usePrivyClient();
  const siws = useLoginWithSiws();
  const { getIdentityToken } = useIdentityToken();
  const privy = useMemo<PrivyBindings>(
    () => ({ isReady, user, logout, wallet, client, siws, getIdentityToken }),
    [isReady, user, logout, wallet, client, siws, getIdentityToken],
  );
  return <WalletProviderCore privy={privy}>{children}</WalletProviderCore>;
}

type VaultIdentifySource = "mwa" | "deeplink" | "vault" | "privy";

type PendingVaultSession = {
  signer: Signer;
  publicKey: string;
  identifySource: VaultIdentifySource;
};

function identifySourceForVaultKind(
  kind: Exclude<Signer["kind"], "local">,
): VaultIdentifySource {
  return kind === "seed-vault" ? "vault" : kind;
}

function WalletProviderCore({
  children,
  privy,
}: {
  children: ReactNode;
  privy: PrivyBindings | null;
}) {
  const [state, setState] = useState<WalletState>("loading");
  const [privyMigrationStatus, setPrivyMigrationStatus] = useState<
    "idle" | PrivyMigrationResult
  >("idle");
  const [signer, setSigner] = useState<Signer | null>(null);
  const [publicKey, setPublicKey] = useState<string | null>(null);
  const [hasPasscode, setHasPasscode] = useState(false);
  const [lockedWalletKind, setLockedWalletKind] = useState<
    Signer["kind"] | null
  >(null);
  const [biometricEnabled, setBiometricEnabledState] = useState(false);
  const [onboardingReplayActive, setOnboardingReplayActive] = useState(false);
  const pendingVaultSessionRef = useRef<PendingVaultSession | null>(null);

  const hydrateVaultSession = useCallback(
    async (session: PendingVaultSession) => {
      const appPinSet = await hasAppLockPin();
      if (appPinSet) {
        const appBioEnabled = await isAppLockBiometricEnabled();
        pendingVaultSessionRef.current = session;
        setSigner(null);
        clearWalletSignerCache();
        setPublicKey(session.publicKey);
        setHasPasscode(true);
        setBiometricEnabledState(appBioEnabled);
        setLockedWalletKind(session.signer.kind);
        setState("locked");
        return;
      }

      pendingVaultSessionRef.current = null;
      setSigner(session.signer);
      setPublicKey(session.publicKey);
      setWalletSigner(session.signer);
      setHasPasscode(false);
      setBiometricEnabledState(false);
      setLockedWalletKind(null);
      identifyWallet(session.publicKey, session.identifySource);
      setState("vault-unlocked");
    },
    [],
  );

  // Initialize — check if a wallet exists (external-wallet metadata wins over
  // local encrypted storage; they are mutually exclusive on disk because
  // resetWallet clears all of them).
  // Legacy wallets (MWA, deeplink, Seed Vault, local keypair) boot from
  // on-device metadata alone and never wait for Privy: its readiness needs
  // the hidden auth WebView to load from the network, so gating on it would
  // hang existing users on the spinner offline. Only the "nothing on device"
  // case needs Privy, to tell an embedded-wallet user from a new one.
  const privyReady = privy === null || privy.isReady;
  const privyEmbedded = privy?.wallet.wallets?.[0] ?? null;
  const privyHasUser = privy?.user != null;
  const [noLegacyWallet, setNoLegacyWallet] = useState(false);
  useEffect(() => {
    (async () => {
      const mwa = await loadMwaAccount();
      if (mwa) {
        const next = new MwaSigner(
          mwa.authToken,
          mwa.publicKey,
          mwa.label,
          mwa.walletUriBase,
        );
        await hydrateVaultSession({
          signer: next,
          publicKey: mwa.publicKey,
          identifySource: "mwa",
        });
        return;
      }

      const deeplink = await loadDeeplinkSession();
      if (deeplink) {
        const next = new DeeplinkSigner(deeplink);
        await hydrateVaultSession({
          signer: next,
          publicKey: deeplink.publicKey,
          identifySource: "deeplink",
        });
        return;
      }

      const vaultExists = await hasVaultAccount();
      if (vaultExists) {
        const vault = await loadVaultAccount();
        if (vault) {
          const next = new SeedVaultSigner(
            vault.authToken,
            vault.derivationPath,
            vault.publicKey,
          );
          await hydrateVaultSession({
            signer: next,
            publicKey: vault.publicKey,
            identifySource: "vault",
          });
          return;
        }
      }

      const exists = await hasStoredKeypair();
      if (exists) {
        const pk = await getStoredPublicKey();
        setPublicKey(pk);
        setHasPasscode(true);
        setLockedWalletKind("local");
        const bioEnabled = await isBiometricEnabled();
        setBiometricEnabledState(bioEnabled);
        setState("locked");
      } else {
        setNoLegacyWallet(true);
      }
    })();
  }, [hydrateVaultSession]);

  const privyBootDone = useRef(false);
  useEffect(() => {
    if (!noLegacyWallet || !privyReady || privyBootDone.current) return;
    privyBootDone.current = true;
    (async () => {
      if (privyHasUser && privyEmbedded && mmkv.getBoolean(PRIVY_EMBEDDED_KEY)) {
        const provider = await privyEmbedded.getProvider();
        const next = new PrivyEmbeddedSigner(provider, privyEmbedded.address);
        await hydrateVaultSession({
          signer: next,
          publicKey: privyEmbedded.address,
          identifySource: "privy",
        });
      } else {
        setState("noWallet");
      }
    })();
  }, [
    noLegacyWallet,
    privyReady,
    privyHasUser,
    privyEmbedded,
    hydrateVaultSession,
  ]);

  const backgroundedAt = useRef<number | null>(null);
  const AUTO_LOCK_GRACE_MS = 30_000;
  const lockInternal = useCallback(() => {
    if (state === "unlocked") {
      setSigner(null);
      clearWalletSignerCache();
      setLockedWalletKind("local");
      setState("locked");
      return;
    }
    if (
      state === "vault-unlocked" &&
      hasPasscode &&
      signer &&
      publicKey &&
      signer.kind !== "local"
    ) {
      pendingVaultSessionRef.current = {
        signer,
        publicKey,
        identifySource: identifySourceForVaultKind(signer.kind),
      };
      setSigner(null);
      clearWalletSignerCache();
      setLockedWalletKind(signer.kind);
      setState("locked");
    }
  }, [state, hasPasscode, signer, publicKey]);
  const lock = useCallback(() => {
    lockInternal();
  }, [lockInternal]);

  useEffect(() => {
    const canAutoLock =
      state === "unlocked" || (state === "vault-unlocked" && hasPasscode);
    const subscription = AppState.addEventListener("change", (nextState) => {
      if (nextState === "background" && canAutoLock) {
        backgroundedAt.current = Date.now();
      }
      if (
        nextState === "active" &&
        canAutoLock &&
        backgroundedAt.current
      ) {
        const elapsed = Date.now() - backgroundedAt.current;
        backgroundedAt.current = null;
        if (elapsed > AUTO_LOCK_GRACE_MS) {
          lockInternal();
        }
      }
    });
    return () => subscription.remove();
  }, [state, hasPasscode, lockInternal]);

  const importWallet = useCallback(
    async (secretKey: Uint8Array, pin: string, expectedPublicKey?: string) => {
      const keypair = await importKeypair(secretKey, pin, expectedPublicKey);
      if (expectedPublicKey) {
        // The replacement is stored; the old biometric PIN may now be stale.
        await disableBiometrics();
        setBiometricEnabledState(false);
      }
      return keypair;
    },
    [],
  );

  const finalizeSigner = useCallback(
    async (kp: Keypair, pin: string, opts?: { alreadyStored?: boolean }) => {
      if (!opts?.alreadyStored) {
        await storeKeypair(kp, pin);
      }
      pendingVaultSessionRef.current = null;
      const next = new LocalKeypairSigner(kp);
      const pk = kp.publicKey.toBase58();
      setSigner(next);
      setPublicKey(pk);
      setWalletSigner(next);
      setHasPasscode(true);
      setLockedWalletKind(null);
      setState("unlocked");
      const source: "created" | "imported" = opts?.alreadyStored
        ? "imported"
        : "created";
      identifyWallet(pk, source);
      track(
        source === "imported"
          ? WALLET_SETUP_EVENTS.walletImported
          : WALLET_SETUP_EVENTS.walletCreated,
        { source },
      );
    },
    [],
  );

  const finalizeMwaSigner = useCallback(async (account: StoredMwaAccount) => {
    await storeMwaAccount(account);
    pendingVaultSessionRef.current = null;
    const next = new MwaSigner(
      account.authToken,
      account.publicKey,
      account.label,
      account.walletUriBase,
    );
    setSigner(next);
    setPublicKey(account.publicKey);
    setWalletSigner(next);
    setHasPasscode(false);
    setBiometricEnabledState(false);
    setLockedWalletKind(null);
    setState("vault-unlocked");
    identifyWallet(account.publicKey, "mwa");
    track(WALLET_SETUP_EVENTS.walletCreated, { source: "mwa" });
  }, []);

  const finalizeDeeplinkSigner = useCallback(
    async (session: StoredDeeplinkSession) => {
      await storeDeeplinkSession(session);
      pendingVaultSessionRef.current = null;
      const next = new DeeplinkSigner(session);
      setSigner(next);
      setPublicKey(session.publicKey);
      setWalletSigner(next);
      setHasPasscode(false);
      setBiometricEnabledState(false);
      setLockedWalletKind(null);
      setState("vault-unlocked");
      identifyWallet(session.publicKey, "deeplink");
      track(WALLET_SETUP_EVENTS.walletCreated, { source: session.provider });
    },
    [],
  );

  // Legacy direct Seed Vault connect — the onboarding fallback for binaries
  // that predate the MWA native module (pre-42 builds receiving current JS
  // via OTA). Like MWA, finalizes without PIN/biometric setup.
  const finalizeVaultSigner = useCallback(async (account: VaultAccount) => {
    await storeVaultAccount({
      authToken: account.authToken,
      derivationPath: account.derivationPath,
      publicKey: account.publicKey,
    });
    pendingVaultSessionRef.current = null;
    const next = new SeedVaultSigner(
      account.authToken,
      account.derivationPath,
      account.publicKey,
    );
    setSigner(next);
    setPublicKey(account.publicKey);
    setWalletSigner(next);
    setHasPasscode(false);
    setBiometricEnabledState(false);
    setLockedWalletKind(null);
    setState("vault-unlocked");
    identifyWallet(account.publicKey, "vault");
    track(WALLET_SETUP_EVENTS.walletCreated, { source: "vault" });
  }, []);

  const exchangeSession = useCallback(
    async (sessionSigner: Signer) => {
      if (!privy) return;
      try {
        const token = await privy.getIdentityToken();
        if (token) {
          await exchangePrivySession(token, sessionSigner);
          notifyPending();
        }
      } catch (error) {
        console.warn("[privy] session exchange failed", error);
      }
    },
    [privy],
  );

  // Email / OAuth sign-in landed on a Privy user. Works from the `user` the
  // login call returned and the Privy client directly: the hook state
  // (`privy.user`, `privy.wallet`) still reflects the pre-login session in
  // this tick. Hydrates the embedded wallet when the user has one, creates
  // it for a brand-new user, and hands off to wallet connect when the only
  // linked wallets are external (Seed Vault, Phantom): minting a second
  // address next to the user's funds would leave the app signing with the
  // wrong one.
  const finalizePrivySigner = useCallback(
    async (user: PrivyUser, opts?: { useEmbedded?: boolean }) => {
      if (!privy) throw new Error("Privy is not configured.");
      // Same precedence as web (privy-session-sync.tsx): an external wallet
      // the user linked themselves is where their funds are, so it wins over
      // an embedded one unless the user picked the embedded one explicitly.
      // Never mint an embedded wallet for a user who has any Solana wallet:
      // it would sit empty next to their real address.
      const external = user.linked_accounts.find(
        (a) =>
          a.type === "wallet" &&
          a.chain_type === "solana" &&
          a.connector_type !== "embedded",
      );
      let account = getAllUserEmbeddedSolanaWallets(user)[0] ?? null;
      if (external && "address" in external && !opts?.useEmbedded) {
        throw new PrivyExternalWalletError(
          external.address,
          "wallet_client_type" in external ? external.wallet_client_type : undefined,
          account?.address,
        );
      }
      if (!account) {
        // A user who got an Ethereum embedded wallet on web must pass it here,
        // or Solana creation fails inside Privy's secure context.
        const created = await privy.client.embeddedWallet.createSolana({
          ethereumAccount: getUserEmbeddedEthereumWallet(user) ?? undefined,
        });
        account = getAllUserEmbeddedSolanaWallets(created.user)[0] ?? null;
        if (!account) throw new Error("Embedded wallet creation returned no wallet.");
      }
      const { entropyId, entropyIdVerifier } = getEntropyDetailsFromAccount(account);
      const provider = await privy.client.embeddedWallet.getSolanaProvider(
        account,
        entropyId,
        entropyIdVerifier,
      );
      pendingVaultSessionRef.current = null;
      const next = new PrivyEmbeddedSigner(provider, account.address);
      mmkv.setBoolean(PRIVY_EMBEDDED_KEY, true);
      void exchangeSession(next);
      setSigner(next);
      setPublicKey(account.address);
      setWalletSigner(next);
      setHasPasscode(false);
      setBiometricEnabledState(false);
      setLockedWalletKind(null);
      setState("vault-unlocked");
      identifyWallet(account.address, "privy");
      track(WALLET_SETUP_EVENTS.walletCreated, { source: "privy" });
    },
    [privy, exchangeSession],
  );

  const migrationAttempted = useRef<string | null>(null);
  useEffect(() => {
    if (!privy || !privy.isReady || privy.user || !signer) return;
    if (signer.kind === "privy") return;
    const address = signer.publicKey.toBase58();
    if (migrationAttempted.current === address) return;
    migrationAttempted.current = address;
    void (async () => {
      const result = await migrateSignerToPrivy(signer, privy.siws);
      setPrivyMigrationStatus(result);
      if (result === "done") {
        void exchangeSession(signer);
        track(WALLET_SETUP_EVENTS.walletCreated, { source: "privy_migration" });
      }
    })();
  }, [privy, signer, exchangeSession]);

  const unlock = useCallback(async (pin: string) => {
    const pendingVault = pendingVaultSessionRef.current;
    if (pendingVault) {
      const valid = await verifyAppLockPin(pin);
      if (!valid) throw new Error("Incorrect PIN");
      pendingVaultSessionRef.current = null;
      setSigner(pendingVault.signer);
      setPublicKey(pendingVault.publicKey);
      setWalletSigner(pendingVault.signer);
      setLockedWalletKind(null);
      setState("vault-unlocked");
      identifyWallet(pendingVault.publicKey, pendingVault.identifySource);
      return;
    }

    const kp = await loadKeypair(pin);
    if (!kp) throw new Error("Incorrect PIN");
    const next = new LocalKeypairSigner(kp);
    const pk = kp.publicKey.toBase58();
    setSigner(next);
    setPublicKey(pk);
    setWalletSigner(next);
    setHasPasscode(true);
    setLockedWalletKind(null);
    setState("unlocked");
    identifyWallet(pk, "imported");
  }, []);

  const unlockWithBiometrics = useCallback(async () => {
    const pendingVault = pendingVaultSessionRef.current;
    if (pendingVault) {
      const ok = await authenticateAppLockWithBiometrics();
      if (!ok) {
        setBiometricEnabledState(await isAppLockBiometricEnabled());
        return false;
      }
      pendingVaultSessionRef.current = null;
      setSigner(pendingVault.signer);
      setPublicKey(pendingVault.publicKey);
      setWalletSigner(pendingVault.signer);
      setLockedWalletKind(null);
      setState("vault-unlocked");
      identifyWallet(pendingVault.publicKey, pendingVault.identifySource);
      return true;
    }

    if ((await getLockoutRemaining()) > 0) return false;
    const secretKey = await authenticateWithBiometrics();
    if (!secretKey) {
      setBiometricEnabledState(await isBiometricEnabled());
      return false;
    }
    try {
      const kp = Keypair.fromSecretKey(secretKey);
      if (kp.publicKey.toBase58() !== (await getStoredPublicKey())) return false;
      const next = new LocalKeypairSigner(kp);
      const pk = kp.publicKey.toBase58();
      setSigner(next);
      setPublicKey(pk);
      setWalletSigner(next);
      setHasPasscode(true);
      setLockedWalletKind(null);
      setState("unlocked");
      identifyWallet(pk, "imported");
      await resetAttempts();
      return true;
    } catch {
      return false;
    }
  }, []);

  const verifyPin = useCallback(
    async (pin: string) => {
      if (state === "vault-unlocked") {
        return verifyAppLockPin(pin);
      }
      return (await loadKeypair(pin)) !== null;
    },
    [state],
  );

  const setAppPasscode = useCallback(
    async (pin: string, opts?: { enableBiometrics?: boolean }) => {
      await setAppLockPin(pin);
      setHasPasscode(true);
      if (opts?.enableBiometrics) {
        setBiometricEnabledState(await enableAppLockBiometrics());
      }
    },
    [],
  );

  const removeAppPasscode = useCallback(async (currentPin: string) => {
    const valid = await verifyAppLockPin(currentPin);
    if (!valid) throw new Error("Incorrect PIN");
    await clearAppLock();
    setHasPasscode(false);
    setBiometricEnabledState(false);
  }, []);

  const setBiometricEnabled = useCallback(
    async (pin: string, enabled: boolean) => {
      if (state === "vault-unlocked") {
        if (enabled) {
          const valid = await verifyAppLockPin(pin);
          if (!valid) throw new Error("Incorrect PIN");
          setBiometricEnabledState(await enableAppLockBiometrics());
        } else {
          await disableAppLockBiometrics();
          setBiometricEnabledState(false);
        }
        return;
      }

      if (enabled) {
        const kp = await loadKeypair(pin);
        if (!kp) throw new Error("Incorrect PIN");
        setBiometricEnabledState(await enableBiometrics(kp.secretKey));
      } else {
        await disableBiometrics();
        setBiometricEnabledState(false);
      }
    },
    [state],
  );

  const changePinAction = useCallback(
    async (currentPin: string, newPin: string) => {
      if (state === "vault-unlocked") {
        const valid = await verifyAppLockPin(currentPin);
        if (!valid) throw new Error("Incorrect PIN");
        await setAppLockPin(newPin);
        return;
      }
      if (!signer || !(signer instanceof LocalKeypairSigner)) {
        throw new Error("Wallet must be unlocked");
      }
      const verified = await loadKeypair(currentPin);
      if (!verified) throw new Error("Incorrect PIN");
      await changeKeypairPin(signer.keypair, newPin);
    },
    [state, signer],
  );

  const resetWallet = useCallback(
    async () => {
      // Only perform silent in-process cleanup on reset. Calling MWA
      // deauthorize or Phantom/Solflare deeplink disconnect opens the external
      // wallet app and pulls the user out of Loyal; dropping our local session
      // tokens disconnects cleanly without switching apps.
      const activeSigner = signer ?? pendingVaultSessionRef.current?.signer;
      if (activeSigner instanceof SeedVaultSigner) {
        try {
          await SeedVault.deauthorize(activeSigner.authToken);
        } catch (error) {
          console.warn("[wallet] SeedVault.deauthorize failed", error);
        }
      }

      if (privy) {
        try {
          await privy.logout();
        } catch (error) {
          console.warn("[wallet] Privy logout failed", error);
        }
      }
      mmkv.setBoolean(PRIVY_MIGRATION_DONE_KEY, false);
      mmkv.setBoolean(PRIVY_EMBEDDED_KEY, false);
      await clearPending();

      await clearMwaAccount();
      await clearDeeplinkSession();
      await clearVaultAccount();
      await clearStoredKeypair();
      await disableBiometrics();
      await clearAppLock();
      pendingVaultSessionRef.current = null;
      setSigner(null);
      setPublicKey(null);
      setHasPasscode(false);
      setLockedWalletKind(null);
      clearWalletSignerCache();
      await clearEarnSession();
      setBiometricEnabledState(false);
      setState("noWallet");
      track(WALLET_SETUP_EVENTS.walletReset);
      resetAnalytics();
    },
    [signer, privy],
  );

  const getSecretKeyHex = useCallback(() => {
    if (!signer || !(signer instanceof LocalKeypairSigner)) return null;
    return signer.getSecretKeyHex();
  }, [signer]);

  const startOnboardingReplay = useCallback(() => {
    setOnboardingReplayActive(true);
  }, []);

  const finishOnboardingReplay = useCallback(() => {
    setOnboardingReplayActive(false);
  }, []);

  const value = useMemo<WalletContextValue>(
    () => ({
      state,
      signer,
      publicKey,
      onboardingReplayActive,
      importWallet,
      finalizeSigner,
      finalizeMwaSigner,
      finalizeDeeplinkSigner,
      finalizeVaultSigner,
      finalizePrivySigner,
      privyMigrationStatus,
      unlock,
      unlockWithBiometrics,
      lock,
      hasPasscode,
      lockedWalletKind,
      biometricEnabled,
      setBiometricEnabled,
      verifyPin,
      setAppPasscode,
      removeAppPasscode,
      changePin: changePinAction,
      resetWallet,
      getSecretKeyHex,
      startOnboardingReplay,
      finishOnboardingReplay,
    }),
    [
      state,
      signer,
      publicKey,
      onboardingReplayActive,
      importWallet,
      finalizeSigner,
      finalizeMwaSigner,
      finalizeDeeplinkSigner,
      finalizeVaultSigner,
      finalizePrivySigner,
      privyMigrationStatus,
      unlock,
      unlockWithBiometrics,
      lock,
      hasPasscode,
      lockedWalletKind,
      biometricEnabled,
      setBiometricEnabled,
      verifyPin,
      setAppPasscode,
      removeAppPasscode,
      changePinAction,
      resetWallet,
      getSecretKeyHex,
      startOnboardingReplay,
      finishOnboardingReplay,
    ],
  );

  return (
    <WalletContext.Provider value={value}>{children}</WalletContext.Provider>
  );
}
