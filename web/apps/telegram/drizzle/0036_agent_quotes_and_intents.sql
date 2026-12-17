CREATE TABLE IF NOT EXISTS "agent_quotes" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"grant_id" uuid NOT NULL REFERENCES "agent_grants"("id") ON DELETE CASCADE,
	"wallet_address" text NOT NULL,
	"settings_pda" text NOT NULL,
	"kind" text NOT NULL,
	"quote_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"consumed_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_quotes_kind_check" CHECK ("kind" IN ('withdraw', 'bridge', 'swap'))
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_quotes_grant_created_idx" ON "agent_quotes" ("grant_id", "created_at");
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_quotes_wallet_expires_idx" ON "agent_quotes" ("wallet_address", "expires_at");
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "agent_approval_intents" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"grant_id" uuid NOT NULL REFERENCES "agent_grants"("id") ON DELETE CASCADE,
	"wallet_address" text NOT NULL,
	"settings_pda" text NOT NULL,
	"assistant" text DEFAULT '' NOT NULL,
	"agent_name" text DEFAULT '' NOT NULL,
	"idempotency_key" text NOT NULL,
	"quote_id" uuid REFERENCES "agent_quotes"("id") ON DELETE SET NULL,
	"kind" text NOT NULL,
	"status" text DEFAULT 'awaiting_user_approval' NOT NULL,
	"action_title" text NOT NULL,
	"ai_summary_note" text DEFAULT '' NOT NULL,
	"metadata_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"wrapped_tx_base64" text DEFAULT '' NOT NULL,
	"sim_diff_json" jsonb DEFAULT '[]'::jsonb NOT NULL,
	"latest_sim_diff_json" jsonb,
	"simulation_drifted" boolean DEFAULT false NOT NULL,
	"verified_programs_json" jsonb DEFAULT '[]'::jsonb NOT NULL,
	"all_programs_verified" boolean DEFAULT false NOT NULL,
	"delivery_channels_json" jsonb DEFAULT '[]'::jsonb NOT NULL,
	"tx_signature" text,
	"failure_reason" text,
	"expires_at" timestamp with time zone NOT NULL,
	"decided_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_approval_intents_kind_check" CHECK ("kind" IN ('withdraw', 'bridge', 'swap', 'custom_tx')),
	CONSTRAINT "agent_approval_intents_status_check" CHECK ("status" IN ('awaiting_user_approval', 'approved', 'rejected', 'expired', 'submitted', 'completed', 'failed'))
);
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "agent_approval_intents_grant_idemp_idx" ON "agent_approval_intents" ("grant_id", "idempotency_key");
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_approval_intents_wallet_status_idx" ON "agent_approval_intents" ("wallet_address", "status", "created_at");
