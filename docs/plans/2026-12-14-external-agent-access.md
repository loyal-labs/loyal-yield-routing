# External AI Agent Access for Loyal

**Status:** Draft RFC v3 — updated after team review (Product, Design, Engineering)  
**Date:** 2026-12-16

## Summary

Loyal users should be able to connect their personal AI assistants—starting with **ChatGPT, Claude, Grok, and Dot**—to their Loyal account so those assistants can monitor balances and yield, move funds inside Loyal (Cash, Earn, Earn Max), bridge cross-chain (Tron, EVM), swap into verified tokens or xStocks (via Jupiter), and submit custom Web3 transactions safely.

Because every Loyal user already has a non-custodial Squads Smart Account with separate vaults for Cash, Earn, and Earn Max, we can enforce hard spending and routing boundaries directly on Solana.

**How to read this doc:**
- **Part 1 (Product & UX Guide)** explains the feature from the user's point of view—mental model, everyday flows, and the exact screens and states needed for design.
- **Part 2 (Technical Architecture)** details the protocol/auth layer, Squads on-chain policies, AWS KMS co-signer, transaction simulation and filtering, the consolidated 8-tool MCP surface, data model, and rollout milestones.

---

# Part 1: Product & UX Guide (For Design & Product)

## 1. The User Mental Model: Three Levels of Trust

Connecting an AI assistant should feel like giving a personal assistant scoped permissions—starting completely read-only and unlocking actions only when the user opts in.

| Level | What the AI can do | How money is protected | Setup friction |
| :--- | :--- | :--- | :--- |
| **1. Watch & Advise** *(Default)* | Check Cash, Earn, and Earn Max balances, live APYs, earnings history, recent activity, and queued withdrawal or bridge status. | Cannot move or spend any money. | **1 click** (no wallet signature needed). |
| **2. Move Inside Loyal** *(Opt-in)* | Move USDC between the user's own Loyal accounts: **Cash ↔ Earn ↔ Earn Max**, and claim completed Earn Max withdrawals. | Smart account rules make it impossible for money to leave the user's own Loyal account. Loyal also caps Earn Max entry fees and prevents rapid back-and-forth loops. | **1 signature** during setup to activate the smart account rule (Loyal sponsors gas). |
| **3. Spend, Bridge, Swap & Web3 Actions** *(Three safety lanes)* | **Lane A — Approve in Loyal (default):** AI builds a cross-chain bridge, Jupiter token/xStock swap, withdrawal, or custom Solana transaction and sends an approval request. User reviews Loyal's simulated balance preview and signs.<br>**Lane B — Daily Spending Cap (optional):** AI can send or bridge to *any* address up to a small user-set per-transfer and daily limit (e.g. $50–$100/day).<br>**Lane C — Trusted Addresses (optional):** Higher autonomous limits locked to pre-saved addresses ("My Coinbase", "My Ledger"). | Anything outside caps—plus all swaps and custom Web3 transactions—requires the user's own signature inside Loyal after Loyal simulates the exact token changes. Daily Spending Cap and Trusted Addresses are both enforced on-chain by Squads. | **Lane A:** works automatically.<br>**Lanes B & C:** user sets caps or saved addresses in Settings and signs once. |

**Core rule across all levels:** An AI assistant can **never** raise its own spending caps, add a new trusted address, modify smart account rules, or extend its own expiration. Only the user inside Loyal can change rules.

---

## 2. Everyday User Flows

### Flow A: Prompt-Guided Setup (Starting Inside Loyal — Primary Entry Point)
Casual users should never have to hunt through buried connector menus or understand MCP URLs on their own. Setup starts inside Loyal and hands the walkthrough to the user's assistant:

1. User opens **Loyal → Connect Your AI** (first screen of Connected Agents).
2. User picks their assistant pill: **`ChatGPT`** · **`Claude`** · **`Grok`** · **`Dot`** · **`Other AI`**.
3. Loyal displays a tailored **Setup Prompt** card with a primary **Copy Setup Prompt** button (plus a direct **Open in ChatGPT / Claude / Grok** button that pre-fills the chat box where supported). A collapsed **Manual setup** disclosure underneath exposes raw MCP URL and key controls for power users.
4. User pastes the prompt into their assistant (or clicks **Open**). The assistant becomes the onboarding concierge:
   - **Example prompt (ChatGPT / Claude / Grok):**
     > *"Help me connect my Loyal account so you can monitor my balances and help with yield, bridges, and swaps. Ask me whether I want read-only access or also moving funds inside Loyal. Then walk me step by step through adding the Loyal connector at `https://mcp.askloyal.com/mcp` in your settings and signing in with Loyal. Never ask me to paste passwords, recovery phrases, or API keys into this chat. Once connected, call `get_account_overview` and summarize my balances to confirm it works."*
