import * as SecureStore from "expo-secure-store";

const MWA_ACCOUNT_KEY = "loyal.mwaAccount";

export type StoredMwaAccount = {
  authToken: string;
  publicKey: string;
  label?: string;
  walletUriBase?: string;
};

export function sanitizeMwaWalletUriBase(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  try {
    const parsed = new URL(trimmed);
    // MWA 2.0 spec requires https: App Links for wallet_uri_base.
    if (parsed.protocol !== "https:" || !parsed.hostname) return undefined;
    return trimmed;
  } catch {
    return undefined;
  }
}

function parseStoredMwaAccount(value: unknown): StoredMwaAccount | null {
  if (typeof value !== "object" || value === null) return null;
  const v = value as Record<string, unknown>;
  if (typeof v.authToken !== "string" || typeof v.publicKey !== "string") {
    return null;
  }
  const walletUriBase = sanitizeMwaWalletUriBase(v.walletUriBase);
  return {
    authToken: v.authToken,
    publicKey: v.publicKey,
    label: typeof v.label === "string" ? v.label : undefined,
    ...(walletUriBase ? { walletUriBase } : {}),
  };
}

export async function storeMwaAccount(
  account: StoredMwaAccount,
): Promise<void> {
  await SecureStore.setItemAsync(MWA_ACCOUNT_KEY, JSON.stringify(account));
}

export async function loadMwaAccount(): Promise<StoredMwaAccount | null> {
  const raw = await SecureStore.getItemAsync(MWA_ACCOUNT_KEY);
  if (!raw) return null;
  try {
    return parseStoredMwaAccount(JSON.parse(raw));
  } catch {
    return null;
  }
}

export async function clearMwaAccount(): Promise<void> {
  await SecureStore.deleteItemAsync(MWA_ACCOUNT_KEY);
}
