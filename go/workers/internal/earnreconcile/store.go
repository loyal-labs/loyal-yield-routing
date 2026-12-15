package earnreconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
)

// DiscoverOptions controls which vaults are selected for audit.
type DiscoverOptions struct {
	Wallets      []string
	CutoffUTC    string
	MinExcessRaw int64
	Limit        int
}

// DiscoverVaults finds target retail Earn vaults in a strictly read-only
// transaction with a bounded statement timeout.
func DiscoverVaults(ctx context.Context, pool *pgxpool.Pool, opts DiscoverOptions) ([]VaultScope, error) {
	cutoff := opts.CutoffUTC
	if cutoff == "" {
		cutoff = PreObserverCutoffUTC
	}
	minExcess := opts.MinExcessRaw
	if minExcess <= 0 {
		minExcess = DefaultMinExcessRaw
	}

	var scopes []VaultScope
	err := db.WithTx(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = 10000`); err != nil {
			return err
		}
		var rows pgx.Rows
		var err error
		if len(opts.Wallets) > 0 {
			rows, err = tx.Query(ctx, `
				SELECT settings, vault_index, vault_pubkey, wallet_address
				FROM (
					SELECT p.settings, p.vault_index, p.vault_pubkey, p.wallet_address,
					       MAX(p.principal_amount_raw - p.current_amount_raw) AS max_excess
					FROM loyal_yield.user_yield_positions p
					WHERE p.vault_index = 1
					  AND p.wallet_address = ANY($1::text[])
					GROUP BY p.settings, p.vault_index, p.vault_pubkey, p.wallet_address
				) s
				ORDER BY max_excess DESC, wallet_address ASC`, opts.Wallets)
		} else {
			q := `
				WITH vault_agg AS (
					SELECT p.settings, p.vault_index, p.vault_pubkey, p.wallet_address,
					       MIN(p.created_at) AS min_created_at,
					       SUM(p.principal_amount_raw) AS sum_principal,
					       SUM(p.current_amount_raw) AS sum_pos_current,
					       MAX(p.principal_amount_raw - p.current_amount_raw) AS max_pos_excess,
					       BOOL_OR(p.created_at < $1::timestamptz AND p.principal_amount_raw > p.current_amount_raw + $2) AS pos_drifted,
					       (
					         SELECT CASE
					           WHEN COUNT(*) FILTER (WHERE r.amount_raw > 0) > 0
					            AND BOOL_AND(r.planning_metadata->>'amount_semantics' = 'redeemable_liquidity_amount')
					           THEN COALESCE(SUM(r.amount_raw), 0)
					           ELSE NULL
					         END
					         FROM loyal_yield.vault_reserve_positions_current r
					         JOIN loyal_yield.managed_vaults mv ON mv.id = r.vault_id
					         WHERE mv.settings = p.settings AND mv.vault_index = p.vault_index AND mv.vault_pubkey = p.vault_pubkey
					       ) AS live_res_redeemable,
					       COALESCE((
					         SELECT SUM(i.amount_raw)
					         FROM loyal_yield.vault_idle_token_balances_current i
					         JOIN loyal_yield.managed_vaults mv ON mv.id = i.vault_id
					         WHERE mv.settings = p.settings AND mv.vault_index = p.vault_index AND mv.vault_pubkey = p.vault_pubkey
					       ), 0) AS live_idle
					FROM loyal_yield.user_yield_positions p
					WHERE p.status = 'active'
					  AND p.vault_index = 1
					GROUP BY p.settings, p.vault_index, p.vault_pubkey, p.wallet_address
				)
				SELECT settings, vault_index, vault_pubkey, wallet_address
				FROM vault_agg
				WHERE min_created_at < $1::timestamptz
				  AND (
				    pos_drifted
				    OR (live_res_redeemable IS NOT NULL AND sum_principal > live_res_redeemable + live_idle + $2)
				  )
				ORDER BY GREATEST(max_pos_excess, sum_principal - COALESCE(live_res_redeemable + live_idle, sum_pos_current)) DESC,
				         wallet_address ASC`
			if opts.Limit > 0 {
				q += fmt.Sprintf(" LIMIT %d", opts.Limit)
			}
			rows, err = tx.Query(ctx, q, cutoff, minExcess)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s VaultScope
			if err := rows.Scan(&s.Settings, &s.VaultIndex, &s.VaultPubkey, &s.WalletAddress); err != nil {
				return err
			}
			scopes = append(scopes, s)
		}
		return rows.Err()
	})
	return scopes, err
}

// LoadVaultLedger reads the complete DB ledger for one vault inside a strictly
// read-only transaction with a 10s local statement timeout.
func LoadVaultLedger(ctx context.Context, pool *pgxpool.Pool, scope VaultScope) (VaultLedger, error) {
	var ledger VaultLedger
	err := db.WithTx(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = 10000`); err != nil {
			return err
		}
		var err error
		ledger, err = loadVaultLedgerTx(ctx, tx, scope)
		return err
	})
	return ledger, err
}

