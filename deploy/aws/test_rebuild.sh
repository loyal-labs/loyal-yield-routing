#!/usr/bin/env bash
# Hermetic offline verification suite for the loyal-main clean-rebuild kit,
# ClickStack Cloudflare Access migration, PgBouncer TLS/boot ordering,
# dedicated loyal-agent-mcp prepare, and loyal-main-config.sh deprecation guard.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../.." && pwd)

bash -n "$HERE/loyal-main-rebuild.sh"
bash -n "$HERE/loyal-agent-mcp-prepare.sh"
bash -n "$HERE/loyal-main-config.sh"
bash -n "$HERE/loyal-images.sh"
bash -n "$HERE/s4-services-preflight.sh"

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/test-loyal-rebuild.XXXXXX")
cleanup() {
  python3 -I -c 'import shutil, sys; shutil.rmtree(sys.argv[1], ignore_errors=True)' "$TMP_ROOT"
}
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

assert_contains() {
  local haystack=$1 needle=$2 label=$3
  if ! grep -Fq -- "$needle" <<<"$haystack"; then
    fail "$label: expected to find '$needle'"
  fi
}

assert_not_contains() {
  local haystack=$1 needle=$2 label=$3
  if grep -Fq -- "$needle" <<<"$haystack"; then
    fail "$label: expected NOT to find '$needle'"
  fi
}

# (a) Bidirectional coverage:
#   1. Every LoadCredentialEncrypted= in deploy/hetzner/systemd/*.service (except loyal-agent-mcp),
#      deploy/aws/boxes/loyal-main.units/*.service, deploy/aws/boxes/loyal-main.units/*.d/*.conf,
#      alertmanager/otelcol drop-ins, and ci-network/credentials.conf exists in loyal-main-secrets.tsv.
#   2. 100% of non-tunnel rows (everything except cloudflared.service) in loyal-main-secrets.tsv
#      are bound by a staged unit or 50-credentials.conf / credentials.conf drop-in.
#   3. ZERO .a347/.owner stale Neon entries exist, and loyal-ci-wireguard.cred is present.
python3 -I - "$REPO" <<'PY'
import glob, os, sys

repo = sys.argv[1]
manifest_path = os.path.join(repo, "deploy/aws/loyal-main-secrets.tsv")
entries = set()
non_tunnel_entries = set()
row_count = 0

with open(manifest_path, "r", encoding="utf-8") as fh:
    for lineno, raw in enumerate(fh, 1):
        line = raw.rstrip("\r\n")
        if not line or line.startswith("#"):
            continue
        parts = line.split("\t")
        if len(parts) != 4:
            sys.exit(f"FAIL: manifest line {lineno} does not have 4 tab-separated columns: {line}")
        unit, cred_name, cred_path, op_ref = parts
        if ".a347" in cred_path or ".owner" in cred_path or ".a347" in line or ".owner" in line:
            sys.exit(f"FAIL: forbidden stale Neon entry in manifest line {lineno}: {line}")
        if not cred_path.startswith("/etc/credstore.encrypted/"):
            sys.exit(f"FAIL: cred_path outside /etc/credstore.encrypted/ on line {lineno}: {cred_path}")
        if not op_ref.startswith("op://"):
            sys.exit(f"FAIL: op_ref does not start with op:// on line {lineno}: {op_ref}")
        entries.add((cred_name, cred_path))
        if unit != "cloudflared.service":
            non_tunnel_entries.add((cred_name, cred_path))
        row_count += 1

if row_count == 0:
    sys.exit("FAIL: loyal-main-secrets.tsv has 0 entries")
if ("private-key", "/etc/credstore.encrypted/loyal-ci-wireguard.cred") not in non_tunnel_entries:
    sys.exit("FAIL: loyal-ci-wireguard.cred missing from loyal-main-secrets.tsv")

scan_globs = [
    os.path.join(repo, "deploy/hetzner/systemd/*.service"),
    os.path.join(repo, "deploy/aws/boxes/loyal-main.units/*.service"),
    os.path.join(repo, "deploy/aws/boxes/loyal-main.units/*.d/*.conf"),
    os.path.join(repo, "deploy/hetzner/monitoring/*/*.conf"),
    os.path.join(repo, "deploy/hetzner/collector/*/*.conf"),
    os.path.join(repo, "deploy/hetzner/ci-network/credentials.conf"),
]
bound_entries = set()
checked_refs = 0
for pattern in scan_globs:
    for unit_file in sorted(glob.glob(pattern)):
        if os.path.basename(unit_file) == "loyal-agent-mcp.service":
            continue
        with open(unit_file, "r", encoding="utf-8") as fh:
            for line in fh:
                s = line.strip()
                if not s.startswith("LoadCredentialEncrypted="):
                    continue
                val = s.split("=", 1)[1]
                if not val:
                    continue
                name, sep, cpath = val.partition(":")
                if not sep:
                    sys.exit(f"FAIL: malformed LoadCredentialEncrypted in {unit_file}: {s}")
                checked_refs += 1
                if (name, cpath) not in entries:
                    sys.exit(f"FAIL: {os.path.relpath(unit_file, repo)} LoadCredentialEncrypted={name}:{cpath} missing from loyal-main-secrets.tsv")
                bound_entries.add((name, cpath))

unbound = sorted(non_tunnel_entries - bound_entries)
if unbound:
    sys.exit(f"FAIL: {len(unbound)} non-tunnel manifest row(s) unbound by any staged unit/drop-in: {unbound[:5]}")

if len(non_tunnel_entries) != 77:
    sys.exit(f"FAIL: expected 77 non-tunnel manifest rows, found {len(non_tunnel_entries)}")

print(f"ok (a): {checked_refs} LoadCredentialEncrypted refs covered; 100% ({len(non_tunnel_entries)}/{len(non_tunnel_entries)}) non-tunnel manifest rows bound; 0 .a347/.owner entries")
PY

# (a2) loyal-main-rebuild.sh secrets explicitly rejects .a347/.owner paths AND compromised SHA-256 denylist hashes without printing secret values.
BAD_MANIFEST="$TMP_ROOT/bad-neon.tsv"
printf 'loyal-web.service\tWEB_APP_DATABASE_URL\t/etc/credstore.encrypted/loyal-web-app-db.a347\top://Prod/loyal-web/db\n' >"$BAD_MANIFEST"
set +e
BAD_NEON_OUT=$(bash "$HERE/loyal-main-rebuild.sh" secrets --manifest "$BAD_MANIFEST" --dry-run 2>&1)
BAD_NEON_RC=$?
set -e
[[ $BAD_NEON_RC -ne 0 ]] || fail "secrets must reject loyal-web-app-db.a347"
assert_contains "$BAD_NEON_OUT" "stale Neon" "reject .a347"

BAD_OWNER_MANIFEST="$TMP_ROOT/bad-owner.tsv"
printf 'loyal-web.service\tWEB_APP_DATABASE_URL\t/etc/credstore.encrypted/loyal-web-app-db.owner\top://Prod/loyal-web/db\n' >"$BAD_OWNER_MANIFEST"
set +e
BAD_OWNER_OUT=$(bash "$HERE/loyal-main-rebuild.sh" secrets --manifest "$BAD_OWNER_MANIFEST" --dry-run 2>&1)
BAD_OWNER_RC=$?
set -e
[[ $BAD_OWNER_RC -ne 0 ]] || fail "secrets must reject loyal-web-app-db.owner"
assert_contains "$BAD_OWNER_OUT" "stale Neon" "reject .owner"

# Compromised SHA-256 denylist check using stub op + stub ssh (never prints secret, never invokes ssh)
STUB_BIN="$TMP_ROOT/stub-bin"
mkdir -p "$STUB_BIN"
SECRET_VAL="super-secret-compromised-value-999"
SECRET_HASH=$(printf '%s' "$SECRET_VAL" | python3 -I -c 'import hashlib, sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())')
DENY_FILE="$TMP_ROOT/compromised.sha256"
printf '%s\n' "$SECRET_HASH" >"$DENY_FILE"
TEST_MANIFEST="$TMP_ROOT/single-secret.tsv"
printf 'loyal-web.service\tTEST_CRED\t/etc/credstore.encrypted/loyal-web-test-cred\top://Prod/loyal-web/TEST_CRED\n' >"$TEST_MANIFEST"
SSH_CALLED="$TMP_ROOT/ssh-called"

cat >"$STUB_BIN/op" <<EOF
#!/usr/bin/env bash
printf '%s\n' "$SECRET_VAL"
EOF
cat >"$STUB_BIN/ssh" <<EOF
#!/usr/bin/env bash
echo "called" >"$SSH_CALLED"
exit 0
EOF
chmod +x "$STUB_BIN/op" "$STUB_BIN/ssh"

set +e
DENY_OUT=$(SSH_BIN="$STUB_BIN/ssh" COMPROMISED_HASHES_FILE="$DENY_FILE" \
  bash "$HERE/loyal-main-rebuild.sh" secrets --manifest "$TEST_MANIFEST" --op-bin "$STUB_BIN/op" 2>&1)
DENY_RC=$?
set -e
[[ $DENY_RC -ne 0 ]] || fail "secrets must reject secret matching COMPROMISED_HASHES_FILE"
assert_contains "$DENY_OUT" "REFUSED compromised secret" "compromised denylist"
assert_not_contains "$DENY_OUT" "$SECRET_VAL" "compromised secret must never be printed"
[[ ! -e $SSH_CALLED ]] || fail "ssh must NOT be called when secret matches compromised hash denylist"

# Also verify clean secret streams to remote systemd-creds without printing value
CLEAN_DENY="$TMP_ROOT/other-compromised.sha256"
printf '0000000000000000000000000000000000000000000000000000000000000000\n' >"$CLEAN_DENY"
CLEAN_OUT=$(SSH_BIN="$STUB_BIN/ssh" COMPROMISED_HASHES_FILE="$CLEAN_DENY" \
  bash "$HERE/loyal-main-rebuild.sh" secrets --manifest "$TEST_MANIFEST" --op-bin "$STUB_BIN/op" 2>&1)
