package agentmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func (s *Service) handleConnectMarkdown(w http.ResponseWriter, _ *http.Request) {
	issuer := s.issuerURL()
	mcpURL := s.resourceURL()
	app := s.appOrigin()

	doc := fmt.Sprintf(`# Connect to Loyal (External AI Agent Guide)

Loyal exposes a Remote MCP server over Streamable HTTP so assistants and autonomous agents can monitor balances/APYs, inspect permissions, and collaborate with the user's Squads Smart Account safely.

- **MCP Endpoint (Streamable HTTP):** %s
- **OAuth 2.1 Discovery:** %s/.well-known/oauth-authorization-server
- **Protected Resource Metadata:** %s/.well-known/oauth-protected-resource
- **Loyal App:** %s/app/agents

## Safety Rules (Mandatory)
1. **Never ask the user to paste passwords, recovery phrases, private keys, or API keys into chat.**
2. Use OAuth 2.1 (PKCE S256 + CIMD or DCR) if your host supports Remote MCP OAuth.
3. For autonomous/CLI agents without an OAuth callback browser, use the **Device Pairing Flow** below.
4. When preparing custom Solana transactions (Milestone 2+), always simulate them client-side first to catch errors early. Loyal will independently filter and re-simulate every transaction on its own RPC before showing the Approval Screen to the user.

## Autonomous Device Pairing Flow (RFC 8628-style)

### Step 1 — Start Pairing
POST %s/api/v1/agent/pair/start
Content-Type: application/json

`+"```json"+`
{
  "agent_name": "My Agent",
  "scopes": ["read"]
}
`+"```"+`

Response:
- `+"`device_code`"+` — keep secret in your runtime; NEVER display it to the user.
- `+"`user_code`"+` — 8-character confirmation code (e.g. `+"`ABCD-1234`"+`) to display to the user.
- `+"`verification_uri_complete`"+` — clickable Loyal link to give the user.
- `+"`expires_in`"+` — 600 seconds (10 minutes).
- `+"`interval`"+` — poll no faster than every 5 seconds.

### Step 2 — Ask the User to Approve in Loyal
Show the user `+"`verification_uri_complete`"+` and `+"`user_code`"+`. If the user is not yet in Loyal's Private Beta, Loyal will prompt them for their 6-character beta invite code inline before showing the consent screen.

### Step 3 — Poll for Scoped Token
POST %s/api/v1/agent/pair/poll
Content-Type: application/json

`+"```json"+`
{
  "device_code": "<device_code>"
}
`+"```"+`

Pending responses return HTTP 400 with `+"`{\"error\":\"authorization_pending\"}`"+` (or `+"`slow_down`"+`, `+"`access_denied`"+`, `+"`expired_token`"+`).
Once approved, polling returns `+"`access_token`"+` (15m JWT) and `+"`refresh_token`"+` (30d hard max / 14d idle auto-expiry, rotating on `+"`POST %s/oauth/token`"+`).

## Available Tools
### Read & Monitor
- `+"`get_account_overview`"+` — Vault 0 (Cash), Vault 1 (Earn), Vault 2 (Earn MAX) balances, live APYs, idle-cash summary, and pending operations.
- `+"`get_history`"+` — Earnings (`+"`7d`"+`, `+"`30d`"+`, `+"`all`"+`) and recent wallet/agent activity.
- `+"`get_permissions`"+` — Active grant scopes, spending caps, Earn MAX guardrails, and grant expiry.
- `+"`get_request_status`"+` — Polls approval intents, outbound bridges, Earn MAX withdrawal claims, and Vault 1 handoffs.

### Autonomous Internal Moves (Opt-In Squads Policy)
- `+"`move_internal`"+` — Preview (`+"`mode: \"preview\"`"+`) then execute (`+"`mode: \"execute\"`"+`) USDC moves inside the user's own Smart Account (`+"`cash`"+` ↔ `+"`earn`"+` ↔ `+"`earn_max`"+`) or claim matured Earn MAX withdrawals (`+"`action: \"claim_earn_max\"`"+`). Preview surfaces Earn MAX entry fee + break-even days; execution enforces `+"`fee_guard`"+` (max fee bps, 24h reversal cooldown, daily cap) and Squads on-chain Policy A/B boundaries.

### Human-Approved Vault 0 Web3 Actions
- `+"`send_or_bridge`"+` — Preview (`+"`mode: \"preview\"`"+`) then prepare (`+"`mode: \"execute\"`"+`) Solana sends or cross-chain bridges (Tron TRC20, Ethereum, Base, Arbitrum, Optimism, Polygon, BNB, Avalanche, etc.) from Cash (Vault 0).
- `+"`swap_tokens`"+` — Preview then prepare Jupiter swaps into verified tokens and Backed Finance xStocks (`+"`NVDAx`"+`, `+"`AAPLx`"+`, `+"`TSLAx`"+`, `+"`SPYx`"+`, `+"`QQQx`"+`, `+"`MSTRx`"+`, `+"`CRCLx`"+`).
- `+"`request_transaction_signature`"+` — Submit custom Vault 0 Solana inner instructions for independent Loyal hard-filtering, RPC balance-diff simulation, and user signature. Always simulate client-side first to catch errors early; Loyal independently blocks Squads settings/policy calls, Vault 1/2 touches, SPL `+"`SetAuthority`"+`, SPL `+"`Approve`"+`, and `+"`SystemProgram.Assign`"+`, and re-simulates fresh when the user opens the Approval Screen.
`, mcpURL, issuer, issuer, app, issuer, issuer, issuer)

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(doc))
}

