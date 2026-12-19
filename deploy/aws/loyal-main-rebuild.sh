#!/usr/bin/env bash
# Clean-room git + 1Password rebuild provisioner for loyal-main (arm64).
# Replaces box-to-box Hetzner secret/config copying (deploy/aws/loyal-main-config.sh).
#
# Subcommands (all support --dry-run):
#   configs      Stage audited git-sourced configs, systemd units + 50-credentials.conf drop-ins,
#                /etc/loyal/*.env templates, wg-quick@loyal-ci, Caddyfile (realtime only),
#                cloudflared (with ClickStack behind Cloudflare Access), Debian PostgreSQL 18
#                cluster bootstrap + fresh local TLS CA/cert + PgBouncer TLS & users bootstrap,
#                non-root deploy user loyal-ci (/usr/local/sbin/loyal-ci-exec + narrow sudoers),
#                and OpenSSH 00-loyal-hardening.conf (validated via sshd -t -f + reload).
#   secrets      Read deploy/aws/loyal-main-secrets.tsv and stream secrets directly from 1Password
#                (op read / opx) into remote `systemd-creds encrypt --with-key=host --name=<name>`
#                without touching local disk or printing values. Rejects stale Neon creds
#                (*.a347, *.owner) and optional SHA-256 denylist (COMPROMISED_HASHES_FILE).
#   pitr-restore Clean-room pgBackRest PITR restore to --target-time <ISO8601> (writing source v1
#                pgbackrest.conf, enforcing --archive-mode=off to prevent WAL archive leaks,
#                and verifying SHOW listen_addresses = 127.0.0.1 after promotion).
#   binaries     Stage verified arm64 release binaries (--artifacts <dir>), activate.sh per family,
#                web assets + retain-web-assets.sh -> /opt/loyal/assets/web archive dir, referral-harvest
#                + current symlink, and arm64 loyal-env-launcher (--launcher <dir>) plus
#                40-verified-release.conf drop-ins.
#   verify-staged Verify staged host credentials, configs, sudoers, loyal-ci-exec, effective
#                sshd -T PermitRootLogin no, and disabled/inactive pre-cutover unit state.
#
# Never copies secrets from Hetzner hosts, never enables or starts loyal-* services.
set -euo pipefail

DIR=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$DIR/../.." && pwd)

BOX=${BOX:-loyal-main}
SSH_BIN=${SSH_BIN:-ssh}
MANIFEST=${MANIFEST:-$DIR/loyal-main-secrets.tsv}
COMPROMISED_HASHES_FILE=${COMPROMISED_HASHES_FILE:-}
OP_BIN=${OP_BIN:-}
DRY=0

# family binary artifact-dir
FAMILIES=(
  "backyard loyal-engine workers"
  "earn-max loyal-engine workers"
  "retail loyal-engine workers"
  "observer loyal-observer workers"
  "telegram loyal-telegram workers"
  "web loyal-web web-arm64"
  "admin loyal-admin admin-arm64"
  "stats loyal-stats stats-arm64"
  "realtime loyal-yield-realtime realtime-arm64"
)

die() { echo "loyal-main-rebuild.sh: $*" >&2; exit 1; }

usage() {
  cat >&2 <<EOF
usage: $0 [--dry-run] [--box <host>] <subcommand> [options]

Subcommands:
  configs [--vpc-ip <ipv4>] [--dry-run]
  secrets [--manifest <tsv>] [--compromised-hashes <file>] [--op-bin <op|opx>] [--dry-run]
  pitr-restore --target-time <ISO8601> [--cipher-file <path>] [--stanza <name>] [--source-bucket <bucket>] [--region <aws-region>] [--dry-run]
  binaries --artifacts <dir> --launcher <dir> [--sha <40hex>] [--harvest-sha <40hex>] [--dry-run]
  verify-staged [--manifest <tsv>] [--dry-run]

Environment:
  BOX                     SSH host alias or SSM target (default: loyal-main)
  SSH_BIN                 SSH binary override (default: ssh)
  MANIFEST                Secrets manifest path (default: deploy/aws/loyal-main-secrets.tsv)
  COMPROMISED_HASHES_FILE Optional file of newline-separated SHA-256 hex hashes to reject
  OP_BIN                  1Password CLI binary (default: auto-detect opx then op)
EOF
  exit 2
}

remote_ssh() {
  "$SSH_BIN" -o BatchMode=yes "$BOX" "$@"
}

validate_private_ipv4() {
  local ip=$1
  python3 -I - "$ip" <<'PY'
import ipaddress, sys

raw = sys.argv[1]
try:
    addr = ipaddress.IPv4Address(raw)
except ValueError:
    sys.exit(1)
if not (addr.is_private and not addr.is_loopback and not addr.is_link_local and not addr.is_unspecified):
    sys.exit(1)
PY
}

