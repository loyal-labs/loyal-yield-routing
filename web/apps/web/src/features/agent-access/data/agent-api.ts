import type {
  AgentActivityEvent,
  ApprovalScenario,
  ApprovalScenarioKind,
  AssistantId,
  ConnectedAgentGrant,
} from "../types";

export type ApiGuardrails = {
  maxEntryFeeBps?: number;
  reversalCooldownSec?: number;
  dailyInternalCapUsd?: number;
  openCapEnabled?: boolean;
  openPerTxCapUsd?: number;
  openDailyCapUsd?: number;
};

type ApiGrant = {
  id: string;
  name: string;
  assistant: string;
  authKind: string;
  scopes: string[];
  status: string;
  guardrails?: ApiGuardrails;
  lastUsedAt: string;
  expiresAt: string;
  createdAt: string;
};

type ApiAuditEvent = {
  id: string;
  assistant: string;
  eventKind: string;
  toolName?: string;
  outcome: string;
  detail?: Record<string, unknown>;
  createdAt: string;
};

export type AgentSpendingLimitsSummary = {
  openCapEnabled: boolean;
  openCapPolicyPda?: string;
  openPerTxCapUsd: number;
  openDailyCapUsd: number;
  openUsed24hUsd: number;
  openRemaining24hUsd: number;
  trustedPolicyActive: boolean;
  trustedPolicyPda?: string;
  trustedUsed24hUsd: number;
  trustedDestinations: Array<{
    id: string;
    label: string;
    address: string;
    network: string;
    perTxCapUsd: number;
    dailyCapUsd: number;
    policyPda?: string;
    status: string;
  }>;
  internalPolicyActive: boolean;
  earnMaxVoltrPolicyActive: boolean;
};

export type AgentGrantsSnapshot = {
  grants: ConnectedAgentGrant[];
  activity: AgentActivityEvent[];
  allPaused: boolean;
  spendingSummary?: AgentSpendingLimitsSummary;
};

export type CreateApiKeyResult =
  | {
      ok: true;
      keyId: string;
      grantId: string;
      keyPrefix: string;
      plainKey: string;
      expiresAt: string;
      scopes: string[];
    }
  | {
      ok: false;
      error: string;
    };

export type OAuthApproveResult =
  | {
      ok: true;
      grantId: string;
      redirectUrl: string;
      clientName: string;
    }
  | {
      ok: false;
      error: string;
    };

export type PairingLookupResult = {
  userCode: string;
  agentName: string;
  requestedScopes: string[];
  status: string;
  expiresAt: string;
};

function toAssistantId(raw: string): AssistantId {
  if (
    raw === "chatgpt" ||
    raw === "claude" ||
    raw === "grok" ||
    raw === "dot" ||
    raw === "other"
  ) {
    return raw;
  }
  return "other";
}

function toAuthKind(raw: string): ConnectedAgentGrant["authKind"] {
  if (raw === "api_key" || raw === "device_pair") return raw;
  return "oauth";
}

function mapScopes(scopes: string[]): ConnectedAgentGrant["scopes"] {
  const mapped: ConnectedAgentGrant["scopes"] = [];
  if (scopes.includes("read")) mapped.push("read");
  if (scopes.includes("internal:write")) mapped.push("internal");
  if (
    scopes.includes("withdraw:approve") ||
    scopes.includes("web3:swap") ||
    scopes.includes("web3:sign")
  ) {
    mapped.push("approve");
  }
  if (scopes.includes("withdraw:auto")) mapped.push("spending_cap");
  return mapped.length > 0 ? mapped : ["read"];
}

function formatRelativeTime(iso: string): string {
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return "Just now";
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 60) return "Just now";
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `${diffHr}h ago`;
  const diffDays = Math.floor(diffHr / 24);
  return `${diffDays}d ago`;
}

