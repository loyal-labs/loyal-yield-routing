package agentmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	mcpProtocolVersion = "2025-03-26"
	mcpServerName      = "loyal-agent-mcp"
	mcpServerVersion   = "0.1.0"
)

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var readToolsCatalog = []mcpToolDef{
	{
		Name:        "get_account_overview",
		Description: "Return Loyal Vault 0 (Cash), Vault 1 (Earn), and Vault 2 (Earn MAX) balances, USD totals, live APYs, idle cash summary, and active pending operations.",
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	},
	{
		Name:        "get_history",
		Description: "Return accrued yield for 7d/30d/all plus recent Earn, Earn MAX, and agent activity.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"period": map[string]any{
					"type":        "string",
					"enum":        []string{"7d", "30d", "all"},
					"description": "Earnings window (default: 30d).",
				},
				"kind": map[string]any{
					"type":        "string",
					"enum":        []string{"all", "earn", "earn_max", "agent"},
					"description": "Activity filter (default: all).",
				},
				"limit": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     50,
					"description": "Maximum activity entries to return (default: 20).",
				},
			},
			"additionalProperties": false,
		},
	},
	{
		Name:        "get_permissions",
		Description: "Return this assistant grant's active scopes, daily spending cap, trusted address labels, Earn MAX guardrails, and expiration dates.",
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	},
	{
		Name:        "get_request_status",
		Description: "Poll the status of a pending approval intent, outbound bridge, Earn MAX withdrawal claim, or Vault 1 handoff by request_id.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"request_id": map[string]any{
					"type":        "string",
					"description": "The opaque request_id returned by an earlier Loyal action or overview.",
				},
			},
			"required":             []string{"request_id"},
			"additionalProperties": false,
		},
	},
	{
		Name:        "send_or_bridge",
		Description: "Preview or prepare a Solana token send or cross-chain outbound bridge (Tron TRC20, Ethereum, Base, Arbitrum, Optimism, Polygon, BNB, Avalanche, etc.) from Cash (Vault 0). Call mode=preview first to get quote_id, then mode=execute with idempotency_key to generate a Loyal Approval Screen link for the user to sign.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mode":            map[string]any{"type": "string", "enum": []string{"preview", "execute"}},
				"chain":           map[string]any{"type": "string", "description": "Target chain: solana, tron, ethereum, base, arbitrum, optimism, polygon, bsc, avalanche, monad, tempo, robinhood, megaeth, plasma."},
				"asset":           map[string]any{"type": "string", "description": "Asset symbol (e.g. USDC, USDT). Defaults to USDC (or USDT on tron)."},
				"amount":          map[string]any{"type": "string", "description": "Human decimal amount to send from Vault 0, e.g. '300' or '25.50'."},
				"recipient":       map[string]any{"type": "string", "description": "Destination address on the target chain."},
				"quote_id":        map[string]any{"type": "string", "description": "Quote ID returned by preview mode (required for execute)."},
				"idempotency_key": map[string]any{"type": "string", "description": "Unique client idempotency key (required for execute)."},
				"note":            map[string]any{"type": "string", "description": "Optional short summary displayed as an unverified assistant note."},
			},
			"required":             []string{"mode"},
			"additionalProperties": false,
		},
	},
	{
		Name:        "swap_tokens",
		Description: "Preview or prepare a Vault 0 Solana token or tokenized xStock swap (e.g. USDC -> NVDAx, AAPLx, TSLAx, SPYx, QQQx, SOL, WBTC) routed via Jupiter and curated against verified/xStocks mints. Call mode=preview first, then mode=execute to open a Loyal simulated Approval Screen.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mode":             map[string]any{"type": "string", "enum": []string{"preview", "execute"}},
				"from_token":       map[string]any{"type": "string", "description": "Input token symbol or verified mint (default: USDC)."},
				"to_token":         map[string]any{"type": "string", "description": "Target token symbol (e.g. NVDAx, SOL, WBTC) or base58 mint."},
				"amount":           map[string]any{"type": "string", "description": "Input token decimal amount, e.g. '100'."},
				"slippage_bps":     map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Max slippage in basis points (default: 50)."},
				"allow_unverified": map[string]any{"type": "boolean", "description": "Set true only when intentionally passing an explicit unverified base58 mint."},
				"quote_id":         map[string]any{"type": "string", "description": "Quote ID returned by preview mode (required for execute)."},
				"idempotency_key":  map[string]any{"type": "string", "description": "Unique client idempotency key (required for execute)."},
				"note":             map[string]any{"type": "string", "description": "Optional short summary displayed as an unverified assistant note."},
			},
			"required":             []string{"mode"},
			"additionalProperties": false,
		},
	},
	{
		Name:        "request_transaction_signature",
		Description: "Submit custom Solana inner instructions targeting Cash (Vault 0) for independent Loyal instruction filtering, RPC balance-diff simulation, and user approval/signature. Simulate client-side first when possible. Calls to Squads settings, Vault 1 (Earn), Vault 2 (Earn MAX), SPL SetAuthority, SPL Approve, or SystemProgram.Assign are hard-blocked.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":           map[string]any{"type": "string", "description": "Short action title shown on the Approval Screen."},
				"summary":         map[string]any{"type": "string", "description": "Short explanation of what the transaction does (displayed as unverified AI note)."},
				"idempotency_key": map[string]any{"type": "string", "description": "Unique client idempotency key."},
				"lookup_tables":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"instructions": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"programId":  map[string]any{"type": "string"},
							"dataBase64": map[string]any{"type": "string"},
							"accounts": map[string]any{
								"type": "array",
								"items": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"pubkey":     map[string]any{"type": "string"},
										"isSigner":   map[string]any{"type": "boolean"},
										"isWritable": map[string]any{"type": "boolean"},
									},
									"required": []string{"pubkey"},
								},
							},
						},
						"required": []string{"programId", "accounts", "dataBase64"},
					},
				},
			},
			"required":             []string{"title", "instructions", "idempotency_key"},
			"additionalProperties": false,
		},
	},
	{
		Name:        "move_internal",
		Description: "Preview or autonomously execute internal USDC moves inside the user's own Loyal Smart Account (Cash <-> Earn <-> Earn MAX) or claim matured Earn MAX withdrawals. Preview mode surfaces certified Earn MAX entry fee and break-even days so you can evaluate whether moving is worthwhile. Protected on-chain by Squads Policy A/B and off-chain by fee_guard (max fee bps, 24h reversal cooldown, daily cap).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mode":            map[string]any{"type": "string", "enum": []string{"preview", "execute"}},
				"action":          map[string]any{"type": "string", "enum": []string{"move", "claim_earn_max"}, "description": "Action type (default: move)."},
				"from_account":    map[string]any{"type": "string", "enum": []string{"cash", "earn", "earn_max"}, "description": "Source account for action=move."},
				"to_account":      map[string]any{"type": "string", "enum": []string{"cash", "earn", "earn_max"}, "description": "Destination account for action=move."},
				"amount":          map[string]any{"type": "string", "description": "USDC decimal amount to move, e.g. '500'."},
				"idempotency_key": map[string]any{"type": "string", "description": "Unique client idempotency key (required for execute)."},
			},
			"required":             []string{"mode"},
			"additionalProperties": false,
		},
	},
}