5. **For ChatGPT, Claude, and Grok (OAuth — zero keys):**
   - The assistant asks what level of access the user wants, then guides them through adding `https://mcp.askloyal.com/mcp` and clicking **Connect**.
   - Loyal opens the **Consent screen** (`app.askloyal.com`), showing the requesting assistant's name/icon and permission toggles (`View balances, yield & history` on by default; `Move funds inside Loyal` off by default with editable guardrail defaults).
   - **Read-only:** 1 click (**Allow**) → returns immediately to chat.
   - **Move Inside Loyal enabled:** User clicks **Allow & Activate Rules** → confirms one gas-sponsored smart-account signature → returns to chat.
   - Back in chat, the assistant calls `get_account_overview` so the user sees live numbers confirming the connection works.

### Flow B: Prompt-Guided Setup for Dot & Autonomous Agents (Zero Keys in Chat)
Some assistants do not yet support interactive OAuth connectors. The exact same **Connect Your AI → Copy Setup Prompt** entry point handles both safely without putting secrets in chat history:

- **Dot (encrypted connection settings handoff):**
  1. User picks **`Dot`** in Loyal and copies the Dot Setup Prompt into Dot.
  2. Dot explicitly tells the user **never to paste keys into the chat box**, links them to Loyal's key generator (`app.askloyal.com/app/agents/new-key?agent=dot`), and walks them through pasting the one-time key (`loyal_ak_...`) directly into Dot's encrypted **Settings → Connections → MCP Server** screen.
  3. User replies *"done"* in Dot → Dot calls `get_account_overview` to verify the connection.
- **Other / Self-Configuring Agents (Claude Code, OpenClaw, Cursor, custom bots — Device Pairing):**
  1. User picks **`Other AI`** and copies the prompt pointing the agent to `https://mcp.askloyal.com/connect.md`.
  2. The agent fetches the machine-readable setup spec, starts a short-lived pairing session, and gives the user a clickable approval link (`app.askloyal.com/app/agents/pair/ABCD-1234`).
  3. User opens the link in Loyal, reviews permissions (and signs once if autonomous rules are enabled), and the agent receives its scoped token directly over HTTPS—no manual key copy-paste needed.

### Flow C: Moving Idle Cash to Earn Max
1. User asks ChatGPT: *"I have $2,000 sitting in Cash—should I move it to Earn Max?"*
2. ChatGPT checks balances and live rates, then previews the move in plain numbers:
   > *"$2,000 USDC is earning 0% in Cash. Earn Max is at 11.4% APY. The entry fee is $3.00 (0.15%), which breaks even in about 5 days. Note: withdrawing from Earn Max later goes through a short queue before you claim it. Want me to move it?"*
3. User confirms in chat. ChatGPT executes the move.
4. User receives an immediate **Loyal notification** (mobile push, or email for web-only users):
   > *"ChatGPT moved $2,000 USDC from Cash → Earn Max. Tap to view activity or pause ChatGPT."*

### Flow D: Cross-Chain Bridge (e.g. Bridging to a Friend's Tron Address)
1. User tells Claude: *"My friend's address on Tron is `TX9k...7vQm`, bridge $300 USDC there."*
2. Claude quotes the outbound Tron bridge via Loyal's bridge engine and replies with the route, target chain (`Tron`), bridge fee, and estimated arrival time.
3. **If $300 exceeds the user's Daily Spending Cap** (or no cap is enabled):
   - Claude creates an approval request and displays a clickable **Review & Approve in Loyal** link. Loyal also sends a **mobile push notification** (or an **email** for web-only users).
   - User opens the **Transaction Approval Screen** (Loyal Mobile or Loyal Web via Privy), which shows:
     - Requesting assistant badge: `Requested by Claude`
     - Action summary: **Bridge to Tron** · Destination `TX9k...7vQm` (tagged as **New address**)
     - Exact outflow (`-$300.00 USDC`), bridge fee, and expected recipient amount on Tron
     - Countdown timer (10 minutes) + **Reject** / **Approve & Sign**
   - User signs with passkey/biometric/wallet → Loyal broadcasts and tracks bridge delivery → Claude sees status update via `get_request_status`.
4. **If within the user's Daily Spending Cap** (say a $40 bridge with a $100/day cap): Claude executes directly within the on-chain Squads cap and Loyal sends an immediate write notification.

### Flow E: Buying Assets via Jupiter (e.g. NVDA Stock / SOL) & Custom Web3 Actions
1. User tells ChatGPT or Grok: *"Buy $100 of NVIDIA stock."*
2. The assistant calls Loyal's swap tool (`swap_tokens`). Loyal resolves the verified `NVDAx` token mint (rejecting fake `NVDA` scam mints), fetches a Jupiter route, simulates the swap on the user's Cash vault (`Vault 0`), and returns the exact quote (`-$100 USDC → +0.72 NVDAx`, price impact `0.04%`).
3. User confirms in chat → Loyal opens an approval request (clickable link in chat + push/email notification).
4. User opens the **Transaction Approval Screen**, which shows **Loyal's own live simulation** (never trusting text written by the AI):
   - `Requested by ChatGPT`
   - **Simulated Balance Changes:** `-100.00 USDC` → `+0.72 NVDAx` (with a **Verified asset** badge)
   - **Program:** `Jupiter v6` (**Verified program** badge)
   - **Reject** / **Approve & Sign**