function mapGrant(raw: ApiGrant): ConnectedAgentGrant {
  const expMs = Date.parse(raw.expiresAt);
  const expiresInDays = Number.isNaN(expMs)
    ? 30
    : Math.max(0, Math.ceil((expMs - Date.now()) / (24 * 3600 * 1000)));
  let status: ConnectedAgentGrant["status"] = "active";
  if (raw.status === "paused") {
    status = "paused";
  } else if (expiresInDays <= 3) {
    status = "expiring";
  }

  return {
    id: raw.id,
    assistant: toAssistantId(raw.assistant),
    name: raw.name,
    authKind: toAuthKind(raw.authKind),
    status,
    scopes: mapScopes(raw.scopes ?? []),
    guardrails: {
      maxEntryFeeBps: raw.guardrails?.maxEntryFeeBps || 25,
      reversalCooldownSec: raw.guardrails?.reversalCooldownSec || 24 * 3600,
      dailyInternalCapUsd: raw.guardrails?.dailyInternalCapUsd || 10000,
    },
    dailySpentUsd: 0,
    dailyCapUsd: raw.guardrails?.openCapEnabled
      ? raw.guardrails.openDailyCapUsd ?? null
      : null,
    expiresInDays,
    lastActiveLabel: formatRelativeTime(raw.lastUsedAt || raw.createdAt),
  };
}

function mapAuditEvent(raw: ApiAuditEvent): AgentActivityEvent {
  const assistant = toAssistantId(raw.assistant);
  const agentName =
    assistant === "chatgpt"
      ? "ChatGPT"
      : assistant === "claude"
      ? "Claude"
      : assistant === "grok"
      ? "Grok"
      : assistant === "dot"
      ? "Dot"
      : "AI Agent";

  let title = raw.toolName ? `Tool: ${raw.toolName}` : raw.eventKind;
  let detail = raw.outcome === "ok" ? "Completed" : raw.outcome;
  let kind: AgentActivityEvent["kind"] = "internal";
  let status: AgentActivityEvent["status"] = "completed";

  if (raw.eventKind === "oauth_authorize") {
    title = "Connected via OAuth 2.1";
    detail = "Scoped session authorized";
  } else if (raw.eventKind === "api_key_create") {
    title = "Scoped Agent API key created";
    detail = "30d max · 14d idle · SHA-256 stored";
  } else if (raw.eventKind === "device_pair") {
    title = "Paired autonomous agent";
    detail = "Device pairing approved";
  } else if (raw.eventKind === "grant_pause") {
    title = "Agent paused";
    detail = "MCP & API access halted";
    status = "blocked";
    kind = "blocked";
  } else if (raw.eventKind === "grant_resume") {
    title = "Agent resumed";
    detail = "MCP & API access restored";
  } else if (raw.eventKind === "grant_revoke") {
    title = "Agent disconnected";
    detail = "Tokens & keys permanently revoked";
    status = "blocked";
    kind = "blocked";
  } else if (raw.eventKind === "mcp_call") {
    title = raw.toolName
      ? `Checked ${raw.toolName.replaceAll("_", " ")}`
      : "MCP request";
    detail = raw.outcome === "ok" ? "Read-only query" : `Blocked (${raw.outcome})`;
    if (raw.outcome !== "ok") {
      kind = "blocked";
      status = "blocked";
    }
  } else if (raw.outcome === "denied" || raw.outcome === "blocked") {
    kind = "blocked";
    status = "blocked";
  }

  return {
    id: raw.id,
    agentName,
    assistant,
    kind,
    title,
    detail,
    amountLabel: raw.outcome === "ok" ? "OK" : raw.outcome,
    status,
    timeLabel: formatRelativeTime(raw.createdAt),
  };
}

async function readErrorMessage(res: Response, fallback: string): Promise<string> {
  const payload = (await res.json().catch(() => null)) as {
    detail?: string;
    title?: string;
    error_description?: string;
  } | null;
  return payload?.detail || payload?.error_description || payload?.title || fallback;
}

