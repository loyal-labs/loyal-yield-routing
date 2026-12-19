# External AI Agent Access — AWS KMS Co-Signer, Deployment & Ops Runbook

## 1. AWS KMS Ed25519 Co-Signer Provisioning (`us-east-1`, Account `026852303320`)

The Agent Co-Signer key is **strictly isolated** from Loyal's yield-routing `PolicySigner`. It is bounded on-chain by per-user Squads Smart Account policies (`Policy A` InternalFundTransfer `[0,1,2]` USDC, `Policy B` Vault 2 Voltr ProgramInteraction, and optional `Policy C1/C2` Vault 0 SpendingLimit).

### Create Active & Next Rotation Keys

```bash
aws kms create-key \
  --profile loyal-team \
  --region us-east-1 \
  --key-spec ECC_NIST_EDWARDS25519 \
  --key-usage SIGN_VERIFY \
  --description "Loyal External AI Agent Co-Signer (active)"

aws kms create-alias \
  --profile loyal-team \
  --region us-east-1 \
  --alias-name alias/agent-cosigner-active \
  --target-key-id <ACTIVE_KEY_ID>

aws kms create-key \
  --profile loyal-team \
  --region us-east-1 \
  --key-spec ECC_NIST_EDWARDS25519 \
  --key-usage SIGN_VERIFY \
  --description "Loyal External AI Agent Co-Signer (next rotation standby)"

aws kms create-alias \
  --profile loyal-team \
  --region us-east-1 \
  --alias-name alias/agent-cosigner-next \
  --target-key-id <NEXT_KEY_ID>
```

### Narrow IAM Policy (Attach ONLY to Dedicated Private EC2 Agent Co-Signer Role)

Grant `kms:Sign` on `<ACTIVE_KEY_ID>` **ONLY** — never include `<NEXT_KEY_ID>` in `kms:Sign` while it is in standby. Only promote `<NEXT_KEY_ID>` into `kms:Sign` during an approved key-rotation change, and bind every KMS call to the private VPC Interface Endpoint via `aws:SourceVpce`.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "LoyalAgentCoSignerGetPublicKey",
      "Effect": "Allow",
      "Action": [
        "kms:GetPublicKey"
      ],
      "Resource": [
        "arn:aws:kms:us-east-1:026852303320:key/<ACTIVE_KEY_ID>",
        "arn:aws:kms:us-east-1:026852303320:key/<NEXT_KEY_ID>"
      ],
      "Condition": {
        "StringEquals": {
          "aws:SourceVpce": "vpce-<KMS_VPCE_ID>"
        }
      }
    },
    {
      "Sid": "LoyalAgentCoSignerSignActiveOnly",
      "Effect": "Allow",
      "Action": [
        "kms:Sign"
      ],
      "Resource": [
        "arn:aws:kms:us-east-1:026852303320:key/<ACTIVE_KEY_ID>"
      ],
      "Condition": {
        "StringEquals": {
          "kms:SigningAlgorithm": "ED25519_SHA_512",
          "aws:SourceVpce": "vpce-<KMS_VPCE_ID>"
        }
      }
    }
  ]
}
```

### Dedicated Private EC2 Placement & CloudTrail KMS Alarms

- **Dedicated Private EC2 Placement:** Run `loyal-agent-mcp.service` on a dedicated private EC2 instance in an isolated private subnet (never co-located on public-facing application hosts or shared worker boxes). Route all KMS traffic over a private AWS KMS Interface VPC Endpoint (`vpce-<KMS_VPCE_ID>`) enforced by the `aws:SourceVpce` IAM and KMS key-policy condition. Disable public SSH; administer via AWS Systems Manager Session Manager only, and bind `loyal-agent-mcp.service` strictly to `127.0.0.1:10085` behind the local TLS/reverse-proxy loopback listener (non-loopback `CF-Connecting-IP` / `X-Forwarded-For` headers are ignored by `clientIP`).
- **CloudTrail KMS Data-Event Alarms:** Enable CloudTrail data events on both `<ACTIVE_KEY_ID>` and `<NEXT_KEY_ID>` and wire EventBridge / CloudWatch alarms to page on-call immediately for:
  1. Any `kms:Sign` event targeting `<NEXT_KEY_ID>` while in standby.
  2. Any `kms:Sign` or `kms:GetPublicKey` call whose `vpcEndpointId` does not match `vpce-<KMS_VPCE_ID>` or whose caller ARN is not the dedicated private EC2 Agent Co-Signer instance role.
  3. Any `kms:Sign` `AccessDenied` spike (> 3 events in 5 minutes) or anomalous signing burst (> 30 `kms:Sign` calls in 5 minutes).
  4. Any control-plane mutation on either key (`kms:PutKeyPolicy`, `kms:UpdateAlias`, `kms:ScheduleKeyDeletion`, `kms:DisableKey`, `kms:EnableKey`).

## 2. Database Migrations & Grants

Apply migrations in order against App DB (`WEB_APP_DATABASE_URL`):
1. `0034_agent_beta_invites.sql` (`AgentBetaGrants`)
2. `0035_agent_auth_and_audit.sql` (`AgentAuthGrants`)
3. `0036_agent_quotes_and_intents.sql` (`AgentIntentGrants`)
4. `0037_agent_policies_and_internal_moves.sql` (`AgentPolicyGrants`)
5. `0038_agent_spending_reservations.sql` (`AgentSpendingGrants`)

## 3. Service Deployment (Dedicated Private EC2) & Cloudflare DNS

- Host placement: dedicated private EC2 instance in an isolated private subnet (never on `loyal-main`), reaching AWS KMS strictly via VPC Interface Endpoint `vpce-<KMS_VPCE_ID>`.
- Systemd unit: `loyal-agent-mcp.service` (`127.0.0.1:10085`, Prometheus metrics `127.0.0.1:9109`).
- Encrypted systemd credentials (`CREDENTIALS_DIRECTORY`):
  - `AGENT_MCP_TOKEN_SECRET` (32+ random bytes; signs 15m MCP HS256 JWTs)
  - `WEB_APP_DATABASE_URL`, `WEB_YIELD_DATABASE_URL`, `WEB_SOLANA_RPC_URL`
  - Optional: `RELAY_API_KEY`, `JUPITER_API_KEY`, `ONESIGNAL_REST_API_KEY`, `RESEND_API_KEY`
- Environment variables:
  - `AGENT_BETA_GATE_MODE=invite_only` (flip to `open` for GA)
  - `AGENT_KMS_REGION=us-east-1`
  - `AGENT_KMS_KEY_ID=alias/agent-cosigner-active` (on `loyal-agent-mcp.service` ONLY — `loyal-web.service` receives only the public key via `AGENT_COSIGNER_PUBKEY` and never links AWS KMS signing code or `AGENT_MCP_TOKEN_SECRET`)
  - `AGENT_MCP_ISSUER_URL=https://mcp.askloyal.com`
  - `AGENT_MCP_RESOURCE_URL=https://mcp.askloyal.com/mcp`
  - `AGENT_MCP_APP_ORIGIN=https://app.askloyal.com`
