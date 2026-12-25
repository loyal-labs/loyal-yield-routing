import { MOBILE_BUILD_HEADER } from "@loyal-labs/shared";
import bs58 from "bs58";
import { Buffer } from "buffer";
import Constants from "expo-constants";
import * as SecureStore from "expo-secure-store";

import { env } from "@/config/env";
import { isConnectionFailure } from "@/lib/network/connection-failure";
import {
  FetchTimeoutError,
  fetchWithTimeout,
} from "@/lib/network/fetch-with-timeout";
import { getWalletSigner } from "@/lib/solana/wallet/wallet-details";
import { isWalletRejection } from "@/lib/wallet/rejection";
import type { Signer, WalletStep } from "@/lib/wallet/signer";
import { awaitWalletApproval } from "@/lib/wallet/wallet-approval";
import { isWalletSessionError } from "@/lib/wallet/wallet-session-error";
import {
  type LifecycleErrorDetail,
  startLifecycleFlow,
} from "@/services/observability";

import type { EarnAuthFields } from "./earn-api";

const STORAGE_KEY = "earn.sessions.v2";
const LEGACY_STORAGE_KEY = "earn.session.v1";
const EXPIRY_SAFETY_MS = 5 * 60 * 1000;
const FAILED_MINT_COOLDOWN_MS = 60 * 1000;
const MINT_TIMEOUT_MS = 20_000;
// The server accepts a signed sign-in for five minutes after `issuedAt`.
const APPROVAL_REUSE_MS = 4 * 60 * 1000;
const SESSION_PURPOSE = "earn-max";
const SILENT_SIGNERS: ReadonlySet<Signer["kind"]> = new Set(["privy", "local"]);

type StoredEarnSession = { token: string; expiresAt: string };
type LegacyRecord = StoredEarnSession & { walletAddress: string };

let cached: Map<string, StoredEarnSession> | undefined;
let generation = 0;
const mints = new Map<string, Promise<string | null>>();
const failedMintAt = new Map<string, number>();
// Signed sign-ins the server has not answered yet. Memory only. Trying again
// after a dead connection then resends the approval the owner already gave
// instead of opening the wallet app once more.
const approvals = new Map<string, EarnAuthFields>();

// The wallet approved, but the server did not turn that into a session.
export class EarnSignInError extends Error {
  // Lets telemetry report a failed request rather than a bug in this app.
  readonly code = "earn_sign_in_failed";

  constructor(
    message: string,
    readonly status?: number,
    readonly detail?: LifecycleErrorDetail,
  ) {
    super(message);
    this.name = "EarnSignInError";
  }
}

// True for failures whose message tells the owner why signing in did not
// finish and what to do about it.
export function isEarnSignInFailure(error: unknown): error is Error {
  return (
    error instanceof EarnSignInError ||
    isWalletSessionError(error) ||
    isWalletRejection(error)
  );
}

export function earnHeaders(flowId?: string): Record<string, string> {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
  };
  if (env.vercelProtectionBypass) {
    headers["x-vercel-protection-bypass"] = env.vercelProtectionBypass;
  }
  if (flowId) {
    headers["x-loyal-flow-id"] = flowId;
  }
  headers[MOBILE_BUILD_HEADER] = Constants.nativeBuildVersion ?? "0";
  return headers;
}

export async function signEarnAuthFields(
  signer: Signer,
  purpose: typeof SESSION_PURPOSE,
  onStep?: (step: WalletStep) => void,
): Promise<EarnAuthFields> {
  const walletAddress = signer.publicKey.toBase58();
  const issuedAt = new Date().toISOString();
  const message = [
    "Loyal Mobile Earn",
    `purpose: ${purpose}`,
    `wallet: ${walletAddress}`,
    `issuedAt: ${issuedAt}`,
  ].join("\n");
  const signature = await signer.signMessage(
    Buffer.from(message, "utf8"),
    onStep,
  );
  return { walletAddress, signature: bs58.encode(signature), issuedAt };
}

