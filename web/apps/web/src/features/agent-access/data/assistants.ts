import type { AssistantId } from "../types";

export const LOYAL_MCP_URL = "https://mcp.askloyal.com/mcp";
export const LOYAL_CONNECT_SPEC_URL = "https://mcp.askloyal.com/connect.md";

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
      `3. Tell me to set the server URL to ${LOYAL_MCP_URL}, generate a scoped key at https://app.askloyal.com/app/agents, and paste the key directly into Dot's encrypted connection settings.`,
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
