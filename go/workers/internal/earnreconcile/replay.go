package earnreconcile

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"
)

// ReplayError marks a ledger invariant violation matching webapp/earnings_calculator.go.
type ReplayError struct {
	Code string
}

func (e *ReplayError) Error() string { return e.Code }

type ledgerEvent struct {
	amountRaw           int64
	confirmedAt         time.Time
	confirmedSlot       int64
	liquidityMint       string
	holdingEventID      *int64
	positionID          *int64
	initializesPosition *bool
	principalDeltaRaw   *int64
	settlesPosition     *bool
	eventType           string // "deposit" | "withdrawal"
	syntheticSignature  string
	syntheticMode       string
	existingHoldingAmt  *int64
}

// ReplayOutcome summarizes replaying a vault's ledger with optional synthetic
// backfilled flows included.
type ReplayOutcome struct {
	HasPositionHistory       bool
	TotalPrincipalRaw        int64
	ByPosition               map[int64]int64
	SyntheticPrincipalDeltas map[string]int64
	SyntheticPostHoldings    map[string]int64
	SyntheticHoldingDeltas   map[string]int64
}

// AssignFlowPositions maps each discovered ChainFlow to its unique owning
// position_id using the vault's position lifecycle slots. Returns a reason code
// if any flow cannot be unambiguously attributed.
func AssignFlowPositions(ledger VaultLedger, flows []ChainFlow) ([]ChainFlow, string) {
	if len(flows) == 0 {
		return nil, ""
	}
	if len(ledger.Positions) == 0 {
		return nil, "no_positions_for_vault"
	}

	depositSlotBySig := make(map[string]int64, len(ledger.Deposits))
	for _, d := range ledger.Deposits {
		depositSlotBySig[d.Signature] = d.ConfirmedSlot
	}
	settlementSlotByPos := make(map[int64]int64)
	for _, s := range ledger.Settlements {
		if prev, ok := settlementSlotByPos[s.PositionID]; !ok || s.ObservedSlot < prev {
			settlementSlotByPos[s.PositionID] = s.ObservedSlot
		}
	}

	type window struct {
		pos       PositionRow
		startSlot int64
		endSlot   int64
	}
	windows := make([]window, 0, len(ledger.Positions))
	for _, pos := range ledger.Positions {
		startSlot, ok := depositSlotBySig[pos.FirstDepositSignature]
		if !ok {
			// Fallback to earliest holding event slot if first_deposit_signature is missing.
			startSlot = math.MaxInt64
			for _, h := range ledger.HoldingEvents {
				if h.PositionID == pos.ID && h.ObservedSlot < startSlot {
					startSlot = h.ObservedSlot
				}
			}
			if startSlot == math.MaxInt64 {
				return nil, "missing_first_deposit_slot"
			}
		}
		endSlot := int64(math.MaxInt64)
		if pos.Status == "closed" {
			if sSlot, ok := settlementSlotByPos[pos.ID]; ok {
				endSlot = sSlot
			} else if pos.CurrentObservedSlot > 0 {
				endSlot = pos.CurrentObservedSlot
			}
		}
		windows = append(windows, window{pos: pos, startSlot: startSlot, endSlot: endSlot})
	}

	out := make([]ChainFlow, len(flows))
	copy(out, flows)
	for i := range out {
		if out[i].Slot > math.MaxInt64 {
			return nil, "slot_overflow"
		}
		slot := int64(out[i].Slot)
		var matches []int64
		for _, w := range windows {
			if slot >= w.startSlot && slot <= w.endSlot {
				matches = append(matches, w.pos.ID)
			}
		}
		if len(matches) == 0 {
			return nil, "flow_outside_position_window"
		}
		if len(matches) > 1 {
			return nil, "ambiguous_multi_position_owner"
		}
		out[i].AssignedPositionID = matches[0]
	}
	return out, ""
}

