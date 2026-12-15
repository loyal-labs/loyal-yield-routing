package observer

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/prometheus/client_golang/prometheus"
)

func TestCheckEarnInvariantsReportsUnscopedSnapshotsAndPrincipalDrift(t *testing.T) {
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
CREATE TABLE loyal_yield.managed_vaults (
    id BIGSERIAL PRIMARY KEY,
    vault_index SMALLINT NOT NULL,
    active BOOLEAN NOT NULL DEFAULT TRUE
);
CREATE TABLE loyal_yield.vault_position_snapshots (
    id BIGSERIAL PRIMARY KEY,
    vault_id BIGINT NOT NULL REFERENCES loyal_yield.managed_vaults(id),
    is_current BOOLEAN NOT NULL DEFAULT TRUE,
    context JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE TABLE loyal_yield.user_yield_positions (
    id BIGSERIAL PRIMARY KEY,
    vault_index SMALLINT NOT NULL,
    status loyal_yield.yield_position_status NOT NULL,
    principal_amount_raw BIGINT NOT NULL,
    current_amount_raw BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
INSERT INTO loyal_yield.managed_vaults (id, vault_index, active) VALUES (1, 1, TRUE), (2, 1, TRUE), (3, 1, FALSE);
INSERT INTO loyal_yield.vault_position_snapshots (vault_id, is_current, context) VALUES
    (1, TRUE, '{"kind":"earn_laserstream_direct","publication_scope":"complete_product_vault"}'::jsonb),
    (2, TRUE, '{"kind":"earn_laserstream_direct"}'::jsonb),
    (3, TRUE, '{"kind":"earn_laserstream_direct"}'::jsonb);
INSERT INTO loyal_yield.user_yield_positions (vault_index, status, principal_amount_raw, current_amount_raw, created_at) VALUES
    (1, 'active', 440544952, 250063767, '2026-08-14T00:00:00Z'),
    (1, 'active', 200000000, 100000000, '2026-11-01T00:00:00Z'),
    (1, 'active', 100500000, 100000000, '2026-11-01T00:00:00Z'),
    (1, 'closed', 500000000, 0,         '2026-11-01T00:00:00Z');
`); err != nil {
		t.Fatal(err)
	}

	m := &Maintenance{yield: pool}
	inv, err := m.CheckEarnInvariants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if inv.UnscopedCurrentSnapshots != 1 || inv.PostObserverPrincipalDrift != 1 || inv.LegacyPrincipalDrift != 1 {
		t.Fatalf("unexpected invariants: %+v, want {1, 1, 1}", inv)
	}

	reg := prometheus.NewRegistry()
	facts := engine.NewFacts(reg)
	facts.EarnInvariants(inv.UnscopedCurrentSnapshots, inv.PostObserverPrincipalDrift, inv.LegacyPrincipalDrift)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var seenUnscoped, seenPost, seenLegacy bool
	for _, mf := range mfs {
		switch mf.GetName() {
		case "loyal_earn_unscoped_current_snapshots":
			seenUnscoped = mf.GetMetric()[0].GetGauge().GetValue() == 1
		case "loyal_earn_principal_exceeds_current_positions":
			for _, metric := range mf.GetMetric() {
				for _, lp := range metric.GetLabel() {
					if lp.GetName() == "cohort" && lp.GetValue() == "post_observer" && metric.GetGauge().GetValue() == 1 {
						seenPost = true
					}
					if lp.GetName() == "cohort" && lp.GetValue() == "legacy" && metric.GetGauge().GetValue() == 1 {
						seenLegacy = true
					}
				}
			}
		}
	}
	if !seenUnscoped || !seenPost || !seenLegacy {
		t.Fatalf("metrics not exported as expected: unscoped=%v post=%v legacy=%v", seenUnscoped, seenPost, seenLegacy)
	}
}
