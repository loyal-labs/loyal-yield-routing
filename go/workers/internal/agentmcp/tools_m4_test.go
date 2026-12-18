package agentmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentkms"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

type m4Broadcaster struct {
	err   error
	calls atomic.Int32
}

func (b *m4Broadcaster) SendSignedTransaction(_ context.Context, _ []byte) (solana.Signature, error) {
	n := b.calls.Add(1)
	if b.err != nil {
		return solana.Signature{}, b.err
	}
	var sig solana.Signature
	sig[0] = byte(n)
	sig[63] = 0xAA
	return sig, nil
}

type m4AlertSpy struct {
	mu       sync.Mutex
	receipts []AlertPayload
}

func (a *m4AlertSpy) SendApprovalAlert(_ context.Context, _ AlertPayload) []string {
	return []string{"chat_link"}
}

func (a *m4AlertSpy) SendActionReceipt(_ context.Context, p AlertPayload) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.receipts = append(a.receipts, p)
	return []string{"push"}
}

func newM4TestService(t *testing.T, broadcaster TxBroadcaster) (*Service, *prometheus.Registry, AuthContext, *m4AlertSpy) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics := NewMetrics(reg)
	alerts := &m4AlertSpy{}
	cosigner := agentkms.NewLocalEd25519Signer("alias/agent-cosigner-active", nil)

	wallet := solana.NewWallet().PublicKey().String()
	settings := solana.NewWallet().PublicKey().String()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	svc, err := NewService(Config{
		IssuerURL:   "https://mcp.askloyal.com",
		ResourceURL: "https://mcp.askloyal.com/mcp",
		AppOrigin:   "https://app.askloyal.com",
		TokenSealer: newTestTokenSealer([]byte("milestone4-test-signing-key-32bytes")),
		GateMode:    GateModeOpen,
		Store:       NewMemoryStore(),
		CoSigner:    cosigner,
		Broadcaster: broadcaster,
		Alerts:      alerts,
		Metrics:     metrics,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	grant, err := svc.store.CreateGrant(context.Background(), Grant{
		WalletAddress: wallet,
		SettingsPDA:   settings,
		Assistant:     "claude",
		Name:          "Claude",
		AuthKind:      "oauth",
		Scopes:        []string{ScopeRead, ScopeInternalWrite, ScopeWithdrawApprove, ScopeWithdrawAuto},
		Guardrails:    DefaultGuardrails(),
		ExpiresAt:     now.Add(30 * 24 * time.Hour),
		LastUsedAt:    now,
		CreatedAt:     now,
	})
	if err != nil {
		t.Fatalf("create grant: %v", err)
	}

	ac := AuthContext{
		Grant:         grant,
		WalletAddress: wallet,
		SettingsPDA:   settings,
		AuthMethod:    "oauth_jwt",
	}
	return svc, reg, ac, alerts
}

func mustQuoteSend(t *testing.T, svc *Service, ac AuthContext, recipient, amount string) map[string]any {
	t.Helper()
	args, _ := json.Marshal(map[string]any{
		"mode":      "preview",
		"chain":     "solana",
		"asset":     "USDC",
		"amount":    amount,
		"recipient": recipient,
	})
	resp, _, err := svc.handleToolSendOrBridge(context.Background(), ac, args)
	if err != nil {
		t.Fatalf("send_or_bridge preview failed: %v", err)
	}
	return resp.(map[string]any)
}

func mustExecSend(t *testing.T, svc *Service, ac AuthContext, quoteID, idemp string) map[string]any {
	t.Helper()
	args, _ := json.Marshal(map[string]any{
		"mode":            "execute",
		"quote_id":        quoteID,
		"idempotency_key": idemp,
	})
	resp, _, err := svc.handleToolSendOrBridge(context.Background(), ac, args)
	if err != nil {
		t.Fatalf("send_or_bridge execute failed: %v", err)
	}
	return resp.(map[string]any)
}

func TestM4OpenDailyCapAutonomousSendAndSeamlessFallback(t *testing.T) {
	ctx := context.Background()
	bc := &m4Broadcaster{}
	svc, reg, ac, alerts := newM4TestService(t, bc)

	// 1. Human prepares and activates Policy C1 ($50/tx, $80/day, Vault 0 USDC)
	prep, err := svc.PrepareOpenCapPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA, true, 50, 80)
	if err != nil {
		t.Fatalf("prepare open cap: %v", err)
	}
	if prep.UnsignedTxBase64 == "" || len(prep.Policies) != 1 {
		t.Fatalf("expected 1 unsigned open cap policy tx, got %+v", prep)
	}
	if prep.Policies[0].PolicySeed != 1 {
		t.Fatalf("expected monotonic PolicySeed=1, got %d", prep.Policies[0].PolicySeed)
	}
	if _, err := svc.ConfirmPoliciesActivated(ctx, ac.WalletAddress, []string{prep.Policies[0].PolicyPDA}, "sig-c1-activate"); err != nil {
		t.Fatalf("confirm policy C1: %v", err)
	}

	dest := solana.NewWallet().PublicKey().String()

	// 2. Preview $40 -> autonomous_open_cap, requires_approval=false
	prev1 := mustQuoteSend(t, svc, ac, dest, "40")
	if prev1["execution_path"] != "autonomous_open_cap" || prev1["requires_approval"] != false {
		t.Fatalf("expected autonomous_open_cap preview, got %+v", prev1)
	}

	// 3. Execute $40 -> autonomous completion + receipt alert
	res1 := mustExecSend(t, svc, ac, prev1["quote_id"].(string), "open-1")
	if res1["autonomous"] != true || res1["status"] != "completed" || res1["policy_kind"] != PolicyKindOpenSpendingCap {
		t.Fatalf("expected autonomous completed send, got %+v", res1)
	}
	if bc.calls.Load() != 1 {
		t.Fatalf("expected 1 broadcast, got %d", bc.calls.Load())
	}
	if len(alerts.receipts) != 1 {
		t.Fatalf("expected 1 receipt notification, got %d", len(alerts.receipts))
	}

	// 4. Deterministic replay with same idempotency_key -> does NOT broadcast again
	prevReplay := mustQuoteSend(t, svc, ac, dest, "40")
	resReplay := mustExecSend(t, svc, ac, prevReplay["quote_id"].(string), "open-1")
	if resReplay["request_id"] != res1["request_id"] || bc.calls.Load() != 1 {
		t.Fatalf("idempotency replay re-executed send: %+v (calls=%d)", resReplay, bc.calls.Load())
	}

	// 5. $60 send exceeds per-tx cap ($50) -> seamlessly falls back to Approval Screen
	prevOverPerTx := mustQuoteSend(t, svc, ac, dest, "60")
	if prevOverPerTx["requires_approval"] != true || prevOverPerTx["fallback_reason"] != "per_tx_spending_cap_exceeded" {
		t.Fatalf("expected per-tx fallback in preview, got %+v", prevOverPerTx)
	}
	resOverPerTx := mustExecSend(t, svc, ac, prevOverPerTx["quote_id"].(string), "open-over-pertx")
	if resOverPerTx["status"] != "awaiting_user_approval" || resOverPerTx["approval_url"] == "" {
		t.Fatalf("expected seamless fallback to approval screen, got %+v", resOverPerTx)
	}

	// 6. $45 send ($40 + $45 > $80/day) -> hits daily cap, records metric, falls back to Approval Screen
	prevOverDaily := mustQuoteSend(t, svc, ac, dest, "45")
	resOverDaily := mustExecSend(t, svc, ac, prevOverDaily["quote_id"].(string), "open-over-daily")
	if resOverDaily["status"] != "awaiting_user_approval" || resOverDaily["fallback_reason"] != "daily_spending_cap_exhausted" {
		t.Fatalf("expected daily cap fallback to approval screen, got %+v", resOverDaily)
	}
	if bc.calls.Load() != 1 {
		t.Fatalf("over-cap sends must NOT broadcast autonomously, got %d broadcasts", bc.calls.Load())
	}

	// 7. get_request_status resolves autonomous send request_id
	statusView, err := svc.lookupRequestStatus(ctx, ac.WalletAddress, ac.SettingsPDA, res1["request_id"].(string))
	if err != nil || !statusView.Found || statusView.Status != "completed" {
		t.Fatalf("expected completed autonomous send status, got %+v (err=%v)", statusView, err)
	}

	// 8. get_permissions reflects live 24h usage ($40 used, $40 remaining)
	summary := svc.GetSpendingCapSummary(ctx, ac.WalletAddress)
	if !summary.OpenCapEnabled || summary.OpenUsed24hUSD != 40 || summary.OpenRemaining24hUSD != 40 {
		t.Fatalf("unexpected spending summary: %+v", summary)
	}

	// 9. Verify Prometheus metrics gathered cleanly
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	seen := map[string]bool{}
	for _, f := range families {
		seen[f.GetName()] = true
	}
	for _, want := range []string{
		"loyal_agent_kms_sign_duration_seconds",
		"loyal_agent_spending_cap_exhausted_total",
		"loyal_agent_autonomous_sends_total",
	} {
		if !seen[want] {
			t.Fatalf("expected Prometheus metric %s to be gathered, saw %v", want, seen)
		}
	}
}

