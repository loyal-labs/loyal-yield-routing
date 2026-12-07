package earn

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	APYArchiveInterval       = 6 * time.Hour
	APYArchiveContinueDelay  = 30 * time.Second
	APYArchiveInitialDelay   = 15 * time.Second
	apyArchiveSlotDuration   = 12 * time.Hour
	apyArchiveRollupLookback = 65
	apyArchiveSteadyLookback = 3
	apyArchiveWindowDays     = 30
	apyArchiveMaxAPIWindows  = 12
	apyArchiveAPIPause       = 250 * time.Millisecond
	apyArchiveEmptyCooldown  = 24 * time.Hour
	apyArchiveQueryTimeout   = 30 * time.Second
	apyArchiveHTTPTimeout    = 30 * time.Second
	apyArchiveMaxBodyBytes   = 8 << 20
	apyArchiveRollupSource   = "daily_retention_rollup"
	apyArchiveBackfillSource = "kamino_api_backfill"
)

const createReserveApyBackfillTableSQL = `CREATE TABLE IF NOT EXISTS kamino.reserve_apy_backfill (
  reserve text NOT NULL,
  observed_at timestamptz NOT NULL,
  supply_apy double precision NOT NULL,
  market text,
  source text NOT NULL DEFAULT 'kamino_api_backfill',
  inserted_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (reserve, observed_at)
)`

type APYArchiveReport struct {
	HeldReserves     int
	TrackedReserves  int
	RollupInserted   int64
	BackfillWindows  int
	BackfillInserted int64
	BackfillErrors   int
	MoreWork         bool
}

type APYArchiver struct {
	timescale, neon *pgxpool.Pool
	kaminoAPIBase   string
	httpClient      *http.Client
	logger          *slog.Logger

	mu                sync.Mutex
	lastFullRollupDay time.Time
	emptyUntil        map[string]time.Time
}

func NewAPYArchiver(timescale, neon *pgxpool.Pool, kaminoAPIBase string, logger *slog.Logger) *APYArchiver {
	if logger == nil {
		logger = slog.Default()
	}
	return &APYArchiver{
		timescale:     timescale,
		neon:          neon,
		kaminoAPIBase: strings.TrimRight(strings.TrimSpace(kaminoAPIBase), "/"),
		httpClient:    &http.Client{Timeout: apyArchiveHTTPTimeout},
		logger:        logger,
		emptyUntil:    make(map[string]time.Time),
	}
}

type archiveReserveTarget struct {
	reserve   string
	market    string
	needStart time.Time
	held      bool
}

type archiveDayWindow struct {
	start time.Time
	end   time.Time
}

type archiveAPYSample struct {
	observedAt time.Time
	supplyAPY  float64
}

func (a *APYArchiver) Archive(ctx context.Context, now time.Time) (APYArchiveReport, error) {
	var report APYArchiveReport
	todayUTC := now.UTC().Truncate(24 * time.Hour)

	if err := a.ensureTable(ctx); err != nil {
		return report, err
	}

	allTargets, heldTargets, err := a.loadTargets(ctx)
	if err != nil {
		return report, err
	}
	report.TrackedReserves = len(allTargets)
	report.HeldReserves = len(heldTargets)
	if len(allTargets) == 0 {
		return report, nil
	}

	rollupInserted, err := a.rollupRetainedUpdates(ctx, todayUTC, allTargets)
	if err != nil {
		return report, err
	}
	report.RollupInserted = rollupInserted

	if a.kaminoAPIBase == "" || len(heldTargets) == 0 {
		return report, nil
	}

	windows, inserted, errs, more, err := a.backfillHistoricalGaps(ctx, now.UTC(), todayUTC, heldTargets)
	if err != nil {
		return report, err
	}
	report.BackfillWindows = windows
	report.BackfillInserted = inserted
	report.BackfillErrors = errs
	report.MoreWork = more
	return report, nil
}

func (a *APYArchiver) ensureTable(ctx context.Context) error {
	qctx, cancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	defer cancel()
	if _, err := a.timescale.Exec(qctx, createReserveApyBackfillTableSQL); err != nil {
		return fmt.Errorf("ensure kamino.reserve_apy_backfill: %w", err)
	}
	return nil
}