assert_contains "$CLEAN_OUT" "sealed: unit=loyal-web.service name=TEST_CRED path=/etc/credstore.encrypted/loyal-web-test-cred" "clean secret stream"
assert_not_contains "$CLEAN_OUT" "$SECRET_VAL" "clean secret must never be printed"
[[ -f $SSH_CALLED ]] || fail "ssh should have been invoked for clean secret"
echo "ok (a2): stale Neon paths (.a347/.owner) and compromised SHA-256 denylist fail closed without printing secrets"

# (b) Caddyfile has realtime.askloyal.com (with SSE hardening) and zero observability/ClickStack/sslip.io routes
CADDY_TEXT=$(cat "$HERE/caddy/Caddyfile")
assert_contains "$CADDY_TEXT" "realtime.askloyal.com" "Caddyfile"
assert_contains "$CADDY_TEXT" "protocols h1 h2" "Caddyfile"
assert_contains "$CADDY_TEXT" "disable_tlsalpn_challenge" "Caddyfile"
assert_contains "$CADDY_TEXT" "@realtime path /events /readyz /healthz" "Caddyfile"
assert_contains "$CADDY_TEXT" "reverse_proxy 127.0.0.1:10000" "Caddyfile"
assert_contains "$CADDY_TEXT" "versions 1.1" "Caddyfile"
assert_contains "$CADDY_TEXT" "compression off" "Caddyfile"
if grep -Eiq "observability\.askloyal\.com|sslip\.io|127\.0\.0\.1:18080|127\.0\.0\.1:8081|127\.0\.0\.1:8080|clickstack\.askloyal" <<<"$CADDY_TEXT"; then
  fail "Caddyfile must not expose observability/ClickStack/sslip.io routes"
fi
echo "ok (b): deploy/aws/caddy/Caddyfile serves hardened realtime.askloyal.com only (0 observability/ClickStack routes)"

# (c) cloudflared/config.yml routes observability.askloyal.com -> http://127.0.0.1:18080 with rotated loyal-workers-v2 UUID,
# cloudflared-agent-mcp.yml routes mcp.askloyal.com -> http://127.0.0.1:10085 with rotated loyal-agent-mcp UUID,
# and loyal-ci.conf uses the rotated CI WireGuard public key.
CF_TEXT=$(cat "$REPO/deploy/hetzner/cloudflared/config.yml")
assert_contains "$CF_TEXT" "tunnel: 4c89bcef-c5e3-4825-b402-4c0e401f92f4" "cloudflared/config.yml rotated tunnel UUID"
assert_not_contains "$CF_TEXT" "6db5af77-f25b-40de-85aa-89ff2151a053" "cloudflared/config.yml no legacy tunnel UUID"
assert_contains "$CF_TEXT" "hostname: observability.askloyal.com" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "service: http://127.0.0.1:18080" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "Cloudflare Access" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "Phase 0.5" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "hostname: askloyal.com" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "hostname: admin.askloyal.com" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "hostname: stats.askloyal.com" "cloudflared/config.yml"
assert_contains "$CF_TEXT" "hostname: tgbot.askloyal.com" "cloudflared/config.yml"

CF_MCP_TEXT=$(cat "$HERE/cloudflared-agent-mcp.yml")
assert_contains "$CF_MCP_TEXT" "tunnel: 62f518ba-f880-42d7-88f8-765e4c0e022d" "cloudflared-agent-mcp.yml rotated tunnel UUID"
assert_contains "$CF_MCP_TEXT" "hostname: mcp.askloyal.com" "cloudflared-agent-mcp.yml"
assert_contains "$CF_MCP_TEXT" "service: http://127.0.0.1:10085" "cloudflared-agent-mcp.yml"
assert_contains "$CF_MCP_TEXT" "http_status:404" "cloudflared-agent-mcp.yml"

WG_TEXT=$(cat "$REPO/deploy/hetzner/ci-network/loyal-ci.conf")
assert_contains "$WG_TEXT" "PublicKey = X0PF+p3KAcySsQ78lpt1K9DNeq7s36rUCiM7B2t6tCY=" "loyal-ci.conf rotated CI WireGuard pubkey"

AM_TEXT=$(cat "$REPO/deploy/hetzner/monitoring/alertmanager.yml")
assert_contains "$AM_TEXT" "chat_id: -1004343837447" "alertmanager.yml loyal chat_id"
assert_not_contains "$AM_TEXT" "-1000000000000" "alertmanager.yml no placeholder chat_id"
assert_contains "$AM_TEXT" "chat_id: 714862471" "alertmanager.yml xstock chat_id"
assert_contains "$AM_TEXT" "xstock_telegram_bot_token" "alertmanager.yml xstock token"
echo "ok (c): cloudflared configs (rotated UUIDs, 18080/10085), WireGuard CI pubkey, and Alertmanager chat_ids verified"

# (d) All 11 DB-backed systemd units include Wants=loyal-pgbouncer.service and
# After=network-online.target postgresql@18-main.service loyal-pgbouncer.service;
# loyal-agent-mcp.service stays on After=network-online.target.
DB_UNITS=(
  loyal-web.service
  loyal-admin.service
  loyal-stats.service
  loyal-telegram.service
  loyal-realtime.service
  loyal-backyard.service
  loyal-earn-max.service
  loyal-retail.service
  loyal-observer.service
  loyal-referral-harvest.service
  loyal-web-cron@.service
)
for u in "${DB_UNITS[@]}"; do
  utext=$(cat "$REPO/deploy/hetzner/systemd/$u")
  assert_contains "$utext" "Wants=loyal-pgbouncer.service" "$u"
  assert_contains "$utext" "After=network-online.target postgresql@18-main.service loyal-pgbouncer.service" "$u"
done
MCP_UNIT_TEXT=$(cat "$REPO/deploy/hetzner/systemd/loyal-agent-mcp.service")
assert_contains "$MCP_UNIT_TEXT" "After=network-online.target" "loyal-agent-mcp.service"
assert_not_contains "$MCP_UNIT_TEXT" "loyal-pgbouncer.service" "loyal-agent-mcp.service"
echo "ok (d): all ${#DB_UNITS[@]} DB-backed systemd units order after postgresql@18-main.service loyal-pgbouncer.service; loyal-agent-mcp stays remote"

# (d2) Postgres loopback-only, PgBouncer private VPC TLS (client_tls_protocols = secure),
# ClickStack/relay real launcher/volume/CMD contracts, and all 9 audited unit templates.
PG_CONF=$(cat "$HERE/postgres/loyal.conf")
assert_contains "$PG_CONF" "listen_addresses = '127.0.0.1'" "postgres/loyal.conf"
assert_contains "$PG_CONF" "shared_preload_libraries = 'timescaledb,pg_stat_statements'" "postgres/loyal.conf pg_stat_statements"
assert_contains "$PG_CONF" "log_parameter_max_length = 0" "postgres/loyal.conf log hygiene"
assert_contains "$PG_CONF" "log_parameter_max_length_on_error = 0" "postgres/loyal.conf log hygiene on error"
PGB_INI=$(cat "$HERE/pgbouncer/loyal.ini")
assert_contains "$PGB_INI" "listen_addr = 127.0.0.1,__LOYAL_MAIN_VPC_IP__" "pgbouncer/loyal.ini"
assert_contains "$PGB_INI" "listen_port = 6432" "pgbouncer/loyal.ini"
assert_contains "$PGB_INI" "client_tls_sslmode = require" "pgbouncer/loyal.ini"
assert_contains "$PGB_INI" "client_tls_protocols = secure" "pgbouncer/loyal.ini"
assert_not_contains "$PGB_INI" "client_tls_protocols = tlsv1.2" "pgbouncer/loyal.ini no legacy tlsv1.2-only pin"
assert_contains "$PGB_INI" "client_tls_cert_file = /etc/loyal-db/tls/server.crt" "pgbouncer/loyal.ini"
assert_contains "$PGB_INI" "client_tls_key_file = /etc/loyal-db/tls/server.key" "pgbouncer/loyal.ini"
assert_contains "$PGB_INI" "statement_timeout,idle_in_transaction_session_timeout" "pgbouncer/loyal.ini ignore_startup_parameters"

CS_UNIT=$(cat "$HERE/boxes/loyal-main.units/loyal-clickstack.service")
assert_contains "$CS_UNIT" "BindReadOnlyPaths=-/run/loyal-clickstack/envelope.json:/run/loyal-credential.json" "clickstack launcher bind"
assert_contains "$CS_UNIT" "--keys EXPRESS_SESSION_SECRET,INGESTION_API_KEY" "clickstack launcher keys"
assert_contains "$CS_UNIT" "-p 127.0.0.1:18080:8080" "clickstack port 18080"
assert_contains "$CS_UNIT" "/etc/loyal-clickstack/system-log-ttl.xml:/etc/clickhouse-server/config.d/zz-loyal-system-log-ttl.xml:ro" "clickstack system-log-ttl mount"
assert_not_contains "$CS_UNIT" "--envelope" "clickstack no fake --envelope flag"
assert_contains "$CS_UNIT" "-v /srv/loyal-clickstack:/var/lib/clickhouse" "clickstack clickhouse mount"
assert_not_contains "$CS_UNIT" "/srv/loyal-clickstack:/data" "clickstack must not mount /data"
assert_not_contains "$CS_UNIT" "0000000000000000000000000000000000000000000000000000000000000000 --service" "clickstack no trailing --service override"

RELAY_UNIT=$(cat "$HERE/boxes/loyal-main.units/loyal-clickstack-relay.service")
assert_contains "$RELAY_UNIT" "BindReadOnlyPaths=-/run/loyal-clickstack-relay/envelope.json:/run/loyal-credential.json" "relay launcher bind"
assert_contains "$RELAY_UNIT" "--keys CLICKSTACK_WEBHOOK_SECRET,TELEGRAM_BOT_TOKEN,TELEGRAM_CHAT_ID,SLACK_WEBHOOK_URL" "relay launcher keys"
assert_contains "$RELAY_UNIT" "--network-alias loyal-clickstack-telegram-relay" "relay docker network alias"
assert_contains "$RELAY_UNIT" "-p 127.0.0.1:10100:10000" "relay loopback port 10100"
assert_not_contains "$RELAY_UNIT" "--envelope" "relay no fake --envelope flag"
assert_not_contains "$RELAY_UNIT" "0000000000000000000000000000000000000000000000000000000000000000 --service" "relay must not override Docker CMD with --service"

