package earn

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

// The security update moves an Autodeposit policy to the current router key in
// place. The record behind it is the owner's: limit, floor and paused choice.
func TestUpdatedAutodepositPolicyKeepsItsRecord(t *testing.T) {
	pool := autodepositRecordsPool(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	created := goldenSweepCreate(t)
	retired, router := created.DelegatedSigners[0], solana.NewWallet().PublicKey()
	store := NewStore(pool)
	monitor := &PolicyMonitor{store: store, cluster: "mainnet-beta", delegate: router}
	install, ok := detectBalanceSweep(created)
	if !ok {
		t.Fatal("golden Autodeposit policy is not recognized")
	}
	install.Signature, install.Slot, install.Cluster = "setup", 100, "mainnet-beta"
	if err := store.RecordBalanceSweepPolicyMatch(ctx, install); err != nil {
		t.Fatal(err)
	}
	// The owner lowered the limit under the policy's cap, set a floor and paused.
	limit := int64(install.MaxAmountPerPeriod) - 1
	exec(`UPDATE loyal_yield.balance_sweep_targets
SET max_amount_per_period = $2, wallet_balance_floor_raw = 7, desired_active = FALSE, chain_status = 'active',
    recurring_delegation = $1, recurring_delegation_nonce = 3, bootstrap_generation = 1
WHERE policy_account = $1`, install.PolicyAccount, limit)
	exec(`UPDATE loyal_yield.autodeposit_reconciliation_requests SET processed_slot = 100
WHERE target_id = (SELECT id FROM loyal_yield.balance_sweep_targets WHERE policy_account = $1)`, install.PolicyAccount)

	update, err := squads.PolicyUpdate(created.Settings, created.Authority, created.PolicyAccount, router, created.Payload.VaultIndex, created.Payload.Constraints)
	if err != nil {
		t.Fatal(err)
	}
	events := monitor.events("rotation", 200, update)
	if len(events) != 1 || events[0].sweep == nil {
		t.Fatalf("an updated Autodeposit policy must stay an Autodeposit, got %+v", events)
	}
	if err := store.applyPolicyEvent(ctx, events[0]); err != nil {
		t.Fatal(err)
	}

	var got struct {
		seed, limit, floor, setup, bootstrap, requested, processed int64
		desired                                                    bool
		status, delegation                                         string
		signers                                                    []string
	}
	if err := pool.QueryRow(ctx, `
SELECT policy_seed, max_amount_per_period, wallet_balance_floor_raw, setup_generation, bootstrap_generation,
       requested_slot, processed_slot, desired_active, chain_status, recurring_delegation, delegated_signers
FROM loyal_yield.balance_sweep_targets AS target
JOIN loyal_yield.autodeposit_reconciliation_requests AS request ON request.target_id = target.id
WHERE policy_account = $1`, install.PolicyAccount).Scan(&got.seed, &got.limit, &got.floor, &got.setup, &got.bootstrap,
		&got.requested, &got.processed, &got.desired, &got.status, &got.delegation, &got.signers); err != nil {
		t.Fatal(err)
	}
	if got.seed != int64(install.PolicySeed) || got.limit != limit || got.floor != 7 || got.desired || got.setup != 1 || got.bootstrap != 1 || got.delegation != install.PolicyAccount {
		t.Fatalf("rotation changed the owner's Autodeposit: %+v (policy cap %d)", got, install.MaxAmountPerPeriod)
	}
	if !slices.Equal(got.signers, []string{router.String()}) || slices.Contains(got.signers, retired.String()) {
		t.Fatalf("record names signers %v, want %s", got.signers, router)
	}
	if got.status != "pending" || got.requested != 200 || got.requested <= got.processed {
		t.Fatalf("updated target waits for no control check: %+v", got)
	}

	// The owner revoked the delegation, but an older one is still open. The
	// update must not swap it in, and a deleted Autodeposit must stay deleted.
	authority, err := subscriptionAuthority(install.Wallet, install.TokenMint)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO loyal_yield.recurring_delegation_observations
    (wallet, vault_pubkey, subscription_authority, recurring_delegation, nonce, amount_per_period, period_length_seconds, start_timestamp, expiry_timestamp, signature, slot, revoked_slot)
SELECT wallet, vault_pubkey, $2, delegation, nonce, 5, 5, 1, 0, 'setup', slot, revoked
FROM loyal_yield.balance_sweep_targets,
     (VALUES ('older', 1, 90, NULL::bigint), ($1, 3, 100, 210)) AS fact(delegation, nonce, slot, revoked)`, install.PolicyAccount, authority)
	exec(`UPDATE loyal_yield.balance_sweep_targets SET recurring_delegation_confirmed_slot = 100`)
	record := func() (status, delegation string, desired bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT chain_status, recurring_delegation, desired_active FROM loyal_yield.balance_sweep_targets`).Scan(&status, &delegation, &desired); err != nil {
			t.Fatal(err)
		}
		return status, delegation, desired
	}
	for slot, want := range map[uint64]string{300: "pending", 400: "closed"} {
		exec(`UPDATE loyal_yield.balance_sweep_targets SET chain_status = $1, last_seen_slot = 200`, want)
		for _, event := range monitor.events("rotation again", slot, update) {
			if err := store.applyPolicyEvent(ctx, event); err != nil {
				t.Fatal(err)
			}
		}
		if status, delegation, desired := record(); status != want || delegation != install.PolicyAccount || desired {
			t.Fatalf("update brought back an Autodeposit the owner ended: %s, delegation %s, on %v", status, delegation, desired)
		}
	}
}