// ReplayLedger replays the vault's ledger using the exact ordering, linking,
// and clamping rules of go/workers/internal/webapp/earnings_store.go,
// earnings_calculator.go, and earnings_read_service.go.
func ReplayLedger(ledger VaultLedger, synthetic []ChainFlow) (ReplayOutcome, error) {
	depositsBySource := make(map[int64][]HoldingEventRow)
	withdrawalsBySource := make(map[int64][]HoldingEventRow)
	var maxHoldingID int64
	for _, h := range ledger.HoldingEvents {
		if h.ID > maxHoldingID {
			maxHoldingID = h.ID
		}
		if h.SourceDepositID != nil {
			depositsBySource[*h.SourceDepositID] = append(depositsBySource[*h.SourceDepositID], h)
		}
		if h.SourceWithdrawalID != nil {
			withdrawalsBySource[*h.SourceWithdrawalID] = append(withdrawalsBySource[*h.SourceWithdrawalID], h)
		}
	}

	metadata := func(matches []HoldingEventRow, eventType string, sourceType *string) (holdingEventID, positionID *int64, initializesPosition *bool, principalDeltaRaw, holdingAmt *int64, err error) {
		if len(matches) == 0 {
			return nil, nil, nil, nil, nil, nil
		}
		if len(matches) != 1 {
			return nil, nil, nil, nil, nil, &ReplayError{Code: "principal_history_position_ambiguous"}
		}
		h := matches[0]
		isDeposit := h.EventType == "deposit_initialized" || h.EventType == "deposit_top_up"
		isWithdrawal := h.EventType == "withdrawal_full" || h.EventType == "withdrawal_partial"
		if (eventType == "deposit") != isDeposit || (eventType == "withdrawal" && !isWithdrawal) {
			return nil, nil, nil, nil, nil, &ReplayError{Code: "principal_history_position_ambiguous"}
		}
		if h.SourceDepositID != nil && h.SourceWithdrawalID != nil {
			return nil, nil, nil, nil, nil, &ReplayError{Code: "principal_history_position_ambiguous"}
		}
		initPos := h.EventType == "deposit_initialized"
		var delta *int64
		if sourceType == nil || *sourceType != "chain_snapshot" {
			delta = h.PrincipalDeltaRaw
		}
		id := h.ID
		posID := h.PositionID
		amt := h.AmountRaw
		return &id, &posID, &initPos, delta, &amt, nil
	}

	fallbackMint := ""
	for _, p := range ledger.Positions {
		if p.Status == "active" {
			fallbackMint = p.InitialLiquidityMint
			break
		}
	}
	if fallbackMint == "" && len(ledger.Positions) > 0 {
		fallbackMint = ledger.Positions[0].InitialLiquidityMint
	}

	events := make([]ledgerEvent, 0, len(ledger.Deposits)+len(ledger.Withdrawals)+len(ledger.Settlements)+len(synthetic))

	for _, s := range ledger.Settlements {
		id := s.HoldingEventID
		posID := s.PositionID
		initFalse := false
		settlesTrue := true
		zero := int64(0)
		mint := s.LiquidityMint
		if mint == "" {
			mint = fallbackMint
		}
		events = append(events, ledgerEvent{
			confirmedAt:         msTime(s.ObservedAt),
			confirmedSlot:       s.ObservedSlot,
			liquidityMint:       mint,
			holdingEventID:      &id,
			positionID:          &posID,
			initializesPosition: &initFalse,
			settlesPosition:     &settlesTrue,
			eventType:           "withdrawal",
			existingHoldingAmt:  &zero,
		})
	}

	for _, d := range ledger.Deposits {
		holdingID, posID, initPos, delta, holdingAmt, err := metadata(depositsBySource[d.ID], "deposit", nil)
		if err != nil {
			return ReplayOutcome{}, err
		}
		mint := d.LiquidityMint
		if mint == "" {
			mint = fallbackMint
		}
		events = append(events, ledgerEvent{
			amountRaw:           d.PrincipalAmountRaw,
			confirmedAt:         msTime(d.ConfirmedAt),
			confirmedSlot:       d.ConfirmedSlot,
			liquidityMint:       mint,
			holdingEventID:      holdingID,
			positionID:          posID,
			initializesPosition: initPos,
			principalDeltaRaw:   delta,
			eventType:           "deposit",
			existingHoldingAmt:  holdingAmt,
		})
	}

	for _, w := range ledger.Withdrawals {
		holdingID, posID, initPos, delta, holdingAmt, err := metadata(withdrawalsBySource[w.ID], "withdrawal", w.SourceType)
		if err != nil {
			return ReplayOutcome{}, err
		}
		mint := w.LiquidityMint
		if mint == "" {
			mint = fallbackMint
		}
		events = append(events, ledgerEvent{
			amountRaw:           w.WithdrawnAmountRaw,
			confirmedAt:         msTime(w.ConfirmedAt),
			confirmedSlot:       w.ConfirmedSlot,
			liquidityMint:       mint,
			holdingEventID:      holdingID,
			positionID:          posID,
			initializesPosition: initPos,
			principalDeltaRaw:   delta,
			eventType:           "withdrawal",
			existingHoldingAmt:  holdingAmt,
		})
	}

	// Determine whether existing events use position-linked holding history
	// BEFORE appending synthetic flows.
	hasPositionHistory := len(events) > 0
	somePositionEvidence := false
	for _, ev := range events {
		if ev.positionID == nil || ev.initializesPosition == nil {
			hasPositionHistory = false
		}
		if ev.positionID != nil || ev.initializesPosition != nil {
			somePositionEvidence = true
		}
	}
	if !hasPositionHistory && somePositionEvidence {
		return ReplayOutcome{}, &ReplayError{Code: "principal_history_position_incomplete"}
	}

	nextSyntheticID := maxHoldingID + 1
	for _, f := range synthetic {
		evType := "withdrawal"
		if f.Kind == FlowDeposit {
			evType = "deposit"
		}
		mint := f.LiquidityMint
		if mint == "" {
			mint = fallbackMint
		}
		ev := ledgerEvent{
			amountRaw:          f.AmountRaw,
			confirmedAt:        msTime(f.ConfirmedAt),
			confirmedSlot:      int64(f.Slot),
			liquidityMint:      mint,
			eventType:          evType,
			syntheticSignature: f.Signature,
			syntheticMode:      f.Mode,
		}
		if hasPositionHistory {
			if f.AssignedPositionID == 0 {
				return ReplayOutcome{}, &ReplayError{Code: "synthetic_flow_missing_position_id"}
			}
			synID := nextSyntheticID
			nextSyntheticID++
			posID := f.AssignedPositionID
			initFalse := false
			ev.holdingEventID = &synID
			ev.positionID = &posID
			ev.initializesPosition = &initFalse
		}
		events = append(events, ev)
	}

	sorted, err := sortLedgerEvents(events)
	if err != nil {
		return ReplayOutcome{}, err
	}

	outcome := ReplayOutcome{
		HasPositionHistory:       hasPositionHistory,
		ByPosition:               make(map[int64]int64),
		SyntheticPrincipalDeltas: make(map[string]int64),
		SyntheticPostHoldings:    make(map[string]int64),
		SyntheticHoldingDeltas:   make(map[string]int64),
	}

	if hasPositionHistory {
		byPos := make(map[int64]int64)
		holdingByPos := make(map[int64]int64)
		var total int64
		for _, ev := range sorted {
			if ev.principalDeltaRaw != nil &&
				((ev.eventType == "deposit" && *ev.principalDeltaRaw < 0) ||
					(ev.eventType != "deposit" && *ev.principalDeltaRaw > 0)) {
				return ReplayOutcome{}, &ReplayError{Code: "principal_history_delta_invalid"}
			}
			if ev.positionID == nil || ev.initializesPosition == nil {
				return ReplayOutcome{}, &ReplayError{Code: "principal_history_position_incomplete"}
			}
			posID := *ev.positionID
			if _, seen := byPos[posID]; !seen && (ev.eventType != "deposit" || !*ev.initializesPosition) {
				return ReplayOutcome{}, &ReplayError{Code: "principal_history_position_incomplete"}
			}
			amount := ev.amountRaw
			if ev.principalDeltaRaw != nil {
				if ev.eventType == "deposit" {
					amount = *ev.principalDeltaRaw
				} else {
					amount = -*ev.principalDeltaRaw
				}
			}
			current := byPos[posID]
			prevHolding := holdingByPos[posID]
			var next int64
			var nextHolding int64
			switch {
			case ev.settlesPosition != nil && *ev.settlesPosition:
				next = 0
				nextHolding = 0
			case ev.eventType == "deposit":
				base := current
				if *ev.initializesPosition {
					base = 0
				}
				next = base + amount
				if ev.existingHoldingAmt != nil {
					nextHolding = *ev.existingHoldingAmt
				} else {
					nextHolding = prevHolding + amount
				}
			default:
				next = clampedSubtract(current, amount)
				if ev.existingHoldingAmt != nil {
					nextHolding = *ev.existingHoldingAmt
				} else if ev.syntheticMode == "full" {
					nextHolding = 0
				} else {
					nextHolding = clampedSubtract(prevHolding, amount)
				}
			}
			byPos[posID] = next
			holdingByPos[posID] = nextHolding
			total += next - current

			if ev.syntheticSignature != "" {
				outcome.SyntheticPrincipalDeltas[ev.syntheticSignature] = next - current
				outcome.SyntheticPostHoldings[ev.syntheticSignature] = nextHolding
				outcome.SyntheticHoldingDeltas[ev.syntheticSignature] = nextHolding - prevHolding
			}
		}
		outcome.TotalPrincipalRaw = total
		outcome.ByPosition = byPos
		return outcome, nil
	}

	// Legacy vaults without holding events: compute both clampTotal and
	// clampPerMint matching earnings_read_service.go.
	totalVal, err := replayLegacyClamp(sorted, false, outcome.SyntheticPrincipalDeltas)
	if err != nil {
		return ReplayOutcome{}, err
	}
	perMintDeltas := make(map[string]int64)
	perMintVal, err := replayLegacyClamp(sorted, true, perMintDeltas)
	if err != nil {
		return ReplayOutcome{}, err
	}
	if totalVal != perMintVal {
		return ReplayOutcome{}, &ReplayError{Code: "principal_history_ambiguous"}
	}
	outcome.TotalPrincipalRaw = totalVal
	if len(ledger.Positions) == 1 {
		outcome.ByPosition[ledger.Positions[0].ID] = totalVal
	}
	return outcome, nil
}

