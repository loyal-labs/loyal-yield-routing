package earn

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMissingArchiveDaysAndBackfillWindows(t *testing.T) {
	start := time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC) // 37 days total
	covered := map[int64]struct{}{
		time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).Unix(): {},
		time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC).Unix(): {},
	}

	missing := missingArchiveDays(start, end, covered)
	if len(missing) != 35 {
		t.Fatalf("missing len = %d, want 35", len(missing))
	}

	windows := buildBackfillWindows(missing, 30)
	if len(windows) != 4 {
		t.Fatalf("windows = %+v, want 4 windows", windows)
	}
	// June 29..July 1 (2 days before covered July 1)
	if !windows[0].start.Equal(time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)) ||
		!windows[0].end.Equal(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window[0] = %+v", windows[0])
	}
	// July 2..Aug 1 (30 days max chunk)
	if !windows[1].start.Equal(time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC)) ||
		!windows[1].end.Equal(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window[1] = %+v", windows[1])
	}
	// Aug 1..Aug 2 (1 day before covered Aug 2)
	if !windows[2].start.Equal(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)) ||
		!windows[2].end.Equal(time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window[2] = %+v", windows[2])
	}
	// Aug 3..Aug 5 (2 trailing days)
	if !windows[3].start.Equal(time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)) ||
		!windows[3].end.Equal(time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window[3] = %+v", windows[3])
	}
}

func TestParseAndReduceKaminoHistorySamples(t *testing.T) {
	body := []byte(`{
		"reserve": "res-usdc",
		"history": [
			{"timestamp": "2026-06-30T03:00:00.000Z", "metrics": {"supplyInterestAPY": 0.05}},
			{"timestamp": "2026-06-30T11:00:00.000Z", "metrics": {"supplyInterestAPY": "0.06"}},
			{"timestamp": "2026-06-30T14:00:00.000Z", "metrics": {"supplyInterestAPY": 0.07}},
			{"timestamp": "2026-06-30T23:00:00.000Z", "metrics": {"supplyInterestAPY": 0.08}},
			{"timestamp": "2026-06-30T23:30:00.000Z", "metrics": {"supplyInterestAPY": 0.99}},
			{"timestamp": "2026-06-30T23:45:00.000Z", "metrics": {"supplyInterestAPY": -0.01}}
		]
	}`)

	points, err := parseKaminoHistoryResponse("res-usdc", body)
	if err != nil {
		t.Fatalf("parseKaminoHistoryResponse failed: %v", err)
	}
	if len(points) != 4 {
		t.Fatalf("filtered points = %d, want 4", len(points))
	}

	reduced := reduceToHalfDaySamples(points)
	if len(reduced) != 2 {
		t.Fatalf("reduced = %+v, want 2 half-day points", reduced)
	}
	if !reduced[0].observedAt.Equal(time.Date(2026, 6, 30, 11, 0, 0, 0, time.UTC)) || reduced[0].supplyAPY != 0.06 {
		t.Fatalf("first half-day sample = %+v, want 11:00 / 0.06", reduced[0])
	}
	if !reduced[1].observedAt.Equal(time.Date(2026, 6, 30, 23, 0, 0, 0, time.UTC)) || reduced[1].supplyAPY != 0.08 {
		t.Fatalf("second half-day sample = %+v, want 23:00 / 0.08", reduced[1])
	}

	if _, err := parseKaminoHistoryResponse("wrong-reserve", body); err == nil {
		t.Fatal("expected reserve mismatch error")
	}
}

