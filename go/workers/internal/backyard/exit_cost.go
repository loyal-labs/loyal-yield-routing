package backyard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sync"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
)

type exitCostSource string

const (
	exitCostQuote    exitCostSource = "quote"
	exitCostRealized exitCostSource = "realized"
)

type microBPS uint64

const microBPSWhole microBPS = 10_000_000_000

const exitQuoteInterval = 30 * time.Second
const exitQuoteRetryInterval = 5 * time.Second

const selectorDestinationExitUnpriced = "selector_destination_exit_unpriced"

const exitUnpriced = "exit_unpriced"

const unpricedExitDustFloorRaw = uint64(bridgeUSDCDollarRaw)

type ExitCost struct {
	scope               *exitQuoteScope
	Lane                string
	ProceedsMint        string `json:",omitempty"`
	BPS                 microBPS
	QuotedCollateralRaw uint64
	MarkSF              kamino.ScaledFraction
	Source              exitCostSource
	Slot                int64
	At                  time.Time
}

func newExitCost(c ExitCost) (ExitCost, error) {
	if !earnHeldLane(c.Lane) || c.BPS >= microBPSWhole || c.QuotedCollateralRaw == 0 ||
		littleInt(c.MarkSF[:]).Sign() <= 0 || c.Slot <= 0 || c.At.IsZero() ||
		(c.Source != exitCostQuote && c.Source != exitCostRealized) {
		return ExitCost{}, fmt.Errorf("invalid_exit_cost")
	}
	return c, nil
}

func exitCostOf(lane string, source exitCostSource, soldRaw, markValueRaw, returnedRaw uint64, mark kamino.ScaledFraction, slot int64, at time.Time) (ExitCost, error) {
	if markValueRaw == 0 {
		return ExitCost{}, fmt.Errorf("exit_cost_mark_unavailable")
	}
	// One millionth of a basis point distinguishes a free exit from unpriced.
	bps := big.NewInt(0)
	if returnedRaw < markValueRaw {
		bps.Mul(new(big.Int).SetUint64(markValueRaw-returnedRaw), new(big.Int).SetUint64(uint64(microBPSWhole)))
		bps.Add(bps, new(big.Int).SetUint64(markValueRaw-1)).Quo(bps, new(big.Int).SetUint64(markValueRaw))
	}
	if !bps.IsUint64() {
		return ExitCost{}, fmt.Errorf("invalid_exit_cost")
	}
	return newExitCost(ExitCost{Lane: lane, BPS: microBPS(bps.Uint64()), QuotedCollateralRaw: soldRaw, MarkSF: mark, Source: source, Slot: slot, At: at})
}

func (c ExitCost) fresh(heldRaw uint64, mark kamino.ScaledFraction) bool {
	return c.Source == exitCostQuote && c.QuotedCollateralRaw == heldRaw && c.MarkSF == mark
}

func (c ExitCost) liabilityRaw(valueRaw uint64) (uint64, error) {
	cost := new(big.Int).Mul(new(big.Int).SetUint64(valueRaw), new(big.Int).SetUint64(uint64(c.BPS)))
	cost.Quo(cost, new(big.Int).SetUint64(uint64(microBPSWhole)))
	if !cost.IsUint64() || cost.Uint64() > valueRaw {
		return 0, fmt.Errorf("exit cost exceeds the collateral value")
	}
	return cost.Uint64(), nil
}

func (c ExitCost) evidence() string {
	return fmt.Sprintf("exit:%s:%s:%d:%d:%x:%d", c.Lane, c.Source, c.BPS, c.QuotedCollateralRaw, c.MarkSF, c.Slot)
}

type laneExitCosts struct {
	Quote, Realized *ExitCost
}

type exitCosts map[string]laneExitCosts

const (
	exitQuoteOutlierRatio = 3
	// Require at least +25 bps above the historical sale before flagging an
	// outlier so ordinary DEX spread drift above a low-bps sale does not raise
	// ERROR diagnostics or consume background comparison quotes.
	exitQuoteOutlierMinDeltaBPS microBPS = 25_000_000
)

const (
	// Re-query Jupiter peers on >= 10 bps jumps so split-brain routing nodes
	// missing a venue cannot ping-pong on-chain NAV and 7-day realized APY.
	exitQuotePeerConfirmBPS microBPS = 10_000_000
	// Require sustained persistence across retries only for large >= 50 bps
	// valuation spikes caused by transient multi-slot venue blinks.
	exitQuoteSpikeConfirmBPS        microBPS = 50_000_000
	exitQuoteSpikeConfirmMaxAge              = 5 * time.Minute
	exitQuoteSpikeConfirmExtraCalls          = 3
	exitQuoteSpikePersistDuration            = 75 * time.Second
	exitQuoteSpikeMaxGap                     = 30 * time.Second
)

