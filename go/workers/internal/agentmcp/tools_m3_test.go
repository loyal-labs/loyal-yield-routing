package agentmcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentkms"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

type stubEarnMaxQuoter struct {
	preview EarnMaxMovePreview
}

func (q *stubEarnMaxQuoter) PreviewDeposit(_ context.Context, _ solana.PublicKey, _ int, _ uint64) (EarnMaxMovePreview, error) {
	return q.preview, nil
}

type stubVault1Handoff struct {
	hasRoutePolicy bool
	idleDeposits   int
	unwindRequests []VaultExitReservation
}

func (h *stubVault1Handoff) HasEarnRoutePolicy(_ context.Context, _, _ string) (bool, error) {
	return h.hasRoutePolicy, nil
}

func (h *stubVault1Handoff) NotifyIdleDeposit(_ context.Context, _, _ string, _ uint64, _ string) error {
	h.idleDeposits++
	return nil
}

func (h *stubVault1Handoff) RequestEarnUnwind(_ context.Context, res VaultExitReservation) error {
	h.unwindRequests = append(h.unwindRequests, res)
	return nil
}

type stubBroadcaster struct {
	wires [][]byte
}

func (b *stubBroadcaster) SendSignedTransaction(_ context.Context, wire []byte) (solana.Signature, error) {
	b.wires = append(b.wires, wire)
	var sig solana.Signature
	sig[0] = byte(len(b.wires) + 1)
	return sig, nil
}

