package webapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/jwt"
)

type testAgentTokenSealer struct{ s *jwt.HS256 }

func (t testAgentTokenSealer) Seal(payload []byte) string { return t.s.SealHS256(payload) }
func (t testAgentTokenSealer) Verify(raw, aud string, now time.Time) ([]byte, error) {
	return t.s.Keys().Verify(raw, jwt.Audience(aud), now)
}

func newTestAgentStack(t *testing.T, admitted bool) (http.Handler, *agentmcp.Service, string, func(bool)) {
	t.Helper()
	betaAllowed := admitted
	wallet := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()
	key := sha256.Sum256([]byte("test-signing-key-for-agent-routes-32bytes"))

	svc, err := agentmcp.NewService(agentmcp.Config{
		IssuerURL:   "https://mcp.askloyal.com",
		ResourceURL: "https://mcp.askloyal.com/mcp",
		AppOrigin:   "https://app.askloyal.com",
		TokenSealer: testAgentTokenSealer{s: jwt.NewHS256(key[:])},
		GateMode:    agentmcp.GateModeInviteOnly,
		BetaChecker: agentmcp.BetaCheckerFunc(func(_ context.Context, w string) (bool, error) {
			return betaAllowed && w == wallet.String(), nil
		}),
		Store:    agentmcp.NewMemoryStore(),
		CoSigner: agentmcp.NewReadOnlyCoSigner(solana.NewWallet().PublicKey(), "alias/agent-cosigner-active"),
	})
	if err != nil {
		t.Fatalf("new agentmcp service: %v", err)
	}

	r := chi.NewRouter()
	api := humachi.New(r, apiConfig())
	routes := newAgentRoutes(nil, svc)
	routes.principal = func(_ context.Context, in SessionInput) (Principal, error) {
		if in.Cookie == "" {
			return Principal{}, refuse(Unauthenticated, nil)
		}
		return Principal{Wallet: wallet, Settings: settings, SmartAccount: settings}, nil
	}
	routes.register(api)

	return r, svc, walletSessionCookie + "=test-session", func(v bool) { betaAllowed = v }
}

