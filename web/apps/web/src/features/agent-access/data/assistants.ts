import type {
  AgentActivityEvent,
  ApprovalScenario,
  AssistantId,
  ConnectedAgentGrant,
  TrustedDestination,
} from "../types";

export const LOYAL_MCP_URL = "https://mcp.askloyal.com/mcp";
export const LOYAL_CONNECT_SPEC_URL = "https://mcp.askloyal.com/connect.md";
export const PREVIEW_INVITE_CODE = "LOYAL1";

export type AssistantPreset = {
  id: AssistantId;
  name: string;
  shortLabel: string;
  badge: string;
  authMode: "OAuth 2.1" | "Agent Key" | "Device Pairing";
  tagline: string;
  setupPrompt: string;
  deepLinkUrl?: (prompt: string) => string;
  deepLinkLabel?: string;
  stepsSummary: string[];
};

export const ASSISTANT_PRESETS: readonly AssistantPreset[] = [
  {
    id: "chatgpt",
    name: "ChatGPT",
    shortLabel: "ChatGPT",
    badge: "OAuth · Zero keys",
    authMode: "OAuth 2.1",
    tagline: "Connect via ChatGPT Connectors — no API keys to copy.",
    setupPrompt: [
      "Help me connect my Loyal account so you can monitor my balances and help with yield, bridges, and swaps.",
      "1. First ask whether I want read-only access or also moving funds inside Loyal (Cash, Earn, Earn Max).",
      `2. Walk me step by step through adding the Loyal connector at ${LOYAL_MCP_URL} in your Connectors settings and signing in with Loyal.`,
      "3. Never ask me to paste passwords, recovery phrases, or API keys into this chat.",
      "4. Once connected, call get_account_overview and summarize my balances and current APYs to confirm it works.",
    ].join("\n"),
    deepLinkUrl: (prompt) =>
      `https://chatgpt.com/?q=${encodeURIComponent(prompt)}`,
    deepLinkLabel: "Open in ChatGPT",
    stepsSummary: [
      "Paste or launch the prompt in ChatGPT",
      "ChatGPT guides you to add mcp.askloyal.com/mcp",
      "Approve permissions in Loyal — zero keys copied",
    ],
  },
  {
    id: "claude",
    name: "Claude",
    shortLabel: "Claude",
    badge: "OAuth · Zero keys",
    authMode: "OAuth 2.1",
    tagline: "Works across Claude Web, Desktop, and Claude Code.",
    setupPrompt: [
      "Help me connect my Loyal account so you can monitor my balances, yield, bridges, and swaps.",
      "1. Ask whether I want read-only monitoring or also internal moves between Cash, Earn, and Earn Max.",
      `2. Guide me through Customize -> Connectors -> Add custom connector with ${LOYAL_MCP_URL} and completing Loyal sign-in.`,
      "3. Never ask me to paste passwords, seed phrases, or API keys into chat.",
      "4. Once connected, call get_account_overview and show my Cash, Earn, and Earn Max balances.",
    ].join("\n"),
    deepLinkUrl: (prompt) =>
      `https://claude.ai/new?q=${encodeURIComponent(prompt)}`,
    deepLinkLabel: "Open in Claude",
    stepsSummary: [
      "Launch or paste the prompt into Claude",
      "Claude walks you through Customize → Connectors",
      "Sign in with Loyal and see live balances in chat",
    ],
  },
  {
    id: "grok",
    name: "Grok",
    shortLabel: "Grok",
    badge: "OAuth · Zero keys",
    authMode: "OAuth 2.1",
    tagline: "Connect through grok.com/connectors with OAuth sign-in.",
    setupPrompt: [
      "Help me connect my Loyal account so you can track my balances and help with yield, bridges, and swaps.",
      "1. Ask whether I want read-only access or also moving funds inside Loyal.",
      `2. Walk me through opening grok.com/connectors, adding a Custom Connector at ${LOYAL_MCP_URL}, and signing in with Loyal.`,
      "3. Never ask me to paste passwords, recovery phrases, or API keys in chat.",
      "4. After connecting, call get_account_overview and confirm my live balances.",
    ].join("\n"),
    stepsSummary: [
      "Copy and paste the prompt into Grok",
      "Grok guides you through grok.com/connectors",
      "Sign in with Loyal — verify live balances immediately",
    ],
  },
  {
    id: "dot",
    name: "Dot",
    shortLabel: "Dot",
    badge: "Encrypted Settings Key",
    authMode: "Agent Key",
    tagline: "Uses a scoped key pasted into Dot's encrypted Connections panel.",
    setupPrompt: [
      "Help me connect my Loyal account through Dot's MCP connector.",
      "1. IMPORTANT: Remind me NEVER to paste my Loyal API key into this chat message.",
      "2. Guide me to open Dot Settings -> Connections -> Context Connectors -> MCP Server.",
      `3. Tell me to set the server URL to ${LOYAL_MCP_URL}, generate a scoped key at https://app.askloyal.com/app/agents?modal=dot-key, and paste the key directly into Dot's encrypted connection settings.`,
      "4. Wait until I reply 'done', then call get_account_overview to confirm the connection works.",
    ].join("\n"),
    stepsSummary: [
      "Copy the prompt into Dot",
      "Generate a scoped key in Loyal and paste into Dot Settings (never chat)",
      "Reply 'done' — Dot verifies live balances",
    ],
  },
  {
    id: "other",
    name: "Other / Autonomous AI",
    shortLabel: "Other AI",
    badge: "Device Pairing · connect.md",
    authMode: "Device Pairing",
    tagline: "For OpenClaw, Claude Code, Cursor, or custom autonomous agents.",
    setupPrompt: [
      `Connect to my Loyal account by reading ${LOYAL_CONNECT_SPEC_URL}.`,
      "1. Follow the Device Pairing flow (POST /api/v1/agent/pair/start) and give me the clickable Loyal approval link and 8-character pairing code.",
      "2. Never ask me to paste API keys, passwords, or private keys into chat.",
      "3. Wait for my approval in Loyal, poll for the scoped token, then call get_account_overview to confirm.",
    ].join("\n"),
    stepsSummary: [
      "Agent fetches mcp.askloyal.com/connect.md",
      "Agent opens a short-lived Device Pairing link for you",
      "Approve once in Loyal — token delivered directly over HTTPS",
    ],
  },
];