type exitQuoteSpike struct {
	heldRaw     uint64
	hasBaseline bool
	baselineBPS microBPS
	since       time.Time
	lastSeen    time.Time
}

func needsExitQuotePeerConfirm(c ExitCost, hasBaseline bool, baselineBPS microBPS, realized *ExitCost) bool {
	if hasBaseline {
		return c.BPS > baselineBPS && c.BPS-baselineBPS >= exitQuotePeerConfirmBPS
	}
	return c.BPS >= exitQuoteSpikeConfirmBPS && c.outlier(realized)
}

func isExitQuoteSpike(c ExitCost, hasBaseline bool, baselineBPS microBPS, realized *ExitCost) bool {
	if hasBaseline {
		return c.BPS > baselineBPS && c.BPS-baselineBPS >= exitQuoteSpikeConfirmBPS
	}
	return c.BPS >= exitQuoteSpikeConfirmBPS && c.outlier(realized)
}

func (e exitCosts) at(lane string, heldRaw uint64, mark kamino.ScaledFraction) (ExitCost, bool) {
	costs := e[lane]
	if costs.Quote != nil && costs.Quote.fresh(heldRaw, mark) && costs.Quote.scope != nil {
		return *costs.Quote, true
	}
	return ExitCost{}, false
}

func unpricedExitHold(lane string) error {
	return &PreSendHold{Reason: holdStale, Details: map[string]string{"cause": exitUnpriced, "lane": lane},
		cause: fmt.Errorf("lane %s has no exit quote and no realized exit cost", lane)}
}

func unpricedExitLane(err error) (string, bool) {
	var hold *PreSendHold
	if !errors.As(err, &hold) || holdCause(hold) != exitUnpriced || hold.Details["lane"] == "" {
		return "", false
	}
	return hold.Details["lane"], true
}

func (c ExitCost) outlier(realized *ExitCost) bool {
	return realized != nil && realized.BPS > 1 && c.BPS > exitQuoteOutlierRatio*realized.BPS && c.BPS-realized.BPS >= exitQuoteOutlierMinDeltaBPS
}

func (e exitCosts) quoteDue(b heldExitBasis, lastAttempt, now time.Time) bool {
	costs := e[b.st.route.Lane]
	// Refresh halfway through validity so preparation does not consume the last valid slots.
	if costs.Quote != nil && costs.Quote.fresh(b.heldRaw, b.mark) && costs.Quote.scope != nil && costs.Quote.scope.usdc == b.usdc && costs.Quote.validAt(now.Add(exitQuoteInterval/2), b.st.position.Slot+min(observationLagSlots(), adaptorMaxReportAgeSlots)/2) {
		return false
	}
	return lastAttempt.IsZero() || lastAttempt.After(now) || now.Sub(lastAttempt) >= exitQuoteRetryInterval
}

func (e exitCosts) withQuote(c ExitCost) exitCosts {
	out := make(exitCosts, len(e)+1)
	for lane, costs := range e {
		out[lane] = costs
	}
	costs := out[c.Lane]
	costs.Quote = &c
	out[c.Lane] = costs
	return out
}

type exitQuoter struct {
	mu            sync.Mutex
	cached        exitCosts
	price         func(context.Context, heldExitBasis, int64, time.Time) (ExitCost, error)
	record        func(context.Context, ExitCost) (bool, error)
	referenceSale func(context.Context, ExitCost) (ExitCost, error)
	now           func() time.Time
	events        *events
	attempted     map[string]time.Time
	inflight      map[string]*exitQuoteFlight
	spikes        map[string]exitQuoteSpike
}

type exitQuoteFlight struct {
	done chan struct{}
	cost *ExitCost
}