func TestAgentRoutesRequireAuthAndBetaAccess(t *testing.T) {
	handler, _, cookie, _ := newTestAgentStack(t, false)

	// Unauthenticated -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/agent/grants", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated grants want 401, got %d", rec.Code)
	}

	// Authenticated but not beta-admitted -> 403 on key create
	req = httptest.NewRequest(http.MethodPost, "/api/agent/keys", bytes.NewBufferString(`{"name":"Dot","assistant":"dot","scopes":["read"]}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("beta denied key create want 403, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestAgentRoutesKeyLifecyclePauseAllAndRevoke(t *testing.T) {
	handler, svc, cookie, _ := newTestAgentStack(t, true)
	mcpHandler := svc.Handler()

	// Empty list returns [] arrays, not null
	req := httptest.NewRequest(http.MethodGet, "/api/agent/grants", nil)
	req.Header.Set("Cookie", cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial grants want 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"grants":[]`) {
		t.Fatalf("expected empty JSON array for grants, got %s", rec.Body.String())
	}

	// Create Dot API key
	req = httptest.NewRequest(http.MethodPost, "/api/agent/keys", bytes.NewBufferString(`{"name":"Dot","assistant":"dot","scopes":["read"]}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var created agentmcp.CreateAPIKeyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created key: %v", err)
	}
	if !strings.HasPrefix(created.PlainKey, agentmcp.APIKeyPrefix) || created.GrantID == "" {
		t.Fatalf("unexpected key response: %+v", created)
	}

	// Key authenticates against live MCP endpoint
	mcpCall := func() int {
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Authorization", "Bearer "+created.PlainKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mcpHandler.ServeHTTP(w, r)
		return w.Code
	}
	if code := mcpCall(); code != http.StatusOK {
		t.Fatalf("active API key MCP call want 200, got %d", code)
	}

	// Pause-all immediately blocks MCP
	req = httptest.NewRequest(http.MethodPost, "/api/agent/grants/pause-all", nil)
	req.Header.Set("Cookie", cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause-all want 200, got %d", rec.Code)
	}
	if code := mcpCall(); code != http.StatusUnauthorized {
		t.Fatalf("paused API key MCP call want 401, got %d", code)
	}

	// Resume individual grant restores MCP access
	req = httptest.NewRequest(http.MethodPost, "/api/agent/grants/"+created.GrantID+"/resume", nil)
	req.Header.Set("Cookie", cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if code := mcpCall(); code != http.StatusOK {
		t.Fatalf("resumed API key MCP call want 200, got %d", code)
	}

	// Delete permanently revokes grant and API key
	req = httptest.NewRequest(http.MethodDelete, "/api/agent/grants/"+created.GrantID, nil)
	req.Header.Set("Cookie", cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke want 200, got %d", rec.Code)
	}
	if code := mcpCall(); code != http.StatusUnauthorized {
		t.Fatalf("revoked API key MCP call want 401, got %d", code)
	}
}

func TestAgentRoutesOAuthApproveAndDevicePairing(t *testing.T) {
	handler, svc, cookie, _ := newTestAgentStack(t, true)
	mcpHandler := svc.Handler()

	// 1) DCR client + OAuth approve -> /oauth/token exchange
	dcrReq := httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewBufferString(`{
		"client_name": "Claude",
		"redirect_uris": ["https://claude.ai/api/mcp/auth_callback"]
	}`))
	dcrReq.Header.Set("Content-Type", "application/json")
	dcrRec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(dcrRec, dcrReq)
	if dcrRec.Code != http.StatusCreated {
		t.Fatalf("DCR want 201, got %d (%s)", dcrRec.Code, dcrRec.Body.String())
	}
	var dcrResp struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(dcrRec.Body.Bytes(), &dcrResp)

	verifier := "super-secret-pkce-verifier-with-more-than-43-characters-12345"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	approveBody, _ := json.Marshal(agentmcp.OAuthApproveRequest{
		ClientID:            dcrResp.ClientID,
		RedirectURI:         "https://claude.ai/api/mcp/auth_callback",
		State:               "xyz-state",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Resource:            "https://mcp.askloyal.com/mcp",
		Scopes:              []string{"read"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/agent/oauth/approve", bytes.NewReader(approveBody))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("oauth approve want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var approveResp agentmcp.OAuthApproveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &approveResp)
	parsed, err := url.Parse(approveResp.RedirectURL)
	if err != nil {
		t.Fatalf("parse redirectUrl: %v", err)
	}
	if parsed.Query().Get("state") != "xyz-state" || parsed.Query().Get("code") == "" {
		t.Fatalf("unexpected redirectUrl: %s", approveResp.RedirectURL)
	}

	// Exchange code at /oauth/token
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {parsed.Query().Get("code")},
		"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
		"client_id":     {dcrResp.ClientID},
		"code_verifier": {verifier},
		"resource":      {"https://mcp.askloyal.com/mcp"},
	}
	tokReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token exchange want 200, got %d (%s)", tokRec.Code, tokRec.Body.String())
	}

	// 2) Autonomous Device Pairing: start -> lookup -> approve -> poll
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/pair/start", bytes.NewBufferString(`{"agent_name":"OpenClaw","scopes":["read"]}`))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("pair start want 200, got %d", startRec.Code)
	}
	var started struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &started)

	// Lookup via loyal-web
	lookupReq := httptest.NewRequest(http.MethodGet, "/api/agent/pair/"+started.UserCode, nil)
	lookupReq.Header.Set("Cookie", cookie)
	lookupRec := httptest.NewRecorder()
	handler.ServeHTTP(lookupRec, lookupReq)
	if lookupRec.Code != http.StatusOK {
		t.Fatalf("pair lookup want 200, got %d (%s)", lookupRec.Code, lookupRec.Body.String())
	}
	if !strings.Contains(lookupRec.Body.String(), `"agentName":"OpenClaw"`) {
		t.Fatalf("unexpected lookup body: %s", lookupRec.Body.String())
	}

	// Approve via loyal-web
	pairApproveBody, _ := json.Marshal(map[string]any{
		"userCode": started.UserCode,
		"scopes":   []string{"read"},
	})
	pairApproveReq := httptest.NewRequest(http.MethodPost, "/api/agent/pair/approve", bytes.NewReader(pairApproveBody))
	pairApproveReq.Header.Set("Cookie", cookie)
	pairApproveReq.Header.Set("Content-Type", "application/json")
	pairApproveRec := httptest.NewRecorder()
	handler.ServeHTTP(pairApproveRec, pairApproveReq)
	if pairApproveRec.Code != http.StatusOK {
		t.Fatalf("pair approve want 200, got %d (%s)", pairApproveRec.Code, pairApproveRec.Body.String())
	}

	// Poll succeeds and issues tokens
	pollReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/pair/poll", bytes.NewBufferString(`{"device_code":"`+started.DeviceCode+`"}`))
	pollReq.Header.Set("Content-Type", "application/json")
	pollRec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(pollRec, pollReq)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("pair poll want 200, got %d (%s)", pollRec.Code, pollRec.Body.String())
	}
	if !strings.Contains(pollRec.Body.String(), `"access_token"`) {
		t.Fatalf("missing access_token in pair poll response: %s", pollRec.Body.String())
	}

	// Verify deny route on a second session
	startReq2 := httptest.NewRequest(http.MethodPost, "/api/v1/agent/pair/start", bytes.NewBufferString(`{"agent_name":"Bot2","scopes":["read"]}`))
	startReq2.Header.Set("Content-Type", "application/json")
	startRec2 := httptest.NewRecorder()
	mcpHandler.ServeHTTP(startRec2, startReq2)
	var started2 struct {
		UserCode string `json:"user_code"`
	}
	_ = json.Unmarshal(startRec2.Body.Bytes(), &started2)

	denyReq := httptest.NewRequest(http.MethodPost, "/api/agent/pair/deny", bytes.NewBufferString(`{"userCode":"`+started2.UserCode+`"}`))
	denyReq.Header.Set("Cookie", cookie)
	denyReq.Header.Set("Content-Type", "application/json")
	denyRec := httptest.NewRecorder()
	handler.ServeHTTP(denyRec, denyReq)
	if denyRec.Code != http.StatusOK {
		t.Fatalf("pair deny want 200, got %d (%s)", denyRec.Code, denyRec.Body.String())
	}

	_ = time.Now()
}

func TestAgentRoutesApprovalIntentsAndMultiChannelAlerts(t *testing.T) {
	handler, svc, cookie, _ := newTestAgentStack(t, true)
	mcpHandler := svc.Handler()

	// Mint key with read + withdraw:approve
	req := httptest.NewRequest(http.MethodPost, "/api/agent/keys", bytes.NewBufferString(`{"name":"ChatGPT","assistant":"chatgpt","scopes":["read","withdraw:approve"]}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var created agentmcp.CreateAPIKeyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// Agent previews + executes a Solana USDC send via MCP
	recipient := solana.NewWallet().PublicKey().String()
	callMCP := func(args map[string]any) map[string]any {
		b, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": "send_or_bridge", "arguments": args},
		})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+created.PlainKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mcpHandler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("MCP HTTP %d: %s", w.Code, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out["result"].(map[string]any)["structuredContent"].(map[string]any)
	}

	prev := callMCP(map[string]any{"mode": "preview", "chain": "solana", "asset": "USDC", "amount": "50", "recipient": recipient})
	exec := callMCP(map[string]any{"mode": "execute", "quote_id": prev["quote_id"], "idempotency_key": "web-intent-1"})
	intentID := exec["request_id"].(string)

	// Human lists pending intents via loyal-web
	listReq := httptest.NewRequest(http.MethodGet, "/api/agent/intents?status=awaiting_user_approval", nil)
	listReq.Header.Set("Cookie", cookie)
	listRec := httptest.NewRecorder()
	handler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), intentID) {
		t.Fatalf("list intents want 200 with %s, got %d (%s)", intentID, listRec.Code, listRec.Body.String())
	}

	// Human inspects specific intent
	getReq := httptest.NewRequest(http.MethodGet, "/api/agent/intents/"+intentID, nil)
	getReq.Header.Set("Cookie", cookie)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"wrappedTxBase64"`) {
		t.Fatalf("inspect intent want 200, got %d (%s)", getRec.Code, getRec.Body.String())
	}

	// Human submits signed tx signature -> status transitions to completed
	subReq := httptest.NewRequest(http.MethodPost, "/api/agent/intents/"+intentID+"/submit", bytes.NewBufferString(`{"txSignature":"5xSignedTxHash111"}`))
	subReq.Header.Set("Cookie", cookie)
	subReq.Header.Set("Content-Type", "application/json")
	subRec := httptest.NewRecorder()
	handler.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK || !strings.Contains(subRec.Body.String(), `"status":"completed"`) {
		t.Fatalf("submit intent want 200 completed, got %d (%s)", subRec.Code, subRec.Body.String())
	}

	// Verify Resend email fallback fires when WalletPush is nil / has no mobile token
	var capturedEmail map[string]any
	emailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedEmail)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"em_123"}`))
	}))
	defer emailSrv.Close()

	dispatcher := NewAgentAlertDispatcher(nil, nil, AgentEmailConfig{
		ResendAPIKey: "re_test_123",
		APIURL:       emailSrv.URL,
		LookupEmail: func(_ context.Context, _ string) (string, error) {
			return "privy-web-user@example.com", nil
		},
	})
	channels := dispatcher.SendApprovalAlert(context.Background(), agentmcp.AlertPayload{
		WalletAddress:   "Wallet111",
		IntentID:        intentID,
		IdempotencyName: "test-alert",
		Title:           "ChatGPT requested approval",
		Body:            "Send 50 USDC — Review and sign in Loyal.",
		DeepLinkURL:     "https://app.askloyal.com/app/agent-approve/" + intentID,
	})
	if len(channels) != 2 || channels[0] != "chat_link" || channels[1] != "email" {
		t.Fatalf("expected [chat_link email], got %v", channels)
	}
	if capturedEmail == nil || capturedEmail["subject"] != "ChatGPT requested approval" {
		t.Fatalf("unexpected captured email payload: %+v", capturedEmail)
	}
}

