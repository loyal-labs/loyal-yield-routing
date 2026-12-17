# External AI Agent Access — Implementation Task Breakdown

**Spec:** [2026-12-14-external-agent-access.md](./2026-12-14-external-agent-access.md)  
**Date:** 2026-12-16

---

## Dependency Order Overview

```text
Design Track (UI specs in parallel with backend)
  ├── Beta Gate & Connect Your AI (blocks M0/M1 UI)
  ├── Unified Approval Screen & Connected Agents Hub (blocks M2 UI)
  └── Guardrails, Spending Caps & Trusted Addresses (blocks M3/M4 UI)

Engineering Track
  M0: Private Beta Invites & Access Gating
   └──▶ M1: Auth, Prompt-Guided Onboarding, Remote MCP & Read Suite
         └──▶ M2: Unified Simulated Approval Screen, Bridging, Jupiter Swaps & Custom Web3 Signing
               └──▶ M3: AWS KMS Co-Signer & Autonomous Internal Moves (Cash ↔ Earn ↔ Earn Max)
                     └──▶ M4: Autonomous Open Daily Spending Caps & Trusted Addresses
```

---

## Design Track (Parallel with M0–M4)

- [ ] **Design Private Beta Invite Gate & Waitlist states**
  - **Surface:** Web + Mobile (`Connect Your AI` locked state, inline invite gate inside `/oauth/authorize` & `/app/agents/pair/:code`).
  - **Deliverables:** 6-char invite code input, invalid/used/expired/rate-limited error copy, optional "Join Waitlist" state (with preferred assistant selector), instant unlocked transition.
  - **Done when:** Designer hands off Figma frames covering web & mobile unlocked/locked/error states.

- [ ] **Design "Connect Your AI" Prompt-Guided Entry & Consent screens**
  - **Surface:** Mobile + Web (`Settings → Connected Agents → Connect`, `/oauth/authorize`, `/app/agents/pair/:code`, `/app/agents/new-key`).
  - **Deliverables:** Assistant selector pills (`ChatGPT`, `Claude`, `Grok`, `Dot`, `Other AI`), live Setup Prompt card with **Copy Setup Prompt** + **Open in [Assistant]** CTAs, collapsed **Manual setup** disclosure, OAuth Consent + Device Pairing confirmation screen, and Dot Agent Key modal with prominent **"never paste into chat"** warning.
  - **Done when:** All 5 client onboarding paths have end-to-end interactive flows reviewed by Product & Engineering.

- [ ] **Design Unified Transaction & Withdrawal Approval Screen**
  - **Surface:** Mobile bottom sheet + Web page (`/app/agent-approve/:id`).
  - **Deliverables:** Layouts for 4 action types — Solana withdrawal, cross-chain bridge (target chain + fee + recipient + "New address" badge), Jupiter swap (Loyal simulated balance diff + Verified asset badge), and custom Solana Web3 transaction (balance diff + Verified vs Unverified program warning banner + drift alert if fresh re-simulation changed + 10-min countdown + Reject / Approve & Sign).
  - **Done when:** Visual hierarchy clearly separates Loyal's simulated diff from unverified AI notes, and covers pending, signing, drifted, expired, rejected, and completed states.

- [ ] **Design Connected Agents Hub, Activity Log & Emergency Pause**
  - **Surface:** Mobile + Web (`Settings → Connected Agents` & Agent Detail).
  - **Deliverables:** Assistant cards (status, scope pills, remaining cap meters, 30d/14d expiry badges), top-level **Pause All Agents** switch, per-agent Pause / Edit / Disconnect & Revoke, and chronological Agent Activity log showing completed, pending, and **blocked** attempts.
  - **Done when:** All card states (active, paused, expiring soon, empty) and activity row types are specified.

- [ ] **Design Spending Caps, Trusted Addresses & Earn Max Guardrails editors**
  - **Surface:** Mobile + Web (`Settings → Connected Agents → Spending Limits` & Guardrails drawer).
  - **Deliverables:** Two visually distinct cards for **Daily Spending Cap** (small pocket-money cap to any address) vs **Trusted Addresses** (named destinations + higher caps, user signature required), plus Earn Max fee-bps / cooldown / daily rebalance controls.
  - **Done when:** Risk difference between open cap, trusted addresses, and internal-only moves is unmistakable at a glance.