func (q *exitQuoter) quote(ctx context.Context, m RouteManifest, slot int64, accounts []ConfirmedAccount, lanes []string, costs exitCosts) exitCosts {
	ctx = jupiter.Valuation(ctx)
	q.mu.Lock()
	if q.attempted == nil {
		q.attempted = map[string]time.Time{}
	}
	if q.inflight == nil {
		q.inflight = map[string]*exitQuoteFlight{}
	}
	if q.spikes == nil {
		q.spikes = map[string]exitQuoteSpike{}
	}
	pruneAt := q.now()
	for key, at := range q.attempted {
		if at.IsZero() || at.After(pruneAt) || pruneAt.Sub(at) >= exitQuoteRetryInterval {
			delete(q.attempted, key)
		}
	}
	for lane, spike := range q.spikes {
		if spike.lastSeen.IsZero() || spike.lastSeen.After(pruneAt) || pruneAt.Sub(spike.lastSeen) > exitQuoteSpikeMaxGap {
			delete(q.spikes, lane)
		}
	}
	for _, c := range q.cached.candidates(m, slot, q.now()) {
		if c.Quote != nil {
			costs = costs.withQuote(*c.Quote)
		}
	}
	q.mu.Unlock()
	routes := []RuntimeRoute{}
	for _, lane := range lanes {
		if r, err := m.route(lane); err == nil {
			routes = append(routes, r)
		}
	}
	owners := collateralValuationOwners(m.vault, accounts, routes)
	var comparisons []exitQuoteComparison
heldQuotes:
	for _, lane := range lanes {
		route, err := m.route(lane)
		if err != nil {
			continue
		}
		basis, held, err := readHeldExitBasis(m, accounts, route, slot)
		now := q.now()
		if err == nil && held && owners[route.CollateralCustody] != route.Lane {
			basis.heldRaw -= basis.st.collateralBalance
			prices, priceErr := batchLanePrices(accounts, route)
			if priceErr == nil {
				value, e := prices.collateralMicros(basis.heldRaw)
				err = e
				basis.markValue = uint64(value)
			} else {
				err = priceErr
			}
			held = basis.heldRaw > 0
		}
		if err != nil {
			q.events.exitQuoteFailed(lane, err)
			continue
		}
		if candidate := costs[lane].Quote; candidate != nil && candidate.pendingFor(m, slot, now, basis) {
			continue
		}
		if !held || !costs.applicable(m, slot, now).quoteDue(basis, time.Time{}, now) {
			continue
		}
		key := fmt.Sprintf("%s|%s|%s|%d|%x|%x", m.vault.squads, m.SHA256, lane, basis.heldRaw, basis.mark, basis.usdc)
		q.mu.Lock()
		// A concurrent quote may have finished since the initial cache read.
		if cached := q.cached.candidates(m, slot, now)[lane].Quote; cached != nil && cached.fresh(basis.heldRaw, basis.mark) && cached.scope.usdc == basis.usdc {
			costs = costs.withQuote(*cached)
			if !costs.applicable(m, slot, now).quoteDue(basis, time.Time{}, now) {
				q.mu.Unlock()
				continue
			}
		}
		if flight := q.inflight[key]; flight != nil {
			q.mu.Unlock()
			select {
			case <-ctx.Done():
				break heldQuotes
			case <-flight.done:
				if flight.cost != nil {
					costs = costs.withQuote(*flight.cost)
				}
			}
			continue
		}
		if last := q.attempted[key]; !last.IsZero() && !now.Before(last) && now.Sub(last) < exitQuoteRetryInterval {
			q.mu.Unlock()
			continue
		}
		q.attempted[key] = now
		flight := &exitQuoteFlight{done: make(chan struct{})}
		q.inflight[key] = flight
		activeSpike, hasActiveSpike := q.spikes[lane]
		if hasActiveSpike && (activeSpike.heldRaw != basis.heldRaw || activeSpike.lastSeen.IsZero() || activeSpike.lastSeen.After(now) || now.Sub(activeSpike.lastSeen) > exitQuoteSpikeMaxGap) {
			delete(q.spikes, lane)
			hasActiveSpike = false
		}
		var hasBaseline bool
		var baselineBPS microBPS
		if hasActiveSpike {
			hasBaseline, baselineBPS = activeSpike.hasBaseline, activeSpike.baselineBPS
		} else {
			var prev *ExitCost
			for _, candidate := range []*ExitCost{q.cached[lane].Quote, costs[lane].Quote} {
				if candidate == nil || candidate.Source != exitCostQuote || candidate.QuotedCollateralRaw != basis.heldRaw ||
					candidate.At.IsZero() || candidate.At.After(now) || now.Sub(candidate.At) > exitQuoteSpikeConfirmMaxAge {
					continue
				}
				if prev == nil || candidate.At.After(prev.At) {
					copied := *candidate
					prev = &copied
				}
			}
			if prev != nil {
				hasBaseline, baselineBPS = true, prev.BPS
			}
		}
		q.mu.Unlock()
		cost, err := q.price(ctx, basis, slot, now)
		var spikePending, spikeConfirmed bool
		var spikeElapsed time.Duration
		if err == nil {
			realized := costs[lane].Realized
			needsPeerConfirm := func(c ExitCost) bool {
				return needsExitQuotePeerConfirm(c, hasBaseline, baselineBPS, realized)
			}
			spiked := func(c ExitCost) bool {
				return isExitQuoteSpike(c, hasBaseline, baselineBPS, realized)
			}
			if needsPeerConfirm(cost) {
				checkNow := q.now()
				persisted := hasActiveSpike && !checkNow.Before(activeSpike.since) && checkNow.Sub(activeSpike.since) >= exitQuoteSpikePersistDuration
				// Confirm immediately on any >= 10 bps jump, except during
				// intermediate probes of an already-pending >= 50 bps spike
				// (which re-probe every 5s and re-confirm peers right before
				// committing at 75s).
				if !hasActiveSpike || persisted || !spiked(cost) {
					for range exitQuoteSpikeConfirmExtraCalls {
						if ctx.Err() != nil {
							break
						}
						candidate, retryErr := q.price(ctx, basis, slot, q.now())
						if retryErr != nil {
							continue
						}
						if candidate.BPS < cost.BPS {
							cost = candidate
							if !needsPeerConfirm(cost) {
								break
							}
						}
					}
				}
				if spiked(cost) {
					if persisted {
						spikeConfirmed = true
						spikeElapsed = checkNow.Sub(activeSpike.since)
					} else {
						spikePending = true
						if hasActiveSpike && !checkNow.Before(activeSpike.since) {
							spikeElapsed = checkNow.Sub(activeSpike.since)
						}
					}
				}
			}
			if !spikePending {
				cost.scope = &exitQuoteScope{vault: m.vault.squads, manifest: m.SHA256, usdc: basis.usdc, path: basis.st.route.Kamino.CollateralMint + ":" + fleet.USDCMint}
				if q.record != nil {
					_, _ = q.record(ctx, cost)
				}
			}
		}
		q.mu.Lock()
		if err == nil && !spikePending {
			delete(q.spikes, lane)
			cachedCost, scope := cost, *cost.scope
			cachedCost.scope = &scope
			q.cached = q.cached.withQuote(cachedCost)
			flight.cost = &cost
		} else if err == nil && spikePending {
			seenAt := q.now()
			since := seenAt
			if existing, ok := q.spikes[lane]; ok && existing.heldRaw == basis.heldRaw && !seenAt.Before(existing.lastSeen) && seenAt.Sub(existing.lastSeen) <= exitQuoteSpikeMaxGap {
				since = existing.since
			}
			q.spikes[lane] = exitQuoteSpike{
				heldRaw:     basis.heldRaw,
				hasBaseline: hasBaseline,
				baselineBPS: baselineBPS,
				since:       since,
				lastSeen:    seenAt,
			}
		} else {
			var deferred *jupiter.DeferredError
			if errors.As(err, &deferred) && deferred.Reason == "budget" {
				if q.attempted[key].Equal(now) {
					delete(q.attempted, key)
				}
			}
		}
		delete(q.inflight, key)
		close(flight.done)
		q.mu.Unlock()
		if err != nil {
			q.events.exitQuoteFailed(lane, err)
			continue
		}
		if spikePending {
			q.events.exitQuoteSpikePending(lane, cost, hasBaseline, baselineBPS, spikeElapsed)
			continue
		}
		if spikeConfirmed {
			q.events.exitQuoteSpikeConfirmed(lane, cost, hasBaseline, baselineBPS, spikeElapsed)
		}
		if realized := costs[lane].Realized; q.events != nil && realized != nil {
			comparisons = append(comparisons, exitQuoteComparison{basis, cost, *realized})
		}
		costs = costs.withQuote(cost)
	}
	// A historical-lot check shares one short background budget after every held valuation.
	if len(comparisons) > 0 {
		checkCtx, cancel := context.WithTimeout(jupiter.Background(ctx), 1500*time.Millisecond)
		defer cancel()
		for _, check := range comparisons {
			q.compareExitQuote(checkCtx, m, slot, check)
		}
	}
	return costs
}

