package earnreconcile

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
)

type fakeChainReader struct {
	liveByVault    map[solana.PublicKey]int64
	execsByVault   map[solana.PublicKey][]FetchedExecution
	extraVaultSigs map[solana.PublicKey][]string
	anchoredSigs   map[string]bool
}

func (f *fakeChainReader) ScanUnrecordedExecutions(_ context.Context, vaultKey solana.PublicKey, minSlot uint64, known map[string]struct{}) (ScannedHistory, error) {
	all := f.execsByVault[vaultKey]
	out := ScannedHistory{
		AllVaultSignatures: make(map[string]struct{}),
	}
	if f.extraVaultSigs == nil {
		for sig := range known {
			out.AllVaultSignatures[sig] = struct{}{}
		}
	} else {
		for _, sig := range f.extraVaultSigs[vaultKey] {
			out.AllVaultSignatures[sig] = struct{}{}
		}
	}
	for _, item := range all {
		out.ScannedSignatures++
		if item.Execution == nil || item.Execution.Slot < minSlot || item.Execution.Err != nil {
			continue
		}
		out.AllVaultSignatures[item.Signature] = struct{}{}
		if _, ok := known[item.Signature]; ok {
			continue
		}
		out.Executions = append(out.Executions, item)
	}
	return out, nil
}

func (f *fakeChainReader) ReadLiveVaultValue(_ context.Context, vaultKey solana.PublicKey) (int64, uint64, error) {
	return f.liveByVault[vaultKey], 481_000_000, nil
}

func (f *fakeChainReader) VerifyUnanchored(_ context.Context, _, _ solana.PublicKey, signatures []string) (provenUnanchored, anchored []string, err error) {
	for _, sig := range signatures {
		if f.anchoredSigs[sig] {
			anchored = append(anchored, sig)
		} else {
			provenUnanchored = append(provenUnanchored, sig)
		}
	}
	return provenUnanchored, anchored, nil
}

func openReconcileTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("EARN_RECONCILE_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("EARN_RECONCILE_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open test pool: %v", err)
	}
	t.Cleanup(pool.Close)
	setupReconcileTestSchema(t, ctx, pool)
	return pool
}

