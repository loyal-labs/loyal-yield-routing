package earnreconcile

import (
	"context"
	"encoding/binary"
	"math"
	"testing"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/watch"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
)

func testPubkey(seed byte) solana.PublicKey {
	var b [32]byte
	for i := range b {
		b[i] = seed + byte(i)
	}
	return solana.PublicKeyFromBytes(b[:])
}

func makeKaminoData(disc [8]byte, amount uint64) []byte {
	out := make([]byte, 16)
	copy(out[:8], disc[:])
	binary.LittleEndian.PutUint64(out[8:16], amount)
	return out
}

func buildExec(
	slot uint64,
	blockTime time.Time,
	signers []solana.PublicKey,
	extraKeys []solana.PublicKey,
	topIxs []solana.CompiledInstruction,
	innerIxs []solana.CompiledInstruction,
	pre, post map[solana.PublicKey]chain.TokenBalance,
) *chain.Execution {
	keys := make([]solana.PublicKey, 0, len(signers)+len(extraKeys))
	keys = append(keys, signers...)
	keys = append(keys, extraKeys...)
	var inner []rpc.InnerInstruction
	if len(innerIxs) > 0 {
		converted := make([]rpc.CompiledInstruction, len(innerIxs))
		for i, ix := range innerIxs {
			converted[i] = rpc.CompiledInstruction{
				ProgramIDIndex: ix.ProgramIDIndex,
				Accounts:       ix.Accounts,
				Data:           ix.Data,
			}
		}
		inner = []rpc.InnerInstruction{{Index: 0, Instructions: converted}}
	}
	tx := &solana.Transaction{
		Message: solana.Message{
			Header: solana.MessageHeader{
				NumRequiredSignatures: uint8(len(signers)),
			},
			AccountKeys:  keys,
			Instructions: topIxs,
		},
	}
	bt := blockTime.UTC()
	return &chain.Execution{
		Receipt: chain.Receipt{
			Slot: slot,
			Keys: keys,
			Pre:  pre,
			Post: post,
		},
		Transaction: tx,
		Inner:       inner,
		BlockTime:   &bt,
	}
}

