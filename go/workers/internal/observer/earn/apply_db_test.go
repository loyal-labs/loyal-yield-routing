package earn

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Opt-in, disposable local Postgres only. Never point this at a shared database.
func earnObserverTestPool(t *testing.T) *pgxpool.Pool {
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
CREATE TABLE loyal_yield.route_policies (
    id BIGSERIAL PRIMARY KEY
);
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
CREATE TABLE loyal_yield.vault_reserve_positions_current (
    vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id) ON DELETE CASCADE,
    reserve TEXT NOT NULL,
    market TEXT,
    liquidity_mint TEXT NOT NULL,
    amount_raw BIGINT NOT NULL,
    has_value BOOLEAN NOT NULL,
    supply_apy_bps BIGINT,
    borrow_apy_bps BIGINT,
    snapshot_id BIGINT NOT NULL REFERENCES loyal_yield.vault_position_snapshots(id),
    observed_slot BIGINT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    planning_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    PRIMARY KEY (vault_id, reserve)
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
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
    confirmed_at TIMESTAMPTZ NOT NULL
);
CREATE TABLE loyal_yield.user_yield_position_withdrawals (
    id BIGSERIAL PRIMARY KEY,
    settings TEXT NOT NULL,
    vault_index SMALLINT NOT NULL,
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
    source_snapshot_id BIGINT REFERENCES loyal_yield.vault_position_snapshots(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
`); err != nil {
		t.Fatal(err)
	}
	mig0115, err := os.ReadFile("../../../../../migrations/yield/0115_earn_history_day_revisions.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(mig0115)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestApplyObservedBalancesPublishesCompleteProductVaultScopeAndIdleTotal(t *testing.T) {
	pool := earnObserverTestPool(t)
	ctx := context.Background()

	var policyID, vaultID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_policies DEFAULT VALUES RETURNING id`).Scan(&policyID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.managed_vaults (settings, vault_index, vault_pubkey, active_policy_id)
		VALUES ('settings-1', 1, 'vault-1', $1) RETURNING id`, policyID).Scan(&vaultID); err != nil {
		t.Fatal(err)
	}

	market := "market-1"
	observedAt := time.Date(2026, 12, 12, 12, 58, 16, 0, time.UTC)
	reserves := []EarnReserveMutation{{
		Reserve:          "reserve-usdc",
		Market:           &market,
		LiquidityMint:    "mint-usdc",
		AmountRaw:        100_000_000,
		HasValue:         true,
		PlanningMetadata: json.RawMessage(`{"kind":"earn_laserstream_complete_snapshot","amount_semantics":"redeemable_liquidity_amount"}`),
	}}
	idles := []EarnIdleTokenMutation{
		{Mint: "mint-usdc", AmountRaw: 21_768, Owner: "vault-1", TokenAccount: "ata-usdc", ObservedSlot: 480613653, SourceCommitment: "confirmed"},
		{Mint: "mint-usdg", AmountRaw: 5_000, Owner: "vault-1", TokenAccount: "ata-usdg", ObservedSlot: 480613653, SourceCommitment: "confirmed"},
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := applyObservedBalances(ctx, tx, managedVault{id: vaultID, activePolicyID: policyID}, reserves, idles, false, 480613653, observedAt); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var kind, scope, idleRaw string
	var vaultEmpty bool
	if err := pool.QueryRow(ctx, `
		SELECT context->>'kind', context->>'publication_scope', context->>'idle_vault_liquidity_amount_raw', (context->>'vault_empty')::boolean
		FROM loyal_yield.vault_position_snapshots
		WHERE vault_id = $1 AND is_current`, vaultID).Scan(&kind, &scope, &idleRaw, &vaultEmpty); err != nil {
		t.Fatal(err)
	}
	if kind != "earn_laserstream_direct" || scope != "complete_product_vault" || idleRaw != "26768" || vaultEmpty {
		t.Fatalf("unexpected context: kind=%q scope=%q idle=%q empty=%v", kind, scope, idleRaw, vaultEmpty)
	}

	var dayRev int64
	if err := pool.QueryRow(ctx, `
		SELECT revision FROM loyal_yield.earn_history_day_revisions
		WHERE settings = 'settings-1' AND vault_index = 1 AND history_day = '2026-12-12'::date`).Scan(&dayRev); err != nil {
		t.Fatalf("expected earn_history_day_revisions bump: %v", err)
	}
	if dayRev < 1 {
		t.Fatalf("dayRev = %d, want >= 1", dayRev)
	}

	// Empty observation closes active positions and stamps idle_vault_liquidity_amount_raw='0'.
	var posID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_positions (
			wallet_address, smart_account_address, settings, vault_index, vault_pubkey,
			initial_reserve, initial_liquidity_mint, principal_amount_raw, status,
			current_reserve, current_liquidity_mint, current_amount_raw, current_observed_slot, current_observed_at
		) VALUES (
			'wallet-1', 'vault-1', 'settings-1', 1, 'vault-1',
			'reserve-usdc', 'mint-usdc', 100000000, 'active',
			'reserve-usdc', 'mint-usdc', 100000000, 480613653, $1
		) RETURNING id`, observedAt).Scan(&posID); err != nil {
		t.Fatal(err)
	}
	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback(ctx)
	if err := applyObservedBalances(ctx, tx2, managedVault{id: vaultID, activePolicyID: policyID}, nil, nil, true, 480613700, observedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := pool.QueryRow(ctx, `
		SELECT context->>'publication_scope', context->>'idle_vault_liquidity_amount_raw', (context->>'vault_empty')::boolean
		FROM loyal_yield.vault_position_snapshots
		WHERE vault_id = $1 AND is_current`, vaultID).Scan(&scope, &idleRaw, &vaultEmpty); err != nil {
		t.Fatal(err)
	}
	if scope != "complete_product_vault" || idleRaw != "0" || !vaultEmpty {
		t.Fatalf("empty snapshot context: scope=%q idle=%q empty=%v", scope, idleRaw, vaultEmpty)
	}
	var status string
	var principal int64
	if err := pool.QueryRow(ctx, `SELECT status::text, principal_amount_raw FROM loyal_yield.user_yield_positions WHERE id = $1`, posID).Scan(&status, &principal); err != nil {
		t.Fatal(err)
	}
	if status != "closed" || principal != 0 {
		t.Fatalf("closed position = (%s, %d), want (closed, 0)", status, principal)
	}
}

func TestMigration0152BackfillsLaserstreamCompleteSnapshotScope(t *testing.T) {
	pool := earnObserverTestPool(t)
	ctx := context.Background()

	var policyID, vault1, vault2, vault3 int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_policies DEFAULT VALUES RETURNING id`).Scan(&policyID); err != nil {
		t.Fatal(err)
	}
	for i, dst := range []*int64{&vault1, &vault2, &vault3} {
		if err := pool.QueryRow(ctx, `
			INSERT INTO loyal_yield.managed_vaults (settings, vault_index, vault_pubkey, active_policy_id)
			VALUES ($1, 1, $2, $3) RETURNING id`,
			"settings-"+string(rune('a'+i)), "vault-"+string(rune('a'+i)), policyID).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-cutoff laserstream snapshot still marked is_current (vault2, branch 2).
	var preCurrentID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 456000001, '2026-10-12T14:00:00Z', TRUE, '{"kind":"earn_laserstream_direct","vault_empty":false}'::jsonb)
		RETURNING id`, vault2, policyID).Scan(&preCurrentID); err != nil {
		t.Fatal(err)
	}
	// Pre-cutoff laserstream empty snapshot referenced by a zero-holding settlement (vault3, branch 3).
	var preSettlementID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 456000002, '2026-10-12T15:00:00Z', FALSE, '{"kind":"earn_laserstream_direct","vault_empty":true}'::jsonb)
		RETURNING id`, vault3, policyID).Scan(&preSettlementID); err != nil {
		t.Fatal(err)
	}
	var pos3 int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.user_yield_positions (
			wallet_address, smart_account_address, settings, vault_index, vault_pubkey,
			initial_reserve, initial_liquidity_mint, principal_amount_raw, status,
			current_reserve, current_liquidity_mint, current_amount_raw, current_observed_slot, current_observed_at
		) VALUES (
			'wallet-c', 'vault-c', 'settings-c', 1, 'vault-c',
			'reserve-1', 'mint-usdc', 0, 'closed',
			'reserve-1', 'mint-usdc', 0, 456000002, '2026-10-12T15:00:00Z'
		) RETURNING id`).Scan(&pos3); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.user_yield_position_holding_events (
			position_id, event_type, reserve, liquidity_mint, amount_raw, principal_delta_raw,
			holding_delta_raw, observed_slot, observed_at, source_snapshot_id
		) VALUES ($1, 'snapshot_reconciled', 'reserve-1', 'mint-usdc', 0, -50000000, -50000000, 456000002, '2026-10-12T15:00:00Z', $2)`,
		pos3, preSettlementID); err != nil {
		t.Fatal(err)
	}

	// Cutoff: last fleet_position_sweep on vault1.
	var sweepID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 456518265, '2026-10-13T17:07:05Z', FALSE, '{"kind":"fleet_position_sweep","publication_scope":"complete_product_vault"}'::jsonb)
		RETURNING id`, vault1, policyID).Scan(&sweepID); err != nil {
		t.Fatal(err)
	}

	// Post-cutoff laserstream snapshot with matching-slot idle balance (vault1, branch 1).
	var postFundedID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 481756374, '2026-12-15T09:23:46Z', TRUE, '{"kind":"earn_laserstream_direct","vault_empty":false}'::jsonb)
		RETURNING id`, vault1, policyID).Scan(&postFundedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO loyal_yield.vault_idle_token_balances_current (vault_id, mint, amount_raw, owner, token_account, observed_slot, source_commitment)
		VALUES ($1, 'mint-usdc', 22879, 'vault-a', 'ata-a', 481756374, 'confirmed')`, vault1); err != nil {
		t.Fatal(err)
	}

	// Post-cutoff observed_subset row that must NOT be promoted to complete_product_vault.
	var subsetID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO loyal_yield.vault_position_snapshots (vault_id, policy_id, observed_slot, observed_at, is_current, context)
		VALUES ($1, $2, 481756400, '2026-12-15T09:25:00Z', FALSE, '{"publication_scope":"observed_subset"}'::jsonb)
		RETURNING id`, vault1, policyID).Scan(&subsetID); err != nil {
		t.Fatal(err)
	}

	// Clear revisions recorded by setup inserts so we specifically assert migration 0152's bumps.
	if _, err := pool.Exec(ctx, `DELETE FROM loyal_yield.earn_history_day_revisions`); err != nil {
		t.Fatal(err)
	}

	mig0152, err := os.ReadFile("../../../../../migrations/yield/0152_laserstream_complete_snapshot_scope.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(mig0152)); err != nil {
		t.Fatal(err)
	}

	check := func(id int64, wantScope string, wantIdle *string) {
		t.Helper()
		var gotScope string
		var gotIdle *string
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE(context->>'publication_scope', ''), context->>'idle_vault_liquidity_amount_raw'
			FROM loyal_yield.vault_position_snapshots WHERE id = $1`, id).Scan(&gotScope, &gotIdle); err != nil {
			t.Fatal(err)
		}
		if gotScope != wantScope {
			t.Fatalf("snapshot %d scope = %q, want %q", id, gotScope, wantScope)
		}
		if (wantIdle == nil) != (gotIdle == nil) || (wantIdle != nil && *wantIdle != *gotIdle) {
			t.Fatalf("snapshot %d idle = %v, want %v", id, gotIdle, wantIdle)
		}
	}
	strPtr := func(s string) *string { return &s }

	check(postFundedID, "complete_product_vault", strPtr("22879"))
	check(preCurrentID, "complete_product_vault", nil)
	check(preSettlementID, "complete_product_vault", strPtr("0"))
	check(subsetID, "observed_subset", nil)

	// Verify earn_history_day_revisions bumped for all 3 affected vaults.
	var bumpedCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM loyal_yield.earn_history_day_revisions`).Scan(&bumpedCount); err != nil {
		t.Fatal(err)
	}
	if bumpedCount != 3 {
		t.Fatalf("earn_history_day_revisions count = %d, want 3", bumpedCount)
	}

	// Re-running migration 0152 is an idempotent no-op (no further revision bumps).
	if _, err := pool.Exec(ctx, string(mig0152)); err != nil {
		t.Fatal(err)
	}
	var maxRev int64
	if err := pool.QueryRow(ctx, `SELECT MAX(revision) FROM loyal_yield.earn_history_day_revisions`).Scan(&maxRev); err != nil {
		t.Fatal(err)
	}
	if maxRev != 1 {
		t.Fatalf("max revision after idempotent rerun = %d, want 1", maxRev)
	}
}