func TestFetchKaminoHistoryAndEmptyCooldown(t *testing.T) {
	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"reserve":"res-1","history":[{"timestamp":"2026-07-01T10:00:00Z","metrics":{"supplyInterestAPY":0.065}}]}`))
	}))
	defer server.Close()

	archiver := NewAPYArchiver(nil, nil, server.URL, nil)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)
	points, err := archiver.fetchKaminoHistory(context.Background(), "mkt-1", "res-1", start, end)
	if err != nil {
		t.Fatalf("fetchKaminoHistory failed: %v", err)
	}
	if gotPath != "/kamino-market/mkt-1/reserves/res-1/metrics/history" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "env=mainnet-beta&start=2026-07-01T00%3A00%3A00Z&end=2026-07-03T00%3A00%3A00Z&frequency=hour" {
		t.Fatalf("query = %q", gotQuery)
	}
	if len(points) != 1 || points[0].supplyAPY != 0.065 {
		t.Fatalf("points = %+v", points)
	}

	now := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	covered := map[int64]struct{}{start.Unix(): {}}
	archiver.markEmptyDays("res-1", start, end, covered, now)

	day1 := start
	day2 := start.Add(24 * time.Hour)
	filtered := archiver.filterEmptyCooldown("res-1", []time.Time{day1, day2}, now.Add(time.Hour))
	if len(filtered) != 1 || !filtered[0].Equal(day1) {
		t.Fatalf("cooldown filter = %+v, want only day1", filtered)
	}
	afterExpiry := archiver.filterEmptyCooldown("res-1", []time.Time{day1, day2}, now.Add(apyArchiveEmptyCooldown+time.Minute))
	if len(afterExpiry) != 2 {
		t.Fatalf("after cooldown expiry = %+v, want both days", afterExpiry)
	}
}

func TestAPYArchiverEndToEndAgainstPostgres(t *testing.T) {
	pgURL := os.Getenv("TEST_ARCHIVE_PG_URL")
	if pgURL == "" {
		t.Skip("set TEST_ARCHIVE_PG_URL to run PostgreSQL 18 archive integration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	defer pool.Close()

	// Seed minimal schemas mirroring kamino_timescale and loyal_yield_prod.
	setupSQL := `
CREATE SCHEMA IF NOT EXISTS kamino;
CREATE SCHEMA IF NOT EXISTS loyal_yield;

CREATE TABLE IF NOT EXISTS kamino.reserve_updates (
  observed_at timestamptz NOT NULL,
  reserve text NOT NULL,
  market text,
  reserve_last_update_stale boolean NOT NULL,
  supply_apy double precision NOT NULL
);

CREATE TABLE IF NOT EXISTS kamino.supported_reserves (
  market text NOT NULL,
  liquidity_mint text NOT NULL,
  reserve text NOT NULL
);