func TestClassifyExecutionKaminoFlowsAndRejections(t *testing.T) {
	wallet := testPubkey(1)
	vault := testPubkey(2)
	feePayer := testPubkey(3)
	obligation := testPubkey(4)
	market := testPubkey(5)
	lma := testPubkey(6)
	reserve := testPubkey(7)
	reserve2 := testPubkey(8)
	walletATA := testPubkey(9)
	vaultATA := testPubkey(10)
	usdc := solana.MustPublicKeyFromBase58(fleet.USDCMint)
	usdt := solana.MustPublicKeyFromBase58(fleet.USDTMint)
	stables := watch.Stablecoins()
	t0 := time.Date(2026, 8, 28, 10, 30, 7, 0, time.UTC)

	t.Run("partial Kamino WithdrawV2 signed by wallet", func(t *testing.T) {
		// Keys: [0]=wallet, [1]=vault, [2]=obligation, [3]=market, [4]=lma, [5]=reserve, [6]=usdc, [7]=squads, [8]=kamino, [9]=computeBudget
		exec := buildExec(
			442319733, t0,
			[]solana.PublicKey{wallet},
			[]solana.PublicKey{vault, obligation, market, lma, reserve, usdc, squads.ProgramID, kamino.ProgramID, solana.ComputeBudget},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 9, Data: []byte{2, 0, 0, 0, 0}},
				{ProgramIDIndex: 7, Accounts: []uint16{0, 1}, Data: []byte{1}},
			},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 8, Accounts: []uint16{1, 2, 3, 4, 5, 6}, Data: makeKaminoData(kamino.WithdrawV2Discriminator, 167783433)},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 50_000_000},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 251_000_000},
			},
		)
		flow, amb := ClassifyExecution("sig_wd_201", exec, vault, wallet, stables, "", nil)
		if amb != nil {
			t.Fatalf("unexpected ambiguous: %+v", amb)
		}
		if flow == nil {
			t.Fatal("expected withdrawal flow")
		}
		if flow.Kind != FlowWithdrawal || flow.Source != "kamino" || flow.AmountRaw != 201_000_000 || flow.Mode != "partial" {
			t.Fatalf("unexpected flow: %+v", flow)
		}
		if flow.TargetReserve != reserve.String() || flow.Market == nil || *flow.Market != market.String() || flow.LiquidityMint != usdc.String() {
			t.Fatalf("unexpected target metadata: %+v", flow)
		}
	})

	t.Run("full Kamino WithdrawV2 with u64 max and gas sponsor", func(t *testing.T) {
		// Sponsored tx: signers = [feePayer, wallet]
		exec := buildExec(
			447889637, t0,
			[]solana.PublicKey{feePayer, wallet},
			[]solana.PublicKey{vault, obligation, market, lma, reserve, usdc, squads.ProgramID, kamino.ProgramID},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 8, Accounts: []uint16{1, 2}, Data: []byte{1}},
			},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 9, Accounts: []uint16{2, 3, 4, 5, 6, 7}, Data: makeKaminoData(kamino.WithdrawV2Discriminator, math.MaxUint64)},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 0},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 5_072_074_133},
			},
		)
		flow, amb := ClassifyExecution("sig_wd_full", exec, vault, wallet, stables, "", nil)
		if amb != nil || flow == nil {
			t.Fatalf("expected clean full withdrawal, got flow=%+v amb=%+v", flow, amb)
		}
		if flow.Mode != "full" || flow.AmountRaw != 5_072_074_133 {
			t.Fatalf("unexpected full flow: %+v", flow)
		}
	})

	t.Run("Kamino DepositV2 with top-level SPL token transfer", func(t *testing.T) {
		exec := buildExec(
			442297242, t0,
			[]solana.PublicKey{wallet},
			[]solana.PublicKey{vault, obligation, market, lma, reserve, usdc, squads.ProgramID, kamino.ProgramID, solana.TokenProgramID},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 9, Accounts: []uint16{0}, Data: []byte{3}},
				{ProgramIDIndex: 7, Accounts: []uint16{0, 1}, Data: []byte{1}},
			},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 8, Accounts: []uint16{1, 2, 3, 4, 5, 6}, Data: makeKaminoData(kamino.DepositV2Discriminator, 20_000_000)},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 100_000_000},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 80_000_000},
			},
		)
		flow, amb := ClassifyExecution("sig_dep_20", exec, vault, wallet, stables, "", nil)
		if amb != nil || flow == nil {
			t.Fatalf("expected clean deposit, got flow=%+v amb=%+v", flow, amb)
		}
		if flow.Kind != FlowDeposit || flow.Source != "kamino" || flow.AmountRaw != 20_000_000 {
			t.Fatalf("unexpected deposit flow: %+v", flow)
		}
	})

	t.Run("idle withdrawal via Squads with matching vault decrease", func(t *testing.T) {
		mktStr := market.String()
		exec := buildExec(
			442500000, t0,
			[]solana.PublicKey{wallet},
			[]solana.PublicKey{vault, squads.ProgramID, solana.TokenProgramID},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 2, Accounts: []uint16{0, 1}, Data: []byte{1}},
			},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 3, Accounts: []uint16{1, 0}, Data: []byte{3}},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 10_000_000},
				vaultATA:  {Mint: usdc, Owner: vault, Amount: 50_000_000},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 60_000_000},
				vaultATA:  {Mint: usdc, Owner: vault, Amount: 0},
			},
		)
		flow, amb := ClassifyExecution("sig_idle_wd", exec, vault, wallet, stables, reserve.String(), &mktStr)
		if amb != nil || flow == nil {
			t.Fatalf("expected clean idle withdrawal, got flow=%+v amb=%+v", flow, amb)
		}
		if flow.Kind != FlowWithdrawal || flow.Source != "idle" || flow.Mode != "full" || flow.AmountRaw != 50_000_000 {
			t.Fatalf("unexpected idle withdrawal: %+v", flow)
		}
	})

	t.Run("rebalance or vault dust has zero wallet delta and is ignored", func(t *testing.T) {
		exec := buildExec(
			442600000, t0,
			[]solana.PublicKey{feePayer},
			[]solana.PublicKey{vault, solana.TokenProgramID},
			[]solana.CompiledInstruction{{ProgramIDIndex: 2, Data: []byte{3}}},
			nil,
			map[solana.PublicKey]chain.TokenBalance{
				vaultATA: {Mint: usdc, Owner: vault, Amount: 0},
			},
			map[solana.PublicKey]chain.TokenBalance{
				vaultATA: {Mint: usdc, Owner: vault, Amount: 1},
			},
		)
		flow, amb := ClassifyExecution("sig_dust", exec, vault, wallet, stables, "", nil)
		if flow != nil || amb != nil {
			t.Fatalf("expected ignored tx, got flow=%+v amb=%+v", flow, amb)
		}
	})

	t.Run("rejects swap, multi-mint, non-wallet signer, and multi-reserve", func(t *testing.T) {
		// Swap in tx
		swapExec := buildExec(
			442700000, t0,
			[]solana.PublicKey{wallet},
			[]solana.PublicKey{vault, jupiter.ProgramID},
			[]solana.CompiledInstruction{{ProgramIDIndex: 2, Data: []byte{1}}},
			nil,
			map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: usdc, Owner: wallet, Amount: 0}},
			map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: usdc, Owner: wallet, Amount: 10_000_000}},
		)
		if _, amb := ClassifyExecution("sig_swap", swapExec, vault, wallet, stables, "", nil); amb == nil || amb.Reason != "swap_in_tx" {
			t.Fatalf("expected swap_in_tx, got %+v", amb)
		}

		// Multi-mint delta
		walletUSDTATA := testPubkey(11)
		multiMintExec := buildExec(
			442700001, t0,
			[]solana.PublicKey{wallet},
			[]solana.PublicKey{vault, squads.ProgramID},
			[]solana.CompiledInstruction{{ProgramIDIndex: 2, Data: []byte{1}}},
			nil,
			map[solana.PublicKey]chain.TokenBalance{
				walletATA:     {Mint: usdc, Owner: wallet, Amount: 0},
				walletUSDTATA: {Mint: usdt, Owner: wallet, Amount: 0},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA:     {Mint: usdc, Owner: wallet, Amount: 5_000_000},
				walletUSDTATA: {Mint: usdt, Owner: wallet, Amount: 5_000_000},
			},
		)
		if _, amb := ClassifyExecution("sig_multimint", multiMintExec, vault, wallet, stables, "", nil); amb == nil || amb.Reason != "multi_mint_wallet_delta" {
			t.Fatalf("expected multi_mint_wallet_delta, got %+v", amb)
		}

		// Wallet not signer
		nonSignerExec := buildExec(
			442700002, t0,
			[]solana.PublicKey{feePayer},
			[]solana.PublicKey{vault, squads.ProgramID},
			[]solana.CompiledInstruction{{ProgramIDIndex: 2, Data: []byte{1}}},
			nil,
			map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: usdc, Owner: wallet, Amount: 0}},
			map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: usdc, Owner: wallet, Amount: 5_000_000}},
		)
		if _, amb := ClassifyExecution("sig_nonsigner", nonSignerExec, vault, wallet, stables, "", nil); amb == nil || amb.Reason != "wallet_not_signer" {
			t.Fatalf("expected wallet_not_signer, got %+v", amb)
		}

		// Multi-reserve withdrawal
		multiResExec := buildExec(
			442700003, t0,
			[]solana.PublicKey{wallet},
			[]solana.PublicKey{vault, obligation, market, lma, reserve, usdc, reserve2, squads.ProgramID, kamino.ProgramID},
			[]solana.CompiledInstruction{{ProgramIDIndex: 8, Data: []byte{1}}},
			[]solana.CompiledInstruction{
				{ProgramIDIndex: 9, Accounts: []uint16{1, 2, 3, 4, 5, 6}, Data: makeKaminoData(kamino.WithdrawV2Discriminator, 100)},
				{ProgramIDIndex: 9, Accounts: []uint16{1, 2, 3, 4, 7, 6}, Data: makeKaminoData(kamino.WithdrawV2Discriminator, 100)},
			},
			map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: usdc, Owner: wallet, Amount: 0}},
			map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: usdc, Owner: wallet, Amount: 20_000_000}},
		)
		if _, amb := ClassifyExecution("sig_multires", multiResExec, vault, wallet, stables, "", nil); amb == nil || amb.Reason != "multi_reserve_withdrawal" {
			t.Fatalf("expected multi_reserve_withdrawal, got %+v", amb)
		}
	})
}

