package earnreconcile

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/watch"
	"github.com/solana-foundation/solana-go/v2"
)

const autodepositPairSlotWindow int64 = 4000

// Options configures a reconciliation audit or apply run.
type Options struct {
	Mode             string // "audit" or "apply"
	Wallets          []string
	CutoffUTC        string
	MinExcessRaw     int64
	PostToleranceRaw int64
	Limit            int
	Concurrency      int
	AlwaysScanChain  bool
	PlanCleanup      bool // verify unanchored recorded rows and plan split consolidations
	ApplyUnanchored  bool // in apply mode, also execute verified clean_unanchored_cleanup plans
	ApplySplits      bool // in apply mode, also execute verified clean_split_consolidation plans
	Progress         func(done, total int, res AuditResult)
}

// Reconciler audits (and optionally repairs) pre-observer Earn ledger drift.
type Reconciler struct {
	pool    *pgxpool.Pool
	scanner ChainReader
	stables []watch.Stablecoin
}

// NewReconciler constructs a Reconciler from a DB pool and ChainReader.
func NewReconciler(pool *pgxpool.Pool, scanner ChainReader) *Reconciler {
	return &Reconciler{
		pool:    pool,
		scanner: scanner,
		stables: watch.Stablecoins(),
	}
}

// Run executes an audit (and if Mode == "apply", sequential atomic per-vault
// repairs for clean_repair vaults) over the discovered vault cohort.
func (r *Reconciler) Run(ctx context.Context, opts Options) (Report, error) {
	mode := opts.Mode
	if mode == "" {
		mode = "audit"
	}
	if mode != "audit" && mode != "apply" {
		return Report{}, fmt.Errorf("unsupported mode %q (want audit or apply)", mode)
	}
	cutoff := opts.CutoffUTC
	if cutoff == "" {
		cutoff = PreObserverCutoffUTC
	}
	minExcess := opts.MinExcessRaw
	if minExcess <= 0 {
		minExcess = DefaultMinExcessRaw
	}
	postTol := opts.PostToleranceRaw
	if postTol <= 0 {
		postTol = DefaultPostToleranceRaw
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = 2
	}

	scopes, err := DiscoverVaults(ctx, r.pool, DiscoverOptions{
		Wallets:      opts.Wallets,
		CutoffUTC:    cutoff,
		MinExcessRaw: minExcess,
		Limit:        opts.Limit,
	})
	if err != nil {
		return Report{}, fmt.Errorf("discover vaults: %w", err)
	}

	alwaysScan := opts.AlwaysScanChain || len(opts.Wallets) > 0
	planCleanup := opts.PlanCleanup || opts.ApplyUnanchored || opts.ApplySplits

	results := make([]AuditResult, len(scopes))
	if len(scopes) > 0 {
		type workItem struct {
			idx   int
			scope VaultScope
		}
		jobs := make(chan workItem)
		var wg sync.WaitGroup
		var progMu sync.Mutex
		completed := 0

		workers := min(concurrency, len(scopes))
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for item := range jobs {
					res := r.AuditVaultWithCleanup(ctx, item.scope, minExcess, postTol, alwaysScan, planCleanup)
					results[item.idx] = res
					if opts.Progress != nil {
						progMu.Lock()
						completed++
						c := completed
						progMu.Unlock()
						opts.Progress(c, len(scopes), res)
					}
				}
			}()
		}
	enqueue:
		for i, scope := range scopes {
			select {
			case <-ctx.Done():
				break enqueue
			case jobs <- workItem{idx: i, scope: scope}:
			}
		}
		close(jobs)
		wg.Wait()
	}

	if ctx.Err() != nil {
		return Report{}, ctx.Err()
	}

	// Apply repairs strictly sequentially when requested. Additive clean_repair
	// vaults apply automatically; destructive unanchored cleanups and split
	// consolidations require explicit opt-in flags.
	if mode == "apply" {
		for i := range results {
			switch results[i].Status {
			case StatusCleanRepair:
				if err := ApplyVaultRepair(ctx, r.pool, results[i]); err != nil {
					results[i].ApplyError = err.Error()
				} else {
					results[i].Applied = true
				}
			case StatusCleanUnanchoredCleanup:
				if !opts.ApplyUnanchored {
					continue
				}
				if err := ApplyVaultCleanup(ctx, r.pool, results[i], opts.ApplyUnanchored, opts.ApplySplits); err != nil {
					results[i].ApplyError = err.Error()
				} else {
					results[i].Applied = true
				}
			case StatusCleanSplitConsolidation:
				if !opts.ApplySplits || (results[i].UnanchoredCleanup != nil && !opts.ApplyUnanchored) {
					continue
				}
				if err := ApplyVaultCleanup(ctx, r.pool, results[i], opts.ApplyUnanchored, opts.ApplySplits); err != nil {
					results[i].ApplyError = err.Error()
				} else {
					results[i].Applied = true
				}
			}
		}
	}

	report := Report{
		Mode:             mode,
		GeneratedAt:      time.Now().UTC(),
		CutoffUTC:        cutoff,
		MinExcessRaw:     minExcess,
		PostToleranceRaw: postTol,
		TotalVaults:      len(results),
		ReasonCounts:     make(map[string]int),
		Results:          results,
	}
	for _, res := range results {
		switch res.Status {
		case StatusCleanRepair:
			report.CleanRepair++
		case StatusCleanUnanchoredCleanup:
			report.CleanUnanchoredCleanup++
		case StatusCleanSplitConsolidation:
			report.CleanSplitConsolidation++
		case StatusAlreadyClean:
			report.AlreadyClean++
		case StatusNeedsReview:
			report.NeedsReview++
		}
		if res.Applied {
			report.Applied++
		}
		if res.ApplyError != "" {
			report.ApplyFailed++
		}
		for _, reason := range res.Reasons {
			report.ReasonCounts[reason]++
		}
		refVal := res.StoredPositionCurrentRaw
		if res.LiveOnChainValueRaw != nil {
			refVal = *res.LiveOnChainValueRaw
		}
		if res.StoredActivePrincipalRaw > refVal {
			report.TotalExcessBefore += res.StoredActivePrincipalRaw - refVal
		}
		afterPrincipal := res.StoredActivePrincipalRaw
		if res.Status == StatusCleanRepair || res.Status == StatusCleanUnanchoredCleanup || res.Status == StatusCleanSplitConsolidation {
			afterPrincipal = res.PostReplayPrincipalRaw
		}
		if afterPrincipal > refVal {
			report.TotalExcessAfter += afterPrincipal - refVal
		}
	}
	return report, nil
}