func loadVaultLedgerTx(ctx context.Context, tx pgx.Tx, scope VaultScope) (VaultLedger, error) {
	ledger := VaultLedger{Scope: scope}

	posRows, err := tx.Query(ctx, `
		SELECT id, wallet_address, smart_account_address, settings, vault_index, vault_pubkey,
		       policy_id, policy_account, policy_seed,
		       initial_reserve, initial_market, initial_liquidity_mint, deposit_mint,
		       principal_amount_raw, first_deposit_signature, last_deposit_signature,
		       last_confirmed_slot, status::text, created_at,
		       current_reserve, current_market, current_liquidity_mint,
		       current_amount_raw, current_observed_slot, current_observed_at,
		       last_holding_event_id
		FROM loyal_yield.user_yield_positions
		WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3
		ORDER BY id ASC`, scope.Settings, scope.VaultIndex, scope.WalletAddress)
	if err != nil {
		return ledger, fmt.Errorf("load positions: %w", err)
	}
	for posRows.Next() {
		var p PositionRow
		if err := posRows.Scan(
			&p.ID, &p.WalletAddress, &p.SmartAccountAddress, &p.Settings, &p.VaultIndex, &p.VaultPubkey,
			&p.PolicyID, &p.PolicyAccount, &p.PolicySeed,
			&p.InitialReserve, &p.InitialMarket, &p.InitialLiquidityMint, &p.DepositMint,
			&p.PrincipalAmountRaw, &p.FirstDepositSignature, &p.LastDepositSignature,
			&p.LastConfirmedSlot, &p.Status, &p.CreatedAt,
			&p.CurrentReserve, &p.CurrentMarket, &p.CurrentLiquidityMint,
			&p.CurrentAmountRaw, &p.CurrentObservedSlot, &p.CurrentObservedAt,
			&p.LastHoldingEventID,
		); err != nil {
			posRows.Close()
			return ledger, fmt.Errorf("scan position: %w", err)
		}
		ledger.Positions = append(ledger.Positions, p)
	}
	if err := posRows.Err(); err != nil {
		posRows.Close()
		return ledger, err
	}
	posRows.Close()

	depRows, err := tx.Query(ctx, `
		SELECT id, deposit_signature, policy_signature, confirmed_slot,
		       policy_id, policy_account, policy_seed,
		       target_reserve, market, liquidity_mint, deposit_mint,
		       principal_amount_raw, confirmed_at
		FROM loyal_yield.user_yield_position_deposits
		WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3
		ORDER BY confirmed_at ASC, confirmed_slot ASC, id ASC`, scope.Settings, scope.VaultIndex, scope.WalletAddress)
	if err != nil {
		return ledger, fmt.Errorf("load deposits: %w", err)
	}
	for depRows.Next() {
		var d DepositRow
		if err := depRows.Scan(
			&d.ID, &d.Signature, &d.PolicySignature, &d.ConfirmedSlot,
			&d.PolicyID, &d.PolicyAccount, &d.PolicySeed,
			&d.TargetReserve, &d.Market, &d.LiquidityMint, &d.DepositMint,
			&d.PrincipalAmountRaw, &d.ConfirmedAt,
		); err != nil {
			depRows.Close()
			return ledger, fmt.Errorf("scan deposit: %w", err)
		}
		ledger.Deposits = append(ledger.Deposits, d)
	}
	if err := depRows.Err(); err != nil {
		depRows.Close()
		return ledger, err
	}
	depRows.Close()

	wdRows, err := tx.Query(ctx, `
		SELECT id, withdrawal_signature, confirmed_slot,
		       policy_id, policy_account, policy_seed,
		       target_reserve, market, liquidity_mint,
		       withdrawn_amount_raw, source_type, mode, confirmed_at
		FROM loyal_yield.user_yield_position_withdrawals
		WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3
		ORDER BY confirmed_at ASC, confirmed_slot ASC, id ASC`, scope.Settings, scope.VaultIndex, scope.WalletAddress)
	if err != nil {
		return ledger, fmt.Errorf("load withdrawals: %w", err)
	}
	for wdRows.Next() {
		var w WithdrawalRow
		if err := wdRows.Scan(
			&w.ID, &w.Signature, &w.ConfirmedSlot,
			&w.PolicyID, &w.PolicyAccount, &w.PolicySeed,
			&w.TargetReserve, &w.Market, &w.LiquidityMint,
			&w.WithdrawnAmountRaw, &w.SourceType, &w.Mode, &w.ConfirmedAt,
		); err != nil {
			wdRows.Close()
			return ledger, fmt.Errorf("scan withdrawal: %w", err)
		}
		ledger.Withdrawals = append(ledger.Withdrawals, w)
	}
	if err := wdRows.Err(); err != nil {
		wdRows.Close()
		return ledger, err
	}
	wdRows.Close()

	heRows, err := tx.Query(ctx, `
		SELECT h.id, h.position_id, h.event_type::text, h.reserve, h.market, h.liquidity_mint,
		       h.amount_raw, h.principal_delta_raw, h.holding_delta_raw,
		       h.observed_slot, h.observed_at, h.source_signature,
		       h.source_deposit_id, h.source_withdrawal_id, h.source_snapshot_id
		FROM loyal_yield.user_yield_position_holding_events h
		JOIN loyal_yield.user_yield_positions p ON p.id = h.position_id
		WHERE p.settings = $1 AND p.vault_index = $2 AND p.wallet_address = $3
		ORDER BY h.observed_slot ASC, h.observed_at ASC, h.id ASC`, scope.Settings, scope.VaultIndex, scope.WalletAddress)
	if err != nil {
		return ledger, fmt.Errorf("load holding events: %w", err)
	}
	for heRows.Next() {
		var h HoldingEventRow
		if err := heRows.Scan(
			&h.ID, &h.PositionID, &h.EventType, &h.Reserve, &h.Market, &h.LiquidityMint,
			&h.AmountRaw, &h.PrincipalDeltaRaw, &h.HoldingDeltaRaw,
			&h.ObservedSlot, &h.ObservedAt, &h.SourceSignature,
			&h.SourceDepositID, &h.SourceWithdrawalID, &h.SourceSnapshotID,
		); err != nil {
			heRows.Close()
			return ledger, fmt.Errorf("scan holding event: %w", err)
		}
		ledger.HoldingEvents = append(ledger.HoldingEvents, h)
	}
	if err := heRows.Err(); err != nil {
		heRows.Close()
		return ledger, err
	}
	heRows.Close()

	// Exact settlement contract from webapp/earnings_store.go:257-273.
	setRows, err := tx.Query(ctx, `
		SELECT h.id, h.position_id, h.observed_at, h.observed_slot, h.liquidity_mint
		FROM loyal_yield.user_yield_position_holding_events h
		JOIN loyal_yield.user_yield_positions p ON p.id = h.position_id
		WHERE p.settings = $1 AND p.wallet_address = $2 AND p.vault_index = $3
		  AND h.event_type = 'snapshot_reconciled'
		  AND h.amount_raw = 0
		  AND h.principal_delta_raw IS NOT NULL
		  AND h.source_deposit_id IS NULL
		  AND h.source_withdrawal_id IS NULL
		  AND (h.source_signature IS NOT NULL OR EXISTS (
		    SELECT 1 FROM loyal_yield.vault_position_snapshots s
		    WHERE s.id = h.source_snapshot_id
		      AND s.context->>'publication_scope' = 'complete_product_vault'
		      AND COALESCE(s.context->>'idle_vault_liquidity_amount_raw', '0') = '0'
		      AND NOT EXISTS (SELECT 1 FROM loyal_yield.vault_position_snapshot_positions p2
		                      WHERE p2.snapshot_id = s.id AND p2.amount_raw > 0)
		  ))`, scope.Settings, scope.WalletAddress, scope.VaultIndex)
	if err != nil {
		return ledger, fmt.Errorf("load settlements: %w", err)
	}
	for setRows.Next() {
		var s SettlementRow
		if err := setRows.Scan(&s.HoldingEventID, &s.PositionID, &s.ObservedAt, &s.ObservedSlot, &s.LiquidityMint); err != nil {
			setRows.Close()
			return ledger, fmt.Errorf("scan settlement: %w", err)
		}
		ledger.Settlements = append(ledger.Settlements, s)
	}
	if err := setRows.Err(); err != nil {
		setRows.Close()
		return ledger, err
	}
	setRows.Close()

	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM loyal_yield.user_yield_position_holding_events h
		JOIN loyal_yield.user_yield_positions p ON p.id = h.position_id
		JOIN loyal_yield.vault_position_snapshots s ON s.id = h.source_snapshot_id
		WHERE p.settings = $1 AND p.wallet_address = $2 AND p.vault_index = $3
		  AND h.event_type = 'snapshot_reconciled'
		  AND h.amount_raw = 0
		  AND h.principal_delta_raw IS NOT NULL
		  AND h.source_deposit_id IS NULL
		  AND h.source_withdrawal_id IS NULL
		  AND h.source_signature IS NULL
		  AND COALESCE(s.context->>'publication_scope', '') <> 'complete_product_vault'
		  AND COALESCE((s.context->>'vault_empty')::boolean, false) = true`,
		scope.Settings, scope.WalletAddress, scope.VaultIndex,
	).Scan(&ledger.UnscopedEmptySettlements); err != nil {
		return ledger, fmt.Errorf("count unscoped empty settlements: %w", err)
	}

	return ledger, nil
}

// ApplyVaultRepair atomically persists all missing flows and updated principal
// amounts for one clean_repair vault, then re-runs ledger replay inside the
// same transaction before committing.
func ApplyVaultRepair(ctx context.Context, pool *pgxpool.Pool, result AuditResult) error {
	if result.Status != StatusCleanRepair {
		return fmt.Errorf("refusing to apply repair for vault %s with status %q", result.Scope.VaultPubkey, result.Status)
	}
	if len(result.MissingFlows) == 0 {
		return fmt.Errorf("refusing to apply empty repair for vault %s", result.Scope.VaultPubkey)
	}
	if len(result.AmbiguousTxs) > 0 {
		return fmt.Errorf("refusing to apply repair for vault %s with %d ambiguous transactions", result.Scope.VaultPubkey, len(result.AmbiguousTxs))
	}

	return db.WithTx(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// Lock all positions for this vault scope before verifying preconditions.
		rows, err := tx.Query(ctx, `
			SELECT id, status::text, principal_amount_raw, smart_account_address,
			       policy_id, policy_account, policy_seed, last_confirmed_slot
			FROM loyal_yield.user_yield_positions
			WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3
			ORDER BY id ASC
			FOR UPDATE`, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.WalletAddress)
		if err != nil {
			return fmt.Errorf("lock positions: %w", err)
		}
		type lockedPos struct {
			id            int64
			status        string
			principal     int64
			smartAccount  string
			policyID      int64
			policyAccount string
			policySeed    int64
			lastSlot      int64
		}
		locked := make(map[int64]lockedPos)
		for rows.Next() {
			var p lockedPos
			if err := rows.Scan(&p.id, &p.status, &p.principal, &p.smartAccount, &p.policyID, &p.policyAccount, &p.policySeed, &p.lastSlot); err != nil {
				rows.Close()
				return err
			}
			locked[p.id] = p
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		expectedRepairs := make(map[int64]PositionRepair, len(result.PositionRepairs))
		for _, pr := range result.PositionRepairs {
			expectedRepairs[pr.PositionID] = pr
			cur, ok := locked[pr.PositionID]
			if !ok {
				return fmt.Errorf("position %d disappeared before apply", pr.PositionID)
			}
			if cur.status != pr.Status || cur.principal != pr.StoredPrincipalRaw {
				return fmt.Errorf("position %d state drifted before apply (status=%s/%s principal=%d/%d)",
					pr.PositionID, cur.status, pr.Status, cur.principal, pr.StoredPrincipalRaw)
			}
		}

		// Load deposits for policy metadata resolution (never depends on sibling withdrawals).
		preLedger, err := loadVaultLedgerTx(ctx, tx, result.Scope)
		if err != nil {
			return fmt.Errorf("reload ledger before apply: %w", err)
		}
		existingDepSigs := make(map[string]struct{}, len(preLedger.Deposits))
		for _, d := range preLedger.Deposits {
			existingDepSigs[d.Signature] = struct{}{}
		}
		existingWdSigs := make(map[string]struct{}, len(preLedger.Withdrawals))
		for _, w := range preLedger.Withdrawals {
			existingWdSigs[w.Signature] = struct{}{}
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
			if _, exists := existingDepSigs[f.Signature]; exists {
				return fmt.Errorf("flow %s already exists in user_yield_position_deposits", f.Signature)
			}
			if _, exists := existingWdSigs[f.Signature]; exists {
				return fmt.Errorf("flow %s already exists in user_yield_position_withdrawals", f.Signature)
			}
		}

		type policyMeta struct {
			policyID        int64
			policyAccount   string
			policySeed      int64
			policySignature string
			smartAccount    string
		}
		resolvePolicy := func(slot int64, posID int64) (policyMeta, error) {
			var best *DepositRow
			for i := range preLedger.Deposits {
				d := &preLedger.Deposits[i]
				if d.ConfirmedSlot <= slot {
					if best == nil || d.ConfirmedSlot > best.ConfirmedSlot || (d.ConfirmedSlot == best.ConfirmedSlot && d.ID > best.ID) {
						best = d
					}
				}
			}
			pos, ok := locked[posID]
			if !ok {
				return policyMeta{}, fmt.Errorf("assigned position %d not found in locked set", posID)
			}
			smart := pos.smartAccount
			if smart == "" {
				smart = result.Scope.VaultPubkey
			}
			if best != nil {
				return policyMeta{
					policyID:        best.PolicyID,
					policyAccount:   best.PolicyAccount,
					policySeed:      best.PolicySeed,
					policySignature: best.PolicySignature,
					smartAccount:    smart,
				}, nil
			}
			policySig := ""
			if len(preLedger.Deposits) > 0 {
				policySig = preLedger.Deposits[0].PolicySignature
			}
			return policyMeta{
				policyID:        pos.policyID,
				policyAccount:   pos.policyAccount,
				policySeed:      pos.policySeed,
				policySignature: policySig,
				smartAccount:    smart,
			}, nil
		}

		type latestHolding struct {
			id   int64
			slot int64
		}
		insertedHoldings := make(map[int64]latestHolding)
		maxFlowSlotByPos := make(map[int64]int64)
		latestDepositByPos := make(map[int64]struct {
			sig  string
			slot int64
		})

		for _, f := range flows {
			slot := int64(f.Slot)
			meta, err := resolvePolicy(slot, f.AssignedPositionID)
			if err != nil {
				return err
			}
			if slot > maxFlowSlotByPos[f.AssignedPositionID] {
				maxFlowSlotByPos[f.AssignedPositionID] = slot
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
					meta.smartAccount, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.VaultPubkey,
					meta.policyID, meta.policyAccount, meta.policySeed,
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
					var hID int64
					if err := tx.QueryRow(ctx, `
						INSERT INTO loyal_yield.user_yield_position_holding_events (
							position_id, event_type, reserve, market, liquidity_mint,
							amount_raw, principal_delta_raw, holding_delta_raw,
							observed_slot, observed_at, source_signature, source_withdrawal_id, created_at
						) VALUES (
							$1, $2::text::loyal_yield.user_yield_holding_event_type, $3, $4, $5,
							$6, $7, $8, $9, $10, $11, $12, now()
						) RETURNING id`,
						f.AssignedPositionID, evType, f.TargetReserve, f.Market, f.LiquidityMint,
						f.PostHoldingRaw, f.PrincipalDeltaRaw, f.HoldingDeltaRaw,
						slot, f.ConfirmedAt, f.Signature, wdID,
					).Scan(&hID); err != nil {
						return fmt.Errorf("insert withdrawal holding event %s: %w", f.Signature, err)
					}
					if prev, ok := insertedHoldings[f.AssignedPositionID]; !ok || slot > prev.slot {
						insertedHoldings[f.AssignedPositionID] = latestHolding{id: hID, slot: slot}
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
					f.Signature, meta.policySignature, slot, result.Scope.WalletAddress,
					meta.smartAccount, result.Scope.Settings, result.Scope.VaultIndex, result.Scope.VaultPubkey,
					meta.policyID, meta.policyAccount, meta.policySeed,
					f.TargetReserve, f.Market, f.LiquidityMint,
					f.AmountRaw, f.ConfirmedAt,
				).Scan(&depID)
				if errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("concurrent insert conflict on deposit %s", f.Signature)
				}
				if err != nil {
					return fmt.Errorf("insert deposit %s: %w", f.Signature, err)
				}

				if prev := latestDepositByPos[f.AssignedPositionID]; slot > prev.slot {
					latestDepositByPos[f.AssignedPositionID] = struct {
						sig  string
						slot int64
					}{sig: f.Signature, slot: slot}
				}

				if result.HasPositionHistory {
					var hID int64
					if err := tx.QueryRow(ctx, `
						INSERT INTO loyal_yield.user_yield_position_holding_events (
							position_id, event_type, reserve, market, liquidity_mint,
							amount_raw, principal_delta_raw, holding_delta_raw,
							observed_slot, observed_at, source_signature, source_deposit_id, created_at
						) VALUES (
							$1, 'deposit_top_up'::loyal_yield.user_yield_holding_event_type, $2, $3, $4,
							$5, $6, $7, $8, $9, $10, $11, now()
						) RETURNING id`,
						f.AssignedPositionID, f.TargetReserve, f.Market, f.LiquidityMint,
						f.PostHoldingRaw, f.PrincipalDeltaRaw, f.HoldingDeltaRaw,
						slot, f.ConfirmedAt, f.Signature, depID,
					).Scan(&hID); err != nil {
						return fmt.Errorf("insert deposit holding event %s: %w", f.Signature, err)
					}
					if prev, ok := insertedHoldings[f.AssignedPositionID]; !ok || slot > prev.slot {
						insertedHoldings[f.AssignedPositionID] = latestHolding{id: hID, slot: slot}
					}
				}

			default:
				return fmt.Errorf("unsupported flow kind %q", f.Kind)
			}
		}

		for _, pr := range result.PositionRepairs {
			maxSlot := maxFlowSlotByPos[pr.PositionID]
			cur := locked[pr.PositionID]
			var newHoldingID *int64
			if ins, ok := insertedHoldings[pr.PositionID]; ok && ins.slot > pr.LastHoldingSlot {
				id := ins.id
				newHoldingID = &id
			}
			var newLastDepSig *string
			if dep, ok := latestDepositByPos[pr.PositionID]; ok && dep.slot > cur.lastSlot {
				sig := dep.sig
				newLastDepSig = &sig
			}

			if pr.PostReplayPrincipalRaw == pr.StoredPrincipalRaw && newHoldingID == nil && newLastDepSig == nil {
				continue
			}

			tag, err := tx.Exec(ctx, `
				UPDATE loyal_yield.user_yield_positions
				SET principal_amount_raw = $2,
				    last_confirmed_slot = GREATEST(last_confirmed_slot, $3),
				    last_holding_event_id = COALESCE($4, last_holding_event_id),
				    last_deposit_signature = COALESCE($5, last_deposit_signature),
				    updated_at = now()
				WHERE id = $1 AND principal_amount_raw = $6`,
				pr.PositionID, pr.PostReplayPrincipalRaw, maxSlot, newHoldingID, newLastDepSig, pr.StoredPrincipalRaw,
			)
			if err != nil {
				return fmt.Errorf("update position %d: %w", pr.PositionID, err)
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("position %d update affected %d rows, expected 1", pr.PositionID, tag.RowsAffected())
			}
		}

		// Post-repair in-transaction verification: reload ledger and verify
		// webapp replay matches every updated position's stored principal.
		postLedger, err := loadVaultLedgerTx(ctx, tx, result.Scope)
		if err != nil {
			return fmt.Errorf("post-repair reload failed: %w", err)
		}
		postOutcome, err := ReplayLedger(postLedger, nil)
		if err != nil {
			return fmt.Errorf("post-repair replay failed: %w", err)
		}
		var storedActiveSum int64
		for _, p := range postLedger.Positions {
			if p.Status == "active" {
				storedActiveSum += p.PrincipalAmountRaw
			}
			if postOutcome.HasPositionHistory {
				replayed := postOutcome.ByPosition[p.ID]
				if p.Status == "closed" && replayed != 0 {
					return fmt.Errorf("post-repair closed position %d replayed to %d, expected 0", p.ID, replayed)
				}
				if p.Status == "active" && replayed != p.PrincipalAmountRaw {
					return fmt.Errorf("post-repair active position %d replayed to %d != stored %d", p.ID, replayed, p.PrincipalAmountRaw)
				}
			}
		}
		if postOutcome.TotalPrincipalRaw != storedActiveSum || storedActiveSum != result.PostReplayPrincipalRaw {
			return fmt.Errorf("post-repair total principal mismatch: replayed=%d stored=%d expected=%d",
				postOutcome.TotalPrincipalRaw, storedActiveSum, result.PostReplayPrincipalRaw)
		}
		if err := invalidateEarningsCacheTx(ctx, tx, result.Scope); err != nil {
			return err
		}
		return nil
	})
}

// invalidateEarningsCacheTx deletes any derived cached earn_earnings_snapshots
// rows for the repaired vault so the next web read synchronously computes fresh
// earnings from the repaired ledger instead of serving a stale pre-fix cache.
func invalidateEarningsCacheTx(ctx context.Context, tx pgx.Tx, scope VaultScope) error {
	var reg *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('loyal_yield.earn_earnings_snapshots')::text`).Scan(&reg); err != nil {
		return fmt.Errorf("check earn_earnings_snapshots table: %w", err)
	}
	if reg == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM loyal_yield.earn_earnings_snapshots
		WHERE settings = $1 AND vault_index = $2 AND wallet_address = $3`,
		scope.Settings, scope.VaultIndex, scope.WalletAddress,
	); err != nil {
		return fmt.Errorf("invalidate earn_earnings_snapshots: %w", err)
	}
	return nil
}
