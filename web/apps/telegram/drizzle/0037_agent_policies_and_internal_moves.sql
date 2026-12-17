CREATE TABLE IF NOT EXISTS "agent_squads_policies" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"wallet_address" text NOT NULL,
	"settings_pda" text NOT NULL,
	"policy_kind" text NOT NULL,
	"policy_pda" text NOT NULL,
	"policy_seed" bigint NOT NULL,
	"cosigner_pubkey" text NOT NULL,
	"kms_key_alias" text DEFAULT 'agent-cosigner-active' NOT NULL,
	"status" text DEFAULT 'pending_signature' NOT NULL,
	"config_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"create_tx_signature" text,
	"revoke_tx_signature" text,
	"expires_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	"revoked_at" timestamp with time zone,
	CONSTRAINT "agent_squads_policies_kind_check" CHECK ("policy_kind" IN ('internal_transfer', 'earn_max_voltr', 'open_spending_cap', 'trusted_destinations')),
	CONSTRAINT "agent_squads_policies_status_check" CHECK ("status" IN ('pending_signature', 'active', 'revoked'))
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_squads_policies_wallet_kind_idx" ON "agent_squads_policies" ("wallet_address", "policy_kind", "status");
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "agent_squads_policies_pda_uidx" ON "agent_squads_policies" ("policy_pda");
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "agent_internal_moves" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"grant_id" uuid NOT NULL REFERENCES "agent_grants"("id") ON DELETE CASCADE,
	"wallet_address" text NOT NULL,
	"settings_pda" text NOT NULL,
	"idempotency_key" text NOT NULL,
	"action" text NOT NULL,
	"from_vault" integer NOT NULL,
	"to_vault" integer NOT NULL,
	"amount_raw" bigint NOT NULL,
	"entry_fee_bps" integer DEFAULT 0 NOT NULL,
	"entry_fee_usd" text DEFAULT '0.00' NOT NULL,
	"break_even_days" integer DEFAULT 0 NOT NULL,
	"status" text DEFAULT 'reserved' NOT NULL,
	"tx_signature" text,
	"handoff_tx_signature" text,
	"refusal_code" text,
	"detail_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_internal_moves_action_check" CHECK ("action" IN ('move', 'claim_earn_max')),
	CONSTRAINT "agent_internal_moves_status_check" CHECK ("status" IN ('reserved', 'awaiting_earn_handoff', 'submitted', 'completed', 'failed', 'refused'))
);
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS "agent_internal_moves_grant_idemp_idx" ON "agent_internal_moves" ("grant_id", "idempotency_key");
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_internal_moves_wallet_created_idx" ON "agent_internal_moves" ("wallet_address", "created_at");
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS "agent_vault_exit_reservations" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"wallet_address" text NOT NULL,
	"settings_pda" text NOT NULL,
	"vault1_address" text NOT NULL,
	"move_id" uuid NOT NULL REFERENCES "agent_internal_moves"("id") ON DELETE CASCADE,
	"amount_raw" bigint NOT NULL,
	"target_vault" integer NOT NULL,
	"status" text DEFAULT 'active' NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_vault_exit_reservations_status_check" CHECK ("status" IN ('active', 'unwound', 'completed', 'released', 'expired'))
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS "agent_vault_exit_res_vault1_status_idx" ON "agent_vault_exit_reservations" ("vault1_address", "status", "expires_at");