// AuditVault performs a read-only audit of one Earn vault against DB ledger
// state and finalized on-chain history.
func (r *Reconciler) AuditVault(ctx context.Context, scope VaultScope, minExcessRaw, postToleranceRaw int64, alwaysScan bool) AuditResult {
	return r.AuditVaultWithCleanup(ctx, scope, minExcessRaw, postToleranceRaw, alwaysScan, false)
}

// AuditVaultWithCleanup performs a read-only audit of one Earn vault and, when
// planCleanup is true, verifies unanchored DB rows on-chain and plans split
// consolidations.
func (r *Reconciler) AuditVaultWithCleanup(ctx context.Context, scope VaultScope, minExcessRaw, postToleranceRaw int64, alwaysScan, planCleanup bool) AuditResult {
	res := AuditResult{Scope: scope}

	ledger, err := LoadVaultLedger(ctx, r.pool, scope)
	if err != nil {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "load_ledger_error:"+err.Error())
		return res
	}
	return r.AuditLoadedVaultWithCleanup(ctx, ledger, minExcessRaw, postToleranceRaw, alwaysScan, planCleanup)
}

// AuditLoadedVault evaluates an already-loaded VaultLedger against ChainReader.
// Exposed for deterministic unit and DB integration tests.
func (r *Reconciler) AuditLoadedVault(ctx context.Context, ledger VaultLedger, minExcessRaw, postToleranceRaw int64, alwaysScan bool) AuditResult {
	return r.AuditLoadedVaultWithCleanup(ctx, ledger, minExcessRaw, postToleranceRaw, alwaysScan, false)
}