func TestMilestone3MoveInternalFeeGuardKMSCoSignAndVault1ExitLock(t *testing.T) {
	wallet := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()
	vault1, _, _ := squads.SmartAccountAddress(settings, 1)

	clock := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	cosigner := agentkms.NewLocalEd25519Signer("alias/agent-cosigner-active", nil)
	broadcaster := &stubBroadcaster{}
	emQuoter := &stubEarnMaxQuoter{
		preview: EarnMaxMovePreview{
			EntryFeeBps:   15,
			EntryFeeUSD:   0.75,
			SourceAPYPct:  4.5,
			TargetAPYPct:  11.5,
			BreakEvenDays: 8,
			LiquidityNote: "Earn MAX withdrawals queue for redemption.",
		},
	}
	handoff := &stubVault1Handoff{hasRoutePolicy: true}
	receiptCount := 0
	alerts := &MultiChannelAlertDispatcher{
		SendPush: func(_ context.Context, _ AlertPayload) (bool, error) {
			receiptCount++
			return true, nil
		},
	}

	svc, err := NewService(Config{
		IssuerURL:     "https://mcp.askloyal.com",
		ResourceURL:   "https://mcp.askloyal.com/mcp",
		AppOrigin:     "https://app.askloyal.com",
		TokenSealer:   newTestTokenSealer([]byte("milestone3-test-signing-key-32bytes")),
		GateMode:      GateModeOpen,
		Store:         NewMemoryStore(),
		CoSigner:      cosigner,
		Broadcaster:   broadcaster,
		EarnMaxQuoter: emQuoter,
		Vault1Handoff: handoff,
		Alerts:        alerts,
		Now:           func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := svc.Handler()

	keyResp, err := svc.CreateAPIKeyForUser(context.Background(), wallet.String(), settings.String(), CreateAPIKeyRequest{
		Name:      "ChatGPT",
		Assistant: "chatgpt",
		Scopes:    []string{ScopeRead, ScopeInternalWrite},
		Guardrails: Guardrails{
			MaxEntryFeeBps:      25,
			ReversalCooldownSec: 24 * 3600,
			DailyInternalCapUSD: 1000,
		},
	})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	token := keyResp.PlainKey

	// 1) Preview before policy setup reports requires_policy_setup=true + entry fee + break-even warning
	_, prev1 := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":         "preview",
		"from_account": "cash",
		"to_account":   "earn_max",
		"amount":       "500",
	})
	prev1Struct := prev1["result"].(map[string]any)["structuredContent"].(map[string]any)
	if prev1Struct["requires_policy_setup"] != true || int(prev1Struct["entry_fee_bps"].(float64)) != 15 || int(prev1Struct["estimated_break_even_days"].(float64)) != 8 {
		t.Fatalf("unexpected preview before setup: %+v", prev1Struct)
	}

	// Execute before policy setup is refused
	_, execNoPol := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "cash",
		"to_account":      "earn_max",
		"amount":          "500",
		"idempotency_key": "mv-no-pol",
	})
	if execNoPol["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected execute without policy to fail, got %+v", execNoPol)
	}

	// 2) Single-signature Policy A + Policy B setup and confirmation
	prep, err := svc.PrepareInternalMovesPolicySetup(context.Background(), wallet.String(), settings.String())
	if err != nil || len(prep.Policies) != 2 || prep.UnsignedTxBase64 == "" {
		t.Fatalf("PrepareInternalMovesPolicySetup failed: err=%v prep=%+v", err, prep)
	}
	pdas := []string{prep.Policies[0].PolicyPDA, prep.Policies[1].PolicyPDA}
	if _, err := svc.ConfirmPoliciesActivated(context.Background(), wallet.String(), pdas, "5xPolicyCreateSig"); err != nil {
		t.Fatalf("ConfirmPoliciesActivated: %v", err)
	}

	// 3) fee_guard blocks entry fee > MaxEntryFeeBps (40 bps > 25 bps)
	emQuoter.preview.EntryFeeBps = 40
	_, feeBlocked := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "cash",
		"to_account":      "earn_max",
		"amount":          "500",
		"idempotency_key": "mv-fee-blocked",
	})
	if feeBlocked["result"].(map[string]any)["isError"] != true || !strings.Contains(feeBlocked["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "fee_bps_exceeded") {
		t.Fatalf("expected fee_bps_exceeded refusal, got %+v", feeBlocked)
	}
	emQuoter.preview.EntryFeeBps = 15

	// 4) Cash -> Earn MAX executes via KMS co-signer + idempotent replay + instant write receipt!
	_, mvExec := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "cash",
		"to_account":      "earn_max",
		"amount":          "500",
		"idempotency_key": "mv-cash-to-em-1",
	})
	mvStruct := mvExec["result"].(map[string]any)["structuredContent"].(map[string]any)
	moveID := mvStruct["request_id"].(string)
	if mvStruct["status"] != "completed" || len(broadcaster.wires) != 1 || receiptCount != 1 {
		t.Fatalf("expected completed KMS co-signed move with 1 broadcast & 1 alert, got %+v broadcasts=%d alerts=%d", mvStruct, len(broadcaster.wires), receiptCount)
	}

	// Idempotency replay returns same move without broadcasting a second transaction!
	_, mvReplay := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "cash",
		"to_account":      "earn_max",
		"amount":          "500",
		"idempotency_key": "mv-cash-to-em-1",
	})
	if mvReplay["result"].(map[string]any)["structuredContent"].(map[string]any)["request_id"].(string) != moveID || len(broadcaster.wires) != 1 {
		t.Fatalf("idempotency replay duplicated move! broadcasts=%d", len(broadcaster.wires))
	}

	// get_request_status returns completed move
	_, stResp := callMCPTool(t, h, token, "get_request_status", map[string]any{"request_id": moveID})
	if stResp["result"].(map[string]any)["structuredContent"].(map[string]any)["status"] != "completed" {
		t.Fatalf("get_request_status want completed, got %+v", stResp)
	}

	// 5) Reversal cooldown blocks Earn MAX -> Cash within 24h!
	_, revBlocked := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "earn_max",
		"to_account":      "cash",
		"amount":          "200",
		"idempotency_key": "mv-rev-blocked",
	})
	if revBlocked["result"].(map[string]any)["isError"] != true || !strings.Contains(revBlocked["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "reversal_cooldown_active") {
		t.Fatalf("expected reversal_cooldown_active refusal, got %+v", revBlocked)
	}

	// 6) Daily cap blocks another $600 move ($500 + $600 > $1,000 cap)
	_, capBlocked := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "cash",
		"to_account":      "earn",
		"amount":          "600",
		"idempotency_key": "mv-cap-blocked",
	})
	if capBlocked["result"].(map[string]any)["isError"] != true || !strings.Contains(capBlocked["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "daily_internal_cap_exceeded") {
		t.Fatalf("expected daily_internal_cap_exceeded refusal, got %+v", capBlocked)
	}

	// 7) Earn (Vault 1) -> Cash acquires durable Vault 1 exit reservation lock (blocking re-deposit race!)
	_, v1Exit := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "earn",
		"to_account":      "cash",
		"amount":          "200",
		"idempotency_key": "mv-v1-exit-1",
	})
	v1Struct := v1Exit["result"].(map[string]any)["structuredContent"].(map[string]any)
	if v1Struct["status"] != "awaiting_earn_handoff" || len(handoff.unwindRequests) != 1 {
		t.Fatalf("expected awaiting_earn_handoff with 1 unwind request, got %+v", v1Struct)
	}
	locked, err := svc.Store().HasActiveVaultExitReservation(context.Background(), vault1.String(), clock)
	if err != nil || !locked {
		t.Fatalf("expected active Vault 1 exit reservation lock to protect against autodeposit re-deposit race, locked=%v err=%v", locked, err)
	}

	// 8) Trustless on-chain revoke blocks subsequent autonomous moves
	revPrep, err := svc.PreparePolicyRevoke(context.Background(), wallet.String(), settings.String(), pdas)
	if err != nil || revPrep.UnsignedTxBase64 == "" {
		t.Fatalf("PreparePolicyRevoke failed: %v", err)
	}
	if err := svc.ConfirmPoliciesRevoked(context.Background(), wallet.String(), pdas, "5xRevokeSig"); err != nil {
		t.Fatalf("ConfirmPoliciesRevoked: %v", err)
	}
	_, afterRevoke := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "cash",
		"to_account":      "earn",
		"amount":          "50",
		"idempotency_key": "mv-after-revoke",
	})
	if afterRevoke["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected move after policy revoke to fail, got %+v", afterRevoke)
	}
}

type stubDeployedEarnPortfolio struct{}