export async function fetchAgentGrants(): Promise<AgentGrantsSnapshot | null> {
  try {
    const res = await fetch("/api/agent/grants", {
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    if (!res.ok) return null;
    const data = (await res.json()) as {
      grants?: ApiGrant[];
      activity?: ApiAuditEvent[];
      allPaused?: boolean;
      spendingSummary?: AgentSpendingLimitsSummary;
    };
    if (!Array.isArray(data.grants)) return null;
    const summary = data.spendingSummary;
    return {
      grants: data.grants
        .filter((g) => g.status !== "revoked")
        .map((g) => {
          const mapped = mapGrant(g);
          if (summary?.openCapEnabled && summary.openDailyCapUsd > 0) {
            mapped.dailyCapUsd = summary.openDailyCapUsd;
            mapped.dailySpentUsd = summary.openUsed24hUsd;
          }
          return mapped;
        }),
      activity: Array.isArray(data.activity)
        ? data.activity.map(mapAuditEvent)
        : [],
      allPaused: Boolean(data.allPaused),
      spendingSummary: summary,
    };
  } catch {
    return null;
  }
}

export async function createAgentApiKey(input: {
  name: string;
  assistant: AssistantId;
  scopes: string[];
}): Promise<CreateApiKeyResult> {
  try {
    const res = await fetch("/api/agent/keys", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify(input),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(res, "Failed to create API key"),
      };
    }
    const data = (await res.json()) as {
      keyId: string;
      grantId: string;
      keyPrefix: string;
      plainKey: string;
      expiresAt: string;
      scopes: string[];
    };
    return { ok: true, ...data };
  } catch {
    return { ok: false, error: "Network error while creating API key" };
  }
}

export async function setAgentGrantPaused(
  grantId: string,
  pause: boolean
): Promise<boolean> {
  try {
    const action = pause ? "pause" : "resume";
    const res = await fetch(
      `/api/agent/grants/${encodeURIComponent(grantId)}/${action}`,
      {
        method: "POST",
        credentials: "include",
        headers: { Accept: "application/json" },
      }
    );
    return res.ok;
  } catch {
    return false;
  }
}

export async function revokeAgentGrant(grantId: string): Promise<boolean> {
  try {
    const res = await fetch(`/api/agent/grants/${encodeURIComponent(grantId)}`, {
      method: "DELETE",
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    return res.ok;
  } catch {
    return false;
  }
}

export async function setAllAgentGrantsPaused(pause: boolean): Promise<boolean> {
  try {
    const action = pause ? "pause-all" : "resume-all";
    const res = await fetch(`/api/agent/grants/${action}`, {
      method: "POST",
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    return res.ok;
  } catch {
    return false;
  }
}

export async function approveOAuthConsent(input: {
  clientId: string;
  redirectUri: string;
  codeChallenge: string;
  codeChallengeMethod?: string;
  state?: string;
  resource?: string;
  scopes: string[];
  guardrails?: ApiGuardrails;
}): Promise<OAuthApproveResult> {
  try {
    const res = await fetch("/api/agent/oauth/approve", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify(input),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(res, "Could not authorize assistant"),
      };
    }
    const data = (await res.json()) as {
      grantId: string;
      redirectUrl: string;
      clientName: string;
    };
    return { ok: true, ...data };
  } catch {
    return { ok: false, error: "Network error while authorizing assistant" };
  }
}

export async function lookupAgentPairing(
  userCode: string
): Promise<PairingLookupResult | null> {
  try {
    const res = await fetch(
      `/api/agent/pair/${encodeURIComponent(userCode.trim())}`,
      {
        credentials: "include",
        headers: { Accept: "application/json" },
      }
    );
    if (!res.ok) return null;
    return (await res.json()) as PairingLookupResult;
  } catch {
    return null;
  }
}

export async function approveAgentPairing(input: {
  userCode: string;
  scopes: string[];
  guardrails?: ApiGuardrails;
}): Promise<{ ok: true } | { ok: false; error: string }> {
  try {
    const res = await fetch("/api/agent/pair/approve", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify(input),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(res, "Could not approve pairing code"),
      };
    }
    return { ok: true };
  } catch {
    return { ok: false, error: "Network error while approving pairing" };
  }
}

export async function denyAgentPairing(userCode: string): Promise<boolean> {
  try {
    const res = await fetch("/api/agent/pair/deny", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify({ userCode }),
    });
    return res.ok;
  } catch {
    return false;
  }
}

type ApiBalanceDelta = {
  direction: "out" | "in";
  mint: string;
  symbol: string;
  amountRaw: string;
  decimals: number;
  formattedAmount: string;
  verifiedMint: boolean;
};

type ApiProgramVerdict = {
  programId: string;
  name: string;
  verified: boolean;
};

type ApiApprovalIntent = {
  id: string;
  assistant: string;
  agentName: string;
  kind: string;
  status: string;
  actionTitle: string;
  aiSummaryNote: string;
  metadata?: {
    recipientLabel?: string;
    recipientAddress?: string;
    targetChain?: string;
    isNewAddress?: boolean;
    feeLabel?: string;
    arrivalLabel?: string;
    vaultSource?: string;
  };
  wrappedTxBase64: string;
  simDiff?: ApiBalanceDelta[];
  latestSimDiff?: ApiBalanceDelta[];
  simulationDrifted: boolean;
  verifiedPrograms?: ApiProgramVerdict[];
  allProgramsVerified: boolean;
  deliveryChannels?: string[];
  txSignature?: string | null;
  expiresAt: string;
};

export type LiveApprovalIntent = {
  id: string;
  status: string;
  expiresAt: string;
  wrappedTxBase64: string;
  simulationDrifted: boolean;
  driftedSummary?: string;
  txSignature?: string | null;
  scenario: ApprovalScenario;
};

function shortProgramId(id: string): string {
  if (id.length <= 12) return id;
  return `${id.slice(0, 6)}…${id.slice(-4)}`;
}

function toScenarioKind(raw: string): ApprovalScenarioKind {
  if (raw === "bridge" || raw === "swap" || raw === "custom_tx") return raw;
  return "withdraw";
}

function mapApiIntent(raw: ApiApprovalIntent): LiveApprovalIntent {
  const deltas =
    raw.latestSimDiff && raw.latestSimDiff.length > 0
      ? raw.latestSimDiff
      : raw.simDiff ?? [];
  const primaryProgram = raw.verifiedPrograms?.[0] ?? {
    programId: "11111111111111111111111111111111",
    name: raw.allProgramsVerified ? "Verified Program" : "Unverified Program",
    verified: raw.allProgramsVerified,
  };
  const driftedSummary = raw.simulationDrifted
    ? deltas.map((d) => `${d.formattedAmount} ${d.symbol}`).join(" · ")
    : undefined;

  const scenario: ApprovalScenario = {
    id: raw.id,
    kind: toScenarioKind(raw.kind),
    label: raw.actionTitle,
    agentName: raw.agentName || "AI Assistant",
    assistant: toAssistantId(raw.assistant),
    actionTitle: raw.actionTitle,
    vaultSource: raw.metadata?.vaultSource || "Cash (Vault 0)",
    recipientLabel: raw.metadata?.recipientLabel,
    recipientAddress: raw.metadata?.recipientAddress,
    targetChain: raw.metadata?.targetChain,
    isNewAddress: raw.metadata?.isNewAddress,
    feeLabel: raw.metadata?.feeLabel || "Sponsored by Loyal",
    arrivalLabel: raw.metadata?.arrivalLabel,
    balanceDeltas: deltas.map((d) => ({
      direction: d.direction,
      amount: d.formattedAmount,
      symbol: d.symbol,
      usdValue: "",
      verified: d.verifiedMint,
      mintShort: d.mint === "SOL" ? undefined : shortProgramId(d.mint),
    })),
    programName: primaryProgram.name,
    programIdShort: shortProgramId(primaryProgram.programId),
    programVerified: raw.allProgramsVerified,
    aiSummaryNote: raw.aiSummaryNote || raw.actionTitle,
    driftedDeltaLabel: driftedSummary,
  };

  return {
    id: raw.id,
    status: raw.status,
    expiresAt: raw.expiresAt,
    wrappedTxBase64: raw.wrappedTxBase64,
    simulationDrifted: raw.simulationDrifted,
    driftedSummary,
    txSignature: raw.txSignature,
    scenario,
  };
}

export async function fetchPendingAgentIntents(): Promise<
  LiveApprovalIntent[] | null
> {
  try {
    const res = await fetch(
      "/api/agent/intents?status=awaiting_user_approval",
      {
        credentials: "include",
        headers: { Accept: "application/json" },
      }
    );
    if (!res.ok) return null;
    const data = (await res.json()) as { intents?: ApiApprovalIntent[] };
    if (!Array.isArray(data.intents)) return null;
    return data.intents.map(mapApiIntent);
  } catch {
    return null;
  }
}

export async function inspectAgentIntent(
  intentId: string
): Promise<LiveApprovalIntent | null> {
  try {
    const res = await fetch(
      `/api/agent/intents/${encodeURIComponent(intentId)}`,
      {
        credentials: "include",
        headers: { Accept: "application/json" },
      }
    );
    if (!res.ok) return null;
    const data = (await res.json()) as { intent?: ApiApprovalIntent };
    if (!data.intent) return null;
    return mapApiIntent(data.intent);
  } catch {
    return null;
  }
}

export async function rejectAgentIntent(intentId: string): Promise<boolean> {
  try {
    const res = await fetch(
      `/api/agent/intents/${encodeURIComponent(intentId)}/reject`,
      {
        method: "POST",
        credentials: "include",
        headers: { Accept: "application/json" },
      }
    );
    return res.ok;
  } catch {
    return false;
  }
}

export async function submitSignedAgentIntent(
  intentId: string,
  txSignature: string
): Promise<boolean> {
  try {
    const res = await fetch(
      `/api/agent/intents/${encodeURIComponent(intentId)}/submit`,
      {
        method: "POST",
        credentials: "include",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
        },
        body: JSON.stringify({ txSignature }),
      }
    );
    return res.ok;
  } catch {
    return false;
  }
}

export type AgentSquadsPolicy = {
  id: string;
  policyKind:
    | "internal_transfer"
    | "earn_max_voltr"
    | "open_spending_cap"
    | "trusted_destinations";
  policyPda: string;
  cosignerPubkey: string;
  kmsKeyAlias: string;
  status: "pending_signature" | "active" | "revoked";
  expiresAt?: string | null;
};

export type PreparedPolicyTx = {
  unsignedTxBase64: string;
  policies: AgentSquadsPolicy[];
  revokedPolicyPdas?: string[];
  cosignerPubkey: string;
};

export async function fetchAgentPolicies(): Promise<AgentSquadsPolicy[] | null> {
  try {
    const res = await fetch("/api/agent/policies", {
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    if (!res.ok) return null;
    const data = (await res.json()) as { policies?: AgentSquadsPolicy[] };
    return Array.isArray(data.policies) ? data.policies : [];
  } catch {
    return null;
  }
}

export async function prepareInternalMovesPolicySetup(): Promise<
  { ok: true; data: PreparedPolicyTx } | { ok: false; error: string }
> {
  try {
    const res = await fetch("/api/agent/policies/internal/prepare", {
      method: "POST",
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(
          res,
          "Could not prepare Smart Account policy transaction"
        ),
      };
    }
    const data = (await res.json()) as PreparedPolicyTx;
    return { ok: true, data };
  } catch {
    return { ok: false, error: "Network error while preparing policy setup" };
  }
}

export async function confirmAgentPoliciesActivated(
  policyPdas: string[],
  txSignature: string
): Promise<{ ok: true } | { ok: false; error: string }> {
  try {
    const res = await fetch("/api/agent/policies/confirm", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify({ policyPdas, txSignature }),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(
          res,
          "Transaction sent, but Loyal could not confirm policy activation"
        ),
      };
    }
    return { ok: true };
  } catch {
    return {
      ok: false,
      error: "Network error while confirming Smart Account policy activation",
    };
  }
}

export async function prepareAgentPoliciesRevoke(
  policyPdas?: string[]
): Promise<{ ok: true; unsignedTxBase64: string } | { ok: false; error: string }> {
  try {
    const res = await fetch("/api/agent/policies/revoke/prepare", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify({ policyPdas }),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(res, "Could not prepare policy revoke"),
      };
    }
    const data = (await res.json()) as { unsignedTxBase64: string };
    return { ok: true, unsignedTxBase64: data.unsignedTxBase64 };
  } catch {
    return { ok: false, error: "Network error while preparing policy revoke" };
  }
}

export async function confirmAgentPoliciesRevoked(
  policyPdas: string[],
  txSignature: string
): Promise<{ ok: true } | { ok: false; error: string }> {
  try {
    const res = await fetch("/api/agent/policies/revoke/confirm", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify({ policyPdas, txSignature }),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(
          res,
          "Transaction sent, but Loyal could not confirm policy removal"
        ),
      };
    }
    return { ok: true };
  } catch {
    return {
      ok: false,
      error: "Network error while confirming Smart Account policy removal",
    };
  }
}

