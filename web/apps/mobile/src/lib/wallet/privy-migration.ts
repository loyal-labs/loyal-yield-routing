import { Buffer } from "buffer";

import { withDeadline } from "@/lib/network/with-deadline";
import { mmkv } from "@/lib/storage";

import { isWalletRejection } from "./rejection";
import type { Signer } from "./signer";
import { awaitWalletApproval } from "./wallet-approval";

export const PRIVY_MIGRATION_DONE_KEY = "loyal:privy-migration-done";
// Domain/uri are echoed into the SIWS message; Privy validates the domain
// against the app's allowed origins.
export const SIWS_DOMAIN = "askloyal.com";
export const SIWS_URI = "https://askloyal.com/mobile";

// Privy's SDK calls have no timeout of their own.
const PRIVY_TIMEOUT_MS = 20_000;

function privyUnreachable(): Error {
  return new Error(
    "The sign-in service didn't respond. Check your connection or VPN, then try again.",
  );
}

export type SiwsLogin<User = unknown> = {
  generateMessage(args: {
    wallet: { address: string };
    from: { domain: string; uri: string };
  }): Promise<{ message: string }>;
  login(args: { message: string; signature: string }): Promise<User>;
};

export async function signInWithSigner<User>(
  signer: Signer,
  siws: SiwsLogin<User>,
  signal?: AbortSignal,
): Promise<User> {
  const { message } = await withDeadline(
    siws.generateMessage({
      wallet: { address: signer.publicKey.toBase58() },
      from: { domain: SIWS_DOMAIN, uri: SIWS_URI },
    }),
    PRIVY_TIMEOUT_MS,
    privyUnreachable,
  );
  if (signal?.aborted) throw new Error("Sign-in was cancelled.");
  const signature = await awaitWalletApproval(
    signer,
    signer.signMessage(Buffer.from(message, "utf8")),
  );
  if (signal?.aborted) throw new Error("Sign-in was cancelled.");
  return withDeadline(
    siws.login({ message, signature: Buffer.from(signature).toString("base64") }),
    PRIVY_TIMEOUT_MS,
    privyUnreachable,
  );
}

type DoneFlag = {
  getBoolean(key: string): boolean | undefined;
  setBoolean(key: string, value: boolean): void;
};

export type PrivyMigrationResult = "done" | "skipped" | "declined" | "failed";

const migrations = new Map<string, Promise<PrivyMigrationResult>>();

// Onboarding and the wallet provider both start this for a wallet that was just
// connected. Sharing the attempt keeps the wallet app from asking for the same
// signature twice, the second time right after the owner approved the first.
export function migrateSignerToPrivy(
  signer: Signer,
  siws: SiwsLogin,
  storage: DoneFlag = mmkv,
): Promise<PrivyMigrationResult> {
  if (storage.getBoolean(PRIVY_MIGRATION_DONE_KEY)) {
    return Promise.resolve("skipped");
  }
  const address = signer.publicKey.toBase58();
  const running = migrations.get(address);
  if (running) return running;
  const migration = runMigration(signer, siws, storage).finally(() => {
    migrations.delete(address);
  });
  migrations.set(address, migration);
  return migration;
}

async function runMigration(
  signer: Signer,
  siws: SiwsLogin,
  storage: DoneFlag,
): Promise<PrivyMigrationResult> {
  try {
    await signInWithSigner(signer, siws);
    storage.setBoolean(PRIVY_MIGRATION_DONE_KEY, true);
    return "done";
  } catch (error) {
    if (isWalletRejection(error)) return "declined";
    console.warn("[privy] migration failed", error);
    return "failed";
  }
}
