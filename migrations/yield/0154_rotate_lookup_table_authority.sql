-- Freeze untransferable legacy Address Lookup Tables whose on-chain authority
-- or payer is a compromised and permanently retired key (62JLk / BAqg).
--
-- Solana ALTs cannot transfer authority to a new key, and the 179 existing
-- active tables are still referenced read-only by live routes. This migration:
--   1. Adds an explicit frozen_retired_authority flag on route_lookup_tables.
--   2. Freezes all existing 62JLk/BAqg lookup tables (disabling new
--      allocations and cancelling unsigned mutation operations) while keeping
--      already-usable active tables readable for existing routes.
--   3. Installs database triggers so neither loyal-retail nor any operator
--      script can create new 62JLk/BAqg tables, re-enable allocations on
--      frozen tables, or queue unsigned extend/deactivate/close mutations on
--      them.

ALTER TABLE loyal_yield.route_lookup_tables
    ADD COLUMN IF NOT EXISTS frozen_retired_authority BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS route_lookup_tables_frozen_retired_authority_idx
    ON loyal_yield.route_lookup_tables (cluster, id)
    WHERE frozen_retired_authority = TRUE;

-- 1. Freeze v2 reusable lookup-table rows (family_id IS NOT NULL) owned or paid
--    by the retired compromised keys. Already-active usable tables keep
--    desired_state='active', status='usable', durable=TRUE, and
--    deactivated_slot IS NULL so read-only route resolution continues unbroken.
--    Tables still stuck in preparing/warming can never be created/extended by
--    the retired key, so move them to failed.
UPDATE loyal_yield.route_lookup_tables
SET accepting_allocations = FALSE,
    frozen_retired_authority = TRUE,
    desired_state = CASE
        WHEN desired_state IN ('preparing', 'warming') THEN 'failed'
        ELSE desired_state
    END,
    status = CASE
        WHEN desired_state IN ('preparing', 'warming') THEN 'failed'
        ELSE status
    END,
    notes = CASE
        WHEN notes IS NULL OR btrim(notes) = '' THEN
            'frozen: retired compromised ALT authority (62JLk/BAqg); read-only only'
        WHEN position('frozen: retired compromised ALT authority' IN notes) > 0 THEN
            notes
        ELSE
            notes || '; frozen: retired compromised ALT authority (62JLk/BAqg); read-only only'
    END,
    updated_at = now()
WHERE family_id IS NOT NULL
  AND (
      authority IN (
          '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
          'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
      )
      OR payer IN (
          '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
          'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
      )
  )
  AND (
      frozen_retired_authority = FALSE
      OR accepting_allocations = TRUE
      OR desired_state IN ('preparing', 'warming')
  );

-- 2. Freeze legacy exact-route lookup-table rows (family_id IS NULL) without
--    touching v2-only columns (accepting_allocations/desired_state must stay
--    NULL per route_lookup_tables_v2_metadata_check).
UPDATE loyal_yield.route_lookup_tables
SET frozen_retired_authority = TRUE,
    notes = CASE
        WHEN notes IS NULL OR btrim(notes) = '' THEN
            'frozen: retired compromised ALT authority (62JLk/BAqg); read-only only'
        WHEN position('frozen: retired compromised ALT authority' IN notes) > 0 THEN
            notes
        ELSE
            notes || '; frozen: retired compromised ALT authority (62JLk/BAqg); read-only only'
    END,
    updated_at = now()
WHERE family_id IS NULL
  AND (
      authority IN (
          '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
          'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
      )
      OR payer IN (
          '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
          'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
      )
  )
  AND frozen_retired_authority = FALSE;

-- 3. Cancel any unsigned non-terminal mutation operations targeting frozen or
--    retired-authority lookup tables so loyal-retail never attempts to extend,
--    deactivate, or close them.
UPDATE loyal_yield.lookup_table_operations op
SET operation_state = 'cancelled',
    lease_owner = NULL,
    lease_expires_at = NULL,
    next_attempt_at = NULL,
    error_code = 'retired_compromised_authority',
    error_detail = 'frozen retired compromised lookup table authority (62JLk/BAqg)',
    updated_at = now()
FROM loyal_yield.route_lookup_tables rt
WHERE op.route_lookup_table_id = rt.id
  AND (
      rt.frozen_retired_authority = TRUE
      OR rt.authority IN (
          '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
          'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
      )
      OR rt.payer IN (
          '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
          'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
      )
  )
  AND op.operation_kind IN ('create', 'extend', 'rollover', 'deactivate', 'close')
  AND op.operation_state NOT IN ('complete', 'permanent_failure', 'cancelled')
  AND op.transaction_signature IS NULL
  AND op.message_hash IS NULL
  AND op.recent_blockhash IS NULL
  AND op.last_valid_block_height IS NULL;

-- 4. Guard route_lookup_tables against new retired-authority rows or unfreezing
--    / re-enabling allocations on frozen rows.
CREATE OR REPLACE FUNCTION loyal_yield.guard_retired_lookup_table_authority()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    retired_authority BOOLEAN;
BEGIN
    retired_authority := NEW.authority IN (
        '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
        'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
    ) OR NEW.payer IN (
        '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
        'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
    );

    IF TG_OP = 'INSERT' AND retired_authority THEN
        RAISE EXCEPTION 'retired compromised lookup table authority (62JLk/BAqg) cannot create new lookup tables';
    END IF;

    IF TG_OP = 'UPDATE' AND (OLD.frozen_retired_authority OR retired_authority) THEN
        IF NOT NEW.frozen_retired_authority THEN
            RAISE EXCEPTION 'frozen retired compromised lookup table cannot be unfrozen';
        END IF;
        IF NEW.accepting_allocations IS TRUE THEN
            RAISE EXCEPTION 'frozen retired compromised lookup table cannot accept new allocations';
        END IF;
    END IF;

    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS route_lookup_tables_freeze_retired_authority
    ON loyal_yield.route_lookup_tables;