func setupReconcileTestSchema(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	ddl := `
DROP SCHEMA IF EXISTS loyal_yield CASCADE;
CREATE SCHEMA loyal_yield;

CREATE TYPE loyal_yield.yield_position_status AS ENUM ('active', 'closed');
CREATE TYPE loyal_yield.user_yield_holding_event_type AS ENUM (
	'deposit_initialized',
	'deposit_top_up',
	'withdrawal_partial',
	'withdrawal_full',
	'rebalance_confirmed',
	'snapshot_reconciled'
);

CREATE TABLE loyal_yield.managed_vaults (
	id BIGSERIAL PRIMARY KEY,
	settings TEXT NOT NULL,
	vault_index SMALLINT NOT NULL,
	vault_pubkey TEXT NOT NULL,
	active BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE loyal_yield.vault_position_snapshots (
	id BIGSERIAL PRIMARY KEY,
	vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id),
	observed_slot BIGINT NOT NULL,
	observed_at TIMESTAMPTZ NOT NULL,
	is_current BOOLEAN NOT NULL DEFAULT TRUE,
	context JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE loyal_yield.vault_position_snapshot_positions (
	id BIGSERIAL PRIMARY KEY,
	snapshot_id BIGINT NOT NULL REFERENCES loyal_yield.vault_position_snapshots(id),
	reserve TEXT NOT NULL,
	liquidity_mint TEXT NOT NULL,
	amount_raw BIGINT NOT NULL,
	has_value BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE loyal_yield.vault_reserve_positions_current (
	vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id),
	reserve TEXT NOT NULL,
	amount_raw BIGINT NOT NULL,
	planning_metadata JSONB,
	PRIMARY KEY (vault_id, reserve)
);

CREATE TABLE loyal_yield.vault_idle_token_balances_current (
	vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id),
	mint TEXT NOT NULL,
	amount_raw BIGINT NOT NULL,
	PRIMARY KEY (vault_id, mint)
);

CREATE TABLE loyal_yield.user_yield_position_deposits (
	id BIGSERIAL PRIMARY KEY,
	deposit_signature TEXT NOT NULL UNIQUE,
	policy_signature TEXT NOT NULL,
	confirmed_slot BIGINT NOT NULL,
	wallet_address TEXT NOT NULL,
	smart_account_address TEXT NOT NULL,
	settings TEXT NOT NULL,
	vault_index SMALLINT NOT NULL,
	vault_pubkey TEXT NOT NULL,
	policy_id BIGINT NOT NULL,
	policy_account TEXT NOT NULL,
	policy_seed BIGINT NOT NULL,
	target_reserve TEXT NOT NULL,
	market TEXT,
	liquidity_mint TEXT NOT NULL,
	target_supply_apy_bps BIGINT,
	deposit_mint TEXT NOT NULL,
	principal_amount_raw BIGINT NOT NULL,
	confirmed_at TIMESTAMPTZ NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE loyal_yield.user_yield_position_withdrawals (
	id BIGSERIAL PRIMARY KEY,
	withdrawal_signature TEXT NOT NULL UNIQUE,
	confirmed_slot BIGINT NOT NULL,
	wallet_address TEXT NOT NULL,
	smart_account_address TEXT NOT NULL,
	settings TEXT NOT NULL,
	vault_index SMALLINT NOT NULL,
	vault_pubkey TEXT NOT NULL,
	policy_id BIGINT NOT NULL,
	policy_account TEXT NOT NULL,
	policy_seed BIGINT NOT NULL,
	target_reserve TEXT NOT NULL,
	market TEXT,
	liquidity_mint TEXT NOT NULL,
	withdrawn_amount_raw BIGINT NOT NULL,
	mode TEXT NOT NULL,
	confirmed_at TIMESTAMPTZ NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	reserve_withdrawals JSONB NOT NULL DEFAULT '[]'::jsonb,
	source_type TEXT,
	source_id TEXT,
	source_metadata JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE loyal_yield.user_yield_positions (
	id BIGSERIAL PRIMARY KEY,
	wallet_address TEXT NOT NULL,
	smart_account_address TEXT NOT NULL,
	settings TEXT NOT NULL,
	vault_index SMALLINT NOT NULL,
	vault_pubkey TEXT NOT NULL,
	policy_id BIGINT NOT NULL,
	policy_account TEXT NOT NULL,
	policy_seed BIGINT NOT NULL,
	initial_reserve TEXT NOT NULL,
	initial_market TEXT,
	initial_liquidity_mint TEXT NOT NULL,
	deposit_mint TEXT NOT NULL,
	principal_amount_raw BIGINT NOT NULL,
	first_deposit_signature TEXT NOT NULL,
	last_deposit_signature TEXT NOT NULL,
	last_confirmed_slot BIGINT NOT NULL,
	status loyal_yield.yield_position_status NOT NULL,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	current_reserve TEXT NOT NULL,
	current_market TEXT,
	current_liquidity_mint TEXT NOT NULL,
	current_amount_raw BIGINT NOT NULL,
	current_observed_slot BIGINT NOT NULL,
	current_observed_at TIMESTAMPTZ NOT NULL,
	last_holding_event_id BIGINT,
	UNIQUE (settings, vault_index, initial_reserve)
);

CREATE TABLE loyal_yield.user_yield_position_holding_events (
	id BIGSERIAL PRIMARY KEY,
	position_id BIGINT NOT NULL REFERENCES loyal_yield.user_yield_positions(id),
	event_type loyal_yield.user_yield_holding_event_type NOT NULL,
	reserve TEXT NOT NULL,
	market TEXT,
	liquidity_mint TEXT NOT NULL,
	amount_raw BIGINT NOT NULL,
	principal_delta_raw BIGINT,
	holding_delta_raw BIGINT,
	observed_slot BIGINT NOT NULL,
	observed_at TIMESTAMPTZ NOT NULL,
	source_signature TEXT,
	source_deposit_id BIGINT REFERENCES loyal_yield.user_yield_position_deposits(id),
	source_withdrawal_id BIGINT REFERENCES loyal_yield.user_yield_position_withdrawals(id),
	source_snapshot_id BIGINT REFERENCES loyal_yield.vault_position_snapshots(id),
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	CONSTRAINT provenance_chk CHECK (
		source_signature IS NOT NULL OR source_deposit_id IS NOT NULL OR
		source_withdrawal_id IS NOT NULL OR source_snapshot_id IS NOT NULL
	)
);
ALTER TABLE loyal_yield.user_yield_positions
	ADD CONSTRAINT pos_last_holding_fk FOREIGN KEY (last_holding_event_id)
	REFERENCES loyal_yield.user_yield_position_holding_events(id);
`
	if _, err := pool.Exec(ctx, ddl); err != nil {
		t.Fatalf("setup schema: %v", err)
	}
}

