package earn

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
)

// The security update creates the new pair and removes the old policies in the
// same instructions. Our records must follow: the old rows close, the vault
// runs on the new pair, and an owner whose Autodeposit policy was removed can
// set it up again although the wallet still holds the old delegation.
func TestRotationClosesTheRecordsOfRemovedPolicies(t *testing.T) {
	pool := policyRecordsPool(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	sweep := goldenSweepCreate(t)
	installed, ok := detectBalanceSweep(sweep)
	if !ok {
		t.Fatal("golden Autodeposit policy is not recognized")
	}
	settings, wallet, vaultIndex := sweep.Settings, sweep.Authority, sweep.Payload.VaultIndex
	vault := squadsVault(settings, vaultIndex)
	retired, router := sweep.DelegatedSigners[0], solana.NewWallet().PublicKey()
	route, err := webapp.EarnRoutePayload(webapp.LoyalMainnetBeta, vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := webapp.EarnSetupPayload(webapp.LoyalMainnetBeta, vault)
	if err != nil {
		t.Fatal(err)
	}
	seed := sweep.PolicySeed + 10
	account := func(seed uint64) solana.PublicKey {
		t.Helper()
		key, _, err := squads.PolicyAddress(settings, seed)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	monitor := &PolicyMonitor{store: NewStore(pool), cluster: "mainnet-beta", delegate: router}
	land := func(signature string, slot uint64, seed uint64, delegate solana.PublicKey, constraints []squads.InstructionConstraintView, replace ...solana.PublicKey) {
		t.Helper()
		instruction, err := squads.PolicyApply{Settings: settings, RentPayer: wallet, Signer: wallet, Delegate: delegate,
			Seed: seed, VaultIndex: vaultIndex, Constraints: constraints, Replace: replace}.Instruction()
		if err != nil {
			t.Fatal(err)
		}
		events := monitor.events(signature, slot, instruction)
		if len(events) == 0 {
			t.Fatalf("%s is not recognized", signature)
		}
		for _, event := range events {
			if err := monitor.store.applyPolicyEvent(ctx, event); err != nil {
				t.Fatalf("%s: %v", signature, err)
			}
		}
	}
	delegate := func(signature string, slot, nonce uint64) string {
		t.Helper()
		authority, err := subscriptionAuthority(installed.Wallet, installed.TokenMint)
		if err != nil {
			t.Fatal(err)
		}
		delegation := solana.NewWallet().PublicKey().String()
		if _, err := monitor.store.RecordRecurringDelegation(ctx, RecurringDelegationObserved{
			Wallet: installed.Wallet, VaultPubkey: vault.String(), SubscriptionAuthority: authority, RecurringDelegation: delegation,
			Nonce: nonce, AmountPerPeriod: 1_000_000, PeriodLengthSeconds: 2_592_000, StartTimestamp: 1, Signature: signature, Slot: slot,
		}); err != nil {
			t.Fatal(err)
		}
		return delegation
	}
	active := func(table string, policy solana.PublicKey) (active bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT active FROM loyal_yield.`+table+` WHERE policy_account = $1`, policy.String()).Scan(&active); err != nil {
			t.Fatal(table, err)
		}
		return active
	}
	pair := func() (route, setup string, live bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
SELECT route.policy_account, COALESCE(CASE WHEN setup.active THEN setup.policy_account END, ''), vault.active AND route.active
FROM loyal_yield.managed_vaults AS vault
JOIN loyal_yield.route_policies AS route ON route.id = vault.active_policy_id
LEFT JOIN loyal_yield.route_policies AS setup ON setup.id = vault.setup_policy_id
WHERE vault.settings = $1`, settings.String()).Scan(&route, &setup, &live); err != nil {
			t.Fatal(err)
		}
		return route, setup, live
	}
	target := func(policy solana.PublicKey) (status, delegation string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT chain_status, COALESCE(recurring_delegation, '') FROM loyal_yield.balance_sweep_targets WHERE policy_account = $1`,
			policy.String()).Scan(&status, &delegation); err != nil {
			t.Fatal(err)
		}
		return status, delegation
	}

	land("old route", 100, seed, retired, route)
	land("old setup", 101, seed+1, retired, setup)
	land("old autodeposit", 102, seed+2, retired, sweep.Payload.Constraints)
	oldDelegation := delegate("old delegation", 103, 1)
	exec(`INSERT INTO loyal_yield.balance_sweep_policies
    (settings, authority, policy_seed, policy_account, vault_index, vault_pubkey, threshold, last_seen_slot, last_seen_signature)
VALUES ($1, $2, $3, $4, $5, $6, 1, 102, 'old autodeposit')`,
		settings.String(), wallet.String(), int64(seed+2), account(seed+2).String(), int16(vaultIndex), vault.String())
	// The engine looked at the wallet after the removal landed and before the
	// observer recorded it.
	exec(`UPDATE loyal_yield.balance_sweep_targets SET chain_status = 'inconsistent', chain_observation_slot = 250, last_seen_slot = 250`)

	land("new route", 200, seed+3, router, route, account(seed), account(seed+1))
	if route, setup, live := pair(); route != account(seed+3).String() || setup != "" || !live {
		t.Fatalf("after the first transaction the vault runs on route %s, setup %q, live %v", route, setup, live)
	}
	land("new setup", 201, seed+4, router, setup, account(seed+2))
	for range 2 {
		if route, setup, live := pair(); route != account(seed+3).String() || setup != account(seed+4).String() || !live {
			t.Fatalf("after the rotation the vault runs on route %s, setup %q, live %v", route, setup, live)
		}
		if active("route_policies", account(seed)) || active("route_policies", account(seed+1)) || active("balance_sweep_policies", account(seed+2)) {
			t.Fatal("a policy removed by the rotation is still recorded as active")
		}
		if status, _ := target(account(seed + 2)); status != "closed" {
			t.Fatalf("removed Autodeposit is %s, want closed", status)
		}
		// The number the rollout is tracked by.
		var users int
		if err := pool.QueryRow(ctx, `SELECT COUNT(DISTINCT settings) FROM loyal_yield.route_policies
WHERE active AND vault_index = $1 AND delegated_signers && $2::text[]`, int16(vaultIndex), []string{retired.String()}).Scan(&users); err != nil || users != 0 {
			t.Fatalf("%d users still count as not updated (%v)", users, err)
		}
		// The stream replays what it already delivered after a reconnect.
		land("new route", 200, seed+3, router, route, account(seed), account(seed+1))
		land("new setup", 201, seed+4, router, setup, account(seed+2))
	}

	// The owner sets Autodeposit up again. The old delegation is still live.
	land("new autodeposit", 300, seed+5, router, sweep.Payload.Constraints)
	if status, delegation := target(account(seed + 5)); status != "pending" || delegation != "" {
		t.Fatalf("new Autodeposit starts as %s with delegation %q", status, delegation)
	}
	newDelegation := delegate("new delegation", 301, 2)
	if _, delegation := target(account(seed + 5)); delegation != newDelegation {
		t.Fatalf("new Autodeposit uses delegation %q, want %s", delegation, newDelegation)
	}
	if status, delegation := target(account(seed + 2)); status != "closed" || delegation != oldDelegation {
		t.Fatalf("the closed record changed to %s with delegation %q", status, delegation)
	}
}

type chainStub map[string]bool

func (c chainStub) Accounts(_ context.Context, keys []solana.PublicKey, _ rpc.CommitmentType, minContextSlot uint64) (uint64, []*chain.Account, error) {
	accounts := make([]*chain.Account, len(keys))
	for i, key := range keys {
		if c[key.String()] {
			accounts[i] = &chain.Account{Key: key, Owner: squads.ProgramID}
		}
	}
	return minContextSlot + 1, accounts, nil
}

// The correction closes what is gone from chain and nothing else. It leaves a
// route an active vault still runs on, and a policy recorded before it landed.
func TestCorrectionClosesOnlyPoliciesGoneFromChain(t *testing.T) {
	pool := policyRecordsPool(t)
	ctx := context.Background()
	store := NewStore(pool)
	key := func() string { return solana.NewWallet().PublicKey().String() }
	settings, owner, vault := key(), key(), key()
	goneRoute, liveRoute, runningRoute, freshRoute := key(), key(), key(), key()
	goneSweep, liveSweep := key(), key()
	for i, route := range []string{goneRoute, liveRoute, runningRoute, freshRoute} {
		if _, err := pool.Exec(ctx, `
INSERT INTO loyal_yield.route_policies (settings, authority, policy_seed, policy_account, vault_index, vault_pubkey, delegated_signers, threshold,
    route_modes, stable_mints, kamino_markets, kamino_liquidity_mints, swap_lanes, first_seen_at, last_seen_slot, last_seen_signature,
    cluster, source_commitment, finalized_eligible)
VALUES ($1, $2, $3, $4, 1, $5, '{}', 1, '{}', '{}', '{}', '{}', '[]', now() - $6::interval, 100, 'seen', 'mainnet-beta', 'confirmed', FALSE)`,
			settings, owner, i, route, vault, map[bool]string{true: "1 minute", false: "1 day"}[route == freshRoute]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.managed_vaults (settings, vault_index, vault_pubkey, active_policy_id)
SELECT settings, vault_index, vault_pubkey, id FROM loyal_yield.route_policies WHERE policy_account = $1`, runningRoute); err != nil {
		t.Fatal(err)
	}
	for i, sweep := range []string{goneSweep, liveSweep} {
		if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.balance_sweep_policies
    (settings, authority, policy_seed, policy_account, vault_index, vault_pubkey, threshold, first_seen_at, last_seen_slot, last_seen_signature)
VALUES ($1, $2, $3, $4, 1, $5, 1, now() - interval '1 day', 100, 'seen')`, settings, owner, 10+i, sweep, vault); err != nil {
			t.Fatal(err)
		}
	}
	onChain := chainStub{liveRoute: true, liveSweep: true}
	removed, checked, err := store.RemovedPolicies(ctx, onChain)
	if err != nil || checked != 5 || len(removed) != 3 {
		t.Fatalf("checked %d and found %d removed policies (%v), want 5 and 3", checked, len(removed), err)
	}
	for _, policy := range removed {
		if policy.RunsVault != (policy.PolicyAccount == runningRoute) {
			t.Fatalf("%s: runs vault = %v", policy.PolicyAccount, policy.RunsVault)
		}
		if !policy.RunsVault {
			if err := store.RecordPolicyRemoval(ctx, policy.PolicyRemovalInput); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := pool.Query(ctx, `SELECT policy_account FROM loyal_yield.route_policies WHERE active
UNION ALL SELECT policy_account FROM loyal_yield.balance_sweep_policies WHERE active`)
	if err != nil {
		t.Fatal(err)
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{liveRoute, runningRoute, freshRoute, liveSweep}
	slices.Sort(open)
	slices.Sort(want)
	if !slices.Equal(open, want) {
		t.Fatalf("open records %v, want %v", open, want)
	}
	if again, _, err := store.RemovedPolicies(ctx, onChain); err != nil || len(again) != 1 || !again[0].RunsVault {
		t.Fatalf("a second run found %+v (%v), want only the route to review", again, err)
	}
	if _, _, err := store.RemovedPolicies(ctx, chainStub{}); err == nil {
		t.Fatal("a node that knows no policy at all was believed")
	}
}

// policyRecordsPool adds the tables a policy removal touches.
func policyRecordsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := autodepositRecordsPool(t)
	if _, err := pool.Exec(context.Background(), `
CREATE TABLE loyal_yield.route_policies (
    id BIGSERIAL PRIMARY KEY, settings TEXT NOT NULL, authority TEXT NOT NULL, policy_seed BIGINT NOT NULL,
    policy_account TEXT NOT NULL UNIQUE, vault_index SMALLINT NOT NULL, vault_pubkey TEXT NOT NULL,
    delegated_signers TEXT[] NOT NULL, threshold INTEGER NOT NULL, route_modes TEXT[] NOT NULL,
    stable_mints TEXT[] NOT NULL, kamino_markets TEXT[] NOT NULL, kamino_liquidity_mints TEXT[] NOT NULL,
    universe_preset TEXT, risk_profile TEXT, swap_lanes JSONB NOT NULL, active BOOLEAN NOT NULL DEFAULT TRUE,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(), last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(), last_seen_slot BIGINT NOT NULL, last_seen_signature TEXT NOT NULL,
    cluster TEXT NOT NULL, source_commitment TEXT NOT NULL, finalized_eligible BOOLEAN NOT NULL);
CREATE TABLE loyal_yield.managed_vaults (
    id BIGSERIAL PRIMARY KEY, settings TEXT NOT NULL, vault_index SMALLINT NOT NULL, vault_pubkey TEXT NOT NULL,
    active_policy_id BIGINT NOT NULL, setup_policy_id BIGINT, active BOOLEAN NOT NULL DEFAULT TRUE,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(), UNIQUE (settings, vault_index, vault_pubkey));
CREATE TABLE loyal_yield.balance_sweep_policies (
    id BIGSERIAL PRIMARY KEY, settings TEXT NOT NULL, authority TEXT NOT NULL, policy_seed BIGINT NOT NULL,
    policy_account TEXT NOT NULL UNIQUE, vault_index SMALLINT NOT NULL, vault_pubkey TEXT NOT NULL,
    threshold INTEGER NOT NULL, active BOOLEAN NOT NULL DEFAULT TRUE,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(), last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_slot BIGINT NOT NULL, last_seen_signature TEXT NOT NULL,
    closed_at TIMESTAMPTZ, close_signature TEXT, close_slot BIGINT);
CREATE TABLE loyal_yield.cross_mint_swap_policies (
    id BIGSERIAL PRIMARY KEY, cluster TEXT, settings TEXT, authority TEXT, policy_seed BIGINT, policy_account TEXT,
    vault_index SMALLINT, vault_pubkey TEXT, delegated_signer TEXT, source_shard TEXT, max_slippage_bps INTEGER,
    daily_source_mint_spending_cap BIGINT, manifest_fingerprint TEXT, active BOOLEAN, start_eligible BOOLEAN,
    last_mutation TEXT, source_commitment TEXT, last_seen_at TIMESTAMPTZ, last_seen_slot BIGINT, last_seen_signature TEXT);
CREATE TABLE loyal_yield.cross_mint_vault_opt_ins (cluster TEXT, settings TEXT, vault_index SMALLINT, vault_pubkey TEXT);
CREATE TABLE loyal_yield.balance_sweep_scheduled_slots (id BIGINT, target_id BIGINT, status TEXT, updated_at TIMESTAMPTZ);
CREATE TABLE loyal_yield.balance_sweep_surplus_lots (target_id BIGINT, status TEXT, remaining_amount_raw BIGINT, updated_at TIMESTAMPTZ);`); err != nil {
		t.Fatal(err)
	}
	return pool
}
