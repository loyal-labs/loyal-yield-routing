export type AssistantId = "chatgpt" | "claude" | "grok" | "dot" | "other";

export type AgentBetaGateMode = "invite_only" | "open";

export type AgentBetaStatus = {
  admitted: boolean;
  gateMode: AgentBetaGateMode;
  waitlisted: boolean;
  hasEmail: boolean;
  preferredAssistant?: AssistantId | null;
};

export type BetaWaitlistJoinResult =
  | { ok: true; hasEmail: boolean }
  | { ok: false; error: string };

export type BetaRedeemResult =
  | "admitted"
  | "invalid"
  | "used"
  | "expired"
  | "disabled"
  | "revoked"
  | "rate_limited"
  | "error";

export type AgentWorkspaceTab =
  | "connect"
  | "hub"
  | "limits"
  | "consent"
  | "approve";

export type ApprovalScenarioKind = "bridge" | "swap" | "custom_tx" | "withdraw";

export type AgentGuardrailsConfig = {
  maxEntryFeeBps: number;
  reversalCooldownSec: number;
  dailyInternalCapUsd: number;
};

export type ConnectedAgentGrant = {
  id: string;
  assistant: AssistantId;
  name: string;
  authKind: "oauth" | "api_key" | "device_pair";
  status: "active" | "paused" | "expiring";
  scopes: Array<"read" | "internal" | "approve" | "spending_cap">;
  guardrails?: AgentGuardrailsConfig;
  dailySpentUsd: number;
  dailyCapUsd: number | null;
  expiresInDays: number;
  lastActiveLabel: string;
};

export type AgentActivityEvent = {
  id: string;
  agentName: string;
  assistant: AssistantId;
  kind: "internal" | "bridge" | "swap" | "withdraw" | "blocked";
  title: string;
  detail: string;
  amountLabel: string;
  status: "completed" | "bridging" | "queued" | "awaiting_approval" | "blocked";
  timeLabel: string;
};

export type TrustedDestination = {
  id: string;
  label: string;
  address: string;
  network: "Solana";
  perTxCapUsd: number;
  dailyCapUsd: number;
};

export type ApprovalScenario = {
  id: string;
  kind: ApprovalScenarioKind;
  label: string;
  agentName: string;
  assistant: AssistantId;
  actionTitle: string;
  vaultSource: string;
  recipientLabel?: string;
  recipientAddress?: string;
  targetChain?: string;
  isNewAddress?: boolean;
  feeLabel: string;
  arrivalLabel?: string;
  balanceDeltas: Array<{
    direction: "out" | "in";
    amount: string;
    symbol: string;
    usdValue: string;
    verified?: boolean;
    mintShort?: string;
  }>;
  programName: string;
  programIdShort: string;
  programVerified: boolean;
  aiSummaryNote: string;
  driftedDeltaLabel?: string;
};