func (a *APYArchiver) loadTargets(ctx context.Context) ([]archiveReserveTarget, []archiveReserveTarget, error) {
	byReserve := make(map[string]*archiveReserveTarget)

	qctx, cancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	defer cancel()
	rows, err := a.neon.Query(qctx, `
WITH vault_first_deposit AS (
  SELECT settings, vault_index, wallet_address, MIN(confirmed_at) AS first_deposit_at
  FROM loyal_yield.user_yield_position_deposits
  GROUP BY settings, vault_index, wallet_address
),
held AS (
  SELECT c.reserve, NULLIF(c.market, '') AS market, 1 AS priority, MIN(c.observed_at) AS earliest_at
  FROM loyal_yield.vault_reserve_positions_current c
  WHERE c.has_value = true AND c.amount_raw > 0 AND c.reserve <> ''
  GROUP BY c.reserve, NULLIF(c.market, '')
  UNION ALL
  SELECT h.reserve, NULLIF(h.market, '') AS market, 2 AS priority, MIN(h.observed_at) AS earliest_at
  FROM loyal_yield.user_yield_position_holding_events h
  WHERE h.reserve <> ''
  GROUP BY h.reserve, NULLIF(h.market, '')
  UNION ALL
  SELECT p.current_reserve AS reserve,
         NULLIF(p.current_market, '') AS market,
         3 AS priority,
         MIN(LEAST(p.created_at, COALESCE(d.first_deposit_at, p.created_at))) AS earliest_at
  FROM loyal_yield.user_yield_positions p
  LEFT JOIN vault_first_deposit d
    ON d.settings = p.settings
   AND d.vault_index = p.vault_index
   AND d.wallet_address = p.wallet_address
  WHERE p.current_reserve IS NOT NULL AND p.current_reserve <> ''
  GROUP BY p.current_reserve, NULLIF(p.current_market, '')
  UNION ALL
  SELECT p.initial_reserve AS reserve,
         NULLIF(p.initial_market, '') AS market,
         4 AS priority,
         MIN(LEAST(p.created_at, COALESCE(d.first_deposit_at, p.created_at))) AS earliest_at
  FROM loyal_yield.user_yield_positions p
  LEFT JOIN vault_first_deposit d
    ON d.settings = p.settings
   AND d.vault_index = p.vault_index
   AND d.wallet_address = p.wallet_address
  WHERE p.initial_reserve <> ''
  GROUP BY p.initial_reserve, NULLIF(p.initial_market, '')
)
SELECT reserve,
       COALESCE((ARRAY_AGG(market ORDER BY priority ASC, earliest_at DESC) FILTER (WHERE market IS NOT NULL))[1], '') AS market,
       MIN(earliest_at) AS earliest_at
FROM held
GROUP BY reserve
ORDER BY reserve`)
	if err != nil {
		return nil, nil, fmt.Errorf("load held Earn reserves: %w", err)
	}
	for rows.Next() {
		var reserve, market string
		var earliest time.Time
		if err := rows.Scan(&reserve, &market, &earliest); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan held Earn reserve: %w", err)
		}
		needStart := earliest.UTC().Add(-24 * time.Hour).Truncate(24 * time.Hour)
		byReserve[reserve] = &archiveReserveTarget{
			reserve:   reserve,
			market:    strings.TrimSpace(market),
			needStart: needStart,
			held:      true,
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("iterate held Earn reserves: %w", err)
	}
	rows.Close()

	tsCtx, tsCancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	defer tsCancel()
	supportedRows, err := a.timescale.Query(tsCtx, `
SELECT reserve, COALESCE(NULLIF(market, ''), '')
FROM kamino.supported_reserves
WHERE reserve <> ''
ORDER BY reserve`)
	if err != nil {
		return nil, nil, fmt.Errorf("load supported Kamino reserves: %w", err)
	}
	supportedMarkets := make(map[string]bool)
	for supportedRows.Next() {
		var reserve, market string
		if err := supportedRows.Scan(&reserve, &market); err != nil {
			supportedRows.Close()
			return nil, nil, fmt.Errorf("scan supported Kamino reserve: %w", err)
		}
		market = strings.TrimSpace(market)
		if existing, ok := byReserve[reserve]; ok {
			if market != "" {
				// kamino.supported_reserves holds the canonical on-chain market;
				// override legacy position rows whose recorded market can be wrong.
				existing.market = market
				supportedMarkets[reserve] = true
			}
		} else {
			byReserve[reserve] = &archiveReserveTarget{
				reserve: reserve,
				market:  market,
			}
			if market != "" {
				supportedMarkets[reserve] = true
			}
		}
	}
	if err := supportedRows.Err(); err != nil {
		supportedRows.Close()
		return nil, nil, fmt.Errorf("iterate supported Kamino reserves: %w", err)
	}
	supportedRows.Close()

	// For held reserves absent from kamino.supported_reserves, prefer the
	// canonical market on kamino.reserve_updates over legacy loyal_yield rows.
	for _, target := range byReserve {
		if !target.held || supportedMarkets[target.reserve] {
			continue
		}
		mctx, mcancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
		var market string
		err := a.timescale.QueryRow(mctx, `
SELECT COALESCE(NULLIF(market, ''), '')
FROM kamino.reserve_updates
WHERE reserve = $1 AND market IS NOT NULL AND market <> ''
ORDER BY observed_at DESC
LIMIT 1`, target.reserve).Scan(&market)
		mcancel()
		if err != nil && err != pgx.ErrNoRows {
			return nil, nil, fmt.Errorf("resolve market for reserve %s: %w", target.reserve, err)
		}
		if resolved := strings.TrimSpace(market); resolved != "" {
			target.market = resolved
		}
	}

	all := make([]archiveReserveTarget, 0, len(byReserve))
	held := make([]archiveReserveTarget, 0, len(byReserve))
	for _, target := range byReserve {
		all = append(all, *target)
		if target.held {
			held = append(held, *target)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].reserve < all[j].reserve })
	sort.Slice(held, func(i, j int) bool { return held[i].reserve < held[j].reserve })
	return all, held, nil
}

