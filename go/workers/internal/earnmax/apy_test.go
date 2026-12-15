package earnmax

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestShareAPYLastPointIsTrailingWeek(t *testing.T) {
	var days []DailyStat
	for i := range 8 {
		days = append(days, DailyStat{Day: time.Date(2026, 10, 10+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), TVLRaw: 1_000_000 + float64(i)*100, LPRaw: 1_000_000})
	}
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	got := ShareAPY(days, &LiveShare{LP: 1_000_000, TVL: 997_600}, now)
	if got.Bps == nil {
		t.Fatal("headline undefined")
	}
	last := got.History[len(got.History)-1]
	if last.APYBps != *got.Bps {
		t.Fatalf("last point %d, headline %d", last.APYBps, *got.Bps)
	}
}

func TestShareAPYHistoryStartsWhereAFullWindowExists(t *testing.T) {
	var days []DailyStat
	for i := range 10 {
		days = append(days, DailyStat{Day: time.Date(2026, 10, 10+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), TVLRaw: 1_000_000 + float64(i)*100, LPRaw: 1_000_000})
	}
	got := ShareAPY(days, nil, time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC))
	if first := got.History[0].ObservedAt; first != "2026-10-17T23:59:59Z" {
		t.Fatalf("first history point %s, want 2026-10-17T23:59:59Z", first)
	}
}

func TestPublicAPYShowsRealizedRateAndHistory(t *testing.T) {
	realizedLatest, current := int64(1202), int64(987)
	realized := APY{Bps: &realizedLatest, History: []HistoryPoint{
		{APYBps: 1076, ObservedAt: "2026-12-13T23:59:59Z", day: "2026-12-13"},
		{APYBps: 990, ObservedAt: "2026-12-14T23:59:59Z", day: "2026-12-14"},
		{APYBps: 1202, ObservedAt: "2026-12-15T09:45:00Z", day: "2026-12-15"},
	}}
	rate := CurrentRate{Bps: &current, Days: []RateDay{{
		Day: "2026-12-14", StartMs: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC).UnixMilli(),
		APYBps: 987, ObservedAtMs: time.Date(2026, 12, 15, 7, 57, 0, 0, time.UTC).UnixMilli(),
	}}}
	got := publicAPY(realized, rate)
	if got.APYBps == nil {
		t.Fatal("headline undefined, want 1202")
	}
	if *got.APYBps != 1202 {
		t.Fatalf("headline %d, want 1202", *got.APYBps)
	}
	if got.CurrentApyBps == nil || *got.CurrentApyBps != 987 {
		t.Fatalf("currentApyBps %v, want 987", got.CurrentApyBps)
	}
	want := []string{"1076@2026-12-13T23:59:59Z", "990@2026-12-14T23:59:59Z", "1202@2026-12-15T09:45:00Z"}
	var history []string
	for _, p := range got.History {
		history = append(history, fmt.Sprintf("%d@%s", p.APYBps, p.ObservedAt))
	}
	if !slices.Equal(history, want) {
		t.Fatalf("history %q, want %q", history, want)
	}
	if dates := rnHistory(got.History); dates[2].Date != "2026-12-15" {
		t.Fatalf("app history date %s, want 2026-12-15", dates[2].Date)
	}
}
