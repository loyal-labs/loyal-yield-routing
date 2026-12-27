package webapp

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
)

func TestRotationKeepsOnlyTheAutodepositOnRecord(t *testing.T) {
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
	defer pool.Close()
	if _, err := pool.Exec(ctx, `
DROP SCHEMA IF EXISTS loyal_yield CASCADE;
CREATE SCHEMA loyal_yield;
CREATE TABLE loyal_yield.balance_sweep_targets (
    wallet TEXT, settings TEXT, vault_index SMALLINT, policy_account TEXT,
    chain_status TEXT, desired_active BOOLEAN, last_seen_slot BIGINT);`); err != nil {
		t.Fatal(err)
	}

	account := testEarnAccount(t)
	rules := testRotationRules(t, account)
	closed, paused := testPolicyAddress(t, account, 1).String(), testPolicyAddress(t, account, 2).String()
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.balance_sweep_targets VALUES
($1, $2, $3, $4, 'closed', TRUE, 20),
($1, $2, $3, $5, 'inconsistent', FALSE, 10),
('another wallet', $2, $3, $4, 'active', TRUE, 30)`, account.Wallet.String(), account.Settings.String(), int16(earnprep.EarnVaultIndex), closed, paused); err != nil {
		t.Fatal(err)
	}
	routes := rotationRoutes(t, account, 0,
		installedPolicy{1, retiredCompromisedRouterSigner, rules.autodeposit},
		installedPolicy{2, retiredCompromisedRouterSigner, rules.autodeposit})
	routes.YieldDB = pool

	response, err := routes.prepareEarnPolicyRotation(ctx, account, "")
	if err != nil {
		t.Fatal(err)
	}
	if stages := rotationStages(response); !slices.Equal(stages, []string{"remove_retired", "update_autodeposit"}) {
		t.Fatalf("stages = %v", stages)
	}
	if removed := response.Transactions[0].RemovedPolicyAccounts; !slices.Equal(removed, []string{closed}) {
		t.Fatalf("removed %v, want the closed one %s", removed, closed)
	}
	if updated := response.Transactions[1].UpdatedPolicyAccount; updated == nil || *updated != paused {
		t.Fatalf("updated %v, want the paused one %s", updated, paused)
	}
}