type slotKey struct {
	reserve string
	day     int64
	half    int
}

func (a *APYArchiver) rollupRetainedUpdates(ctx context.Context, todayUTC time.Time, targets []archiveReserveTarget) (int64, error) {
	qctx, cancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	var earliest time.Time
	err := a.timescale.QueryRow(qctx, `SELECT observed_at FROM kamino.reserve_updates ORDER BY observed_at ASC LIMIT 1`).Scan(&earliest)
	cancel()
	if err == pgx.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read earliest retained reserve update: %w", err)
	}

	earliestDay := earliest.UTC().Truncate(24 * time.Hour)
	if !earliestDay.Before(todayUTC) {
		return 0, nil
	}

	a.mu.Lock()
	fullDone := !a.lastFullRollupDay.IsZero()
	a.mu.Unlock()

	lookbackDays := apyArchiveRollupLookback
	if fullDone {
		lookbackDays = apyArchiveSteadyLookback
	}
	rollupStart := todayUTC.AddDate(0, 0, -lookbackDays)
	if earliestDay.After(rollupStart) {
		rollupStart = earliestDay
	}

	existingSlots, err := a.loadExistingHalfDaySlots(ctx, rollupStart, todayUTC)
	if err != nil {
		return 0, err
	}

	var inserted int64
	for day := rollupStart; day.Before(todayUTC); day = day.Add(24 * time.Hour) {
		for half := 0; half < 2; half++ {
			var missingReserves, missingMarkets []string
			for _, target := range targets {
				if _, ok := existingSlots[slotKey{reserve: target.reserve, day: day.Unix(), half: half}]; ok {
					continue
				}
				missingReserves = append(missingReserves, target.reserve)
				missingMarkets = append(missingMarkets, target.market)
			}
			if len(missingReserves) == 0 {
				continue
			}

			slotStart := day.Add(time.Duration(half) * apyArchiveSlotDuration)
			ictx, icancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
			tag, execErr := a.timescale.Exec(ictx, `
INSERT INTO kamino.reserve_apy_backfill (reserve, observed_at, supply_apy, market, source)
SELECT r.reserve, s.observed_at, s.supply_apy, COALESCE(NULLIF(s.market, ''), NULLIF(r.market, '')), $4
FROM unnest($1::text[], $2::text[]) AS r(reserve, market)
CROSS JOIN LATERAL (
  SELECT observed_at, supply_apy, market
  FROM kamino.reserve_updates
  WHERE reserve = r.reserve
    AND observed_at >= $3::timestamptz
    AND observed_at < $3::timestamptz + interval '12 hours'
    AND reserve_last_update_stale = false
    AND supply_apy >= 0
    AND supply_apy < $5
  ORDER BY observed_at DESC
  LIMIT 1
) s
ON CONFLICT (reserve, observed_at) DO NOTHING`,
				missingReserves, missingMarkets, slotStart, apyArchiveRollupSource, apyMaxSupply,
			)
			icancel()
			if execErr != nil {
				return inserted, fmt.Errorf("roll up reserve APY slot %s: %w", slotStart.Format(time.RFC3339), execErr)
			}
			inserted += tag.RowsAffected()
		}
	}

	a.mu.Lock()
	a.lastFullRollupDay = todayUTC
	a.mu.Unlock()
	return inserted, nil
}

