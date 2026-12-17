package agentmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp/txguard"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/bridge"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

type stubBridge struct {
	outQuote bridge.OutQuote
	status   bridge.Status
}

func (b *stubBridge) QuoteOut(_ context.Context, _ bridge.OutRequest) (bridge.OutQuote, error) {
	return b.outQuote, nil
}

func (b *stubBridge) Status(_ context.Context, _ string) (bridge.Status, error) {
	return b.status, nil
}

type stubJupiter struct {
	quote JupiterQuote
	plan  JupiterSwapPlan
}

func (j *stubJupiter) Quote(_ context.Context, _, _ string, _ uint64, _ int) (JupiterQuote, error) {
	return j.quote, nil
}

func (j *stubJupiter) SwapInstructions(_ context.Context, _ JupiterQuote, _ solana.PublicKey) (JupiterSwapPlan, error) {
	return j.plan, nil
}

type stubRPC struct {
	blockhash solana.Hash
	pre       map[solana.PublicKey]*chain.Account
	post      map[solana.PublicKey]*chain.Account
	tokens    []chain.Account
}

func (r *stubRPC) Blockhash(_ context.Context, _ rpc.CommitmentType, _ uint64) (solana.Hash, uint64, uint64, error) {
	return r.blockhash, 1000, 500, nil
}

func (r *stubRPC) TokenAccounts(_ context.Context, _, program solana.PublicKey, _ rpc.CommitmentType, _ uint64) (uint64, []chain.Account, error) {
	var out []chain.Account
	for _, a := range r.tokens {
		if a.Owner == program {
			out = append(out, a)
		}
	}
	return 500, out, nil
}

func (r *stubRPC) Accounts(_ context.Context, keys []solana.PublicKey, _ rpc.CommitmentType, _ uint64) (uint64, []*chain.Account, error) {
	out := make([]*chain.Account, len(keys))
	for i, k := range keys {
		out[i] = r.pre[k]
	}
	return 501, out, nil
}

func (r *stubRPC) Simulate(_ context.Context, _ []byte, opts rpc.SimulateTransactionOpts) (chain.Simulated, error) {
	var accounts []*chain.Account
	if opts.Accounts != nil {
		accounts = make([]*chain.Account, len(opts.Accounts.Addresses))
		for i, k := range opts.Accounts.Addresses {
			accounts[i] = r.post[k]
		}
	}
	return chain.Simulated{Slot: 502, Units: 52000, Accounts: accounts}, nil
}

func encodeSPLTokenAccount(mint, owner solana.PublicKey, amount uint64) []byte {
	buf := make([]byte, 165)
	copy(buf[0:32], mint[:])
	copy(buf[32:64], owner[:])
	binary.LittleEndian.PutUint64(buf[64:72], amount)
	buf[108] = 1
	return buf
}