func int64Ptr(v int64) *int64 { return &v }
func strPtr(v string) *string { return &v }

func TestReplayLedgerSylvainAndMultiPositionScenarios(t *testing.T) {
	base := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)

	t.Run("Sylvain-like -20/+20/-201 before +100/+150 replays 440.544952 -> 250.000000", func(t *testing.T) {
		ledger := VaultLedger{
			Positions: []PositionRow{
				{
					ID:                    8440,
					Status:                "active",
					InitialLiquidityMint:  fleet.USDCMint,
					PrincipalAmountRaw:    440_544_952,
					FirstDepositSignature: "dep_init",
				},
			},
			Deposits: []DepositRow{
				{ID: 1, Signature: "dep_init", ConfirmedSlot: 438_000_000, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 190_544_952, ConfirmedAt: base},
				{ID: 2, Signature: "dep_dec12", ConfirmedSlot: 479_000_000, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 100_000_000, ConfirmedAt: base.Add(120 * 24 * time.Hour)},
				{ID: 3, Signature: "dep_dec15", ConfirmedSlot: 480_000_000, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 150_000_000, ConfirmedAt: base.Add(123 * 24 * time.Hour)},
			},
			HoldingEvents: []HoldingEventRow{
				{ID: 10, PositionID: 8440, EventType: "deposit_initialized", LiquidityMint: fleet.USDCMint, AmountRaw: 190_544_952, PrincipalDeltaRaw: int64Ptr(190_544_952), ObservedSlot: 438_000_000, ObservedAt: base, SourceDepositID: int64Ptr(1)},
				{ID: 11, PositionID: 8440, EventType: "deposit_top_up", LiquidityMint: fleet.USDCMint, AmountRaw: 100_000_005, PrincipalDeltaRaw: int64Ptr(100_000_000), ObservedSlot: 479_000_000, ObservedAt: base.Add(120 * 24 * time.Hour), SourceDepositID: int64Ptr(2)},
				{ID: 12, PositionID: 8440, EventType: "deposit_top_up", LiquidityMint: fleet.USDCMint, AmountRaw: 250_000_005, PrincipalDeltaRaw: int64Ptr(150_000_000), ObservedSlot: 480_000_000, ObservedAt: base.Add(123 * 24 * time.Hour), SourceDepositID: int64Ptr(3)},
			},
		}

		pre, err := ReplayLedger(ledger, nil)
		if err != nil {
			t.Fatalf("pre replay: %v", err)
		}
		if pre.TotalPrincipalRaw != 440_544_952 {
			t.Fatalf("pre principal = %d, want 440544952", pre.TotalPrincipalRaw)
		}

		missing := []ChainFlow{
			{Kind: FlowWithdrawal, Source: "kamino", Signature: "wd_20", Slot: 441_902_305, ConfirmedAt: base.Add(12 * 24 * time.Hour), LiquidityMint: fleet.USDCMint, AmountRaw: 20_000_000, Mode: "partial"},
			{Kind: FlowDeposit, Source: "kamino", Signature: "dep_20", Slot: 442_297_242, ConfirmedAt: base.Add(13 * 24 * time.Hour), LiquidityMint: fleet.USDCMint, AmountRaw: 20_000_000},
			{Kind: FlowWithdrawal, Source: "kamino", Signature: "wd_201", Slot: 442_319_733, ConfirmedAt: base.Add(14 * 24 * time.Hour), LiquidityMint: fleet.USDCMint, AmountRaw: 201_000_000, Mode: "partial"},
		}
		assigned, reason := AssignFlowPositions(ledger, missing)
		if reason != "" {
			t.Fatalf("assign positions: %s", reason)
		}
		post, err := ReplayLedger(ledger, assigned)
		if err != nil {
			t.Fatalf("post replay: %v", err)
		}
		if post.TotalPrincipalRaw != 250_000_000 {
			t.Fatalf("post principal = %d, want 250000000", post.TotalPrincipalRaw)
		}
		// The 201 USDC withdrawal clamped 190.544952 -> 0, so its recorded principal delta is -190544952.
		if got := post.SyntheticPrincipalDeltas["wd_201"]; got != -190_544_952 {
			t.Fatalf("wd_201 principal delta = %d, want -190544952", got)
		}
	})

	t.Run("sequential multi-position vault assigns earlier withdrawal uniquely to first position", func(t *testing.T) {
		ledger := VaultLedger{
			Positions: []PositionRow{
				{ID: 6628, Status: "active", InitialLiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 278_110_681, FirstDepositSignature: "d1"},
				{ID: 10076, Status: "active", InitialLiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 362_058_833, FirstDepositSignature: "d2"},
			},
			Deposits: []DepositRow{
				{ID: 1, Signature: "d1", ConfirmedSlot: 432_000_000, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 278_110_681, ConfirmedAt: base},
				{ID: 2, Signature: "d2", ConfirmedSlot: 478_000_000, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 362_058_833, ConfirmedAt: base.Add(100 * 24 * time.Hour)},
			},
			HoldingEvents: []HoldingEventRow{
				{ID: 1, PositionID: 6628, EventType: "deposit_initialized", LiquidityMint: fleet.USDCMint, AmountRaw: 278_110_681, PrincipalDeltaRaw: int64Ptr(278_110_681), ObservedSlot: 432_000_000, ObservedAt: base, SourceDepositID: int64Ptr(1)},
				{ID: 2, PositionID: 10076, EventType: "deposit_initialized", LiquidityMint: fleet.USDCMint, AmountRaw: 362_058_833, PrincipalDeltaRaw: int64Ptr(362_058_833), ObservedSlot: 478_000_000, ObservedAt: base.Add(100 * 24 * time.Hour), SourceDepositID: int64Ptr(2)},
			},
		}

		// Withdrawal at slot 445M occurs before position 10076 opened at 478M -> uniquely pos 6628.
		assigned, reason := AssignFlowPositions(ledger, []ChainFlow{
			{Kind: FlowWithdrawal, Signature: "w1", Slot: 445_000_000, ConfirmedAt: base.Add(20 * 24 * time.Hour), LiquidityMint: fleet.USDCMint, AmountRaw: 280_000_000, Mode: "full"},
		})
		if reason != "" || len(assigned) != 1 || assigned[0].AssignedPositionID != 6628 {
			t.Fatalf("expected unique assignment to 6628, got assigned=%+v reason=%q", assigned, reason)
		}

		// Withdrawal at slot 480M occurs while both active positions exist -> ambiguous.
		_, overlapReason := AssignFlowPositions(ledger, []ChainFlow{
			{Kind: FlowWithdrawal, Signature: "w2", Slot: 480_000_000, ConfirmedAt: base.Add(105 * 24 * time.Hour), LiquidityMint: fleet.USDCMint, AmountRaw: 10_000_000, Mode: "partial"},
		})
		if overlapReason != "ambiguous_multi_position_owner" {
			t.Fatalf("expected ambiguous_multi_position_owner, got %q", overlapReason)
		}
	})

	t.Run("rejects mixed linked and unlinked holding history", func(t *testing.T) {
		ledger := VaultLedger{
			Positions: []PositionRow{{ID: 1, Status: "active", InitialLiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 200}},
			Deposits: []DepositRow{
				{ID: 1, Signature: "d1", ConfirmedSlot: 10, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 100, ConfirmedAt: base},
				{ID: 2, Signature: "d2", ConfirmedSlot: 20, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 100, ConfirmedAt: base.Add(time.Hour)},
			},
			HoldingEvents: []HoldingEventRow{
				{ID: 1, PositionID: 1, EventType: "deposit_initialized", LiquidityMint: fleet.USDCMint, AmountRaw: 100, PrincipalDeltaRaw: int64Ptr(100), ObservedSlot: 10, ObservedAt: base, SourceDepositID: int64Ptr(1)},
			},
		}
		_, err := ReplayLedger(ledger, nil)
		if err == nil || formatReplayError(err) != "principal_history_position_incomplete" {
			t.Fatalf("expected principal_history_position_incomplete, got %v", err)
		}
	})

	t.Run("chain_snapshot withdrawals ignore holding principalDelta and use zero-floored amount", func(t *testing.T) {
		ledger := VaultLedger{
			Positions: []PositionRow{{ID: 1, Status: "active", InitialLiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 0, FirstDepositSignature: "d1"}},
			Deposits: []DepositRow{
				{ID: 1, Signature: "d1", ConfirmedSlot: 10, LiquidityMint: fleet.USDCMint, PrincipalAmountRaw: 100_000_000, ConfirmedAt: base},
			},
			Withdrawals: []WithdrawalRow{
				{ID: 2, Signature: "w1", ConfirmedSlot: 20, LiquidityMint: fleet.USDCMint, WithdrawnAmountRaw: 105_000_000, SourceType: strPtr("chain_snapshot"), Mode: "full", ConfirmedAt: base.Add(time.Hour)},
			},
			HoldingEvents: []HoldingEventRow{
				{ID: 1, PositionID: 1, EventType: "deposit_initialized", LiquidityMint: fleet.USDCMint, AmountRaw: 100_000_000, PrincipalDeltaRaw: int64Ptr(100_000_000), ObservedSlot: 10, ObservedAt: base, SourceDepositID: int64Ptr(1)},
				{ID: 2, PositionID: 1, EventType: "withdrawal_full", LiquidityMint: fleet.USDCMint, AmountRaw: 0, PrincipalDeltaRaw: int64Ptr(-50_000_000), ObservedSlot: 20, ObservedAt: base.Add(time.Hour), SourceWithdrawalID: int64Ptr(2)},
			},
		}
		out, err := ReplayLedger(ledger, nil)
		if err != nil {
			t.Fatalf("replay: %v", err)
		}
		if out.TotalPrincipalRaw != 0 {
			t.Fatalf("expected 0 after chain_snapshot withdrawal, got %d", out.TotalPrincipalRaw)
		}
	})
}