func (e *events) exitQuoteFailed(lane string, err error) {
	if e == nil {
		return
	}
	e.log.Warn("backyard_exit_quote_unavailable", "lane", lane, "code", exitQuoteFailureCode(err))
}

func (e *events) exitQuoteSpikePending(lane string, cost ExitCost, hasBaseline bool, baselineBPS microBPS, elapsed time.Duration) {
	if e == nil {
		return
	}
	e.log.Warn("backyard_exit_quote_spike_pending", "lane", lane, "quote_micro_bps", uint64(cost.BPS),
		"has_baseline", hasBaseline, "baseline_micro_bps", uint64(baselineBPS),
		"quoted_raw", cost.QuotedCollateralRaw, "slot", cost.Slot,
		"elapsed_seconds", int64(elapsed/time.Second), "persist_seconds", int64(exitQuoteSpikePersistDuration/time.Second))
}

func (e *events) exitQuoteSpikeConfirmed(lane string, cost ExitCost, hasBaseline bool, baselineBPS microBPS, elapsed time.Duration) {
	if e == nil {
		return
	}
	e.log.Warn("backyard_exit_quote_spike_confirmed", "lane", lane, "quote_micro_bps", uint64(cost.BPS),
		"has_baseline", hasBaseline, "baseline_micro_bps", uint64(baselineBPS),
		"quoted_raw", cost.QuotedCollateralRaw, "slot", cost.Slot,
		"elapsed_seconds", int64(elapsed/time.Second), "persist_seconds", int64(exitQuoteSpikePersistDuration/time.Second))
}