CREATE TABLE IF NOT EXISTS loyal_yield.vault_position_snapshots (
  id bigserial PRIMARY KEY,
  observed_at timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS loyal_yield.vault_position_snapshot_positions (
  snapshot_id bigint NOT NULL,
  reserve text NOT NULL,
  market text,
  amount_raw bigint NOT NULL,
  has_value boolean NOT NULL
);

CREATE TABLE IF NOT EXISTS loyal_yield.user_yield_position_holding_events (
  reserve text NOT NULL,
  market text,
  observed_at timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS loyal_yield.user_yield_positions (
  settings text NOT NULL,
  vault_index integer NOT NULL,
  wallet_address text NOT NULL,
  initial_reserve text NOT NULL,
  initial_market text,
  created_at timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS loyal_yield.user_yield_position_deposits (
  settings text NOT NULL,
  vault_index integer NOT NULL,
  wallet_address text NOT NULL,
  confirmed_at timestamptz NOT NULL
);

TRUNCATE kamino.reserve_updates, kamino.supported_reserves,
  loyal_yield.vault_position_snapshots, loyal_yield.vault_position_snapshot_positions,
  loyal_yield.user_yield_position_holding_events, loyal_yield.user_yield_positions,
  loyal_yield.user_yield_position_deposits;
DROP TABLE IF EXISTS kamino.reserve_apy_backfill;
`
	if _, err := pool.Exec(ctx, setupSQL); err != nil {
		t.Fatalf("setup schema: %v", err)
	}

	// Held reserve from Oct 4 (2 days before retention cutoff Oct 6) through Dec 7.
	// Retained reserve_updates starts Dec 5 (so Dec 5 & Dec 6 roll up from reserve_updates;
	// Oct 3..Dec 4 backfill from Kamino history API).
	seedSQL := `
INSERT INTO kamino.supported_reserves (market, liquidity_mint, reserve)
VALUES ('mkt-main', 'USDC', 'res-usdc');

INSERT INTO loyal_yield.vault_position_snapshots (id, observed_at)
VALUES (1, '2026-12-03T12:00:00Z');

INSERT INTO loyal_yield.vault_position_snapshot_positions (snapshot_id, reserve, market, amount_raw, has_value)
VALUES (1, 'res-usdc', 'mkt-main', 100000000, true);

INSERT INTO kamino.reserve_updates (observed_at, reserve, market, reserve_last_update_stale, supply_apy) VALUES
  ('2026-12-05T04:00:00Z', 'res-usdc', 'mkt-main', false, 0.05),
  ('2026-12-05T11:30:00Z', 'res-usdc', 'mkt-main', false, 0.055),
  ('2026-12-05T18:00:00Z', 'res-usdc', 'mkt-main', false, 0.06),
  ('2026-12-05T23:50:00Z', 'res-usdc', 'mkt-main', true,  0.09),
  ('2026-12-06T09:00:00Z', 'res-usdc', 'mkt-main', false, 0.061),
  ('2026-12-06T22:00:00Z', 'res-usdc', 'mkt-main', false, 0.062),
  ('2026-12-07T03:00:00Z', 'res-usdc', 'mkt-main', false, 0.063);
`
	if _, err := pool.Exec(ctx, seedSQL); err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	apiHits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits++
		q := r.URL.Query()
		start, err := time.Parse(time.RFC3339, q.Get("start"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		end, err := time.Parse(time.RFC3339, q.Get("end"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		type histMetric struct {
			SupplyInterestAPY float64 `json:"supplyInterestAPY"`
		}
		type histEntry struct {
			Timestamp string     `json:"timestamp"`
			Metrics   histMetric `json:"metrics"`
		}
		var history []histEntry
		for d := start; d.Before(end); d = d.Add(24 * time.Hour) {
			history = append(history,
				histEntry{Timestamp: d.Add(10 * time.Hour).Format(time.RFC3339), Metrics: histMetric{SupplyInterestAPY: 0.041}},
				histEntry{Timestamp: d.Add(22 * time.Hour).Format(time.RFC3339), Metrics: histMetric{SupplyInterestAPY: 0.042}},
			)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"reserve": "res-usdc",
			"history": history,
		})
	}))
	defer server.Close()

	archiver := NewAPYArchiver(pool, pool, server.URL, nil)
	now := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)

	first, err := archiver.Archive(ctx, now)
	if err != nil {
		t.Fatalf("first Archive failed: %v", err)
	}
	if first.RollupInserted != 4 {
		t.Fatalf("RollupInserted = %d, want 4 (2 half-days x Dec 5 & Dec 6)", first.RollupInserted)
	}
	// Held since Dec 3 -> needStart Dec 2 -> Dec 2, Dec 3, Dec 4 missing -> 1 API window, 6 half-day rows.
	if first.BackfillWindows != 1 || first.BackfillInserted != 6 {
		t.Fatalf("first backfill = windows:%d inserted:%d, want 1/6", first.BackfillWindows, first.BackfillInserted)
	}
	if apiHits != 1 {
		t.Fatalf("apiHits = %d, want 1", apiHits)
	}

	// Second pass must be idempotent (0 new inserts, 0 API hits).
	second, err := archiver.Archive(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second Archive failed: %v", err)
	}
	if second.RollupInserted != 0 || second.BackfillWindows != 0 || second.BackfillInserted != 0 {
		t.Fatalf("second Archive not idempotent: %+v", second)
	}
	if apiHits != 1 {
		t.Fatalf("apiHits after second pass = %d, want 1", apiHits)
	}
}