func replayLegacyClamp(sorted []ledgerEvent, perMint bool, synDeltas map[string]int64) (int64, error) {
	byMint := make(map[string]int64)
	var total int64
	for _, ev := range sorted {
		if ev.principalDeltaRaw != nil &&
			((ev.eventType == "deposit" && *ev.principalDeltaRaw < 0) ||
				(ev.eventType != "deposit" && *ev.principalDeltaRaw > 0)) {
			return 0, &ReplayError{Code: "principal_history_delta_invalid"}
		}
		amount := ev.amountRaw
		if ev.principalDeltaRaw != nil {
			if ev.eventType == "deposit" {
				amount = *ev.principalDeltaRaw
			} else {
				amount = -*ev.principalDeltaRaw
			}
		}
		prevTotal := total
		if !perMint {
			if ev.eventType == "deposit" {
				total += amount
			} else {
				total = clampedSubtract(total, amount)
			}
		} else {
			current := byMint[ev.liquidityMint]
			var next int64
			if ev.eventType == "deposit" {
				next = current + amount
			} else {
				next = clampedSubtract(current, amount)
			}
			byMint[ev.liquidityMint] = next
			total += next - current
		}
		if ev.syntheticSignature != "" {
			synDeltas[ev.syntheticSignature] = total - prevTotal
		}
	}
	return total, nil
}

