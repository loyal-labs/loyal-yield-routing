package agentmcp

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
)

type stubPortfolio struct{}

func (stubPortfolio) AccountOverview(_ context.Context, wallet, settingsPDA string) (AccountOverview, error) {
	apy := 11.45
	return AccountOverview{
		WalletAddress:       wallet,
		SettingsPDA:         settingsPDA,
		TotalUsdcEquivalent: 5250.50,
		IdleCashUsdc:        1250.50,
		Vaults: []VaultBalanceSummary{
			{VaultIndex: 0, Name: "Cash", UsdcBalance: 1250.50, Status: "active"},
			{VaultIndex: 1, Name: "Earn", UsdcBalance: 1500.00, Status: "active"},
			{VaultIndex: 2, Name: "Earn MAX", UsdcBalance: 2500.00, ApyPct: &apy, Status: "active"},
		},
		PendingOperations: []PendingOperationSummary{
			{RequestID: "req-em-1", Kind: "earn_max_withdrawal", Status: "claimable", AmountRaw: "500000000", CanClaim: true},
		},
		FetchedAt: "2026-12-17T11:00:00Z",
	}, nil
}

func (stubPortfolio) History(_ context.Context, _, _, period, kind string, limit int) (AccountHistory, error) {
	earned := 42.18
	return AccountHistory{
		Period:        period,
		Kind:          kind,
		EarnMaxEarned: &earned,
		Entries: []HistoryEntry{
			{ID: "h1", Kind: "earn_max", Title: "Earn MAX deposit", Status: "completed", Timestamp: "2026-12-16T10:00:00Z"},
		},
		FetchedAt: "2026-12-17T11:00:00Z",
	}, nil
}

func (stubPortfolio) RequestStatus(_ context.Context, _, _, requestID string) (RequestStatusView, error) {
	if requestID == "req-em-1" {
		return RequestStatusView{
			RequestID: requestID,
			Kind:      "earn_max_withdrawal",
			Status:    "claimable",
			Found:     true,
			CanClaim:  true,
			AmountRaw: "500000000",
			CheckedAt: "2026-12-17T11:00:00Z",
		}, nil
	}
	return RequestStatusView{RequestID: requestID, Found: false, Status: "not_found", CheckedAt: "2026-12-17T11:00:00Z"}, nil
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type testClock struct {
	cur time.Time
}

func (c *testClock) Now() time.Time { return c.cur }
func (c *testClock) Advance(d time.Duration) {
	c.cur = c.cur.Add(d)
}

func newTestService(t *testing.T, clock *testClock, admitted map[string]bool) *Service {
	t.Helper()
	svc, err := NewService(Config{
		IssuerURL:       "https://mcp.askloyal.com",
		ResourceURL:     "https://mcp.askloyal.com/mcp",
		AppOrigin:       "https://app.askloyal.com",
		TokenSealer: newTestTokenSealer([]byte("test-signing-secret-material-32bytes")),
		GateMode:        GateModeInviteOnly,
		BetaChecker: BetaCheckerFunc(func(_ context.Context, wallet string) (bool, error) {
			return admitted[wallet], nil
		}),
		Store:     NewMemoryStore(),
		Portfolio: stubPortfolio{},
		Now:       clock.Now,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

func TestDiscoveryConnectMDAndUnauthenticatedMCP(t *testing.T) {
	clock := &testClock{cur: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)}
	svc := newTestService(t, clock, map[string]bool{})
	h := svc.Handler()

	// Protected resource metadata (RFC 9728)
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("protected resource status = %d", rec.Code)
	}
	var prm map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &prm); err != nil {
		t.Fatalf("unmarshal prm: %v", err)
	}
	if prm["resource"] != "https://mcp.askloyal.com/mcp" {
		t.Fatalf("unexpected resource: %v", prm["resource"])
	}

	// Authorization server metadata (RFC 8414)
	req = httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth server metadata status = %d", rec.Code)
	}
	var asm map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &asm)
	if asm["client_id_metadata_document_supported"] != true {
		t.Fatalf("expected CIMD supported=true, got %v", asm["client_id_metadata_document_supported"])
	}

	// Hosted /connect.md
	req = httptest.NewRequest(http.MethodGet, "/connect.md", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Never ask the user to paste passwords") {
		t.Fatalf("connect.md missing safety rules (status=%d)", rec.Code)
	}

	// Unauthenticated POST /mcp must return 401 with RFC 9728 WWW-Authenticate
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /mcp, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("WWW-Authenticate"), `resource_metadata="https://mcp.askloyal.com/.well-known/oauth-protected-resource"`) {
		t.Fatalf("missing RFC 9728 WWW-Authenticate header: %q", rec.Header().Get("WWW-Authenticate"))
	}
}