OBS_UNIT=$(cat "$HERE/boxes/loyal-main.units/loyal-observer-private-receiver.service")
assert_contains "$OBS_UNIT" "LoadCredentialEncrypted=observer-tls-key:/etc/credstore.encrypted/loyal-observer-tls-key" "observer receiver cred name"
assert_contains "$OBS_UNIT" "/opt/loyal-observer-monitor/observer-monitor/push/private-tls/server.py" "observer receiver entrypoint"

SW_UNIT=$(cat "$HERE/boxes/loyal-main.units/loyal-squads-watch-receiver.service")
assert_contains "$SW_UNIT" "LoadCredentialEncrypted=observer-tls-key:/etc/credstore.encrypted/loyal-observer-tls-key" "squads-watch receiver cred name"
assert_contains "$SW_UNIT" "/opt/loyal-squads-watch-recovery-v2/transport.py receive" "squads-watch receiver entrypoint"

AUDITED_UNITS=(
  loyal-pgbouncer.service
  loyal-clickstack.service
  loyal-clickstack-relay.service
  loyal-db-backup@.service
  loyal-db-backup-full.timer
  loyal-db-backup-diff.timer
  loyal-observer-private-receiver.service
  loyal-squads-watch-receiver.service
  xstock-live-metrics.service
)
for u in "${AUDITED_UNITS[@]}"; do
  [[ -f "$HERE/boxes/loyal-main.units/$u" ]] || fail "missing audited unit template: deploy/aws/boxes/loyal-main.units/$u"
done
echo "ok (d2): Postgres loopback-only, PgBouncer TLS 1.2/1.3 (secure), ClickStack/relay real launcher+volume+CMD contracts, and all ${#AUDITED_UNITS[@]} audited units verified"

# (e) loyal-main-rebuild.sh --dry-run works for configs/secrets/pitr-restore/binaries/verify-staged,
# plus loyal-agent-mcp-prepare.sh --dry-run
DRY_CFG=$(bash "$HERE/loyal-main-rebuild.sh" configs --dry-run)
assert_contains "$DRY_CFG" "[dry-run] configs" "rebuild configs --dry-run"
assert_contains "$DRY_CFG" "/etc/sudoers.d/loyal-ci" "rebuild configs --dry-run"
assert_contains "$DRY_CFG" "/usr/local/sbin/loyal-ci-exec" "rebuild configs --dry-run"
assert_contains "$DRY_CFG" "/etc/ssh/sshd_config.d/00-loyal-hardening.conf" "rebuild configs --dry-run"
assert_contains "$DRY_CFG" "PermitRootLogin no" "rebuild configs --dry-run"
assert_contains "$DRY_CFG" "arm64-images" "rebuild configs --dry-run preserves arm64-images"

DRY_SEC=$(bash "$HERE/loyal-main-rebuild.sh" --dry-run secrets)
assert_contains "$DRY_SEC" "[dry-run] secrets" "rebuild secrets --dry-run"
assert_contains "$DRY_SEC" "0 stale Neon paths" "rebuild secrets --dry-run"

DRY_PITR=$(bash "$HERE/loyal-main-rebuild.sh" pitr-restore --target-time 2026-12-18T12:00:00Z --cipher-file /tmp/example-cipher.conf --dry-run)
assert_contains "$DRY_PITR" "[dry-run] pitr-restore" "rebuild pitr-restore --dry-run"
assert_contains "$DRY_PITR" "2026-12-18T12:00:00Z" "rebuild pitr-restore --dry-run"
assert_contains "$DRY_PITR" "--target-action=promote" "rebuild pitr-restore --dry-run"
assert_contains "$DRY_PITR" "--archive-mode=off" "rebuild pitr-restore --dry-run archive-mode off"
assert_contains "$DRY_PITR" "/etc/pgbackrest/pgbackrest.conf" "rebuild pitr-restore --dry-run writes pgbackrest.conf"

DRY_BIN=$(bash "$HERE/loyal-main-rebuild.sh" binaries --artifacts "$TMP_ROOT/artifacts" --launcher "$TMP_ROOT/launcher" --dry-run)
assert_contains "$DRY_BIN" "[dry-run] binaries" "rebuild binaries --dry-run"
assert_contains "$DRY_BIN" "/opt/loyal/bin/loyal-env-launcher" "rebuild binaries --dry-run"
assert_contains "$DRY_BIN" "referral-harvest" "rebuild binaries --dry-run referral-harvest"
assert_contains "$DRY_BIN" "retain-web-assets.sh" "rebuild binaries --dry-run web assets"
assert_contains "$DRY_BIN" "activate.sh" "rebuild binaries --dry-run activate.sh"

DRY_VER=$(bash "$HERE/loyal-main-rebuild.sh" verify-staged --dry-run)
assert_contains "$DRY_VER" "[dry-run] verify-staged" "rebuild verify-staged --dry-run"
assert_contains "$DRY_VER" "ok local: Caddyfile" "rebuild verify-staged --dry-run"
assert_contains "$DRY_VER" "00-loyal-hardening.conf" "rebuild verify-staged --dry-run"
assert_contains "$DRY_VER" "sshd -T" "rebuild verify-staged --dry-run"

DRY_MCP=$(bash "$HERE/loyal-agent-mcp-prepare.sh" --dry-run)
assert_contains "$DRY_MCP" "loyal-agent-mcp-prepare:" "loyal-agent-mcp-prepare --dry-run"
assert_contains "$DRY_MCP" "cloudflared" "loyal-agent-mcp-prepare --dry-run"
assert_contains "$DRY_MCP" "/etc/ssh/sshd_config.d/00-loyal-hardening.conf" "loyal-agent-mcp-prepare 00-loyal-hardening.conf"
assert_not_contains "$DRY_MCP" "apt install docker" "loyal-agent-mcp-prepare no docker"
assert_not_contains "$DRY_MCP" "apt install caddy" "loyal-agent-mcp-prepare no caddy"
assert_not_contains "$DRY_MCP" "apt install postgresql" "loyal-agent-mcp-prepare no postgres"
echo "ok (e): loyal-main-rebuild.sh --dry-run (all 5 subcommands) and loyal-agent-mcp-prepare.sh --dry-run pass"

# (f) loyal-main-config.sh exits non-zero by default and points to loyal-main-rebuild.sh
set +e
LEGACY_OUT=$(bash "$HERE/loyal-main-config.sh" 2>&1)
LEGACY_RC=$?
set -e
[[ $LEGACY_RC -ne 0 ]] || fail "loyal-main-config.sh must exit non-zero by default"
assert_contains "$LEGACY_OUT" "loyal-main-rebuild.sh" "loyal-main-config.sh deprecation message"
assert_contains "$LEGACY_OUT" "--legacy-hetzner-override" "loyal-main-config.sh override flag hint"
echo "ok (f): loyal-main-config.sh fails closed by default and directs to loyal-main-rebuild.sh"

# (g) configs streams JSON bundle over stdin (argv < 4096 bytes), validates --vpc-ip via IPv4Address,
# stages 100% of manifest drop-ins, /etc/loyal/*.env, wg-quick@loyal-ci, PG18 cluster bootstrap,
# TLS CA/cert bootstrap, arm64-images pin preservation, 00-loyal-hardening.conf, and safe loyal-ci-exec + sudoers.
for bad_ip in 10.999.999.999 8.8.8.8 127.0.0.1 169.254.169.254 not-an-ip; do
  set +e
  BAD_IP_OUT=$(bash "$HERE/loyal-main-rebuild.sh" configs --vpc-ip "$bad_ip" --dry-run 2>&1)
  BAD_IP_RC=$?
  set -e
  [[ $BAD_IP_RC -ne 0 ]] || fail "configs must reject invalid/non-private --vpc-ip '$bad_ip'"
  assert_contains "$BAD_IP_OUT" "private VPC IPv4" "reject bad --vpc-ip $bad_ip"
done

CAP_ARGV="$TMP_ROOT/configs-argv.txt"
CAP_STDIN="$TMP_ROOT/configs-stdin.txt"
cat >"$STUB_BIN/ssh-capture" <<EOF
#!/usr/bin/env bash
printf '%s\0' "\$@" >"$CAP_ARGV"
cat >"$CAP_STDIN"
exit 0
EOF
chmod +x "$STUB_BIN/ssh-capture"

SSH_BIN="$STUB_BIN/ssh-capture" bash "$HERE/loyal-main-rebuild.sh" configs --vpc-ip 10.0.1.25 >/dev/null

python3 -I - "$REPO" "$CAP_ARGV" "$CAP_STDIN" "$TMP_ROOT" <<'PY'
import base64, json, os, shutil, subprocess, sys

repo, argv_path, stdin_path, tmp_root = sys.argv[1:5]

with open(argv_path, "rb") as fh:
    argv_raw = fh.read()
if len(argv_raw) >= 4096:
    sys.exit(f"FAIL: configs remote ssh argv is {len(argv_raw)} bytes (must be < 4096 bytes to avoid E2BIG)")

with open(stdin_path, "r", encoding="utf-8") as fh:
    stdin_text = fh.read()

# Verify remote script invariants
for needle in (
    "ipaddress.IPv4Address",
    "/opt/loyal/ops/arm64-images",
    "/etc/ssh/sshd_config.d/00-loyal-hardening.conf",
    "/run/loyal-sshd-reload-pending",
    "sshd_bin, \"-t\", \"-f\"",
    "sshd_bin, \"-T\", \"-f\"",
    "permitrootlogin no",
    "systemctl\", \"reload\"",
    "/etc/loyal-db/tls",
    "(srv_key_out, srv_key, \"0640\")",
    "write_atomic(dst_p, fh.read(), mode_s, \"root:postgres\")",
    "visudo",
):
    if needle not in stdin_text:
        sys.exit(f"FAIL: configs remote script missing expected construct: {needle}")

