package earnreconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
	"github.com/solana-foundation/solana-go/v2"
)

// tryPlanCleanup evaluates whether a needs_review vault with unanchored DB
// records and/or duplicate active split positions can be deterministically
// repaired while satisfying all on-chain proof and webapp replay invariants.
func (r *Reconciler) tryPlanCleanup(
	ctx context.Context,
	ledger VaultLedger,
	vaultKey, settingsKey solana.PublicKey,
	liveVal int64,
	postToleranceRaw int64,
	missing []ChainFlow,
	unmatchedPulls []autoPull,
	fallbackReserve string,
	fallbackMarket *string,
	unanchoredTagged []string,
	lastHoldingSlotByPos map[int64]int64,
	res *AuditResult,
) bool {
	var activePositions []PositionRow
	for _, p := range ledger.Positions {
		if p.Status == "active" {
			activePositions = append(activePositions, p)
		}
	}
	hasSplit := len(activePositions) > 1
	hasUnanchored := len(unanchoredTagged) > 0
	if !hasSplit && !hasUnanchored {
		return false
	}

	// Step 1: If there are candidate unanchored signatures, prove EVERY ONE on
	// chain via getTransaction against all vault/settings/obligation/idle anchors.
	var unanchoredPlan *UnanchoredCleanupPlan
	unanchoredDepIDs := make(map[int64]bool)
	unanchoredWdIDs := make(map[int64]bool)
	unanchoredHeIDs := make(map[int64]bool)

	if hasUnanchored {
		rawSigs := make([]string, 0, len(unanchoredTagged))
		sigSet := make(map[string]struct{}, len(unanchoredTagged))
		for _, tagged := range unanchoredTagged {
			sig := tagged
			if idx := strings.IndexByte(tagged, ':'); idx >= 0 {
				sig = tagged[idx+1:]
			}
			if _, seen := sigSet[sig]; !seen {
				sigSet[sig] = struct{}{}
				rawSigs = append(rawSigs, sig)
			}
		}
		sort.Strings(rawSigs)

		proven, anchored, err := r.scanner.VerifyUnanchored(ctx, vaultKey, settingsKey, rawSigs)
		if err != nil {
			res.Reasons = appendUniqueReason(res.Reasons, "verify_unanchored_error:"+err.Error())
			return false
		}
		if len(anchored) > 0 || len(proven) != len(rawSigs) {
			res.Reasons = appendUniqueReason(res.Reasons, "unanchored_verification_incomplete")
			return false
		}
		provenSet := make(map[string]bool, len(proven))
		for _, s := range proven {
			provenSet[s] = true
		}

		plan := &UnanchoredCleanupPlan{VerifiedSignatures: proven}
		for _, d := range ledger.Deposits {
			if provenSet[d.Signature] {
				unanchoredDepIDs[d.ID] = true
				plan.DepositIDs = append(plan.DepositIDs, d.ID)
			}
		}
		for _, w := range ledger.Withdrawals {
			if provenSet[w.Signature] {
				unanchoredWdIDs[w.ID] = true
				plan.WithdrawalIDs = append(plan.WithdrawalIDs, w.ID)
			}
		}
		for _, h := range ledger.HoldingEvents {
			if (h.SourceDepositID != nil && unanchoredDepIDs[*h.SourceDepositID]) ||
				(h.SourceWithdrawalID != nil && unanchoredWdIDs[*h.SourceWithdrawalID]) {
				unanchoredHeIDs[h.ID] = true
				plan.HoldingEventIDs = append(plan.HoldingEventIDs, h.ID)
			}
		}
		sort.Slice(plan.DepositIDs, func(i, j int) bool { return plan.DepositIDs[i] < plan.DepositIDs[j] })
		sort.Slice(plan.WithdrawalIDs, func(i, j int) bool { return plan.WithdrawalIDs[i] < plan.WithdrawalIDs[j] })
		sort.Slice(plan.HoldingEventIDs, func(i, j int) bool { return plan.HoldingEventIDs[i] < plan.HoldingEventIDs[j] })
		unanchoredPlan = plan
	}

	// Step 2: Plan split consolidation if multiple active positions exist on this vault.
	var splitPlan *SplitConsolidationPlan
	dropPosSet := make(map[int64]bool)
	var keepPos PositionRow

	if hasSplit {
		depSlotBySig := make(map[string]int64, len(ledger.Deposits))
		for _, d := range ledger.Deposits {
			depSlotBySig[d.Signature] = d.ConfirmedSlot
		}
		sortedActive := make([]PositionRow, len(activePositions))
		copy(sortedActive, activePositions)
		sort.SliceStable(sortedActive, func(i, j int) bool {
			si, oki := depSlotBySig[sortedActive[i].FirstDepositSignature]
			sj, okj := depSlotBySig[sortedActive[j].FirstDepositSignature]
			if !oki {
				si = math.MaxInt64
			}
			if !okj {
				sj = math.MaxInt64
			}
			if si != sj {
				return si < sj
			}
			return sortedActive[i].ID < sortedActive[j].ID
		})
		keepPos = sortedActive[0]
		plan := &SplitConsolidationPlan{KeepPositionID: keepPos.ID}
		for _, p := range sortedActive[1:] {
			dropPosSet[p.ID] = true
			plan.DropPositionIDs = append(plan.DropPositionIDs, p.ID)
		}
		// Refuse consolidation if any dropped active position has a settlement event.
		for _, s := range ledger.Settlements {
			if dropPosSet[s.PositionID] {
				res.Reasons = appendUniqueReason(res.Reasons, "split_drop_position_has_settlement")
				return false
			}
		}
		for _, h := range ledger.HoldingEvents {
			if unanchoredHeIDs[h.ID] {
				continue
			}
			if dropPosSet[h.PositionID] {
				plan.ReassignHoldingCount++
				if h.EventType == "deposit_initialized" {
					plan.DemoteInitHoldingIDs = append(plan.DemoteInitHoldingIDs, h.ID)
				}
			}
		}
		splitPlan = plan
	}

	// Refuse if any surviving active position's first_deposit_signature is unanchored.
	if unanchoredPlan != nil {
		unanchoredSigSet := make(map[string]bool, len(unanchoredPlan.VerifiedSignatures))
		for _, s := range unanchoredPlan.VerifiedSignatures {
			unanchoredSigSet[s] = true
		}
		for _, p := range ledger.Positions {
			if p.Status == "active" && !dropPosSet[p.ID] && unanchoredSigSet[p.FirstDepositSignature] {
				res.Reasons = appendUniqueReason(res.Reasons, "unanchored_first_deposit")
				return false
			}
		}
	}

	// Step 3: Construct the cleaned virtual VaultLedger in memory and simulate replay.
	cleaned := VaultLedger{
		Scope:                    ledger.Scope,
		UnscopedEmptySettlements: ledger.UnscopedEmptySettlements,
	}
	for _, p := range ledger.Positions {
		if dropPosSet[p.ID] {
			continue
		}
		cleaned.Positions = append(cleaned.Positions, p)
	}
	for _, d := range ledger.Deposits {
		if unanchoredDepIDs[d.ID] {
			continue
		}
		cleaned.Deposits = append(cleaned.Deposits, d)
	}
	for _, w := range ledger.Withdrawals {
		if unanchoredWdIDs[w.ID] {
			continue
		}
		cleaned.Withdrawals = append(cleaned.Withdrawals, w)
	}
	for _, h := range ledger.HoldingEvents {
		if unanchoredHeIDs[h.ID] {
			continue
		}
		if dropPosSet[h.PositionID] {
			h.PositionID = keepPos.ID
			if h.EventType == "deposit_initialized" {
				h.EventType = "deposit_top_up"
			}
		}
		cleaned.HoldingEvents = append(cleaned.HoldingEvents, h)
	}
	for _, s := range ledger.Settlements {
		if unanchoredHeIDs[s.HoldingEventID] {
			continue
		}
		cleaned.Settlements = append(cleaned.Settlements, s)
	}

	var assigned []ChainFlow
	if len(missing) > 0 {
		var assignErr string
		assigned, assignErr = AssignFlowPositions(cleaned, missing)
		if assignErr != "" {
			res.Reasons = appendUniqueReason(res.Reasons, "cleanup_assign:"+assignErr)
			return false
		}
	}

	postOutcome, postErr := ReplayLedger(cleaned, assigned)
	if postErr != nil {
		res.Reasons = appendUniqueReason(res.Reasons, "cleanup_replay_error:"+formatReplayError(postErr))
		return false
	}

	// Re-check unmatched autodeposit pulls against the cleaned/consolidated ledger
	// (an autodeposit pull before a full clamping withdrawal is immaterial once
	// the split positions are consolidated!).
	if len(unmatchedPulls) > 0 {
		stillMaterial := appendMaterialAutodepositPulls(cleaned, assigned, postOutcome, unmatchedPulls, fallbackReserve, fallbackMarket, nil)
		if len(stillMaterial) > 0 {
			res.Reasons = appendUniqueReason(res.Reasons, "cleanup_material_autodeposit_pull")
			return false
		}
	}

	// Verify closed positions still replay to 0 and post-cleanup principal fits live value.
	for _, p := range cleaned.Positions {
		if p.Status == "closed" && postOutcome.HasPositionHistory && postOutcome.ByPosition[p.ID] != 0 {
			res.Reasons = appendUniqueReason(res.Reasons, "cleanup_closed_position_nonzero")
			return false
		}
	}
	if postOutcome.TotalPrincipalRaw < 0 {
		res.Reasons = appendUniqueReason(res.Reasons, "cleanup_post_negative")
		return false
	}
	if postOutcome.TotalPrincipalRaw > liveVal+postToleranceRaw {
		res.Reasons = appendUniqueReason(res.Reasons, "cleanup_post_exceeds_live_value")
		return false
	}

	// Populate verified plan onto AuditResult!
	for i := range assigned {
		sig := assigned[i].Signature
		assigned[i].PrincipalDeltaRaw = postOutcome.SyntheticPrincipalDeltas[sig]
		assigned[i].PostHoldingRaw = postOutcome.SyntheticPostHoldings[sig]
		assigned[i].HoldingDeltaRaw = postOutcome.SyntheticHoldingDeltas[sig]
	}
	res.MissingFlows = assigned
	res.AmbiguousTxs = nil
	res.PostReplayPrincipalRaw = postOutcome.TotalPrincipalRaw
	res.UnanchoredCleanup = unanchoredPlan
	res.SplitConsolidation = splitPlan

	repairs := make([]PositionRepair, 0, len(ledger.Positions))
	for _, p := range ledger.Positions {
		var postVal int64
		if !dropPosSet[p.ID] {
			if postOutcome.HasPositionHistory {
				postVal = postOutcome.ByPosition[p.ID]
			} else if p.Status == "active" {
				postVal = postOutcome.TotalPrincipalRaw
			}
		}
		repairs = append(repairs, PositionRepair{
			PositionID:             p.ID,
			Status:                 p.Status,
			StoredPrincipalRaw:     p.PrincipalAmountRaw,
			PreReplayPrincipalRaw:  p.PrincipalAmountRaw,
			PostReplayPrincipalRaw: postVal,
			LastHoldingSlot:        lastHoldingSlotByPos[p.ID],
		})
	}
	res.PositionRepairs = repairs
	res.Reasons = nil
	if splitPlan != nil {
		res.Status = StatusCleanSplitConsolidation
	} else {
		res.Status = StatusCleanUnanchoredCleanup
	}
	return true
}