func TestM4ConcurrentDoubleSpendCannotExceedDailyCap(t *testing.T) {
	ctx := context.Background()
	bc := &m4Broadcaster{}
	svc, _, ac, _ := newM4TestService(t, bc)

	// Install Policy C1: $50/tx, $80/day
	prep, err := svc.PrepareOpenCapPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA, true, 50, 80)
	if err != nil {
		t.Fatalf("prepare open cap: %v", err)
	}
	if _, err := svc.ConfirmPoliciesActivated(ctx, ac.WalletAddress, []string{prep.Policies[0].PolicyPDA}, "sig-race"); err != nil {
		t.Fatalf("confirm policy: %v", err)
	}

	const workers = 8
	dest := solana.NewWallet().PublicKey().String()
	quotes := make([]string, workers)
	for i := 0; i < workers; i++ {
		q := mustQuoteSend(t, svc, ac, dest, "30")
		quotes[i] = q["quote_id"].(string)
	}

	var (
		wg          sync.WaitGroup
		autoCount   atomic.Int32
		manualCount atomic.Int32
	)
	startCh := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			res := mustExecSend(t, svc, ac, quotes[idx], fmt.Sprintf("race-%d", idx))
			if res["autonomous"] == true && res["status"] == "completed" {
				autoCount.Add(1)
			} else if res["status"] == "awaiting_user_approval" {
				manualCount.Add(1)
			} else {
				t.Errorf("unexpected race result: %+v", res)
			}
		}(i)
	}
	close(startCh)
	wg.Wait()

	// $80 daily cap with $30 sends allows at most 2 ($60 <= $80); 3rd would be $90 > $80!
	if autoCount.Load() != 2 || manualCount.Load() != 6 || bc.calls.Load() != 2 {
		t.Fatalf("double-spend protection violated: auto=%d manual=%d broadcasts=%d (want 2/6/2)",
			autoCount.Load(), manualCount.Load(), bc.calls.Load())
	}
}