// AuditLoadedVaultWithCleanup evaluates an already-loaded VaultLedger and
// optionally verifies unanchored rows and plans multi-active-position splits.
func (r *Reconciler) AuditLoadedVaultWithCleanup(ctx context.Context, ledger VaultLedger, minExcessRaw, postToleranceRaw int64, alwaysScan, planCleanup bool) AuditResult {
	res := AuditResult{
		Scope:               ledger.Scope,
		RecordedDeposits:    len(ledger.Deposits),
		RecordedWithdrawals: len(ledger.Withdrawals),
	}

	if len(ledger.Positions) == 0 {
		res.Status = StatusAlreadyClean
		res.Reasons = append(res.Reasons, "no_positions")
		return res
	}

	lastHoldingSlotByPos := make(map[int64]int64, len(ledger.Positions))
	for _, h := range ledger.HoldingEvents {
		if h.ObservedSlot > lastHoldingSlotByPos[h.PositionID] {
			lastHoldingSlotByPos[h.PositionID] = h.ObservedSlot
		}
	}

	var storedActivePrincipal int64
	var storedActiveCurrent int64
	var fallbackReserve string
	var fallbackMarket *string
	for _, p := range ledger.Positions {
		if p.Status == "active" {
			storedActivePrincipal += p.PrincipalAmountRaw
			storedActiveCurrent += p.CurrentAmountRaw
			if fallbackReserve == "" {
				fallbackReserve = p.CurrentReserve
				fallbackMarket = cloneStringPtr(p.CurrentMarket)
			}
		}
	}
	if fallbackReserve == "" {
		fallbackReserve = ledger.Positions[len(ledger.Positions)-1].CurrentReserve
		fallbackMarket = cloneStringPtr(ledger.Positions[len(ledger.Positions)-1].CurrentMarket)
	}
	res.StoredActivePrincipalRaw = storedActivePrincipal
	res.StoredPositionCurrentRaw = storedActiveCurrent

	if ledger.UnscopedEmptySettlements > 0 {
		res.Reasons = append(res.Reasons, "unscoped_empty_settlement_pending_0152")
	}

	preOutcome, preErr := ReplayLedger(ledger, nil)
	if preErr != nil {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "pre_replay_error:"+formatReplayError(preErr))
		return res
	}
	res.HasPositionHistory = preOutcome.HasPositionHistory
	res.PreReplayPrincipalRaw = preOutcome.TotalPrincipalRaw
	res.PostReplayPrincipalRaw = preOutcome.TotalPrincipalRaw

	// Check per-position pre-replay consistency.
	preMatches := preOutcome.TotalPrincipalRaw == storedActivePrincipal
	allClosedZero := true
	if preOutcome.HasPositionHistory {
		for _, p := range ledger.Positions {
			replayed := preOutcome.ByPosition[p.ID]
			if p.Status == "active" && replayed != p.PrincipalAmountRaw {
				preMatches = false
			}
			if p.Status == "closed" && (replayed != 0 || p.PrincipalAmountRaw != 0) {
				preMatches = false
				allClosedZero = false
			}
		}
	}
	if !preMatches {
		res.Reasons = append(res.Reasons, "pre_replay_mismatch")
	}

	vaultKey, err := solana.PublicKeyFromBase58(ledger.Scope.VaultPubkey)
	if err != nil {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "invalid_vault_pubkey")
		return res
	}
	walletKey, err := solana.PublicKeyFromBase58(ledger.Scope.WalletAddress)
	if err != nil {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "invalid_wallet_pubkey")
		return res
	}

	liveVal, liveSlot, liveErr := r.scanner.ReadLiveVaultValue(ctx, vaultKey)
	if liveErr != nil {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "live_value_read_error:"+liveErr.Error())
		return res
	}
	res.LiveOnChainValueRaw = &liveVal
	res.LiveOnChainSlot = liveSlot

	// If live on-chain redeemable value already covers stored principal (e.g.
	// user_yield_positions.current_amount_raw was stale across multiple reserves),
	// no repair is needed unless caller explicitly requested a full chain scan.
	if !alwaysScan && preMatches && storedActivePrincipal <= liveVal+minExcessRaw {
		res.Status = StatusAlreadyClean
		res.Reasons = append(res.Reasons, "live_value_covers_principal")
		return res
	}

	// Scope history pagination to the earliest active position's opening slot
	// when all closed positions are already settled to zero, so already-settled
	// prior lifecycles do not pollute active position repair.
	minSlot := computeScanMinSlot(ledger, allClosedZero)
	if minSlot == math.MaxUint64 {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "no_recorded_deposit_slot")
		return res
	}

	known := make(map[string]struct{}, len(ledger.Deposits)+len(ledger.Withdrawals)+len(ledger.HoldingEvents))
	for _, d := range ledger.Deposits {
		known[d.Signature] = struct{}{}
	}
	for _, w := range ledger.Withdrawals {
		known[w.Signature] = struct{}{}
	}
	for _, h := range ledger.HoldingEvents {
		if h.EventType == "rebalance_confirmed" && h.SourceSignature != nil && *h.SourceSignature != "" {
			known[*h.SourceSignature] = struct{}{}
		}
	}

	scanned, err := r.scanner.ScanUnrecordedExecutions(ctx, vaultKey, minSlot, known)
	res.ScannedSignatures = scanned.ScannedSignatures
	res.FetchedTransactions = len(scanned.Executions)
	if err != nil {
		res.Status = StatusNeedsReview
		res.Reasons = append(res.Reasons, "chain_scan_error:"+err.Error())
		return res
	}
	if scanned.Truncated {
		res.Reasons = append(res.Reasons, "signature_history_truncated")
	}

	// Check whether any recorded deposit or withdrawal at slot >= minSlot never
	// touched vault_pubkey on-chain (e.g. historic Aug-24 unanchored tx bug).
	if !scanned.Truncated && len(scanned.AllVaultSignatures) > 0 {
		var unanchored []string
		for _, d := range ledger.Deposits {
			if d.ConfirmedSlot >= 0 && uint64(d.ConfirmedSlot) >= minSlot {
				if _, ok := scanned.AllVaultSignatures[d.Signature]; !ok {
					unanchored = append(unanchored, "deposit:"+d.Signature)
				}
			}
		}
		for _, w := range ledger.Withdrawals {
			if w.ConfirmedSlot >= 0 && uint64(w.ConfirmedSlot) >= minSlot {
				if _, ok := scanned.AllVaultSignatures[w.Signature]; !ok {
					unanchored = append(unanchored, "withdrawal:"+w.Signature)
				}
			}
		}
		if len(unanchored) > 0 {
			sort.Strings(unanchored)
			res.UnanchoredRecordedSigs = unanchored
		}
	}

	var missing []ChainFlow
	var ambiguous []AmbiguousTx
	var pulls []autoPull

	for _, item := range scanned.Executions {
		flow, amb := ClassifyExecution(item.Signature, item.Execution, vaultKey, walletKey, r.stables, fallbackReserve, fallbackMarket)
		if amb != nil {
			if amb.Reason == "autodeposit_subscription_pull" && len(amb.WalletDeltas) == 1 {
				var mint string
				var delta int64
				for m, d := range amb.WalletDeltas {
					mint, delta = m, d
				}
				if delta < 0 && item.Execution != nil && item.Execution.BlockTime != nil {
					pulls = append(pulls, autoPull{
						amb:         *amb,
						mint:        mint,
						amount:      -delta,
						confirmedAt: item.Execution.BlockTime.UTC().Truncate(time.Millisecond),
					})
					continue
				}
			}
			ambiguous = append(ambiguous, *amb)
			continue
		}
		if flow != nil {
			missing = append(missing, *flow)
		}
	}

	// Autodeposit executes as two transactions (subscription pull Tx 1, Kamino
	// deposit Tx 2). Pair Tx 1 pulls 1-to-1 against already-recorded deposits
	// so paired autodeposits are never misclassified as ambiguous.
	usedDeposits := make([]bool, len(ledger.Deposits))
	var unmatchedPulls []autoPull
	for _, pull := range pulls {
		matched := false
		for i, dep := range ledger.Deposits {
			if usedDeposits[i] {
				continue
			}
			if dep.LiquidityMint == pull.mint && dep.PrincipalAmountRaw == pull.amount &&
				dep.ConfirmedSlot >= int64(pull.amb.Slot) && dep.ConfirmedSlot <= int64(pull.amb.Slot)+autodepositPairSlotWindow {
				usedDeposits[i] = true
				matched = true
				break
			}
		}
		if !matched {
			unmatchedPulls = append(unmatchedPulls, pull)
		}
	}

	sort.SliceStable(missing, func(i, j int) bool {
		if !missing[i].ConfirmedAt.Equal(missing[j].ConfirmedAt) {
			return missing[i].ConfirmedAt.Before(missing[j].ConfirmedAt)
		}
		if missing[i].Slot != missing[j].Slot {
			return missing[i].Slot < missing[j].Slot
		}
		return missing[i].Signature < missing[j].Signature
	})

	var assigned []ChainFlow
	var postOutcome ReplayOutcome
	hasPost := false
	nonAutoAmbigCount := len(ambiguous)

	tryCleanup := func() bool {
		if !planCleanup || scanned.Truncated || !preMatches || nonAutoAmbigCount > 0 {
			return false
		}
		settingsKey, serr := solana.PublicKeyFromBase58(ledger.Scope.Settings)
		if serr != nil {
			return false
		}
		return r.tryPlanCleanup(
			ctx, ledger, vaultKey, settingsKey, liveVal, postToleranceRaw,
			missing, unmatchedPulls, fallbackReserve, fallbackMarket,
			res.UnanchoredRecordedSigs, lastHoldingSlotByPos, &res,
		)
	}

	if len(missing) > 0 {
		var assignErr string
		assigned, assignErr = AssignFlowPositions(ledger, missing)
		if assignErr != "" {
			if tryCleanup() {
				return res
			}
			for _, p := range unmatchedPulls {
				ambiguous = append(ambiguous, p.amb)
			}
			sortAmbiguous(ambiguous)
			res.MissingFlows = missing
			res.AmbiguousTxs = ambiguous
			if len(res.UnanchoredRecordedSigs) > 0 {
				res.Reasons = append(res.Reasons, "unanchored_recorded_txs")
			}
			if len(ambiguous) > 0 {
				res.Reasons = append(res.Reasons, "ambiguous_onchain_tx")
			}
			res.Reasons = append(res.Reasons, assignErr)
			res.Status = StatusNeedsReview
			return res
		}
		var postErr error
		postOutcome, postErr = ReplayLedger(ledger, assigned)
		if postErr != nil {
			if tryCleanup() {
				return res
			}
			for _, p := range unmatchedPulls {
				ambiguous = append(ambiguous, p.amb)
			}
			sortAmbiguous(ambiguous)
			res.MissingFlows = assigned
			res.AmbiguousTxs = ambiguous
			if len(res.UnanchoredRecordedSigs) > 0 {
				res.Reasons = append(res.Reasons, "unanchored_recorded_txs")
			}
			if len(ambiguous) > 0 {
				res.Reasons = append(res.Reasons, "ambiguous_onchain_tx")
			}
			res.Reasons = append(res.Reasons, "post_replay_error:"+formatReplayError(postErr))
			res.Status = StatusNeedsReview
			return res
		}
		hasPost = true

		if len(unmatchedPulls) > 0 {
			ambiguous = appendMaterialAutodepositPulls(ledger, assigned, postOutcome, unmatchedPulls, fallbackReserve, fallbackMarket, ambiguous)
		}
	} else if len(unmatchedPulls) > 0 {
		ambiguous = appendMaterialAutodepositPulls(ledger, nil, preOutcome, unmatchedPulls, fallbackReserve, fallbackMarket, ambiguous)
	}

	sortAmbiguous(ambiguous)
	res.AmbiguousTxs = ambiguous
	if len(ambiguous) > 0 {
		res.Reasons = append(res.Reasons, "ambiguous_onchain_tx")
	}

	if len(missing) == 0 {
		res.MissingFlows = nil
		if len(res.UnanchoredRecordedSigs) > 0 {
			res.Reasons = append(res.Reasons, "unanchored_recorded_txs")
		}
		if preMatches && len(ambiguous) == 0 && len(res.UnanchoredRecordedSigs) == 0 && !scanned.Truncated && storedActivePrincipal <= liveVal+minExcessRaw {
			res.Status = StatusAlreadyClean
			if len(res.Reasons) == 0 {
				res.Reasons = append(res.Reasons, "no_drift")
			}
			return res
		}
		if tryCleanup() {
			return res
		}
		res.Status = StatusNeedsReview
		if storedActivePrincipal > liveVal+minExcessRaw && len(res.UnanchoredRecordedSigs) == 0 {
			activeCount := 0
			for _, p := range ledger.Positions {
				if p.Status == "active" {
					activeCount++
				}
			}
			if activeCount > 1 {
				res.Reasons = append(res.Reasons, "multi_active_position_split")
			} else {
				res.Reasons = append(res.Reasons, "no_missing_chain_flows")
			}
		}
		return res
	}

	if !hasPost {
		res.Status = StatusNeedsReview
		return res
	}

	for i := range assigned {
		sig := assigned[i].Signature
		assigned[i].PrincipalDeltaRaw = postOutcome.SyntheticPrincipalDeltas[sig]
		assigned[i].PostHoldingRaw = postOutcome.SyntheticPostHoldings[sig]
		assigned[i].HoldingDeltaRaw = postOutcome.SyntheticHoldingDeltas[sig]
	}
	res.MissingFlows = assigned
	res.PostReplayPrincipalRaw = postOutcome.TotalPrincipalRaw

	repairs := make([]PositionRepair, 0, len(ledger.Positions))
	closedNonZero := false
	for _, p := range ledger.Positions {
		postVal := postOutcome.ByPosition[p.ID]
		preVal := preOutcome.ByPosition[p.ID]
		if !postOutcome.HasPositionHistory && len(ledger.Positions) == 1 {
			postVal = postOutcome.TotalPrincipalRaw
			preVal = preOutcome.TotalPrincipalRaw
		}
		if p.Status == "closed" && postOutcome.HasPositionHistory && postVal != 0 {
			closedNonZero = true
		}
		repairs = append(repairs, PositionRepair{
			PositionID:             p.ID,
			Status:                 p.Status,
			StoredPrincipalRaw:     p.PrincipalAmountRaw,
			PreReplayPrincipalRaw:  preVal,
			PostReplayPrincipalRaw: postVal,
			LastHoldingSlot:        lastHoldingSlotByPos[p.ID],
		})
	}
	res.PositionRepairs = repairs

	if len(res.UnanchoredRecordedSigs) > 0 {
		res.Reasons = append(res.Reasons, "unanchored_recorded_txs")
	}
	if closedNonZero {
		res.Reasons = append(res.Reasons, "closed_position_nonzero_post_replay")
	}
	if postOutcome.TotalPrincipalRaw > liveVal+postToleranceRaw {
		res.Reasons = append(res.Reasons, "post_repair_still_exceeds_live_value")
	}
	if postOutcome.TotalPrincipalRaw < 0 {
		res.Reasons = append(res.Reasons, "negative_post_replay_principal")
	}

	if !preMatches || len(ambiguous) > 0 || len(res.UnanchoredRecordedSigs) > 0 || scanned.Truncated || closedNonZero ||
		postOutcome.TotalPrincipalRaw > liveVal+postToleranceRaw || postOutcome.TotalPrincipalRaw < 0 {
		if tryCleanup() {
			return res
		}
		res.Status = StatusNeedsReview
		return res
	}

	res.Status = StatusCleanRepair
	return res
}