---

## Milestone 0 — Private Beta Invites & Access Gating

*Goal: Safely adopt internal testers and first external users with a simple binary invite unlock (an invite unlocks all shipped agent features) and a one-flag switch to GA.*

- [ ] **Add Postgres migrations for private beta invites, access & waitlist** `[Backend / DB]`
  - **Touchpoints:** New migration in `migrations/yield/` (or app DB schema alongside `earn_max_invite_redemptions`).
  - **Tables:**
    - `agent_beta_invites` (`id`, `code_hash_sha256` unique, `code_prefix`, `label`, `max_uses`, `use_count`, `expires_at`, `created_by`, `disabled_at`, `created_at`).
    - `agent_beta_access` (`id`, `user_id` unique, `wallet_address`, `settings_pda`, `invite_id`, `invited_by_user_id`, `invite_quota`, `granted_at`, `revoked_at`).
    - `agent_beta_waitlist` (`id`, `user_id` unique, `wallet_address`, `email`, `preferred_assistant`, `created_at`).
  - **Acceptance:** Migration applies cleanly on a fresh Postgres DB; atomic redemption (`use_count < max_uses`) prevents race-condition over-redemption under concurrent requests.

- [ ] **Implement beta invite redemption API & access gating middleware** `[Backend / Go]`
  - **Touchpoints:** `go/workers/internal/webapp/` (following the rate-limiting & constant-time hashing style of `earnmax_routes.go`).
  - **Endpoints:**
    - `GET /api/agent/beta/status` → `{ admitted, gateMode, waitlisted }`.
    - `POST /api/agent/beta/redeem` → validates `^[A-Z0-9]{6}$`, SHA-256 lookup, atomic `use_count + 1` inside a transaction, inserts `agent_beta_access`; rate-limited (`10 attempts / 10 min` per wallet + IP).
    - `POST /api/agent/beta/waitlist` → records interest + preferred assistant.
  - **Middleware:** Checks `AGENT_BETA_GATE_MODE` (`invite_only | open`); when `invite_only`, blocks grant creation, API key creation, pairing approval, and MCP tool calls for unadmitted or revoked users.
  - **Acceptance:** Unit tests cover valid 1-use code, multi-use batch code exhaustion, concurrent double-redeem race, expired/disabled code, rate limit 429, revocation, and `open` mode bypass.

- [ ] **Add Private Beta Invite Manager to Loyal Admin** `[Admin / Go + UI]`
  - **Touchpoints:** `go/workers/internal/admin/` and `apps/admin` (`admin.askloyal.com`).
  - **Features:** Create single-use or batch invite codes with optional label/expiry (displays plaintext codes once on creation with copy-all CSV), direct-allowlist a wallet/email without a code, list redemptions & waitlist entries, disable a code, revoke a user's beta access.
  - **Acceptance:** Team member can mint a 10-use tester code in admin, see redemptions appear live, and revoke access with immediate effect on MCP requests.

- [ ] **Build Private Beta Gate UI (Web + Mobile)** `[Frontend / Web + Mobile]`
  - **Touchpoints:** `web/apps/loyal` (and mobile screens).
  - **Scope:** Locked screen inside **Connect Your AI** + inline invite redemption gate inside `/oauth/authorize` and `/app/agents/pair/:code` (so testers who paste `mcp.askloyal.com/mcp` directly into ChatGPT/Claude/Grok can redeem and immediately proceed to consent).
  - **Acceptance:** Uninvited user sees gate and cannot mint keys or finish OAuth; entering a valid code immediately unlocks Connect Your AI / consent without reloading or losing OAuth `state`.

---

## Milestone 1 — Auth, Prompt-Guided Onboarding, Remote MCP & Read Suite

*Goal: Beta testers connect ChatGPT, Claude, Grok, Dot, and autonomous agents via Copy Setup Prompt and read live portfolio, yield, history, and permissions.*

- [ ] **Add core agent auth & audit Postgres migrations** `[Backend / DB]`
  - **Tables:** `agent_oauth_clients`, `agent_pairing_sessions`, `agent_grants`, `agent_api_keys`, `agent_audit_events`.
  - **Acceptance:** Constraints enforce unique `key_hash_sha256`, unique `device_code_hash`, indexed lookups by `user_id` and `grant_id`, and append-only audit rows.