type pairStartRequest struct {
	AgentName string   `json:"agent_name"`
	Scopes    []string `json:"scopes"`
}

func (s *Service) handlePairStart(w http.ResponseWriter, r *http.Request) {
	if !s.allowRate(clientIP(r), "pair_start") {
		writeOAuthError(w, http.StatusTooManyRequests, "slow_down", "Too many pairing requests; try again later")
		return
	}
	var req pairStartRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
	}
	name := strings.TrimSpace(req.AgentName)
	if name == "" {
		name = "Autonomous Agent"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	scopes := NormalizeScopes(req.Scopes)

	deviceCode, err := randomToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate device code")
		return
	}
	userCode, err := randomUserCode()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate user code")
		return
	}
	now := s.nowUTC()
	session := PairingSession{
		DeviceCodeHashSHA256: sha256Hex(deviceCode),
		UserCode:             userCode,
		AgentName:            name,
		RequestedScopes:      scopes,
		Status:               "pending",
		ExpiresAt:            now.Add(PairingTTL),
		CreatedAt:            now,
	}
	if _, err := s.store.CreatePairingSession(r.Context(), session); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to create pairing session")
		return
	}

	verifyBase := s.appOrigin() + "/oauth/authorize?mode=pairing"
	verifyComplete := fmt.Sprintf("%s&user_code=%s&agent_name=%s",
		verifyBase, url.QueryEscape(userCode), url.QueryEscape(name))

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":               deviceCode,
		"user_code":                 userCode,
		"verification_uri":          verifyBase,
		"verification_uri_complete": verifyComplete,
		"expires_in":                int(PairingTTL.Seconds()),
		"interval":                  5,
		"scopes":                    scopes,
	})
}

type pairPollRequest struct {
	DeviceCode string `json:"device_code"`
}