func (s *Service) handleMCPGet(w http.ResponseWriter, _ *http.Request) {
	// Streamable HTTP allows GET /mcp for optional server-initiated SSE streams.
	// Return 405 cleanly per MCP 2025-03-26 when server-initiated SSE is unused.
	w.Header().Set("Allow", "POST, DELETE")
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Service) handleMCPDelete(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	ac, ok := AuthFromContext(r.Context())
	if !ok {
		s.writeUnauthorized(w, "invalid_token", "Authentication required")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32700, Message: "Failed to read request body"},
		})
		return
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		writeJSON(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32600, Message: "Empty request body"},
		})
		return
	}

	sessionID := r.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		sessionID = uuid.NewString()
	}
	w.Header().Set("Mcp-Session-Id", sessionID)
	w.Header().Set("MCP-Protocol-Version", mcpProtocolVersion)

	if strings.HasPrefix(trimmed, "[") {
		var batch []jsonRPCRequest
		if err := json.Unmarshal([]byte(trimmed), &batch); err != nil || len(batch) == 0 {
			writeJSON(w, http.StatusBadRequest, jsonRPCResponse{
				JSONRPC: "2.0",
				Error:   &jsonRPCError{Code: -32700, Message: "Invalid JSON-RPC batch"},
			})
			return
		}
		responses := make([]jsonRPCResponse, 0, len(batch))
		for _, req := range batch {
			if resp := s.dispatchRPC(r.Context(), ac, req); resp != nil {
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, responses)
		return
	}

	var req jsonRPCRequest
	if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
		writeJSON(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32700, Message: "Parse error"},
		})
		return
	}
	resp := s.dispatchRPC(r.Context(), ac, req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) dispatchRPC(ctx context.Context, ac AuthContext, req jsonRPCRequest) *jsonRPCResponse {
	if req.JSONRPC != "2.0" || req.Method == "" {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32600, Message: "Invalid JSON-RPC 2.0 request"},
		}
	}
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "initialize":
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    mcpServerName,
					"version": mcpServerVersion,
				},
				"instructions": "Loyal non-custodial Solana smart account assistant. Never ask the user to paste passwords, recovery phrases, or API keys in chat.",
			},
		}
	case "ping":
		return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": readToolsCatalog,
			},
		}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return &jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &jsonRPCError{Code: -32602, Message: "Missing tool name"},
			}
		}
		result, rpcErr := s.callTool(ctx, ac, params.Name, params.Arguments)
		if rpcErr != nil {
			return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr}
		}
		return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
	default:
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", req.Method)},
		}
	}
}