marker = "__LOYAL_CONFIG_PAYLOAD_EOF__"
parts = stdin_text.split(f"<<'{marker}'\n", 1)
if len(parts) != 2:
    sys.exit("FAIL: configs stdin stream missing JSON payload heredoc")
json_line = parts[1].split(f"\n{marker}\n", 1)[0]
payload = json.loads(json_line)

by_dst = {f["dst"]: f for f in payload["files"]}

# 1. Verify all 5 50-credentials.conf drop-ins + all 5 /etc/loyal/*.env templates + wg-quick@loyal-ci + PG18 cluster + pgbouncer users
required_dsts = [
    "/etc/loyal-clickstack/system-log-ttl.xml",
    "/etc/systemd/system/prometheus-alertmanager.service.d/telegram.conf",
    "/etc/systemd/system/prometheus-alertmanager.service.d/xstock-telegram.conf",
    "/etc/systemd/system/loyal-web.service.d/50-credentials.conf",
    "/etc/systemd/system/loyal-web.service.d/60-production-routing.conf",
    "/etc/systemd/system/loyal-web.service.d/88-resend.conf",
    "/etc/systemd/system/loyal-web-cron@.service.d/50-credentials.conf",
    "/etc/systemd/system/loyal-web-cron@.service.d/60-onesignal.conf",
    "/etc/systemd/system/loyal-web-cron@earn-max-referral-facts.service.d/99-referral-readers.conf",
    "/etc/systemd/system/loyal-web-cron@earn-max-referral-fees.service.d/99-referral-readers.conf",
    "/etc/systemd/system/loyal-admin.service.d/50-credentials.conf",
    "/etc/systemd/system/loyal-admin.service.d/52-resend.conf",
    "/etc/systemd/system/loyal-admin.service.d/60-env.conf",
    "/etc/systemd/system/loyal-admin.service.d/61-config.conf",
    "/etc/systemd/system/loyal-telegram.service.d/60-env.conf",
    "/etc/systemd/system/loyal-referral-harvest.service.d/50-execute.conf",
    "/etc/systemd/system/loyal-retail.service.d/50-credentials.conf",
    "/etc/systemd/system/loyal-backyard.service.d/50-credentials.conf",
    "/etc/systemd/system/postgresql@18-main.service.d/pg-volume.conf",
    "/etc/loyal/loyal-backyard.env",
    "/etc/loyal/loyal-earn-max.env",
    "/etc/loyal/loyal-observer.env",
    "/etc/loyal/loyal-referral-harvest.env",
    "/etc/loyal/loyal-retail.env",
    "/etc/wireguard/loyal-ci.conf",
    "/etc/wireguard/loyal-ci.nft",
    "/etc/systemd/system/wg-quick@loyal-ci.service.d/credentials.conf",
    "/etc/postgresql/18/main/postgresql.conf",
    "/etc/postgresql/18/main/pg_hba.conf",
    "/etc/postgresql/18/main/pg_ident.conf",
    "/etc/postgresql/18/main/start.conf",
    "/etc/postgresql/18/main/conf.d/loyal.conf",
    "/etc/pgbouncer/loyal-users.txt",
]
for dst in required_dsts:
    if dst not in by_dst:
        sys.exit(f"FAIL: configs bundle missing staged file: {dst}")

# Verify rotated pubkeys and zero compromised keys across staged .env and admin drop-ins
obs_env = base64.b64decode(by_dst["/etc/loyal/loyal-observer.env"]["b64"]).decode()
if "EARN_MAX_DELEGATE=AZCAa9wd3KyDw96K5NEJPzkYUknb9eBWJECHeDg3eUAU\n" not in obs_env:
    sys.exit("FAIL: loyal-observer.env missing rotated EARN_MAX_DELEGATE")
if "62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5" in obs_env:
    sys.exit("FAIL: loyal-observer.env contains compromised 62JLk pubkey")
harvest_env = base64.b64decode(by_dst["/etc/loyal/loyal-referral-harvest.env"]["b64"]).decode()
if "REFERRAL_HARVEST_PAYER=GsxHdMD9j95TgjKCgngWsJcKcY8PYAHW1nSg2UgaAUqe\n" not in harvest_env:
    sys.exit("FAIL: loyal-referral-harvest.env missing rotated REFERRAL_HARVEST_PAYER")
admin_env = base64.b64decode(by_dst["/etc/systemd/system/loyal-admin.service.d/60-env.conf"]["b64"]).decode()
if "LOYAL_ADMIN_SOLANA_RPC_URL" in admin_env and "Environment=" in admin_env and "Environment=LOYAL_ADMIN_SOLANA_RPC_URL" in admin_env:
    sys.exit("FAIL: loyal-admin 60-env.conf must NOT inline plaintext LOYAL_ADMIN_SOLANA_RPC_URL")
admin_cfg = base64.b64decode(by_dst["/etc/systemd/system/loyal-admin.service.d/61-config.conf"]["b64"]).decode()
for bad_pk in ("62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5", "BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ", "HHUxegEQvi7ffJiTmPfBDUvFSA3GrgPmwEyccLsbKsMT"):
    if bad_pk in admin_cfg:
        sys.exit(f"FAIL: loyal-admin 61-config.conf contains compromised pubkey {bad_pk}")
web_agent = base64.b64decode(by_dst["/etc/systemd/system/loyal-web.service.d/87-agent-access.conf"]["b64"]).decode()
if "AGENT_COSIGNER_PUBKEY=3SdAMA9EFTpfHojTrov49Mb1YfhSWSXuvu3KC13iY6MG\n" not in web_agent:
    sys.exit("FAIL: loyal-web 87-agent-access.conf missing rotated KMS AGENT_COSIGNER_PUBKEY")
if "3uEhUJv2tPPdef48NTt3gXUmQt1DfaEZHJkqs4rLkmYg" in web_agent:
    sys.exit("FAIL: loyal-web 87-agent-access.conf contains old pre-rotation AGENT_COSIGNER_PUBKEY")

pg_conf = base64.b64decode(by_dst["/etc/postgresql/18/main/postgresql.conf"]["b64"]).decode()
if "data_directory = '/srv/postgresql/18/main'" not in pg_conf or "include_dir = 'conf.d'" not in pg_conf:
    sys.exit("FAIL: bootstrapped postgresql.conf missing data_directory or include_dir")

# Verify valid Go-parser defaults in /etc/loyal/*.env templates
for env_dst in ("/etc/loyal/loyal-backyard.env", "/etc/loyal/loyal-earn-max.env"):
    env_text = base64.b64decode(by_dst[env_dst]["b64"]).decode()
    if "BACKYARD_RWA_SELECTOR_LIVE=0\n" not in env_text or "BACKYARD_RWA_SELECTOR_LIVE=false" in env_text:
        sys.exit(f"FAIL: {env_dst} must set BACKYARD_RWA_SELECTOR_LIVE=0 (not false)")

retail_env = base64.b64decode(by_dst["/etc/loyal/loyal-retail.env"]["b64"]).decode()
if "RETAIL_LOOKUP_MODE=reconcile-only\n" not in retail_env or "RETAIL_LOOKUP_MODE=passive" in retail_env:
    sys.exit("FAIL: /etc/loyal/loyal-retail.env must set RETAIL_LOOKUP_MODE=reconcile-only (not passive)")

if by_dst["/etc/systemd/system/loyal-clickstack.service"].get("preserve_image") != "clickstack":
    sys.exit("FAIL: loyal-clickstack.service missing preserve_image=clickstack")
if by_dst["/etc/systemd/system/loyal-clickstack-relay.service"].get("preserve_image") != "relay":
    sys.exit("FAIL: loyal-clickstack-relay.service missing preserve_image=relay")

# 2. Verify 100% of non-tunnel manifest rows are bound by staged units/drop-ins in the bundle itself
manifest_non_tunnel = set()
with open(os.path.join(repo, "deploy/aws/loyal-main-secrets.tsv"), "r", encoding="utf-8") as fh:
    for raw in fh:
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        unit, cname, cpath, _ = line.split("\t")
        if unit != "cloudflared.service":
            manifest_non_tunnel.add((cname, cpath))

staged_bound = set()
for dst, entry in by_dst.items():
    if not dst.startswith("/etc/systemd/system/"):
        continue
    text = base64.b64decode(entry["b64"]).decode("utf-8", "replace")
    for line in text.splitlines():
        s = line.strip()
        if s.startswith("LoadCredentialEncrypted="):
            val = s.split("=", 1)[1]
            if not val:
                continue
            n, _, p = val.partition(":")
            staged_bound.add((n, p))

missing_from_bundle = sorted(manifest_non_tunnel - staged_bound)
if missing_from_bundle:
    sys.exit(f"FAIL: staged configs bundle leaves {len(missing_from_bundle)} manifest cred(s) unbound: {missing_from_bundle[:5]}")

# 3. Verify rendered sudoers denies systemd-creds & systemd-run, documents loyal-ci-exec + all 7 subcommands, and passes visudo -cf
sudoers_bytes = base64.b64decode(payload["sudoers_b64"])
sudoers_text = sudoers_bytes.decode("utf-8")
allow_section = sudoers_text.split("Cmnd_Alias LOYAL_DEPLOY_ALLOW =", 1)[1].split("Cmnd_Alias LOYAL_DEPLOY_DENY", 1)[0]
if "systemd-run" in allow_section:
    sys.exit("FAIL: sudoers LOYAL_DEPLOY_ALLOW must NOT contain systemd-run")
for subcmd in ("rollout-health", "activate", "activate-realtime", "stage-dir", "install-rules", "cleanup-stage", "baseline-write"):
    needle = f"/usr/local/sbin/loyal-ci-exec {subcmd} *"
    if needle not in allow_section:
        sys.exit(f"FAIL: sudoers LOYAL_DEPLOY_ALLOW missing {needle}")
if "production-rollout.py" not in sudoers_text:
    sys.exit("FAIL: sudoers header must document production-rollout.py -> /usr/local/sbin/loyal-ci-exec contract")