async function loadStored(): Promise<Map<string, StoredEarnSession>> {
  if (cached) {
    return cached;
  }
  const loaded = new Map<string, StoredEarnSession>();
  try {
    const raw = await SecureStore.getItemAsync(STORAGE_KEY);
    if (raw) {
      for (const [wallet, entry] of Object.entries(
        JSON.parse(raw) as Record<string, StoredEarnSession>,
      )) {
        loaded.set(wallet, entry);
      }
    } else {
      const legacy = await SecureStore.getItemAsync(LEGACY_STORAGE_KEY);
      if (legacy) {
        const { walletAddress, ...entry } = JSON.parse(legacy) as LegacyRecord;
        loaded.set(walletAddress, entry);
      }
    }
  } catch {}
  cached ??= loaded;
  return cached;
}

async function persist(sessions: Map<string, StoredEarnSession>) {
  const snapshot = JSON.stringify(Object.fromEntries(sessions));
  try {
    await SecureStore.setItemAsync(STORAGE_KEY, snapshot);
    await SecureStore.deleteItemAsync(LEGACY_STORAGE_KEY);
  } catch {}
}

function isUsable(session: StoredEarnSession): boolean {
  const expiresAtMs = Date.parse(session.expiresAt);
  return (
    Number.isFinite(expiresAtMs) && expiresAtMs - EXPIRY_SAFETY_MS > Date.now()
  );
}

export async function getEarnSessionToken(
  walletAddress: string,
): Promise<string | null> {
  const stored = (await loadStored()).get(walletAddress);
  return stored && isUsable(stored) ? stored.token : null;
}

export async function clearEarnSession(): Promise<void> {
  generation += 1;
  cached = new Map();
  mints.clear();
  failedMintAt.clear();
  approvals.clear();
  try {
    await SecureStore.deleteItemAsync(STORAGE_KEY);
    await SecureStore.deleteItemAsync(LEGACY_STORAGE_KEY);
  } catch {}
}

export async function dropRejectedToken(
  walletAddress: string,
  token: string,
): Promise<void> {
  const startedAt = generation;
  const sessions = await loadStored();
  if (startedAt === generation && sessions.get(walletAddress)?.token === token) {
    sessions.delete(walletAddress);
    await persist(sessions);
  }
}

async function refusedSignIn(res: Response): Promise<EarnSignInError> {
  const payload = (await res.json().catch(() => null)) as {
    error?: { code?: string };
  } | null;
  if (payload?.error?.code === "stale_mobile_auth") {
    return new EarnSignInError(
      "Your phone's clock looks wrong, so sign-in was refused. Turn on automatic date and time in your phone's settings, then try again.",
      res.status,
    );
  }
  return new EarnSignInError(
    res.status === 401 || res.status === 400
      ? "Loyal couldn't verify your wallet's approval. Try again, and update your wallet app if it keeps happening."
      : "Your wallet approved, but Loyal couldn't finish signing you in. Try again in a minute.",
    res.status,
  );
}

async function postSignIn(auth: EarnAuthFields): Promise<Response> {
  try {
    return await fetchWithTimeout(
      `${env.apiBaseUrl}/api/smart-accounts/earn/session`,
      {
        method: "POST",
        headers: earnHeaders(),
        body: JSON.stringify(auth),
        timeoutMs: MINT_TIMEOUT_MS,
      },
    );
  } catch (error) {
    const timedOut = error instanceof FetchTimeoutError;
    if (!timedOut && !isConnectionFailure(error)) throw error;
    throw new EarnSignInError(
      "Your wallet approved, but Loyal's server didn't respond. Check your connection or VPN, then try again. If it keeps happening, close and reopen Loyal.",
      undefined,
      timedOut ? "request_timeout" : "network_unreachable",
    );
  }
}