- [ ] **Scaffold `loyal-agent-mcp` service, Streamable HTTP transport & routing** `[Backend / Infra]`
  - **Touchpoints:** New binary `go/workers/cmd/loyal-agent-mcp` + `go/workers/internal/agentmcp/`, systemd unit on `loyal-main`, Cloudflare DNS + TLS routing for `mcp.askloyal.com`.
  - **Scope:** Streamable HTTP MCP endpoint (`POST/GET/DELETE /mcp`), `/healthz`, `/readyz`, shared REST namespace `/api/v1/agent/*`, structured audit logging on every call.
  - **Acceptance:** MCP Inspector connects over Streamable HTTP against staging/local tunnel (`https://loyal-dev.arbatov.dev`), passes `initialize` and `tools/list`, and enforces `401` with `WWW-Authenticate` when unauthenticated.

- [ ] **Build OAuth 2.1 Authorization Server (CIMD + DCR + PKCE)** `[Backend / Go]`
  - **Touchpoints:** `go/workers/internal/agentmcp/oauth*.go`.
  - **Scope:**
    - `/.well-known/oauth-protected-resource` (RFC 9728, root + path-scoped) and `/.well-known/oauth-authorization-server` + `/.well-known/openid-configuration` (RFC 8414, advertising `S256` PKCE + `client_id_metadata_document_supported: true`).
    - **CIMD fetcher** (SSRF-safe HTTPS fetch + cache for ChatGPT & Claude client metadata URLs).
    - **RFC 7591 DCR** (`POST /oauth/register`) with **allow-what-registers** exact redirect URI validation on approved hosts (`chatgpt.com`, `openai.com`, `claude.ai`, `claude.com`, `grok.com`, `x.ai`, loopback `127.0.0.1`/`localhost`).
    - `/oauth/authorize` consent handler + `/oauth/token` accepting form, JSON, and Basic Auth; enforces `S256` PKCE, `resource` audience binding, 15m access tokens, and rotating refresh tokens with **30d hard max / 14d idle expiry**.
  - **Acceptance:** Integration tests pass full OAuth code+PKCE flows for CIMD client, DCR client, refresh rotation, 14d inactivity expiry, 30d max expiry, and redirect URI tampering rejection.

- [ ] **Build Scoped Agent API Keys, Device Pairing & hosted `/connect.md`** `[Backend / Go]`
  - **Scope:**
    - Agent API Key endpoints (`POST/GET/DELETE /api/agent/keys`): generates `loyal_ak_...` (returned once, stored as SHA-256 hash), bound to `agent_grants` with 30d max / 14d idle expiry (for Dot and headless clients).
    - Device Pairing (`POST /api/v1/agent/pair/start`, `POST /api/v1/agent/pair/poll`, human approval endpoint for `/app/agents/pair/:code`, 10-min TTL, rate-limited polling).
    - Public `GET https://mcp.askloyal.com/connect.md` returning server-maintained onboarding instructions, Device Pairing flow, and skill rules (including client-side tx simulation advice and "never ask for secrets in chat").
  - **Acceptance:** Dot-style static bearer token and autonomous Device Pairing both issue scoped access honoring beta access and grant revocation.

- [ ] **Implement 4 Read MCP tools backed by existing Loyal Go packages** `[Backend / Go]`
  - **Touchpoints:** Reuse `webapp` (`overview_vaults.go`, `txreads_history.go`, `earn_state.go`), `earnmax` (`reader.go`, `summary.go`, `deposit_quote.go`), and `earnstats`.
  - **Tools:**
    1. `get_account_overview` — Vault 0/1/2 balances, USD totals, live Earn & Earn Max APYs, idle-cash summary, active pending operations.
    2. `get_history` — earnings (`7d`, `30d`, `all`) and recent activity + agent actions (`kind` filter).
    3. `get_permissions` — scopes, active caps/guardrails, trusted address labels, grant expiry.
    4. `get_request_status` — polls pending approval intents, bridges, Earn Max claims, and Vault 1 handoffs.
  - **Acceptance:** Tool outputs match live `loyal-web` dashboard values for test wallets, enforce `read` scope, and write audit rows.