5. **Power-user / multi-tool agents:** Coding or autonomous agents (Claude Code, OpenClaw, multi-MCP setups) can also build custom Solana transactions for *any* dApp and submit them through the exact same **Transaction Approval Screen**—where Loyal filters out unsafe account/policy changes, simulates the balance diff independently, and flags any **Unverified program** with a clear warning banner.

### Flow F: Managing Caps, Pausing, and Disconnecting Agents
1. User opens **Settings → Connected Agents** (or taps a link from any write alert).
2. Sees a card per connected assistant (`ChatGPT`, `Claude`, `Grok`, `Dot`) with:
   - Status (`Active`, `Paused`, `Expires in 12 days`)
   - Enabled permissions and live limit meters (e.g. `Daily cap: $60 / $100 left today`, `Trusted addresses: 2 saved`)
   - Quick actions: **Pause**, **Edit Limits**, **Disconnect**
3. A top-level **Pause All Agents** switch stops every autonomous write across all connected assistants immediately.
4. A unified **Agent Activity** timeline lists every action—including **blocked attempts** (e.g., *"Blocked: entry fee exceeded your 0.25% limit"* or *"Blocked: transaction attempted to change account permissions"*).

---

## 3. UI Surfaces to Design

| # | Surface | Where it lives | Key states & details |
| :--- | :--- | :--- | :--- |
| **0** | **Private Beta Invite Gate** | Mobile + Web (inline on `Connect Your AI`, `/oauth/authorize`, `/app/agents/pair/:code`) | Locked state for non-invited users with 6-char invite code input, clear error states (invalid, already used, expired, rate-limited), optional "Join Waitlist" CTA, and seamless transition directly into Connect Your AI or OAuth consent once redeemed. |
| **1** | **Connect Your AI (Entry Page)** | Mobile + Web (`Settings → Connected Agents → Connect`) | Primary consumer entry point: assistant selector pills (`ChatGPT`, `Claude`, `Grok`, `Dot`, `Other AI`), tailored setup prompt preview card, **Copy Setup Prompt** + **Open in [Assistant]** deep-link CTAs, "copied" toast, and collapsed **Manual setup (MCP URL / Agent Key)** disclosure. |
| **2** | **Consent & Device Pairing Screen** | Web (`/oauth/authorize`, `/app/agents/pair/:code`) | Requesting assistant name/icon; read-only 1-click fast path; opt-in toggle for Internal Moves with inline guardrail defaults; smart-account signing progress state; pairing-code confirmation badge (for `Other AI`); upgrade/error states. |
| **3** | **Connected Agents Hub** | Mobile + Web (`Settings → Connected Agents`) | Active assistant cards with status, permission pills, remaining daily cap meters, and expiring-soon badges (`30d` max / `14d` idle); prominent **Connect another AI** CTA; global **Pause All** switch/banner. |
| **4** | **Assistant Detail & Activity Log** | Mobile + Web (`Settings → Connected Agents → [Agent]`) | Permission summary; editable Earn Max guardrails (max entry fee, daily move cap, cooldown); remaining cap meters; chronological log of completed, pending, and blocked actions; **Pause** & **Disconnect & Revoke**. |
| **5** | **Spending Caps & Trusted Addresses** | Mobile + Web (`Settings → Connected Agents → Spending Limits`) | Two clear cards: (a) **Daily Spending Cap** (optional small per-tx + daily limit for *any* address, clearly framed as pocket money), and (b) **Trusted Addresses** (named destinations like "My Coinbase" with higher caps). Changing either requires the user's own signature. |
| **6** | **Transaction & Withdrawal Approval Screen** | Mobile sheet + Web page (`/app/agent-approve/:id`) | Unified review screen for withdrawals, cross-chain bridges (target chain + fee + recipient), Jupiter swaps (verified token badge + balance diff), and custom Web3 transactions. Always renders **Loyal's fresh simulated balance diff**, **Verified vs Unverified program** badge, requesting assistant attribution, countdown timer, drift warning if simulation changed, and **Reject / Approve & Sign**. |
| **7** | **Create Agent Key Modal** | Mobile + Web (`/app/agents/new-key` — Dot & manual setup) | Pre-filled assistant name (e.g. "Dot"), permission toggles, expiry summary, one-time copyable key screen with explicit warning **"Paste into Dot's Connection Settings — never into a chat message"**, revoke button. |

## 4. UX Guardrails & Visual Priorities

