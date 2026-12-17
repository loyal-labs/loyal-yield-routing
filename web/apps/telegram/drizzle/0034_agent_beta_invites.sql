CREATE TABLE "agent_beta_invites" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"code_hash_sha256" text NOT NULL,
	"code_prefix" text NOT NULL,
	"label" text,
	"max_uses" integer DEFAULT 1 NOT NULL,
	"use_count" integer DEFAULT 0 NOT NULL,
	"expires_at" timestamp with time zone,
	"created_by" text NOT NULL,
	"disabled_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_beta_invites_max_uses_positive" CHECK ("max_uses" > 0),
	CONSTRAINT "agent_beta_invites_use_count_bounds" CHECK ("use_count" >= 0 AND "use_count" <= "max_uses")
);
--> statement-breakpoint
CREATE UNIQUE INDEX "agent_beta_invites_code_hash_uidx" ON "agent_beta_invites" USING btree ("code_hash_sha256");--> statement-breakpoint
CREATE INDEX "agent_beta_invites_created_at_idx" ON "agent_beta_invites" USING btree ("created_at");--> statement-breakpoint
CREATE TABLE "agent_beta_access" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"user_id" uuid,
	"wallet_address" text NOT NULL,
	"settings_pda" text DEFAULT '' NOT NULL,
	"invite_id" uuid,
	"invited_by_user_id" uuid,
	"invite_quota" integer DEFAULT 0 NOT NULL,
	"note" text,
	"granted_at" timestamp with time zone DEFAULT now() NOT NULL,
	"revoked_at" timestamp with time zone,
	CONSTRAINT "agent_beta_access_invite_quota_nonnegative" CHECK ("invite_quota" >= 0)
);
--> statement-breakpoint
ALTER TABLE "agent_beta_access" ADD CONSTRAINT "agent_beta_access_user_id_app_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."app_users"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "agent_beta_access" ADD CONSTRAINT "agent_beta_access_invite_id_agent_beta_invites_id_fk" FOREIGN KEY ("invite_id") REFERENCES "public"."agent_beta_invites"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "agent_beta_access" ADD CONSTRAINT "agent_beta_access_invited_by_user_id_app_users_id_fk" FOREIGN KEY ("invited_by_user_id") REFERENCES "public"."app_users"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
CREATE UNIQUE INDEX "agent_beta_access_wallet_uidx" ON "agent_beta_access" USING btree ("wallet_address");--> statement-breakpoint
CREATE UNIQUE INDEX "agent_beta_access_user_uidx" ON "agent_beta_access" USING btree ("user_id") WHERE "user_id" IS NOT NULL;--> statement-breakpoint
CREATE INDEX "agent_beta_access_invite_idx" ON "agent_beta_access" USING btree ("invite_id");--> statement-breakpoint
CREATE TABLE "agent_beta_waitlist" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"user_id" uuid,
	"wallet_address" text NOT NULL,
	"email" text,
	"preferred_assistant" text,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
ALTER TABLE "agent_beta_waitlist" ADD CONSTRAINT "agent_beta_waitlist_user_id_app_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."app_users"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
CREATE UNIQUE INDEX "agent_beta_waitlist_wallet_uidx" ON "agent_beta_waitlist" USING btree ("wallet_address");--> statement-breakpoint
CREATE INDEX "agent_beta_waitlist_created_at_idx" ON "agent_beta_waitlist" USING btree ("created_at");
