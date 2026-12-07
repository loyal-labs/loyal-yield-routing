package webapp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestEarningsReadAnswersAtOnceWhileOtherRebuildsHoldEverySlot(t *testing.T) {
	for range cap(earningsRefreshLockSlots) {
		earningsRefreshLockSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range cap(earningsRefreshLockSlots) {
			<-earningsRefreshLockSlots
		}
	})
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	generatedAt := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	unverified := &earningsSnapshotRecord{generatedAt: generatedAt, payload: EarningsRangeSet{Outcome: "ready", Freshness: "fresh"}}
	read := func(snapshot *earningsSnapshotRecord) (EarningsRangeSet, time.Duration, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		deps := earningsReadDeps{
			loadSnapshot: func(context.Context, earningsReadInput, string) (*earningsSnapshotRecord, error) {
				return snapshot, nil
			},
			loadSourceRevision: func(context.Context, earningsReadInput) (string, error) { return "revision", nil },
			now:                func() time.Time { return generatedAt.Add(time.Hour) },
		}
		input := earningsReadInput{cluster: "mainnet", settings: "settings", timezone: "UTC", vaultIndex: 1, walletAddress: "wallet"}
		start := time.Now()
		payload, err := readCachedEarnEarningsRangeSet(ctx, nil, input, func(func(context.Context)) {}, deps)
		return payload, time.Since(start), err
	}

	payload, took, err := read(unverified)
	if err != nil || took > 200*time.Millisecond || payload.Freshness != "stale" || payload.StaleReason == nil || *payload.StaleReason != "refresh_in_progress" {
		t.Fatalf("with a stored snapshot: took %s err=%v freshness=%q, want the snapshot served stale for refresh_in_progress at once", took, err, payload.Freshness)
	}

	_, took, err = read(nil)
	var unavailable *earningsUnavailableError
	if !errors.As(err, &unavailable) || unavailable.code != "earnings_unavailable" || took > 200*time.Millisecond {
		t.Fatalf("without a snapshot: took %s err=%v, want earnings_unavailable at once", took, err)
	}
	if !strings.Contains(logs.String(), `"msg":"earnings-read unavailable"`) || !strings.Contains(logs.String(), `"cause":"refresh_in_progress"`) {
		t.Fatalf("logs %s, want earnings-read unavailable with cause refresh_in_progress", logs.String())
	}
}

