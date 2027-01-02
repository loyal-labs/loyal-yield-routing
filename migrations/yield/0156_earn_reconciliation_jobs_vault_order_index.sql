CREATE INDEX CONCURRENTLY IF NOT EXISTS earn_reconciliation_jobs_vault_order_idx
    ON loyal_yield.earn_reconciliation_jobs
        (consumer_name, settings, vault_index, vault_pubkey, durable_slot, id)
    WHERE completed_at IS NULL;