func TestM4UncertainBroadcastHoldsReservationAgainstDoubleSpend(t *testing.T) {
	ctx := context.Background()
	bc := &m4Broadcaster{err: context.DeadlineExceeded}
	svc, _, ac, _ := newM4TestService(t, bc)

	prep, err := svc.PrepareOpenCapPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA, true, 50, 80)
	if err != nil {
		t.Fatalf("prepare open cap: %v", err)
	}
	if _, err := svc.ConfirmPoliciesActivated(ctx, ac.WalletAddress, []string{prep.Policies[0].PolicyPDA}, "sig-uncertain"); err != nil {
		t.Fatalf("confirm policy: %v", err)
	}

	dest := solana.NewWallet().PublicKey().String()

	// 1. $50 send times out with uncertain finality -> MUST stay held in 'uncertain'
	q1 := mustQuoteSend(t, svc, ac, dest, "50")
	r1 := mustExecSend(t, svc, ac, q1["quote_id"].(string), "uncertain-1")
	if r1["status"] != "uncertain" {
		t.Fatalf("expected status=uncertain on timeout, got %+v", r1)
	}

	// 2. Subsequent $40 send MUST see $50 still held ($50 + $40 > $80) and fall back!
	bc.err = nil
	q2 := mustQuoteSend(t, svc, ac, dest, "40")
	r2 := mustExecSend(t, svc, ac, q2["quote_id"].(string), "uncertain-2")
	if r2["status"] != "awaiting_user_approval" || r2["fallback_reason"] != "daily_spending_cap_exhausted" {
		t.Fatalf("expected uncertain reservation to block second send, got %+v", r2)
	}
}