func exitQuoteFailureCode(err error) string {
	var rejected jupiterQuoteRejected
	var status *jupiter.StatusError
	var deferred *jupiter.DeferredError
	switch {
	case errors.As(err, &deferred):
		return "jupiter_deferred_" + deferred.Reason
	case errors.As(err, &rejected):
		return "jupiter_quote_" + string(rejected)
	case errors.As(err, &status):
		return fmt.Sprintf("jupiter_quote_http_%d", status.Code)
	}
	if reason, ok := kaminoHealthReason(err); ok {
		return reason
	}
	return errorCode(err)
}

type exitQuoteComparison struct {
	basis          heldExitBasis
	full, realized ExitCost
}

// Reprice the realized quantity against the held quote's oracle marks and route.
func (q *exitQuoter) historicalLotQuote(ctx context.Context, m RouteManifest, slot int64, basis heldExitBasis, raw uint64) (ExitCost, error) {
	if err := ctx.Err(); err != nil {
		return ExitCost{}, err
	}
	value, err := centralValue(raw, basis.st.collateral.mintDecimals, basis.mark, basis.usdc)
	if err != nil || value <= 0 {
		return ExitCost{}, staleHoldFrom(err, "exit_comparison_invalid_mark")
	}
	basis.heldRaw, basis.markValue = raw, uint64(value)
	matched, err := q.price(ctx, basis, slot, q.now())
	if err != nil {
		return ExitCost{}, err
	}
	if !matched.scopedTo(m, basis.st.route.Lane) || !matched.fresh(raw, basis.mark) || matched.scope.usdc != basis.usdc ||
		!matched.validAt(q.now(), max(slot, matched.Slot)) || matched.Slot-slot > min(observationLagSlots(), adaptorMaxReportAgeSlots) || matched.BPS >= microBPSWhole {
		return ExitCost{}, staleHold("exit_comparison_invalid_quote")
	}
	return matched, nil
}

func (q *exitQuoter) compareExitQuote(ctx context.Context, m RouteManifest, slot int64, check exitQuoteComparison) {
	basis, full, realized := check.basis, check.full, check.realized
	var err error
	if q.referenceSale != nil {
		realized, err = q.referenceSale(ctx, check.realized)
	}
	if err == nil && (realized.Source != exitCostRealized || realized.Lane != full.Lane || realized.Slot <= 0 || realized.Slot > min(full.Slot, check.realized.Slot) || realized.QuotedCollateralRaw == 0 || realized.BPS >= microBPSWhole) {
		err = staleHold("exit_comparison_invalid_reference")
	}
	if err != nil {
		// A failed lookup cannot erase an anomaly against the available sale.
		realized = check.realized
	}
	if !full.outlier(&realized) {
		return
	}
	fields := []any{"lane", full.Lane, "quote_micro_bps", uint64(full.BPS), "quote_raw", full.QuotedCollateralRaw, "slot", full.Slot, "quote_proceeds_mint", fleet.USDCMint,
		"realized_micro_bps", uint64(realized.BPS), "realized_raw", realized.QuotedCollateralRaw, "realized_slot", realized.Slot, "realized_proceeds_mint", realized.ProceedsMint}
	matched := full
	if err == nil {
		switch {
		case realized.ProceedsMint == "":
			err = staleHold("exit_comparison_unknown_proceeds_mint")
		case realized.ProceedsMint != fleet.USDCMint:
			if realized.ProceedsMint == basis.st.route.Kamino.DebtMint {
				q.events.log.Warn("backyard_exit_quote_different_pair", fields...)
				return
			}
			err = staleHold("exit_comparison_invalid_proceeds_mint")
		case full.QuotedCollateralRaw != realized.QuotedCollateralRaw:
			matched, err = q.historicalLotQuote(ctx, m, slot, basis, realized.QuotedCollateralRaw)
		}
	}
	if err != nil {
		q.events.log.Error("backyard_exit_quote_comparison_unavailable", append(fields, "code", exitQuoteFailureCode(err))...)
		q.events.selectorSampleFailed("exit_quote_comparison_unavailable")
		return
	}
	fields = append(fields, "matched_micro_bps", uint64(matched.BPS), "matched_raw", matched.QuotedCollateralRaw, "matched_slot", matched.Slot)
	if matched.outlier(&realized) {
		q.events.log.Error("backyard_exit_quote_outlier", fields...)
		q.events.selectorSampleFailed("exit_quote_outlier")
		return
	}
	q.events.log.Info("backyard_exit_quote_size_difference", fields...)
}

