package earnreconcile

import (
	"context"
	"testing"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/solana-foundation/solana-go/v2"
)

func TestCleanupUnanchoredAndSplitConsolidationDB(t *testing.T) {
	pool := openReconcileTestPool(t)
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS loyal_yield.earn_earnings_snapshots (
			cluster TEXT NOT NULL,
			wallet_address TEXT NOT NULL,
			settings TEXT NOT NULL,
			vault_index SMALLINT NOT NULL,
			timezone TEXT NOT NULL,
			payload JSONB NOT NULL DEFAULT '{}'::jsonb
		)`); err != nil {
		t.Fatalf("create earn_earnings_snapshots: %v", err)
	}

	usdc := solana.MustPublicKeyFromBase58(fleet.USDCMint)
	market := testPubkey(50)
	lma := testPubkey(51)
	reserveA := testPubkey(52)
	reserveB := testPubkey(53)
	obligation := testPubkey(54)

	tOpen := time.Date(2026, 7, 14, 3, 0, 0, 0, time.UTC)
	tAug24 := time.Date(2026, 8, 24, 14, 0, 0, 0, time.UTC)
	tSep15 := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)

	seedInit := func(wallet, vault, settings, reserve solana.PublicKey, sig string, slot, amt, prin, cur int64, at time.Time) (int64, int64) {
		var depID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_deposits (
				deposit_signature, policy_signature, confirmed_slot, wallet_address, smart_account_address,
				settings, vault_index, vault_pubkey, policy_id, policy_account, policy_seed,
				target_reserve, market, liquidity_mint, deposit_mint, principal_amount_raw, confirmed_at
			) VALUES ($1, 'policy_sig', $2, $3, $4, $5, 1, $4, 7, 'policy_acct', 1, $6, $7, $8, $8, $9, $10)
			RETURNING id`,
			sig, slot, wallet.String(), vault.String(), settings.String(),
			reserve.String(), market.String(), usdc.String(), amt, at,
		).Scan(&depID); err != nil {
			t.Fatalf("seed init dep: %v", err)
		}
		var posID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_positions (
				wallet_address, smart_account_address, settings, vault_index, vault_pubkey,
				policy_id, policy_account, policy_seed, initial_reserve, initial_market, initial_liquidity_mint,
				deposit_mint, principal_amount_raw, first_deposit_signature, last_deposit_signature,
				last_confirmed_slot, status, created_at, updated_at,
				current_reserve, current_market, current_liquidity_mint, current_amount_raw, current_observed_slot, current_observed_at
			) VALUES ($1, $2, $3, 1, $2, 7, 'policy_acct', 1, $4, $5, $6, $6, $7, $8, $8, $9, 'active', $10, $10, $4, $5, $6, $11, $9, $10)
			RETURNING id`,
			wallet.String(), vault.String(), settings.String(),
			reserve.String(), market.String(), usdc.String(), prin, sig, slot, at, cur,
		).Scan(&posID); err != nil {
			t.Fatalf("seed pos: %v", err)
		}
		var heID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_holding_events (
				position_id, event_type, reserve, market, liquidity_mint,
				amount_raw, principal_delta_raw, holding_delta_raw, observed_slot, observed_at,
				source_signature, source_deposit_id
			) VALUES ($1, 'deposit_initialized', $2, $3, $4, $5, $5, $5, $6, $7, $8, $9)
			RETURNING id`,
			posID, reserve.String(), market.String(), usdc.String(), amt, slot, at, sig, depID,
		).Scan(&heID); err != nil {
			t.Fatalf("seed init he: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE loyal_yield.user_yield_positions SET last_holding_event_id = $2 WHERE id = $1`, posID, heID); err != nil {
			t.Fatalf("link init he: %v", err)
		}
		return posID, heID
	}

	addDep := func(posID int64, wallet, vault, settings, reserve solana.PublicKey, sig string, slot, amt, holdAmt int64, at time.Time) {
		var depID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_deposits (
				deposit_signature, policy_signature, confirmed_slot, wallet_address, smart_account_address,
				settings, vault_index, vault_pubkey, policy_id, policy_account, policy_seed,
				target_reserve, market, liquidity_mint, deposit_mint, principal_amount_raw, confirmed_at
			) VALUES ($1, 'policy_sig', $2, $3, $4, $5, 1, $4, 7, 'policy_acct', 1, $6, $7, $8, $8, $9, $10)
			RETURNING id`,
			sig, slot, wallet.String(), vault.String(), settings.String(),
			reserve.String(), market.String(), usdc.String(), amt, at,
		).Scan(&depID); err != nil {
			t.Fatalf("add dep: %v", err)
		}
		var heID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_holding_events (
				position_id, event_type, reserve, market, liquidity_mint,
				amount_raw, principal_delta_raw, holding_delta_raw, observed_slot, observed_at,
				source_signature, source_deposit_id
			) VALUES ($1, 'deposit_top_up', $2, $3, $4, $5, $6, 0, $7, $8, $9, $10)
			RETURNING id`,
			posID, reserve.String(), market.String(), usdc.String(), holdAmt, amt, slot, at, sig, depID,
		).Scan(&heID); err != nil {
			t.Fatalf("add dep he: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE loyal_yield.user_yield_positions SET last_deposit_signature = $2, last_confirmed_slot = GREATEST(last_confirmed_slot, $3), last_holding_event_id = $4 WHERE id = $1`, posID, sig, slot, heID); err != nil {
			t.Fatalf("update pos dep: %v", err)
		}
	}

	addWd := func(posID int64, wallet, vault, settings, reserve solana.PublicKey, sig string, slot, amt, pDelta, holdAmt int64, srcType string, at time.Time) {
		var wdID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_withdrawals (
				withdrawal_signature, confirmed_slot, wallet_address, smart_account_address,
				settings, vault_index, vault_pubkey, policy_id, policy_account, policy_seed,
				target_reserve, market, liquidity_mint, withdrawn_amount_raw, mode, confirmed_at, source_type
			) VALUES ($1, $2, $3, $4, $5, 1, $4, 7, 'policy_acct', 1, $6, $7, $8, $9, 'partial', $10, $11)
			RETURNING id`,
			sig, slot, wallet.String(), vault.String(), settings.String(),
			reserve.String(), market.String(), usdc.String(), amt, at, srcType,
		).Scan(&wdID); err != nil {
			t.Fatalf("add wd: %v", err)
		}
		var heID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_holding_events (
				position_id, event_type, reserve, market, liquidity_mint,
				amount_raw, principal_delta_raw, holding_delta_raw, observed_slot, observed_at,
				source_signature, source_withdrawal_id
			) VALUES ($1, 'withdrawal_partial', $2, $3, $4, $5, $6, 0, $7, $8, $9, $10)
			RETURNING id`,
			posID, reserve.String(), market.String(), usdc.String(), holdAmt, pDelta, slot, at, sig, wdID,
		).Scan(&heID); err != nil {
			t.Fatalf("add wd he: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE loyal_yield.user_yield_positions SET last_confirmed_slot = GREATEST(last_confirmed_slot, $2), last_holding_event_id = $3 WHERE id = $1`, posID, slot, heID); err != nil {
			t.Fatalf("update pos wd: %v", err)
		}
	}

	// Case 1: Aug 24 unanchored bogus deposit + bogus withdrawal with positive pdelta (5d2eKY7m-style).
	w1, v1, s1 := testPubkey(141), testPubkey(142), testPubkey(143)
	pos1, pos1InitHe := seedInit(w1, v1, s1, reserveA, "u_dep_real", 432_770_883, 5_010_000, 3_600_000_000, 5_034_546, tOpen)
	addDep(pos1, w1, v1, s1, reserveA, "u_dep_bogus1", 441_415_659, 1_527_721_568, 5_034_511, tAug24)
	addWd(pos1, w1, v1, s1, reserveA, "u_wd_bogus1", 441_416_903, 1_532_731_568, 267_268_432, 5_034_515, "chain_snapshot", tAug24.Add(time.Minute))
	addDep(pos1, w1, v1, s1, reserveA, "u_dep_bogus2", 441_417_001, 3_600_000_000, 5_034_515, tAug24.Add(2*time.Minute))

	// Case 2: Multi-active-position split (AZZ6hmZm-style: pos2a has $1,917 stuck; pos2b got the $2,000 withdrawal).
	w2, v2, s2 := testPubkey(151), testPubkey(152), testPubkey(153)
	pos2a, _ := seedInit(w2, v2, s2, reserveA, "sp_dep_a", 430_000_000, 1_917_630_242, 1_917_630_242, 1_360, tOpen)
	pos2b, _ := seedInit(w2, v2, s2, reserveB, "sp_dep_b", 446_000_000, 100_000_000, 0, 71_181, tSep15)
	addWd(pos2b, w2, v2, s2, reserveB, "sp_wd_full", 450_000_000, 2_050_000_000, -100_000_000, 71_181, "chain_snapshot", tSep15.Add(24*time.Hour))

	// Case 3: Combined split + unanchored + missing real withdrawal.
	w3, v3, s3, ata3 := testPubkey(161), testPubkey(162), testPubkey(163), testPubkey(164)
	pos3a, _ := seedInit(w3, v3, s3, reserveA, "cb_dep_a", 431_000_000, 100_000_000, 300_000_000, 0, tOpen)
	addDep(pos3a, w3, v3, s3, reserveA, "cb_dep_bogus", 441_400_000, 200_000_000, 100_000_000, tAug24)
	pos3b, _ := seedInit(w3, v3, s3, reserveB, "cb_dep_b", 446_000_000, 50_000_000, 50_000_000, 50_000_000, tSep15)

	// Case 4: Candidate "unanchored" sig that VerifyUnanchored proves IS actually anchored -> must remain needs_review!
	w4, v4, s4 := testPubkey(171), testPubkey(172), testPubkey(173)
	pos4, _ := seedInit(w4, v4, s4, reserveA, "anc_dep_1", 432_000_000, 10_000_000, 110_000_000, 10_000_000, tOpen)
	addDep(pos4, w4, v4, s4, reserveA, "anc_dep_2", 441_400_000, 100_000_000, 10_000_000, tAug24)

	scanner := &fakeChainReader{
		liveByVault: map[solana.PublicKey]int64{
			v1: 5_109_013,
			v2: 71_181,
			v3: 50_100_000,
			v4: 10_100_000,
		},
		extraVaultSigs: map[solana.PublicKey][]string{
			v1: {"u_dep_real"},
			v2: {"sp_dep_a", "sp_dep_b", "sp_wd_full"},
			v3: {"cb_dep_a", "cb_dep_b"},
			v4: {"anc_dep_1"},
		},
		execsByVault: map[solana.PublicKey][]FetchedExecution{
			v3: {
				{Signature: "cb_wd_missing", Execution: makeKaminoWithdrawExec(447_000_000, tSep15.Add(time.Hour), w3, v3, obligation, market, lma, reserveA, usdc, ata3, 100_000_000, false)},
			},
		},
		anchoredSigs: map[string]bool{
			"anc_dep_2": true,
		},
	}

	// Seed stale earnings cache rows for all 4 vaults: cleaned vaults (w1-w3)
	// must be invalidated while untouched w4 remains cached.
	for _, entry := range []struct {
		w, s solana.PublicKey
	}{{w1, s1}, {w2, s2}, {w3, s3}, {w4, s4}} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO loyal_yield.earn_earnings_snapshots (cluster, wallet_address, settings, vault_index, timezone)
			VALUES ('mainnet-beta', $1, $2, 1, 'UTC')`,
			entry.w.String(), entry.s.String(),
		); err != nil {
			t.Fatalf("seed earnings cache: %v", err)
		}
	}

	rec := NewReconciler(pool, scanner)

	// 1. Audit with PlanCleanup=true must classify: 1 clean_unanchored_cleanup, 2 clean_split_consolidation, 1 needs_review.
	auditRep, err := rec.Run(ctx, Options{Mode: "audit", PlanCleanup: true, Concurrency: 2})
	if err != nil {
		t.Fatalf("audit with cleanup: %v", err)
	}
	if auditRep.CleanUnanchoredCleanup != 1 || auditRep.CleanSplitConsolidation != 2 || auditRep.NeedsReview != 1 {
		t.Fatalf("unexpected cleanup audit counts: %+v", auditRep)
	}

	// 2. Apply WITHOUT opt-in flags must touch ZERO vaults!
	noOptRep, err := rec.Run(ctx, Options{Mode: "apply", PlanCleanup: true, Concurrency: 2})
	if err != nil {
		t.Fatalf("apply without opt-in: %v", err)
	}
	if noOptRep.Applied != 0 {
		t.Fatalf("expected 0 applied without opt-in flags, got %d", noOptRep.Applied)
	}

	// 3. Apply WITH --apply-unanchored and --apply-splits executes all 3 cleanups atomically and skips v4.
	applyRep, err := rec.Run(ctx, Options{
		Mode:            "apply",
		ApplyUnanchored: true,
		ApplySplits:     true,
		Concurrency:     2,
	})
	if err != nil {
		t.Fatalf("apply cleanup: %v", err)
	}
	if applyRep.Applied != 3 || applyRep.ApplyFailed != 0 || applyRep.NeedsReview != 1 {
		t.Fatalf("unexpected cleanup apply counts: %+v", applyRep)
	}

	// Verify Case 1: principal restored to 5_010_000, bogus rows deleted, last_holding_event_id restored to pos1InitHe.
	var p1Prin, p1LastHe int64
	var p1LastSig string
	if err := pool.QueryRow(ctx, `SELECT principal_amount_raw, last_holding_event_id, last_deposit_signature FROM loyal_yield.user_yield_positions WHERE id = $1`, pos1).Scan(&p1Prin, &p1LastHe, &p1LastSig); err != nil {
		t.Fatalf("check pos1: %v", err)
	}
	if p1Prin != 5_010_000 || p1LastHe != pos1InitHe || p1LastSig != "u_dep_real" {
		t.Fatalf("pos1 got prin=%d lastHe=%d (want %d) lastSig=%q", p1Prin, p1LastHe, pos1InitHe, p1LastSig)
	}

	// Verify Case 2: consolidated into pos2a with principal = 0, pos2b deleted, 0 deposit_initialized duplicates.
	var v2PosCount int
	var p2Prin int64
	if err := pool.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(principal_amount_raw), -1) FROM loyal_yield.user_yield_positions WHERE settings = $1`, s2.String()).Scan(&v2PosCount, &p2Prin); err != nil {
		t.Fatalf("check v2: %v", err)
	}
	if v2PosCount != 1 || p2Prin != 0 {
		t.Fatalf("v2 got posCount=%d prin=%d, want 1 and 0", v2PosCount, p2Prin)
	}
	var initCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM loyal_yield.user_yield_position_holding_events WHERE position_id = $1 AND event_type = 'deposit_initialized'`, pos2a).Scan(&initCount); err != nil {
		t.Fatalf("check v2 init count: %v", err)
	}
	if initCount != 1 {
		t.Fatalf("v2 deposit_initialized count = %d, want 1", initCount)
	}

	// Verify Case 3: consolidated into pos3a, bogus deposit deleted, missing -100M withdrawal inserted -> principal = 50_000_000.
	var v3PosCount int
	var p3Prin int64
	if err := pool.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(principal_amount_raw), -1) FROM loyal_yield.user_yield_positions WHERE settings = $1`, s3.String()).Scan(&v3PosCount, &p3Prin); err != nil {
		t.Fatalf("check v3: %v", err)
	}
	if v3PosCount != 1 || p3Prin != 50_000_000 {
		t.Fatalf("v3 got posCount=%d prin=%d, want 1 and 50000000", v3PosCount, p3Prin)
	}
	_ = pos2b
	_ = pos3b

	// Verify Case 4 was untouched.
	var p4Prin int64
	if err := pool.QueryRow(ctx, `SELECT principal_amount_raw FROM loyal_yield.user_yield_positions WHERE id = $1`, pos4).Scan(&p4Prin); err != nil {
		t.Fatalf("check pos4: %v", err)
	}
	if p4Prin != 110_000_000 {
		t.Fatalf("pos4 mutated unexpectedly: prin=%d", p4Prin)
	}

	// Verify stale earnings cache rows were purged for w1-w3 and kept for untouched w4.
	var remainingCacheWallets []string
	rows, err := pool.Query(ctx, `SELECT wallet_address FROM loyal_yield.earn_earnings_snapshots ORDER BY wallet_address`)
	if err != nil {
		t.Fatalf("query earnings cache: %v", err)
	}
	for rows.Next() {
		var w string
		if err := rows.Scan(&w); err != nil {
			t.Fatalf("scan earnings cache: %v", err)
		}
		remainingCacheWallets = append(remainingCacheWallets, w)
	}
	rows.Close()
	if len(remainingCacheWallets) != 1 || remainingCacheWallets[0] != w4.String() {
		t.Fatalf("expected only untouched w4 in earnings cache, got %v", remainingCacheWallets)
	}

	// 4. Re-auditing the 3 cleaned wallets must report already_clean (idempotent).
	reaudit, err := rec.Run(ctx, Options{
		Mode:        "audit",
		PlanCleanup: true,
		Wallets:     []string{w1.String(), w2.String(), w3.String()},
	})
	if err != nil {
		t.Fatalf("reaudit cleaned wallets: %v", err)
	}
	if reaudit.AlreadyClean != 3 || reaudit.NeedsReview != 0 {
		t.Fatalf("expected 3 already_clean on reaudit, got %+v", reaudit)
	}
}