func sortLedgerEvents(events []ledgerEvent) ([]ledgerEvent, error) {
	ordered := make([]ledgerEvent, len(events))
	copy(ordered, events)
	var ambiguous error
	sort.SliceStable(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		leftMs, rightMs := left.confirmedAt.UnixMilli(), right.confirmedAt.UnixMilli()
		if leftMs != rightMs {
			return leftMs < rightMs
		}
		if left.confirmedSlot != right.confirmedSlot {
			return left.confirmedSlot < right.confirmedSlot
		}
		if left.holdingEventID != nil && right.holdingEventID != nil && *left.holdingEventID != *right.holdingEventID {
			return *left.holdingEventID < *right.holdingEventID
		}
		sameKind := left.eventType == right.eventType &&
			left.initializesPosition == nil && right.initializesPosition == nil &&
			left.settlesPosition == nil && right.settlesPosition == nil
		if !sameKind && ambiguous == nil {
			ambiguous = &ReplayError{Code: "principal_history_order_ambiguous"}
		}
		return false
	})
	if ambiguous != nil {
		return nil, ambiguous
	}
	return ordered, nil
}

func msTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Millisecond)
}

func clampedSubtract(current, amount int64) int64 {
	if current > amount {
		return current - amount
	}
	return 0
}

func formatReplayError(err error) string {
	var re *ReplayError
	if errors.As(err, &re) {
		return re.Code
	}
	return fmt.Sprintf("replay_error:%s", strconv.Quote(err.Error()))
}