type heldExitBasis struct {
	st                 stepState
	heldRaw, markValue uint64
	mark               kamino.ScaledFraction
	usdc               kamino.ScaledFraction
}

func readHeldExitBasis(m RouteManifest, accounts []ConfirmedAccount, route RuntimeRoute, slot int64) (heldExitBasis, bool, error) {
	st, err := readExitStepState(m.vault, accounts, route, slot)
	if err != nil || st.position.CollateralDepositedRaw == 0 && st.collateralBalance == 0 {
		return heldExitBasis{}, false, err
	}
	if st.cash, err = vaultCustodyRaw(m.vault, accounts, m.vault.cash, fleet.USDCMint, bridgeTokenProgram); err != nil {
		return heldExitBasis{}, false, err
	}
	liquidity, err := st.collateral.redeemLiquidityRaw(st.position.CollateralDepositedRaw)
	if err != nil || liquidity > math.MaxUint64-st.collateralBalance {
		return heldExitBasis{}, false, staleHoldFrom(err, "exit_quote_unavailable")
	}
	prices, err := batchLanePrices(accounts, route)
	if err != nil {
		return heldExitBasis{}, false, err
	}
	held := liquidity + st.collateralBalance
	value, err := prices.collateralMicros(held)
	if err != nil {
		return heldExitBasis{}, false, err
	}
	return heldExitBasis{st: st, heldRaw: held, markValue: uint64(value), mark: prices.collateral, usdc: prices.usdc}, true, nil
}

func readExitStepState(v *Vault, accounts []ConfirmedAccount, route RuntimeRoute, slot int64) (stepState, error) {
	if account := accountAt(accounts, route.Kamino.Obligation); account.Address == route.Kamino.Obligation && account.Lamports == 0 && len(account.Data) == 0 {
		return readStepStateWith(v, accounts, route, slot, kamino.Obligation{})
	}
	return readStepState(v, accounts, route, slot)
}

type exitCostRow struct {
	Lane                string    `json:"lane"`
	Source              string    `json:"source"`
	BPS                 uint64    `json:"bps"`
	QuotedCollateralRaw string    `json:"quotedCollateralRaw"`
	MarkSF              string    `json:"markSf"`
	Slot                int64     `json:"slot"`
	At                  time.Time `json:"at"`
}

const exitCostsSQL = `COALESCE((SELECT jsonb_agg(jsonb_build_object('lane', lane, 'source', source, 'bps', bps_micro, 'quotedCollateralRaw', quoted_collateral_raw::text, 'markSf', mark_sf::text, 'slot', slot, 'at', recorded_at)) FROM loyal_yield.backyard_lane_exit_costs), '[]'::jsonb)`

func decodeExitCosts(data []byte) (exitCosts, error) {
	var rows []exitCostRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, staleHold("invalid_lane_exit_costs")
	}
	out := exitCosts{}
	for _, row := range rows {
		if !earnHeldLane(row.Lane) {
			return nil, staleHold("unknown_exit_cost_lane:" + row.Lane)
		}
		quoted, okQuoted := new(big.Int).SetString(row.QuotedCollateralRaw, 10)
		mark, okMark := new(big.Int).SetString(row.MarkSF, 10)
		if !okQuoted || !okMark || !quoted.IsUint64() || mark.Sign() <= 0 || mark.BitLen() > 128 {
			return nil, staleHold("invalid_lane_exit_costs")
		}
		var sf kamino.ScaledFraction
		putScaledInt(sf[:], mark)
		cost, err := newExitCost(ExitCost{Lane: row.Lane, BPS: microBPS(row.BPS), QuotedCollateralRaw: quoted.Uint64(), MarkSF: sf, Source: exitCostSource(row.Source), Slot: row.Slot, At: row.At})
		if err != nil {
			return nil, staleHold("invalid_lane_exit_costs")
		}
		costs := out[row.Lane]
		if cost.Source == exitCostQuote {
			costs.Quote = &cost
		} else {
			costs.Realized = &cost
		}
		out[row.Lane] = costs
	}
	return out, nil
}