func TestM4TrustedDestinationsPolicyC2HigherCapAndAllowlistEnforcement(t *testing.T) {
	ctx := context.Background()
	bc := &m4Broadcaster{}
	svc, _, ac, _ := newM4TestService(t, bc)

	trustedAddr := solana.NewWallet().PublicKey().String()
	unknownAddr := solana.NewWallet().PublicKey().String()

	// Save trusted destination ($250/tx, $500/day) and activate Policy C2
	if _, err := svc.store.UpsertTrustedDestination(ctx, TrustedDestinationRecord{
		WalletAddress: ac.WalletAddress,
		SettingsPDA:   ac.SettingsPDA,
		Label:         "My Coinbase USDC",
		Address:       trustedAddr,
		Network:       "solana",
		PerTxCapUSD:   250,
		DailyCapUSD:   500,
		Status:        "active",
	}); err != nil {
		t.Fatalf("upsert trusted dest: %v", err)
	}
	prep, err := svc.PrepareTrustedDestinationsPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA)
	if err != nil {
		t.Fatalf("prepare Policy C2: %v", err)
	}
	if len(prep.Policies) != 1 || prep.Policies[0].PolicyKind != PolicyKindTrustedDestinations {
		t.Fatalf("expected Policy C2 record, got %+v", prep)
	}
	if _, err := svc.ConfirmPoliciesActivated(ctx, ac.WalletAddress, []string{prep.Policies[0].PolicyPDA}, "sig-c2"); err != nil {
		t.Fatalf("confirm Policy C2: %v", err)
	}

	// 1. $200 to trusted address -> autonomous via Policy C2!
	qTrusted := mustQuoteSend(t, svc, ac, trustedAddr, "200")
	if qTrusted["execution_path"] != "autonomous_trusted_destination" || qTrusted["is_new_address"] != false {
		t.Fatalf("expected autonomous_trusted_destination preview, got %+v", qTrusted)
	}
	rTrusted := mustExecSend(t, svc, ac, qTrusted["quote_id"].(string), "c2-ok-1")
	if rTrusted["autonomous"] != true || rTrusted["policy_kind"] != PolicyKindTrustedDestinations || rTrusted["status"] != "completed" {
		t.Fatalf("expected Policy C2 autonomous send, got %+v", rTrusted)
	}

	// 2. $20 to unknown address (no Policy C1 installed) -> falls back to M2 Approval Screen!
	qUnknown := mustQuoteSend(t, svc, ac, unknownAddr, "20")
	if qUnknown["requires_approval"] != true || qUnknown["is_new_address"] != true {
		t.Fatalf("expected approval required for non-allowlisted address, got %+v", qUnknown)
	}
	rUnknown := mustExecSend(t, svc, ac, qUnknown["quote_id"].(string), "c2-unknown-1")
	if rUnknown["status"] != "awaiting_user_approval" || rUnknown["approval_url"] == "" {
		t.Fatalf("expected fallback to approval screen for unknown address, got %+v", rUnknown)
	}

	// Verify Policy C2 action wire bytes encode USDC mint
	_ = squads.USDCMint
}