# Reject forbidden stale Neon credentials and invalid credstore paths.
validate_cred_path() {
  local cred_path=$1
  case "$cred_path" in
    *loyal-web-app-db.a347* | *loyal-web-app-db.owner* | *.a347 | *.owner)
      die "refused forbidden stale Neon credential path: $cred_path"
      ;;
  esac
  if [[ $cred_path != /etc/credstore.encrypted/* ]]; then
    die "credential path must live under /etc/credstore.encrypted/: $cred_path"
  fi
  if [[ $cred_path == *".."* ]]; then
    die "credential path must not contain '..': $cred_path"
  fi
}

render_loyal_ci_exec() {
  cat <<'EOF'
#!/usr/bin/python3 -I
"""Audited root-owned rollout wrapper for non-root deploy user loyal-ci.

Installed to /usr/local/sbin/loyal-ci-exec (0755 root:root) by deploy/aws/loyal-main-rebuild.sh.
loyal-ci executes all privileged rollout operations exclusively through /usr/local/sbin/loyal-ci-exec
so scripts/production-rollout.py needs zero wildcard sudo.
Dispatches ONLY the 7 audited rollout subcommands:
  rollout-health <script> <subcmd> [args...]
  activate <family> <40hex-sha> <64hex-sha256> [running|stopped]
  activate-realtime <script> <40hex-sha> <64hex-sha256>
  stage-dir <src_dir> <family> <40hex-sha>
  install-rules <stage_dir> <40hex-sha> <host_blob>
  cleanup-stage <stage_dir>
  baseline-write <baseline_json_path>

Refuses systemd-creds, arbitrary binaries, symlink escapes, or paths outside
/opt/loyal and /tmp/loyal-{rollout,stage,monitoring}.*.
"""
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile

FAMILIES = {
    "backyard", "earn-max", "retail", "observer",
    "telegram", "web", "admin", "stats",
}
STAGE_FAMILIES = FAMILIES | {"realtime", "referral-harvest"}
HEALTH_SUBCMDS = {"migrations", "snapshot", "watch", "database"}
SHA_RE = re.compile(r"^[0-9a-f]{40}$")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
BLOB_RE = re.compile(r"^(none|[0-9a-f]{40})$")
ROLLOUT_DIR_RE = re.compile(r"^/tmp/loyal-rollout\.[A-Za-z0-9]+$")
STAGE_DIR_RE = re.compile(r"^/tmp/loyal-(?:rollout|stage)\.[A-Za-z0-9]+$")
RULES_DIR_RE = re.compile(r"^/tmp/loyal-(?:rollout|monitoring)\.[A-Za-z0-9]+$")
CLEANUP_DIR_RE = re.compile(r"^/tmp/loyal-(?:rollout|stage|monitoring)\.[A-Za-z0-9]+$")
BASELINE_FILE_RE = re.compile(r"^/tmp/loyal-rollout\.[A-Za-z0-9]+/[a-z0-9-]+\.json$")
MAX_BASELINE_BYTES = 1024 * 1024
HEALTH_PATH_RE = re.compile(
    r"^(?:/tmp/loyal-rollout\.[A-Za-z0-9]+|/opt/loyal/releases/[a-z0-9-]+/[0-9a-f]{40})/rollout-health\.py$"
)
REALTIME_ACTIVATE_RE = re.compile(
    r"^(?:/tmp/loyal-rollout\.[A-Za-z0-9]+|/opt/loyal/releases/realtime/[0-9a-f]{40})/activate-realtime\.sh$"
)


def fail(msg):
    sys.stderr.write(f"loyal-ci-exec: {msg}\n")
    sys.exit(1)


def check_args(argv):
    for a in argv:
        if "\x00" in a:
            fail("refused NUL byte in argument")
        if "systemd-creds" in a:
            fail("refused systemd-creds reference")


def expected_release_env():
    val = os.environ.get("LOYAL_DEPLOY_EXPECTED_RELEASE", "")
    if val and not SHA_RE.fullmatch(val):
        fail("invalid LOYAL_DEPLOY_EXPECTED_RELEASE")
    return val


def run_cmd(cmd):
    res = subprocess.run(cmd, shell=False)
    sys.exit(res.returncode)


def cmd_rollout_health(args):
    if len(args) < 2:
        fail("usage: rollout-health <script> <subcmd> [args...]")
    script_raw, subcmd, rest = args[0], args[1], args[2:]
    if subcmd not in HEALTH_SUBCMDS:
        fail(f"unsupported rollout-health subcommand: {subcmd}")
    real = os.path.realpath(script_raw)
    if not HEALTH_PATH_RE.fullmatch(real) or not os.path.isfile(real):
        fail(f"refused rollout-health script outside allowed paths: {script_raw}")
    for tok in rest:
        if tok.startswith("/") and not (
            tok.startswith("/opt/loyal/") or tok.startswith("/tmp/loyal-rollout.")
        ):
            fail(f"refused path argument outside /opt/loyal or /tmp/loyal-rollout.*: {tok}")
    run_cmd(["/usr/bin/python3", "-I", real, subcmd, *rest])


def cmd_activate(args):
    if len(args) not in (3, 4):
        fail("usage: activate <family> <sha> <sha256> [running|stopped]")
    family, sha, digest = args[0], args[1], args[2]
    mode = args[3] if len(args) == 4 else "running"
    if family not in FAMILIES:
        fail(f"unsupported family: {family}")
    if not SHA_RE.fullmatch(sha) or not SHA256_RE.fullmatch(digest):
        fail("invalid sha or sha256")
    if mode not in ("running", "stopped"):
        fail(f"invalid mode: {mode}")
    script = f"/opt/loyal/releases/{family}/{sha}/activate.sh"
    real = os.path.realpath(script)
    if real != script or not os.path.isfile(real):
        fail(f"missing or symlinked activate.sh: {script}")
    cmd = [
        "/usr/bin/systemd-run",
        f"--unit=loyal-deploy-{family}-{sha[:12]}",
        "--quiet", "--wait", "--pipe", "--collect",
        f"--setenv=LOYAL_DEPLOY_EXPECTED_RELEASE={expected_release_env()}",
        "/bin/sh", real, family, sha, digest, mode,
    ]
    run_cmd(cmd)


def cmd_activate_realtime(args):
    if len(args) != 3:
        fail("usage: activate-realtime <script> <sha> <sha256>")
    script_raw, sha, digest = args
    if not SHA_RE.fullmatch(sha) or not SHA256_RE.fullmatch(digest):
        fail("invalid sha or sha256")
    real = os.path.realpath(script_raw)
    if not REALTIME_ACTIVATE_RE.fullmatch(real) or not os.path.isfile(real):
        fail(f"refused activate-realtime script outside allowed paths: {script_raw}")
    cmd = [
        "/usr/bin/systemd-run",
        f"--unit=loyal-deploy-realtime-{sha[:12]}",
        "--quiet", "--wait", "--pipe", "--collect",
        f"--setenv=LOYAL_DEPLOY_EXPECTED_RELEASE={expected_release_env()}",
        "/bin/bash", real, sha, digest,
    ]
    run_cmd(cmd)


def cmd_stage_dir(args):
    if len(args) != 3:
        fail("usage: stage-dir <src_dir> <family> <sha>")
    src_raw, family, sha = args
    if family not in STAGE_FAMILIES:
        fail(f"unsupported family: {family}")
    if not SHA_RE.fullmatch(sha):
        fail("invalid sha")
    src_real = os.path.realpath(src_raw)
    if not STAGE_DIR_RE.fullmatch(src_real) or not os.path.isdir(src_real):
        fail(f"refused stage source outside /tmp/loyal-(rollout|stage).*: {src_raw}")
    dst = f"/opt/loyal/releases/{family}/{sha}"
    os.makedirs(dst, mode=0o755, exist_ok=True)
    for root, dirs, files in os.walk(src_real, followlinks=False):
        rel_root = os.path.relpath(root, src_real)
        target_root = dst if rel_root == "." else os.path.join(dst, rel_root)
        os.makedirs(target_root, mode=0o755, exist_ok=True)
        os.chown(target_root, 0, 0)
        os.chmod(target_root, 0o755)
        for d in dirs:
            p = os.path.join(root, d)
            if os.path.islink(p):
                fail(f"refused symlink inside stage dir: {p}")
        for fn in files:
            src_f = os.path.join(root, fn)
            if os.path.islink(src_f) or not os.path.isfile(src_f):
                fail(f"refused non-regular file inside stage dir: {src_f}")
            dst_f = os.path.join(target_root, fn)
            tmp_f = os.path.join(target_root, f".{fn}.stage")
            shutil.copyfile(src_f, tmp_f)
            os.chown(tmp_f, 0, 0)
            is_exec = fn in ("activate.sh", "activate-realtime.sh") or fn.startswith("loyal-")
            os.chmod(tmp_f, 0o555 if is_exec else 0o644)
            os.replace(tmp_f, dst_f)
    sys.exit(0)


def cmd_install_rules(args):
    if len(args) != 3:
        fail("usage: install-rules <stage_dir> <sha> <host_blob>")
    dir_raw, sha, host_blob = args
    if not SHA_RE.fullmatch(sha) or not BLOB_RE.fullmatch(host_blob):
        fail("invalid sha or host_blob")
    dir_real = os.path.realpath(dir_raw)
    if not RULES_DIR_RE.fullmatch(dir_real) or not os.path.isdir(dir_real):
        fail(f"refused install-rules dir outside /tmp/loyal-(rollout|monitoring).*: {dir_raw}")
    script = os.path.join(dir_real, "install-rules.sh")
    if os.path.realpath(script) != script or not os.path.isfile(script):
        fail(f"missing or symlinked install-rules.sh in {dir_real}")
    cmd = [
        "/usr/bin/systemd-run",
        f"--unit=loyal-deploy-rules-{sha[:12]}",
        "--quiet", "--wait", "--pipe", "--collect",
        "/bin/sh", script, sha, host_blob, dir_real,
    ]
    run_cmd(cmd)


def cmd_cleanup_stage(args):
    if len(args) != 1:
        fail("usage: cleanup-stage <stage_dir>")
    dir_raw = args[0]
    if os.path.islink(dir_raw):
        fail(f"refused symlink cleanup target: {dir_raw}")
    dir_real = os.path.realpath(dir_raw)
    if not CLEANUP_DIR_RE.fullmatch(dir_real) or not os.path.isdir(dir_real):
        fail(f"refused cleanup-stage outside /tmp/loyal-(rollout|stage|monitoring).*: {dir_raw}")
    shutil.rmtree(dir_real)
    sys.exit(0)


def cmd_baseline_write(args):
    if len(args) != 1:
        fail("usage: baseline-write <baseline_json_path>")
    dst_raw = args[0]
    if os.path.islink(dst_raw):
        fail(f"refused symlink baseline path: {dst_raw}")
    parent_raw = os.path.dirname(dst_raw)
    fname = os.path.basename(dst_raw)
    if os.path.islink(parent_raw):
        fail(f"refused symlink baseline directory: {parent_raw}")
    parent_real = os.path.realpath(parent_raw)
    dst_real = os.path.join(parent_real, fname)
    if not ROLLOUT_DIR_RE.fullmatch(parent_real) or not os.path.isdir(parent_real):
        fail(f"refused baseline-write directory outside /tmp/loyal-rollout.*: {dst_raw}")
    if not BASELINE_FILE_RE.fullmatch(dst_real) or fname[:-5] not in STAGE_FAMILIES:
        fail(f"refused invalid baseline filename: {dst_raw}")
    raw = sys.stdin.buffer.read(MAX_BASELINE_BYTES + 1)
    if not raw or len(raw) > MAX_BASELINE_BYTES:
        fail("baseline payload empty or exceeds 1 MiB limit")
    try:
        json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, ValueError):
        fail("baseline payload must be valid UTF-8 JSON")
    fd, tmp_p = tempfile.mkstemp(prefix=f".{fname}.", dir=parent_real)
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(raw)
        os.chmod(tmp_p, 0o644)
        os.replace(tmp_p, dst_real)
        tmp_p = None
    finally:
        if tmp_p and os.path.exists(tmp_p):
            os.unlink(tmp_p)
    sys.exit(0)


def main():
    check_args(sys.argv[1:])
    if len(sys.argv) < 2:
        fail(
            "missing subcommand (expected: rollout-health|activate|activate-realtime|"
            "stage-dir|install-rules|cleanup-stage|baseline-write)"
        )
    sub = sys.argv[1]
    rest = sys.argv[2:]
    if sub == "rollout-health":
        cmd_rollout_health(rest)
    elif sub == "activate":
        cmd_activate(rest)
    elif sub == "activate-realtime":
        cmd_activate_realtime(rest)
    elif sub == "stage-dir":
        cmd_stage_dir(rest)
    elif sub == "install-rules":
        cmd_install_rules(rest)
    elif sub == "cleanup-stage":
        cmd_cleanup_stage(rest)
    elif sub == "baseline-write":
        cmd_baseline_write(rest)
    else:
        fail(f"refused unknown subcommand: {sub}")


if __name__ == "__main__":
    main()
EOF
}

render_sudoers_loyal_ci() {
  cat <<'EOF'
# Narrow non-root deploy sudoers for loyal-ci (managed by deploy/aws/loyal-main-rebuild.sh).
# All rollout execution by loyal-ci (including scripts/production-rollout.py) MUST go through
# the audited root-owned wrapper /usr/local/sbin/loyal-ci-exec:
#   rollout-health, activate, activate-realtime, stage-dir, install-rules,
#   cleanup-stage, baseline-write.
# No /usr/bin/systemd-run wildcard; both systemd-creds and systemd-run are explicitly denied.
Defaults:loyal-ci !requiretty
Defaults:loyal-ci env_keep+="LOYAL_DEPLOY_EXPECTED_RELEASE LOYAL_DEPLOY_ARTIFACT_DIR"

Cmnd_Alias LOYAL_DEPLOY_ALLOW = \
  /usr/local/sbin/loyal-ci-exec rollout-health *, \
  /usr/local/sbin/loyal-ci-exec activate *, \
  /usr/local/sbin/loyal-ci-exec activate-realtime *, \
  /usr/local/sbin/loyal-ci-exec stage-dir *, \
  /usr/local/sbin/loyal-ci-exec install-rules *, \
  /usr/local/sbin/loyal-ci-exec cleanup-stage *, \
  /usr/local/sbin/loyal-ci-exec baseline-write *, \
  /usr/bin/systemctl daemon-reload, \
  /usr/bin/systemctl status loyal-backyard.service, \
  /usr/bin/systemctl status loyal-earn-max.service, \
  /usr/bin/systemctl status loyal-retail.service, \
  /usr/bin/systemctl status loyal-observer.service, \
  /usr/bin/systemctl status loyal-telegram.service, \
  /usr/bin/systemctl status loyal-web.service, \
  /usr/bin/systemctl status loyal-admin.service, \
  /usr/bin/systemctl status loyal-stats.service, \
  /usr/bin/systemctl status loyal-realtime.service, \
  /usr/bin/systemctl is-active loyal-backyard.service, \
  /usr/bin/systemctl is-active loyal-earn-max.service, \
  /usr/bin/systemctl is-active loyal-retail.service, \
  /usr/bin/systemctl is-active loyal-observer.service, \
  /usr/bin/systemctl is-active loyal-telegram.service, \
  /usr/bin/systemctl is-active loyal-web.service, \
  /usr/bin/systemctl is-active loyal-admin.service, \
  /usr/bin/systemctl is-active loyal-stats.service, \
  /usr/bin/systemctl is-active loyal-realtime.service, \
  /usr/bin/systemctl is-enabled cloudflared.service

Cmnd_Alias LOYAL_DEPLOY_DENY = \
  /usr/bin/systemd-creds, \
  /usr/bin/systemd-creds *, \
  /bin/systemd-creds, \
  /bin/systemd-creds *, \
  /usr/bin/systemd-run, \
  /usr/bin/systemd-run *, \
  /bin/systemd-run, \
  /bin/systemd-run *

loyal-ci ALL=(root) NOPASSWD: LOYAL_DEPLOY_ALLOW, !LOYAL_DEPLOY_DENY
EOF
}

render_sshd_hardening() {
  cat <<'EOF'
# Managed by deploy/aws/loyal-main-rebuild.sh
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
AllowUsers ubuntu loyal-ci
EOF
}

cmd_configs() {
  local vpc_ip=''
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --dry-run) DRY=1 ;;
      --box) [[ $# -ge 2 ]] || die "--box requires a value"; BOX=$2; shift ;;
      --vpc-ip) [[ $# -ge 2 ]] || die "--vpc-ip requires an IPv4 address"; vpc_ip=$2; shift ;;
      *) die "configs: unknown argument: $1" ;;
    esac
    shift
  done

  if [[ -n $vpc_ip ]]; then
    validate_private_ipv4 "$vpc_ip" ||
      die "--vpc-ip '$vpc_ip' must be a valid RFC1918 private VPC IPv4 address"
  fi

  local required_files=(
    "$DIR/caddy/Caddyfile"
    "$DIR/clickstack/system-log-ttl.xml"
    "$REPO/deploy/hetzner/cloudflared/config.yml"
    "$DIR/postgres/loyal.conf"
    "$DIR/pgbouncer/loyal.ini"
    "$REPO/deploy/hetzner/monitoring/prometheus.yml"
    "$REPO/deploy/hetzner/monitoring/alertmanager.yml"
    "$REPO/deploy/hetzner/monitoring/loyal.rules.yml"
    "$REPO/deploy/hetzner/monitoring/alertmanager.service.d/telegram.conf"
    "$REPO/deploy/hetzner/monitoring/alertmanager.service.d/xstock-telegram.conf"
    "$REPO/deploy/hetzner/collector/otelcol.yaml"
    "$REPO/deploy/hetzner/collector/otelcol-contrib.service.d/loyal.conf"
    "$REPO/deploy/hetzner/ci-network/loyal-ci.conf"
    "$REPO/deploy/hetzner/ci-network/loyal-ci.nft"
    "$REPO/deploy/hetzner/ci-network/credentials.conf"
    "$DIR/boxes/loyal-main.units/loyal-web.service.d/50-credentials.conf"
    "$DIR/boxes/loyal-main.units/loyal-web-cron@.service.d/50-credentials.conf"
    "$DIR/boxes/loyal-main.units/loyal-admin.service.d/50-credentials.conf"
    "$DIR/boxes/loyal-main.units/loyal-retail.service.d/50-credentials.conf"
    "$DIR/boxes/loyal-main.units/loyal-backyard.service.d/50-credentials.conf"
  )
  local f
  for f in "${required_files[@]}"; do
    [[ -f $f ]] || die "missing audited template: $f"
  done

  local systemd_units=()
  local u base
  for u in "$REPO"/deploy/hetzner/systemd/*.service "$REPO"/deploy/hetzner/systemd/*.timer; do
    [[ -f $u ]] || continue
    base=$(basename "$u")
    # loyal-agent-mcp runs on its own dedicated private EC2 host, never loyal-main.
    [[ $base == loyal-agent-mcp.service ]] && continue
    systemd_units+=("$u")
  done
  for u in "$DIR"/boxes/loyal-main.units/*.service "$DIR"/boxes/loyal-main.units/*.timer; do
    [[ -f $u ]] || continue
    systemd_units+=("$u")
  done

  if ((DRY)); then
    echo "[dry-run] configs target=$BOX vpc_ip=${vpc_ip:-<from-IMDSv2>}"
    echo "  would install /etc/caddy/Caddyfile (from deploy/aws/caddy/Caddyfile: realtime.askloyal.com only)"
    echo "  would install /etc/cloudflared/config.yml (from deploy/hetzner/cloudflared/config.yml: includes observability.askloyal.com -> 127.0.0.1:18080)"
    echo "  would install /etc/loyal-clickstack/system-log-ttl.xml (3-day ClickHouse system log TTL)"
    echo "  would bootstrap Debian PostgreSQL 18 cluster files (/etc/postgresql/18/main/{postgresql.conf,pg_hba.conf,pg_ident.conf,start.conf}) + conf.d/loyal.conf (listen_addresses = 127.0.0.1)"
    echo "  would bootstrap fresh local TLS CA + server cert/key at /etc/loyal-db/tls/{ca.crt,server.crt,server.key} (0640 root:postgres on key) if missing"
    echo "  would install /etc/pgbouncer/loyal.ini (127.0.0.1 + private VPC IP :6432, client_tls_sslmode = require, client_tls_protocols = secure) + bootstrap /etc/pgbouncer/loyal-users.txt if missing"
    echo "  would install Prometheus, Alertmanager, otelcol-contrib, and wg-quick@loyal-ci configs + drop-ins"
    echo "  would install ${#systemd_units[@]} systemd unit/timer files (excluding loyal-agent-mcp.service; preserving /opt/loyal/ops/arm64-images pins), 5 50-credentials.conf drop-ins, and 5 /etc/loyal/*.env templates (if missing), all disabled"
    echo "  would ensure non-root user loyal-ci, audited /usr/local/sbin/loyal-ci-exec (0755 root:root), and narrow /etc/sudoers.d/loyal-ci (0440, visudo -cf, denying systemd-creds and systemd-run)"
    echo "  would install /etc/ssh/sshd_config.d/00-loyal-hardening.conf (PermitRootLogin no, validated with sshd -t -f before commit, reloading ssh.service)"
    echo "  would stream config JSON bundle over stdin (argv < 4096 bytes) and run systemctl daemon-reload (starts/enables nothing)"
    return 0
  fi

  local payload_json sudoers_text sshd_text ci_exec_text
  sudoers_text=$(render_sudoers_loyal_ci)
  sshd_text=$(render_sshd_hardening)
  ci_exec_text=$(render_loyal_ci_exec)

  payload_json=$(python3 -I - "$REPO" "$DIR" "$vpc_ip" "$sudoers_text" "$sshd_text" "$ci_exec_text" "${systemd_units[@]}" <<'PY'
import base64, glob, json, os, sys

repo, aws_dir, vpc_ip, sudoers_text, sshd_text, ci_exec_text = sys.argv[1:7]
units = sys.argv[7:]

def read_b64(path):
    with open(path, "rb") as fh:
        return base64.b64encode(fh.read()).decode("ascii")

def text_b64(text):
    return base64.b64encode(text.encode("utf-8")).decode("ascii")

files = [
    {"dst": "/etc/caddy/Caddyfile", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(aws_dir, "caddy/Caddyfile"))},
    {"dst": "/etc/loyal-clickstack/system-log-ttl.xml", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(aws_dir, "clickstack/system-log-ttl.xml"))},
    {"dst": "/etc/cloudflared/config.yml", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/cloudflared/config.yml"))},
    {"dst": "/etc/postgresql/18/main/conf.d/loyal.conf", "mode": "0644", "own": "postgres:postgres", "b64": read_b64(os.path.join(aws_dir, "postgres/loyal.conf"))},
    {"dst": "/etc/pgbouncer/loyal.ini", "mode": "0640", "own": "root:postgres", "b64": read_b64(os.path.join(aws_dir, "pgbouncer/loyal.ini")), "sub_vpc": True},
    {"dst": "/etc/prometheus/prometheus.yml", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/monitoring/prometheus.yml"))},
    {"dst": "/etc/prometheus/alertmanager.yml", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/monitoring/alertmanager.yml"))},
    {"dst": "/etc/prometheus/loyal.rules.yml", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/monitoring/loyal.rules.yml"))},
    {"dst": "/etc/systemd/system/prometheus-alertmanager.service.d/telegram.conf", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/monitoring/alertmanager.service.d/telegram.conf"))},
    {"dst": "/etc/systemd/system/prometheus-alertmanager.service.d/xstock-telegram.conf", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/monitoring/alertmanager.service.d/xstock-telegram.conf"))},
    {"dst": "/etc/otelcol-contrib/loyal.yaml", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/collector/otelcol.yaml"))},
    {"dst": "/etc/systemd/system/otelcol-contrib.service.d/loyal.conf", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/collector/otelcol-contrib.service.d/loyal.conf"))},
    # WireGuard CI deploy network (wg-quick@loyal-ci)
    {"dst": "/etc/wireguard/loyal-ci.conf", "mode": "0600", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/ci-network/loyal-ci.conf"))},
    {"dst": "/etc/wireguard/loyal-ci.nft", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/ci-network/loyal-ci.nft"))},
    {"dst": "/etc/systemd/system/wg-quick@loyal-ci.service.d/credentials.conf", "mode": "0644", "own": "root:root", "b64": read_b64(os.path.join(repo, "deploy/hetzner/ci-network/credentials.conf"))},
]

# All audited systemd drop-ins under deploy/aws/boxes/loyal-main.units/*.service.d/*.conf.
for src in sorted(glob.glob(os.path.join(aws_dir, "boxes/loyal-main.units", "*.service.d", "*.conf"))):
    unit_dir = os.path.basename(os.path.dirname(src))
    conf_name = os.path.basename(src)
    files.append({
        "dst": f"/etc/systemd/system/{unit_dir}/{conf_name}",
        "mode": "0644",
        "own": "root:root",
        "b64": read_b64(src),
    })

# Mandatory /etc/loyal/*.env templates (non-secret; staged only if missing so operator edits are preserved).
env_templates = {
    "/etc/loyal/loyal-backyard.env": (
        "# Non-secret host configuration for loyal-backyard.service.\n"
        "# Keep BACKYARD_RWA_SELECTOR_LIVE=0 until Rodion policy bundles are active on-chain, then flip to 1.\n"
        "BACKYARD_RWA_SELECTOR_LIVE=0\n"
        "BACKYARD_RWA_SELECTOR_SHADOW=0\n"
        "BACKYARD_LASERSTREAM_ENDPOINT=https://laserstream-mainnet-ewr.helius-rpc.com\n"
    ),
    "/etc/loyal/loyal-earn-max.env": (
        "# Non-secret host configuration for loyal-earn-max.service.\n"
        "# Keep BACKYARD_RWA_SELECTOR_LIVE=0 until Rodion policy bundles are active on-chain, then flip to 1.\n"
        "BACKYARD_RWA_SELECTOR_LIVE=0\n"
        "BACKYARD_RWA_SELECTOR_SHADOW=0\n"
        "BACKYARD_LASERSTREAM_ENDPOINT=https://laserstream-mainnet-ewr.helius-rpc.com\n"
    ),
    "/etc/loyal/loyal-observer.env": (
        "# Non-secret host configuration for loyal-observer.service.\n"
        "LASERSTREAM_ENDPOINT=https://laserstream-mainnet-ewr.helius-rpc.com\n"
        "EARN_MAX_DELEGATE=AZCAa9wd3KyDw96K5NEJPzkYUknb9eBWJECHeDg3eUAU\n"
        "KAMINO_API_BASE=https://api.kamino.finance\n"
        "BALANCE_SWEEP_TARGET_REFRESH_SECONDS=300\n"
        "OBSERVER_READ_MODELS_ENABLED=true\n"
    ),
    "/etc/loyal/loyal-referral-harvest.env": (
        "# Non-secret host configuration for loyal-referral-harvest.service.\n"
        "# Empty HARVEST_EXECUTION_ARGUMENT runs simulation mode unless overridden by 50-execute.conf.\n"
        "REFERRAL_HARVEST_PAYER=GsxHdMD9j95TgjKCgngWsJcKcY8PYAHW1nSg2UgaAUqe\n"
        "HARVEST_EXECUTION_ARGUMENT=\n"
    ),
    "/etc/loyal/loyal-retail.env": (
        "# Non-secret host configuration for loyal-retail.service.\n"
        "# Keep reconcile-only / cross-mint false until cutover, then restore active / true.\n"
        "RETAIL_FAMILIES=multiply,lookup,autodeposit,fleet\n"
        "RETAIL_LOOKUP_MODE=reconcile-only\n"
        "RETAIL_LOOKUP_MAX_LAMPORTS=2000000000\n"
        "RETAIL_LOOKUP_BUDGET_WINDOW=24h\n"
        "RETAIL_CROSS_MINT_ENABLED=false\n"
        "EARN_ROUTER_ENABLE_CROSS_MINT_JUPITER=true\n"
        "BACKYARD_VOLTR_ORCHESTRATION_ENABLED=true\n"
        "BACKYARD_VOLTR_FLEET_VAULT_ID=9071\n"
    ),
}
for dst, body in env_templates.items():
    files.append({
        "dst": dst,
        "mode": "0644",
        "own": "root:root",
        "b64": text_b64(body),
        "if_missing": True,
    })

# Debian PostgreSQL 18 cluster bootstrap files (create_main_cluster=false in loyal-main-prepare.sh).
pg_cluster_files = [
    (
        "/etc/postgresql/18/main/postgresql.conf",
        "0644",
        "postgres:postgres",
        "# Clean-room Debian PostgreSQL 18 cluster config (managed by deploy/aws/loyal-main-rebuild.sh)\n"
        "data_directory = '/srv/postgresql/18/main'\n"
        "hba_file = '/etc/postgresql/18/main/pg_hba.conf'\n"
        "ident_file = '/etc/postgresql/18/main/pg_ident.conf'\n"
        "external_pid_file = '/var/run/postgresql/18-main.pid'\n"
        "unix_socket_directories = '/var/run/postgresql'\n"
        "include_dir = 'conf.d'\n",
        False,
    ),
    (
        "/etc/postgresql/18/main/pg_hba.conf",
        "0640",
        "postgres:postgres",
        "# Clean-room PostgreSQL 18 HBA (loopback + local socket ONLY; scram-sha-256)\n"
        "local   all             postgres                                peer\n"
        "local   all             all                                     scram-sha-256\n"
        "hostssl all             all             127.0.0.1/32            scram-sha-256\n"
        "hostssl all             all             ::1/128                 scram-sha-256\n",
        False,
    ),
    (
        "/etc/postgresql/18/main/pg_ident.conf",
        "0640",
        "postgres:postgres",
        "# Clean-room PostgreSQL 18 ident map\n",
        False,
    ),
    (
        "/etc/postgresql/18/main/start.conf",
        "0644",
        "postgres:postgres",
        "# Managed by deploy/aws/loyal-main-rebuild.sh (unit postgresql@18-main stays disabled until cutover)\n"
        "manual\n",
        False,
    ),
    (
        "/etc/pgbouncer/loyal-users.txt",
        "0640",
        "root:postgres",
        "; Operator-populated SCRAM-SHA-256 role hashes for PgBouncer (/etc/pgbouncer/loyal-users.txt).\n"
        "; Populate after PITR promotion and role password rotation:\n"
        ";   runuser -u postgres -- psql -Atq -c \"SELECT format('\\\"%s\\\" \\\"%s\\\"', rolname, rolpassword) FROM pg_authid WHERE rolcanlogin AND rolpassword IS NOT NULL\" > /etc/pgbouncer/loyal-users.txt\n"
        ";   chown root:postgres /etc/pgbouncer/loyal-users.txt && chmod 0640 /etc/pgbouncer/loyal-users.txt\n",
        True,
    ),
]
for dst, mode, own, body, if_missing in pg_cluster_files:
    entry = {"dst": dst, "mode": mode, "own": own, "b64": text_b64(body)}
    if if_missing:
        entry["if_missing"] = True
    files.append(entry)

for u in units:
    base = os.path.basename(u)
    entry = {
        "dst": "/etc/systemd/system/" + base,
        "mode": "0644",
        "own": "root:root",
        "b64": read_b64(u),
    }
    if base == "loyal-clickstack.service":
        entry["preserve_image"] = "clickstack"
    elif base == "loyal-clickstack-relay.service":
        entry["preserve_image"] = "relay"
    files.append(entry)

payload = {
    "vpc_ip": vpc_ip,
    "sudoers_b64": text_b64(sudoers_text),
    "sshd_b64": text_b64(sshd_text),
    "ci_exec_b64": text_b64(ci_exec_text),
    "files": files,
}
print(json.dumps(payload, separators=(",", ":"), ensure_ascii=True))
PY
)

  # Stream the staging script + JSON bundle over stdin so remote argv stays tiny (< 256 bytes, never E2BIG).
  local remote_cmd="sudo -n bash -s"
  if [[ -n $vpc_ip ]]; then
    remote_cmd+=" -- --vpc-ip $vpc_ip"
  fi

  {
    cat <<'REMOTE_HEAD'
set -euo pipefail
VPC_IP=''
while [[ $# -gt 0 ]]; do
  case "$1" in
    --vpc-ip) VPC_IP=$2; shift 2 ;;
    *) echo "loyal-main-rebuild.sh: unexpected remote arg: $1" >&2; exit 1 ;;
  esac
done

# Ensure non-root deploy user loyal-ci exists
if ! id -u loyal-ci >/dev/null 2>&1; then
  useradd --create-home --shell /bin/bash --comment "Loyal non-root CI deploy user" loyal-ci
  echo "changed: user loyal-ci created"
fi
install -d -m 0700 -o loyal-ci -g loyal-ci /home/loyal-ci/.ssh

# Resolve private VPC IP via IMDSv2 if not provided
imds_ip=''
if [[ -z $VPC_IP ]]; then
  if token=$(curl -fsS -m 5 -X PUT -H "X-aws-ec2-metadata-token-ttl-seconds: 60" http://169.254.169.254/latest/api/token 2>/dev/null); then
    imds_ip=$(curl -fsS -m 5 -H "X-aws-ec2-metadata-token: $token" http://169.254.169.254/latest/meta-data/local-ipv4 2>/dev/null || true)
  fi
fi

tmp_py=$(mktemp /tmp/.loyal-rebuild-configs.XXXXXX.py)
trap 'rm -f "$tmp_py"' EXIT
cat >"$tmp_py" <<'PY'
import base64
import grp
import ipaddress
import json
import os
import pwd
import re
import shutil
import subprocess
import sys
import tempfile

cli_vpc_ip, imds_ip = sys.argv[1], sys.argv[2]
payload = json.load(sys.stdin)
vpc_ip = cli_vpc_ip or payload.get("vpc_ip") or imds_ip

def validate_private_ip(raw):
    try:
        addr = ipaddress.IPv4Address(raw)
    except ValueError:
        sys.exit(f"loyal-main-rebuild.sh: invalid IPv4 address for VPC IP: '{raw}'")
    if not (addr.is_private and not addr.is_loopback and not addr.is_link_local and not addr.is_unspecified):
        sys.exit(f"loyal-main-rebuild.sh: VPC IP '{raw}' is not a valid private RFC1918 IPv4 address")
    return str(addr)

if vpc_ip:
    vpc_ip = validate_private_ip(vpc_ip)

def write_atomic(dst, data, mode_str, own_str):
    parent = os.path.dirname(dst)
    os.makedirs(parent, mode=0o755, exist_ok=True)
    tmp = os.path.join(parent, "." + os.path.basename(dst) + ".rebuild")
    with open(tmp, "wb") as fh:
        fh.write(data)
    user, group = own_str.split(":")
    os.chown(tmp, pwd.getpwnam(user).pw_uid, grp.getgrnam(group).gr_gid)
    os.chmod(tmp, int(mode_str, 8))
    os.replace(tmp, dst)

# 1. Install audited root-owned wrapper /usr/local/sbin/loyal-ci-exec
write_atomic("/usr/local/sbin/loyal-ci-exec", base64.b64decode(payload["ci_exec_b64"]), "0755", "root:root")
print("changed: /usr/local/sbin/loyal-ci-exec (0755 root:root)")

# 2. Install narrow sudoers for loyal-ci after visudo -cf validation
os.makedirs("/etc/sudoers.d", mode=0o755, exist_ok=True)
fd, tmp_sudo = tempfile.mkstemp(prefix=".loyal-ci.", dir="/etc/sudoers.d")
try:
    with os.fdopen(fd, "wb") as fh:
        fh.write(base64.b64decode(payload["sudoers_b64"]))
    os.chown(tmp_sudo, 0, 0)
    os.chmod(tmp_sudo, 0o440)
    res = subprocess.run(["visudo", "-cf", tmp_sudo], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if res.returncode != 0:
        sys.exit(f"loyal-main-rebuild.sh: visudo -cf failed: {res.stderr.decode('utf-8', 'replace')}")
    os.replace(tmp_sudo, "/etc/sudoers.d/loyal-ci")
    tmp_sudo = None
    print("changed: /etc/sudoers.d/loyal-ci installed (visudo verified)")
finally:
    if tmp_sudo and os.path.exists(tmp_sudo):
        os.unlink(tmp_sudo)

# 3. Install OpenSSH 00-loyal-hardening.conf (first-match-wins), validate with sshd -t -f,
#    always verify effective sshd -T (permitrootlogin no), and reload ssh when written, mismatched, or retry-pending.
os.makedirs("/etc/ssh/sshd_config.d", mode=0o755, exist_ok=True)
ssh_dst = "/etc/ssh/sshd_config.d/00-loyal-hardening.conf"
legacy_ssh = "/etc/ssh/sshd_config.d/99-loyal-hardening.conf"
reload_marker = "/run/loyal-sshd-reload-pending"
desired_sshd = base64.b64decode(payload["sshd_b64"])
sshd_bin = shutil.which("sshd") or ("/usr/sbin/sshd" if os.path.exists("/usr/sbin/sshd") else None)
if not sshd_bin:
    sys.exit("loyal-main-rebuild.sh: sshd binary not found to validate 00-loyal-hardening.conf")

needs_write = True
if os.path.isfile(ssh_dst):
    st = os.stat(ssh_dst)
    with open(ssh_dst, "rb") as fh:
        if (st.st_mode & 0o777) == 0o644 and st.st_uid == 0 and st.st_gid == 0 and fh.read() == desired_sshd:
            needs_write = False

tmp_ssh = None
tmp_cfg = None
prev_ssh = None
reload_needed = os.path.exists(reload_marker)
try:
    if needs_write:
        fd, tmp_ssh = tempfile.mkstemp(prefix=".00-loyal-hardening.", dir="/etc/ssh/sshd_config.d")
        with os.fdopen(fd, "wb") as fh:
            fh.write(desired_sshd)
        os.chown(tmp_ssh, 0, 0)
        os.chmod(tmp_ssh, 0o644)
        cfd, tmp_cfg = tempfile.mkstemp(prefix=".sshd-validate.", dir="/tmp")
        with os.fdopen(cfd, "w", encoding="utf-8") as cfh:
            cfh.write(f"Include {tmp_ssh}\nInclude /etc/ssh/sshd_config\n")
        chk = subprocess.run([sshd_bin, "-t", "-f", tmp_cfg], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        if chk.returncode != 0:
            sys.exit(f"loyal-main-rebuild.sh: sshd -t -f pre-commit validation failed: {chk.stderr.decode('utf-8', 'replace')}")
        if os.path.exists(ssh_dst):
            pfd, prev_ssh = tempfile.mkstemp(prefix=".00-loyal-hardening-prev.", dir="/etc/ssh/sshd_config.d")
            os.close(pfd)
            shutil.copy2(ssh_dst, prev_ssh)
        os.replace(tmp_ssh, ssh_dst)
        tmp_ssh = None
        if os.path.exists(legacy_ssh):
            os.unlink(legacy_ssh)
        chk2 = subprocess.run([sshd_bin, "-t", "-f", "/etc/ssh/sshd_config"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        if chk2.returncode != 0:
            if prev_ssh and os.path.exists(prev_ssh):
                os.replace(prev_ssh, ssh_dst)
                prev_ssh = None
            elif os.path.exists(ssh_dst):
                os.unlink(ssh_dst)
            sys.exit(f"loyal-main-rebuild.sh: post-commit sshd -t failed; rolled back: {chk2.stderr.decode('utf-8', 'replace')}")
        with open(reload_marker, "w", encoding="utf-8") as mfh:
            mfh.write("pending\n")
        reload_needed = True
    elif os.path.exists(legacy_ssh):
        os.unlink(legacy_ssh)
        with open(reload_marker, "w", encoding="utf-8") as mfh:
            mfh.write("pending\n")
        reload_needed = True

    eff = subprocess.run([sshd_bin, "-T", "-f", "/etc/ssh/sshd_config"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    eff_lines = [ln.strip() for ln in eff.stdout.decode("utf-8", "replace").splitlines()]
    if eff.returncode != 0 or "permitrootlogin no" not in eff_lines:
        reload_needed = True

    if reload_needed:
        for svc in ("ssh.service", "sshd.service"):
            if subprocess.run(["systemctl", "is-active", "--quiet", svc]).returncode == 0:
                subprocess.run(["systemctl", "reload", svc], check=True)
                break
        eff2 = subprocess.run([sshd_bin, "-T", "-f", "/etc/ssh/sshd_config"], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        eff2_lines = [ln.strip() for ln in eff2.stdout.decode("utf-8", "replace").splitlines()]
        if eff2.returncode != 0 or "permitrootlogin no" not in eff2_lines:
            sys.exit("loyal-main-rebuild.sh: effective sshd -T does not report 'permitrootlogin no' after reload")
        if os.path.exists(reload_marker):
            os.unlink(reload_marker)
        print(f"changed: {ssh_dst} installed (PermitRootLogin no, sshd -t -f + sshd -T validated, ssh reloaded)")
    else:
        print(f"kept: {ssh_dst} (sshd -T reports permitrootlogin no)")
finally:
    for p in (tmp_ssh, tmp_cfg, prev_ssh):
        if p and os.path.exists(p):
            os.unlink(p)

# 4. Read existing /opt/loyal/ops/arm64-images so restaging never clobbers built ClickStack/relay image pins
arm64_images = {}
images_file = "/opt/loyal/ops/arm64-images"
if os.path.isfile(images_file):
    with open(images_file, "r", encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            m = re.fullmatch(r"(clickstack|relay)=(sha256:[0-9a-f]{64})", line)
            if m:
                arm64_images[m.group(1)] = m.group(2)

# Ensure Postgres cluster and data directories have postgres:postgres ownership
pg_uid = pwd.getpwnam("postgres").pw_uid
pg_gid = grp.getgrnam("postgres").gr_gid
for d, mode in (
    ("/etc/postgresql/18/main", 0o755),
    ("/etc/postgresql/18/main/conf.d", 0o755),
    ("/srv/postgresql/18/main", 0o700),
    ("/var/run/postgresql", 0o755),
):
    os.makedirs(d, mode=mode, exist_ok=True)
    os.chown(d, pg_uid, pg_gid)
    os.chmod(d, mode)

PLACEHOLDER_IMAGE = b"sha256:0000000000000000000000000000000000000000000000000000000000000000"

# 5. Stage all configs, units, drop-ins, WireGuard files, and templates
for entry in payload["files"]:
    dst = entry["dst"]
    if entry.get("if_missing") and os.path.exists(dst):
        print(f"kept: {dst} (already exists)")
        continue
    data = base64.b64decode(entry["b64"])
    if entry.get("sub_vpc"):
        if not vpc_ip:
            sys.exit("loyal-main-rebuild.sh: cannot determine private VPC IP for /etc/pgbouncer/loyal.ini (pass --vpc-ip)")
        data = data.replace(b"__LOYAL_MAIN_VPC_IP__", vpc_ip.encode("ascii"))
    img_key = entry.get("preserve_image")
    if img_key and img_key in arm64_images:
        data = data.replace(PLACEHOLDER_IMAGE, arm64_images[img_key].encode("ascii"), 1)
    write_atomic(dst, data, entry["mode"], entry["own"])
    print(f"changed: {dst} ({entry['mode']} {entry['own']})")

# 6. Bootstrap fresh local TLS CA + server cert/key at /etc/loyal-db/tls/{ca.crt,server.crt,server.key} if missing
tls_dir = "/etc/loyal-db/tls"
os.makedirs(tls_dir, mode=0o750, exist_ok=True)
os.chown(tls_dir, 0, pg_gid)
os.chmod(tls_dir, 0o750)
ca_crt = os.path.join(tls_dir, "ca.crt")
srv_crt = os.path.join(tls_dir, "server.crt")
srv_key = os.path.join(tls_dir, "server.key")
if not (os.path.isfile(ca_crt) and os.path.isfile(srv_crt) and os.path.isfile(srv_key)):
    if not vpc_ip:
        sys.exit("loyal-main-rebuild.sh: cannot determine private VPC IP for /etc/loyal-db/tls SAN (pass --vpc-ip)")
    tdir = tempfile.mkdtemp(prefix=".loyal-db-tls.", dir="/tmp")
    try:
        ca_key = os.path.join(tdir, "ca.key")
        ca_out = os.path.join(tdir, "ca.crt")
        srv_key_out = os.path.join(tdir, "server.key")
        srv_csr = os.path.join(tdir, "server.csr")
        srv_out = os.path.join(tdir, "server.crt")
        ext_cfg = os.path.join(tdir, "ext.cnf")
        with open(ext_cfg, "w", encoding="utf-8") as efh:
            efh.write(
                "basicConstraints=CA:FALSE\n"
                "keyUsage=digitalSignature,keyEncipherment\n"
                "extendedKeyUsage=serverAuth\n"
                f"subjectAltName=IP:127.0.0.1,IP:{vpc_ip},DNS:localhost,DNS:loyal-main\n"
            )
        subprocess.run(
            ["openssl", "req", "-x509", "-newkey", "rsa:4096", "-nodes",
             "-keyout", ca_key, "-out", ca_out, "-days", "3650",
             "-subj", "/CN=loyal-main-db-ca"],
            check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        subprocess.run(
            ["openssl", "req", "-newkey", "rsa:4096", "-nodes",
             "-keyout", srv_key_out, "-out", srv_csr,
             "-subj", "/CN=loyal-main"],
            check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        subprocess.run(
            ["openssl", "x509", "-req", "-in", srv_csr, "-CA", ca_out, "-CAkey", ca_key,
             "-CAcreateserial", "-out", srv_out, "-days", "825", "-extfile", ext_cfg],
            check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        for src_p, dst_p, mode_s in (
            (ca_out, ca_crt, "0644"),
            (srv_out, srv_crt, "0644"),
            (srv_key_out, srv_key, "0640"),
        ):
            with open(src_p, "rb") as fh:
                write_atomic(dst_p, fh.read(), mode_s, "root:postgres")
        print("changed: /etc/loyal-db/tls/{ca.crt,server.crt,server.key} generated (0640 root:postgres on key)")
    finally:
        shutil.rmtree(tdir, ignore_errors=True)
else:
    print("kept: /etc/loyal-db/tls/{ca.crt,server.crt,server.key} (already exist)")
PY

python3 -I "$tmp_py" "$VPC_IP" "$imds_ip" <<'__LOYAL_CONFIG_PAYLOAD_EOF__'
REMOTE_HEAD
    printf '%s\n' "$payload_json"
    printf '__LOYAL_CONFIG_PAYLOAD_EOF__\n'
    cat <<'REMOTE_TAIL'
systemctl daemon-reload
echo "configs: staged cleanly (daemon-reload done, no loyal-* services enabled or started)"
REMOTE_TAIL
  } | remote_ssh "$remote_cmd"
}

cmd_secrets() {
  local manifest=$MANIFEST
  local hashes_file=$COMPROMISED_HASHES_FILE
  local op_bin=$OP_BIN

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --dry-run) DRY=1 ;;
      --box) [[ $# -ge 2 ]] || die "--box requires a value"; BOX=$2; shift ;;
      --manifest) [[ $# -ge 2 ]] || die "--manifest requires a file path"; manifest=$2; shift ;;
      --compromised-hashes) [[ $# -ge 2 ]] || die "--compromised-hashes requires a file path"; hashes_file=$2; shift ;;
      --op-bin) [[ $# -ge 2 ]] || die "--op-bin requires a binary name/path"; op_bin=$2; shift ;;
      *) die "secrets: unknown argument: $1" ;;
    esac
    shift
  done

  [[ -f $manifest ]] || die "secrets manifest not found: $manifest"

  if [[ -n $hashes_file ]]; then
    [[ -f $hashes_file ]] || die "COMPROMISED_HASHES_FILE not found: $hashes_file"
  fi

  # Parse and fail-closed validate every row BEFORE touching 1Password or SSH.
  local count=0 unit cred_name cred_path op_ref extra
  while IFS=$'\t' read -r unit cred_name cred_path op_ref extra; do
    [[ -z $unit || $unit == '#'* ]] && continue
    [[ -n $cred_name && -n $cred_path && -n $op_ref && -z ${extra:-} ]] ||
      die "malformed manifest row in $manifest (need 4 tab-separated columns): $unit"
    validate_cred_path "$cred_path"
    if [[ $op_ref != op://* ]]; then
      die "manifest row $unit/$cred_name op_ref must start with op:// (got: $op_ref)"
    fi
    if ((!DRY)) && [[ $op_ref == *"<"* || $op_ref == *"TODO"* ]]; then
      die "manifest row $unit/$cred_name still has placeholder op_ref ($op_ref); populate rotated 1Password references first"
    fi
    count=$((count + 1))
  done <"$manifest"
  ((count > 0)) || die "secrets manifest $manifest has 0 credential rows"

  if ((DRY)); then
    echo "[dry-run] secrets target=$BOX manifest=$manifest entries=$count denylist=${hashes_file:-none}"
    while IFS=$'\t' read -r unit cred_name cred_path op_ref _; do
      [[ -z $unit || $unit == '#'* ]] && continue
      echo "  would seal: unit=$unit name=$cred_name path=$cred_path ref=$op_ref"
    done <"$manifest"
    echo "[dry-run] secrets: $count credential(s) validated (0 stale Neon paths, 0 values read or written)"
    return 0
  fi

  if [[ -z $op_bin ]]; then
    if command -v opx >/dev/null 2>&1; then
      op_bin=opx
    elif command -v op >/dev/null 2>&1; then
      op_bin=op
    else
      die "neither opx nor op found in PATH; install 1Password CLI or pass --op-bin"
    fi
  else
    command -v "$op_bin" >/dev/null 2>&1 || die "1Password CLI '$op_bin' not found"
  fi

  # Stream each secret directly from 1Password -> Python in-memory denylist check -> SSH stdin
  # -> remote `systemd-creds encrypt --with-key=host --name=<cred_name>`. Zero local disk writes,
  # zero secret values printed to stdout/stderr.
  python3 -I - "$manifest" "$hashes_file" "$op_bin" "$SSH_BIN" "$BOX" <<'PY'
import hashlib, os, re, shlex, subprocess, sys

manifest_path, hashes_path, op_bin, ssh_bin, box = sys.argv[1:6]

denylist = set()
if hashes_path:
    with open(hashes_path, "r", encoding="utf-8") as fh:
        for lineno, raw in enumerate(fh, 1):
            line = raw.split("#", 1)[0].strip().lower()
            if not line:
                continue
            if not re.fullmatch(r"[0-9a-f]{64}", line):
                sys.exit(f"loyal-main-rebuild.sh: invalid SHA-256 entry in {hashes_path}:{lineno}")
            denylist.add(line)

rows = []
with open(manifest_path, "r", encoding="utf-8") as fh:
    for raw in fh:
        line = raw.rstrip("\r\n")
        if not line or line.startswith("#"):
            continue
        parts = line.split("\t")
        if len(parts) != 4:
            sys.exit(f"loyal-main-rebuild.sh: malformed manifest line: {parts[0]}")
        unit, cred_name, cred_path, op_ref = parts
        if "loyal-web-app-db.a347" in cred_path or "loyal-web-app-db.owner" in cred_path:
            sys.exit(f"loyal-main-rebuild.sh: refused stale Neon credential path: {cred_path}")
        if not cred_path.startswith("/etc/credstore.encrypted/") or ".." in cred_path:
            sys.exit(f"loyal-main-rebuild.sh: invalid credential path: {cred_path}")
        rows.append((unit, cred_name, cred_path, op_ref))

sealed = 0
for unit, cred_name, cred_path, op_ref in rows:
    res = subprocess.run([op_bin, "read", op_ref], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if res.returncode != 0:
        sys.exit(f"loyal-main-rebuild.sh: {op_bin} read failed for {unit}/{cred_name} (rc={res.returncode})")
    secret = res.stdout
    if not secret.strip():
        sys.exit(f"loyal-main-rebuild.sh: empty secret returned for {unit}/{cred_name}")
    digest_raw = hashlib.sha256(secret).hexdigest()
    digest_stripped = hashlib.sha256(secret.rstrip(b"\r\n")).hexdigest()
    if digest_raw in denylist or digest_stripped in denylist:
        sys.exit(f"loyal-main-rebuild.sh: REFUSED compromised secret for {unit}/{cred_name} ({cred_path}) matching denylist hash")

    remote_script = (
        "set -euo pipefail; "
        "name=$1; dst=$2; dir=$(dirname \"$dst\"); "
        "install -d -m 0700 -o root -g root \"$dir\"; "
        "tmp=$(mktemp \"$dir/.$(basename \"$dst\").XXXXXX\"); "
        "trap 'rm -f \"$tmp\"' EXIT; "
        "systemd-creds encrypt --with-key=host --name=\"$name\" - \"$tmp\"; "
        "chown root:root \"$tmp\"; chmod 0600 \"$tmp\"; "
        "mv -f \"$tmp\" \"$dst\"; trap - EXIT"
    )
    remote_cmd = (
        f"sudo -n bash -c {shlex.quote(remote_script)} _ "
        f"{shlex.quote(cred_name)} {shlex.quote(cred_path)}"
    )
    ssh_res = subprocess.run(
        [ssh_bin, "-o", "BatchMode=yes", box, remote_cmd],
        input=secret,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    # Explicitly drop reference to secret bytes immediately.
    del secret
    if ssh_res.returncode != 0:
        sys.exit(f"loyal-main-rebuild.sh: remote systemd-creds encrypt failed for {unit}/{cred_name} -> {cred_path} (rc={ssh_res.returncode})")
    sealed += 1
    print(f"sealed: unit={unit} name={cred_name} path={cred_path}")

print(f"secrets: {sealed} credential(s) sealed cleanly on {box}")
PY
}

cmd_pitr_restore() {
  local target_time=''
  local cipher_file=''
  local stanza=loyal
  local source_bucket=loyal-pgbackrest-026852303320
  local region=us-east-1

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --dry-run) DRY=1 ;;
      --box) [[ $# -ge 2 ]] || die "--box requires a value"; BOX=$2; shift ;;
      --target-time) [[ $# -ge 2 ]] || die "--target-time requires an ISO8601 timestamp"; target_time=$2; shift ;;
      --cipher-file) [[ $# -ge 2 ]] || die "--cipher-file requires a path"; cipher_file=$2; shift ;;
      --stanza) [[ $# -ge 2 ]] || die "--stanza requires a stanza name"; stanza=$2; shift ;;
      --source-bucket) [[ $# -ge 2 ]] || die "--source-bucket requires an S3 bucket name"; source_bucket=$2; shift ;;
      --region) [[ $# -ge 2 ]] || die "--region requires an AWS region"; region=$2; shift ;;
      *) die "pitr-restore: unknown argument: $1" ;;
    esac
    shift
  done

  [[ -n $target_time ]] || die "pitr-restore requires --target-time <ISO8601>"
  [[ $target_time =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}[T\ ][0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})$ ]] ||
    die "--target-time '$target_time' must be an ISO-8601 UTC/offset timestamp (e.g. 2026-12-18T12:00:00Z)"
  [[ $stanza =~ ^[a-z0-9_-]+$ ]] || die "invalid --stanza '$stanza'"
  [[ $source_bucket =~ ^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$ ]] || die "invalid --source-bucket '$source_bucket'"
  [[ $region =~ ^[a-z]{2}-[a-z-]+-[0-9]$ ]] || die "invalid --region '$region'"

  if [[ -n $cipher_file ]] && ((!DRY)); then
    [[ -f $cipher_file ]] || die "--cipher-file not found: $cipher_file"
  fi

  if ((DRY)); then
    echo "[dry-run] pitr-restore target=$BOX stanza=$stanza source_bucket=$source_bucket region=$region target_time=$target_time cipher_file=${cipher_file:-<on-host:/etc/pgbackrest/conf.d/cipher.conf>}"
    if [[ -n $cipher_file ]]; then
      echo "  would stream $cipher_file -> /etc/pgbackrest/conf.d/cipher.conf (0640 root:postgres, never printed)"
    fi
    echo "  would write restore-only /etc/pgbackrest/pgbackrest.conf (repo1-s3-bucket=$source_bucket, repo1-s3-region=$region, stanza=$stanza)"
    echo "  would verify Debian PostgreSQL 18 cluster files (/etc/postgresql/18/main/{postgresql.conf,pg_hba.conf,pg_ident.conf,start.conf,conf.d/loyal.conf}) and /etc/loyal-db/tls/{ca.crt,server.crt,server.key}"
    echo "  would write /etc/postgresql/18/main/conf.d/zz-99-pitr-no-archive.conf (archive_mode = off, sorts after loyal.conf) before recovery"
    echo "  would stop postgresql@18-main on $BOX if running"
    echo "  would run: runuser -u postgres -- pgbackrest --stanza=$stanza --type=time --target='$target_time' --target-action=promote --archive-mode=off --delta restore"
    echo "  would start postgresql@18-main, wait for pg_is_in_recovery() = f, and verify SHOW listen_addresses = 127.0.0.1 and SHOW archive_mode = off"
    echo "  would leave all loyal-* app units stopped"
    return 0
  fi

  if [[ -n $cipher_file ]]; then
    remote_ssh "sudo -n bash -c 'set -euo pipefail; umask 077; install -d -m 0750 -o root -g postgres /etc/pgbackrest/conf.d; tmp=\$(mktemp /etc/pgbackrest/conf.d/.cipher.XXXXXX); cat >\"\$tmp\"; chown root:postgres \"\$tmp\"; chmod 0640 \"\$tmp\"; mv -f \"\$tmp\" /etc/pgbackrest/conf.d/cipher.conf'" <"$cipher_file"
    echo "changed: /etc/pgbackrest/conf.d/cipher.conf staged (0640 root:postgres)"
  fi

  remote_ssh "sudo -n bash -s -- '$stanza' '$target_time' '$source_bucket' '$region'" <<'REMOTE'
set -euo pipefail
STANZA=$1
TARGET_TIME=$2
SOURCE_BUCKET=$3
REGION=$4

[[ -s /etc/pgbackrest/conf.d/cipher.conf ]] || { echo "pitr-restore: /etc/pgbackrest/conf.d/cipher.conf missing" >&2; exit 1; }
for req in \
  /etc/postgresql/18/main/postgresql.conf \
  /etc/postgresql/18/main/pg_hba.conf \
  /etc/postgresql/18/main/pg_ident.conf \
  /etc/postgresql/18/main/start.conf \
  /etc/postgresql/18/main/conf.d/loyal.conf \
  /etc/loyal-db/tls/ca.crt \
  /etc/loyal-db/tls/server.crt \
  /etc/loyal-db/tls/server.key; do
  [[ -f $req ]] || { echo "pitr-restore: required clean-room file missing: $req (run configs first)" >&2; exit 1; }
done
grep -qxE "listen_addresses = '127\.0\.0\.1'" /etc/postgresql/18/main/conf.d/loyal.conf || { echo "pitr-restore: loyal.conf does not pin listen_addresses = '127.0.0.1'" >&2; exit 1; }

# Stage restore-only /etc/pgbackrest/pgbackrest.conf pointing at the source v1 bucket.
install -d -m 0750 -o root -g postgres /etc/pgbackrest /etc/pgbackrest/conf.d
install -d -m 0750 -o postgres -g postgres /var/lib/pgbackrest /var/log/pgbackrest /var/spool/pgbackrest
tmp_pbr=$(mktemp /etc/pgbackrest/.pgbackrest.XXXXXX)
cat >"$tmp_pbr" <<EOF
# Restore-only pgBackRest config staged by deploy/aws/loyal-main-rebuild.sh pitr-restore.
# Replaced by deploy/aws/backup.sh when switching to the v2 Object-Lock bucket.
[global]
repo1-type=s3
repo1-s3-bucket=$SOURCE_BUCKET
repo1-s3-endpoint=s3.$REGION.amazonaws.com
repo1-s3-region=$REGION
repo1-s3-key-type=auto
repo1-cipher-type=aes-256-cbc
process-max=4
log-path=/var/log/pgbackrest
spool-path=/var/spool/pgbackrest
log-level-console=warn
log-level-file=info

[$STANZA]
repo1-path=/$STANZA
pg1-path=/srv/postgresql/18/main
pg1-port=5432
pg1-socket-path=/var/run/postgresql
EOF
chown root:postgres "$tmp_pbr"
chmod 0640 "$tmp_pbr"
mv -f "$tmp_pbr" /etc/pgbackrest/pgbackrest.conf

# Guarantee recovery/promotion NEVER archives WAL back into the live v1 S3 stanza.
# Filename starts with zz- so ASCII sort order puts it AFTER conf.d/loyal.conf ('z' > 'l').
rm -f /etc/postgresql/18/main/conf.d/99-pitr-no-archive.conf
tmp_noarc=$(mktemp /etc/postgresql/18/main/conf.d/.zz-99-pitr-no-archive.XXXXXX)
cat >"$tmp_noarc" <<'EOF'
# Managed by deploy/aws/loyal-main-rebuild.sh pitr-restore.
# Prevents WAL archival into the source v1 S3 stanza during clean-room recovery/promotion.
# Remove only when switching to the v2 Object-Lock bucket via deploy/aws/backup.sh.
archive_mode = off
archive_command = '/bin/true'
EOF
chown postgres:postgres "$tmp_noarc"
chmod 0644 "$tmp_noarc"
mv -f "$tmp_noarc" /etc/postgresql/18/main/conf.d/zz-99-pitr-no-archive.conf

if systemctl is-active --quiet postgresql@18-main; then
  systemctl stop postgresql@18-main
fi

install -d -m 0700 -o postgres -g postgres /srv/postgresql/18/main
runuser -u postgres -- pgbackrest --stanza="$STANZA" --type=time --target="$TARGET_TIME" --target-action=promote --archive-mode=off --delta restore
systemctl start postgresql@18-main

promoted=0
for _ in $(seq 120); do
  state=$(runuser -u postgres -- psql -XAtq -d postgres -c "SELECT pg_is_in_recovery();" 2>/dev/null || true)
  if [[ $state == f ]]; then
    promoted=1
    break
  fi
  sleep 2
done
((promoted == 1)) || { echo "pitr-restore: PostgreSQL did not finish recovery/promote within timeout" >&2; exit 1; }

listen_addr=$(runuser -u postgres -- psql -XAtq -d postgres -c "SHOW listen_addresses;")
[[ $listen_addr == "127.0.0.1" ]] || { echo "pitr-restore: expected SHOW listen_addresses = '127.0.0.1', got '$listen_addr'" >&2; exit 1; }
arc_mode=$(runuser -u postgres -- psql -XAtq -d postgres -c "SHOW archive_mode;")
[[ $arc_mode == "off" ]] || { echo "pitr-restore: expected SHOW archive_mode = 'off' after PITR promotion, got '$arc_mode'" >&2; exit 1; }

echo "pitr-restore: stanza=$STANZA promoted cleanly at target_time=$TARGET_TIME (listen_addresses=127.0.0.1, archive_mode=off)"
REMOTE
}

cmd_binaries() {
  local artifacts_dir=''
  local launcher_path=''
  local target_sha=''
  local harvest_sha=''

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --dry-run) DRY=1 ;;
      --box) [[ $# -ge 2 ]] || die "--box requires a value"; BOX=$2; shift ;;
      --artifacts) [[ $# -ge 2 ]] || die "--artifacts requires a directory"; artifacts_dir=$2; shift ;;
      --launcher) [[ $# -ge 2 ]] || die "--launcher requires a directory or binary path"; launcher_path=$2; shift ;;
      --sha) [[ $# -ge 2 ]] || die "--sha requires a 40-char git sha"; target_sha=$2; shift ;;
      --harvest-sha) [[ $# -ge 2 ]] || die "--harvest-sha requires a 40-char git sha"; harvest_sha=$2; shift ;;
      *) die "binaries: unknown argument: $1" ;;
    esac
    shift
  done

  [[ -n $artifacts_dir ]] || die "binaries requires --artifacts <dir>"
  [[ -n $launcher_path ]] || die "binaries requires --launcher <dir>"

  if [[ -n $target_sha ]]; then
    [[ $target_sha =~ ^[0-9a-f]{40}$ ]] || die "--sha '$target_sha' must be a 40-hex git commit sha"
  else
    target_sha=$(git -C "$REPO" rev-parse HEAD)
  fi
  if [[ -n $harvest_sha ]]; then
    [[ $harvest_sha =~ ^[0-9a-f]{40}$ ]] || die "--harvest-sha '$harvest_sha' must be a 40-hex git commit sha"
  else
    harvest_sha=$target_sha
  fi

  local resolved_launcher=$launcher_path
  if [[ -d $launcher_path ]]; then
    resolved_launcher="$launcher_path/loyal-env-launcher"
  fi

  if ((DRY)); then
    echo "[dry-run] binaries target=$BOX sha=$target_sha harvest_sha=$harvest_sha artifacts=$artifacts_dir launcher=$resolved_launcher"
    local entry fam bin art src_bin
    for entry in "${FAMILIES[@]}"; do
      read -r fam bin art <<<"$entry"
      src_bin="$artifacts_dir/$target_sha/$art/arm64/$bin"
      if [[ ! -f $src_bin ]]; then
        src_bin="$artifacts_dir/$art/arm64/$bin"
      fi
      if [[ $fam == realtime ]]; then
        echo "  would stage: $fam -> /opt/loyal/releases/$fam/$target_sha/$bin + /opt/loyal/bin/$bin + 40-verified-release.conf (src: $src_bin)"
      elif [[ $fam == web ]]; then
        echo "  would stage: $fam -> /opt/loyal/releases/$fam/$target_sha/{$bin,activate.sh,assets,retain-web-assets.sh} + /opt/loyal/assets/web archive dir (via retain-web-assets.sh) + 40-verified-release.conf (web + web-cron@) (src: $src_bin)"
      else
        echo "  would stage: $fam -> /opt/loyal/releases/$fam/$target_sha/{$bin,activate.sh} + 40-verified-release.conf (src: $src_bin)"
      fi
    done
    local src_harvest="$artifacts_dir/$harvest_sha/referral-harvest/arm64/loyal-referral-harvest"
    if [[ ! -f $src_harvest ]]; then
      src_harvest="$artifacts_dir/referral-harvest/arm64/loyal-referral-harvest"
    fi
    echo "  would stage: referral-harvest -> /opt/loyal/releases/referral-harvest/$harvest_sha/loyal-referral-harvest + /opt/loyal/releases/referral-harvest/current -> $harvest_sha (src: $src_harvest)"
    echo "  would stage: /opt/loyal/bin/loyal-env-launcher (from $resolved_launcher)"
    echo "  would run systemctl daemon-reload (starts/enables nothing)"
    return 0
  fi

  [[ -d $artifacts_dir ]] || die "--artifacts directory not found: $artifacts_dir"
  [[ -f $resolved_launcher ]] || die "arm64 loyal-env-launcher binary not found at: $resolved_launcher"

  local activate_src="$REPO/deploy/hetzner/activate.sh"
  local retain_src="$REPO/deploy/hetzner/retain-web-assets.sh"
  [[ -f $activate_src ]] || die "missing deploy/hetzner/activate.sh"
  [[ -f $retain_src ]] || die "missing deploy/hetzner/retain-web-assets.sh"

  local tmp_scripts
  tmp_scripts=$(mktemp -d "${TMPDIR:-/tmp}/loyal-bin-scripts.XXXXXX")
  # shellcheck disable=SC2064
  trap "rm -f '$tmp_scripts/activate.sh' '$tmp_scripts/retain-web-assets.sh'; rmdir '$tmp_scripts' 2>/dev/null || true" RETURN
  if git -C "$REPO" cat-file -e "$target_sha:deploy/hetzner/activate.sh" 2>/dev/null; then
    git -C "$REPO" show "$target_sha:deploy/hetzner/activate.sh" >"$tmp_scripts/activate.sh"
  else
    cp "$activate_src" "$tmp_scripts/activate.sh"
  fi
  if git -C "$REPO" cat-file -e "$target_sha:deploy/hetzner/retain-web-assets.sh" 2>/dev/null; then
    git -C "$REPO" show "$target_sha:deploy/hetzner/retain-web-assets.sh" >"$tmp_scripts/retain-web-assets.sh"
  else
    cp "$retain_src" "$tmp_scripts/retain-web-assets.sh"
  fi

  local entry fam bin art art_root src_bin web_assets_dir='' checked=' '
  local stage_pairs=()
  for entry in "${FAMILIES[@]}"; do
    read -r fam bin art <<<"$entry"
    if [[ -d "$artifacts_dir/$target_sha/$art/arm64" ]]; then
      art_root="$artifacts_dir/$target_sha/$art/arm64"
    elif [[ -d "$artifacts_dir/$art/arm64" ]]; then
      art_root="$artifacts_dir/$art/arm64"
    else
      die "missing arm64 artifact directory for $fam ($art) under $artifacts_dir"
    fi
    src_bin="$art_root/$bin"
    [[ -f $src_bin ]] || die "missing binary $src_bin"
    if [[ $checked != *" $art_root "* ]]; then
      (
        cd "$art_root"
        if command -v sha256sum >/dev/null 2>&1; then
          sha256sum -c --quiet ./*-SHA256SUMS
        else
          shasum -a 256 -c --quiet ./*-SHA256SUMS
        fi
      ) || die "checksum verification failed in $art_root"
      checked+="$art_root "
    fi
    if [[ $fam == web ]]; then
      web_assets_dir="$art_root/web-assets"
      [[ -d $web_assets_dir ]] || die "missing web-assets directory at $web_assets_dir"
    fi
    stage_pairs+=("$fam|$bin|$src_bin")
  done

  # Verify referral-harvest artifact, release COMMIT identity, and checksum before streaming anything to host.
  local harvest_root='' harvest_bin='' harvest_commit=''
  if [[ -d "$artifacts_dir/$harvest_sha/referral-harvest" ]]; then
    harvest_root="$artifacts_dir/$harvest_sha/referral-harvest"
  elif [[ -d "$artifacts_dir/referral-harvest" ]]; then
    harvest_root="$artifacts_dir/referral-harvest"
  else
    die "missing referral-harvest artifact directory under $artifacts_dir"
  fi
  [[ -f "$harvest_root/COMMIT" ]] || die "missing referral-harvest COMMIT file at $harvest_root/COMMIT"
  harvest_commit=$(tr -d '[:space:]' <"$harvest_root/COMMIT")
  [[ $harvest_commit == "$harvest_sha" ]] ||
    die "referral-harvest COMMIT mismatch in $harvest_root/COMMIT: got '$harvest_commit', expected '$harvest_sha'"
  harvest_bin="$harvest_root/arm64/loyal-referral-harvest"
  [[ -f $harvest_bin ]] || die "missing referral-harvest binary at $harvest_bin"
  if [[ -f "$harvest_root/SHA256SUMS" ]]; then
    (
      cd "$harvest_root"
      arm_line=$(grep -E '^[0-9a-f]{64}[[:space:]]+arm64/loyal-referral-harvest$' SHA256SUMS || true)
      [[ -n $arm_line ]] || exit 1
      commit_line=$(grep -E '^[0-9a-f]{64}[[:space:]]+COMMIT$' SHA256SUMS || true)
      if command -v sha256sum >/dev/null 2>&1; then
        printf '%s\n' "$arm_line" | sha256sum -c --quiet -
        [[ -z $commit_line ]] || printf '%s\n' "$commit_line" | sha256sum -c --quiet -
      else
        printf '%s\n' "$arm_line" | shasum -a 256 -c --quiet -
        [[ -z $commit_line ]] || printf '%s\n' "$commit_line" | shasum -a 256 -c --quiet -
      fi
    ) || die "checksum verification failed for referral-harvest in $harvest_root"
  elif compgen -G "$harvest_root/arm64/*-SHA256SUMS" >/dev/null; then
    (
      cd "$harvest_root/arm64"
      if command -v sha256sum >/dev/null 2>&1; then
        sha256sum -c --quiet ./*-SHA256SUMS
      else
        shasum -a 256 -c --quiet ./*-SHA256SUMS
      fi
    ) || die "checksum verification failed for referral-harvest in $harvest_root/arm64"
  else
    die "missing SHA256SUMS for referral-harvest under $harvest_root"
  fi

  # Stream each verified binary, activate.sh, web assets, and drop-in cleanly to target host
  for entry in "${stage_pairs[@]}"; do
    IFS='|' read -r fam bin src_bin <<<"$entry"
    local dst_dir="/opt/loyal/releases/$fam/$target_sha"
    remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root \"$dst_dir\"; tmp=\$(mktemp \"$dst_dir/.$bin.XXXXXX\"); cat >\"\$tmp\"; chown root:root \"\$tmp\"; chmod 0555 \"\$tmp\"; mv -f \"\$tmp\" \"$dst_dir/$bin\"'" <"$src_bin"
    if [[ $fam == realtime ]]; then
      remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root /opt/loyal/bin /etc/systemd/system/loyal-realtime.service.d; install -m 0555 -o root -g root \"$dst_dir/$bin\" /opt/loyal/bin/$bin; printf \"[Service]\\nEnvironment=LOYAL_IMAGE_VERSION=sha-%s\\n\" \"$target_sha\" >/etc/systemd/system/loyal-realtime.service.d/40-verified-release.conf; chmod 0644 /etc/systemd/system/loyal-realtime.service.d/40-verified-release.conf'" </dev/null
    else
      remote_ssh "sudo -n bash -c 'set -euo pipefail; tmp=\$(mktemp \"$dst_dir/.activate.sh.XXXXXX\"); cat >\"\$tmp\"; chown root:root \"\$tmp\"; chmod 0555 \"\$tmp\"; mv -f \"\$tmp\" \"$dst_dir/activate.sh\"'" <"$tmp_scripts/activate.sh"
      remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root \"/etc/systemd/system/loyal-$fam.service.d\"; printf \"[Service]\\nExecStart=\\nExecStart=%s/%s\\n\" \"$dst_dir\" \"$bin\" >\"/etc/systemd/system/loyal-$fam.service.d/40-verified-release.conf\"; chmod 0644 \"/etc/systemd/system/loyal-$fam.service.d/40-verified-release.conf\"'" </dev/null
      if [[ $fam == web ]]; then
        (cd "$web_assets_dir" && tar -cf - .) |
          remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root \"$dst_dir/assets\"; tar -C \"$dst_dir/assets\" --no-same-owner -xf -; chown -R root:root \"$dst_dir/assets\"; find \"$dst_dir/assets\" -type d -exec chmod 0755 {} +; find \"$dst_dir/assets\" -type f -exec chmod 0644 {} +'"
        remote_ssh "sudo -n bash -c 'set -euo pipefail; tmp=\$(mktemp \"$dst_dir/.retain-web-assets.sh.XXXXXX\"); cat >\"\$tmp\"; chown root:root \"\$tmp\"; chmod 0644 \"\$tmp\"; mv -f \"\$tmp\" \"$dst_dir/retain-web-assets.sh\"; if [[ -L /opt/loyal/assets/web ]]; then rm -f /opt/loyal/assets/web; fi; install -d -m 0755 -o root -g root /opt/loyal/assets /opt/loyal/assets/web; /bin/sh \"$dst_dir/retain-web-assets.sh\" \"$dst_dir/assets\" /opt/loyal/assets/web'" <"$tmp_scripts/retain-web-assets.sh"
        remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root /etc/systemd/system/loyal-web-cron@.service.d; printf \"[Service]\\nExecStart=\\nExecStart=%s/%s cron %%i\\n\" \"$dst_dir\" \"$bin\" >/etc/systemd/system/loyal-web-cron@.service.d/40-verified-release.conf; chmod 0644 /etc/systemd/system/loyal-web-cron@.service.d/40-verified-release.conf'" </dev/null
      fi
    fi
    echo "staged: $fam -> $dst_dir/$bin"
  done

  # Stage referral-harvest binary + current symlink
  local harvest_dst="/opt/loyal/releases/referral-harvest/$harvest_sha"
  remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root \"$harvest_dst\"; tmp=\$(mktemp \"$harvest_dst/.loyal-referral-harvest.XXXXXX\"); cat >\"\$tmp\"; chown root:root \"\$tmp\"; chmod 0555 \"\$tmp\"; mv -f \"\$tmp\" \"$harvest_dst/loyal-referral-harvest\"; ln -sfn \"$harvest_sha\" /opt/loyal/releases/referral-harvest/current'" <"$harvest_bin"
  echo "staged: referral-harvest -> $harvest_dst/loyal-referral-harvest (current -> $harvest_sha)"

  remote_ssh "sudo -n bash -c 'set -euo pipefail; install -d -m 0755 -o root -g root /opt/loyal/bin; tmp=\$(mktemp /opt/loyal/bin/.loyal-env-launcher.XXXXXX); cat >\"\$tmp\"; chown root:root \"\$tmp\"; chmod 0555 \"\$tmp\"; mv -f \"\$tmp\" /opt/loyal/bin/loyal-env-launcher; systemctl daemon-reload'" <"$resolved_launcher"
  echo "binaries: staged cleanly on $BOX for sha=$target_sha harvest_sha=$harvest_sha"
}

cmd_verify_staged() {
  local manifest=$MANIFEST
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --dry-run) DRY=1 ;;
      --box) [[ $# -ge 2 ]] || die "--box requires a value"; BOX=$2; shift ;;
      --manifest) [[ $# -ge 2 ]] || die "--manifest requires a file path"; manifest=$2; shift ;;
      *) die "verify-staged: unknown argument: $1" ;;
    esac
    shift
  done

  [[ -f $manifest ]] || die "secrets manifest not found: $manifest"

  # Local template & manifest sanity checks always run (both dry-run and live).
  local caddy_text cf_text pg_text pgb_text
  caddy_text=$(cat "$DIR/caddy/Caddyfile")
  grep -Fq "realtime.askloyal.com" <<<"$caddy_text" || die "local Caddyfile missing realtime.askloyal.com"
  if grep -Eiq "observability|clickstack|sslip\.io" <<<"$caddy_text"; then
    die "local Caddyfile must not contain observability/ClickStack/sslip.io routes"
  fi
  cf_text=$(cat "$REPO/deploy/hetzner/cloudflared/config.yml")
  grep -Fq "observability.askloyal.com" <<<"$cf_text" || die "local cloudflared/config.yml missing observability.askloyal.com"
  pg_text=$(cat "$DIR/postgres/loyal.conf")
  grep -qE "^listen_addresses = '127\.0\.0\.1'" <<<"$pg_text" || die "local postgres/loyal.conf must bind 127.0.0.1 only"
  pgb_text=$(cat "$DIR/pgbouncer/loyal.ini")
  grep -qE "^client_tls_sslmode = require" <<<"$pgb_text" || die "local pgbouncer/loyal.ini must enforce client_tls_sslmode = require"
  grep -qE "^client_tls_protocols = secure" <<<"$pgb_text" || die "local pgbouncer/loyal.ini must enforce client_tls_protocols = secure"

  local manifest_paths='' unit cred_name cred_path op_ref count=0
  while IFS=$'\t' read -r unit cred_name cred_path op_ref _; do
    [[ -z $unit || $unit == '#'* ]] && continue
    validate_cred_path "$cred_path"
    manifest_paths+="${cred_name}"$'\t'"${cred_path}"$'\n'
    count=$((count + 1))
  done <"$manifest"
  ((count > 0)) || die "manifest $manifest has 0 credential rows"

  if ((DRY)); then
    echo "[dry-run] verify-staged target=$BOX manifest=$manifest ($count credentials)"
    echo "  ok local: Caddyfile serves realtime.askloyal.com only (zero observability/ClickStack)"
    echo "  ok local: cloudflared/config.yml routes observability.askloyal.com -> 127.0.0.1:18080"
    echo "  ok local: postgres/loyal.conf binds 127.0.0.1 only; pgbouncer/loyal.ini enforces client_tls_sslmode = require and client_tls_protocols = secure"
    echo "  ok local: manifest validated ($count entries, zero .a347/.owner Neon entries)"
    echo "  would verify on $BOX: all $count sealed credentials exist (0600 root:root) and decrypt (rc=0, values never printed)"
    echo "  would verify on $BOX: zero .a347/.owner files under /etc/credstore.encrypted"
    echo "  would verify on $BOX: /usr/local/sbin/loyal-ci-exec (0755 root:root) and /etc/sudoers.d/loyal-ci passes visudo -cf, denies systemd-creds, and has no systemd-run wildcard"
    echo "  would verify on $BOX: /etc/ssh/sshd_config.d/00-loyal-hardening.conf has PermitRootLogin no and sshd -T reports permitrootlogin no"
    echo "  would verify on $BOX: zero loyal-* units enabled or active and caddy, cloudflared, wg-quick@loyal-ci disabled/inactive prior to cutover"
    return 0
  fi

  # Stream manifest rows over stdin (zero large payloads in argv).
  {
    cat <<'REMOTE_HEAD'
set -euo pipefail
fail=0

# 1. Zero stale Neon credential files
stale=$(find /etc/credstore.encrypted -type f \( -name '*.a347' -o -name '*.owner' \) 2>/dev/null || true)
if [[ -n $stale ]]; then
  echo "FAIL stale-neon: found forbidden files: $stale" >&2
  fail=1
else
  echo "ok stale-neon: 0 .a347/.owner files"
fi

# 2. Every manifest credential exists 0600 root:root and decrypts cleanly
creds_checked=0
while IFS=$'\t' read -r name path; do
  [[ -n $name ]] || continue
  creds_checked=$((creds_checked + 1))
  if [[ ! -f $path ]]; then
    echo "FAIL cred-missing: $path ($name)" >&2
    fail=1
    continue
  fi
  meta=$(stat -c '%a %U:%G' "$path")
  if [[ $meta != "600 root:root" ]]; then
    echo "FAIL cred-mode: $path is '$meta', want '600 root:root'" >&2
    fail=1
  fi
  if ! systemd-creds decrypt --name="$name" "$path" - >/dev/null 2>&1; then
    echo "FAIL cred-decrypt: $path ($name)" >&2
    fail=1
  fi
done <<'__LOYAL_MANIFEST_EOF__'
REMOTE_HEAD
    printf '%s' "$manifest_paths"
    printf '__LOYAL_MANIFEST_EOF__\n'
    cat <<'REMOTE_TAIL'
echo "ok creds: checked $creds_checked manifest credential(s)"

# 3. Caddyfile, cloudflared, Postgres, PgBouncer (every file guarded so missing files record fail=1)
if [[ -f /etc/caddy/Caddyfile ]]; then
  caddy_host=$(cat /etc/caddy/Caddyfile)
  if grep -Fq "realtime.askloyal.com" <<<"$caddy_host" && ! grep -Eiq "observability|clickstack|sslip\.io" <<<"$caddy_host"; then
    echo "ok caddy: realtime.askloyal.com only"
  else
    echo "FAIL caddy: /etc/caddy/Caddyfile failed surface check" >&2
    fail=1
  fi
else
  echo "FAIL caddy: /etc/caddy/Caddyfile missing" >&2
  fail=1
fi

if [[ -f /etc/cloudflared/config.yml ]]; then
  cf_host=$(cat /etc/cloudflared/config.yml)
  if grep -Fq "observability.askloyal.com" <<<"$cf_host"; then
    echo "ok cloudflared: routes observability.askloyal.com"
  else
    echo "FAIL cloudflared: missing observability.askloyal.com" >&2
    fail=1
  fi
else
  echo "FAIL cloudflared: /etc/cloudflared/config.yml missing" >&2
  fail=1
fi

if [[ -f /etc/postgresql/18/main/conf.d/loyal.conf ]]; then
  pg_host=$(cat /etc/postgresql/18/main/conf.d/loyal.conf)
  if grep -qE "^listen_addresses = '127\.0\.0\.1'" <<<"$pg_host"; then
    echo "ok postgres: listen_addresses = '127.0.0.1'"
  else
    echo "FAIL postgres: listen_addresses is not 127.0.0.1" >&2
    fail=1
  fi
else
  echo "FAIL postgres: /etc/postgresql/18/main/conf.d/loyal.conf missing" >&2
  fail=1
fi

if [[ -f /etc/pgbouncer/loyal.ini ]]; then
  pgb_host=$(cat /etc/pgbouncer/loyal.ini)
  if grep -qE "^client_tls_sslmode = require" <<<"$pgb_host" && grep -qE "^client_tls_protocols = secure" <<<"$pgb_host" && ! grep -Fq "__LOYAL_MAIN_VPC_IP__" <<<"$pgb_host"; then
    echo "ok pgbouncer: client_tls_sslmode = require, client_tls_protocols = secure, and VPC IP substituted"
  else
    echo "FAIL pgbouncer: TLS mode/protocols missing or __LOYAL_MAIN_VPC_IP__ unsubstituted" >&2
    fail=1
  fi
else
  echo "FAIL pgbouncer: /etc/pgbouncer/loyal.ini missing" >&2
  fail=1
fi

# 4. Sudoers, loyal-ci-exec wrapper, and SSH hardening (including effective sshd -T check)
if [[ -f /usr/local/sbin/loyal-ci-exec ]]; then
  exec_meta=$(stat -c '%a %U:%G' /usr/local/sbin/loyal-ci-exec)
  if [[ $exec_meta == "755 root:root" ]]; then
    echo "ok ci-exec: /usr/local/sbin/loyal-ci-exec (755 root:root)"
  else
    echo "FAIL ci-exec: /usr/local/sbin/loyal-ci-exec is '$exec_meta', want '755 root:root'" >&2
    fail=1
  fi
else
  echo "FAIL ci-exec: /usr/local/sbin/loyal-ci-exec missing" >&2
  fail=1
fi

if [[ -f /etc/sudoers.d/loyal-ci ]]; then
  sudoers_host=$(cat /etc/sudoers.d/loyal-ci)
  allow_block=$(awk '/^Cmnd_Alias LOYAL_DEPLOY_ALLOW/,/^$/' <<<"$sudoers_host")
  if visudo -cf /etc/sudoers.d/loyal-ci >/dev/null 2>&1 \
    && grep -Fq "!LOYAL_DEPLOY_DENY" <<<"$sudoers_host" \
    && grep -Fq "systemd-creds" <<<"$sudoers_host" \
    && grep -Fq "/usr/local/sbin/loyal-ci-exec" <<<"$allow_block" \
    && grep -Fq "/usr/local/sbin/loyal-ci-exec cleanup-stage" <<<"$allow_block" \
    && grep -Fq "/usr/local/sbin/loyal-ci-exec baseline-write" <<<"$allow_block" \
    && ! grep -Fq "systemd-run" <<<"$allow_block"; then
    echo "ok sudoers: /etc/sudoers.d/loyal-ci valid, uses loyal-ci-exec, denies systemd-creds, no systemd-run allow"
  else
    echo "FAIL sudoers: /etc/sudoers.d/loyal-ci invalid, missing deny, or allows systemd-run" >&2
    fail=1
  fi
else
  echo "FAIL sudoers: /etc/sudoers.d/loyal-ci missing" >&2
  fail=1
fi

if [[ -f /etc/ssh/sshd_config.d/00-loyal-hardening.conf ]]; then
  sshd_file=$(cat /etc/ssh/sshd_config.d/00-loyal-hardening.conf)
  if grep -qE "^PermitRootLogin no$" <<<"$sshd_file"; then
    echo "ok sshd-file: /etc/ssh/sshd_config.d/00-loyal-hardening.conf has PermitRootLogin no"
  else
    echo "FAIL sshd-file: PermitRootLogin no missing from /etc/ssh/sshd_config.d/00-loyal-hardening.conf" >&2
    fail=1
  fi
else
  echo "FAIL sshd-file: /etc/ssh/sshd_config.d/00-loyal-hardening.conf missing" >&2
  fail=1
fi

if command -v sshd >/dev/null 2>&1; then
  sshd_eff=$(sshd -T 2>/dev/null || true)
  if grep -qE "^permitrootlogin no$" <<<"$sshd_eff"; then
    echo "ok sshd-effective: sshd -T reports permitrootlogin no"
  else
    echo "FAIL sshd-effective: sshd -T does not report permitrootlogin no" >&2
    fail=1
  fi
else
  echo "FAIL sshd-effective: sshd binary not found to verify effective PermitRootLogin" >&2
  fail=1
fi

# 5. Zero loyal-* units enabled or active, and ingress/CI tunnel units disabled+inactive prior to cutover
en=$(systemctl list-unit-files 'loyal-*' --state=enabled --no-legend | wc -l)
ac=$(systemctl list-units 'loyal-*' --all --no-legend --state=active,activating,reloading | wc -l)
if [[ $en -eq 0 && $ac -eq 0 ]]; then
  echo "ok units: 0 loyal-* units enabled, 0 active"
else
  echo "FAIL units: enabled=$en active=$ac (expected 0/0 before cutover)" >&2
  fail=1
fi

for u in caddy.service cloudflared.service wg-quick@loyal-ci.service; do
  u_en=$(systemctl is-enabled "$u" 2>/dev/null || true)
  u_ac=$(systemctl is-active "$u" 2>/dev/null || true)
  if [[ ( $u_en == disabled || $u_en == static || $u_en == masked ) && $u_ac == inactive ]]; then
    echo "ok pre-cutover: $u ($u_en/$u_ac)"
  else
    echo "FAIL pre-cutover: $u is enabled='$u_en' active='$u_ac' (expected disabled/inactive before cutover)" >&2
    fail=1
  fi
done

exit "$fail"
REMOTE_TAIL
  } | remote_ssh "sudo -n bash -s"
}

# Parse leading global flags (--dry-run, --box <host>) before subcommand
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY=1; shift ;;
    --box) [[ $# -ge 2 ]] || die "--box requires a value"; BOX=$2; shift 2 ;;
    -h | --help) usage ;;
    *) break ;;
  esac
done

SUBCMD=${1:-}
[[ -n $SUBCMD ]] || usage
shift

case "$SUBCMD" in
  configs) cmd_configs "$@" ;;
  secrets) cmd_secrets "$@" ;;
  pitr-restore) cmd_pitr_restore "$@" ;;
  binaries) cmd_binaries "$@" ;;
  verify-staged) cmd_verify_staged "$@" ;;
  *) echo "loyal-main-rebuild.sh: unknown subcommand '$SUBCMD'" >&2; usage ;;
esac