CREATE TRIGGER route_lookup_tables_freeze_retired_authority
    BEFORE INSERT OR UPDATE ON loyal_yield.route_lookup_tables
    FOR EACH ROW
    EXECUTE FUNCTION loyal_yield.guard_retired_lookup_table_authority();

-- 5. Guard lookup_table_operations against queuing, leasing, or signing new
--    mutation operations on frozen or retired-authority tables/families, while
--    allowing in-flight signed operations to reconcile, archive expired
--    attempts, and transition cleanly into terminal states (complete,
--    permanent_failure, cancelled).
CREATE OR REPLACE FUNCTION loyal_yield.guard_lookup_operation_retired_authority()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    is_mutation BOOLEAN;
    is_retired_table BOOLEAN := FALSE;
    is_retired_family BOOLEAN := FALSE;
    old_was_signed BOOLEAN := FALSE;
    new_is_terminal BOOLEAN;
    new_is_signed BOOLEAN;
    same_signed_attempt BOOLEAN := FALSE;
BEGIN
    is_mutation := NEW.operation_kind IN ('create', 'extend', 'rollover', 'deactivate', 'close');
    IF NOT is_mutation THEN
        RETURN NEW;
    END IF;

    IF NEW.route_lookup_table_id IS NOT NULL THEN
        SELECT EXISTS (
            SELECT 1
            FROM loyal_yield.route_lookup_tables rt
            WHERE rt.id = NEW.route_lookup_table_id
              AND (
                  rt.frozen_retired_authority = TRUE
                  OR rt.authority IN (
                      '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
                      'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
                  )
                  OR rt.payer IN (
                      '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
                      'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
                  )
              )
        ) INTO is_retired_table;
    END IF;

    SELECT EXISTS (
        SELECT 1
        FROM loyal_yield.lookup_table_families f
        WHERE f.id = NEW.family_id
          AND (
              f.provisioning_authority IN (
                  '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
                  'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
              )
              OR f.payer IN (
                  '62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5',
                  'BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ'
              )
          )
    ) INTO is_retired_family;

    IF NOT is_retired_table AND NOT is_retired_family THEN
        RETURN NEW;
    END IF;

    new_is_terminal := NEW.operation_state IN ('complete', 'permanent_failure', 'cancelled');

    IF TG_OP = 'INSERT' THEN
        IF new_is_terminal THEN
            RETURN NEW;
        END IF;
        IF is_retired_table THEN
            RAISE EXCEPTION 'retired compromised lookup table authority cannot accept new mutation operations';
        END IF;
        RAISE EXCEPTION 'lookup table family still configured with retired compromised authority cannot accept new mutation operations';
    END IF;

    old_was_signed := OLD.transaction_signature IS NOT NULL
        OR OLD.message_hash IS NOT NULL
        OR OLD.recent_blockhash IS NOT NULL
        OR OLD.last_valid_block_height IS NOT NULL;
    new_is_signed := NEW.transaction_signature IS NOT NULL
        OR NEW.message_hash IS NOT NULL
        OR NEW.recent_blockhash IS NOT NULL
        OR NEW.last_valid_block_height IS NOT NULL;

    -- Allow transitions into terminal cleanup/expiry/cancellation states,
    -- including clearing signature fields and archiving attempt_history.
    IF new_is_terminal THEN
        RETURN NEW;
    END IF;

    -- When an existing signed operation expires without landing and clears its
    -- signature to archive the attempt, promote it directly to terminal
    -- 'cancelled' so it never re-enters an unsigned retryable state.
    IF old_was_signed
       AND OLD.operation_state NOT IN ('complete', 'permanent_failure', 'cancelled')
       AND NOT new_is_signed
       AND NEW.operation_state = 'retry_wait'
    THEN
        NEW.operation_state := 'cancelled';
        NEW.next_attempt_at := NULL;
        NEW.lease_owner := NULL;
        NEW.lease_expires_at := NULL;
        RETURN NEW;
    END IF;

    -- Allow in-place reconciliation progress on an already-signed non-terminal
    -- attempt with the same signature/message hash.
    same_signed_attempt := old_was_signed
        AND OLD.operation_state NOT IN ('complete', 'permanent_failure', 'cancelled')
        AND NEW.transaction_signature IS NOT NULL
        AND NEW.transaction_signature IS NOT DISTINCT FROM OLD.transaction_signature
        AND NEW.message_hash IS NOT DISTINCT FROM OLD.message_hash
        AND NEW.operation_state IN ('signed', 'submitted', 'confirmed', 'finalized', 'reconciled', 'needs_reconcile');

    IF same_signed_attempt THEN
        RETURN NEW;
    END IF;

    IF is_retired_table THEN
        RAISE EXCEPTION 'retired compromised lookup table authority cannot accept new mutation operations';
    END IF;
    RAISE EXCEPTION 'lookup table family still configured with retired compromised authority cannot accept new mutation operations';
END;
$$;

DROP TRIGGER IF EXISTS lookup_table_operations_block_retired_authority
    ON loyal_yield.lookup_table_operations;
CREATE TRIGGER lookup_table_operations_block_retired_authority
    BEFORE INSERT OR UPDATE ON loyal_yield.lookup_table_operations
    FOR EACH ROW
    EXECUTE FUNCTION loyal_yield.guard_lookup_operation_retired_authority();