func putScaledInt(dst []byte, value *big.Int) {
	bytes := value.Bytes()
	for i := range bytes {
		dst[i] = bytes[len(bytes)-1-i]
	}
}

func (d *Database) RecordExitCost(ctx context.Context, cost ExitCost) (bool, error) {
	if _, err := newExitCost(cost); err != nil {
		return false, err
	}
	tag, err := d.pool.Exec(ctx, recordExitCostSQL, exitCostArgs(cost)...)
	return tag.RowsAffected() == 1, err
}

const recordExitCostSQL = `INSERT INTO loyal_yield.backyard_lane_exit_costs AS c (lane, source, bps_micro, quoted_collateral_raw, mark_sf, slot, recorded_at)
	VALUES ($1, $2, $3, $4::numeric, $5::numeric, $6, $7)
	ON CONFLICT (lane, source) DO UPDATE SET bps_micro = EXCLUDED.bps_micro, quoted_collateral_raw = EXCLUDED.quoted_collateral_raw,
		mark_sf = EXCLUDED.mark_sf, slot = EXCLUDED.slot, recorded_at = EXCLUDED.recorded_at
	WHERE EXCLUDED.slot >= c.slot AND NOT (c.mark_sf = EXCLUDED.mark_sf AND c.quoted_collateral_raw > EXCLUDED.quoted_collateral_raw)`

func exitCostArgs(cost ExitCost) []any {
	return []any{cost.Lane, string(cost.Source), int64(cost.BPS), fmt.Sprint(cost.QuotedCollateralRaw), littleInt(cost.MarkSF[:]).String(), cost.Slot, cost.At}
}

type ExpectedSale struct {
	Lane          string                `json:"lane"`
	SoldRaw       uint64                `json:"soldRaw"`
	MarkValueRaw  uint64                `json:"markValueRaw"`
	MarkSF        kamino.ScaledFraction `json:"markSf"`
	OutputAccount string                `json:"outputAccount"`
	Proceeds      *saleProceedsMark     `json:"proceeds,omitempty"`
	MaxRepayRaw   uint64                `json:"maxRepayRaw,omitempty"`
}

type saleProceedsMark struct {
	PriceSF  kamino.ScaledFraction `json:"priceSf"`
	USDCSF   kamino.ScaledFraction `json:"usdcSf"`
	Decimals uint8                 `json:"decimals"`
}

type realizedSale struct {
	ExpectedSale
	ReturnedRaw uint64 `json:"returnedRaw"`
	Slot        int64  `json:"slot"`
}

func collateralSale(accounts []ConfirmedAccount, route RuntimeRoute, action Action, soldRaw uint64, effects ExpectedEffects) *ExpectedSale {
	if (action != SwapCollateralToStableStep && action != SwapCollateralToDebtStep) || len(effects.Accounts) != 2 || soldRaw == 0 {
		return nil
	}
	output := effects.Accounts[1].Mint
	if output != fleet.USDCMint && (action != SwapCollateralToDebtStep || output != route.Kamino.DebtMint) {
		return nil
	}
	prices, err := batchLanePrices(accounts, route)
	if err != nil {
		return nil
	}
	value, err := prices.collateralMicros(soldRaw)
	if err != nil || value <= 0 {
		return nil
	}
	sale := &ExpectedSale{Lane: route.Lane, SoldRaw: soldRaw, MarkValueRaw: uint64(value), MarkSF: prices.collateral, OutputAccount: effects.Accounts[1].Address}
	if output != fleet.USDCMint {
		sale.Proceeds = &saleProceedsMark{PriceSF: prices.debt, USDCSF: prices.usdc, Decimals: prices.debtDecimals}
	}
	return sale
}

func withStepSale(accounts []ConfirmedAccount, route RuntimeRoute, evidence StepExecutionEvidence) StepExecutionEvidence {
	switch r := evidence.Request; {
	case r.Swap != nil:
		evidence.ExpectedEffects.Sale = collateralSale(accounts, route, r.Swap.Action, r.Swap.AmountRaw, evidence.ExpectedEffects)
	case r.Hastra != nil:
		evidence.ExpectedEffects.Sale = collateralSale(accounts, route, r.Hastra.Action, r.Hastra.AmountRaw, evidence.ExpectedEffects)
	}
	if sale := evidence.ExpectedEffects.Sale; sale != nil && evidence.Request.Close != nil {
		sale.MaxRepayRaw = evidence.Request.Close.AmountRaw
	}
	return evidence
}

