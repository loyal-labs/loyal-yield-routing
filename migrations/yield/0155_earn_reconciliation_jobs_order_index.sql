CREATE INDEX CONCURRENTLY IF NOT EXISTS earn_reconciliation_jobs_order_idx
    ON loyal_yield.earn_reconciliation_jobs (consumer_name, durable_slot, id)
    WHERE completed_at IS NULL;