- **Lead with the prompt, hide protocol jargon.** Casual users should see "Pick your AI → Copy Setup Prompt → Follow along in chat." Keep MCP URLs, OAuth terminology, and raw keys tucked under an optional **Manual setup** disclosure.
- **Keep secrets out of chat history.** Both Loyal's UI and copied setup prompts must explicitly instruct users never to paste API keys, passwords, or recovery phrases into an AI chat message.
- **Show Loyal's simulated balance diff, never trust AI descriptions.** On the Approval Screen, the visual hero is Loyal's own decoded simulation (`-100 USDC`, `+0.72 NVDAx`, recipient/chain, Verified vs Unverified program badge)—any note from the assistant sits secondary and clearly labeled as unverified context.
- **Separate "inside Loyal" from "leaving Loyal" visually.** Moving money between Cash, Earn, and Earn Max keeps funds inside the user's own account; bridging, swapping, or withdrawing externally is irreversible. Use distinct visual hierarchy, icons, and confirmation copy so the two never blur together.
- **Always attribute actions to the specific assistant.** Notifications, approval cards, and activity logs should name `ChatGPT`, `Claude`, `Grok`, or `Dot` explicitly.
- **Make web-only users first-class.** Never assume the mobile app is installed. Every approval request returns a web link directly inside the AI conversation, backed by email alerts when no mobile push token exists.
- **Be honest about multi-step timing.** Moving Cash → Earn completes in two background steps, bridges settle cross-chain, and Earn Max withdrawals settle through a queue and claim step. Show real states (`Queued`, `Bridging`, `Ready to claim`, `Completed`) so users always know when funds are still moving.

---

# Part 2: Technical Architecture (For Engineering)

## 5. System Topology

```text
ChatGPT (CIMD OAuth) ──┐
Claude  (CIMD / DCR) ──┼──▶ Streamable HTTP MCP (/mcp) ──┐
Grok    (DCR / Key)  ──┤    + Onboarding (/connect.md)   │
Dot     (Agent Key)  ──┤    + Device Pair + REST API     │
Other   (Pair / Key) ──┘                                 ▼
                                         ┌─────────────────────────────────┐
                                         │     Loyal Agent Gateway (Go)    │
                                         │  • OAuth 2.1 / Pair / Key Auth  │
                                         │  • Per-Grant Scope Enforcer     │
                                         │  • Bridge & Jupiter Quote/Build │
                                         │  • Vault 0 Tx Filter & Sim      │
                                         │  • Fee/Churn Guard & Audit Log  │
                                         └────────┬───────────────┬────────┘
                                                  │               │
                       ┌──────────────────────────┘               └─────────────────────┐
                       ▼                                                                ▼
       ┌───────────────────────────────┐                                ┌──────────────────────────┐
       │   Agent Co-Signer Service     │                                │  Multi-Channel Notify    │
       │   • Shared AWS KMS Ed25519    │                                │  • OneSignal/Expo Push   │
       │     (ECC_NIST_EDWARDS25519)   │                                │  • Web Approval URL      │
       │   • IAM-locked kms:Sign only  │                                │    (/app/agent-approve)  │
       │   • CloudTrail audited        │                                │  • Email Fallback        │
       └───────────────┬───────────────┘                                └──────────────────────────┘
                       ▼
       ┌───────────────────────────────────────────────────────────────────────────────────────────┐
       │                  User's Squads Smart Account (On-Chain Hard Boundary)                     │
       │  Vault 0 (Cash) ◀── InternalFundTransfer ──▶ Vault 1 (Earn) ◀──▶ Vault 2 (Earn Max)       │
       │  • Vault 1 (Earn): Existing RoutePolicy + durable idle-vault handoff (no Kamino policy)   │
       │  • Vault 2 (Earn Max): ProgramInteraction pinned to Voltr vault & user's own LP/USDC ATAs │
       │  • Vault 0 SpendingLimit (C1 Open Cap): destinations=[] + tight per-tx / Daily cap        │
       │  • Vault 0 SpendingLimit (C2 Trusted): destinations=[saved] + higher Daily cap            │
       │  • Swaps & Custom Web3: User-signed ExecuteTransactionSyncV2(Vault 0) via Approval Screen │
       │  • SettingsChange: NEVER delegated — user root authority revokes anytime on-chain         │
       └───────────────────────────────────────────────────────────────────────────────────────────┘
```

**Runtime placement:** Run as a dedicated Go service (`loyal-agent-mcp` on `loyal-main` behind `mcp.askloyal.com`) reusing existing internal packages from `go/workers/internal/*` (`programs/squads`, `bridge`, `earnmax`, `earnprep`, `autodeposit`, and `webapp` overview/tokens/push/chain). Scope `kms:Sign` IAM permissions strictly to the signing component.

---

## 6. Protocol & Authentication Layer

### Transport, Discovery & Concierge Onboarding
- **Primary surface:** Remote MCP over **Streamable HTTP** (`https://mcp.askloyal.com/mcp`), thin over typed Go services shared with REST `/api/v1/agent/*`.
- **Hosted onboarding spec (`GET https://mcp.askloyal.com/connect.md`):** Serves machine-readable, up-to-date connection instructions, MCP endpoint metadata, Device Pairing endpoints, and agent skill guidance (including simulating custom transactions before submission). Updating instructions server-side avoids shipping app releases whenever assistant menus move.
- **OAuth 2.1 Discovery:**
  - Unauthenticated calls return `401 Unauthorized` with `WWW-Authenticate` pointing to RFC 9728 Protected Resource Metadata (`/.well-known/oauth-protected-resource`).
  - Authorization Server Metadata (`/.well-known/oauth-authorization-server` + `/.well-known/openid-configuration`) advertises `S256` PKCE, RFC 8707 `resource` audience binding, and `"client_id_metadata_document_supported": true`.