func (a *APYArchiver) loadExistingHalfDaySlots(ctx context.Context, start, end time.Time) (map[slotKey]struct{}, error) {
	qctx, cancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	defer cancel()
	rows, err := a.timescale.Query(qctx, `
SELECT reserve,
       date_trunc('day', observed_at, 'UTC') AS utc_day,
       CASE WHEN EXTRACT(HOUR FROM observed_at AT TIME ZONE 'UTC') < 12 THEN 0 ELSE 1 END AS half
FROM kamino.reserve_apy_backfill
WHERE observed_at >= $1 AND observed_at < $2
  AND supply_apy >= 0 AND supply_apy < $3
GROUP BY 1, 2, 3`, start, end, apyMaxSupply)
	if err != nil {
		return nil, fmt.Errorf("load existing backfill half-day slots: %w", err)
	}
	defer rows.Close()
	slots := make(map[slotKey]struct{})
	for rows.Next() {
		var reserve string
		var utcDay time.Time
		var half int
		if err := rows.Scan(&reserve, &utcDay, &half); err != nil {
			return nil, fmt.Errorf("scan existing backfill half-day slot: %w", err)
		}
		slots[slotKey{reserve: reserve, day: utcDay.UTC().Unix(), half: half}] = struct{}{}
	}
	return slots, rows.Err()
}

func (a *APYArchiver) backfillHistoricalGaps(
	ctx context.Context,
	nowUTC, todayUTC time.Time,
	heldTargets []archiveReserveTarget,
) (windowsFetched int, inserted int64, errCount int, moreWork bool, err error) {
	var minNeedStart time.Time
	reserves := make([]string, 0, len(heldTargets))
	for _, target := range heldTargets {
		if target.market == "" || !target.needStart.Before(todayUTC) {
			continue
		}
		reserves = append(reserves, target.reserve)
		if minNeedStart.IsZero() || target.needStart.Before(minNeedStart) {
			minNeedStart = target.needStart
		}
	}
	if len(reserves) == 0 {
		return 0, 0, 0, false, nil
	}

	coveredByReserve, err := a.loadCoveredDays(ctx, reserves, minNeedStart, todayUTC)
	if err != nil {
		return 0, 0, 0, false, err
	}

	for _, target := range heldTargets {
		if target.market == "" || !target.needStart.Before(todayUTC) {
			continue
		}
		missing := missingArchiveDays(target.needStart, todayUTC, coveredByReserve[target.reserve])
		missing = a.filterEmptyCooldown(target.reserve, missing, nowUTC)
		if len(missing) == 0 {
			continue
		}

		windows := buildBackfillWindows(missing, apyArchiveWindowDays)
		for _, window := range windows {
			if windowsFetched >= apyArchiveMaxAPIWindows {
				return windowsFetched, inserted, errCount, true, nil
			}
			if windowsFetched > 0 {
				select {
				case <-ctx.Done():
					return windowsFetched, inserted, errCount, true, ctx.Err()
				case <-time.After(apyArchiveAPIPause):
				}
			}
			windowsFetched++

			points, fetchErr := a.fetchKaminoHistory(ctx, target.market, target.reserve, window.start, window.end)
			if fetchErr != nil {
				if ctx.Err() != nil {
					return windowsFetched, inserted, errCount, true, ctx.Err()
				}
				errCount++
				a.logger.Warn("Kamino historical APY backfill window failed",
					"event", "kamino_apy_backfill_window_failed",
					"reserve", target.reserve,
					"market", target.market,
					"start", window.start.Format(time.RFC3339),
					"end", window.end.Format(time.RFC3339),
					"error", fetchErr,
				)
				continue
			}

			samples := reduceToHalfDaySamples(points)
			if len(samples) > 0 {
				n, upsertErr := a.upsertBackfillSamples(ctx, target.reserve, target.market, samples)
				if upsertErr != nil {
					return windowsFetched, inserted, errCount, true, upsertErr
				}
				inserted += n
			}

			coveredInWindow := make(map[int64]struct{}, len(samples))
			for _, sample := range samples {
				coveredInWindow[sample.observedAt.UTC().Truncate(24*time.Hour).Unix()] = struct{}{}
			}
			a.markEmptyDays(target.reserve, window.start, window.end, coveredInWindow, nowUTC)
		}
	}

	return windowsFetched, inserted, errCount, false, nil
}