export const INITIAL_CONNECTED_GRANTS: ConnectedAgentGrant[] = [
  {
    id: "grant-chatgpt",
    assistant: "chatgpt",
    name: "ChatGPT",
    authKind: "oauth",
    status: "active",
    scopes: ["read", "internal", "approve"],
    dailySpentUsd: 0,
    dailyCapUsd: 100,
    expiresInDays: 24,
    lastActiveLabel: "2m ago",
  },
  {
    id: "grant-claude",
    assistant: "claude",
    name: "Claude",
    authKind: "oauth",
    status: "active",
    scopes: ["read", "approve", "spending_cap"],
    dailySpentUsd: 40,
    dailyCapUsd: 100,
    expiresInDays: 19,
    lastActiveLabel: "18m ago",
  },
  {
    id: "grant-dot",
    assistant: "dot",
    name: "Dot",
    authKind: "api_key",
    status: "expiring",
    scopes: ["read"],
    dailySpentUsd: 0,
    dailyCapUsd: null,
    expiresInDays: 4,
    lastActiveLabel: "3d ago",
  },
];

export const INITIAL_AGENT_ACTIVITY: AgentActivityEvent[] = [
  {
    id: "act-1",
    agentName: "ChatGPT",
    assistant: "chatgpt",
    kind: "internal",
    title: "Cash → Earn Max",
    detail: "Break-even ~5d · Entry fee 0.15% ($3.00) · Vault 0 → Vault 2",
    amountLabel: "$2,000.00",
    status: "completed",
    timeLabel: "14m ago",
  },
  {
    id: "act-2",
    agentName: "Claude",
    assistant: "claude",
    kind: "bridge",
    title: "Bridge to Tron (TX9k…7vQm)",
    detail: "Within $100 daily spending cap · Fee $0.85",
    amountLabel: "-$40.00",
    status: "bridging",
    timeLabel: "22m ago",
  },
  {
    id: "act-3",
    agentName: "ChatGPT",
    assistant: "chatgpt",
    kind: "blocked",
    title: "Blocked: Earn Max reversal cooldown",
    detail: "Prevented withdrawing within 24h cooldown to protect entry fees",
    amountLabel: "$2,000.00",
    status: "blocked",
    timeLabel: "1h ago",
  },
  {
    id: "act-4",
    agentName: "Other AI",
    assistant: "other",
    kind: "blocked",
    title: "Blocked: Unsafe transaction rejected",
    detail: "Instruction filter blocked an SPL SetAuthority call on Vault 0",
    amountLabel: "No funds moved",
    status: "blocked",
    timeLabel: "Yesterday",
  },
];

