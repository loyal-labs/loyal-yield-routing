-- Backfill publication_scope='complete_product_vault' onto historical
-- earn_laserstream_direct snapshots written by the Go observer before it
-- stamped publication_scope and idle_vault_liquidity_amount_raw.
--
-- Every earn_laserstream_direct snapshot reads all obligations, reserves, and
-- idle token accounts for its vault in one RPC batch. Leaving publication_scope
-- unset hid post-sweep deposits/withdrawals from loadCompleteEarningsVaultSnapshots
-- and caused settlementsQ to reject closeEmptyVaultPositions settlements.
--
-- Updating context->'publication_scope' triggers loyal_yield.bump_earn_history_day()
-- (0115_earn_history_day_revisions), invalidating stale earnings checkpoints.
--
-- Performance: vault_position_snapshots holds ~50M historical sweep rows.
-- Locating the latest fleet_position_sweep id via backward PK scan and using
-- constant-bound EXECUTE avoids scanning historical sweep rows while still
-- covering fresh/test databases (where cutoff_id resolves to 0).
SET LOCAL lock_timeout = '5s';

DO $$
DECLARE
    cutoff_id BIGINT;
BEGIN
    SELECT COALESCE(
        (SELECT id
         FROM loyal_yield.vault_position_snapshots
         WHERE context->>'kind' = 'fleet_position_sweep'
         ORDER BY id DESC
         LIMIT 1),
        0
    ) INTO cutoff_id;

    -- 1. All earn_laserstream_direct snapshots written after fleet_position_sweep
    --    stopped (or all rows on databases without fleet_position_sweep history).
    EXECUTE format($sql$
        UPDATE loyal_yield.vault_position_snapshots AS s
        SET context = CASE
            WHEN COALESCE((s.context->>'vault_empty')::boolean, false) THEN
                s.context || jsonb_build_object(
                    'publication_scope', 'complete_product_vault',
                    'idle_vault_liquidity_amount_raw', '0'
                )
            ELSE
                s.context || jsonb_build_object(
                    'publication_scope', 'complete_product_vault'
                ) || COALESCE(
                    (SELECT jsonb_build_object(
                         'idle_vault_liquidity_amount_raw',
                         COALESCE(SUM(i.amount_raw), 0)::text
                     )
                     FROM loyal_yield.vault_idle_token_balances_current AS i
                     WHERE i.vault_id = s.vault_id
                       AND i.observed_slot = s.observed_slot
                     HAVING COUNT(*) > 0),
                    '{}'::jsonb
                )
        END
        WHERE s.id > %s
          AND s.context->>'kind' = 'earn_laserstream_direct'
          AND s.context->>'publication_scope' IS NULL
    $sql$, cutoff_id);

    -- 2. Any older earn_laserstream_direct snapshot still marked is_current
    --    (uses vault_position_snapshots_one_current_idx).
    UPDATE loyal_yield.vault_position_snapshots AS s
    SET context = CASE
        WHEN COALESCE((s.context->>'vault_empty')::boolean, false) THEN
            s.context || jsonb_build_object(
                'publication_scope', 'complete_product_vault',
                'idle_vault_liquidity_amount_raw', '0'
            )
        ELSE
            s.context || jsonb_build_object(
                'publication_scope', 'complete_product_vault'
            ) || COALESCE(
                (SELECT jsonb_build_object(
                     'idle_vault_liquidity_amount_raw',
                     COALESCE(SUM(i.amount_raw), 0)::text
                 )
                 FROM loyal_yield.vault_idle_token_balances_current AS i
                 WHERE i.vault_id = s.vault_id
                   AND i.observed_slot = s.observed_slot
                 HAVING COUNT(*) > 0),
                '{}'::jsonb
            )
    END
    WHERE s.is_current
      AND s.context->>'kind' = 'earn_laserstream_direct'
      AND s.context->>'publication_scope' IS NULL;

    -- 3. Any older earn_laserstream_direct snapshot referenced by a zero-holding
    --    settlement reconciliation event (closeEmptyVaultPositions).
    IF to_regclass('loyal_yield.user_yield_position_holding_events') IS NOT NULL THEN
        UPDATE loyal_yield.vault_position_snapshots AS s
        SET context = CASE
            WHEN COALESCE((s.context->>'vault_empty')::boolean, false) THEN
                s.context || jsonb_build_object(
                    'publication_scope', 'complete_product_vault',
                    'idle_vault_liquidity_amount_raw', '0'
                )
            ELSE
                s.context || jsonb_build_object(
                    'publication_scope', 'complete_product_vault'
                )
        END
        WHERE s.id IN (
            SELECT DISTINCT h.source_snapshot_id
            FROM loyal_yield.user_yield_position_holding_events AS h
            WHERE h.event_type = 'snapshot_reconciled'
              AND h.amount_raw = 0
              AND h.principal_delta_raw IS NOT NULL
              AND h.source_signature IS NULL
              AND h.source_snapshot_id IS NOT NULL
        )
          AND s.context->>'kind' = 'earn_laserstream_direct'
          AND s.context->>'publication_scope' IS NULL;
    END IF;
END $$;