async function mint(
  auth: EarnAuthFields,
  startedAt: number,
): Promise<string | null> {
  const res = await postSignIn(auth);
  if (res.status < 500 && res.status !== 429) {
    // Answered for good. Only an unanswered approval is worth resending.
    approvals.delete(auth.walletAddress);
  }
  if (!res.ok) {
    throw await refusedSignIn(res);
  }
  const payload = (await res.json()) as {
    token?: string;
    expiresAt?: string;
  };
  if (!payload.token || !payload.expiresAt) {
    throw new EarnSignInError(
      "Your wallet approved, but Loyal couldn't finish signing you in. Try again in a minute.",
      res.status,
    );
  }
  if (startedAt !== generation) {
    return null;
  }
  const sessions = await loadStored();
  if (startedAt !== generation) {
    return null;
  }
  sessions.set(auth.walletAddress, {
    expiresAt: payload.expiresAt,
    token: payload.token,
  });
  await persist(sessions);
  for (const listener of sessionListeners) {
    listener(auth.walletAddress);
  }
  return payload.token;
}

const sessionListeners = new Set<(walletAddress: string) => void>();

// Reads that skip prompting (seed-vault, MWA, deeplink signers) can only
// succeed once the owner authorizes a session elsewhere in the app; this lets
// them retry right then instead of at the next launch.
export function onEarnSessionMinted(
  listener: (walletAddress: string) => void,
): () => void {
  sessionListeners.add(listener);
  return () => {
    sessionListeners.delete(listener);
  };
}

function pendingApproval(walletAddress: string): EarnAuthFields | null {
  const auth = approvals.get(walletAddress);
  if (!auth) return null;
  if (Date.now() - Date.parse(auth.issuedAt) < APPROVAL_REUSE_MS) return auth;
  approvals.delete(walletAddress);
  return null;
}

// Always settles: the wallet and the server each get a deadline. Resolves to
// null only when a logout made the attempt pointless.
async function signIn(
  signer: Signer,
  startedAt: number,
  interactive: boolean,
): Promise<string | null> {
  const walletAddress = signer.publicKey.toBase58();
  const existing = await getEarnSessionToken(walletAddress);
  if (existing) {
    return existing;
  }
  // Background renewals are not reported: they repeat for as long as the phone
  // is offline, and nobody is waiting on them.
  const flow = interactive
    ? startLifecycleFlow({
        flowName: "auth.sign_in",
        flowVariant: "auto_reauth",
        walletAddress,
      })
    : null;
  const proof = { authProofKind: "message" as const };
  // Names the step being waited on, so a failure says where it stopped:
  // opening the wallet, its reauthorization, the signature, or the server.
  let stage:
    | "wallet_connect"
    | "signer_ready"
    | "wallet_approval"
    | "backend_session_valid" =
    signer.kind === "mwa" ? "wallet_connect" : "wallet_approval";
  flow?.start("intent", proof);
  try {
    let auth = pendingApproval(walletAddress);
    if (!auth) {
      const signing = signEarnAuthFields(signer, SESSION_PURPOSE, (step) => {
        stage = step === "connected" ? "signer_ready" : "wallet_approval";
      }).then((signed) => {
        // Also kept when it arrives after the deadline: the next attempt then
        // needs no second approval.
        if (startedAt === generation) approvals.set(walletAddress, signed);
        return signed;
      });
      auth = await awaitWalletApproval(signer, signing);
      flow?.observe("wallet_approval", proof);
    }
    stage = "backend_session_valid";
    const token = startedAt === generation ? await mint(auth, startedAt) : null;
    if (token) flow?.complete("completion", proof);
    else flow?.cancel(stage, proof);
    return token;
  } catch (error) {
    flow?.failFrom(stage, error, proof);
    throw error;
  }
}

function mintOnce(
  walletAddress: string,
  run: (startedAt: number) => Promise<string | null>,
): Promise<string | null> {
  const inFlight = mints.get(walletAddress);
  if (inFlight) {
    return inFlight;
  }
  const startedAt = generation;
  const minting: Promise<string | null> = run(startedAt)
    .catch((error: unknown) => {
      if (startedAt === generation) {
        failedMintAt.set(walletAddress, Date.now());
      }
      throw error;
    })
    .finally(() => {
      if (mints.get(walletAddress) === minting) {
        mints.delete(walletAddress);
      }
    });
  mints.set(walletAddress, minting);
  return minting;
}