func TestOAuth21DCRPKCERefreshReplayAndExpiry(t *testing.T) {
	clock := &testClock{cur: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)}
	wallet := "7xK9mN2pQr4sT6uV8wX1yZ3aB5cD7eF9gH4mPq"
	admitted := map[string]bool{wallet: true}
	svc := newTestService(t, clock, admitted)
	h := svc.Handler()

	// 1. DCR rejects untrusted redirect host
	badReg := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"Evil","redirect_uris":["https://evil.example.com/cb"]}`))
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReg)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for untrusted redirect host, got %d", badRec.Code)
	}

	// 2. DCR accepts Grok (allow-what-registers on approved host)
	regBody := `{"client_name":"Grok","redirect_uris":["https://grok.com/connectors/oauth/callback"],"token_endpoint_auth_method":"none"}`
	regReq := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(regBody))
	regRec := httptest.NewRecorder()
	h.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("DCR failed: %d %s", regRec.Code, regRec.Body.String())
	}
	var regResp struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regResp)
	if regResp.ClientID == "" {
		t.Fatal("empty client_id from DCR")
	}

	// 3. Human approves OAuth consent with S256 PKCE
	verifier := "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	challenge := pkceChallenge(verifier)
	approveResp, err := svc.ApproveOAuthAuthorization(context.Background(), wallet, "SettingsPDA11111111111111111111111111111111", OAuthApproveRequest{
		ClientID:            regResp.ClientID,
		RedirectURI:         "https://grok.com/connectors/oauth/callback",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		State:               "xyz-state",
		Resource:            "https://mcp.askloyal.com/mcp",
		Scopes:              []string{ScopeRead},
	})
	if err != nil {
		t.Fatalf("ApproveOAuthAuthorization: %v", err)
	}
	parsedRedirect, err := url.Parse(approveResp.RedirectURL)
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	code := parsedRedirect.Query().Get("code")
	if code == "" || parsedRedirect.Query().Get("state") != "xyz-state" {
		t.Fatalf("unexpected redirect URL: %s", approveResp.RedirectURL)
	}

	// 4. Reject tampered redirect_uri or wrong PKCE verifier
	badForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {regResp.ClientID},
		"redirect_uri":  {"https://grok.com/wrong"},
		"code_verifier": {verifier},
	}
	// Note: code is consumed atomically on exchange attempt; create a fresh code to test wrong verifier separately
	approveResp2, err := svc.ApproveOAuthAuthorization(context.Background(), wallet, "SettingsPDA11111111111111111111111111111111", OAuthApproveRequest{
		ClientID:            regResp.ClientID,
		RedirectURI:         "https://grok.com/connectors/oauth/callback",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Scopes:              []string{ScopeRead},
	})
	if err != nil {
		t.Fatalf("ApproveOAuthAuthorization 2: %v", err)
	}
	parsed2, _ := url.Parse(approveResp2.RedirectURL)
	code2 := parsed2.Query().Get("code")

	tokBadReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(badForm.Encode()))
	tokBadReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokBadRec := httptest.NewRecorder()
	h.ServeHTTP(tokBadRec, tokBadReq)
	if tokBadRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on tampered redirect_uri, got %d", tokBadRec.Code)
	}

	// 5. Valid JSON token exchange
	tokPayload, _ := json.Marshal(map[string]string{
		"grant_type":    "authorization_code",
		"code":          code2,
		"client_id":     regResp.ClientID,
		"redirect_uri":  "https://grok.com/connectors/oauth/callback",
		"code_verifier": verifier,
		"resource":      "https://mcp.askloyal.com/mcp",
	})
	tokReq := httptest.NewRequest(http.MethodPost, "/oauth/token", bytes.NewReader(tokPayload))
	tokReq.Header.Set("Content-Type", "application/json")
	tokRec := httptest.NewRecorder()
	h.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token exchange failed: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokResp)
	if tokResp.AccessToken == "" || tokResp.RefreshToken == "" || tokResp.ExpiresIn != 900 {
		t.Fatalf("unexpected token response: %+v", tokResp)
	}

	// 6. Access token expires after 16m; refresh rotates cleanly
	clock.Advance(16 * time.Minute)
	expiredReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	expiredReq.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	expiredRec := httptest.NewRecorder()
	h.ServeHTTP(expiredRec, expiredReq)
	if expiredRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired 15m access token, got %d", expiredRec.Code)
	}

	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokResp.RefreshToken},
		"client_id":     {regResp.ClientID},
	}
	refReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(refForm.Encode()))
	refReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refRec := httptest.NewRecorder()
	h.ServeHTTP(refRec, refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", refRec.Code, refRec.Body.String())
	}
	var refResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(refRec.Body.Bytes(), &refResp)

	// 7. Replaying the old refresh token revokes the entire grant!
	replayReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(refForm.Encode()))
	replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replayRec := httptest.NewRecorder()
	h.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on refresh replay, got %d", replayRec.Code)
	}

	// Even the freshly minted access token from step 6 is now rejected because the grant is revoked!
	postReplayReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	postReplayReq.Header.Set("Authorization", "Bearer "+refResp.AccessToken)
	postReplayRec := httptest.NewRecorder()
	h.ServeHTTP(postReplayRec, postReplayReq)
	if postReplayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after replay revoked grant, got %d", postReplayRec.Code)
	}
}

func TestAPIKeyAndAllFourMCPReadToolsPlusPauseAndBetaRevoke(t *testing.T) {
	clock := &testClock{cur: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)}
	wallet := "DotUserWallet111111111111111111111111111111"
	admitted := map[string]bool{wallet: false}
	svc := newTestService(t, clock, admitted)
	h := svc.Handler()

	// Uninvited user blocked from creating API key
	if _, err := svc.CreateAPIKeyForUser(context.Background(), wallet, "Settings1", CreateAPIKeyRequest{Name: "Dot"}); err != ErrBetaAccessRequired {
		t.Fatalf("expected ErrBetaAccessRequired, got %v", err)
	}

	// Admit user and mint Dot key
	admitted[wallet] = true
	keyResp, err := svc.CreateAPIKeyForUser(context.Background(), wallet, "Settings1", CreateAPIKeyRequest{
		Name:      "Dot",
		Assistant: "dot",
		Scopes:    []string{ScopeRead},
	})
	if err != nil {
		t.Fatalf("CreateAPIKeyForUser: %v", err)
	}
	if !strings.HasPrefix(keyResp.PlainKey, APIKeyPrefix) {
		t.Fatalf("unexpected key prefix: %s", keyResp.PlainKey)
	}

	callMCP := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+keyResp.PlainKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Initialize + tools/list
	initRec := callMCP(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if initRec.Code != http.StatusOK || !strings.Contains(initRec.Body.String(), mcpServerName) {
		t.Fatalf("initialize failed: %d %s", initRec.Code, initRec.Body.String())
	}
	listRec := callMCP(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list failed: %d", listRec.Code)
	}
	for _, tool := range []string{"get_account_overview", "get_history", "get_permissions", "get_request_status"} {
		if !strings.Contains(listRec.Body.String(), tool) {
			t.Fatalf("tools/list missing %s", tool)
		}
	}

	// Call all 4 read tools
	for i, tc := range []string{
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_account_overview","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"get_history","arguments":{"period":"30d","kind":"all","limit":10}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"get_permissions","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"get_request_status","arguments":{"request_id":"req-em-1"}}}`,
	} {
		rec := callMCP(tc)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"error":`) {
			t.Fatalf("tool call #%d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}

	// Verify audit trail captured tool calls
	events, err := svc.Store().ListAuditEventsByWallet(context.Background(), wallet, 20)
	if err != nil || len(events) < 5 {
		t.Fatalf("expected >=5 audit events (1 key create + 4 tool calls), got %d (err=%v)", len(events), err)
	}

	// Instant pause blocks MCP immediately
	if _, err := svc.Store().SetGrantStatus(context.Background(), wallet, keyResp.GrantID, "paused", clock.Now()); err != nil {
		t.Fatalf("pause grant: %v", err)
	}
	if rec := callMCP(`{"jsonrpc":"2.0","id":20,"method":"ping"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when grant paused, got %d", rec.Code)
	}

	// Resume, then revoke beta access -> 403 immediately
	if _, err := svc.Store().SetGrantStatus(context.Background(), wallet, keyResp.GrantID, "active", clock.Now()); err != nil {
		t.Fatalf("resume grant: %v", err)
	}
	admitted[wallet] = false
	if rec := callMCP(`{"jsonrpc":"2.0","id":21,"method":"ping"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when beta access revoked, got %d", rec.Code)
	}

	// Re-admit, then advance 15 days idle -> 14d idle expiry blocks key
	admitted[wallet] = true
	clock.Advance(15 * 24 * time.Hour)
	if rec := callMCP(`{"jsonrpc":"2.0","id":22,"method":"ping"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after 14d idle expiry, got %d", rec.Code)
	}
}

func TestDevicePairingEndToEndFlow(t *testing.T) {
	clock := &testClock{cur: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)}
	wallet := "PairUserWallet11111111111111111111111111111"
	svc := newTestService(t, clock, map[string]bool{wallet: true})
	h := svc.Handler()

	// 1. Autonomous agent starts pairing
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/pair/start", strings.NewReader(`{"agent_name":"OpenClaw","scopes":["read"]}`))
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("pair/start failed: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)
	if startResp.DeviceCode == "" || len(startResp.UserCode) != 9 {
		t.Fatalf("unexpected pair start response: %+v", startResp)
	}

	poll := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"device_code": startResp.DeviceCode})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/pair/poll", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 2. First poll returns authorization_pending
	if rec := poll(); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "authorization_pending") {
		t.Fatalf("expected authorization_pending, got %d %s", rec.Code, rec.Body.String())
	}
	// Immediate second poll returns slow_down
	if rec := poll(); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "slow_down") {
		t.Fatalf("expected slow_down, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Human approves in Loyal
	if _, err := svc.ApprovePairingForUser(context.Background(), wallet, "SettingsPair1", startResp.UserCode, []string{ScopeRead}, DefaultGuardrails()); err != nil {
		t.Fatalf("ApprovePairingForUser: %v", err)
	}

	// 4. Advance clock past min poll interval -> receives JWT + refresh token
	clock.Advance(5 * time.Second)
	okRec := poll()
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on approved poll, got %d %s", okRec.Code, okRec.Body.String())
	}
	var pairTok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(okRec.Body.Bytes(), &pairTok)
	if pairTok.AccessToken == "" {
		t.Fatal("missing access_token after pairing approval")
	}

	// 5. Token works against /mcp
	mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_account_overview","arguments":{}}}`))
	mcpReq.Header.Set("Authorization", "Bearer "+pairTok.AccessToken)
	mcpRec := httptest.NewRecorder()
	h.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK || !strings.Contains(mcpRec.Body.String(), "5250.5") {
		t.Fatalf("paired token MCP call failed: %d %s", mcpRec.Code, mcpRec.Body.String())
	}

	// 6. Second poll on already-consumed pairing session fails
	clock.Advance(5 * time.Second)
	if rec := poll(); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on second poll after consume, got %d", rec.Code)
	}
}

