package multiply

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Opt-in, disposable local Postgres only. Never point this at a shared database.
func TestInflightCountIgnoresOtherEngineVersionsAndRespectsRouteScope(t *testing.T) {
	dsn := os.Getenv("EARNMAX_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set EARNMAX_TEST_DATABASE_URL to a disposable local database")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if config.Host != "127.0.0.1" || !strings.HasPrefix(config.Database, "earnmax_test") {
		t.Fatal("requires a disposable local earnmax_test database")
	}
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		CREATE SCHEMA IF NOT EXISTS loyal_yield;
		CREATE TABLE loyal_yield.multiply_operations (
			engine_version text NOT NULL,
			route_key text NOT NULL,
			status text NOT NULL
		)`)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		engineVersion string
		routeKey      string
		status        string
	}{
		// Backyard and legacy engines share loyal_yield.multiply_operations and must never count as retail multiply inflight.
		{"backyard_rwa_v1", "rwa-multiply:ST999VUTo5QExYEX9bz1oDDoKGkjXG9zpphy4Hj7VWh", "broadcast_intent"},
		{"backyard_rwa_v1", "backyard:6HTfVjwk5FfW4GH67hmEen7VHeURdB5EJj6E429qTrUY", "confirmed"},
		{"backyard_rwa_v1", "backyard:6HTfVjwk5FfW4GH67hmEen7VHeURdB5EJj6E429qTrUY", "signed_persisted"},
		{"earn_max_v1", "route-legacy", "broadcast_intent"},
		// Retail multiply non-inflight statuses.
		{EngineVersion, "route-a", "prepared"},
		{EngineVersion, "route-a", "reconciled"},
		{EngineVersion, "route-a", "expired"},
		{EngineVersion, "route-a", "manual_recovery"},
		// Retail multiply inflight statuses across two routes.
		{EngineVersion, "route-a", "signed_persisted"},
		{EngineVersion, "route-a", "broadcast_intent"},
		{EngineVersion, "route-b", "confirmed"},
		{EngineVersion, "route-b", "reconciliation_pending"},
	}
	for _, row := range rows {
		if _, err := tx.Exec(ctx,
			`INSERT INTO loyal_yield.multiply_operations (engine_version, route_key, status) VALUES ($1, $2, $3)`,
			row.engineVersion, row.routeKey, row.status); err != nil {
			t.Fatal(err)
		}
	}

	gotAll, err := inflightCount(ctx, tx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotAll != 4 {
		t.Fatalf("inflightCount(all) = %d, want 4", gotAll)
	}

	routeA := "route-a"
	gotRouteA, err := inflightCount(ctx, tx, &routeA)
	if err != nil {
		t.Fatal(err)
	}
	if gotRouteA != 2 {
		t.Fatalf("inflightCount(route-a) = %d, want 2", gotRouteA)
	}

	routeOther := "rwa-multiply:ST999VUTo5QExYEX9bz1oDDoKGkjXG9zpphy4Hj7VWh"
	gotOther, err := inflightCount(ctx, tx, &routeOther)
	if err != nil {
		t.Fatal(err)
	}
	if gotOther != 0 {
		t.Fatalf("inflightCount(backyard route) = %d, want 0", gotOther)
	}
}