func makeKaminoWithdrawExec(slot uint64, at time.Time, wallet, vault, obligation, market, lma, reserve, mint, walletATA solana.PublicKey, amount uint64, full bool) *chain.Execution {
	colArg := amount
	if full {
		colArg = math.MaxUint64
	}
	return buildExec(
		slot, at,
		[]solana.PublicKey{wallet},
		[]solana.PublicKey{vault, obligation, market, lma, reserve, mint, squads.ProgramID, kamino.ProgramID},
		[]solana.CompiledInstruction{{ProgramIDIndex: 7, Accounts: []uint16{0, 1}, Data: []byte{1}}},
		[]solana.CompiledInstruction{{ProgramIDIndex: 8, Accounts: []uint16{1, 2, 3, 4, 5, 6}, Data: makeKaminoData(kamino.WithdrawV2Discriminator, colArg)}},
		map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: mint, Owner: wallet, Amount: 0}},
		map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: mint, Owner: wallet, Amount: amount}},
	)
}

func makeKaminoDepositExec(slot uint64, at time.Time, wallet, vault, obligation, market, lma, reserve, mint, walletATA solana.PublicKey, amount uint64) *chain.Execution {
	return buildExec(
		slot, at,
		[]solana.PublicKey{wallet},
		[]solana.PublicKey{vault, obligation, market, lma, reserve, mint, squads.ProgramID, kamino.ProgramID, solana.TokenProgramID},
		[]solana.CompiledInstruction{
			{ProgramIDIndex: 9, Accounts: []uint16{0}, Data: []byte{3}},
			{ProgramIDIndex: 7, Accounts: []uint16{0, 1}, Data: []byte{1}},
		},
		[]solana.CompiledInstruction{{ProgramIDIndex: 8, Accounts: []uint16{1, 2, 3, 4, 5, 6}, Data: makeKaminoData(kamino.DepositV2Discriminator, amount)}},
		map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: mint, Owner: wallet, Amount: amount}},
		map[solana.PublicKey]chain.TokenBalance{walletATA: {Mint: mint, Owner: wallet, Amount: 0}},
	)
}