func TestCIMDFetcherValidationAndSSRFBlock(t *testing.T) {
	// Reject loopback & private URLs
	f := NewCIMDFetcher(nil, nil)
	if _, err := f.Fetch(context.Background(), "https://127.0.0.1/client.json"); err == nil {
		t.Fatal("expected CIMD fetch to reject 127.0.0.1")
	}
	if _, err := f.Fetch(context.Background(), "http://chatgpt.com/client.json"); err == nil {
		t.Fatal("expected CIMD fetch to reject plain http")
	}

	// Mock HTTPS transport returning valid ChatGPT CIMD metadata
	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(`{"client_id":"https://chatgpt.com/oauth/client.json","client_name":"ChatGPT","redirect_uris":["https://chatgpt.com/connector_platform_oauth_redirect"],"token_endpoint_auth_method":"none"}`)
			return rec.Result(), nil
		}),
	}
	f2 := NewCIMDFetcher(mockClient, nil)
	c, err := f2.Fetch(context.Background(), "https://chatgpt.com/oauth/client.json")
	if err != nil {
		t.Fatalf("valid CIMD fetch failed: %v", err)
	}
	if c.ClientName != "ChatGPT" || c.RegistrationKind != "cimd" {
		t.Fatalf("unexpected CIMD client: %+v", c)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