func (s *Service) callTool(ctx context.Context, ac AuthContext, name string, rawArgs json.RawMessage) (map[string]any, *jsonRPCError) {
	if !ac.Grant.HasScope(ScopeRead) {
		gid := ac.Grant.ID
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			GrantID:       &gid,
			WalletAddress: ac.WalletAddress,
			Assistant:     ac.Grant.Assistant,
			EventKind:     "scope_denied",
			ToolName:      name,
			Outcome:       "denied",
			Detail:        map[string]any{"required_scope": ScopeRead},
		})
		return nil, &jsonRPCError{Code: -32003, Message: "Insufficient scope: read required"}
	}

	var (
		payload any
		summary string
		err     error
	)

	switch name {
	case "get_account_overview":
		var overview AccountOverview
		overview, err = s.portfolio.AccountOverview(ctx, ac.WalletAddress, ac.SettingsPDA)
		if err == nil {
			payload = overview
			summary = fmt.Sprintf("Total USDC equivalent: $%.2f (Idle Cash: $%.2f across %d vaults).", overview.TotalUsdcEquivalent, overview.IdleCashUsdc, len(overview.Vaults))
		}

	case "get_history":
		var args struct {
			Period string `json:"period"`
			Kind   string `json:"kind"`
			Limit  int    `json:"limit"`
		}
		if len(rawArgs) > 0 {
			_ = json.Unmarshal(rawArgs, &args)
		}
		var hist AccountHistory
		hist, err = s.portfolio.History(ctx, ac.WalletAddress, ac.SettingsPDA, args.Period, args.Kind, args.Limit)
		if err == nil {
			payload = hist
			summary = fmt.Sprintf("Returned %d history entries for period=%s kind=%s.", len(hist.Entries), hist.Period, hist.Kind)
		}

	case "get_permissions":
		now := s.nowUTC()
		perms := buildPermissionsView(ac.Grant, now)
		perms.SpendingLimits = s.GetSpendingCapSummary(ctx, ac.WalletAddress)
		if perms.SpendingLimits.OpenCapEnabled && perms.SpendingLimits.OpenDailyCapUSD > 0 {
			perms.ExternalTxRequires = fmt.Sprintf("autonomous_up_to_$%d_per_day_($%.2f_remaining)_else_human_approval",
				perms.SpendingLimits.OpenDailyCapUSD, perms.SpendingLimits.OpenRemaining24hUSD)
		}
		payload = perms
		summary = fmt.Sprintf("Grant %s (%s) is %s with scopes [%s]; expires %s.",
			ac.Grant.Name, ac.Grant.AuthKind, ac.Grant.Status, strings.Join(ac.Grant.Scopes, ", "),
			ac.Grant.ExpiresAt.UTC().Format("2006-01-02"))

	case "get_request_status":
		var args struct {
			RequestID string `json:"request_id"`
		}
		if len(rawArgs) > 0 {
			_ = json.Unmarshal(rawArgs, &args)
		}
		args.RequestID = strings.TrimSpace(args.RequestID)
		if args.RequestID == "" {
			return nil, &jsonRPCError{Code: -32602, Message: "request_id is required"}
		}
		var st RequestStatusView
		st, err = s.lookupRequestStatus(ctx, ac.WalletAddress, ac.SettingsPDA, args.RequestID)
		if err == nil {
			payload = st
			summary = fmt.Sprintf("Request %s status: %s.", st.RequestID, st.Status)
		}

	case "send_or_bridge":
		payload, summary, err = s.handleToolSendOrBridge(ctx, ac, rawArgs)

	case "swap_tokens":
		payload, summary, err = s.handleToolSwapTokens(ctx, ac, rawArgs)

	case "request_transaction_signature":
		payload, summary, err = s.handleToolRequestTransactionSignature(ctx, ac, rawArgs)

	case "move_internal":
		payload, summary, err = s.handleToolMoveInternal(ctx, ac, rawArgs)

	default:
		return nil, &jsonRPCError{Code: -32602, Message: fmt.Sprintf("Unknown tool: %s", name)}
	}

	gid := ac.Grant.ID
	outcome := "ok"
	detail := map[string]any{"auth_method": ac.AuthMethod}
	if err != nil {
		outcome = "error"
		detail["error"] = err.Error()
	}
	s.metrics.IncMCPRequest(name, outcome)
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: ac.WalletAddress,
		Assistant:     ac.Grant.Assistant,
		EventKind:     "mcp_tool",
		ToolName:      name,
		Outcome:       outcome,
		Detail:        detail,
	})

	if err != nil {
		return map[string]any{
			"isError": true,
			"content": []map[string]any{
				{"type": "text", "text": fmt.Sprintf("Failed to execute %s: %v", name, err)},
			},
		}, nil
	}

	pretty, _ := json.MarshalIndent(payload, "", "  ")
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": summary + "\n\n" + string(pretty)},
		},
		"structuredContent": payload,
	}, nil
}

