---
name: verify-loyal-host
description: Deterministic, read-only host and AWS security verification for Loyal EC2 boxes (`loyal-main` and `loyal-agent-mcp`). Use after host rebuilds, IAM/KMS changes, S3 backup hardening, or production cutovers to emit a JSON proof receipt and triage any failure.
---

# Verify Loyal Host (`scripts/verify-loyal-host.sh`)

Read-only verifier that checks AWS network/IAM/KMS/S3 posture, SSM host health, Cloudflare edge gating, old-credential rejection, and CloudWatch Logs (`loyal-audit`) cleanliness. Never mutates state and never prints secret values.

## When to Run

- After running `deploy/aws/box.sh`, `deploy/aws/backup.sh`, or `deploy/aws/cloudtrail-alarms.sh`.
- After host rebuilds, KMS key rotation/revocation, or Cloudflare Access changes.
- Before declaring a recovery or production cutover done.

## Usage

```bash
# Verify loyal-main with an authenticated AWS session and optional old-credential probes
scripts/verify-loyal-host.sh \
  --host loyal-main \
  --profile loyal-team \
  --since-utc 2026-12-18T00:00:00Z \
  --old-jwt-file /tmp/revoked.jwt \
  --old-admin-pass-file /tmp/old-admin.pass

# Verify private MCP signer box
scripts/verify-loyal-host.sh --host loyal-agent-mcp --profile loyal-team
```

Flags:
- `--host <loyal-main|loyal-agent-mcp>` (required)
- `--profile <aws-profile>` (defaults to `LOYAL_AWS_PROFILE` / `AWS_PROFILE` / `loyal-team`)
- `--region <aws-region>` (default `AWS_REGION` / `us-east-1`)
- `--since-utc <ISO8601>` (default 24h ago UTC)
- `--log-group <name>` (default `LOYAL_AUDIT_LOG_GROUP` / `loyal-audit`)
- `--kms-vpce-id <vpce-id>` (optional; defaults to `LOYAL_KMS_VPCE_ID`, otherwise accepts any `vpce-*`)
- `--old-jwt-file <path>` (optional; sent via `curl -K -` stdin as `Cookie: loyal_wallet_session=<jwt>`, never logged)
- `--old-admin-pass-file <path>` (optional; sent over `team.sh ssh` stdin to `POST /auth/login` on the `loyal-main` loopback, because Cloudflare Access answers the public address first; never logged; needs `LOYAL_SSH_PUBKEY` when `~/.ssh/id_ed25519.pub` is missing)
- `--admin-user <user>` (optional; defaults to `admin`)

Offline test hooks: `VERIFY_AWS_BIN`, `VERIFY_TEAM_SH`, `VERIFY_CURL_BIN` (`python3 -m unittest scripts/verify_loyal_host_test.py`).

## JSON Receipt Schema

Stdout is always a single JSON object; exit code is `0` only when `verdict` is `"PASS"` (`1` on `"FAIL"`, `2` on invalid CLI arguments):

```json
{
  "verdict": "PASS",
  "host": "loyal-main",
  "profile": "loyal-team",
  "region": "us-east-1",
  "log_group": "loyal-audit",
  "since_utc": "2026-12-18T00:00:00Z",
  "checks": [
    {"name": "sg_no_public_ssh", "status": "PASS", "detail": "..."},
    {"name": "iam_least_privilege", "status": "PASS", "detail": "..."},
    {"name": "s3_backup_object_lock", "status": "PASS", "detail": "..."},
    {"name": "host_health", "status": "PASS", "detail": "..."},
    {"name": "edge_access", "status": "PASS", "detail": "..."},
    {"name": "negative_old_creds", "status": "PASS", "detail": "..."},
    {"name": "cloudtrail_clean", "status": "PASS", "detail": "..."}
  ]
}
```

Invalid CLI arguments (unknown flag, missing flag value, invalid `--host`, invalid `--since-utc`, etc.) emit:

```json
{
  "verdict": "FAIL",
  "error": "..."
}
```

## Failure Triage

| Check | What Failed | Where to Fix |
|---|---|---|
| `sg_no_public_ssh` | `tcp/22` open to `0.0.0.0/0` or `::/0`, or `loyal-agent-mcp` has a public IP / inbound SG rule | Check `deploy/aws/boxes/*.conf` (`SSH_OPEN=false`, `PUBLIC_IP=false`), revoke extra SG rules in AWS, re-run `deploy/aws/box.sh` |
| `iam_least_privilege` | EC2 `IamInstanceProfile` missing; `loyal-main` role has `s3:Delete*` or `kms:*`; `loyal-agent-mcp` role (`loyal-agent-mcp-ssm`) has wildcard `kms:*`, `next` KMS key, `s3:*`, or missing exact `kms:Sign` on active key ARN; old KMS signing key still `Enabled` | Run `deploy/aws/backup.sh loyal-main`, tighten `loyal-agent-mcp-ssm` inline policy to exact `kms:Sign` / `kms:GetPublicKey` on `alias/agent-cosigner-active` key ARN only, disable/schedule deletion on old KMS keys |
| `s3_backup_object_lock` | `loyal-pgbackrest-v2-026852303320` missing versioning, public access block, Object Lock, or `DefaultRetention` (`GOVERNANCE`/`COMPLIANCE`, `Days >= 1`) | Re-run `deploy/aws/backup.sh loyal-main` and inspect bucket settings |
| `host_health` | `PermitRootLogin != no`, failed systemd unit, `.a347`/`.owner` stale Neon file, `/var/lib/loyal-db-health/latest.json` missing/`!= PASS`/stale, core app unit inactive or loopback `/readyz`/`/healthz` != `200`, or `loyal-agent-mcp` `10085/readyz` != `200` / `cloudflared` inactive | Inspect via `deploy/aws/team.sh --box <host> run '<cmd>'`; fix sshd config, remove stale Neon creds, or debug failing unit |
| `edge_access` | `https://observability.askloyal.com` returned `200` (not `302`/`403` CF Access gate), or `https://mcp.askloyal.com/readyz` != `200` on `loyal-agent-mcp` | Restore Cloudflare Access policy on `observability.askloyal.com`; check `loyal-agent-mcp.service` and Caddy/tunnel route |
| `negative_old_creds` | Old `loyal_wallet_session` JWT did not return `401`/`403`, or old admin password failed to redirect to `/login?error=invalid` / emitted `Set-Cookie: loyal_admin_session=` | Rotate `AUTH_JWT_SECRET` / `ADMIN_PASSWORD` immediately and re-run |
| `cloudtrail_clean` | `loyal-audit` CloudWatch log group missing/inaccessible, unauthorized `kms:Sign` (non-`loyal-agent-mcp-ssm` or non-VPCE), or backup `s3:DeleteObject*` since `--since-utc` | Inspect CloudWatch Logs `loyal-audit` events, rotate affected keys/credentials, ensure `deploy/aws/cloudtrail-alarms.sh` is applied |