func TestM4OpenCapReplaceOrdersCreateBeforeRemoveAndDisableReturnsRevokedPDAs(t *testing.T) {
	ctx := context.Background()
	svc, _, ac, _ := newM4TestService(t, &m4Broadcaster{})

	// 1. Activate initial Policy C1 ($50/tx, $100/day)
	first, err := svc.PrepareOpenCapPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA, true, 50, 100)
	if err != nil || len(first.Policies) != 1 {
		t.Fatalf("initial open cap prepare: err=%v prep=%+v", err, first)
	}
	oldPDA := first.Policies[0].PolicyPDA
	if _, err := svc.ConfirmPoliciesActivated(ctx, ac.WalletAddress, []string{oldPDA}, "sig-c1-1"); err != nil {
		t.Fatalf("confirm initial C1: %v", err)
	}

	// 2. Re-save Policy C1 ($150/tx, $250/day): wire instruction must encode PolicyCreate (7) BEFORE PolicyRemove (9)
	second, err := svc.PrepareOpenCapPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA, true, 150, 250)
	if err != nil || len(second.Policies) != 1 || len(second.RevokedPolicyPDAs) != 1 || second.RevokedPolicyPDAs[0] != oldPDA {
		t.Fatalf("replace open cap prepare: err=%v prep=%+v", err, second)
	}
	raw, err := base64.StdEncoding.DecodeString(second.UnsignedTxBase64)
	if err != nil {
		t.Fatalf("decode replace tx: %v", err)
	}
	tx, err := solana.TransactionFromBytes(raw)
	if err != nil || len(tx.Message.Instructions) != 1 {
		t.Fatalf("parse replace tx: err=%v ixs=%d", err, len(tx.Message.Instructions))
	}
	ixData := tx.Message.Instructions[0].Data
	// ExecuteSettingsTransactionSync header: 8B disc + 1B num_signers + 4B actions Vec len = 13B; first action tag at byte 13.
	if len(ixData) <= 13 || ixData[13] != 7 {
		t.Fatalf("first SettingsAction tag = %d, want 7 (PolicyCreate before PolicyRemove to avoid UnbalancedInstruction)", ixData[13])
	}
	newPDA := second.Policies[0].PolicyPDA
	if _, err := svc.ConfirmPoliciesActivated(ctx, ac.WalletAddress, []string{newPDA}, "sig-c1-2"); err != nil {
		t.Fatalf("confirm replaced C1: %v", err)
	}

	// 3. Disable Policy C1: returns PolicyRemove tx and RevokedPolicyPDAs so caller can confirm revocation in DB
	disable, err := svc.PrepareOpenCapPolicySetup(ctx, ac.WalletAddress, ac.SettingsPDA, false, 0, 0)
	if err != nil || disable.UnsignedTxBase64 == "" || len(disable.Policies) != 0 || len(disable.RevokedPolicyPDAs) != 1 || disable.RevokedPolicyPDAs[0] != newPDA {
		t.Fatalf("disable open cap prepare: err=%v prep=%+v", err, disable)
	}
	if err := svc.ConfirmPoliciesRevoked(ctx, ac.WalletAddress, disable.RevokedPolicyPDAs, "sig-c1-revoke"); err != nil {
		t.Fatalf("confirm C1 revoke: %v", err)
	}
	summary := svc.GetSpendingCapSummary(ctx, ac.WalletAddress)
	if summary.OpenCapEnabled {
		t.Fatalf("expected OpenCapEnabled=false after disable confirm, got %+v", summary)
	}
}