if "systemd-creds" not in sudoers_text or "!LOYAL_DEPLOY_DENY" not in sudoers_text:
    sys.exit("FAIL: sudoers missing systemd-creds deny")
visudo = shutil.which("visudo")
if visudo:
    chk = subprocess.run([visudo, "-cf", "-"], input=sudoers_bytes, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if chk.returncode != 0:
        sys.exit(f"FAIL: rendered sudoers failed visudo -cf: {chk.stderr.decode()}")

# 4. Verify rendered /usr/local/sbin/loyal-ci-exec rejects systemd-creds, arbitrary commands, and path escapes,
#    and supports safe baseline-write + cleanup-stage subcommands
exec_path = os.path.join(tmp_root, "loyal-ci-exec")
with open(exec_path, "wb") as fh:
    fh.write(base64.b64decode(payload["ci_exec_b64"]))
os.chmod(exec_path, 0o755)
with open(exec_path, "r", encoding="utf-8") as fh:
    exec_text = fh.read()
if "production-rollout.py" not in exec_text:
    sys.exit("FAIL: loyal-ci-exec docstring must document production-rollout.py contract")
bad_invocations = [
    ["unknown-subcmd"],
    ["rollout-health", "/etc/passwd", "migrations"],
    ["rollout-health", "/tmp/loyal-rollout.abc/../etc/passwd", "migrations"],
    ["activate", "web", "0" * 40, "a" * 64, "systemd-creds"],
    ["stage-dir", "/etc", "web", "0" * 40],
    ["install-rules", "/etc", "0" * 40, "none"],
    ["cleanup-stage", "/etc"],
    ["cleanup-stage", "/tmp/loyal-rollout.abc/../etc"],
    ["baseline-write", "/etc/passwd"],
    ["baseline-write", "/tmp/loyal-rollout.abc/../etc/passwd"],
    ["baseline-write", "/tmp/loyal-rollout.abc/notafamily.json"],
]
for args in bad_invocations:
    res = subprocess.run(["python3", "-I", exec_path, *args], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if res.returncode == 0:
        sys.exit(f"FAIL: loyal-ci-exec unexpectedly accepted forbidden invocation: {args}")

# Positive baseline-write and cleanup-stage test (normalizing /private/tmp on macOS where /tmp is a symlink)
pos_runner = """
import importlib.machinery, importlib.util, os, sys
loader = importlib.machinery.SourceFileLoader("loyal_ci_exec", sys.argv[1])
spec = importlib.util.spec_from_loader("loyal_ci_exec", loader)
mod = importlib.util.module_from_spec(spec)
loader.exec_module(mod)
orig_realpath = os.path.realpath
def norm_realpath(p):
    r = orig_realpath(p)
    if sys.platform == "darwin" and r.startswith("/private/tmp/"):
        return "/tmp/" + r[len("/private/tmp/"):]
    return r
mod.os.path.realpath = norm_realpath
sys.argv = [sys.argv[1], *sys.argv[2:]]
mod.main()
"""
stage_dir = f"/tmp/loyal-rollout.{os.getpid()}test"
os.mkdir(stage_dir, 0o755)
try:
    baseline_dst = os.path.join(stage_dir, "web.json")
    ok_b = subprocess.run(
        ["python3", "-I", "-c", pos_runner, exec_path, "baseline-write", baseline_dst],
        input=b'{"release":"1111111111111111111111111111111111111111"}',
        stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    if ok_b.returncode != 0 or not os.path.isfile(baseline_dst):
        sys.exit(f"FAIL: loyal-ci-exec baseline-write failed: {ok_b.stderr.decode()}")
    bad_json = subprocess.run(
        ["python3", "-I", "-c", pos_runner, exec_path, "baseline-write", baseline_dst],
        input=b'{not-json',
        stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    if bad_json.returncode == 0:
        sys.exit("FAIL: loyal-ci-exec baseline-write must reject invalid JSON")
    ok_c = subprocess.run(
        ["python3", "-I", "-c", pos_runner, exec_path, "cleanup-stage", stage_dir],
        stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    if ok_c.returncode != 0 or os.path.exists(stage_dir):
        sys.exit(f"FAIL: loyal-ci-exec cleanup-stage failed: {ok_c.stderr.decode()}")
finally:
    if os.path.exists(stage_dir):
        shutil.rmtree(stage_dir, ignore_errors=True)

print(f"ok (g): configs streams over stdin (argv={len(argv_raw)}B < 4096B), binds 100% ({len(manifest_non_tunnel)}/77) manifest creds, sets valid env defaults, bootstraps PG18/TLS/wg/arm64-images, checks sshd -T, and enforces 7-subcommand loyal-ci-exec + visudo-clean sudoers")
PY

# (h) pitr-restore writes source v1 pgbackrest.conf, verifies PG18/TLS files, enforces --archive-mode=off,
# and verifies SHOW listen_addresses = 127.0.0.1 and SHOW archive_mode = off after promotion.
PITR_ARGV="$TMP_ROOT/pitr-argv.txt"
PITR_STDIN="$TMP_ROOT/pitr-stdin.txt"
cat >"$STUB_BIN/ssh-pitr" <<EOF
#!/usr/bin/env bash
printf '%s\0' "\$@" >"$PITR_ARGV"
cat >"$PITR_STDIN"
exit 0
EOF
chmod +x "$STUB_BIN/ssh-pitr"

SSH_BIN="$STUB_BIN/ssh-pitr" bash "$HERE/loyal-main-rebuild.sh" pitr-restore \
  --target-time 2026-12-18T12:00:00Z --source-bucket loyal-pgbackrest-026852303320 >/dev/null
PITR_SCRIPT=$(cat "$PITR_STDIN")
assert_contains "$PITR_SCRIPT" "/etc/pgbackrest/pgbackrest.conf" "pitr writes pgbackrest.conf"
assert_contains "$PITR_SCRIPT" "repo1-s3-bucket=\$SOURCE_BUCKET" "pitr points to source v1 bucket"
assert_contains "$PITR_SCRIPT" "--archive-mode=off" "pitr passes --archive-mode=off"
assert_contains "$PITR_SCRIPT" "zz-99-pitr-no-archive.conf" "pitr writes zz-99-pitr-no-archive.conf"
python3 -I -c 'assert "zz-99-pitr-no-archive.conf" > "loyal.conf"'
assert_contains "$PITR_SCRIPT" "/etc/postgresql/18/main/postgresql.conf" "pitr verifies bootstrapped PG18 cluster"
assert_contains "$PITR_SCRIPT" "/etc/loyal-db/tls/server.key" "pitr verifies bootstrapped TLS"
assert_contains "$PITR_SCRIPT" "SHOW listen_addresses;" "pitr verifies SHOW listen_addresses after promotion"
assert_contains "$PITR_SCRIPT" "SHOW archive_mode;" "pitr verifies SHOW archive_mode after promotion"
echo "ok (h): pitr-restore writes source v1 pgbackrest.conf + zz-99-pitr-no-archive.conf (after loyal.conf), enforces --archive-mode=off, and verifies listen_addresses=127.0.0.1"

# (i) binaries verifies checksums + referral-harvest COMMIT identity, stages referral-harvest + current symlink,
# stages web assets + retain-web-assets.sh -> /opt/loyal/assets/web regular directory (preserving previous chunks),
# and stages activate.sh for every non-realtime family.
FAKE_SHA="1111111111111111111111111111111111111111"
FAKE_ART="$TMP_ROOT/fake-artifacts"
FAKE_LAUNCHER="$TMP_ROOT/fake-launcher/loyal-env-launcher"
mkdir -p \
  "$FAKE_ART/$FAKE_SHA/workers/arm64" \
  "$FAKE_ART/$FAKE_SHA/web-arm64/arm64/web-assets" \
  "$FAKE_ART/$FAKE_SHA/admin-arm64/arm64" \
  "$FAKE_ART/$FAKE_SHA/stats-arm64/arm64" \
  "$FAKE_ART/$FAKE_SHA/realtime-arm64/arm64" \
  "$FAKE_ART/$FAKE_SHA/referral-harvest/arm64" \
  "$TMP_ROOT/fake-launcher"

printf 'stub-engine\n' >"$FAKE_ART/$FAKE_SHA/workers/arm64/loyal-engine"
printf 'stub-observer\n' >"$FAKE_ART/$FAKE_SHA/workers/arm64/loyal-observer"
printf 'stub-telegram\n' >"$FAKE_ART/$FAKE_SHA/workers/arm64/loyal-telegram"
printf 'stub-web\n' >"$FAKE_ART/$FAKE_SHA/web-arm64/arm64/loyal-web"
printf 'console.log("chunk-old");\n' >"$FAKE_ART/$FAKE_SHA/web-arm64/arm64/web-assets/chunk-old.js"
printf 'stub-admin\n' >"$FAKE_ART/$FAKE_SHA/admin-arm64/arm64/loyal-admin"
printf 'stub-stats\n' >"$FAKE_ART/$FAKE_SHA/stats-arm64/arm64/loyal-stats"
printf 'stub-realtime\n' >"$FAKE_ART/$FAKE_SHA/realtime-arm64/arm64/loyal-yield-realtime"
printf 'stub-harvest\n' >"$FAKE_ART/$FAKE_SHA/referral-harvest/arm64/loyal-referral-harvest"
printf '%s\n' "$FAKE_SHA" >"$FAKE_ART/$FAKE_SHA/referral-harvest/COMMIT"
printf 'stub-launcher\n' >"$FAKE_LAUNCHER"

hash_dir() {
  local d=$1 out=$2
  shift 2
  (
    cd "$d"
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum "$@" >"$out"
    else
      shasum -a 256 "$@" >"$out"
    fi
  )
}
hash_dir "$FAKE_ART/$FAKE_SHA/workers/arm64" workers-SHA256SUMS loyal-engine loyal-observer loyal-telegram
hash_dir "$FAKE_ART/$FAKE_SHA/web-arm64/arm64" web-SHA256SUMS loyal-web
hash_dir "$FAKE_ART/$FAKE_SHA/admin-arm64/arm64" admin-SHA256SUMS loyal-admin
hash_dir "$FAKE_ART/$FAKE_SHA/stats-arm64/arm64" stats-SHA256SUMS loyal-stats
hash_dir "$FAKE_ART/$FAKE_SHA/realtime-arm64/arm64" realtime-SHA256SUMS loyal-yield-realtime
hash_dir "$FAKE_ART/$FAKE_SHA/referral-harvest" SHA256SUMS COMMIT arm64/loyal-referral-harvest

BIN_LOG="$TMP_ROOT/binaries-ssh.log"
: >"$BIN_LOG"
cat >"$STUB_BIN/ssh-bin" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$BIN_LOG"
cat >/dev/null
exit 0
EOF
chmod +x "$STUB_BIN/ssh-bin"

SSH_BIN="$STUB_BIN/ssh-bin" bash "$HERE/loyal-main-rebuild.sh" binaries \
  --artifacts "$FAKE_ART" --launcher "$TMP_ROOT/fake-launcher" --sha "$FAKE_SHA" >/dev/null

BIN_LOG_TEXT=$(cat "$BIN_LOG")
assert_contains "$BIN_LOG_TEXT" "/opt/loyal/releases/referral-harvest/$FAKE_SHA/loyal-referral-harvest" "binaries stages referral-harvest"
assert_contains "$BIN_LOG_TEXT" "ln -sfn \"$FAKE_SHA\" /opt/loyal/releases/referral-harvest/current" "binaries links referral-harvest/current"
assert_contains "$BIN_LOG_TEXT" "/opt/loyal/releases/web/$FAKE_SHA/assets" "binaries stages web assets"
assert_not_contains "$BIN_LOG_TEXT" "ln -sfn \"/opt/loyal/releases/web/$FAKE_SHA/assets\" /opt/loyal/assets/web" "binaries must NOT symlink /opt/loyal/assets/web"
assert_contains "$BIN_LOG_TEXT" "/opt/loyal/releases/web/$FAKE_SHA/retain-web-assets.sh" "binaries stages retain-web-assets.sh"
assert_contains "$BIN_LOG_TEXT" "/bin/sh \"/opt/loyal/releases/web/$FAKE_SHA/retain-web-assets.sh\" \"/opt/loyal/releases/web/$FAKE_SHA/assets\" /opt/loyal/assets/web" "binaries runs retain-web-assets.sh"
for fam in backyard earn-max retail observer telegram web admin stats; do
  assert_contains "$BIN_LOG_TEXT" "/opt/loyal/releases/$fam/$FAKE_SHA/activate.sh" "binaries stages activate.sh for $fam"
done
assert_contains "$BIN_LOG_TEXT" "/opt/loyal/bin/loyal-env-launcher" "binaries stages loyal-env-launcher"

# Fail-closed referral-harvest COMMIT verification (mismatched and missing COMMIT must exit non-zero before calling ssh)
BAD_COMMIT_ART="$TMP_ROOT/bad-commit-artifacts"
cp -R "$FAKE_ART" "$BAD_COMMIT_ART"
printf '2222222222222222222222222222222222222222\n' >"$BAD_COMMIT_ART/$FAKE_SHA/referral-harvest/COMMIT"
hash_dir "$BAD_COMMIT_ART/$FAKE_SHA/referral-harvest" SHA256SUMS COMMIT arm64/loyal-referral-harvest
: >"$BIN_LOG"
set +e
BAD_COMMIT_OUT=$(SSH_BIN="$STUB_BIN/ssh-bin" bash "$HERE/loyal-main-rebuild.sh" binaries \
  --artifacts "$BAD_COMMIT_ART" --launcher "$TMP_ROOT/fake-launcher" --sha "$FAKE_SHA" 2>&1)
BAD_COMMIT_RC=$?
set -e
[[ $BAD_COMMIT_RC -ne 0 ]] || fail "binaries must fail closed when referral-harvest COMMIT mismatches target sha"
assert_contains "$BAD_COMMIT_OUT" "COMMIT mismatch" "referral-harvest COMMIT mismatch message"
[[ ! -s $BIN_LOG ]] || fail "ssh must NOT be called when referral-harvest COMMIT mismatches"

rm -f "$BAD_COMMIT_ART/$FAKE_SHA/referral-harvest/COMMIT"
set +e
MISS_COMMIT_OUT=$(SSH_BIN="$STUB_BIN/ssh-bin" bash "$HERE/loyal-main-rebuild.sh" binaries \
  --artifacts "$BAD_COMMIT_ART" --launcher "$TMP_ROOT/fake-launcher" --sha "$FAKE_SHA" 2>&1)
MISS_COMMIT_RC=$?
set -e
[[ $MISS_COMMIT_RC -ne 0 ]] || fail "binaries must fail closed when referral-harvest COMMIT is missing"
assert_contains "$MISS_COMMIT_OUT" "missing referral-harvest COMMIT" "referral-harvest missing COMMIT message"
[[ ! -s $BIN_LOG ]] || fail "ssh must NOT be called when referral-harvest COMMIT is missing"

# Real execution test in sandbox rootfs: /opt/loyal/assets/web must be a real directory (never a symlink)
# that replaces any stale symlink, preserves previous release chunks, and adds new chunks across releases.
SANDBOX="$TMP_ROOT/bin-sandbox"
SANDBOX_TOOLS="$TMP_ROOT/sandbox-tools"
mkdir -p "$SANDBOX/opt/loyal/assets" "$SANDBOX/etc/systemd/system" "$SANDBOX_TOOLS"
ln -sfn "/tmp/stale-symlink-target" "$SANDBOX/opt/loyal/assets/web"

cat >"$SANDBOX_TOOLS/sudo" <<'EOF'
#!/usr/bin/env bash
if [[ ${1:-} == "-n" ]]; then shift; fi
exec "$@"
EOF
cat >"$SANDBOX_TOOLS/chown" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$SANDBOX_TOOLS/install" <<'EOF'
#!/usr/bin/env bash
args=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o | -g) shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
exec /usr/bin/install "${args[@]}"
EOF
cat >"$SANDBOX_TOOLS/systemctl" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$SANDBOX_TOOLS/ssh-sandbox" <<EOF
#!/usr/bin/env bash
set -euo pipefail
shift 2 # -o BatchMode=yes
shift 1 # BOX
cmd=\$(python3 -I -c 'import sys; s = sys.argv[1]; s = s.replace("/opt/loyal", sys.argv[2] + "/opt/loyal").replace("/etc/systemd/system", sys.argv[2] + "/etc/systemd/system"); print(s)' "\$1" "$SANDBOX")
PATH="$SANDBOX_TOOLS:\$PATH" eval "\$cmd"
EOF
chmod +x "$SANDBOX_TOOLS/sudo" "$SANDBOX_TOOLS/chown" "$SANDBOX_TOOLS/install" "$SANDBOX_TOOLS/systemctl" "$SANDBOX_TOOLS/ssh-sandbox"

SSH_BIN="$SANDBOX_TOOLS/ssh-sandbox" bash "$HERE/loyal-main-rebuild.sh" binaries \
  --artifacts "$FAKE_ART" --launcher "$TMP_ROOT/fake-launcher" --sha "$FAKE_SHA" >/dev/null

FAKE_SHA2="2222222222222222222222222222222222222222"
mkdir -p \
  "$FAKE_ART/$FAKE_SHA2/workers/arm64" \
  "$FAKE_ART/$FAKE_SHA2/web-arm64/arm64/web-assets" \
  "$FAKE_ART/$FAKE_SHA2/admin-arm64/arm64" \
  "$FAKE_ART/$FAKE_SHA2/stats-arm64/arm64" \
  "$FAKE_ART/$FAKE_SHA2/realtime-arm64/arm64" \
  "$FAKE_ART/$FAKE_SHA2/referral-harvest/arm64"
cp "$FAKE_ART/$FAKE_SHA/workers/arm64/"loyal-* "$FAKE_ART/$FAKE_SHA2/workers/arm64/"
cp "$FAKE_ART/$FAKE_SHA/web-arm64/arm64/loyal-web" "$FAKE_ART/$FAKE_SHA2/web-arm64/arm64/loyal-web"
printf 'console.log("chunk-new");\n' >"$FAKE_ART/$FAKE_SHA2/web-arm64/arm64/web-assets/chunk-new.js"
cp "$FAKE_ART/$FAKE_SHA/admin-arm64/arm64/loyal-admin" "$FAKE_ART/$FAKE_SHA2/admin-arm64/arm64/loyal-admin"
cp "$FAKE_ART/$FAKE_SHA/stats-arm64/arm64/loyal-stats" "$FAKE_ART/$FAKE_SHA2/stats-arm64/arm64/loyal-stats"
cp "$FAKE_ART/$FAKE_SHA/realtime-arm64/arm64/loyal-yield-realtime" "$FAKE_ART/$FAKE_SHA2/realtime-arm64/arm64/loyal-yield-realtime"
cp "$FAKE_ART/$FAKE_SHA/referral-harvest/arm64/loyal-referral-harvest" "$FAKE_ART/$FAKE_SHA2/referral-harvest/arm64/loyal-referral-harvest"
printf '%s\n' "$FAKE_SHA2" >"$FAKE_ART/$FAKE_SHA2/referral-harvest/COMMIT"
hash_dir "$FAKE_ART/$FAKE_SHA2/workers/arm64" workers-SHA256SUMS loyal-engine loyal-observer loyal-telegram
hash_dir "$FAKE_ART/$FAKE_SHA2/web-arm64/arm64" web-SHA256SUMS loyal-web
hash_dir "$FAKE_ART/$FAKE_SHA2/admin-arm64/arm64" admin-SHA256SUMS loyal-admin
hash_dir "$FAKE_ART/$FAKE_SHA2/stats-arm64/arm64" stats-SHA256SUMS loyal-stats
hash_dir "$FAKE_ART/$FAKE_SHA2/realtime-arm64/arm64" realtime-SHA256SUMS loyal-yield-realtime
hash_dir "$FAKE_ART/$FAKE_SHA2/referral-harvest" SHA256SUMS COMMIT arm64/loyal-referral-harvest

SSH_BIN="$SANDBOX_TOOLS/ssh-sandbox" bash "$HERE/loyal-main-rebuild.sh" binaries \
  --artifacts "$FAKE_ART" --launcher "$TMP_ROOT/fake-launcher" --sha "$FAKE_SHA2" >/dev/null

[[ -d "$SANDBOX/opt/loyal/assets/web" && ! -L "$SANDBOX/opt/loyal/assets/web" ]] ||
  fail "/opt/loyal/assets/web must be a real directory, not a symlink"
[[ -f "$SANDBOX/opt/loyal/assets/web/chunk-old.js" ]] ||
  fail "/opt/loyal/assets/web must preserve previous release chunk-old.js"
[[ -f "$SANDBOX/opt/loyal/assets/web/chunk-new.js" ]] ||
  fail "/opt/loyal/assets/web must contain new release chunk-new.js"
echo "ok (i): binaries verifies COMMIT identity + checksums, keeps /opt/loyal/assets/web as a real archive dir preserving chunks across releases, and stages referral-harvest, activate.sh, and launcher"

# (j) verify-staged streams over stdin (argv < 4096B), guards every file read, checks sshd -T effective PermitRootLogin,
# and verifies caddy, cloudflared, and wg-quick@loyal-ci stay disabled/inactive before cutover.
VER_ARGV="$TMP_ROOT/verify-argv.txt"
VER_STDIN="$TMP_ROOT/verify-stdin.txt"
cat >"$STUB_BIN/ssh-verify" <<EOF
#!/usr/bin/env bash
printf '%s\0' "\$@" >"$VER_ARGV"
cat >"$VER_STDIN"
exit 0
EOF
chmod +x "$STUB_BIN/ssh-verify"

SSH_BIN="$STUB_BIN/ssh-verify" bash "$HERE/loyal-main-rebuild.sh" verify-staged >/dev/null
VER_ARGV_BYTES=$(wc -c <"$VER_ARGV" | tr -d ' ')
((VER_ARGV_BYTES < 4096)) || fail "verify-staged remote ssh argv is ${VER_ARGV_BYTES}B (must be < 4096B)"
VER_SCRIPT=$(cat "$VER_STDIN")
assert_contains "$VER_SCRIPT" "[[ -f /etc/caddy/Caddyfile ]]" "verify-staged guards Caddyfile"
assert_contains "$VER_SCRIPT" "[[ -f /etc/cloudflared/config.yml ]]" "verify-staged guards cloudflared"
assert_contains "$VER_SCRIPT" "[[ -f /etc/postgresql/18/main/conf.d/loyal.conf ]]" "verify-staged guards postgres"
assert_contains "$VER_SCRIPT" "[[ -f /etc/pgbouncer/loyal.ini ]]" "verify-staged guards pgbouncer"
assert_contains "$VER_SCRIPT" "[[ -f /etc/ssh/sshd_config.d/00-loyal-hardening.conf ]]" "verify-staged checks 00-loyal-hardening.conf"
assert_contains "$VER_SCRIPT" "sshd -T" "verify-staged checks effective sshd -T"
assert_contains "$VER_SCRIPT" "permitrootlogin no" "verify-staged checks permitrootlogin no"
assert_contains "$VER_SCRIPT" "caddy.service cloudflared.service wg-quick@loyal-ci.service" "verify-staged checks pre-cutover stopped units"
echo "ok (j): verify-staged streams over stdin (argv=${VER_ARGV_BYTES}B < 4096B), guards all file reads, checks sshd -T, and checks pre-cutover unit states"

# (k) loyal-agent-mcp-prepare.sh uses 00-loyal-hardening.conf (sshd -t -f + reload) and rejects versioned postgresql-16 server packages
MCP_SRC=$(cat "$HERE/loyal-agent-mcp-prepare.sh")
assert_contains "$MCP_SRC" "/etc/ssh/sshd_config.d/00-loyal-hardening.conf" "loyal-agent-mcp-prepare 00-loyal-hardening.conf"
assert_contains "$MCP_SRC" " -t -f " "loyal-agent-mcp-prepare sshd -t -f"
assert_contains "$MCP_SRC" " -T -f " "loyal-agent-mcp-prepare sshd -T -f"
assert_contains "$MCP_SRC" "systemctl reload ssh.service" "loyal-agent-mcp-prepare reloads ssh.service"

MCP_TEST_FN="$TMP_ROOT/mcp-forbidden-fn.sh"
{
  printf 'set -euo pipefail\nDRY=0\nWANT_HOST=loyal-agent-mcp\ndie() { echo "loyal-agent-mcp-prepare.sh: $*" >&2; exit 1; }\n'
  awk '/^installed\(\) \{/,/^\}$/' "$HERE/loyal-agent-mcp-prepare.sh"
  awk '/^forbidden_packages_check\(\) \{/,/^\}$/' "$HERE/loyal-agent-mcp-prepare.sh"
  printf 'forbidden_packages_check\n'
} >"$MCP_TEST_FN"

FAKE_DPKG_PG16="$TMP_ROOT/dpkg-pg16"
mkdir -p "$FAKE_DPKG_PG16"
cat >"$FAKE_DPKG_PG16/dpkg-query" <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  if [[ $a == "postgresql-[0-9]*" ]]; then
    printf 'ii \tpostgresql-16\t16.4-1ubuntu1\n'
    exit 0
  fi
done
exit 1
EOF
chmod +x "$FAKE_DPKG_PG16/dpkg-query"

set +e
PG16_OUT=$(PATH="$FAKE_DPKG_PG16:$PATH" bash "$MCP_TEST_FN" 2>&1)
PG16_RC=$?
set -e
[[ $PG16_RC -ne 0 ]] || fail "loyal-agent-mcp-prepare.sh must reject versioned postgresql-16 server package"
assert_contains "$PG16_OUT" "forbidden package postgresql-16" "reject versioned postgresql-16"

FAKE_DPKG_CLEAN="$TMP_ROOT/dpkg-clean"
mkdir -p "$FAKE_DPKG_CLEAN"
cat >"$FAKE_DPKG_CLEAN/dpkg-query" <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  if [[ $a == "postgresql-[0-9]*" ]]; then
    printf 'ii \tpostgresql-client-16\t16.4-1ubuntu1\n'
    exit 0
  fi
done
exit 1
EOF
chmod +x "$FAKE_DPKG_CLEAN/dpkg-query"
PATH="$FAKE_DPKG_CLEAN:$PATH" bash "$MCP_TEST_FN"

# Hardening retry test: failed reload on run 1 must still reload and re-verify sshd -T on run 2 even when
# 00-loyal-hardening.conf already matches on disk, and sshd -T mismatch must fail closed.
HARDEN_FN="$TMP_ROOT/mcp-hardening-fn.sh"
HARDEN_TOOLS="$TMP_ROOT/mcp-harden-tools"
HARDEN_SSH_D="$TMP_ROOT/mcp-ssh-d"
HARDEN_NR_D="$TMP_ROOT/mcp-nr-d"
HARDEN_MAIN_CFG="$TMP_ROOT/mcp-sshd-config"
HARDEN_MARKER="$TMP_ROOT/mcp-reload-pending"
HARDEN_RELOAD_RC="$TMP_ROOT/mcp-reload-rc"
HARDEN_SSHD_T_VAL="$TMP_ROOT/mcp-sshd-t-val"
HARDEN_LOG="$TMP_ROOT/mcp-harden.log"
mkdir -p "$HARDEN_TOOLS" "$HARDEN_SSH_D" "$HARDEN_NR_D"
printf 'Port 22\n' >"$HARDEN_MAIN_CFG"
printf '1\n' >"$HARDEN_RELOAD_RC"
printf 'permitrootlogin no\n' >"$HARDEN_SSHD_T_VAL"
: >"$HARDEN_LOG"

cat >"$HARDEN_TOOLS/stat" <<'EOF'
#!/usr/bin/env bash
if [[ ${1:-} == "-c" && ${2:-} == "%a" ]]; then
  if /usr/bin/stat -f %Lp "$3" >/dev/null 2>&1; then
    /usr/bin/stat -f %Lp "$3"
  else
    /usr/bin/stat -c %a "$3"
  fi
  exit 0
fi
exec /usr/bin/stat "$@"
EOF
cat >"$HARDEN_TOOLS/chown" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$HARDEN_TOOLS/sshd" <<EOF
#!/usr/bin/env bash
if [[ \${1:-} == "-t" ]]; then
  exit 0
fi
if [[ \${1:-} == "-T" ]]; then
  echo "sshd -T" >>"$HARDEN_LOG"
  cat "$HARDEN_SSHD_T_VAL"
  exit 0
fi
exit 0
EOF
cat >"$HARDEN_TOOLS/systemctl" <<EOF
#!/usr/bin/env bash
if [[ \${1:-} == "is-active" ]]; then
  exit 0
fi
if [[ \${1:-} == "reload" ]]; then
  echo "reload \$2" >>"$HARDEN_LOG"
  rc=\$(cat "$HARDEN_RELOAD_RC")
  exit "\$rc"
fi
exit 0
EOF
chmod +x "$HARDEN_TOOLS/stat" "$HARDEN_TOOLS/chown" "$HARDEN_TOOLS/sshd" "$HARDEN_TOOLS/systemctl"

{
  cat <<EOF
set -euo pipefail
DRY=0
changes=0
SSH_CONFIG_D="$HARDEN_SSH_D"
SSH_MAIN_CFG="$HARDEN_MAIN_CFG"
SSH_RELOAD_MARKER="$HARDEN_MARKER"
NEEDRESTART_CONF_D="$HARDEN_NR_D"
change() { changes=\$((changes + 1)); echo "changed: \$*"; }
die() { echo "loyal-agent-mcp-prepare.sh: \$*" >&2; exit 1; }
dir() { mkdir -p "\$3"; }
put() { cat >"\$2"; }
EOF
  awk '/^hardening_step\(\) \{/,/^\}$/' "$HERE/loyal-agent-mcp-prepare.sh"
  printf 'hardening_step\n'
} >"$HARDEN_FN"

# Run 1: reload fails -> must exit non-zero and leave marker on disk
set +e
H1_OUT=$(PATH="$HARDEN_TOOLS:$PATH" bash "$HARDEN_FN" 2>&1)
H1_RC=$?
set -e
[[ $H1_RC -ne 0 ]] || fail "hardening_step must fail when systemctl reload fails"
assert_contains "$H1_OUT" "failed to reload ssh.service" "hardening_step reload failure message"
[[ -f "$HARDEN_SSH_D/00-loyal-hardening.conf" ]] || fail "00-loyal-hardening.conf should exist before reload failure"
[[ -e "$HARDEN_MARKER" ]] || fail "reload marker must remain on disk after failed reload"

# Run 2 (retry): 00-loyal-hardening.conf already matches on disk, reload now succeeds -> must reload and verify sshd -T
printf '0\n' >"$HARDEN_RELOAD_RC"
: >"$HARDEN_LOG"
H2_OUT=$(PATH="$HARDEN_TOOLS:$PATH" bash "$HARDEN_FN" 2>&1)
assert_contains "$H2_OUT" "reloaded ssh and verified sshd -T permitrootlogin no" "hardening_step retry reloads ssh"
assert_contains "$(cat "$HARDEN_LOG")" "reload ssh.service" "hardening_step retry invoked systemctl reload"
assert_contains "$(cat "$HARDEN_LOG")" "sshd -T" "hardening_step retry verified sshd -T"
[[ ! -e "$HARDEN_MARKER" ]] || fail "reload marker must be cleared after successful retry"

# Run 3: clean idempotent rerun -> checks sshd -T without reloading
: >"$HARDEN_LOG"
PATH="$HARDEN_TOOLS:$PATH" bash "$HARDEN_FN" >/dev/null
assert_contains "$(cat "$HARDEN_LOG")" "sshd -T" "hardening_step rerun always checks sshd -T"
assert_not_contains "$(cat "$HARDEN_LOG")" "reload ssh.service" "hardening_step clean rerun skips redundant reload"

# Run 4: sshd -T mismatch -> reloads and fails closed when permitrootlogin no still absent
printf 'permitrootlogin yes\n' >"$HARDEN_SSHD_T_VAL"
: >"$HARDEN_LOG"
set +e
H4_OUT=$(PATH="$HARDEN_TOOLS:$PATH" bash "$HARDEN_FN" 2>&1)
H4_RC=$?
set -e
[[ $H4_RC -ne 0 ]] || fail "hardening_step must fail closed when sshd -T does not report permitrootlogin no"
assert_contains "$(cat "$HARDEN_LOG")" "reload ssh.service" "hardening_step attempts reload on sshd -T mismatch"
assert_contains "$H4_OUT" "permitrootlogin no" "hardening_step sshd -T mismatch error"

echo "ok (k): loyal-agent-mcp-prepare.sh uses 00-loyal-hardening.conf (validated + sshd -T + retry-safe reload) and rejects versioned postgresql-16 server packages while allowing clients"

# (l) loyal-images.sh pin() and s4-services-preflight.sh pin reader support both terminal sha256 lines and legacy --service lines
IMG_TEST="$TMP_ROOT/test-pin.sh"
PIN_UNITS="$TMP_ROOT/pin-units"
mkdir -p "$PIN_UNITS"
cp "$HERE/boxes/loyal-main.units/loyal-clickstack.service" "$PIN_UNITS/"
cp "$HERE/boxes/loyal-main.units/loyal-clickstack-relay.service" "$PIN_UNITS/"
cat >"$PIN_UNITS/legacy-clickstack.service" <<'EOF'
[Service]
ExecStart=/opt/loyal/bin/loyal-env-launcher -- \
  /usr/bin/docker run --rm \
  sha256:0000000000000000000000000000000000000000000000000000000000000000 --service clickstack
EOF
cat >"$PIN_UNITS/broken.service" <<'EOF'
[Service]
ExecStart=/usr/bin/docker run --rm loyal-clickstack:latest
EOF

{
  printf 'set -euo pipefail\nSYSTEMD_DIR=%q\nchanged=0\n' "$PIN_UNITS"
  awk '/^pin\(\) \{/,/^\}$/' "$HERE/loyal-images.sh"
  cat <<'EOF'
CS_NEW=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
RELAY_NEW=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
pin loyal-clickstack.service "$CS_NEW"
pin loyal-clickstack-relay.service "$RELAY_NEW"
[[ $changed -eq 1 ]]
changed=0
out_idem=$(pin loyal-clickstack.service "$CS_NEW")
[[ $out_idem == "loyal-clickstack.service: already $CS_NEW" && $changed -eq 0 ]]
pin legacy-clickstack.service "$CS_NEW"
[[ $changed -eq 1 ]]
EOF
} >"$IMG_TEST"
bash "$IMG_TEST" >/dev/null
assert_contains "$(cat "$PIN_UNITS/loyal-clickstack.service")" "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" "pin updated loyal-clickstack.service"
assert_not_contains "$(cat "$PIN_UNITS/loyal-clickstack.service")" "--service clickstack" "pin did not invent --service"
assert_contains "$(cat "$PIN_UNITS/loyal-clickstack-relay.service")" "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" "pin updated loyal-clickstack-relay.service"
assert_contains "$(cat "$PIN_UNITS/legacy-clickstack.service")" "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa --service clickstack" "pin preserved legacy --service"

# Verify pin() fails closed on unit without a pin line
set +e
bash -c "set -euo pipefail; SYSTEMD_DIR='$PIN_UNITS'; changed=0; $(awk '/^pin\(\) \{/,/^\}$/' "$HERE/loyal-images.sh"); pin broken.service sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" >/dev/null 2>&1
BROKEN_RC=$?
set -e
[[ $BROKEN_RC -ne 0 ]] || fail "pin() must fail closed when unit lacks image pin"

# Verify s4-services-preflight.sh pin grep regex extracts pin from both new terminal units and legacy --service units
PREFLIGHT_RE=$(python3 -I -c 'import re, sys; txt = open(sys.argv[1]).read(); m = re.search(r"grep -o -E '\''([^'\'']*)'\'' /etc/systemd/system/[$]u\.service", txt); print(m.group(1) if m else "")' "$HERE/s4-services-preflight.sh")
[[ -n $PREFLIGHT_RE ]] || fail "could not locate pin grep regex in s4-services-preflight.sh"
GOT_CS=$(grep -o -E "$PREFLIGHT_RE" "$PIN_UNITS/loyal-clickstack.service" | awk '{ print $1 }')
GOT_RELAY=$(grep -o -E "$PREFLIGHT_RE" "$PIN_UNITS/loyal-clickstack-relay.service" | awk '{ print $1 }')
GOT_LEGACY=$(grep -o -E "$PREFLIGHT_RE" "$PIN_UNITS/legacy-clickstack.service" | awk '{ print $1 }')
[[ $GOT_CS == "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ]] || fail "s4 preflight pin reader failed on loyal-clickstack.service: got '$GOT_CS'"
[[ $GOT_RELAY == "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" ]] || fail "s4 preflight pin reader failed on loyal-clickstack-relay.service: got '$GOT_RELAY'"
[[ $GOT_LEGACY == "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ]] || fail "s4 preflight pin reader failed on legacy-clickstack.service: got '$GOT_LEGACY'"
echo "ok (l): loyal-images.sh pin() and s4-services-preflight.sh handle terminal and legacy --service image pins cleanly"

# (m) loyal-images.sh build/prove emit valid bash scripts to `sudo -n bash -s` (no raw data line before script)
IMG_STUB_BIN="$TMP_ROOT/img-stub-bin"
IMG_CAPTURED="$TMP_ROOT/img-captured"
mkdir -p "$IMG_STUB_BIN" "$IMG_CAPTURED"
cat >"$IMG_STUB_BIN/git" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  diff) exit 0 ;;
  rev-parse) echo "59dd8fdc54cd" ;;
  *) echo "unexpected git call: $*" >&2; exit 99 ;;
esac
EOF
cat >"$IMG_STUB_BIN/ssh" <<EOF
#!/usr/bin/env bash
cmd=\${*: -1}
case "\$cmd" in
  "systemctl is-active docker || true") echo "active" ;;
  *"docker image inspect -f \"{{.Id}}\""*)
    read -r tag
    case "\$tag" in
      *relay*) echo "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" ;;
      *) echo "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ;;
    esac
    ;;
  *"docker image inspect"*) cat >/dev/null ;;
  "sudo -n bash -s")
    out="$IMG_CAPTURED/script-\$(ls -1 "$IMG_CAPTURED" | wc -l | tr -d ' ').sh"
    cat >"\$out"
    bash -n "\$out"
    ;;
  *) : ;;