### Client Compatibility Matrix
| Client | Auth Flow | Implementation Notes |
| :--- | :--- | :--- |
| **ChatGPT** | OAuth 2.1 + PKCE + **CIMD** (DCR fallback) | Fetch client's HTTPS metadata document URL as `client_id`; validate `resource` audience on tokens. Supports `https://chatgpt.com/?q=...` prompt launch from Loyal. |
| **Claude** | OAuth 2.1 + PKCE + **CIMD / DCR** | Support both CIMD and RFC 7591 registration; allow `claude.ai`, `claude.com`, and loopback redirects. Supports `https://claude.ai/new?q=...` prompt launch. |
| **Grok** | OAuth 2.1 + PKCE + **DCR** (or xAI API key) | Use the **allow-what-registers** pattern on approved hosts (`grok.com`, `x.ai`) and validate the exact registered `redirect_uri` at `/authorize` (Grok's callback paths vary across surfaces). |
| **Dot** | **Scoped Agent API Key** (`loyal_ak_...`) | Dot's beta MCP connector does not support OAuth-only servers yet; prompt routes the user to `/app/agents/new-key?agent=dot` and instructs them to paste into Dot's encrypted Connections panel (never chat). |
| **Other / Autonomous AI** | **Device Pairing Flow** (RFC 8628-style) + `/connect.md` | Agent calls `POST /api/v1/agent/pair/start` → returns `user_code` + `verification_uri` (`/app/agents/pair/<code>`, 10 min TTL) → user approves in Loyal → agent polls `POST /api/v1/agent/pair/poll` to receive scoped token over HTTPS without copy-pasting secrets. |

### Private Beta Invites & Access Gating
To adopt first users and testers safely (building on Loyal's `earn_max_invite_redemptions` pattern, upgraded from static env hashes to DB + Admin management):
- **Flexible invite codes:** Admin-generated 6-char uppercase codes (`^[A-Z0-9]{6}$`, stored as SHA-256 hashes) supporting **single-use personal codes** (`max_uses = 1`), **batch codes** (`max_uses = N`, optional `expires_at`, label like `"Founders & Design"`), and **direct wallet/email allowlisting** for internal testers.
- **Simple binary unlock:** Redeeming a valid invite unlocks full access to all shipped agent features (no per-cohort feature tiers).
- **Optional tester-invites-friend loop:** Admitted beta users can optionally receive `N` shareable personal invite codes (`invited_by_user_id`), defaulting to `0` until opened to tester referrals.
- **No-backdoor enforcement:** Enforced server-side on `Connect Your AI`, OAuth `/oauth/authorize`, Device Pairing `/app/agents/pair/:code`, Agent API Key creation, and MCP `/mcp` requests (checking `revoked_at IS NULL`). Users who paste `mcp.askloyal.com/mcp` directly into ChatGPT/Claude/Grok can redeem their invite code inline on the OAuth consent page. Rate-limited at `10 attempts / 10 min` per wallet/IP.
- **Zero-downtime GA switch:** Global `AGENT_BETA_GATE_MODE=invite_only | open` flag opens access publicly when ready.

### Token & Key Lifecycle
- OAuth access tokens expire in **15 minutes**; rotating refresh tokens enforce **30-day max lifetime** and **14-day inactivity expiry**.
- Agent API keys are stored as SHA-256 hashes (prefixed `loyal_ak_...`) with the same **30-day max / 14-day idle** auto-expiry and one-click renewal in Loyal UI.
- Token endpoint accepts `application/x-www-form-urlencoded`, `application/json`, and `Authorization: Basic` to avoid client encoding mismatches across ChatGPT, Claude, and Grok.

---

## 7. On-Chain Squads Safety Layer & AWS KMS Co-Signer

### Shared AWS KMS Ed25519 Co-Signer
- **Key type:** AWS KMS native Ed25519 (`ECC_NIST_EDWARDS25519` with `ED25519_SHA_512` and `MessageType: RAW` — pure Ed25519 compatible with Solana), hosted in `us-east-1` alongside `loyal-main`.
- **Why one shared Agent Co-Signer key:** Costs ~$1/month + $0.03 per 10k signatures (versus $1/month per user for per-user KMS keys). Maintain two key aliases (`agent-cosigner-active` and `agent-cosigner-next`) for clean key rotation.
- **Isolation:** Strictly separate from Loyal's yield-routing `PolicySigner`. Even with one shared public key across users, each user's Squads Smart Account enforces its own per-user on-chain policies.
- **Per-grant gateway enforcement:** Because multiple connected assistants for the same user share the co-signer pubkey on-chain, the Agent Gateway verifies per-grant scopes, grant status (`active | paused | revoked`), and guardrails before invoking `kms:Sign`.

### Modular Squads Policies
Keep policies small and composable to stay well below Solana's `256 KiB` heap / `1.4M CU` limits:

1. **Policy A — `PolicyInternalFundTransfer`:**
   - `source_account_indices: [0, 1, 2]`, `destination_account_indices: [0, 1, 2]`, `allowed_mints: [USDC]`.
   - Guarantees funds cannot leave the user's own Squads Smart Account.
2. **Policy B — Earn Max `PolicyProgramInteraction` (Vault 2 only):**
   - Byte-constrained strictly to Voltr `deposit_vault` (Vault `HXtk15...`, LP mint `6tNheT...` minted solely to the user's Vault 2 LP ATA), `request_withdraw`, and `withdraw_vault` (USDC returned solely to the user's Vault 2 USDC ATA).
   - **Zero Kamino policy on the agent.**
3. **Policy C1 — Open Daily Spending Cap `PolicySpendingLimit` (Vault 0 only, optional):**
   - Verified in Squads's `SpendingLimitPolicy`: setting `destinations: []` (empty) natively permits transfers to **any** address strictly bounded on-chain by `max_per_use`, `max_per_period` (`Daily`), and `expiration_args`.
   - Off by default; recommended small allowance (e.g. $50–$100/day) for everyday sends and small bridges.
4. **Policy C2 — Trusted Addresses `PolicySpendingLimit` (Vault 0 only, optional):**
   - `source_account_index: 0`, `mint: USDC`, explicit on-chain `destinations: [saved_addrs]`, higher `max_per_use` + `Daily` `max_per_period`, and `expiration_args`.
   - Installed only when the user saves at least one trusted address.
5. **Swaps & Custom Web3 (`swap_tokens` / `request_transaction_signature`) — Zero New Policy in v1:**
   - Execute via user-signed `ExecuteTransactionSyncV2(AccountIndex: 0)` on the Approval Screen. *(If autonomous micro-swaps are added later, Loyal already has Jupiter v6 `ProgramInteraction` constraints in `go/workers/internal/webapp/refunds_crossmint_chain.go`.)*
6. **`PolicySettingsChange` is never delegated.** Users get two revocation layers: instant `<1s` off-chain pause/revoke in Loyal UI, plus trustless on-chain `SettingsAction::PolicyRemove` anytime (reclaiming PDA rent).

### Vault 1 (Earn) Two-Transaction Handoff
Respects Solana's transaction size boundary and avoids adding Kamino constraints to agent policies:
- **Cash (`0`) → Earn (`1`):**
  1. If the user has no active Vault 1 `RoutePolicy`, `move_internal(mode: "preview")` returns `requires_earn_onboarding` with a Loyal setup link.
  2. Agent Co-Signer executes `InternalFundTransfer` (`0 → 1`).
  3. Gateway hands the credited idle USDC to Loyal's existing durable idle-vault handoff so the Earn worker deposits it into the optimal Safe Kamino reserve via the user's existing `RoutePolicy`.
- **Earn (`1`) → Cash (`0`) or Earn Max (`2`):**
  1. When Vault 1 USDC is lent in Kamino, the Gateway acquires an **exit reservation** on the `idle-vault-handoff` advisory lock (`go/workers/internal/autodeposit/attempts_store.go`) so the autodeposit/fleet sweeper cannot race and re-deposit the unwound USDC.
  2. Loyal's Earn worker executes the Kamino unwind leg into Vault 1 idle USDC via the user's existing `RoutePolicy`.
  3. Once confirmed, the Agent Co-Signer executes `InternalFundTransfer` (`1 → 0` or `1 → 2`, followed by Voltr deposit if targeting Earn Max).

---

## 8. Off-Chain Guardrails, Transaction Safety & Threat Model

### Arbitrary Transaction & Swap Safety Rules
1. **Loyal backend simulation is the source of truth:** Instructing agents in `/connect.md` to simulate transactions before submission catches broken builds early, **but Loyal's backend always runs its own `simulateTransaction`** on Solana RPC at submission time AND re-simulates fresh when the user opens the Approval Screen (warning loudly if the balance diff drifted). The UI renders Loyal's computed token/SOL balance diff—never trusting summary text supplied by the AI.
2. **Vault 0 inner-instruction wrapping + hard instruction filter:** `request_transaction_signature` accepts **inner Solana instructions targeting `Vault 0` only**; Loyal's backend wraps them in `ExecuteTransactionSyncV2(AccountIndex: 0)` with fresh blockhash and sponsorship. Before creating an approval intent, Loyal **hard-rejects**:
   - Any instruction targeting the Squads Smart Account program (settings, signers, policies, thresholds).
   - Any account reference touching `Vault 1` (Earn) or `Vault 2` (Earn Max) or their ATAs/obligations.
   - SPL Token `SetAuthority`, unlimited or non-exact `Approve` delegations, or `SystemProgram.Assign`.
3. **Verified Token & Program Registries:**
   - `swap_tokens` resolves symbols (e.g. `NVDA` → `NVDAx`, `SOL`, `WBTC`) strictly against Jupiter's verified list plus a curated xStocks mint list to prevent fake-token spoofing; unverified mints require an explicit mint address and display an unverified warning. *(Product/compliance check before rollout: confirm xStocks and general swap eligibility against Loyal's geo/ToS rules.)*
   - The Approval Screen labels **Verified programs** (Jupiter v6, SPL Token, Loyal Bridge) distinctly from **Unverified programs**.

### Earn Max Fee-Burn Protection & Break-Even Preview
- **Certified NAV Quote:** Every Earn Max deposit goes through `earnmax.DepositQuoter` (`VaultPins`, `LPMinRaw`, `CertifiedSlot`, `NotAfterSlot`). Uncertified or pending NAV publication returns a clear retryable status.
- **Economic Preview (`move_internal` in `preview` mode):** Returns `entry_fee_usd`, `entry_fee_bps`, `source_apy_pct`, `target_apy_pct`, `estimated_break_even_days`, `liquidity_note`, and structured `warnings[]` so the assistant explains trade-offs before executing.
- **Hard Guardrails (`fee_guard`):** Rejects moves exceeding max entry-fee bps (default `25 bps`), enforces a reversal cooldown (default `24h`) before reversing a recent vault move, and caps daily autonomous internal move volume.

### Retry Safety & Multi-Channel Notifications
- Mutating tools enforce a two-step `preview` (`quote_id`, `60–120s` TTL) → `execute` (`quote_id` + `idempotency_key`) flow. Budget and idempotency locks commit in Postgres **before** calling `kms:Sign` or broadcasting; uncertain RPC outcomes stay locked until chain reconciliation confirms finality.
- Reuses Loyal's `WalletPush` (OneSignal primary + Expo fallback, `pushCategoryAlerts`, `pushDeliveryNow`) plus transactional email for web-only Privy users:
  - **Autonomous writes:** Immediate push notification (or email if no push token exists) naming the assistant, action, amount, and a pause link.
  - **Approval intents (10 min TTL):** Always returns `approval_url = https://app.askloyal.com/app/agent-approve/<intent_id>` directly in the MCP response, alongside mobile push or email fallback. The URL carries only an opaque `intent_id`—opening it requires an authenticated Loyal session matching `intent.user_id` and a fresh user signature.

### Threat Matrix
| Attack / Failure Mode | On-Chain Defense (Squads) | Off-Chain Defense (Loyal Gateway) |
| :--- | :--- | :--- |
| **Prompt injection → drain via arbitrary tx** | User must sign in Loyal; Vault 1/2 untouched. | Loyal wraps Vault 0 only, strips Squads/`SetAuthority`/`Approve`, renders Loyal's own simulated balance diff + Unverified program alert. |
| **Prompt injection → drain via open spending cap** | Hard-capped by small `max_per_use` + `Daily` cap (`destinations: []`). | Off by default; immediate push/email alert + 1-tap Pause Agent. |
| **Prompt injection → drain to unknown addr above cap** | Rejected on-chain (`SpendingLimit` ceiling / `destinations`). | Forced to human Approval Screen with "New address" highlight. |
| **Fake token swap (scam `NVDA` mint)** | User signs simulated Vault 0 tx. | Symbol resolution restricted to verified Jupiter + curated xStocks mints; unverified mints flagged loudly. |
| **Agent loop thrashing Cash ↔ Earn Max** | Funds remain inside user's vaults. | `fee_guard`: max entry-fee bps + reversal cooldown + daily move cap. |
| **LLM retry double-spend** | `max_per_period` ceiling. | Mandatory `quote_id` + `idempotency_key` + pre-broadcast DB lock. |
| **Leaked or stale token / API key** | Policy `expiration_args` + trustless `PolicyRemove`. | `15m` access token, `14d` idle / `30d` max expiry, instant revoke. |

---

## 9. Consolidated v1 MCP Tool Surface (8 Tools)

Keeping the surface tight (8 tools) improves model tool selection while covering monitoring, internal yield moves, cross-chain bridges, Jupiter swaps, and arbitrary Solana transactions:

| Scope | Tool | Purpose |
| :--- | :--- | :--- |
| `read` | `get_account_overview` | Vault 0 (Cash), Vault 1 (Earn), Vault 2 (Earn Max) balances, USD totals, live Earn/Earn Max APYs, idle-cash opportunity, and active pending ops. |
| `read` | `get_history` | Accrued yield (`7d`, `30d`, `all`) and recent deposits, withdrawals, bridges, swaps, and agent-executed actions (`kind` filter). |
| `read` | `get_permissions` | Active scopes, remaining Daily Spending Cap, Trusted Addresses caps/labels, Earn Max guardrails, and expiry. |
| `internal:write` | `move_internal` | `mode: preview` or `execute`. Handles Cash ↔ Earn ↔ Earn Max (including break-even/entry-fee preview, `fee_guard`, and claiming matured Earn Max withdrawals). |
| `web3:swap` | `swap_tokens` | `mode: preview` or `execute`. Verified token & xStocks lookup + Jupiter quote/swap instructions on Vault 0 → simulated Approval Screen (no Squads policy required in v1). |
| `withdraw:*` | `send_or_bridge` | `mode: preview` or `execute`. Solana USDC sends and outbound cross-chain bridges (Tron, EVM via `go/workers/internal/bridge`). Executes autonomously if within Policy C1/C2 caps; otherwise creates Approval Intent + returns `approval_url`. |
| `web3:sign` | `request_transaction_signature` | Generic Web3 escape hatch for code/multi-MCP agents: accepts Vault 0 inner Solana instructions, runs hard instruction filter + Loyal RPC simulation, and creates a balance-diff Approval Intent. |
| `read` | `get_request_status` | Polls approval intents, outbound bridge tracking, Earn Max withdrawal claims, and Vault 1 handoffs. |

---

## 10. Data Model (Postgres)

- `agent_beta_invites` — Admin-issued invite codes (`code_hash_sha256`, `label`, `max_uses`, `use_count`, `expires_at`, `created_by`, `disabled_at`).
- `agent_beta_access` — Admitted users (`user_id`, `wallet_address`, `settings_pda`, `invite_id`, `invited_by_user_id`, `invite_quota`, `granted_at`, `revoked_at`).
- `agent_beta_waitlist` — Non-invited users requesting early access (`user_id`, `wallet_address`, `email`, `preferred_assistant`, `created_at`).
- `agent_oauth_clients` — CIMD/DCR client metadata, validated `redirect_uris`, allowed host policy.
- `agent_pairing_sessions` — Short-lived (10 min TTL) Device Pairing records (`device_code_hash`, `user_code`, `agent_name`, `requested_scopes`, `status`, `grant_id`) for `/connect.md` autonomous onboarding.
- `agent_grants` — `(id, user_id, settings_pda, client_id, name, auth_kind, scopes, status, last_used_at, expires_at)`.
- `agent_api_keys` — `(id, grant_id, key_prefix, key_hash_sha256, last_used_at, expires_at, revoked_at)`.
- `agent_squads_policies` — `(id, grant_id, policy_kind, policy_pda, policy_seed, vault_index, cosigner_pubkey, constraints_json, active, revoked_sig)`.
- `agent_guardrails` — `(grant_id, max_entry_fee_bps, reversal_cooldown_sec, daily_internal_cap_raw, open_spending_cap_raw, trusted_destinations_json)`.
- `agent_quotes_and_intents` — Short-lived `quote_id`s, `idempotency_key` locks, pre-broadcast budget holds, `agent_approval_intents` (kind `[withdraw|bridge|swap|custom_tx]`, simulated balance diff snapshot, verified program flags, expiry, tx sig, channel delivery), and Vault 1 exit reservations.
- `agent_audit_events` — Append-only audit log of every MCP tool call, instruction filter rejection, guardrail decision, `kms:Sign` ref, Solana signature, and alert sent.

---

## 11. Rollout Milestones

See [2026-12-16-external-agent-access-tasks.md](./2026-12-16-external-agent-access-tasks.md) for the full task breakdown, owners, file touchpoints, and acceptance criteria.

0. **M0 — Private Beta Invites & Access Gating**
   - Postgres schema (`agent_beta_invites`, `agent_beta_access`, `agent_beta_waitlist`), rate-limited redeem/status API + `AGENT_BETA_GATE_MODE` enforcement middleware (binary unlock for all shipped agent features), `loyal-admin` invite manager, and inline beta gate UI across `Connect Your AI`, OAuth consent, and Device Pairing.
1. **M1 — Auth, Prompt-Guided Onboarding, Remote MCP & Read Suite**
   - Go Streamable HTTP MCP server (`mcp.askloyal.com`), `GET /connect.md` hosted setup spec, RFC 9728/8414 discovery, OAuth 2.1 (PKCE + CIMD + DCR), Device Pairing (`pair/start` + `pair/poll`), Scoped Agent API Keys (`loyal_ak_...`), **Connect Your AI** prompt-copy entry screen + consent/pairing UI, and 4 read tools (`get_account_overview`, `get_history`, `get_permissions`, `get_request_status`).
   - End-to-end verification in ChatGPT, Claude, Grok, Dot, and an autonomous agent via `/connect.md`.
2. **M2 — Unified Approval Screen, Bridging, Jupiter Swaps & Custom Web3 Signing**
   - Vault 0 instruction filter + Loyal RPC balance-diff simulator (with fresh re-simulation on open and Verified/Unverified badges).
   - `send_or_bridge` (Approval Mode — Solana + Tron/EVM via `go/workers/internal/bridge`), `swap_tokens` (Jupiter + verified/xStocks mint registry), `request_transaction_signature` (generic Vault 0 escape hatch).
   - `/app/agent-approve/:id` mobile & web approval screens, `WalletPush` + email fallback, and **Settings → Connected Agents** (audit log, global Pause All, per-agent Pause/Revoke, API key generator).
3. **M3 — AWS KMS Co-Signer & Autonomous Internal Moves**
   - Isolated AWS KMS Ed25519 co-signer service, Squads `PolicyCreate` setup for `InternalFundTransfer` + Vault 2 Voltr `ProgramInteraction`, Vault 1 durable handoff + exit reservation lock, `earnmax.DepositQuoter` break-even preview, `fee_guard`, and `move_internal`.
4. **M4 — Autonomous Spending Caps & Trusted Addresses**
   - **Spending Caps & Trusted Addresses** UI + Squads `SpendingLimit` policy builders for both Policy C1 (open `destinations: []` small daily cap) and Policy C2 (saved trusted destinations with higher cap), pre-broadcast daily cap reservation, autonomous path in `send_or_bridge`, anomaly alerting, and monitoring dashboards.
