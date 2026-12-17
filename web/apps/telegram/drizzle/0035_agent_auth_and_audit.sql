CREATE TABLE "agent_oauth_clients" (
	"client_id" text PRIMARY KEY NOT NULL,
	"registration_kind" text NOT NULL,
	"client_name" text NOT NULL,
	"redirect_uris" jsonb NOT NULL,
	"token_endpoint_auth_method" text DEFAULT 'none' NOT NULL,
	"client_secret_hash_sha256" text,
	"metadata_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"metadata_fetched_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_oauth_clients_registration_kind_check" CHECK ("registration_kind" IN ('cimd', 'dcr', 'static')),
	CONSTRAINT "agent_oauth_clients_auth_method_check" CHECK ("token_endpoint_auth_method" IN ('none', 'client_secret_basic', 'client_secret_post'))
);
--> statement-breakpoint
CREATE TABLE "agent_grants" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"user_id" uuid,
	"wallet_address" text NOT NULL,
	"settings_pda" text DEFAULT '' NOT NULL,
	"client_id" text NOT NULL,
	"name" text NOT NULL,
	"assistant" text DEFAULT 'other' NOT NULL,
	"auth_kind" text NOT NULL,
	"scopes" jsonb DEFAULT '["read"]'::jsonb NOT NULL,
	"status" text DEFAULT 'active' NOT NULL,
	"guardrails_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"last_used_at" timestamp with time zone DEFAULT now() NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"revoked_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_grants_auth_kind_check" CHECK ("auth_kind" IN ('oauth', 'api_key', 'device_pair')),
	CONSTRAINT "agent_grants_status_check" CHECK ("status" IN ('active', 'paused', 'revoked'))
);
--> statement-breakpoint
ALTER TABLE "agent_grants" ADD CONSTRAINT "agent_grants_user_id_app_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."app_users"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "agent_grants_wallet_idx" ON "agent_grants" USING btree ("wallet_address");--> statement-breakpoint
CREATE INDEX "agent_grants_user_idx" ON "agent_grants" USING btree ("user_id");--> statement-breakpoint
CREATE INDEX "agent_grants_status_idx" ON "agent_grants" USING btree ("status");--> statement-breakpoint
CREATE TABLE "agent_oauth_codes" (
	"code_hash_sha256" text PRIMARY KEY NOT NULL,
	"grant_id" uuid NOT NULL,
	"client_id" text NOT NULL,
	"redirect_uri" text NOT NULL,
	"code_challenge" text NOT NULL,
	"resource" text NOT NULL,
	"scopes" jsonb NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"consumed_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
ALTER TABLE "agent_oauth_codes" ADD CONSTRAINT "agent_oauth_codes_grant_id_agent_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."agent_grants"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "agent_oauth_codes_grant_idx" ON "agent_oauth_codes" USING btree ("grant_id");--> statement-breakpoint
CREATE TABLE "agent_refresh_tokens" (
	"token_hash_sha256" text PRIMARY KEY NOT NULL,
	"grant_id" uuid NOT NULL,
	"family_id" uuid NOT NULL,
	"resource" text NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"rotated_at" timestamp with time zone,
	"revoked_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
ALTER TABLE "agent_refresh_tokens" ADD CONSTRAINT "agent_refresh_tokens_grant_id_agent_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."agent_grants"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "agent_refresh_tokens_grant_idx" ON "agent_refresh_tokens" USING btree ("grant_id");--> statement-breakpoint
CREATE INDEX "agent_refresh_tokens_family_idx" ON "agent_refresh_tokens" USING btree ("family_id");--> statement-breakpoint
CREATE TABLE "agent_api_keys" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"grant_id" uuid NOT NULL,
	"key_prefix" text NOT NULL,
	"key_hash_sha256" text NOT NULL,
	"last_used_at" timestamp with time zone DEFAULT now() NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"revoked_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
ALTER TABLE "agent_api_keys" ADD CONSTRAINT "agent_api_keys_grant_id_agent_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."agent_grants"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
CREATE UNIQUE INDEX "agent_api_keys_hash_uidx" ON "agent_api_keys" USING btree ("key_hash_sha256");--> statement-breakpoint
CREATE INDEX "agent_api_keys_grant_idx" ON "agent_api_keys" USING btree ("grant_id");--> statement-breakpoint
CREATE TABLE "agent_pairing_sessions" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"device_code_hash_sha256" text NOT NULL,
	"user_code" text NOT NULL,
	"agent_name" text NOT NULL,
	"requested_scopes" jsonb DEFAULT '["read"]'::jsonb NOT NULL,
	"status" text DEFAULT 'pending' NOT NULL,
	"grant_id" uuid,
	"approved_by_wallet" text,
	"expires_at" timestamp with time zone NOT NULL,
	"last_polled_at" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "agent_pairing_sessions_status_check" CHECK ("status" IN ('pending', 'approved', 'denied', 'consumed', 'expired'))
);
--> statement-breakpoint
ALTER TABLE "agent_pairing_sessions" ADD CONSTRAINT "agent_pairing_sessions_grant_id_agent_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."agent_grants"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
CREATE UNIQUE INDEX "agent_pairing_sessions_device_hash_uidx" ON "agent_pairing_sessions" USING btree ("device_code_hash_sha256");--> statement-breakpoint
CREATE UNIQUE INDEX "agent_pairing_sessions_user_code_uidx" ON "agent_pairing_sessions" USING btree ("user_code");--> statement-breakpoint
CREATE INDEX "agent_pairing_sessions_expires_idx" ON "agent_pairing_sessions" USING btree ("expires_at");--> statement-breakpoint
CREATE TABLE "agent_audit_events" (
	"id" uuid PRIMARY KEY DEFAULT gen_random_uuid() NOT NULL,
	"grant_id" uuid,
	"wallet_address" text NOT NULL,
	"assistant" text DEFAULT '' NOT NULL,
	"event_kind" text NOT NULL,
	"tool_name" text,
	"outcome" text NOT NULL,
	"detail_json" jsonb DEFAULT '{}'::jsonb NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
ALTER TABLE "agent_audit_events" ADD CONSTRAINT "agent_audit_events_grant_id_agent_grants_id_fk" FOREIGN KEY ("grant_id") REFERENCES "public"."agent_grants"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "agent_audit_events_wallet_created_idx" ON "agent_audit_events" USING btree ("wallet_address", "created_at");--> statement-breakpoint
CREATE INDEX "agent_audit_events_grant_created_idx" ON "agent_audit_events" USING btree ("grant_id", "created_at");
