package earn

import (
	"context"
	"os"
	"testing"
)

func TestEarnJobQueueKeepsVaultOrderAndReportsItsBacklog(t *testing.T) {
	pool := earnObserverTestPool(t)
	ctx := context.Background()
	for _, name := range []string{
		"0049_durable_earn_reconciliation_jobs",
		"0155_earn_reconciliation_jobs_order_index",
		"0156_earn_reconciliation_jobs_vault_order_index",
	} {
		sql, err := os.ReadFile("../../../../../migrations/yield/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	const consumer = "earn-test"
	app := &Application{store: NewStore(pool), consumer: consumer}
	add := func(key, vault string, slot int64, age string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
            INSERT INTO loyal_yield.earn_reconciliation_jobs
                (consumer_name, event_key, durable_slot, settings, vault_index, vault_pubkey, event_payload, vault_payload, next_attempt_at)
            VALUES ($1, $2, $3, $4, 1, $4, jsonb_build_object('signature', $2::text), '{}', now() - $5::text::interval)`,
			consumer, key, slot, vault, age); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(want string) *Job {
		t.Helper()
		job, err := app.store.ClaimJob(ctx, consumer, "worker", 60)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if job != nil {
			got = job.EventKey
		}
		if got != want {
			t.Fatalf("claimed %q, want %q", got, want)
		}
		return job
	}
	caughtUp := func(want bool) {
		t.Helper()
		got, err := app.caughtUp(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("caughtUp = %t, want %t", got, want)
		}
	}

	caughtUp(true)
	add("a-second", "vault-a", 20, "5 minutes")
	add("a-first", "vault-a", 10, "5 minutes")
	add("b-first", "vault-b", 15, "5 minutes")
	caughtUp(false)

	first := claim("a-first")
	claim("b-first")
	claim("")
	caughtUp(true)

	if err := app.store.RetryJob(ctx, first.ID, "worker", "later", 600); err != nil {
		t.Fatal(err)
	}
	claim("")
	if _, err := pool.Exec(ctx, `
        UPDATE loyal_yield.earn_reconciliation_jobs
        SET completed_at = now() WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	caughtUp(false)
	claim("a-second")

	add("c-fresh", "vault-c", 30, "1 second")
	caughtUp(true)
	claim("c-fresh")
}