- [ ] **Build "Connect Your AI" Prompt-Guided UI, Consent, Pairing & Key Modal** `[Frontend / Web + Mobile]`
  - **Touchpoints:** `web/apps/loyal` (and mobile screens).
  - **Scope:**
    - **Connect Your AI** page: selector pills (`ChatGPT`, `Claude`, `Grok`, `Dot`, `Other AI`), tailored setup prompt preview, **Copy Setup Prompt** + **Open in ChatGPT (`chatgpt.com/?q=...`) / Claude (`claude.ai/new?q=...`)**, collapsed **Manual setup** disclosure.
    - OAuth Consent (`/oauth/authorize`) & Device Pairing (`/app/agents/pair/:code`) pages with read-only 1-click flow.
    - Create Agent Key modal (`/app/agents/new-key?agent=dot`) with one-time copy and explicit **"Paste into Dot's Connection Settings — never into a chat message"** warning.
  - **Acceptance:** End-to-end click-through verified on `https://loyal-dev.arbatov.dev` (Privy domain) for both web Privy users and external wallet users.

- [ ] **Run live multi-client M1 verification & onboard first internal beta testers** `[QA / Ops]`
  - **Scope:** Connect real test accounts via **ChatGPT** (CIMD), **Claude** (CIMD/DCR), **Grok** (DCR), **Dot** (Agent Key), and an autonomous agent (`/connect.md` + Device Pairing). Verify `get_account_overview`, `get_history`, `get_permissions`, token refresh, and revocation on all five.
  - **Acceptance:** All 5 clients complete prompt-guided setup and return accurate portfolio readouts with zero manual callback/header workarounds.

---

## Milestone 2 — Unified Simulated Approval Screen, Bridging, Jupiter Swaps & Custom Web3 Signing

*Goal: Assistants can prepare cross-chain Tron/EVM bridges, verified Jupiter token/xStock swaps, withdrawals, and custom Solana Vault 0 transactions — all independently filtered, simulated, and signed by the user on mobile or web.*

- [ ] **Add quotes, idempotency locks & approval intents persistence** `[Backend / DB + Go]`
  - **Tables:** `agent_quotes_and_intents` (`quote_id`, `idempotency_key` unique per grant, `kind[withdraw|bridge|swap|custom_tx]`, `status`, `expires_at`, `sim_diff_json`, `verified_programs_json`, `tx_signature`, `delivery_channels_json`).
  - **Acceptance:** Expired quotes (`60–120s` TTL) and reused `idempotency_key`s behave deterministically (returning prior intent/result rather than duplicating).

- [ ] **Build Vault 0 Transaction Security Engine (Wrapper + Filter + Loyal RPC Simulator)** `[Backend / Go]`
  - **Touchpoints:** `go/workers/internal/agentmcp/txguard/`, reusing `programs/squads` & `chain`.
  - **Scope:**
    - Wraps inner instructions targeting `Vault 0` into `ExecuteTransactionSyncV2(AccountIndex: 0)` with fresh blockhash + fee sponsorship.
    - **Hard instruction filter** rejecting: any Squads Smart Account program call, any account touching `Vault 1` or `Vault 2` (and their ATAs/obligations), SPL `SetAuthority`, unlimited/non-exact SPL `Approve`, `SystemProgram.Assign`.
    - **Loyal RPC `simulateTransaction` balance-diff extractor** computing exact pre/post SOL + SPL token deltas across Vault 0 accounts, run at submission AND re-run fresh when the user opens the Approval Screen (returning a `simulationDrifted` flag if deltas changed).
    - **Verified Program registry** (Jupiter v6, SPL Token / Token-2022, Associated Token Program, Loyal Bridge relay/deposit programs, System Program transfer).
  - **Acceptance:** Adversarial unit + devnet/RPC simulation tests prove Squads settings smuggling, Vault 1/2 touches, `SetAuthority`, and unlimited `Approve` are hard-rejected before an approval intent is ever created.

- [ ] **Implement `send_or_bridge` tool (Approval Mode — Solana + Tron/EVM)** `[Backend / Go]`
  - **Touchpoints:** Reuses `go/workers/internal/bridge/` (`quote.go`, `out.go`, `tron.go`, `networks.go`, `simulate.go`, `tracker.go`).
  - **Scope:** `mode: preview` returns route, chain, fee, estimated arrival, and `quote_id`; `mode: execute` validates quote + `idempotency_key`, simulates Vault 0 outflow, creates Approval Intent, and returns `approval_url` + `request_id` (trackable via `get_request_status`).
  - **Acceptance:** Tested end-to-end quoting and preparing both a Solana USDC withdrawal and a Tron outbound bridge.