func TestAgentRoutesPolicySetupConfirmGuardrailsAndRevoke(t *testing.T) {
	handler, _, cookie, _ := newTestAgentStack(t, true)

	// Prepare single-signature Policy A + Policy B setup
	prepReq := httptest.NewRequest(http.MethodPost, "/api/agent/policies/internal/prepare", nil)
	prepReq.Header.Set("Cookie", cookie)
	prepRec := httptest.NewRecorder()
	handler.ServeHTTP(prepRec, prepReq)
	if prepRec.Code != http.StatusOK {
		t.Fatalf("prepare internal policy want 200, got %d (%s)", prepRec.Code, prepRec.Body.String())
	}
	var prep agentmcp.PreparePolicyTxResponse
	_ = json.Unmarshal(prepRec.Body.Bytes(), &prep)
	if prep.UnsignedTxBase64 == "" || len(prep.Policies) != 2 {
		t.Fatalf("unexpected prepare policy response: %+v", prep)
	}

	// Confirm activation
	pdas := []string{prep.Policies[0].PolicyPDA, prep.Policies[1].PolicyPDA}
	confirmBody, _ := json.Marshal(map[string]any{"policyPdas": pdas, "txSignature": "5xPolicyCreateSig"})
	confReq := httptest.NewRequest(http.MethodPost, "/api/agent/policies/confirm", bytes.NewReader(confirmBody))
	confReq.Header.Set("Cookie", cookie)
	confReq.Header.Set("Content-Type", "application/json")
	confRec := httptest.NewRecorder()
	handler.ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusOK || !strings.Contains(confRec.Body.String(), `"status":"active"`) {
		t.Fatalf("confirm policy want 200 active, got %d (%s)", confRec.Code, confRec.Body.String())
	}

	// List policies returns both active
	listReq := httptest.NewRequest(http.MethodGet, "/api/agent/policies", nil)
	listReq.Header.Set("Cookie", cookie)
	listRec := httptest.NewRecorder()
	handler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), pdas[0]) {
		t.Fatalf("list policies want 200, got %d (%s)", listRec.Code, listRec.Body.String())
	}

	// Prepare + confirm trustless revoke
	revPrepReq := httptest.NewRequest(http.MethodPost, "/api/agent/policies/revoke/prepare", bytes.NewBufferString(`{}`))
	revPrepReq.Header.Set("Cookie", cookie)
	revPrepReq.Header.Set("Content-Type", "application/json")
	revPrepRec := httptest.NewRecorder()
	handler.ServeHTTP(revPrepRec, revPrepReq)
	if revPrepRec.Code != http.StatusOK || !strings.Contains(revPrepRec.Body.String(), `"unsignedTxBase64"`) {
		t.Fatalf("prepare revoke want 200, got %d (%s)", revPrepRec.Code, revPrepRec.Body.String())
	}

	revConfBody, _ := json.Marshal(map[string]any{"policyPdas": pdas, "txSignature": "5xPolicyRevokeSig"})
	revConfReq := httptest.NewRequest(http.MethodPost, "/api/agent/policies/revoke/confirm", bytes.NewReader(revConfBody))
	revConfReq.Header.Set("Cookie", cookie)
	revConfReq.Header.Set("Content-Type", "application/json")
	revConfRec := httptest.NewRecorder()
	handler.ServeHTTP(revConfRec, revConfReq)
	if revConfRec.Code != http.StatusOK {
		t.Fatalf("confirm revoke want 200, got %d (%s)", revConfRec.Code, revConfRec.Body.String())
	}
}