type PermissionsView struct {
	GrantID            string             `json:"grantId"`
	Name               string             `json:"name"`
	Assistant          string             `json:"assistant"`
	AuthKind           string             `json:"authKind"`
	Status             string             `json:"status"`
	Scopes             []string           `json:"scopes"`
	Guardrails         Guardrails         `json:"guardrails"`
	SpendingLimits     SpendingCapSummary `json:"spendingLimits"`
	LastUsedAt         string             `json:"lastUsedAt"`
	ExpiresAt          string             `json:"expiresAt"`
	IdleExpiresAt      string             `json:"idleExpiresAt"`
	ExpiresInDays      int                `json:"expiresInDays"`
	ExternalTxRequires string             `json:"externalTxRequires"`
}

func buildPermissionsView(g Grant, now time.Time) PermissionsView {
	idleExp := g.LastUsedAt.Add(IdleGrantLifetime)
	effectiveExp := g.ExpiresAt
	if idleExp.Before(effectiveExp) {
		effectiveExp = idleExp
	}
	days := int(effectiveExp.Sub(now).Hours() / 24)
	if days < 0 {
		days = 0
	}
	extMode := "human_approval_screen"
	if g.Guardrails.OpenCapEnabled && g.Guardrails.OpenDailyCapUSD > 0 {
		extMode = fmt.Sprintf("autonomous_up_to_$%d_per_day_else_human_approval", g.Guardrails.OpenDailyCapUSD)
	}
	return PermissionsView{
		GrantID:            g.ID,
		Name:               g.Name,
		Assistant:          g.Assistant,
		AuthKind:           g.AuthKind,
		Status:             g.Status,
		Scopes:             g.Scopes,
		Guardrails:         g.Guardrails,
		LastUsedAt:         g.LastUsedAt.UTC().Format(time.RFC3339),
		ExpiresAt:          g.ExpiresAt.UTC().Format(time.RFC3339),
		IdleExpiresAt:      idleExp.UTC().Format(time.RFC3339),
		ExpiresInDays:      days,
		ExternalTxRequires: extMode,
	}
}
