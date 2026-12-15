package webapp

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Opt-in, disposable local Postgres only. Never point this at a shared database.
func earningsLaserstreamTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("EARN_OBSERVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set EARN_OBSERVER_TEST_DATABASE_URL to a disposable local database")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || !strings.HasPrefix(cfg.Database, "earn_observer_test") {
		t.Fatal("requires a disposable local earn_observer_test database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `
DROP SCHEMA IF EXISTS loyal_yield CASCADE;
CREATE SCHEMA loyal_yield;
CREATE TYPE loyal_yield.yield_position_status AS ENUM ('active', 'closed');
CREATE TYPE loyal_yield.user_yield_holding_event_type AS ENUM (
    'deposit_initialized', 'deposit_top_up', 'rebalance_confirmed',
    'withdrawal_partial', 'withdrawal_full', 'snapshot_reconciled'
);
CREATE TABLE loyal_yield.route_policies (id BIGSERIAL PRIMARY KEY);
CREATE TABLE loyal_yield.managed_vaults (
    id BIGSERIAL PRIMARY KEY,
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
    vault_pubkey TEXT NOT NULL,
    active_policy_id BIGINT NOT NULL REFERENCES loyal_yield.route_policies(id),
    active BOOLEAN NOT NULL DEFAULT TRUE
);
CREATE TABLE loyal_yield.vault_position_snapshots (
    id BIGSERIAL PRIMARY KEY,
    vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id),
    policy_id BIGINT NOT NULL REFERENCES loyal_yield.route_policies(id),
    observed_slot BIGINT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    chain_slot BIGINT,
    lock_attempt_id BIGINT,
    is_current BOOLEAN NOT NULL DEFAULT TRUE,
    context JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE UNIQUE INDEX vault_position_snapshots_one_current_idx
    ON loyal_yield.vault_position_snapshots (vault_id) WHERE is_current;
CREATE INDEX vault_position_snapshots_complete_history_idx
    ON loyal_yield.vault_position_snapshots (vault_id, observed_at DESC, observed_slot DESC, id DESC)
    WHERE context->>'publication_scope' = 'complete_product_vault';
CREATE TABLE loyal_yield.vault_position_snapshot_positions (
    id BIGSERIAL PRIMARY KEY,
    snapshot_id BIGINT NOT NULL REFERENCES loyal_yield.vault_position_snapshots(id) ON DELETE CASCADE,
    reserve TEXT NOT NULL,
    market TEXT,
    liquidity_mint TEXT NOT NULL,
    amount_raw BIGINT NOT NULL,
    supply_apy_bps BIGINT,
    borrow_apy_bps BIGINT,
    has_value BOOLEAN NOT NULL,
    planning_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    UNIQUE (snapshot_id, reserve)
);
CREATE TABLE loyal_yield.vault_idle_token_balances_current (
    vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id) ON DELETE CASCADE,
    mint TEXT NOT NULL,
    amount_raw BIGINT NOT NULL,
    owner TEXT NOT NULL,
    token_account TEXT NOT NULL,
    observed_slot BIGINT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    source_commitment TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (vault_id, mint)
);
CREATE TABLE loyal_yield.user_yield_positions (
    id BIGSERIAL PRIMARY KEY,
    wallet_address TEXT NOT NULL,
    smart_account_address TEXT NOT NULL,
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
    vault_pubkey TEXT NOT NULL,
    initial_reserve TEXT NOT NULL,
    initial_market TEXT,
    initial_liquidity_mint TEXT NOT NULL,
    principal_amount_raw BIGINT NOT NULL,
    status loyal_yield.yield_position_status NOT NULL,
    current_reserve TEXT NOT NULL,
    current_market TEXT,
    current_liquidity_mint TEXT NOT NULL,
    current_amount_raw BIGINT NOT NULL,
    current_observed_slot BIGINT NOT NULL,
    current_observed_at TIMESTAMPTZ NOT NULL,
    last_holding_event_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE loyal_yield.user_yield_position_deposits (
    id BIGSERIAL PRIMARY KEY,
    deposit_signature TEXT NOT NULL,
    confirmed_slot BIGINT NOT NULL,
    wallet_address TEXT NOT NULL,
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
    vault_pubkey TEXT NOT NULL,
    liquidity_mint TEXT NOT NULL,
    principal_amount_raw BIGINT NOT NULL,
    confirmed_at TIMESTAMPTZ NOT NULL
);
CREATE TABLE loyal_yield.user_yield_position_withdrawals (
    id BIGSERIAL PRIMARY KEY,
    withdrawal_signature TEXT NOT NULL,
    confirmed_slot BIGINT NOT NULL,
    wallet_address TEXT NOT NULL,
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
    vault_pubkey TEXT NOT NULL,
    liquidity_mint TEXT NOT NULL,
    withdrawn_amount_raw BIGINT NOT NULL,
    mode TEXT NOT NULL,
    source_type TEXT,
    confirmed_at TIMESTAMPTZ NOT NULL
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
    source_deposit_id BIGINT,
    source_withdrawal_id BIGINT,
    source_rebalance_decision_id BIGINT,
    source_snapshot_id BIGINT REFERENCES loyal_yield.vault_position_snapshots(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE loyal_yield.rebalance_decisions (
    id BIGSERIAL PRIMARY KEY,
    amount_raw BIGINT NOT NULL
);
CREATE TABLE loyal_yield.earn_earnings_snapshots (
    id BIGSERIAL PRIMARY KEY,
    cluster TEXT NOT NULL,
    wallet_address TEXT NOT NULL,
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
    timezone TEXT NOT NULL,
    history_revision TEXT NOT NULL,
    principal_amount_raw BIGINT NOT NULL,
    payload JSONB NOT NULL,
    generated_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    UNIQUE (cluster, wallet_address, settings, vault_index, timezone)
);
`); err != nil {
		t.Fatal(err)
	}
	mig0115, err := os.ReadFile("../../../../migrations/yield/0115_earn_history_day_revisions.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(mig0115)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func testEarningsDeps(pool *pgxpool.Pool, now time.Time, reserve string, apy float64) earningsReadDeps {
	r := reserve
	return earningsReadDeps{
		apyTimeout: 10 * time.Second,
		loadApySamples: func(ctx context.Context, input earningsReadInput, args earningsApyArgs) ([]reserveApySample, error) {
			// Continuous 12-hour APY samples covering the entire window.
			var samples []reserveApySample
			for cur := args.start.Add(-12 * time.Hour); !cur.After(args.end); cur = cur.Add(12 * time.Hour) {
				samples = append(samples, reserveApySample{observedAt: cur, reserve: &r, supplyApy: apy})
			}
			samples = append(samples, reserveApySample{observedAt: args.end, reserve: &r, supplyApy: apy})
			return samples, nil
		},
		loadLedgerEvents: func(ctx context.Context, input earningsReadInput) ([]earningsEvent, error) {
			return loadEarningsLedgerEvents(ctx, pool, input)
		},
		loadHoldingEvents: func(ctx context.Context, input earningsReadInput) ([]earningsHoldingEvent, error) {
			return loadEarningsHoldingEvents(ctx, pool, input)
		},
		loadPositions: func(ctx context.Context, input earningsReadInput) ([]earningsPosition, error) {
			return loadEarningsPositions(ctx, pool, input)
		},
		loadPortfolioSnapshots: func(ctx context.Context, input earningsReadInput, since *time.Time) ([]earningsPortfolioSnapshot, error) {
			return loadCompleteEarningsVaultSnapshots(ctx, pool, input, since)
		},
		loadSnapshot: func(ctx context.Context, input earningsReadInput, tz string) (*earningsSnapshotRecord, error) {
			return loadEarningsSnapshot(ctx, pool, input, tz)
		},
		loadSourceRevision: func(ctx context.Context, input earningsReadInput) (string, error) {
			return loadEarningsSourceRevision(ctx, pool, input)
		},
		loadHistoryFingerprint: func(ctx context.Context, input earningsReadInput, before time.Time) (string, error) {
			return loadEarningsHistoryFingerprint(ctx, pool, input, before)
		},
		saveSnapshot: func(ctx context.Context, args earningsSaveArgs) error {
			return saveEarningsSnapshot(ctx, pool, args)
		},
		now: func() time.Time { return now },
	}
}

// Reproduces @Sylvain_99: a pre-Oct-13 sweep left dust (5 raw), and Dec 12/15
// earn_laserstream_direct deposits lacked publication_scope. After migration 0152,
// the checkpoint invalidates and Dec 12-15 earnings accrue on the real $100/$250 balances.
func TestEarningsBackfillMigration0152RecoversPostSweepLaserstreamDeposits(t *testing.T) {
	pool := earningsLaserstreamTestPool(t)
	ctx := context.Background()

	const (
		wallet   = "wallet-sylvain"
		settings = "settings-sylvain"
		vaultKey = "vault-sylvain"
		reserve  = "AYL4LMc4ZCVyq3Z7XPJGWDM4H9PiWjqXAAuuHBEGVR2Z"
		mint     = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	)

	var policyID, vaultID, posID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_policies DEFAULT VALUES RETURNING id`).Scan(&policyID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.managed_vaults (settings, vault_index, vault_pubkey, active_policy_id)
		VALUES ($1, 1, $2, $3) RETURNING id`, settings, vaultKey, policyID).Scan(&vaultID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_positions (
			wallet_address, smart_account_address, settings, vault_index, vault_pubkey,
			initial_reserve, initial_liquidity_mint, principal_amount_raw, status,
			current_reserve, current_liquidity_mint, current_amount_raw, current_observed_slot, current_observed_at
		) VALUES ($1, $2, $3, 1, $2, $4, $5, 250000000, 'active', $4, $5, 250063767, 481756374, '2026-12-15T09:23:46Z')
		RETURNING id`, wallet, vaultKey, settings, reserve, mint).Scan(&posID); err != nil {
		t.Fatal(err)
	}

	// Oct 12 initial deposit $100, Oct 13 full withdrawal leaving dust (5 raw),
	// Dec 12 deposit $100, Dec 15 deposit $150 -> replayed principal = $250.
	addDeposit := func(sig string, slot int64, at string, amount int64, evType string) {
		var depID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.user_yield_position_deposits
				(deposit_signature, confirmed_slot, wallet_address, settings, vault_index, vault_pubkey, liquidity_mint, principal_amount_raw, confirmed_at)
			VALUES ($1, $2, $3, $4, 1, $5, $6, $7, $8) RETURNING id`,
			sig, slot, wallet, settings, vaultKey, mint, amount, at).Scan(&depID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO loyal_yield.user_yield_position_holding_events
				(position_id, event_type, reserve, liquidity_mint, amount_raw, principal_delta_raw, observed_slot, observed_at, source_signature, source_deposit_id)
			VALUES ($1, $2::loyal_yield.user_yield_holding_event_type, $3, $4, $5, $5, $6, $7, $8, $9)`,
			posID, evType, reserve, mint, amount, slot, at, sig, depID); err != nil {
			t.Fatal(err)
		}
	}
	addDeposit("dep-oct12", 455000000, "2026-10-12T10:00:00Z", 100_000_000, "deposit_initialized")
	var wdID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_position_withdrawals
			(withdrawal_signature, confirmed_slot, wallet_address, settings, vault_index, vault_pubkey, liquidity_mint, withdrawn_amount_raw, mode, source_type, confirmed_at)
		VALUES ('wd-oct13', 456500000, $1, $2, 1, $3, $4, 100000000, 'partial', 'chain_snapshot', '2026-10-13T12:00:00Z') RETURNING id`,
		wallet, settings, vaultKey, mint).Scan(&wdID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.user_yield_position_holding_events
			(position_id, event_type, reserve, liquidity_mint, amount_raw, principal_delta_raw, observed_slot, observed_at, source_signature, source_withdrawal_id)
		VALUES ($1, 'withdrawal_partial', $2, $3, 5, -100000000, 456500000, '2026-10-13T12:00:00Z', 'wd-oct13', $4)`,
		posID, reserve, mint, wdID); err != nil {
		t.Fatal(err)
	}
	addDeposit("dep-dec12", 480613651, "2026-12-12T12:00:00Z", 100_000_000, "deposit_top_up")
	addDeposit("dep-dec15", 481755808, "2026-12-15T09:00:00Z", 150_000_000, "deposit_top_up")

	addSnap := func(slot int64, at string, current bool, ctxJSON string, amount int64) {
		var snapID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb) RETURNING id`,
			vaultID, policyID, slot, at, current, ctxJSON).Scan(&snapID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO loyal_yield.vault_position_snapshot_positions (snapshot_id, reserve, liquidity_mint, amount_raw, has_value)
			VALUES ($1, $2, $3, $4, TRUE)`, snapID, reserve, mint, amount); err != nil {
			t.Fatal(err)
		}
	}
	addSnap(455000100, "2026-10-12T10:05:00Z", false, `{"kind":"fleet_position_sweep","publication_scope":"complete_product_vault"}`, 100_000_000)
	addSnap(456518265, "2026-10-13T17:07:05Z", false, `{"kind":"fleet_position_sweep","publication_scope":"complete_product_vault"}`, 5)
	// Pre-fix observer snapshots without publication_scope:
	addSnap(480613653, "2026-12-12T12:00:02Z", false, `{"kind":"earn_laserstream_direct","vault_empty":false}`, 100_000_000)
	addSnap(481756374, "2026-12-15T09:00:02Z", true, `{"kind":"earn_laserstream_direct","vault_empty":false}`, 250_000_000)

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	input := earningsReadInput{cluster: "mainnet-beta", settings: settings, timezone: "UTC", vaultIndex: 1, walletAddress: wallet}

	// Before migration 0152: 30D earnings are effectively $0 (computed on dust=5 raw) and checkpoint is saved.
	before, err := readEarningsRangeSetResuming(ctx, input, testEarningsDeps(pool, now, reserve, 0.06))
	if err != nil {
		t.Fatal(err)
	}
	if before.Ranges.ThirtyD.RangeEarnedUsd > 1e-5 {
		t.Fatalf("expected near-zero 30D earnings before 0152, got %.9f", before.Ranges.ThirtyD.RangeEarnedUsd)
	}

	// Apply migration 0152.
	mig0152, err := os.ReadFile("../../../../migrations/yield/0152_laserstream_complete_snapshot_scope.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(mig0152)); err != nil {
		t.Fatal(err)
	}

	// Resuming after 0152 must detect the bumped day revision, bust the stale checkpoint,
	// and compute real yield (~$100 * 6% * 2.875d/365 + $250 * 6% * 0.125d/365 ≈ $0.052).
	after, err := readEarningsRangeSetResuming(ctx, input, testEarningsDeps(pool, now.Add(time.Minute), reserve, 0.06))
	if err != nil {
		t.Fatal(err)
	}
	wantApprox := (100.0 * 0.06 * (69.0 / 24.0) / 365.0) + (250.0 * 0.06 * (3.0 / 24.0) / 365.0)
	if math.Abs(after.Ranges.ThirtyD.RangeEarnedUsd-wantApprox) > 0.005 {
		t.Fatalf("30D earnings after 0152 = %.6f, want approx %.6f", after.Ranges.ThirtyD.RangeEarnedUsd, wantApprox)
	}
}