func (s ExpectedSale) returnedRaw(v *Vault, expected ExpectedEffects, pre, post map[string]TransactionTokenBalance) (uint64, error) {
	route, err := v.route(s.Lane)
	if err != nil || s.SoldRaw == 0 || s.MarkValueRaw == 0 || littleInt(s.MarkSF[:]).Sign() <= 0 || len(expected.Accounts) != 2 ||
		expected.Accounts[0].Address != route.CollateralCustody || expected.Accounts[0].Mint != route.Kamino.CollateralMint || expected.Accounts[1].Address != s.OutputAccount ||
		(s.OutputAccount != route.DebtCustody && s.OutputAccount != v.cash) {
		return 0, fmt.Errorf("invalid sale evidence")
	}
	output := expected.Accounts[1].Mint
	if output != fleet.USDCMint && (output != route.Kamino.DebtMint || s.Proceeds == nil) || output == fleet.USDCMint && s.Proceeds != nil {
		return 0, fmt.Errorf("invalid sale proceeds mark")
	}
	if p := s.Proceeds; p != nil && (p.Decimals > 18 || littleInt(p.PriceSF[:]).Sign() <= 0 || littleInt(p.USDCSF[:]).Sign() <= 0) {
		return 0, fmt.Errorf("invalid sale proceeds price")
	}
	before, beforeOK := pre[s.OutputAccount]
	after, afterOK := post[s.OutputAccount]
	if !beforeOK || !afterOK {
		return 0, fmt.Errorf("missing sale proceeds custody")
	}
	returned := new(big.Int).Sub(new(big.Int).SetUint64(after.Raw), new(big.Int).SetUint64(before.Raw))
	if s.MaxRepayRaw != 0 {
		if expected.Kind != effectsAtomicStep || s.OutputAccount != route.DebtCustody {
			return 0, fmt.Errorf("sale repayment requires an atomic down step")
		}
		// This transaction only credits the debt reserve; its credit is the
		// actual repayment, including KLend's clipping of a final payoff.
		reserveBefore, preOK := pre[route.DebtLiquiditySupply]
		reserveAfter, postOK := post[route.DebtLiquiditySupply]
		if !preOK || !postOK || reserveAfter.Raw < reserveBefore.Raw || reserveAfter.Raw-reserveBefore.Raw > s.MaxRepayRaw {
			return 0, fmt.Errorf("sale repayment receipt outside bounds")
		}
		for _, balance := range []TransactionTokenBalance{reserveBefore, reserveAfter} {
			if balance.OwnerProgram != route.DebtTokenProgram || balance.Mint != route.Kamino.DebtMint || balance.Authority != route.Kamino.MarketAuthority {
				return 0, fmt.Errorf("sale repayment custody mismatch")
			}
		}
		returned.Add(returned, new(big.Int).SetUint64(reserveAfter.Raw-reserveBefore.Raw))
	}
	if returned.Sign() <= 0 || !returned.IsUint64() {
		return 0, fmt.Errorf("invalid realized sale proceeds")
	}
	return returned.Uint64(), nil
}

func (s realizedSale) exitCost(at time.Time) (ExitCost, bool) {
	returned, err := s.proceedsValue(s.ReturnedRaw)
	if err != nil {
		return ExitCost{}, false
	}
	cost, err := exitCostOf(s.Lane, exitCostRealized, s.SoldRaw, s.MarkValueRaw, returned, s.MarkSF, s.Slot, at)
	return cost, err == nil
}

func (s ExpectedSale) proceedsValue(raw uint64) (uint64, error) {
	if p := s.Proceeds; p != nil {
		value, err := centralValue(raw, p.Decimals, p.PriceSF, p.USDCSF)
		if err != nil {
			return 0, err
		}
		return uint64(value), nil
	}
	return raw, nil
}

func newExitQuoter(database *Database, client *jupiter.Client, m RouteManifest, events *events) *exitQuoter {
	q := &exitQuoter{events: events, now: func() time.Time { return time.Now().UTC() }, price: func(ctx context.Context, b heldExitBasis, slot int64, at time.Time) (ExitCost, error) {
		return (lanePricer{client: client, manifest: m}).priceHeldExit(ctx, b, slot, at)
	}}
	if database != nil {
		q.record = database.RecordExitCost
		q.referenceSale = database.exitReferenceReader(m)
	}
	return q
}