func (a *APYArchiver) loadCoveredDays(ctx context.Context, reserves []string, start, end time.Time) (map[string]map[int64]struct{}, error) {
	qctx, cancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	defer cancel()
	rows, err := a.timescale.Query(qctx, `
SELECT reserve, date_trunc('day', observed_at, 'UTC') AS utc_day
FROM kamino.reserve_apy_backfill
WHERE reserve = ANY($1::text[])
  AND observed_at >= $2 AND observed_at < $3
  AND supply_apy >= 0 AND supply_apy < $4
GROUP BY 1, 2`, reserves, start, end, apyMaxSupply)
	if err != nil {
		return nil, fmt.Errorf("load covered backfill days: %w", err)
	}
	defer rows.Close()
	covered := make(map[string]map[int64]struct{}, len(reserves))
	for rows.Next() {
		var reserve string
		var utcDay time.Time
		if err := rows.Scan(&reserve, &utcDay); err != nil {
			return nil, fmt.Errorf("scan covered backfill day: %w", err)
		}
		days := covered[reserve]
		if days == nil {
			days = make(map[int64]struct{})
			covered[reserve] = days
		}
		days[utcDay.UTC().Unix()] = struct{}{}
	}
	return covered, rows.Err()
}

func (a *APYArchiver) filterEmptyCooldown(reserve string, days []time.Time, nowUTC time.Time) []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]time.Time, 0, len(days))
	for _, day := range days {
		key := reserve + "|" + day.Format("2006-01-02")
		if until, ok := a.emptyUntil[key]; ok {
			if nowUTC.Before(until) {
				continue
			}
			delete(a.emptyUntil, key)
		}
		out = append(out, day)
	}
	return out
}

func (a *APYArchiver) markEmptyDays(reserve string, start, end time.Time, covered map[int64]struct{}, nowUTC time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	until := nowUTC.Add(apyArchiveEmptyCooldown)
	for day := start; day.Before(end); day = day.Add(24 * time.Hour) {
		if _, ok := covered[day.Unix()]; ok {
			continue
		}
		a.emptyUntil[reserve+"|"+day.Format("2006-01-02")] = until
	}
}

func (a *APYArchiver) upsertBackfillSamples(ctx context.Context, reserve, market string, samples []archiveAPYSample) (int64, error) {
	times := make([]time.Time, len(samples))
	apys := make([]float64, len(samples))
	for i, sample := range samples {
		times[i] = sample.observedAt
		apys[i] = sample.supplyAPY
	}
	qctx, cancel := context.WithTimeout(ctx, apyArchiveQueryTimeout)
	defer cancel()
	tag, err := a.timescale.Exec(qctx, `
INSERT INTO kamino.reserve_apy_backfill (reserve, observed_at, supply_apy, market, source)
SELECT $1, t.observed_at, t.supply_apy, NULLIF($2, ''), $3
FROM unnest($4::timestamptz[], $5::double precision[]) AS t(observed_at, supply_apy)
ON CONFLICT (reserve, observed_at) DO NOTHING`,
		reserve, market, apyArchiveBackfillSource, times, apys,
	)
	if err != nil {
		return 0, fmt.Errorf("upsert Kamino API backfill rows for %s: %w", reserve, err)
	}
	return tag.RowsAffected(), nil
}

func (a *APYArchiver) fetchKaminoHistory(ctx context.Context, market, reserve string, start, end time.Time) ([]archiveAPYSample, error) {
	endpoint := fmt.Sprintf(
		"%s/kamino-market/%s/reserves/%s/metrics/history?env=mainnet-beta&start=%s&end=%s&frequency=hour",
		a.kaminoAPIBase,
		url.PathEscape(market),
		url.PathEscape(reserve),
		url.QueryEscape(start.UTC().Format(time.RFC3339)),
		url.QueryEscape(end.UTC().Format(time.RFC3339)),
	)
	reqCtx, cancel := context.WithTimeout(ctx, apyArchiveHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, apyArchiveMaxBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from Kamino history API", resp.StatusCode)
	}
	return parseKaminoHistoryResponse(reserve, body)
}

type kaminoHistoryResponse struct {
	Reserve string `json:"reserve"`
	History []struct {
		Timestamp string `json:"timestamp"`
		Metrics   struct {
			SupplyInterestAPY json.RawMessage `json:"supplyInterestAPY"`
		} `json:"metrics"`
	} `json:"history"`
}