export const INITIAL_TRUSTED_DESTINATIONS: TrustedDestination[] = [
  {
    id: "dest-coinbase",
    label: "My Coinbase USDC",
    address: "9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin",
    network: "Solana",
    perTxCapUsd: 1000,
    dailyCapUsd: 2500,
  },
  {
    id: "dest-ledger",
    label: "Hardware Ledger",
    address: "4Nd1mBQtrMJVYVfKf2PJy9NZUZdTAsp7D4xWLs4gDB4T",
    network: "Solana",
    perTxCapUsd: 2000,
    dailyCapUsd: 5000,
  },
];

export const APPROVAL_SCENARIOS: readonly ApprovalScenario[] = [
  {
    id: "approve-tron-bridge",
    kind: "bridge",
    label: "Bridge",
    agentName: "Claude",
    assistant: "claude",
    actionTitle: "Bridge USDC to Tron",
    vaultSource: "Vault 0 · Cash",
    recipientLabel: "New Tron address",
    recipientAddress: "TX9kP8m3vR2nL7wQ4yB6cH1dF5eJ8aM7vQm",
    targetChain: "Tron (TRC-20)",
    isNewAddress: true,
    feeLabel: "$1.45 bridge & relay fee",
    arrivalLabel: "~2 min on Tron",
    balanceDeltas: [
      {
        direction: "out",
        amount: "-300.00",
        symbol: "USDC",
        usdValue: "$300.00",
        verified: true,
      },
    ],
    programName: "Loyal Outbound Bridge",
    programIdShort: "ReLaY…9fKp",
    programVerified: true,
    aiSummaryNote:
      "User asked to bridge $300 USDC to their friend's Tron address TX9k…7vQm.",
  },
  {
    id: "approve-jupiter-nvda",
    kind: "swap",
    label: "NVDAx",
    agentName: "ChatGPT",
    assistant: "chatgpt",
    actionTitle: "Swap USDC to NVDAx",
    vaultSource: "Vault 0 · Cash",
    feeLabel: "0.04% price impact · Network fee sponsored",
    balanceDeltas: [
      {
        direction: "out",
        amount: "-100.00",
        symbol: "USDC",
        usdValue: "$100.00",
        verified: true,
      },
      {
        direction: "in",
        amount: "+0.724",
        symbol: "NVDAx",
        usdValue: "~$99.96",
        verified: true,
        mintShort: "Xsc9…NVDA",
      },
    ],
    programName: "Jupiter v6",
    programIdShort: "JUP6L…TaV4",
    programVerified: true,
    aiSummaryNote: "Buy $100 of NVIDIA tokenized stock (verified NVDAx mint).",
    canSimulateDrift: true,
    driftedDeltaLabel: "+0.718 NVDAx (~$99.14 — price moved -0.8% since preview)",
  },
  {
    id: "approve-custom-web3",
    kind: "custom_tx",
    label: "Custom",
    agentName: "Other AI",
    assistant: "other",
    actionTitle: "Custom Solana transaction",
    vaultSource: "Vault 0 · Cash",
    feeLabel: "0.00001 SOL priority fee",
    balanceDeltas: [
      {
        direction: "out",
        amount: "-250.00",
        symbol: "USDC",
        usdValue: "$250.00",
        verified: true,
      },
      {
        direction: "in",
        amount: "+250.00",
        symbol: "DRIFT-LP",
        usdValue: "Unpriced token",
        verified: false,
        mintShort: "DrFt…8kZa",
      },
    ],
    programName: "Unverified Solana Program",
    programIdShort: "9xKmP…4zRq",
    programVerified: false,
    aiSummaryNote:
      "Deposit $250 USDC into external yield pool via custom instruction bundle.",
    canSimulateDrift: true,
    driftedDeltaLabel: "+241.50 DRIFT-LP (simulation changed since agent submitted)",
  },
  {
    id: "approve-solana-withdraw",
    kind: "withdraw",
    label: "Send",
    agentName: "Grok",
    assistant: "grok",
    actionTitle: "Send USDC on Solana",
    vaultSource: "Vault 0 · Cash",
    recipientLabel: "New Solana address",
    recipientAddress: "7xK9mN2pQr4sT6uV8wX1yZ3aB5cD7eF9gH4mPq",
    targetChain: "Solana",
    isNewAddress: true,
    feeLabel: "Network fee sponsored by Loyal",
    balanceDeltas: [
      {
        direction: "out",
        amount: "-400.00",
        symbol: "USDC",
        usdValue: "$400.00",
        verified: true,
      },
    ],
    programName: "SPL Token Program",
    programIdShort: "Token…QfeZ",
    programVerified: true,
    aiSummaryNote: "Pay contractor $400 USDC (exceeds $100 daily cap).",
  },
];