func TestAuditLoadedVaultAutodepositAndUnanchoredDetection(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 7, 9, 4, 0, 0, 0, time.UTC)
	usdc := solana.MustPublicKeyFromBase58(fleet.USDCMint)
	wallet := testPubkey(201)
	vault := testPubkey(202)
	settings := testPubkey(203)
	obligation := testPubkey(204)
	market := testPubkey(205)
	lma := testPubkey(206)
	reserve := testPubkey(207)
	walletATA := testPubkey(208)
	vaultATA := testPubkey(209)
	delegate := testPubkey(210)
	mktStr := market.String()

	makeAutoPullExec := func(slot uint64, at time.Time, amt uint64) *chain.Execution {
		return buildExec(
			slot, at,
			[]solana.PublicKey{delegate},
			[]solana.PublicKey{vault, subscriptionsProgram, squads.ProgramID, solana.TokenProgramID},
			[]solana.CompiledInstruction{{ProgramIDIndex: 3, Data: []byte{1}}},
			[]solana.CompiledInstruction{{ProgramIDIndex: 2, Data: []byte{5}}},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: amt},
				vaultATA:  {Mint: usdc, Owner: vault, Amount: 0},
			},
			map[solana.PublicKey]chain.TokenBalance{
				walletATA: {Mint: usdc, Owner: wallet, Amount: 0},
				vaultATA:  {Mint: usdc, Owner: vault, Amount: amt},
			},
		)
	}

	t.Run("paired and pre-clamp autodeposit pulls do not block clean_repair", func(t *testing.T) {
		ledger := VaultLedger{
			Scope: VaultScope{Settings: settings.String(), VaultIndex: 1, VaultPubkey: vault.String(), WalletAddress: wallet.String()},
			Positions: []PositionRow{
				{
					ID: 1918, Status: "active", WalletAddress: wallet.String(), Settings: settings.String(), VaultIndex: 1, VaultPubkey: vault.String(),
					InitialReserve: reserve.String(), InitialMarket: &mktStr, InitialLiquidityMint: usdc.String(),
					CurrentReserve: reserve.String(), CurrentMarket: &mktStr, CurrentLiquidityMint: usdc.String(),
					PrincipalAmountRaw: 5_032_920_000, CurrentAmountRaw: 5_920_536, FirstDepositSignature: "dep_init",
				},
			},
			Deposits: []DepositRow{
				{ID: 1, Signature: "dep_init", ConfirmedSlot: 431_728_795, LiquidityMint: usdc.String(), PrincipalAmountRaw: 5_026_000_000, ConfirmedAt: base},
				{ID: 2, Signature: "dep_auto", ConfirmedSlot: 431_738_000, LiquidityMint: usdc.String(), PrincipalAmountRaw: 1_000_000, ConfirmedAt: base.Add(time.Minute)},
				{ID: 3, Signature: "dep_dec", ConfirmedSlot: 478_763_867, LiquidityMint: usdc.String(), PrincipalAmountRaw: 5_920_000, ConfirmedAt: base.Add(150 * 24 * time.Hour)},
			},
			HoldingEvents: []HoldingEventRow{
				{ID: 1, PositionID: 1918, EventType: "deposit_initialized", LiquidityMint: usdc.String(), AmountRaw: 5_026_000_000, PrincipalDeltaRaw: int64Ptr(5_026_000_000), ObservedSlot: 431_728_795, ObservedAt: base, SourceDepositID: int64Ptr(1)},
				{ID: 2, PositionID: 1918, EventType: "deposit_top_up", LiquidityMint: usdc.String(), AmountRaw: 5_027_000_000, PrincipalDeltaRaw: int64Ptr(1_000_000), ObservedSlot: 431_738_000, ObservedAt: base.Add(time.Minute), SourceDepositID: int64Ptr(2)},
				{ID: 3, PositionID: 1918, EventType: "deposit_top_up", LiquidityMint: usdc.String(), AmountRaw: 5_920_536, PrincipalDeltaRaw: int64Ptr(5_920_000), ObservedSlot: 478_763_867, ObservedAt: base.Add(150 * 24 * time.Hour), SourceDepositID: int64Ptr(3)},
			},
		}
		scanner := &fakeChainReader{
			liveByVault: map[solana.PublicKey]int64{vault: 6_142_709},
			execsByVault: map[solana.PublicKey][]FetchedExecution{
				vault: {
					// Paired autodeposit pull for dep_auto (slot 431_737_980 -> dep_auto at 431_738_000)
					{Signature: "auto_pull_paired", Execution: makeAutoPullExec(431_737_980, base.Add(50*time.Second), 1_000_000)},
					// Unmatched tiny autodeposit pull before the clamping full withdrawal
					{Signature: "auto_pull_preclamp", Execution: makeAutoPullExec(431_737_990, base.Add(55*time.Second), 129_913)},
					// Full clamping withdrawal
					{Signature: "wd_5072", Execution: makeKaminoWithdrawExec(447_889_637, base.Add(30*24*time.Hour), wallet, vault, obligation, market, lma, reserve, usdc, walletATA, 5_072_074_133, false)},
				},
			},
		}
		rec := NewReconciler(nil, scanner)
		res := rec.AuditLoadedVault(ctx, ledger, DefaultMinExcessRaw, DefaultPostToleranceRaw, true)
		if res.Status != StatusCleanRepair {
			t.Fatalf("expected clean_repair, got %s reasons=%v ambig=%+v", res.Status, res.Reasons, res.AmbiguousTxs)
		}
		if res.PostReplayPrincipalRaw != 5_920_000 {
			t.Fatalf("post principal = %d, want 5920000", res.PostReplayPrincipalRaw)
		}

		// After wd_5072 is persisted, re-auditing must report already_clean (idempotent).
		ledger.Positions[0].PrincipalAmountRaw = 5_920_000
		ledger.Withdrawals = append(ledger.Withdrawals, WithdrawalRow{
			ID: 10, Signature: "wd_5072", ConfirmedSlot: 447_889_637,
			LiquidityMint: usdc.String(), WithdrawnAmountRaw: 5_072_074_133,
			SourceType: strPtr("chain_snapshot"), Mode: "partial", ConfirmedAt: base.Add(30 * 24 * time.Hour),
		})
		ledger.HoldingEvents = append(ledger.HoldingEvents, HoldingEventRow{
			ID: 10, PositionID: 1918, EventType: "withdrawal_partial", LiquidityMint: usdc.String(),
			AmountRaw: 0, PrincipalDeltaRaw: int64Ptr(-5_027_000_000), ObservedSlot: 447_889_637,
			ObservedAt: base.Add(30 * 24 * time.Hour), SourceWithdrawalID: int64Ptr(10),
		})
		recheck := rec.AuditLoadedVault(ctx, ledger, DefaultMinExcessRaw, DefaultPostToleranceRaw, true)
		if recheck.Status != StatusAlreadyClean {
			t.Fatalf("expected already_clean after repair, got %s reasons=%v", recheck.Status, recheck.Reasons)
		}
	})

	t.Run("detects unanchored recorded deposits as needs_review", func(t *testing.T) {
		ledger := VaultLedger{
			Scope: VaultScope{Settings: settings.String(), VaultIndex: 1, VaultPubkey: vault.String(), WalletAddress: wallet.String()},
			Positions: []PositionRow{
				{
					ID: 8197, Status: "active", WalletAddress: wallet.String(), Settings: settings.String(), VaultIndex: 1, VaultPubkey: vault.String(),
					InitialReserve: reserve.String(), InitialMarket: &mktStr, InitialLiquidityMint: usdc.String(),
					CurrentReserve: reserve.String(), CurrentMarket: &mktStr, CurrentLiquidityMint: usdc.String(),
					PrincipalAmountRaw: 1_010_000_000, CurrentAmountRaw: 10_046_278, FirstDepositSignature: "dep_real",
				},
			},
			Deposits: []DepositRow{
				{ID: 1, Signature: "dep_real", ConfirmedSlot: 433_248_695, LiquidityMint: usdc.String(), PrincipalAmountRaw: 10_000_000, ConfirmedAt: base},
				{ID: 2, Signature: "dep_bogus_aug24", ConfirmedSlot: 441_363_293, LiquidityMint: usdc.String(), PrincipalAmountRaw: 1_000_000_000, ConfirmedAt: base.Add(40 * 24 * time.Hour)},
			},
			HoldingEvents: []HoldingEventRow{
				{ID: 1, PositionID: 8197, EventType: "deposit_initialized", LiquidityMint: usdc.String(), AmountRaw: 10_000_000, PrincipalDeltaRaw: int64Ptr(10_000_000), ObservedSlot: 433_248_695, ObservedAt: base, SourceDepositID: int64Ptr(1)},
				{ID: 2, PositionID: 8197, EventType: "deposit_top_up", LiquidityMint: usdc.String(), AmountRaw: 10_046_278, PrincipalDeltaRaw: int64Ptr(1_000_000_000), ObservedSlot: 441_363_293, ObservedAt: base.Add(40 * 24 * time.Hour), SourceDepositID: int64Ptr(2)},
			},
		}
		scanner := &fakeChainReader{
			liveByVault:    map[solana.PublicKey]int64{vault: 10_195_254},
			extraVaultSigs: map[solana.PublicKey][]string{vault: {"dep_real"}},
		}
		rec := NewReconciler(nil, scanner)
		res := rec.AuditLoadedVault(ctx, ledger, DefaultMinExcessRaw, DefaultPostToleranceRaw, true)
		if res.Status != StatusNeedsReview {
			t.Fatalf("expected needs_review, got %s", res.Status)
		}
		if len(res.UnanchoredRecordedSigs) != 1 || res.UnanchoredRecordedSigs[0] != "deposit:dep_bogus_aug24" {
			t.Fatalf("expected unanchored deposit:dep_bogus_aug24, got %v", res.UnanchoredRecordedSigs)
		}
	})
}