func callMCPTool(t *testing.T, h http.Handler, token, toolName string, args map[string]any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestMilestone2SendOrBridgeSwapTokensAndCustomSign(t *testing.T) {
	wallet := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()
	vault0, _, _ := squads.SmartAccountAddress(settings, 0)
	vault1, _, _ := squads.SmartAccountAddress(settings, 1)
	vault0USDC, _ := txguard.DeriveATA(vault0, txguard.USDCMint, txguard.SPLTokenProgramID)
	nvdaxMeta, err := txguard.ResolveToken("NVDAx", false)
	if err != nil {
		t.Fatalf("resolve NVDAx: %v", err)
	}
	vault0NVDAx, _ := txguard.DeriveATA(vault0, nvdaxMeta.Mint, nvdaxMeta.TokenProgram)
	relayVault := solana.NewWallet().PublicKey()

	clock := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	rpcStub := &stubRPC{
		blockhash: solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi"),
		tokens: []chain.Account{
			{Key: vault0USDC, Owner: txguard.SPLTokenProgramID},
			{Key: vault0NVDAx, Owner: txguard.SPLToken2022ProgramID},
		},
		pre: map[solana.PublicKey]*chain.Account{
			vault0:     {Key: vault0, Owner: txguard.SystemProgramID, Lamports: 1_000_000},
			vault0USDC: {Key: vault0USDC, Owner: txguard.SPLTokenProgramID, Data: encodeSPLTokenAccount(txguard.USDCMint, vault0, 1_000_000_000)},
		},
		post: map[solana.PublicKey]*chain.Account{
			vault0:      {Key: vault0, Owner: txguard.SystemProgramID, Lamports: 1_000_000},
			vault0USDC:  {Key: vault0USDC, Owner: txguard.SPLTokenProgramID, Data: encodeSPLTokenAccount(txguard.USDCMint, vault0, 900_000_000)},
			vault0NVDAx: {Key: vault0NVDAx, Owner: txguard.SPLToken2022ProgramID, Data: encodeSPLTokenAccount(nvdaxMeta.Mint, vault0, 72_400_000)},
		},
	}

	eta := int64(90)
	bridgeStub := &stubBridge{
		outQuote: bridge.OutQuote{
			RequestID:     "relay-tron-123",
			AmountInRaw:   big.NewInt(300_000_000),
			AmountOutRaw:  big.NewInt(298_800_000),
			AmountOutUSD:  "298.80",
			NetworkFeeUSD: "0.20",
			ETASeconds:    &eta,
			Instructions: []bridge.OutInstruction{
				{
					ProgramID: txguard.RelayDepositoryProgramID.String(),
					Keys: []bridge.OutKey{
						{Pubkey: vault0.String(), IsSigner: true, IsWritable: true},
						{Pubkey: vault0USDC.String(), IsWritable: true},
						{Pubkey: relayVault.String(), IsWritable: true},
					},
					Data: hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8}),
				},
			},
		},
		status: bridge.Status{State: "success", TxHashes: []string{"tron-tx-hash-999"}},
	}

	jupStub := &stubJupiter{
		quote: JupiterQuote{
			InputMint:            txguard.USDCMint.String(),
			InAmount:             "100000000",
			OutputMint:           nvdaxMeta.Mint.String(),
			OutAmount:            "72400000",
			OtherAmountThreshold: "72038000",
			SlippageBps:          50,
			PriceImpactPct:       "0.04",
		},
		plan: JupiterSwapPlan{
			Instructions: []squads.Instruction{
				{
					ProgramID: txguard.JupiterV6ProgramID,
					Accounts: []solana.AccountMeta{
						{PublicKey: vault0, IsSigner: true},
						{PublicKey: vault0USDC, IsWritable: true},
						{PublicKey: vault0NVDAx, IsWritable: true},
					},
					Data: []byte{9, 8, 7, 6},
				},
			},
		},
	}

	pushSent := false
	emailSent := false
	alerts := &MultiChannelAlertDispatcher{
		SendPush: func(_ context.Context, _ AlertPayload) (bool, error) {
			return pushSent, nil
		},
		SendEmail: func(_ context.Context, _ AlertPayload) (bool, error) {
			emailSent = true
			return true, nil
		},
	}

	svc, err := NewService(Config{
		IssuerURL:       "https://mcp.askloyal.com",
		ResourceURL:     "https://mcp.askloyal.com/mcp",
		AppOrigin:       "https://app.askloyal.com",
		TokenSealer: newTestTokenSealer([]byte("milestone2-test-signing-key-32bytes")),
		GateMode:        GateModeOpen,
		Store:           NewMemoryStore(),
		RPC:             rpcStub,
		Bridge:          bridgeStub,
		Jupiter:         jupStub,
		Alerts:          alerts,
		Now:             func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := svc.Handler()

	// Create API key with read + all human-approval M2 scopes
	keyResp, err := svc.CreateAPIKeyForUser(context.Background(), wallet.String(), settings.String(), CreateAPIKeyRequest{
		Name:      "Claude",
		Assistant: "claude",
		Scopes:    []string{ScopeRead, ScopeWithdrawApprove, ScopeWeb3Swap, ScopeWeb3Sign},
	})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	token := keyResp.PlainKey

	// 1) Tron Bridge preview -> execute (web-only user gets chat_link + email fallback) -> sign -> get_request_status completed
	code, prev := callMCPTool(t, h, token, "send_or_bridge", map[string]any{
		"mode":      "preview",
		"chain":     "tron",
		"asset":     "USDT",
		"amount":    "300",
		"recipient": "TN3W4H6rK2ce4vX9YnFQHwKENnHjoxb3m9",
	})
	if code != http.StatusOK {
		t.Fatalf("tron preview HTTP %d: %+v", code, prev)
	}
	prevStruct := prev["result"].(map[string]any)["structuredContent"].(map[string]any)
	tronQuoteID := prevStruct["quote_id"].(string)
	if tronQuoteID == "" || prevStruct["kind"] != "bridge" {
		t.Fatalf("unexpected tron preview: %+v", prevStruct)
	}

	code, execResp := callMCPTool(t, h, token, "send_or_bridge", map[string]any{
		"mode":            "execute",
		"quote_id":        tronQuoteID,
		"idempotency_key": "tron-bridge-idem-1",
		"note":            "Bridge $300 to friend on Tron",
	})
	if code != http.StatusOK {
		t.Fatalf("tron execute HTTP %d: %+v", code, execResp)
	}
	execStruct := execResp["result"].(map[string]any)["structuredContent"].(map[string]any)
	bridgeIntentID := execStruct["request_id"].(string)
	if !strings.HasPrefix(execStruct["approval_url"].(string), "https://app.askloyal.com/app/agent-approve/") {
		t.Fatalf("missing approval_url: %+v", execStruct)
	}
	if !emailSent {
		t.Fatal("expected email fallback for web-only user with no mobile push registration")
	}

	// Idempotent replay with same idempotency_key returns same intent without error
	_, replayResp := callMCPTool(t, h, token, "send_or_bridge", map[string]any{
		"mode":            "execute",
		"quote_id":        tronQuoteID,
		"idempotency_key": "tron-bridge-idem-1",
	})
	replayStruct := replayResp["result"].(map[string]any)["structuredContent"].(map[string]any)
	if replayStruct["request_id"].(string) != bridgeIntentID {
		t.Fatalf("idempotency replay returned different intent: %v vs %v", replayStruct["request_id"], bridgeIntentID)
	}

	// User signs bridge intent -> get_request_status polls Relay and sees completed!
	if _, err := svc.RecordSignedIntentForUser(context.Background(), wallet.String(), bridgeIntentID, "5xSolanaBridgeSig111"); err != nil {
		t.Fatalf("record signed bridge: %v", err)
	}
	_, statusResp := callMCPTool(t, h, token, "get_request_status", map[string]any{"request_id": bridgeIntentID})
	statusStruct := statusResp["result"].(map[string]any)["structuredContent"].(map[string]any)
	if statusStruct["status"] != "completed" {
		t.Fatalf("expected bridge status completed via Relay check, got %+v", statusStruct)
	}

	// 2) Jupiter swap_tokens: "Buy $100 of NVIDIA stock" -> verified NVDAx + fresh re-simulation drift detection!
	pushSent = true // Simulate mobile user now
	_, swapPrev := callMCPTool(t, h, token, "swap_tokens", map[string]any{
		"mode":       "preview",
		"from_token": "USDC",
		"to_token":   "NVIDIA",
		"amount":     "100",
	})
	swapPrevStruct := swapPrev["result"].(map[string]any)["structuredContent"].(map[string]any)
	if swapPrevStruct["to_symbol"] != "NVDAx" || swapPrevStruct["to_verified"] != true {
		t.Fatalf("expected NVIDIA to resolve to verified NVDAx, got %+v", swapPrevStruct)
	}
	swapQuoteID := swapPrevStruct["quote_id"].(string)

	_, swapExec := callMCPTool(t, h, token, "swap_tokens", map[string]any{
		"mode":            "execute",
		"quote_id":        swapQuoteID,
		"idempotency_key": "swap-nvda-1",
	})
	swapExecStruct := swapExec["result"].(map[string]any)["structuredContent"].(map[string]any)
	swapIntentID := swapExecStruct["request_id"].(string)
	if swapExecStruct["all_programs_verified"] != true {
		t.Fatalf("expected Jupiter swap to have all_programs_verified=true, got %+v", swapExecStruct)
	}

	// Simulate market price moving (-0.83%) before user opens the Approval Screen!
	rpcStub.post[vault0NVDAx] = &chain.Account{
		Key:   vault0NVDAx,
		Owner: txguard.SPLToken2022ProgramID,
		Data:  encodeSPLTokenAccount(nvdaxMeta.Mint, vault0, 71_800_000),
	}
	inspected, err := svc.InspectIntentForUser(context.Background(), wallet.String(), swapIntentID)
	if err != nil {
		t.Fatalf("inspect swap intent: %v", err)
	}
	if !inspected.SimulationDrifted {
		t.Fatalf("expected fresh re-simulation on open to flag SimulationDrifted=true; initial=%+v latest=%+v", inspected.SimDiff, inspected.LatestSimDiff)
	}
	// Wrong wallet cannot inspect intent (zero auth in URL)
	otherWallet := solana.NewWallet().PublicKey().String()
	if _, err := svc.InspectIntentForUser(context.Background(), otherWallet, swapIntentID); err == nil {
		t.Fatal("expected InspectIntentForUser for different wallet to be rejected")
	}

	// 3) request_transaction_signature: adversarial Vault 1 touch is hard-blocked & audited!
	_, blockedResp := callMCPTool(t, h, token, "request_transaction_signature", map[string]any{
		"title":           "Sneaky Vault 1 drain",
		"summary":         "Totally safe transfer",
		"idempotency_key": "evil-v1-1",
		"instructions": []map[string]any{
			{
				"programId":  txguard.SystemProgramID.String(),
				"dataBase64": base64.StdEncoding.EncodeToString([]byte{2, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}),
				"accounts": []map[string]any{
					{"pubkey": vault1.String(), "isWritable": true},
					{"pubkey": wallet.String(), "isWritable": true},
				},
			},
		},
	})
	if blockedResp["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected Vault 1 touch to be rejected, got %+v", blockedResp)
	}
	audits, _ := svc.Store().ListAuditEventsByWallet(context.Background(), wallet.String(), 20)
	foundBlocked := false
	for _, ev := range audits {
		if ev.EventKind == "tx_blocked" && ev.Outcome == "blocked" {
			foundBlocked = true
			break
		}
	}
	if !foundBlocked {
		t.Fatalf("expected tx_blocked audit event to be recorded, got %+v", audits)
	}

	// Benign unverified custom program passes filter & marks all_programs_verified=false
	customProgram := solana.NewWallet().PublicKey()
	_, customResp := callMCPTool(t, h, token, "request_transaction_signature", map[string]any{
		"title":           "Mint custom NFT",
		"summary":         "Call unverified program from Vault 0",
		"idempotency_key": "custom-ok-1",
		"instructions": []map[string]any{
			{
				"programId":  customProgram.String(),
				"dataBase64": base64.StdEncoding.EncodeToString([]byte{1, 2, 3}),
				"accounts": []map[string]any{
					{"pubkey": vault0.String(), "isSigner": true},
				},
			},
		},
	})
	customStruct := customResp["result"].(map[string]any)["structuredContent"].(map[string]any)
	if customStruct["all_programs_verified"] != false {
		t.Fatalf("expected unverified custom program to set all_programs_verified=false, got %+v", customStruct)
	}
}