export async function updateAgentGrantGuardrails(
  grantId: string,
  guardrails: ApiGuardrails
): Promise<{ ok: true } | { ok: false; error: string }> {
  try {
    const res = await fetch(
      `/api/agent/grants/${encodeURIComponent(grantId)}/guardrails`,
      {
        method: "PATCH",
        credentials: "include",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
        },
        body: JSON.stringify(guardrails),
      }
    );
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(res, "Could not save Earn MAX guardrails"),
      };
    }
    return { ok: true };
  } catch {
    return {
      ok: false,
      error: "Network error while saving Earn MAX guardrails",
    };
  }
}

export async function fetchAgentSpendingLimits(): Promise<AgentSpendingLimitsSummary | null> {
  try {
    const res = await fetch("/api/agent/spending-limits", {
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    if (!res.ok) return null;
    return (await res.json()) as AgentSpendingLimitsSummary;
  } catch {
    return null;
  }
}

export async function prepareOpenCapPolicySetup(input: {
  enabled: boolean;
  perTxCapUsd: number;
  dailyCapUsd: number;
}): Promise<{ ok: true; data: PreparedPolicyTx } | { ok: false; error: string }> {
  try {
    const res = await fetch("/api/agent/policies/open-cap/prepare", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify(input),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(
          res,
          "Could not prepare daily spending cap policy"
        ),
      };
    }
    const data = (await res.json()) as PreparedPolicyTx;
    return { ok: true, data };
  } catch {
    return { ok: false, error: "Network error while preparing spending cap" };
  }
}

export async function createAgentTrustedDestination(input: {
  label: string;
  address: string;
  network?: string;
  perTxCapUsd: number;
  dailyCapUsd: number;
}): Promise<
  | {
      ok: true;
      destination: AgentSpendingLimitsSummary["trustedDestinations"][number];
      policyTx: PreparedPolicyTx;
    }
  | { ok: false; error: string }
> {
  try {
    const res = await fetch("/api/agent/trusted-destinations", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify(input),
    });
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(res, "Could not add trusted destination"),
      };
    }
    const data = (await res.json()) as {
      destination: AgentSpendingLimitsSummary["trustedDestinations"][number];
      policyTx: PreparedPolicyTx;
    };
    return { ok: true, ...data };
  } catch {
    return {
      ok: false,
      error: "Network error while saving trusted destination",
    };
  }
}

export async function deleteAgentTrustedDestination(
  destinationId: string
): Promise<
  { ok: true; policyTx: PreparedPolicyTx } | { ok: false; error: string }
> {
  try {
    const res = await fetch(
      `/api/agent/trusted-destinations/${encodeURIComponent(destinationId)}`,
      {
        method: "DELETE",
        credentials: "include",
        headers: { Accept: "application/json" },
      }
    );
    if (!res.ok) {
      return {
        ok: false,
        error: await readErrorMessage(
          res,
          "Could not remove trusted destination"
        ),
      };
    }
    const data = (await res.json()) as { policyTx: PreparedPolicyTx };
    return { ok: true, policyTx: data.policyTx };
  } catch {
    return {
      ok: false,
      error: "Network error while removing trusted destination",
    };
  }
}