- Cloudflare DNS (`~/.local/bin/loyal-cf`): route `mcp.askloyal.com` through the private ingress/reverse-proxy terminating TLS and forwarding over loopback (`127.0.0.1`) to `127.0.0.1:10085` (only loopback peers are trusted for `CF-Connecting-IP` / `X-Forwarded-For`).

## 4. Monitoring & Anomaly Alerts (Prometheus `127.0.0.1:9109`)

| Metric | Alert Threshold | Meaning / Action |
|---|---|---|
| `loyal_agent_kms_sign_errors_total` | > 3 in 5m | IAM / KMS throttling or key corruption — inspect CloudTrail & halt autonomous execution |
| `loyal_agent_kms_sign_duration_seconds` | p95 > 1.5s | KMS latency degradation |
| `loyal_agent_tx_filter_blocked_total` | > 5 / user / 15m | Possible prompt-injection attack against connected assistant — notify user & consider pausing grant |
| `loyal_agent_guardrail_refusals_total` | > 5 / user / 15m | Repeated fee-cap / cooldown / daily-cap violations |
| `loyal_agent_spending_cap_exhausted_total` | >= 2 / user / 24h | Rapid open-cap burn — verify user intended activity |
| `loyal_agent_mcp_requests_total{outcome="error"}` | > 5% over 5m | Upstream RPC, Relay, or Jupiter degradation |

## 5. Emergency Kill-Switch & Key Rotation Drills

### Global Pause / Kill-Switch (< 1 second)
- **Single user:** Click **Pause all** in `/app/agents` (`POST /api/agent/grants/pause-all`) — immediately blocks all MCP tool calls and co-signing. For trustless on-chain revocation without relying on Loyal's servers, click **Revoke Smart Account policy on-chain** (`PolicyRemove`).
- **Platform-wide emergency halt:** Remove `AGENT_KMS_KEY_ID` (or deny `kms:Sign` on the KMS key policy) and restart `loyal-agent-mcp.service`. Read tools and user-signed Approval Screen flows continue operating with zero autonomous signing risk.

### Zero-Downtime Co-Signer Rotation (`active` -> `next`)
1. During the approved rotation window only, extend `LoyalAgentCoSignerSignActiveOnly` (with `aws:SourceVpce`) to include `<NEXT_KEY_ID>` and point new policy creation (`AGENT_KMS_KEY_ID`) to `alias/agent-cosigner-next` while keeping `alias/agent-cosigner-active` active for existing policies.
2. Prompt active beta users (or migrate on next 30-day policy renewal) to rotate their Squads policies to the `next` public key.
3. Once zero active rows in `agent_squads_policies` reference the old key, promote `next` -> `active`, remove the retired key from `kms:Sign` (and create a fresh standby `next` key with `kms:GetPublicKey` only), and schedule deletion of the retired KMS key (30-day waiting period).

### Private Beta to GA Cutover
1. Verify zero pending anomaly alerts and healthy KMS / RPC / Push / Email telemetry.
2. Set `AGENT_BETA_GATE_MODE=open` on both `loyal-web.service` and `loyal-agent-mcp.service` and reload.
3. Verify `GET https://app.askloyal.com/api/agent/beta/status` returns `{"admitted":true,"gateMode":"open"}`.