esac
EOF
chmod +x "$IMG_STUB_BIN/git" "$IMG_STUB_BIN/ssh"
PATH="$IMG_STUB_BIN:$PATH" bash "$HERE/loyal-images.sh" build >/dev/null
PATH="$IMG_STUB_BIN:$PATH" bash "$HERE/loyal-images.sh" prove >/dev/null
[[ -s "$IMG_CAPTURED/script-0.sh" && -s "$IMG_CAPTURED/script-1.sh" ]] || fail "expected two captured bash -s scripts"
assert_contains "$(head -n 1 "$IMG_CAPTURED/script-0.sh")" "cs_id=sha256:aaaa" "loyal-images.sh build stdin header"
assert_contains "$(head -n 1 "$IMG_CAPTURED/script-0.sh")" "relay_id=sha256:bbbb" "loyal-images.sh build stdin header"
assert_contains "$(head -n 1 "$IMG_CAPTURED/script-1.sh")" "cs_id=sha256:aaaa" "loyal-images.sh prove stdin header"
assert_contains "$(head -n 1 "$IMG_CAPTURED/script-1.sh")" "relay_id=sha256:bbbb" "loyal-images.sh prove stdin header"
echo "ok (m): loyal-images.sh build/prove pipe valid bash -s scripts with variable assignments first"

echo "test_rebuild: ALL PASS"