- [ ] **Implement `swap_tokens` tool (Jupiter + Verified & xStocks Mint Registry)** `[Backend / Go]`
  - **Prerequisite:** Product/legal sign-off on geo/ToS eligibility for general swaps and xStocks (`NVDAx`, etc.) inside Loyal.
  - **Touchpoints:** Reuses `lite-api.jup.ag` patterns from `webapp/tokens_web.go` + Jupiter `/swap/v1/quote` & `/swap/v1/swap-instructions`.
  - **Scope:** Symbol lookup restricted to Jupiter verified strict list + curated xStocks allowlist (blocking fake `NVDA` scam mints); unverified mints require explicit base58 mint + unverified flag. Builds Vault 0 swap instructions, runs Loyal RPC simulation, and creates Approval Intent.
  - **Acceptance:** Asking an assistant to *"Buy $100 of NVIDIA stock"* resolves the real curated `NVDAx` mint, rejects spoofed symbols, and displays exact `-$100 USDC → +X NVDAx` simulation diff.

- [ ] **Implement `request_transaction_signature` tool (Generic Vault 0 Escape Hatch)** `[Backend / Go]`
  - **Scope:** Accepts serialized Vault 0 inner Solana instructions (+ optional lookup tables), runs the Vault 0 hard filter + Loyal RPC simulator, badges Verified vs Unverified programs, and returns `approval_url` + `request_id`. Updates `/connect.md` with skill instructions to simulate first before calling.
  - **Acceptance:** Code/multi-MCP agent submitting a valid Jupiter or SPL instruction gets an approval intent with accurate Loyal-computed balance diff; submitting a malicious instruction gets an immediate structured refusal logged in `agent_audit_events`.

- [ ] **Wire Multi-Channel Approval & Write Alerts (Mobile Push + Email Fallback)** `[Backend / Go]`
  - **Touchpoints:** Reuses `webapp/push_send.go` (`WalletPush`, OneSignal primary + Expo fallback, `pushCategoryAlerts`, `pushDeliveryNow`) + transactional email sender for web-only Privy users (`app_users.email` when `push_tokens` is empty).
  - **Scope:** Dispatches approval request alerts (with `/app/agent-approve/<intent_id>` link) and write receipts (with Pause link).
  - **Acceptance:** Mobile user receives immediate push; web-only Privy user receives email AND always gets the clickable `approval_url` inline in chat.

- [ ] **Build Unified Approval Screen & Connected Agents Hub UI (Web + Mobile)** `[Frontend / Web + Mobile]`
  - **Scope:**
    - `/app/agent-approve/:id`: authenticated session check (`intent.user_id` match — zero auth in URL), triggers fresh re-simulation on open, shows Loyal's balance diff, Verified/Unverified program & asset badges, "New address" tag, countdown timer, drift warning, Reject and Approve & Sign (Privy passkey or external wallet).
    - **Settings → Connected Agents Hub:** Agent cards, global **Pause All Agents** emergency switch, per-agent Pause/Disconnect, and full Activity Log showing completed, pending, and blocked attempts.
  - **Acceptance:** Full web Privy & mobile flows verified from ChatGPT/Claude prompt → approval link → user signature → on-chain landing → `get_request_status` returning `completed`.

---

## Milestone 3 — AWS KMS Ed25519 Co-Signer & Autonomous Internal Moves

*Goal: Beta users opt in with 1 signature to let assistants autonomously optimize Cash ↔ Earn ↔ Earn Max within Squads on-chain boundaries and Earn Max fee/churn guardrails.*

- [ ] **Provision AWS KMS Ed25519 co-signer & isolated signing package** `[Infra / Backend]`
  - **Scope:** Create `ECC_NIST_EDWARDS25519` KMS keys (`agent-cosigner-active` + `agent-cosigner-next`) in `us-east-1`, strictly separate from yield-routing `PolicySigner`. Narrow IAM role permitting `kms:Sign` (`ED25519_SHA_512`, `MessageType: RAW`) + `kms:GetPublicKey` only for the co-signer component, with CloudTrail auditing enabled.
  - **Acceptance:** Devnet/mainnet dry-run verifies a KMS-signed Solana `ExecuteTransactionSyncV2` signature passes Ed25519 verification on Solana RPC.