func goldenSweepCreate(t *testing.T) squads.SettingsAction {
	t.Helper()
	raw, err := os.ReadFile("../../../testdata/earn/policy-detection.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Cases []struct {
			Instruction goldenInstruction `json:"instruction"`
			Events      []struct{ Kind string }
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	for _, c := range golden.Cases {
		if len(c.Events) == 1 && c.Events[0].Kind == "sweep" {
			actions, err := squads.DecodeSettingsActions(c.Instruction.decode(t))
			if err != nil || len(actions) != 1 {
				t.Fatal(actions, err)
			}
			if actions[0].PolicySeed > 0 {
				return actions[0]
			}
		}
	}
	t.Fatal("no golden Autodeposit policy create")
	return squads.SettingsAction{}
}

// autodepositRecordsPool resets the disposable database to the tables that hold
// Autodeposit records, with the unique rules of the real ones.
func autodepositRecordsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := earnObserverTestPool(t)
	if _, err := pool.Exec(context.Background(), `
DROP SCHEMA IF EXISTS loyal_yield CASCADE;
CREATE SCHEMA loyal_yield;
CREATE TABLE loyal_yield.balance_sweep_targets (
    id BIGSERIAL PRIMARY KEY, cluster TEXT NOT NULL, settings TEXT NOT NULL, authority TEXT NOT NULL,
    policy_seed BIGINT NOT NULL, policy_account TEXT NOT NULL UNIQUE, vault_index SMALLINT NOT NULL,
    vault_pubkey TEXT NOT NULL, wallet TEXT NOT NULL, wallet_usdc_ata TEXT, vault_usdc_ata TEXT,
    token_mint TEXT NOT NULL, wallet_token_ata TEXT NOT NULL, vault_token_ata TEXT NOT NULL,
    delegated_signers TEXT[] NOT NULL, threshold INTEGER NOT NULL, max_amount_per_period BIGINT NOT NULL,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(), desired_active BOOLEAN NOT NULL, chain_status TEXT NOT NULL, chain_observation_slot BIGINT NOT NULL DEFAULT 0,
    wallet_balance_floor_raw BIGINT, subscription_authority TEXT, recurring_delegation TEXT,
    recurring_delegation_nonce BIGINT, period_length_seconds BIGINT, start_timestamp BIGINT,
    recurring_delegation_expiry_timestamp BIGINT, recurring_delegation_signature TEXT,
    recurring_delegation_confirmed_slot BIGINT, setup_generation BIGINT NOT NULL DEFAULT 1,
    bootstrap_generation BIGINT, closed_at TIMESTAMPTZ, last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_slot BIGINT NOT NULL, last_seen_signature TEXT NOT NULL);
CREATE UNIQUE INDEX ON loyal_yield.balance_sweep_targets (settings, wallet, vault_index, token_mint) WHERE chain_status <> 'closed';
CREATE UNIQUE INDEX ON loyal_yield.balance_sweep_targets (recurring_delegation) WHERE recurring_delegation IS NOT NULL;
CREATE TABLE loyal_yield.recurring_delegation_observations (
    wallet TEXT, vault_pubkey TEXT, subscription_authority TEXT, recurring_delegation TEXT PRIMARY KEY, nonce BIGINT,
    amount_per_period BIGINT, period_length_seconds BIGINT, start_timestamp BIGINT, expiry_timestamp BIGINT,
    signature TEXT, slot BIGINT, revoked_slot BIGINT, observed_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE loyal_yield.autodeposit_reconciliation_requests (
    target_id BIGINT PRIMARY KEY, requested_slot BIGINT NOT NULL, processed_slot BIGINT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now());`); err != nil {
		t.Fatal(err)
	}
	return pool
}