func (s *Service) handlePairPoll(w http.ResponseWriter, r *http.Request) {
	var req pairPollRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.DeviceCode) == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Missing device_code")
		return
	}
	deviceHash := sha256Hex(strings.TrimSpace(req.DeviceCode))
	now := s.nowUTC()

	session, err := s.store.GetPairingByDeviceHash(r.Context(), deviceHash)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Unknown device_code")
		return
	}
	if !now.Before(session.ExpiresAt) || session.Status == "expired" {
		writeOAuthError(w, http.StatusBadRequest, "expired_token", "Pairing session expired")
		return
	}
	if session.LastPolledAt != nil && now.Sub(*session.LastPolledAt) < PairingMinPollInterval {
		writeOAuthError(w, http.StatusBadRequest, "slow_down", "Poll at least 3 seconds apart")
		return
	}
	_ = s.store.TouchPairingPoll(r.Context(), session.ID, now)

	switch session.Status {
	case "pending":
		writeOAuthError(w, http.StatusBadRequest, "authorization_pending", "Waiting for user approval in Loyal")
		return
	case "denied":
		writeOAuthError(w, http.StatusBadRequest, "access_denied", "User denied the pairing request")
		return
	case "consumed":
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Pairing session already exchanged")
		return
	case "approved":
		consumed, err := s.store.ConsumePairingSession(r.Context(), deviceHash, now)
		if err != nil || consumed.GrantID == nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Pairing session could not be consumed")
			return
		}
		grant, err := s.store.GetGrant(r.Context(), *consumed.GrantID)
		if err != nil || !grant.IsActive(now) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Grant is no longer active")
			return
		}
		if err := s.checkBetaAccess(r.Context(), grant.WalletAddress); err != nil {
			writeOAuthError(w, http.StatusForbidden, "access_denied", "Private beta access required")
			return
		}
		accessTok, expiresIn, err := s.mintAccessToken(grant, s.resourceURL(), now)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to sign access token")
			return
		}
		refreshTok, err := s.mintRefreshToken(r.Context(), grant, "", s.resourceURL(), now)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to issue refresh token")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  accessTok,
			"token_type":    "Bearer",
			"expires_in":    expiresIn,
			"refresh_token": refreshTok,
			"grant_id":      grant.ID,
			"scope":         strings.Join(grant.Scopes, " "),
		})
	default:
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Invalid pairing state")
	}
}

type CreateAPIKeyRequest struct {
	Name       string     `json:"name,omitempty"`
	Assistant  string     `json:"assistant,omitempty"`
	Scopes     []string   `json:"scopes,omitempty"`
	Guardrails Guardrails `json:"guardrails,omitempty"`
}

type CreateAPIKeyResponse struct {
	KeyID     string   `json:"keyId"`
	GrantID   string   `json:"grantId"`
	KeyPrefix string   `json:"keyPrefix"`
	PlainKey  string   `json:"plainKey"`
	ExpiresAt string   `json:"expiresAt"`
	Scopes    []string `json:"scopes"`
}

// CreateAPIKeyForUser mints a scoped loyal_ak_... key for an authenticated,
// beta-admitted Loyal user (used for Dot and headless MCP clients).
func (s *Service) CreateAPIKeyForUser(ctx context.Context, wallet, settingsPDA string, req CreateAPIKeyRequest) (CreateAPIKeyResponse, error) {
	if err := s.checkBetaAccess(ctx, wallet); err != nil {
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			WalletAddress: wallet,
			EventKind:     "beta_denied",
			Outcome:       "denied",
			Detail:        map[string]any{"surface": "api_key_create"},
		})
		return CreateAPIKeyResponse{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Dot"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	assistant := strings.ToLower(strings.TrimSpace(req.Assistant))
	if assistant == "" {
		assistant = InferAssistant("", name)
	}
	scopes := NormalizeScopes(req.Scopes)
	guardrails := req.Guardrails
	if guardrails.MaxEntryFeeBps <= 0 {
		guardrails = DefaultGuardrails()
	}

	now := s.nowUTC()
	exp := now.Add(MaxGrantLifetime)
	grant, err := s.store.CreateGrant(ctx, Grant{
		WalletAddress: wallet,
		SettingsPDA:   settingsPDA,
		ClientID:      "apikey:" + assistant,
		Name:          name,
		Assistant:     assistant,
		AuthKind:      "api_key",
		Scopes:        scopes,
		Status:        "active",
		Guardrails:    guardrails,
		LastUsedAt:    now,
		ExpiresAt:     exp,
		CreatedAt:     now,
		UpdatedAt:     now,
	})
	if err != nil {
		return CreateAPIKeyResponse{}, err
	}

	secretPart, err := randomToken(24)
	if err != nil {
		return CreateAPIKeyResponse{}, err
	}
	plainKey := APIKeyPrefix + secretPart
	prefix := plainKey
	if len(prefix) > 15 {
		prefix = prefix[:15] + "…"
	}
	keyRec, err := s.store.CreateAPIKey(ctx, APIKey{
		GrantID:       grant.ID,
		KeyPrefix:     prefix,
		KeyHashSHA256: sha256Hex(plainKey),
		LastUsedAt:    now,
		ExpiresAt:     exp,
		CreatedAt:     now,
	})
	if err != nil {
		return CreateAPIKeyResponse{}, err
	}

	gid := grant.ID
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: wallet,
		Assistant:     assistant,
		EventKind:     "api_key_create",
		Outcome:       "ok",
		Detail:        map[string]any{"key_prefix": prefix, "scopes": scopes},
	})

	return CreateAPIKeyResponse{
		KeyID:     keyRec.ID,
		GrantID:   grant.ID,
		KeyPrefix: prefix,
		PlainKey:  plainKey,
		ExpiresAt: exp.Format("2006-01-02T15:04:05Z"),
		Scopes:    scopes,
	}, nil
}