func appendUniqueReason(reasons []string, r string) []string {
	for _, existing := range reasons {
		if existing == r {
			return reasons
		}
	}
	return append(reasons, r)
}

// ApplyVaultCleanup atomically executes a verified UnanchoredCleanupPlan and/or
// SplitConsolidationPlan (plus any real MissingFlows) in one Postgres
// transaction, re-running ReplayLedger inside the transaction before committing.
func ApplyVaultCleanup(ctx context.Context, pool *pgxpool.Pool, result AuditResult, allowUnanchored, allowSplits bool) error {
	if result.Status != StatusCleanUnanchoredCleanup && result.Status != StatusCleanSplitConsolidation {
		return fmt.Errorf("refusing cleanup apply for vault %s with status %q", result.Scope.VaultPubkey, result.Status)
	}
	if len(result.AmbiguousTxs) > 0 {
		return fmt.Errorf("refusing cleanup apply for vault %s with %d ambiguous transactions", result.Scope.VaultPubkey, len(result.AmbiguousTxs))
	}
	if result.UnanchoredCleanup != nil && !allowUnanchored {
		return fmt.Errorf("vault %s requires --apply-unanchored", result.Scope.VaultPubkey)
	}
	if result.SplitConsolidation != nil && !allowSplits {
		return fmt.Errorf("vault %s requires --apply-splits", result.Scope.VaultPubkey)
	}
	if result.UnanchoredCleanup == nil && result.SplitConsolidation == nil {
		return fmt.Errorf("vault %s has no cleanup plan", result.Scope.VaultPubkey)
	}

	return db.WithTx(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, status::text, principal_amount_raw, smart_account_address,
			       policy_id, policy_account, policy_seed, last_confirmed_slot,
			       current_reserve, current_market, current_liquidity_mint,
			       current_amount_raw, current_observed_slot, current_observed_at,
			       last_holding_event_id
			FROM loyal_yield.user_yield_positions
			WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3
			ORDER BY id ASC
			FOR UPDATE`, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress)
		if err != nil {
			return fmt.Errorf("lock positions: %w", err)
		}
		type lockedPos struct {
			id                 int64
			status             string
			principal          int64
			smartAccount       string
			policyID           int64
			policyAccount      string
			policySeed         int64
			lastSlot           int64
			currentReserve     string
			currentMarket      *string
			currentMint        string
			currentAmount      int64
			currentObsSlot     int64
			currentObsAt       time.Time
			lastHoldingEventID *int64
		}
		locked := make(map[int64]lockedPos)
		var allPosIDs []int64
		for rows.Next() {
			var p lockedPos
			if err := rows.Scan(
				&p.id, &p.status, &p.principal, &p.smartAccount,
				&p.policyID, &p.policyAccount, &p.policySeed, &p.lastSlot,
				&p.currentReserve, &p.currentMarket, &p.currentMint,
				&p.currentAmount, &p.currentObsSlot, &p.currentObsAt,
				&p.lastHoldingEventID,
			); err != nil {
				rows.Close()
				return err
			}
			locked[p.id] = p
			allPosIDs = append(allPosIDs, p.id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, pr := range result.PositionRepairs {
			cur, ok := locked[pr.PositionID]
			if !ok {
				return fmt.Errorf("position %d disappeared before cleanup", pr.PositionID)
			}
			if cur.status != pr.Status || cur.principal != pr.StoredPrincipalRaw {
				return fmt.Errorf("position %d drifted before cleanup (status=%s/%s principal=%d/%d)",
					pr.PositionID, cur.status, pr.Status, cur.principal, pr.StoredPrincipalRaw)
			}
		}

		// Step 1: Clear last_holding_event_id FK pointers on affected positions
		// before reassigning or deleting holding events.
		dropSet := make(map[int64]bool)
		if result.SplitConsolidation != nil {
			for _, id := range result.SplitConsolidation.DropPositionIDs {
				dropSet[id] = true
			}
			if _, err := tx.Exec(ctx, `
				UPDATE loyal_yield.user_yield_positions
				SET last_holding_event_id = NULL
				WHERE id = ANY($1::bigint[])
				  AND settings = $2 AND vault_index = $3 AND wallet_address = $4`,
				result.SplitConsolidation.DropPositionIDs, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress,
			); err != nil {
				return fmt.Errorf("clear dropped last_holding_event_id: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE loyal_yield.user_yield_position_holding_events
				SET position_id = $1,
				    event_type = CASE
				      WHEN event_type = 'deposit_initialized'::loyal_yield.user_yield_holding_event_type
				      THEN 'deposit_top_up'::loyal_yield.user_yield_holding_event_type
				      ELSE event_type
				    END
				WHERE position_id = ANY($2::bigint[])`,
				result.SplitConsolidation.KeepPositionID, result.SplitConsolidation.DropPositionIDs,
			); err != nil {
				return fmt.Errorf("reassign split holding events: %w", err)
			}
		}

		// Step 2: Delete proven-unanchored holding events, deposits, and withdrawals.
		if result.UnanchoredCleanup != nil {
			u := result.UnanchoredCleanup
			if len(u.HoldingEventIDs) > 0 {
				if _, err := tx.Exec(ctx, `
					UPDATE loyal_yield.user_yield_positions
					SET last_holding_event_id = NULL
					WHERE id = ANY($1::bigint[])
					  AND last_holding_event_id = ANY($2::bigint[])`,
					allPosIDs, u.HoldingEventIDs,
				); err != nil {
					return fmt.Errorf("clear unanchored last_holding_event_id: %w", err)
				}
				tag, err := tx.Exec(ctx, `
					DELETE FROM loyal_yield.user_yield_position_holding_events
					WHERE id = ANY($1::bigint[])
					  AND position_id = ANY($2::bigint[])`,
					u.HoldingEventIDs, allPosIDs,
				)
				if err != nil {
					return fmt.Errorf("delete unanchored holding events: %w", err)
				}
				if int(tag.RowsAffected()) != len(u.HoldingEventIDs) {
					return fmt.Errorf("deleted %d unanchored holding events, expected %d", tag.RowsAffected(), len(u.HoldingEventIDs))
				}
			}
			if len(u.DepositIDs) > 0 {
				tag, err := tx.Exec(ctx, `
					DELETE FROM loyal_yield.user_yield_position_deposits
					WHERE id = ANY($1::bigint[])
					  AND settings = $2 AND vault_index = $3 AND wallet_address = $4`,
					u.DepositIDs, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress,
				)
				if err != nil {
					return fmt.Errorf("delete unanchored deposits: %w", err)
				}
				if int(tag.RowsAffected()) != len(u.DepositIDs) {
					return fmt.Errorf("deleted %d unanchored deposits, expected %d", tag.RowsAffected(), len(u.DepositIDs))
				}
			}
			if len(u.WithdrawalIDs) > 0 {
				tag, err := tx.Exec(ctx, `
					DELETE FROM loyal_yield.user_yield_position_withdrawals
					WHERE id = ANY($1::bigint[])
					  AND settings = $2 AND vault_index = $3 AND wallet_address = $4`,
					u.WithdrawalIDs, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress,
				)
				if err != nil {
					return fmt.Errorf("delete unanchored withdrawals: %w", err)
				}
				if int(tag.RowsAffected()) != len(u.WithdrawalIDs) {
					return fmt.Errorf("deleted %d unanchored withdrawals, expected %d", tag.RowsAffected(), len(u.WithdrawalIDs))
				}
			}
		}

		// Step 3: Insert any real missing on-chain flows alongside the cleanup.
		if len(result.MissingFlows) > 0 {
			midLedger, err := loadVaultLedgerTx(ctx, tx, result.Scope)
			if err != nil {
				return fmt.Errorf("reload ledger before missing flow insert: %w", err)
			}
			flows := make([]ChainFlow, len(result.MissingFlows))
			copy(flows, result.MissingFlows)
			sort.SliceStable(flows, func(i, j int) bool {
				if !flows[i].ConfirmedAt.Equal(flows[j].ConfirmedAt) {
					return flows[i].ConfirmedAt.Before(flows[j].ConfirmedAt)
				}
				if flows[i].Slot != flows[j].Slot {
					return flows[i].Slot < flows[j].Slot
				}
				return flows[i].Signature < flows[j].Signature
			})
			for _, f := range flows {
				slot := int64(f.Slot)
				pos, ok := locked[f.AssignedPositionID]
				if !ok {
					return fmt.Errorf("assigned position %d missing", f.AssignedPositionID)
				}
				policyID, policyAcct, policySeed := pos.policyID, pos.policyAccount, pos.policySeed
				policySig := ""
				var best *DepositRow
				for i := range midLedger.Deposits {
					d := &midLedger.Deposits[i]
					if d.ConfirmedSlot <= slot && (best == nil || d.ConfirmedSlot > best.ConfirmedSlot || (d.ConfirmedSlot == best.ConfirmedSlot && d.ID > best.ID)) {
						best = d
					}
				}
				if best != nil {
					policyID, policyAcct, policySeed, policySig = best.PolicyID, best.PolicyAccount, best.PolicySeed, best.PolicySignature
				} else if len(midLedger.Deposits) > 0 {
					policySig = midLedger.Deposits[0].PolicySignature
				}
				smart := pos.smartAccount
				if smart == "" {
					smart = result.Scope.VaultPubkey
				}

				switch f.Kind {
				case FlowWithdrawal:
					mode := f.Mode
					if mode != "full" {
						mode = "partial"
					}
					srcMeta, err := json.Marshal(map[string]any{
						"kind":   "pre_observer_backfill",
						"source": f.Source,
					})
					if err != nil {
						return err
					}
					var wdID int64
					err = tx.QueryRow(ctx, `
						INSERT INTO loyal_yield.user_yield_position_withdrawals (
							withdrawal_signature, confirmed_slot, wallet_address,
							smart_account_address, settings, vault_index, vault_pubkey,
							policy_id, policy_account, policy_seed,
							target_reserve, market, liquidity_mint,
							withdrawn_amount_raw, source_type, source_id, source_metadata,
							reserve_withdrawals, mode, confirmed_at, created_at
						) VALUES (
							$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
							$14, 'chain_snapshot', $11, $15::jsonb, '[]'::jsonb, $16, $17, now()
						)
						ON CONFLICT (withdrawal_signature) DO NOTHING
						RETURNING id`,
						f.Signature, slot, result.Scope.WalletAddress,
						smart, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.VaultPubkey,
						policyID, policyAcct, policySeed,
						f.TargetReserve, f.Market, f.LiquidityMint,
						f.AmountRaw, string(srcMeta), mode, f.ConfirmedAt,
					).Scan(&wdID)
					if errors.Is(err, pgx.ErrNoRows) {
						return fmt.Errorf("concurrent insert conflict on withdrawal %s", f.Signature)
					}
					if err != nil {
						return fmt.Errorf("insert withdrawal %s: %w", f.Signature, err)
					}
					if result.HasPositionHistory {
						evType := "withdrawal_partial"
						if mode == "full" {
							evType = "withdrawal_full"
						}
						if _, err := tx.Exec(ctx, `
							INSERT INTO loyal_yield.user_yield_position_holding_events (
								position_id, event_type, reserve, market, liquidity_mint,
								amount_raw, principal_delta_raw, holding_delta_raw,
								observed_slot, observed_at, source_signature, source_withdrawal_id, created_at
							) VALUES (
								$1, $2::text::loyal_yield.user_yield_holding_event_type, $3, $4, $5,
								$6, $7, $8, $9, $10, $11, $12, now()
							)`,
							f.AssignedPositionID, evType, f.TargetReserve, f.Market, f.LiquidityMint,
							f.PostHoldingRaw, f.PrincipalDeltaRaw, f.HoldingDeltaRaw,
							slot, f.ConfirmedAt, f.Signature, wdID,
						); err != nil {
							return fmt.Errorf("insert withdrawal holding event %s: %w", f.Signature, err)
						}
					}

				case FlowDeposit:
					var depID int64
					err = tx.QueryRow(ctx, `
						INSERT INTO loyal_yield.user_yield_position_deposits (
							deposit_signature, policy_signature, confirmed_slot, wallet_address,
							smart_account_address, settings, vault_index, vault_pubkey,
							policy_id, policy_account, policy_seed,
							target_reserve, market, liquidity_mint,
							target_supply_apy_bps, deposit_mint, principal_amount_raw,
							confirmed_at, created_at
						) VALUES (
							$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
							NULL, $14, $15, $16, now()
						)
						ON CONFLICT (deposit_signature) DO NOTHING
						RETURNING id`,
						f.Signature, policySig, slot, result.Scope.WalletAddress,
						smart, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.VaultPubkey,
						policyID, policyAcct, policySeed,
						f.TargetReserve, f.Market, f.LiquidityMint,
						f.AmountRaw, f.ConfirmedAt,
					).Scan(&depID)
					if errors.Is(err, pgx.ErrNoRows) {
						return fmt.Errorf("concurrent insert conflict on deposit %s", f.Signature)
					}
					if err != nil {
						return fmt.Errorf("insert deposit %s: %w", f.Signature, err)
					}
					if result.HasPositionHistory {
						if _, err := tx.Exec(ctx, `
							INSERT INTO loyal_yield.user_yield_position_holding_events (
								position_id, event_type, reserve, market, liquidity_mint,
								amount_raw, principal_delta_raw, holding_delta_raw,
								observed_slot, observed_at, source_signature, source_deposit_id, created_at
							) VALUES (
								$1, 'deposit_top_up'::loyal_yield.user_yield_holding_event_type, $2, $3, $4,
								$5, $6, $7, $8, $9, $10, $11, now()
							)`,
							f.AssignedPositionID, f.TargetReserve, f.Market, f.LiquidityMint,
							f.PostHoldingRaw, f.PrincipalDeltaRaw, f.HoldingDeltaRaw,
							slot, f.ConfirmedAt, f.Signature, depID,
						); err != nil {
							return fmt.Errorf("insert deposit holding event %s: %w", f.Signature, err)
						}
					}
				}
			}
		}

		// Step 4: Delete duplicate split rows now that all holding events are migrated.
		if result.SplitConsolidation != nil {
			tag, err := tx.Exec(ctx, `
				DELETE FROM loyal_yield.user_yield_positions
				WHERE id = ANY($1::bigint[])
				  AND settings = $2 AND vault_index = $3 AND wallet_address = $4`,
				result.SplitConsolidation.DropPositionIDs, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress,
			)
			if err != nil {
				return fmt.Errorf("delete split positions: %w", err)
			}
			if int(tag.RowsAffected()) != len(result.SplitConsolidation.DropPositionIDs) {
				return fmt.Errorf("deleted %d split positions, expected %d", tag.RowsAffected(), len(result.SplitConsolidation.DropPositionIDs))
			}
		}

		// Step 5: Update surviving active position(s) with refreshed pointers & principal.
		var latestDepSig *string
		var latestDepSlot int64
		err = tx.QueryRow(ctx, `
			SELECT deposit_signature, confirmed_slot
			FROM loyal_yield.user_yield_position_deposits
			WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3
			ORDER BY confirmed_slot DESC, id DESC
			LIMIT 1`, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress,
		).Scan(&latestDepSig, &latestDepSlot)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("query latest remaining deposit: %w", err)
		}

		var latestWdSlot int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(confirmed_slot), 0)
			FROM loyal_yield.user_yield_position_withdrawals
			WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3`,
			result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress,
		).Scan(&latestWdSlot); err != nil {
			return fmt.Errorf("query latest remaining withdrawal slot: %w", err)
		}

		// For split consolidation, adopt the freshest current_* observation across merged rows.
		var freshest lockedPos
		if result.SplitConsolidation != nil {
			freshest = locked[result.SplitConsolidation.KeepPositionID]
			for _, id := range result.SplitConsolidation.DropPositionIDs {
				if p := locked[id]; p.currentObsSlot > freshest.currentObsSlot {
					freshest = p
				}
			}
		}

		for _, pr := range result.PositionRepairs {
			if dropSet[pr.PositionID] || pr.Status != "active" {
				continue
			}
			var latestHeID *int64
			err := tx.QueryRow(ctx, `
				SELECT id
				FROM loyal_yield.user_yield_position_holding_events
				WHERE position_id = $1
				ORDER BY observed_slot DESC, observed_at DESC, id DESC
				LIMIT 1`, pr.PositionID,
			).Scan(&latestHeID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("query latest holding event for %d: %w", pr.PositionID, err)
			}

			maxSlot := max(latestDepSlot, latestWdSlot)
			if result.SplitConsolidation != nil && pr.PositionID == result.SplitConsolidation.KeepPositionID {
				tag, err := tx.Exec(ctx, `
					UPDATE loyal_yield.user_yield_positions
					SET principal_amount_raw = $2,
					    last_deposit_signature = COALESCE($3, last_deposit_signature),
					    last_confirmed_slot = GREATEST(last_confirmed_slot, $4),
					    last_holding_event_id = $5,
					    current_reserve = $6,
					    current_market = $7,
					    current_liquidity_mint = $8,
					    current_amount_raw = $9,
					    current_observed_slot = $10,
					    current_observed_at = $11,
					    updated_at = now()
					WHERE id = $1`,
					pr.PositionID, pr.PostReplayPrincipalRaw, latestDepSig, maxSlot, latestHeID,
					freshest.currentReserve, freshest.currentMarket, freshest.currentMint,
					freshest.currentAmount, freshest.currentObsSlot, freshest.currentObsAt,
				)
				if err != nil {
					return fmt.Errorf("update consolidated position %d: %w", pr.PositionID, err)
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("update consolidated position %d affected %d rows", pr.PositionID, tag.RowsAffected())
				}
			} else {
				tag, err := tx.Exec(ctx, `
					UPDATE loyal_yield.user_yield_positions
					SET principal_amount_raw = $2,
					    last_deposit_signature = COALESCE($3, last_deposit_signature),
					    last_confirmed_slot = CASE WHEN $4 > 0 THEN $4 ELSE last_confirmed_slot END,
					    last_holding_event_id = $5,
					    updated_at = now()
					WHERE id = $1`,
					pr.PositionID, pr.PostReplayPrincipalRaw, latestDepSig, maxSlot, latestHeID,
				)
				if err != nil {
					return fmt.Errorf("update cleaned position %d: %w", pr.PositionID, err)
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("update cleaned position %d affected %d rows", pr.PositionID, tag.RowsAffected())
				}
			}
		}

		// Step 6: Post-cleanup in-transaction replay verification.
		postLedger, err := loadVaultLedgerTx(ctx, tx, result.Scope)
		if err != nil {
			return fmt.Errorf("post-cleanup reload failed: %w", err)
		}
		postOutcome, err := ReplayLedger(postLedger, nil)
		if err != nil {
			return fmt.Errorf("post-cleanup replay failed: %w", err)
		}
		var storedActiveSum int64
		for _, p := range postLedger.Positions {
			if p.Status == "active" {
				storedActiveSum += p.PrincipalAmountRaw
			}
			if postOutcome.HasPositionHistory {
				replayed := postOutcome.ByPosition[p.ID]
				if p.Status == "closed" && replayed != 0 {
					return fmt.Errorf("post-cleanup closed position %d replayed to %d, expected 0", p.ID, replayed)
				}
				if p.Status == "active" && replayed != p.PrincipalAmountRaw {
					return fmt.Errorf("post-cleanup active position %d replayed to %d != stored %d", p.ID, replayed, p.PrincipalAmountRaw)
				}
			}
		}
		if postOutcome.TotalPrincipalRaw != storedActiveSum || storedActiveSum != result.PostReplayPrincipalRaw {
			return fmt.Errorf("post-cleanup total principal mismatch: replayed=%d stored=%d expected=%d",
				postOutcome.TotalPrincipalRaw, storedActiveSum, result.PostReplayPrincipalRaw)
		}
		if err := invalidateEarningsCacheTx(ctx, tx, result.Scope); err != nil {
			return err
		}
		return nil
	})
}