- [ ] **Implement Squads Internal Moves Policy builders & rent-sponsored setup/revoke** `[Backend / Squads]`
  - **Touchpoints:** `go/workers/internal/programs/squads/`, `go/workers/internal/earnprep/`, new `agent_squads_policies` tracking.
  - **Scope:**
    - Prepare/confirm endpoints for **Policy A** (`PolicyInternalFundTransfer`, vaults `[0, 1, 2]`, mint `[USDC]`) and **Policy B** (`PolicyProgramInteraction` on Vault 2 strictly pinning Voltr `HXtk15...` `deposit_vault`, `request_withdraw`, `withdraw_vault`, and user's own Vault 2 LP/USDC ATAs — **zero Kamino policy**).
    - Rent sponsorship with per-user policy-creation rate limit + `PolicyRemove` rent reclaim on trustless on-chain revoke.
  - **Acceptance:** Single user signature installs modular Policy A + Policy B within Solana CU/heap budgets; `PolicyRemove` cleanly revokes on-chain and reclaims rent.

- [ ] **Implement Vault 1 (Earn) two-transaction durable handoff + exit reservation** `[Backend / Go]`
  - **Touchpoints:** `go/workers/internal/autodeposit/attempts_store.go` (`idle-vault-handoff` advisory lock), `loyal-engine` Earn worker.
  - **Scope:**
    - **Cash (`0`) → Earn (`1`):** Check active Vault 1 `RoutePolicy` (return onboarding link if missing) → Agent Co-Signer runs `InternalFundTransfer(0 → 1)` → publish credited USDC to existing durable idle-vault handoff for Earn worker Kamino deposit.
    - **Earn (`1`) → Cash (`0`) / Earn Max (`2`):** Acquire exit reservation on `idle-vault-handoff` lock (blocking autodeposit/fleet re-deposit race) → Earn worker unwinds Kamino position to Vault 1 idle via existing `RoutePolicy` → Agent Co-Signer executes `InternalFundTransfer(1 → 0 or 1 → 2)` (+ Voltr deposit if targeting Earn Max).
  - **Acceptance:** Integration tests verify zero re-deposit race during Earn unwind and crash-recovery across the two-tx boundary.

- [ ] **Implement `move_internal` tool, `fee_guard` & Earn Max break-even preview** `[Backend / Go]`
  - **Touchpoints:** Reuses `go/workers/internal/earnmax/deposit_quote.go` (`DepositQuoter`), `withdrawal_claim_wire.go`, `agent_guardrails`.
  - **Scope:**
    - `mode: preview`: fetches certified NAV `DepositQuote`, computes `entry_fee_usd`, `entry_fee_bps`, `source_apy_pct`, `target_apy_pct`, `estimated_break_even_days`, `liquidity_note`, and `warnings[]`; cleanly reports pending NAV publication or Earn onboarding requirement.
    - `mode: execute`: checks grant status/scope + `fee_guard` (max entry-fee bps default `25 bps`, 24h reversal cooldown, daily internal volume cap) + pre-broadcast `idempotency_key` lock → KMS co-signs Squads tx → broadcasts → dispatches immediate push/email write alert.
    - Supports claiming matured Earn Max withdrawals (`action: claim_earn_max`).
  - **Acceptance:** Automated tests verify fee-bps refusal, reversal cooldown refusal, daily cap refusal, duplicate idempotency replay protection, and live push/email alert dispatch.

- [ ] **Add Internal Moves step-up, Guardrails editor & On-Chain Revoke UI** `[Frontend / Web + Mobile]`
  - **Scope:** Enable Internal Moves toggle in OAuth Consent / Device Pairing / Agent Detail (triggers 1-signature Squads PolicyCreate with progress feedback), Guardrails editor (max entry fee bps, cooldown, daily move cap), and **Disconnect & Revoke On-Chain** action.
  - **Acceptance:** User upgrades an existing read-only ChatGPT connection to Internal Moves with 1 signature, executes a real Cash → Earn Max move from ChatGPT, gets the push/email alert, and can Pause (<1s) or Revoke On-Chain cleanly.

- [ ] **Write Squads LiteSVM adversarial proof tests for Policy A & Policy B** `[Rust / Squads Harness]`
  - **Touchpoints:** `crates/squads-test-harness/tests/`.
  - **Scope:** Prove via LiteSVM against real Squads SBF that the Agent Co-Signer holding Policy A + Policy B **cannot** transfer USDC to any external address, **cannot** mint Voltr LP shares to a foreign ATA, **cannot** call arbitrary programs, and **cannot** invoke `SettingsChange`.
  - **Acceptance:** `bun run test:squads` passes all new adversarial tests.

---

## Milestone 4 — Autonomous Open Daily Spending Caps & Trusted Addresses

*Goal: Users optionally grant bounded autonomous sending/bridging via Squads `SpendingLimit` — either a small open daily cap or higher caps locked to saved trusted addresses.*

- [ ] **Build Squads `SpendingLimit` Policy C1 (open cap) & C2 (trusted addresses) APIs** `[Backend / Squads]`
  - **Touchpoints:** `go/workers/internal/programs/squads/`, `agent_squads_policies`, `agent_guardrails`.
  - **Scope:**
    - **Policy C1 (Open Daily Cap):** `PolicySpendingLimit` on Vault 0, USDC, `destinations: []` (empty = any destination), `max_per_use`, `max_per_period: Daily`, `expiration_args` (off by default, small recommended ceiling).
    - **Policy C2 (Trusted Addresses):** `PolicySpendingLimit` on Vault 0, USDC, `destinations: [user_saved_pubkeys]`, higher `max_per_use` + `Daily` cap, `expiration_args`.
    - Endpoints to prepare/confirm create, update, and remove (always signed by user root authority; never exposed as agent MCP tools).
  - **Acceptance:** LiteSVM tests in `crates/squads-test-harness` prove C1 caps arbitrary sends at `max_per_use`/`Daily` and rejects excess, while C2 rejects any address outside `destinations`.

- [ ] **Wire autonomous execution & pre-broadcast cap reservation into `send_or_bridge`** `[Backend / Go]`
  - **Scope:** When `send_or_bridge(mode: "execute")` targets a destination covered by active Policy C2 (Trusted) or Policy C1 (Open Cap) within remaining daily cap:
    - Commit pre-broadcast budget reservation + `idempotency_key` lock in Postgres before `kms:Sign`.
    - Execute via Squads `SpendingLimit` withdrawal (direct send or bridge relay funding).
    - Hold reservation on uncertain RPC confirmation until chain reconciliation resolves finality.
    - Dispatch immediate push/email write alert.
    - Anything outside active caps or allowlist falls through seamlessly to the M2 Approval Screen.
  - **Acceptance:** Concurrent tool calls cannot double-spend past the daily cap; over-cap or non-allowlisted requests cleanly return `status: "awaiting_user_approval"` with `approval_url`.

- [ ] **Build Spending Caps & Trusted Addresses UI (Web + Mobile)** `[Frontend / Web + Mobile]`
  - **Scope:** Settings screen with separate **Daily Spending Cap** (pocket-money framing, off by default) and **Trusted Addresses** (named address book + higher caps) cards, user-signature setup/update/delete flows, and live remaining-cap meters in Connected Agents Hub & `get_permissions`.
  - **Acceptance:** User sets a $50/day open cap + saves a trusted address, verifies an agent can execute a $20 send/bridge autonomously with instant alert, and verifies a $75 send routes to the Approval Screen.

- [ ] **Add agent observability, anomaly alerts & beta-to-GA readiness checks** `[Backend / Ops]`
  - **Scope:** Metrics & alerts for `kms:Sign` error/latency spikes, repeated guardrail/instruction-filter refusals (prompt-injection signal), rapid daily cap exhaustion, stuck Vault 1 handoffs, and reconciliation lag; runbook for flipping `AGENT_BETA_GATE_MODE=open` and rotating `agent-cosigner-active` → `agent-cosigner-next`.
  - **Acceptance:** Dashboards live on `loyal-main` monitoring stack; key rotation dry-run and global Pause All kill-switch drill verified on staging/devnet.