func parseKaminoHistoryResponse(expectedReserve string, body []byte) ([]archiveAPYSample, error) {
	var parsed kaminoHistoryResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode Kamino history JSON: %w", err)
	}
	if parsed.Reserve != expectedReserve {
		return nil, fmt.Errorf("Kamino history reserve mismatch: got %q want %q", parsed.Reserve, expectedReserve)
	}
	samples := make([]archiveAPYSample, 0, len(parsed.History))
	for _, entry := range parsed.History {
		ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(entry.Timestamp))
		if err != nil {
			continue
		}
		apy, ok := parseJSONNumber(entry.Metrics.SupplyInterestAPY)
		if !ok || math.IsNaN(apy) || math.IsInf(apy, 0) || apy < 0 || apy >= apyMaxSupply {
			continue
		}
		samples = append(samples, archiveAPYSample{
			observedAt: ts.UTC(),
			supplyAPY:  apy,
		})
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i].observedAt.Before(samples[j].observedAt) })
	return samples, nil
}

func parseJSONNumber(raw json.RawMessage) (float64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, false
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		return v, err == nil
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	return v, err == nil
}

func missingArchiveDays(startUTC, endUTC time.Time, covered map[int64]struct{}) []time.Time {
	start := startUTC.UTC().Truncate(24 * time.Hour)
	end := endUTC.UTC().Truncate(24 * time.Hour)
	if !start.Before(end) {
		return nil
	}
	var missing []time.Time
	for day := start; day.Before(end); day = day.Add(24 * time.Hour) {
		if _, ok := covered[day.Unix()]; ok {
			continue
		}
		missing = append(missing, day)
	}
	return missing
}

func buildBackfillWindows(missingDays []time.Time, maxDays int) []archiveDayWindow {
	if len(missingDays) == 0 || maxDays < 1 {
		return nil
	}
	var windows []archiveDayWindow
	winStart := missingDays[0]
	winEnd := winStart.Add(24 * time.Hour)
	winDays := 1
	for _, day := range missingDays[1:] {
		if day.Equal(winEnd) && winDays < maxDays {
			winEnd = day.Add(24 * time.Hour)
			winDays++
			continue
		}
		windows = append(windows, archiveDayWindow{start: winStart, end: winEnd})
		winStart = day
		winEnd = day.Add(24 * time.Hour)
		winDays = 1
	}
	windows = append(windows, archiveDayWindow{start: winStart, end: winEnd})
	return windows
}

// reduceToHalfDaySamples keeps the latest valid point per 12-hour UTC slot
// (00:00-12:00 and 12:00-24:00), and also keeps a slot's earliest point when it
// follows an outage longer than 12 hours so upstream gaps do not bloat across
// half-day boundaries.
func reduceToHalfDaySamples(points []archiveAPYSample) []archiveAPYSample {
	if len(points) == 0 {
		return nil
	}
	type halfSlot struct {
		day  int64
		half int
	}
	type slotBounds struct {
		key      halfSlot
		earliest archiveAPYSample
		latest   archiveAPYSample
	}
	bySlot := make(map[halfSlot]*slotBounds)
	for _, point := range points {
		utc := point.observedAt.UTC()
		sample := archiveAPYSample{observedAt: utc, supplyAPY: point.supplyAPY}
		day := utc.Truncate(24 * time.Hour).Unix()
		half := 0
		if utc.Hour() >= 12 {
			half = 1
		}
		key := halfSlot{day: day, half: half}
		bounds, ok := bySlot[key]
		if !ok {
			bySlot[key] = &slotBounds{key: key, earliest: sample, latest: sample}
			continue
		}
		if utc.Before(bounds.earliest.observedAt) {
			bounds.earliest = sample
		}
		if utc.After(bounds.latest.observedAt) {
			bounds.latest = sample
		}
	}
	slots := make([]slotBounds, 0, len(bySlot))
	for _, bounds := range bySlot {
		slots = append(slots, *bounds)
	}
	sort.Slice(slots, func(i, j int) bool {
		if slots[i].key.day != slots[j].key.day {
			return slots[i].key.day < slots[j].key.day
		}
		return slots[i].key.half < slots[j].key.half
	})
	out := make([]archiveAPYSample, 0, len(slots))
	var prevLatest time.Time
	for i, slot := range slots {
		if i > 0 &&
			slot.earliest.observedAt.Sub(prevLatest) > apyArchiveSlotDuration &&
			!slot.earliest.observedAt.Equal(slot.latest.observedAt) {
			out = append(out, slot.earliest)
		}
		out = append(out, slot.latest)
		prevLatest = slot.latest.observedAt
	}
	return out
}