func TestEarningsCheckpointResumesAfterOldApyRetentionDrop(t *testing.T) {
	firstDepositAt := time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)
	nov3 := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	dec7 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	retentionCutoff := dec7.AddDate(0, 0, -62)
	reserve := "reserve-usdc"

	now := nov3
	var stored *earningsSnapshotRecord
	var apyStarts []time.Time

	buildDailyApy := func(from, to time.Time, dropBefore *time.Time) []reserveApySample {
		var samples []reserveApySample
		cursor := from.Truncate(24 * time.Hour)
		if cursor.After(from) {
			cursor = cursor.Add(-24 * time.Hour)
		}
		for !cursor.After(to) {
			if dropBefore == nil || !cursor.Before(*dropBefore) {
				samples = append(samples, reserveApySample{
					observedAt: cursor,
					reserve:    earningsString(reserve),
					supplyApy:  0.08,
				})
			}
			cursor = cursor.Add(24 * time.Hour)
		}
		return samples
	}

	var dropBefore *time.Time
	deposit := earningsEvent{
		amountRaw:     100_000_000,
		confirmedAt:   firstDepositAt,
		confirmedSlot: 1,
		liquidityMint: "USDC",
		eventType:     "deposit",
	}
	initialSnapshot := earningsPortfolioSnapshot{
		observedAt:   firstDepositAt,
		observedSlot: 1,
		exposures: []earningsPortfolioExposure{{
			amountRaw:     100_000_000,
			kind:          "kamino",
			liquidityMint: "USDC",
			reserve:       earningsString(reserve),
			sourceID:      "reserve:" + reserve,
		}},
	}

	deps := earningsReadDeps{
		apyTimeout: time.Second,
		now:        func() time.Time { return now },
		loadSnapshot: func(context.Context, earningsReadInput, string) (*earningsSnapshotRecord, error) {
			return stored, nil
		},
		loadSourceRevision: func(context.Context, earningsReadInput) (string, error) {
			return "rev-1", nil
		},
		loadHistoryFingerprint: func(context.Context, earningsReadInput, time.Time) (string, error) {
			return "hist-1", nil
		},
		loadLedgerEvents: func(context.Context, earningsReadInput) ([]earningsEvent, error) {
			return []earningsEvent{deposit}, nil
		},
		loadHoldingEvents: func(context.Context, earningsReadInput) ([]earningsHoldingEvent, error) {
			return nil, nil
		},
		loadPositions: func(context.Context, earningsReadInput) ([]earningsPosition, error) {
			return []earningsPosition{{
				id:                   1,
				initialReserve:       reserve,
				initialLiquidityMint: "USDC",
				principalAmountRaw:   deposit.amountRaw,
			}}, nil
		},
		loadPortfolioSnapshots: func(_ context.Context, _ earningsReadInput, observedSince *time.Time) ([]earningsPortfolioSnapshot, error) {
			if observedSince != nil && initialSnapshot.observedAt.Before(*observedSince) {
				return nil, nil
			}
			return []earningsPortfolioSnapshot{initialSnapshot}, nil
		},
		loadApySamples: func(_ context.Context, _ earningsReadInput, args earningsApyArgs) ([]reserveApySample, error) {
			apyStarts = append(apyStarts, args.start)
			// Mirror earnings_apy.go: previous sample < start plus daily samples in [start, end].
			return buildDailyApy(args.start.Add(-24*time.Hour), args.end, dropBefore), nil
		},
		saveSnapshot: func(_ context.Context, args earningsSaveArgs) error {
			stored = &earningsSnapshotRecord{
				generatedAt:    mustParseISO(args.payload.GeneratedAt),
				payload:        args.payload,
				sourceRevision: args.sourceRevision,
				checkpoint:     args.checkpoint,
			}
			return nil
		},
	}

	input := earningsReadInput{
		cluster:       "mainnet",
		settings:      "settings",
		timezone:      "UTC",
		vaultIndex:    1,
		walletAddress: "wallet",
	}

	first, err := readEarningsRangeSetResuming(context.Background(), input, deps)
	if err != nil {
		t.Fatalf("nov 3 baseline build failed: %v", err)
	}
	if first.Freshness != "fresh" || stored == nil || stored.checkpoint == nil {
		t.Fatalf("expected fresh baseline with checkpoint, got freshness=%q checkpoint=%v", first.Freshness, stored != nil && stored.checkpoint != nil)
	}

	// Simulate 62-day hypertable retention dropping kamino.reserve_updates before Oct 6.
	now = dec7
	dropBefore = &retentionCutoff

	resumed, err := readEarningsRangeSetResuming(context.Background(), input, deps)
	if err != nil {
		t.Fatalf("dec 7 checkpoint resume failed: %v", err)
	}
	if resumed.Freshness != "fresh" {
		t.Fatalf("expected fresh Dec 7 payload after retention drop, got freshness=%q staleReason=%v", resumed.Freshness, resumed.StaleReason)
	}
	bars := resumed.Ranges.ThirtyD.Bars
	if len(bars) != 30 {
		t.Fatalf("expected 30 daily bars, got %d", len(bars))
	}
	lastBar := bars[len(bars)-1]
	if lastBar.Label != "Dec 7" {
		t.Fatalf("expected latest bar Dec 7, got %q (endAt=%s)", lastBar.Label, lastBar.EndAt)
	}
	if resumed.Ranges.All.LifetimeEarnedUsd <= first.Ranges.All.LifetimeEarnedUsd {
		t.Fatalf("expected Dec 7 lifetime earnings (%f) > Nov 3 (%f)", resumed.Ranges.All.LifetimeEarnedUsd, first.Ranges.All.LifetimeEarnedUsd)
	}
	if got := apyStarts[len(apyStarts)-1]; !got.Equal(time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected checkpoint resume APY query start at 2026-11-03T00:00:00Z, got %s", got.Format(time.RFC3339))
	}
}