func computeScanMinSlot(ledger VaultLedger, allClosedZero bool) uint64 {
	depSlotBySig := make(map[string]uint64, len(ledger.Deposits))
	for _, d := range ledger.Deposits {
		if d.ConfirmedSlot > 0 {
			depSlotBySig[d.Signature] = uint64(d.ConfirmedSlot)
		}
	}

	if allClosedZero {
		minActive := uint64(math.MaxUint64)
		for _, p := range ledger.Positions {
			if p.Status != "active" {
				continue
			}
			if slot, ok := depSlotBySig[p.FirstDepositSignature]; ok && slot < minActive {
				minActive = slot
			}
		}
		if minActive != math.MaxUint64 {
			return minActive
		}
	}

	minSlot := uint64(math.MaxUint64)
	for _, d := range ledger.Deposits {
		if d.ConfirmedSlot > 0 && uint64(d.ConfirmedSlot) < minSlot {
			minSlot = uint64(d.ConfirmedSlot)
		}
	}
	for _, w := range ledger.Withdrawals {
		if w.ConfirmedSlot > 0 && uint64(w.ConfirmedSlot) < minSlot {
			minSlot = uint64(w.ConfirmedSlot)
		}
	}
	return minSlot
}

func sameReplayTotals(a, b ReplayOutcome, positions []PositionRow) bool {
	if a.TotalPrincipalRaw != b.TotalPrincipalRaw {
		return false
	}
	if a.HasPositionHistory != b.HasPositionHistory {
		return false
	}
	if a.HasPositionHistory {
		for _, p := range positions {
			if a.ByPosition[p.ID] != b.ByPosition[p.ID] {
				return false
			}
		}
	}
	return true
}