func (stubDeployedEarnPortfolio) AccountOverview(_ context.Context, wallet, settingsPDA string) (AccountOverview, error) {
	deployed := 11706.40
	idle := 0.97
	apy := 10.36
	return AccountOverview{
		WalletAddress:       wallet,
		SettingsPDA:         settingsPDA,
		TotalUsdcEquivalent: 38716.47,
		IdleCashUsdc:        0,
		Vaults: []VaultBalanceSummary{
			{VaultIndex: 0, Name: "Cash", UsdcBalance: 0, Status: "active"},
			{VaultIndex: 1, Name: "Earn", UsdcBalance: 11707.37, DeployedUsdc: &deployed, IdleUsdc: &idle, ApyPct: &apy, Status: "active"},
			{VaultIndex: 2, Name: "Earn MAX", UsdcBalance: 27009.10, Status: "active"},
		},
	}, nil
}

func (stubDeployedEarnPortfolio) History(_ context.Context, _, _, period, kind string, _ int) (AccountHistory, error) {
	return AccountHistory{Period: period, Kind: kind}, nil
}

func (stubDeployedEarnPortfolio) RequestStatus(_ context.Context, _, _, requestID string) (RequestStatusView, error) {
	return RequestStatusView{RequestID: requestID}, nil
}

func TestMoveInternalChecksBalanceAndDeployedEarnUnwind(t *testing.T) {
	wallet := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()
	cosigner := agentkms.NewLocalEd25519Signer("alias/agent-cosigner-active", nil)

	svc, err := NewService(Config{
		IssuerURL:   "https://mcp.askloyal.com",
		ResourceURL: "https://mcp.askloyal.com/mcp",
		AppOrigin:   "https://app.askloyal.com",
		TokenSealer: newTestTokenSealer([]byte("milestone3-balance-check-key-32b")),
		GateMode:    GateModeOpen,
		Store:       NewMemoryStore(),
		Portfolio:   stubDeployedEarnPortfolio{},
		CoSigner:    cosigner,
		Broadcaster: &stubBroadcaster{},
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h := svc.Handler()

	keyResp, err := svc.CreateAPIKeyForUser(context.Background(), wallet.String(), settings.String(), CreateAPIKeyRequest{
		Name:      "ChatGPT",
		Assistant: "chatgpt",
		Scopes:    []string{ScopeRead, ScopeInternalWrite},
	})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	token := keyResp.PlainKey

	prep, err := svc.PrepareInternalMovesPolicySetup(context.Background(), wallet.String(), settings.String())
	if err != nil {
		t.Fatalf("PrepareInternalMovesPolicySetup: %v", err)
	}
	pdas := []string{prep.Policies[0].PolicyPDA, prep.Policies[1].PolicyPDA}
	if _, err := svc.ConfirmPoliciesActivated(context.Background(), wallet.String(), pdas, "5xPolicySig"); err != nil {
		t.Fatalf("ConfirmPoliciesActivated: %v", err)
	}

	// 1) Preview $100 Earn -> Cash reports full $11,707.37 available, $0.97 idle, and requires_earn_unwind_in_app=true
	_, prev := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":         "preview",
		"from_account": "earn",
		"to_account":   "cash",
		"amount":       "100",
	})
	prevStruct := prev["result"].(map[string]any)["structuredContent"].(map[string]any)
	if prevStruct["source_available_usdc"] != "11707.37" ||
		prevStruct["source_idle_usdc"] != "0.97" ||
		prevStruct["source_deployed_usdc"] != "11706.40" ||
		prevStruct["sufficient_balance"] != true ||
		prevStruct["requires_earn_unwind_in_app"] != true {
		t.Fatalf("unexpected deployed Earn preview: %+v", prevStruct)
	}

	// Execute refuses cleanly with earn_deployed_unwind_required instead of failing on-chain
	_, execUnwind := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "earn",
		"to_account":      "cash",
		"amount":          "100",
		"idempotency_key": "mv-earn-unwind-needed",
	})
	if execUnwind["result"].(map[string]any)["isError"] != true ||
		!strings.Contains(execUnwind["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "earn_deployed_unwind_required") {
		t.Fatalf("expected earn_deployed_unwind_required refusal, got %+v", execUnwind)
	}

	// 2) Preview & execute $50,000 Earn -> Cash flags insufficient_balance
	_, prevOver := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":         "preview",
		"from_account": "earn",
		"to_account":   "cash",
		"amount":       "50000",
	})
	if prevOver["result"].(map[string]any)["structuredContent"].(map[string]any)["sufficient_balance"] != false {
		t.Fatalf("expected sufficient_balance=false, got %+v", prevOver)
	}
	_, execOver := callMCPTool(t, h, token, "move_internal", map[string]any{
		"mode":            "execute",
		"from_account":    "earn",
		"to_account":      "cash",
		"amount":          "50000",
		"idempotency_key": "mv-earn-over",
	})
	if execOver["result"].(map[string]any)["isError"] != true ||
		!strings.Contains(execOver["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "insufficient_balance") {
		t.Fatalf("expected insufficient_balance refusal, got %+v", execOver)
	}
}