func TestReconcilerAuditApplyAndIdempotencyDB(t *testing.T) {
	pool := openReconcileTestPool(t)
	ctx := context.Background()

	usdc := solana.MustPublicKeyFromBase58(fleet.USDCMint)
	market := testPubkey(40)
	lma := testPubkey(41)
	reserveA := testPubkey(42)
	reserveB := testPubkey(43)
	obligation := testPubkey(44)

	// Vault 1: Sylvain-style (-20 / +20 / -201 missing before +100 / +150).
	w1, v1, s1, ata1 := testPubkey(101), testPubkey(102), testPubkey(103), testPubkey(104)
	// Vault 2: wd_cnt = 0 (zero existing withdrawals, full missed withdrawal before $5.92 deposit).
	w2, v2, s2, ata2 := testPubkey(111), testPubkey(112), testPubkey(113), testPubkey(114)
	// Vault 3: Sequential multi-position vault (pos1 drifted in Aug, pos2 opened in Dec).
	w3, v3, s3, ata3 := testPubkey(121), testPubkey(122), testPubkey(123), testPubkey(124)
	// Vault 4: Ambiguous swap tx -> needs_review, must NOT be mutated by --apply.
	w4, v4, s4, ata4 := testPubkey(131), testPubkey(132), testPubkey(133), testPubkey(134)

	tOpen := time.Date(2026, 8, 14, 10, 0, 0, 0, time.UTC)
	tDec := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	seedPosition := func(wallet, vault, settings solana.PublicKey, reserve solana.PublicKey, initSig string, initSlot int64, initAmt int64, principal int64, curAmt int64, curSlot int64) (int64, int64) {
		var depID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_deposits (
				deposit_signature, policy_signature, confirmed_slot, wallet_address, smart_account_address,
				settings, vault_index, vault_pubkey, policy_id, policy_account, policy_seed,
				target_reserve, market, liquidity_mint, deposit_mint, principal_amount_raw, confirmed_at
			) VALUES ($1, 'policy_sig', $2, $3, $4, $5, 1, $4, 7, 'policy_acct', 1, $6, $7, $8, $8, $9, $10)
			RETURNING id`,
			initSig, initSlot, wallet.String(), vault.String(), settings.String(),
			reserve.String(), market.String(), usdc.String(), initAmt, tOpen,
		).Scan(&depID); err != nil {
			t.Fatalf("seed deposit: %v", err)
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
			reserve.String(), market.String(), usdc.String(), principal, initSig, curSlot, tOpen, curAmt,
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
			posID, reserve.String(), market.String(), usdc.String(), initAmt, initSlot, tOpen, initSig, depID,
		).Scan(&heID); err != nil {
			t.Fatalf("seed init holding: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE loyal_yield.user_yield_positions SET last_holding_event_id = $2 WHERE id = $1`, posID, heID); err != nil {
			t.Fatalf("link init holding: %v", err)
		}
		return posID, heID
	}

	addTopUp := func(posID int64, wallet, vault, settings, reserve solana.PublicKey, sig string, slot, amt int64, at time.Time) int64 {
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
			t.Fatalf("seed topup dep: %v", err)
		}
		var heID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_holding_events (
				position_id, event_type, reserve, market, liquidity_mint,
				amount_raw, principal_delta_raw, holding_delta_raw, observed_slot, observed_at,
				source_signature, source_deposit_id
			) VALUES ($1, 'deposit_top_up', $2, $3, $4, $5, $5, $5, $6, $7, $8, $9)
			RETURNING id`,
			posID, reserve.String(), market.String(), usdc.String(), amt, slot, at, sig, depID,
		).Scan(&heID); err != nil {
			t.Fatalf("seed topup holding: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE loyal_yield.user_yield_positions SET last_deposit_signature = $2, last_confirmed_slot = $3, last_holding_event_id = $4 WHERE id = $1`, posID, sig, slot, heID); err != nil {
			t.Fatalf("update pos topup: %v", err)
		}
		return heID
	}

	// Seed Vault 1 (Sylvain-style)
	pos1, _ := seedPosition(w1, v1, s1, reserveA, "v1_dep_init", 438_000_000, 190_544_952, 440_544_952, 250_063_767, 480_000_000)
	addTopUp(pos1, w1, v1, s1, reserveA, "v1_dep_dec12", 479_000_000, 100_000_000, tDec)
	v1LatestHe := addTopUp(pos1, w1, v1, s1, reserveA, "v1_dep_dec15", 480_000_000, 150_000_000, tDec.Add(72*time.Hour))

	// Seed Vault 2 (wd_cnt = 0)
	pos2, _ := seedPosition(w2, v2, s2, reserveA, "v2_dep_init", 431_000_000, 5_027_000_000, 5_032_920_000, 5_920_536, 478_763_867)
	addTopUp(pos2, w2, v2, s2, reserveA, "v2_dep_dec", 478_763_867, 5_920_000, tDec)

	// Seed Vault 3 (sequential multi-position: pos3a in reserveA drifted, pos3b in reserveB clean)
	pos3a, _ := seedPosition(w3, v3, s3, reserveA, "v3_dep_a", 432_000_000, 278_110_681, 278_110_681, 1_982, 445_000_000)
	pos3b, _ := seedPosition(w3, v3, s3, reserveB, "v3_dep_b", 478_000_000, 362_058_833, 362_058_833, 362_060_816, 478_000_000)
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.user_yield_positions SET created_at = $2 WHERE id = $1`, pos3b, tDec); err != nil {
		t.Fatalf("update pos3b created_at: %v", err)
	}

	// Seed Vault 4 (ambiguous swap tx -> needs_review)
	pos4, _ := seedPosition(w4, v4, s4, reserveA, "v4_dep_init", 433_000_000, 500_000_000, 500_000_000, 10_000_000, 440_000_000)

	scanner := &fakeChainReader{
		liveByVault: map[solana.PublicKey]int64{
			v1: 250_063_767,
			v2: 5_920_536,
			v3: 362_455_548,
			v4: 10_000_000,
		},
		execsByVault: map[solana.PublicKey][]FetchedExecution{
			v1: {
				{Signature: "v1_wd_20", Execution: makeKaminoWithdrawExec(441_902_305, tOpen.Add(12*24*time.Hour), w1, v1, obligation, market, lma, reserveA, usdc, ata1, 20_000_000, false)},
				{Signature: "v1_dep_20", Execution: makeKaminoDepositExec(442_297_242, tOpen.Add(13*24*time.Hour), w1, v1, obligation, market, lma, reserveA, usdc, ata1, 20_000_000)},
				{Signature: "v1_wd_201", Execution: makeKaminoWithdrawExec(442_319_733, tOpen.Add(14*24*time.Hour), w1, v1, obligation, market, lma, reserveA, usdc, ata1, 201_000_000, false)},
			},
			v2: {
				{Signature: "v2_wd_5072", Execution: makeKaminoWithdrawExec(447_889_637, tOpen.Add(30*24*time.Hour), w2, v2, obligation, market, lma, reserveA, usdc, ata2, 5_072_074_133, true)},
			},
			v3: {
				{Signature: "v3_wd_280", Execution: makeKaminoWithdrawExec(445_000_000, tOpen.Add(20*24*time.Hour), w3, v3, obligation, market, lma, reserveA, usdc, ata3, 280_000_000, true)},
			},
			v4: {
				{
					Signature: "v4_swap_wd",
					Execution: buildExec(
						444_000_000, tOpen.Add(15*24*time.Hour),
						[]solana.PublicKey{w4},
						[]solana.PublicKey{v4, jupiter.ProgramID},
						[]solana.CompiledInstruction{{ProgramIDIndex: 2, Data: []byte{1}}},
						nil,
						map[solana.PublicKey]chain.TokenBalance{ata4: {Mint: usdc, Owner: w4, Amount: 0}},
						map[solana.PublicKey]chain.TokenBalance{ata4: {Mint: usdc, Owner: w4, Amount: 490_000_000}},
					),
				},
			},
		},
	}

	rec := NewReconciler(pool, scanner)

	// 1. Audit mode must be strictly read-only and classify 3 clean_repair + 1 needs_review.
	auditReport, err := rec.Run(ctx, Options{Mode: "audit", Concurrency: 2})
	if err != nil {
		t.Fatalf("audit run: %v", err)
	}
	if auditReport.TotalVaults != 4 || auditReport.CleanRepair != 3 || auditReport.NeedsReview != 1 || auditReport.Applied != 0 {
		t.Fatalf("unexpected audit counts: %+v", auditReport)
	}

	// Verify audit wrote zero withdrawals.
	var wdCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM loyal_yield.user_yield_position_withdrawals`).Scan(&wdCount); err != nil {
		t.Fatalf("count withdrawals after audit: %v", err)
	}
	if wdCount != 0 {
		t.Fatalf("audit mode modified DB: found %d withdrawals", wdCount)
	}

	// 2. Apply mode repairs the 3 clean_repair vaults atomically and leaves vault 4 untouched.
	applyReport, err := rec.Run(ctx, Options{Mode: "apply", Concurrency: 2})
	if err != nil {
		t.Fatalf("apply run: %v", err)
	}
	if applyReport.Applied != 3 || applyReport.ApplyFailed != 0 || applyReport.NeedsReview != 1 {
		t.Fatalf("unexpected apply counts: %+v", applyReport)
	}

	checkPrincipal := func(posID int64, want int64) {
		t.Helper()
		var got int64
		if err := pool.QueryRow(ctx, `SELECT principal_amount_raw FROM loyal_yield.user_yield_positions WHERE id = $1`, posID).Scan(&got); err != nil {
			t.Fatalf("query pos %d: %v", posID, err)
		}
		if got != want {
			t.Fatalf("position %d principal = %d, want %d", posID, got, want)
		}
	}
	checkPrincipal(pos1, 250_000_000)
	checkPrincipal(pos2, 5_920_000)
	checkPrincipal(pos3a, 0)
	checkPrincipal(pos3b, 362_058_833)
	checkPrincipal(pos4, 500_000_000)

	// Verify pos1 preserved its newer last_holding_event_id and last_deposit_signature.
	var gotLastHe int64
	var gotLastDep string
	if err := pool.QueryRow(ctx, `SELECT last_holding_event_id, last_deposit_signature FROM loyal_yield.user_yield_positions WHERE id = $1`, pos1).Scan(&gotLastHe, &gotLastDep); err != nil {
		t.Fatalf("check pos1 pointers: %v", err)
	}
	if gotLastHe != v1LatestHe || gotLastDep != "v1_dep_dec15" {
		t.Fatalf("pos1 regressed pointers: last_holding_event_id=%d (want %d), last_deposit_signature=%q", gotLastHe, v1LatestHe, gotLastDep)
	}

	// Verify holding event 1-to-1 invariant holds across all repaired vaults.
	var unlinkedCount int
	if err := pool.QueryRow(ctx, `
		SELECT (
			SELECT COUNT(*) FROM loyal_yield.user_yield_position_deposits d
			WHERE NOT EXISTS (SELECT 1 FROM loyal_yield.user_yield_position_holding_events h WHERE h.source_deposit_id = d.id)
		) + (
			SELECT COUNT(*) FROM loyal_yield.user_yield_position_withdrawals w
			WHERE NOT EXISTS (SELECT 1 FROM loyal_yield.user_yield_position_holding_events h WHERE h.source_withdrawal_id = w.id)
		)`).Scan(&unlinkedCount); err != nil {
		t.Fatalf("check holding linkage: %v", err)
	}
	if unlinkedCount != 0 {
		t.Fatalf("found %d cash rows without linked holding events", unlinkedCount)
	}

	// 3. Second audit on repaired wallets must report already_clean (idempotent).
	secondReport, err := rec.Run(ctx, Options{
		Mode:    "audit",
		Wallets: []string{w1.String(), w2.String(), w3.String()},
	})
	if err != nil {
		t.Fatalf("second audit: %v", err)
	}
	if secondReport.TotalVaults != 3 || secondReport.AlreadyClean != 3 || secondReport.CleanRepair != 0 || secondReport.NeedsReview != 0 {
		t.Fatalf("expected 3 already_clean on re-audit, got %+v", secondReport)
	}

	// 4. Attempting to double-apply a stale AuditResult must fail cleanly.
	for _, res := range auditReport.Results {
		if res.Status == StatusCleanRepair {
			if err := ApplyVaultRepair(ctx, pool, res); err == nil {
				t.Fatalf("expected double-apply on %s to fail", res.Scope.VaultPubkey)
			}
			break
		}
	}
}
