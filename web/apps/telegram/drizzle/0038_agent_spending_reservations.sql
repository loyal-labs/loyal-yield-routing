CREATE TABLE IF NOT EXISTS "agent_trusted_destinations" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"wallet_address" text NOT NULL,
	"settings_pda" text NOT NULL,
	"label" text NOT NULL,
	"address" text NOT NULL,
	"network" text DEFAULT 'solana' NOT NULL,
	"per_tx_cap_usd" integer NOT NULL,
	"daily_cap_usd" integer NOT NULL,
	"policy_pda" text,
	"status" text DEFAULT 'active' NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_trusted_destinations_caps_check" CHECK ("per_tx_cap_usd" > 0 AND "daily_cap_usd" >= "per_tx_cap_usd"),
	CONSTRAINT "agent_trusted_destinations_status_check" CHECK ("status" IN ('pending_signature', 'active', 'removed'))
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_trusted_destinations_wallet_status_idx" ON "agent_trusted_destinations" USING btree ("wallet_address","status","created_at");
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "agent_trusted_destinations_wallet_addr_active_uidx" ON "agent_trusted_destinations" USING btree ("wallet_address","address","network") WHERE "status" <> 'removed';
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "agent_spending_reservations" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"grant_id" uuid NOT NULL REFERENCES "agent_grants"("id") ON DELETE CASCADE,
	"wallet_address" text NOT NULL,
	"policy_pda" text NOT NULL,
	"policy_kind" text NOT NULL,
	"idempotency_key" text NOT NULL,
	"destination" text NOT NULL,
	"chain" text DEFAULT 'solana' NOT NULL,
	"amount_raw" bigint NOT NULL,
	"status" text DEFAULT 'reserved' NOT NULL,
	"tx_signature" text,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_spending_reservations_amount_check" CHECK ("amount_raw" > 0),
	CONSTRAINT "agent_spending_reservations_policy_kind_check" CHECK ("policy_kind" IN ('open_spending_cap', 'trusted_destinations')),
	CONSTRAINT "agent_spending_reservations_status_check" CHECK ("status" IN ('reserved', 'submitted', 'confirmed', 'uncertain', 'released', 'failed'))
);
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "agent_spending_reservations_grant_idemp_uidx" ON "agent_spending_reservations" USING btree ("grant_id","idempotency_key");
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_spending_reservations_wallet_policy_status_idx" ON "agent_spending_reservations" USING btree ("wallet_address","policy_pda","status","created_at");