func TestEarningsApyHalfDaySamplingClearsOutageGap(t *testing.T) {
	// Mirrors the real Kamino Aug 6 15:00Z -> Aug 7 23:00Z (32h) archived gap
	// for a wallet whose first deposit falls at 17:26Z.
	reserve := "reserve-usdc"
	start := time.Date(2026, 8, 5, 17, 26, 0, 0, time.UTC)
	end := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)

	stored := []time.Time{
		time.Date(2026, 8, 5, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 5, 23, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 6, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 6, 15, 0, 0, 0, time.UTC),
		// 32h gap across the Aug 6-7 Kamino outage.
		time.Date(2026, 8, 7, 23, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 8, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 8, 23, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 9, 11, 0, 0, 0, time.UTC),
	}

	bucket := func(interval time.Duration) []reserveApySample {
		seen := map[int64]bool{}
		var out []reserveApySample
		add := func(ts time.Time) {
			if seen[ts.UnixNano()] {
				return
			}
			seen[ts.UnixNano()] = true
			out = append(out, reserveApySample{observedAt: ts, reserve: earningsString(reserve), supplyApy: 0.06})
		}
		// Previous sample (< start) and latest sample (<= end).
		var prev, latest time.Time
		for _, ts := range stored {
			if ts.Before(start) {
				prev = ts
			}
			if !ts.After(end) {
				latest = ts
			}
		}
		if !prev.IsZero() {
			add(prev)
		}
		for bucketStart := start; !bucketStart.After(end); bucketStart = bucketStart.Add(interval) {
			bucketEnd := bucketStart.Add(interval)
			var pick time.Time
			for _, ts := range stored {
				if !ts.Before(bucketStart) && ts.Before(bucketEnd) && !ts.After(end) {
					pick = ts
				}
			}
			if !pick.IsZero() {
				add(pick)
			}
		}
		if !latest.IsZero() {
			add(latest)
		}
		return out
	}

	snapshots := []earningsPortfolioSnapshot{{
		observedAt:   start,
		observedSlot: 1,
		exposures: []earningsPortfolioExposure{{
			amountRaw:     100_000_000,
			kind:          "kamino",
			liquidityMint: "USDC",
			reserve:       earningsString(reserve),
			sourceID:      "reserve:" + reserve,
		}},
	}}

	dailyCov := getPortfolioEarningsCoverage(bucket(24*time.Hour), end, snapshots)
	if len(dailyCov.GappedReserves) != 1 || dailyCov.MaxSampleGapMs == nil || *dailyCov.MaxSampleGapMs <= int64(36*time.Hour/time.Millisecond) {
		t.Fatalf("24h sampling should trip the 36h gate on a 32h gap, got %+v", dailyCov)
	}

	halfDayCov := getPortfolioEarningsCoverage(bucket(time.Duration(earningsApySampleIntervalSeconds)*time.Second), end, snapshots)
	if len(halfDayCov.GappedReserves) != 0 || len(halfDayCov.MissingReserves) != 0 || len(halfDayCov.StaleReserves) != 0 {
		t.Fatalf("12h sampling should clear a 32h gap cleanly, got %+v", halfDayCov)
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	snap := &earningsSnapshotRecord{generatedAt: start, payload: EarningsRangeSet{Outcome: "ready", Freshness: "fresh"}}
	_, err := earningsReadFailure(&earningsUnavailableError{
		code:       earningsIncompleteCode,
		message:    "Earn APY history coverage is incomplete.",
		detailCode: "apy_coverage_incomplete",
		coverage:   &dailyCov,
	}, snap, end, time.Now())
	if err != nil {
		t.Fatalf("stale fallback returned unexpected error: %v", err)
	}
	logged := logs.String()
	for _, want := range []string{`"errorDetailCode":"apy_coverage_incomplete"`, `"gappedReserves":["reserve-usdc"]`, `"maxSampleGapMs":`} {
		if !strings.Contains(logged, want) {
			t.Fatalf("stale log %s missing %s", logged, want)
		}
	}
}