func sortAmbiguous(ambiguous []AmbiguousTx) {
	sort.SliceStable(ambiguous, func(i, j int) bool {
		if ambiguous[i].Slot != ambiguous[j].Slot {
			return ambiguous[i].Slot < ambiguous[j].Slot
		}
		return ambiguous[i].Signature < ambiguous[j].Signature
	})
}

type autoPull struct {
	amb         AmbiguousTx
	mint        string
	amount      int64
	confirmedAt time.Time
}

// appendMaterialAutodepositPulls filters out unmatched autodeposit pull txs
// that occurred before a zero-clamping withdrawal (so adding them as deposits
// produces the exact same per-position and total replayed principal).
func appendMaterialAutodepositPulls(
	ledger VaultLedger,
	baseFlows []ChainFlow,
	baseOutcome ReplayOutcome,
	unmatched []autoPull,
	fallbackReserve string,
	fallbackMarket *string,
	ambiguous []AmbiguousTx,
) []AmbiguousTx {
	pullFlows := make([]ChainFlow, 0, len(unmatched))
	for _, p := range unmatched {
		pullFlows = append(pullFlows, ChainFlow{
			Kind:          FlowDeposit,
			Source:        "autodeposit_pull",
			Signature:     p.amb.Signature,
			Slot:          p.amb.Slot,
			ConfirmedAt:   p.confirmedAt,
			TargetReserve: fallbackReserve,
			Market:        cloneStringPtr(fallbackMarket),
			LiquidityMint: p.mint,
			AmountRaw:     p.amount,
		})
	}
	if assignedPulls, assignErr := AssignFlowPositions(ledger, pullFlows); assignErr == "" {
		combined := append(append([]ChainFlow(nil), baseFlows...), assignedPulls...)
		if checkOutcome, checkErr := ReplayLedger(ledger, combined); checkErr == nil && sameReplayTotals(baseOutcome, checkOutcome, ledger.Positions) {
			return ambiguous
		}
	}
	for _, p := range unmatched {
		amb := p.amb
		amb.Reason = "autodeposit_subscription_pull_unmatched"
		ambiguous = append(ambiguous, amb)
	}
	return ambiguous
}