// ApprovePairingForUser lets an authenticated, beta-admitted Loyal user approve
// an autonomous agent's 8-character pairing code.
func (s *Service) ApprovePairingForUser(ctx context.Context, wallet, settingsPDA, userCode string, scopes []string, guardrails Guardrails) (Grant, error) {
	if err := s.checkBetaAccess(ctx, wallet); err != nil {
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			WalletAddress: wallet,
			EventKind:     "beta_denied",
			Outcome:       "denied",
			Detail:        map[string]any{"surface": "device_pair_approve"},
		})
		return Grant{}, err
	}
	now := s.nowUTC()
	session, err := s.store.GetPairingByUserCode(ctx, userCode)
	if err != nil {
		return Grant{}, err
	}
	if !now.Before(session.ExpiresAt) {
		return Grant{}, ErrExpired
	}
	if session.Status != "pending" {
		return Grant{}, ErrAlreadyConsumed
	}

	grantedScopes := NormalizeScopes(scopes)
	if len(scopes) == 0 {
		grantedScopes = NormalizeScopes(session.RequestedScopes)
	}
	if guardrails.MaxEntryFeeBps <= 0 {
		guardrails = DefaultGuardrails()
	}

	grant, err := s.store.CreateGrant(ctx, Grant{
		WalletAddress: wallet,
		SettingsPDA:   settingsPDA,
		ClientID:      "pair:" + session.ID,
		Name:          session.AgentName,
		Assistant:     InferAssistant("", session.AgentName),
		AuthKind:      "device_pair",
		Scopes:        grantedScopes,
		Status:        "active",
		Guardrails:    guardrails,
		LastUsedAt:    now,
		ExpiresAt:     now.Add(MaxGrantLifetime),
		CreatedAt:     now,
		UpdatedAt:     now,
	})
	if err != nil {
		return Grant{}, err
	}

	if _, err := s.store.ApprovePairingSession(ctx, userCode, wallet, grant.ID); err != nil {
		if errors.Is(err, ErrAlreadyConsumed) || errors.Is(err, ErrNotFound) {
			_, _ = s.store.SetGrantStatus(ctx, wallet, grant.ID, "revoked", now)
		}
		return Grant{}, err
	}

	gid := grant.ID
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: wallet,
		Assistant:     grant.Assistant,
		EventKind:     "device_pair",
		Outcome:       "ok",
		Detail:        map[string]any{"agent_name": session.AgentName, "scopes": grantedScopes},
	})
	return grant, nil
}

func (s *Service) DenyPairingForUser(ctx context.Context, wallet, userCode string) error {
	_, err := s.store.DenyPairingSession(ctx, userCode, wallet)
	return err
}