func TestAgentRoutesSpendingLimitsAndTrustedDestinations(t *testing.T) {
	handler, _, cookie, _ := newTestAgentStack(t, true)

	// 1. Prepare + confirm Policy C1 open daily cap ($50/tx, $150/day)
	c1Body := bytes.NewBufferString(`{"enabled":true,"perTxCapUsd":50,"dailyCapUsd":150}`)
	c1Req := httptest.NewRequest(http.MethodPost, "/api/agent/policies/open-cap/prepare", c1Body)
	c1Req.Header.Set("Cookie", cookie)
	c1Req.Header.Set("Content-Type", "application/json")
	c1Rec := httptest.NewRecorder()
	handler.ServeHTTP(c1Rec, c1Req)
	if c1Rec.Code != http.StatusOK {
		t.Fatalf("prepare open cap want 200, got %d (%s)", c1Rec.Code, c1Rec.Body.String())
	}
	var c1Prep agentmcp.PreparePolicyTxResponse
	_ = json.Unmarshal(c1Rec.Body.Bytes(), &c1Prep)
	if c1Prep.UnsignedTxBase64 == "" || len(c1Prep.Policies) != 1 {
		t.Fatalf("unexpected Policy C1 prep: %+v", c1Prep)
	}

	confBody, _ := json.Marshal(map[string]any{
		"policyPdas":  []string{c1Prep.Policies[0].PolicyPDA},
		"txSignature": "sig-open-cap-live",
	})
	confReq := httptest.NewRequest(http.MethodPost, "/api/agent/policies/confirm", bytes.NewReader(confBody))
	confReq.Header.Set("Cookie", cookie)
	confReq.Header.Set("Content-Type", "application/json")
	confRec := httptest.NewRecorder()
	handler.ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusOK {
		t.Fatalf("confirm open cap want 200, got %d (%s)", confRec.Code, confRec.Body.String())
	}

	// 2. Add a trusted destination -> returns saved record + unsigned Policy C2 tx
	trustedAddr := solana.NewWallet().PublicKey().String()
	destBody, _ := json.Marshal(map[string]any{
		"label":       "My Coinbase USDC",
		"address":     trustedAddr,
		"perTxCapUsd": 500,
		"dailyCapUsd": 1500,
	})
	addReq := httptest.NewRequest(http.MethodPost, "/api/agent/trusted-destinations", bytes.NewReader(destBody))
	addReq.Header.Set("Cookie", cookie)
	addReq.Header.Set("Content-Type", "application/json")
	addRec := httptest.NewRecorder()
	handler.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("add trusted destination want 200, got %d (%s)", addRec.Code, addRec.Body.String())
	}
	var addOut struct {
		Destination agentmcp.TrustedDestinationRecord `json:"destination"`
		PolicyTx    agentmcp.PreparePolicyTxResponse  `json:"policyTx"`
	}
	_ = json.Unmarshal(addRec.Body.Bytes(), &addOut)
	if addOut.Destination.ID == "" || addOut.PolicyTx.UnsignedTxBase64 == "" || len(addOut.PolicyTx.Policies) != 1 {
		t.Fatalf("unexpected trusted destination output: %+v", addOut)
	}

	// 3. GET /api/agent/spending-limits shows active Policy C1 + saved trusted destination
	sumReq := httptest.NewRequest(http.MethodGet, "/api/agent/spending-limits", nil)
	sumReq.Header.Set("Cookie", cookie)
	sumRec := httptest.NewRecorder()
	handler.ServeHTTP(sumRec, sumReq)
	if sumRec.Code != http.StatusOK {
		t.Fatalf("get spending limits want 200, got %d (%s)", sumRec.Code, sumRec.Body.String())
	}
	var summary agentmcp.SpendingCapSummary
	_ = json.Unmarshal(sumRec.Body.Bytes(), &summary)
	if !summary.OpenCapEnabled || summary.OpenDailyCapUSD != 150 || len(summary.TrustedDestinations) != 1 {
		t.Fatalf("unexpected spending limits summary: %+v", summary)
	}

	// 4. DELETE trusted destination removes it cleanly
	delReq := httptest.NewRequest(http.MethodDelete, "/api/agent/trusted-destinations/"+addOut.Destination.ID, nil)
	delReq.Header.Set("Cookie", cookie)
	delRec := httptest.NewRecorder()
	handler.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete trusted destination want 200, got %d (%s)", delRec.Code, delRec.Body.String())
	}
}