// Reproduces reopened position 3135: a closeEmptyVaultPositions settlement pointing at
// an earn_laserstream_direct vault_empty=true snapshot failed principal_history_mismatch
// before 0152, and succeeds after 0152 stamps publication_scope + idle=0.
func TestEarningsBackfillMigration0152UnblocksEmptyVaultSettlement(t *testing.T) {
	pool := earningsLaserstreamTestPool(t)
	ctx := context.Background()

	const (
		wallet   = "wallet-reopen"
		settings = "settings-reopen"
		vaultKey = "vault-reopen"
		reserve  = "AYL4LMc4ZCVyq3Z7XPJGWDM4H9PiWjqXAAuuHBEGVR2Z"
		mint     = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	)

	var policyID, vaultID, posID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_policies DEFAULT VALUES RETURNING id`).Scan(&policyID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.managed_vaults (settings, vault_index, vault_pubkey, active_policy_id)
		VALUES ($1, 1, $2, $3) RETURNING id`, settings, vaultKey, policyID).Scan(&vaultID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_positions (
			wallet_address, smart_account_address, settings, vault_index, vault_pubkey,
			initial_reserve, initial_liquidity_mint, principal_amount_raw, status,
			current_reserve, current_liquidity_mint, current_amount_raw, current_observed_slot, current_observed_at
		) VALUES ($1, $2, $3, 1, $2, $4, $5, 10000000, 'active', $4, $5, 10000000, 481082761, '2026-12-13T16:56:45Z')
		RETURNING id`, wallet, vaultKey, settings, reserve, mint).Scan(&posID); err != nil {
		t.Fatal(err)
	}

	var dep1, dep2 int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_position_deposits
			(deposit_signature, confirmed_slot, wallet_address, settings, vault_index, vault_pubkey, liquidity_mint, principal_amount_raw, confirmed_at)
		VALUES ('dep-1', 450000000, $1, $2, 1, $3, $4, 150000000, '2026-09-25T00:00:00Z') RETURNING id`,
		wallet, settings, vaultKey, mint).Scan(&dep1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.user_yield_position_holding_events
			(position_id, event_type, reserve, liquidity_mint, amount_raw, principal_delta_raw, observed_slot, observed_at, source_signature, source_deposit_id)
		VALUES ($1, 'deposit_initialized', $2, $3, 150000000, 150000000, 450000000, '2026-09-25T00:00:00Z', 'dep-1', $4)`,
		posID, reserve, mint, dep1); err != nil {
		t.Fatal(err)
	}

	var emptySnapID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 467616484, '2026-11-10T06:17:13Z', FALSE, '{"kind":"earn_laserstream_direct","vault_empty":true}'::jsonb) RETURNING id`,
		vaultID, policyID).Scan(&emptySnapID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.user_yield_position_holding_events
			(position_id, event_type, reserve, liquidity_mint, amount_raw, principal_delta_raw, holding_delta_raw, observed_slot, observed_at, source_snapshot_id)
		VALUES ($1, 'snapshot_reconciled', $2, $3, 0, -150000000, -150000000, 467616484, '2026-11-10T06:17:13Z', $4)`,
		posID, reserve, mint, emptySnapID); err != nil {
		t.Fatal(err)
	}

	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_position_deposits
			(deposit_signature, confirmed_slot, wallet_address, settings, vault_index, vault_pubkey, liquidity_mint, principal_amount_raw, confirmed_at)
		VALUES ('dep-2', 481082761, $1, $2, 1, $3, $4, 10000000, '2026-12-13T16:56:45Z') RETURNING id`,
		wallet, settings, vaultKey, mint).Scan(&dep2); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.user_yield_position_holding_events
			(position_id, event_type, reserve, liquidity_mint, amount_raw, principal_delta_raw, observed_slot, observed_at, source_signature, source_deposit_id)
		VALUES ($1, 'deposit_top_up', $2, $3, 10000000, 10000000, 481082761, '2026-12-13T16:56:45Z', 'dep-2', $4)`,
		posID, reserve, mint, dep2); err != nil {
		t.Fatal(err)
	}
	var fundedSnapID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 481082765, '2026-12-13T16:56:46Z', TRUE, '{"kind":"earn_laserstream_direct","vault_empty":false}'::jsonb) RETURNING id`,
		vaultID, policyID).Scan(&fundedSnapID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshot_positions (snapshot_id, reserve, liquidity_mint, amount_raw, has_value)
		VALUES ($1, $2, $3, 10000000, TRUE)`, fundedSnapID, reserve, mint); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	input := earningsReadInput{cluster: "mainnet-beta", settings: settings, timezone: "UTC", vaultIndex: 1, walletAddress: wallet}

	// Before 0152: settlement is rejected, so replayed principal is 160M != stored 10M -> unavailable.
	if _, err := readEarningsRangeSetFromScratch(ctx, input, testEarningsDeps(pool, now, reserve, 0.06)); err == nil {
		t.Fatal("expected principal_history_mismatch before migration 0152")
	}

	mig0152, err := os.ReadFile("../../../../migrations/yield/0152_laserstream_complete_snapshot_scope.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(mig0152)); err != nil {
		t.Fatal(err)
	}

	// After 0152: settlement is accepted, principal matches 10M, earnings are ready.
	res, err := readEarningsRangeSetFromScratch(ctx, input, testEarningsDeps(pool, now, reserve, 0.06))
	if err != nil {
		t.Fatalf("expected ready earnings after 0152, got err: %v", err)
	}
	if !res.PrincipalMatchesHistory || res.SourcePrincipalAmountRaw != "10000000" {
		t.Fatalf("unexpected result: matches=%v principal=%s", res.PrincipalMatchesHistory, res.SourcePrincipalAmountRaw)
	}
}