// For actions the owner started. Rejects with the reason when signing in fails,
// so the screen can show it; trying again starts a new attempt.
export function ensureEarnSession(signer: Signer): Promise<string | null> {
  return mintOnce(signer.publicKey.toBase58(), (startedAt) =>
    signIn(signer, startedAt, true),
  );
}

async function activeSignerFor(walletAddress: string): Promise<Signer | null> {
  try {
    const signer = await getWalletSigner();
    return signer.publicKey.toBase58() === walletAddress ? signer : null;
  } catch {
    return null;
  }
}

function coolingDown(walletAddress: string): boolean {
  const failedAt = failedMintAt.get(walletAddress);
  return (
    failedAt !== undefined && Date.now() - failedAt < FAILED_MINT_COOLDOWN_MS
  );
}

export async function deliberateSession(
  signer: Signer,
): Promise<string | null> {
  return ensureEarnSession(signer);
}

export async function silentSession(signer: Signer): Promise<string | null> {
  const walletAddress = signer.publicKey.toBase58();
  if (!SILENT_SIGNERS.has(signer.kind) || coolingDown(walletAddress)) {
    return null;
  }
  return mintOnce(walletAddress, (startedAt) =>
    signIn(signer, startedAt, false),
  ).catch(() => null);
}

export async function silentEarnToken(
  walletAddress: string,
): Promise<string | null> {
  const token = await getEarnSessionToken(walletAddress);
  if (token) {
    return token;
  }
  const signer = await activeSignerFor(walletAddress);
  return signer ? silentSession(signer) : null;
}

type BearerInit = {
  body?: string;
  credentials?: RequestCredentials;
  flowId?: string;
  interactive?: boolean;
  method?: "GET" | "POST";
  signal?: AbortSignal;
  timeoutMs?: number;
};

function getWithBearer(
  url: string,
  token: string | null,
  init: BearerInit,
): Promise<Response> {
  return fetchWithTimeout(url, {
    body: init.body,
    credentials: init.credentials,
    method: init.method ?? "GET",
    signal: init.signal,
    timeoutMs: init.timeoutMs,
    headers: token
      ? { ...earnHeaders(init.flowId), Authorization: `Bearer ${token}` }
      : earnHeaders(init.flowId),
  });
}

async function isInvalidSession(res: Response): Promise<boolean> {
  if (res.status !== 401) {
    return false;
  }
  const payload = (await res
    .clone()
    .json()
    .catch(() => null)) as { error?: { code?: string } } | null;
  return payload?.error?.code === "invalid_mobile_session";
}

export async function earnWalletRead(
  walletAddress: string,
  url: string,
  init: BearerInit = {},
): Promise<Response> {
  const startedAt = generation;
  const renew = async () => {
    if (init.signal?.aborted) return null;
    const signer = await activeSignerFor(walletAddress);
    if (!signer || init.signal?.aborted) return null;
    return init.interactive ? deliberateSession(signer) : silentSession(signer);
  };
  const token = init.interactive
    ? (await getEarnSessionToken(walletAddress)) ?? (await renew())
    : await silentEarnToken(walletAddress);
  if (init.interactive && !token) {
    throw new Error("Authorize this wallet to continue.");
  }
  const res = await getWithBearer(url, token, init);
  if (!token || !(await isInvalidSession(res))) {
    return res;
  }
  await dropRejectedToken(walletAddress, token);
  const fresh = await renew();
  if (!fresh) {
    return res;
  }
  const retried = await getWithBearer(url, fresh, init);
  const rejected = await isInvalidSession(retried);
  if (rejected && startedAt === generation) {
    failedMintAt.set(walletAddress, Date.now());
  }
  return retried;
}
