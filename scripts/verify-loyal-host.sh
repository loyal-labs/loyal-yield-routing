#!/usr/bin/env bash
# Deterministic, read-only host and AWS security verifier.
# Emits a machine-readable JSON receipt {"verdict":"PASS|FAIL","host":"...","checks":[...]} and exits 0 only when ALL checks pass.
# Invalid CLI arguments emit {"verdict":"FAIL","error":"..."} on stdout and exit 2.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
export VERIFY_DEFAULT_PROFILE="${LOYAL_AWS_PROFILE:-${AWS_PROFILE:-loyal-team}}"
export VERIFY_DEFAULT_REGION="${AWS_REGION:-us-east-1}"
export VERIFY_DEFAULT_LOG_GROUP="${LOYAL_AUDIT_LOG_GROUP:-loyal-audit}"
export VERIFY_DEFAULT_KMS_VPCE_ID="${LOYAL_KMS_VPCE_ID:-}"
export VERIFY_AWS_BIN="${VERIFY_AWS_BIN:-aws}"
export VERIFY_TEAM_SH="${VERIFY_TEAM_SH:-$ROOT/deploy/aws/team.sh}"
export VERIFY_CURL_BIN="${VERIFY_CURL_BIN:-curl}"

exec python3 - "$@" <<'PY'
import base64
import datetime as dt
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import urllib.parse

AWS_BIN = os.environ["VERIFY_AWS_BIN"]
TEAM_SH = os.environ["VERIFY_TEAM_SH"]
CURL_BIN = os.environ["VERIFY_CURL_BIN"]

BACKUP_BUCKET = "loyal-pgbackrest-v2-026852303320"
LATEST_BACKUP_KEY = "loyal/backup/loyal/latest"
LATEST_BACKUP_ARN = f"arn:aws:s3:::{BACKUP_BUCKET}/{LATEST_BACKUP_KEY}"
OBSERVABILITY_URL = "https://observability.askloyal.com"
MCP_READYZ_URL = "https://mcp.askloyal.com/readyz"
OLD_JWT_PROBE_URL = "https://app.askloyal.com/api/smart-accounts/overview/base"
ADMIN_BOX = "loyal-main"
ADMIN_LOOPBACK_LOGIN_URL = "http://127.0.0.1:10081/auth/login"
OLD_ADMIN_HOST = "admin.askloyal.com"
ADMIN_URLS = ("https://admin.askloyal.com", "https://admin-next.askloyal.com")
ACCESS_LOGIN_HOST = "rapid-morning-a388.cloudflareaccess.com"
DB_HEALTH_MAX_AGE_SECONDS = 86400
DB_HEALTH_FUTURE_SKEW_SECONDS = 300


def usage_exit():
    sys.stderr.write(
        "usage: verify-loyal-host.sh --host <loyal-main|loyal-agent-mcp> "
        "[--profile <aws-profile>] [--region <aws-region>] [--since-utc <ISO8601>] "
        "[--log-group <name>] [--kms-vpce-id <vpce-id>] "
        "[--old-jwt-file <path>] [--old-admin-pass-file <path>] [--admin-user <user>]\n"
        "Deterministic, read-only verifier emitting JSON on stdout. Exits 0 on PASS, 1 on FAIL, 2 on invalid args.\n"
        "Hooks for offline testing: VERIFY_AWS_BIN, VERIFY_TEAM_SH, VERIFY_CURL_BIN.\n"
    )
    raise SystemExit(2)


def fail_args(msg):
    print(json.dumps({"verdict": "FAIL", "error": msg}))
    raise SystemExit(2)


def parse_args(argv):
    opts = {
        "host": "",
        "profile": os.environ["VERIFY_DEFAULT_PROFILE"],
        "region": os.environ["VERIFY_DEFAULT_REGION"],
        "since_utc": "",
        "log_group": os.environ["VERIFY_DEFAULT_LOG_GROUP"],
        "kms_vpce_id": os.environ["VERIFY_DEFAULT_KMS_VPCE_ID"],
        "old_jwt_file": "",
        "old_admin_pass_file": "",
        "admin_user": "admin",
    }
    value_flags = {
        "--host": "host",
        "--profile": "profile",
        "--region": "region",
        "--since-utc": "since_utc",
        "--log-group": "log_group",
        "--kms-vpce-id": "kms_vpce_id",
        "--old-jwt-file": "old_jwt_file",
        "--old-admin-pass-file": "old_admin_pass_file",
        "--admin-user": "admin_user",
    }
    i = 0
    while i < len(argv):
        arg = argv[i]
        if arg in ("-h", "--help"):
            usage_exit()
        if "=" in arg:
            flag, val = arg.split("=", 1)
            if flag not in value_flags:
                fail_args(f"unknown argument: {flag}")
            opts[value_flags[flag]] = val
            i += 1
        elif arg in value_flags:
            if i + 1 >= len(argv):
                fail_args(f"missing value for {arg}")
            opts[value_flags[arg]] = argv[i + 1]
            i += 2
        else:
            fail_args(f"unknown argument: {arg}")

    if opts["host"] not in ("loyal-main", "loyal-agent-mcp"):
        fail_args("--host must be loyal-main or loyal-agent-mcp")
    if not opts["profile"].strip():
        fail_args("--profile must not be empty")
    if not opts["region"].strip():
        fail_args("--region must not be empty")
    if not opts["log_group"].strip():
        fail_args("--log-group must not be empty")
    if not opts["admin_user"].strip():
        fail_args("--admin-user must not be empty")
    if opts["kms_vpce_id"] and not re.fullmatch(r"vpce-[a-z0-9]+", opts["kms_vpce_id"]):
        fail_args(f"invalid --kms-vpce-id '{opts['kms_vpce_id']}'")
    return opts


OPTS = parse_args(sys.argv[1:])
HOST = OPTS["host"]
PROFILE = OPTS["profile"].strip()
REGION = OPTS["region"].strip()
SINCE_UTC_RAW = OPTS["since_utc"].strip()
LOG_GROUP = OPTS["log_group"].strip()
KMS_VPCE_ID = OPTS["kms_vpce_id"].strip()
OLD_JWT_FILE = OPTS["old_jwt_file"].strip()
OLD_ADMIN_PASS_FILE = OPTS["old_admin_pass_file"].strip()
ADMIN_USER = OPTS["admin_user"].strip()


def resolve_since_utc(raw):
    if not raw:
        parsed = dt.datetime.now(dt.timezone.utc) - dt.timedelta(hours=24)
        return parsed.strftime("%Y-%m-%dT%H:%M:%SZ"), int(parsed.timestamp() * 1000)
    try:
        parsed = dt.datetime.fromisoformat(raw.replace("Z", "+00:00"))
    except ValueError as exc:
        raise ValueError(f"invalid --since-utc '{raw}': {exc}") from exc
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=dt.timezone.utc)
    parsed_utc = parsed.astimezone(dt.timezone.utc)
    return parsed_utc.strftime("%Y-%m-%dT%H:%M:%SZ"), int(parsed_utc.timestamp() * 1000)


def run_cmd(args, stdin_text=None, env_extra=None, timeout=60):
    env = os.environ.copy()
    env["AWS_PAGER"] = ""
    env["AWS_EC2_METADATA_DISABLED"] = "true"
    if env_extra:
        env.update(env_extra)
    proc = subprocess.run(
        args,
        input=stdin_text,
        capture_output=True,
        text=True,
        timeout=timeout,
        env=env,
    )
    if proc.returncode != 0:
        err = (proc.stderr or proc.stdout or "").strip().splitlines()
        msg = err[0] if err else f"exit {proc.returncode}"
        raise RuntimeError(f"{Path(args[0]).name} failed: {msg}")
    return proc.stdout


def aws_json(*args):
    cmd = [AWS_BIN, "--profile", PROFILE, "--region", REGION, *args, "--output", "json"]
    out = run_cmd(cmd)
    try:
        return json.loads(out)
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"aws {' '.join(args[:2])} returned invalid JSON") from exc


def as_list(val):
    if val is None:
        return []
    return val if isinstance(val, list) else [val]


def describe_box_instances():
    res = aws_json(
        "ec2", "describe-instances",
        "--filters",
        "Name=tag:Name,Values=loyal-main,loyal-agent-mcp",
        "Name=instance-state-name,Values=pending,running,stopping,stopped",
    )
    by_name = {}
    for reservation in res.get("Reservations", []):
        for inst in reservation.get("Instances", []):
            name = next((t.get("Value") for t in inst.get("Tags", []) if t.get("Key") == "Name"), None)
            if name in ("loyal-main", "loyal-agent-mcp"):
                by_name.setdefault(name, []).append(inst)

    for required in ("loyal-main", "loyal-agent-mcp"):
        found = by_name.get(required, [])
        if len(found) != 1:
            raise RuntimeError(f"expected 1 instance named {required}, found {len(found)}")
    return by_name["loyal-main"][0], by_name["loyal-agent-mcp"][0]


def resolve_instance_role(inst, label):
    iprofile_arn = (inst.get("IamInstanceProfile") or {}).get("Arn") or ""
    if not iprofile_arn:
        raise RuntimeError(f"{label} missing IamInstanceProfile")
    iprofile_name = iprofile_arn.rsplit("/", 1)[-1]
    if not iprofile_name:
        raise RuntimeError(f"{label} has invalid IamInstanceProfile ARN {iprofile_arn!r}")
    resp = aws_json("iam", "get-instance-profile", "--instance-profile-name", iprofile_name)
    roles = (resp.get("InstanceProfile") or {}).get("Roles") or []
    if len(roles) != 1 or not roles[0].get("RoleName"):
        raise RuntimeError(f"instance profile {iprofile_name} for {label} has {len(roles)} role(s); expected 1")
    return roles[0]["RoleName"]


def resolve_box_roles():
    main_inst, mcp_inst = describe_box_instances()
    return resolve_instance_role(main_inst, "loyal-main"), resolve_instance_role(mcp_inst, "loyal-agent-mcp")


def check_sg_no_public_ssh():
    main_inst, mcp_inst = describe_box_instances()

    if mcp_inst.get("PublicIpAddress"):
        return False, "loyal-agent-mcp has a PublicIpAddress"
    for ni in mcp_inst.get("NetworkInterfaces", []):
        if (ni.get("Association") or {}).get("PublicIp"):
            return False, "loyal-agent-mcp network interface has a PublicIp"

    main_sgs = {sg["GroupId"] for sg in main_inst.get("SecurityGroups", []) if sg.get("GroupId")}
    mcp_sgs = {sg["GroupId"] for sg in mcp_inst.get("SecurityGroups", []) if sg.get("GroupId")}
    all_sgs = sorted(main_sgs | mcp_sgs)
    if not main_sgs or not mcp_sgs:
        return False, "missing security group attachment on loyal-main or loyal-agent-mcp"

    sg_resp = aws_json("ec2", "describe-security-groups", "--group-ids", *all_sgs)
    sgs_by_id = {sg["GroupId"]: sg for sg in sg_resp.get("SecurityGroups", [])}
    for sg_id in all_sgs:
        if sg_id not in sgs_by_id:
            return False, f"security group {sg_id} not found"

    for sg_id in mcp_sgs:
        perms = sgs_by_id[sg_id].get("IpPermissions", [])
        if perms:
            return False, f"loyal-agent-mcp SG {sg_id} has {len(perms)} inbound rule(s); expected 0"

    for sg_id in all_sgs:
        for perm in sgs_by_id[sg_id].get("IpPermissions", []):
            proto = str(perm.get("IpProtocol", ""))
            from_p = perm.get("FromPort")
            to_p = perm.get("ToPort")
            covers_22 = proto == "-1" or (
                proto == "tcp"
                and (
                    from_p is None
                    or to_p is None
                    or (int(from_p) <= 22 <= int(to_p))
                )
            )
            if not covers_22:
                continue
            cidrs = [r.get("CidrIp") for r in perm.get("IpRanges", [])]
            cidrs6 = [r.get("CidrIpv6") for r in perm.get("Ipv6Ranges", [])]
            if "0.0.0.0/0" in cidrs or "::/0" in cidrs6:
                return False, f"SG {sg_id} allows tcp/22 from 0.0.0.0/0 or ::/0"

    return True, "0 public tcp/22 rules; loyal-agent-mcp has 0 public IP and 0 inbound SG rules"


def fetch_role_policies(role_name):
    docs = []
    inline = aws_json("iam", "list-role-policies", "--role-name", role_name)
    for pname in inline.get("PolicyNames", []):
        pol = aws_json("iam", "get-role-policy", "--role-name", role_name, "--policy-name", pname)
        doc = pol.get("PolicyDocument")
        if not isinstance(doc, dict):
            raise RuntimeError(f"role {role_name} inline policy {pname} missing PolicyDocument")
        docs.append((f"inline:{pname}", doc))

    attached = aws_json("iam", "list-attached-role-policies", "--role-name", role_name)
    for ap in attached.get("AttachedPolicies", []):
        arn = ap.get("PolicyArn", "")
        if arn == "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore":
            continue
        if arn.startswith("arn:aws:iam::aws:policy/"):
            raise RuntimeError(f"role {role_name} has disallowed AWS managed policy {arn}")
        pmeta = aws_json("iam", "get-policy", "--policy-arn", arn).get("Policy", {})
        ver = pmeta.get("DefaultVersionId")
        if not ver:
            raise RuntimeError(f"attached policy {arn} missing DefaultVersionId")
        pver = aws_json("iam", "get-policy-version", "--policy-arn", arn, "--version-id", ver)
        doc = (pver.get("PolicyVersion") or {}).get("Document")
        if not isinstance(doc, dict):
            raise RuntimeError(f"attached policy {arn} missing Document")
        docs.append((f"managed:{arn}", doc))
    return docs


def check_iam_least_privilege():
    main_role, mcp_role = resolve_box_roles()

    # 1. loyal-main role: zero wildcard/bulk s3:Delete*, only optional single-key s3:DeleteObject on latest pointer, and zero kms:*
    backrest_docs = fetch_role_policies(main_role)
    if not backrest_docs:
        return False, f"{main_role} has no policies"
    for source, doc in backrest_docs:
        for stmt in as_list(doc.get("Statement")):
            if stmt.get("Effect") != "Allow":
                continue
            if "NotAction" in stmt:
                return False, f"{main_role} ({source}) uses forbidden NotAction"
            for act in as_list(stmt.get("Action")):
                al = str(act).lower()
                if al == "*" or al == "s3:*":
                    return False, f"{main_role} ({source}) allows forbidden action {act}"
                if al.startswith("s3:delete"):
                    if al != "s3:deleteobject" or "NotResource" in stmt:
                        return False, f"{main_role} ({source}) allows forbidden action {act}"
                    res = as_list(stmt.get("Resource"))
                    if not res or any(str(r) != LATEST_BACKUP_ARN for r in res):
                        return False, f"{main_role} ({source}) allows {act} outside {LATEST_BACKUP_ARN}"
                if al.startswith("kms:"):
                    return False, f"{main_role} ({source}) allows forbidden KMS action {act}"

    # 2. KMS key states: active alias exists & Enabled; old compromised/non-active SIGN_VERIFY keys Disabled/PendingDeletion
    aliases_resp = aws_json("kms", "list-aliases")
    aliases = aliases_resp.get("Aliases", [])
    active_alias = next((a for a in aliases if a.get("AliasName") == "alias/agent-cosigner-active"), None)
    if not active_alias or not active_alias.get("TargetKeyId"):
        return False, "KMS alias/agent-cosigner-active missing"
    active_key_id = active_alias["TargetKeyId"]

    next_alias = next((a for a in aliases if a.get("AliasName") == "alias/agent-cosigner-next"), None)
    next_key_id = next_alias.get("TargetKeyId") if next_alias else None

    keys_resp = aws_json("kms", "list-keys")
    active_key_arn = None
    for k in keys_resp.get("Keys", []):
        kid = k.get("KeyId")
        if not kid:
            continue
        meta = aws_json("kms", "describe-key", "--key-id", kid).get("KeyMetadata", {})
        if meta.get("KeyManager") != "CUSTOMER":
            continue
        state = meta.get("KeyState")
        if kid == active_key_id:
            if state != "Enabled":
                return False, f"active KMS key {kid} is {state}, expected Enabled"
            active_key_arn = meta.get("Arn")
        elif meta.get("KeyUsage") == "SIGN_VERIFY" or "cosigner" in (meta.get("Description") or "").lower():
            if state not in ("Disabled", "PendingDeletion"):
                return False, f"non-active KMS signing key {kid} is {state}, expected Disabled or PendingDeletion"

    if not active_key_arn:
        return False, f"could not resolve ARN for active KMS key {active_key_id}"

    # 3. mcp_role: ONLY exact kms:Sign and kms:GetPublicKey scoped to active key ARN (zero wildcards, zero next key, zero S3)
    mcp_docs = fetch_role_policies(mcp_role)
    if not mcp_docs:
        return False, f"{mcp_role} has no policies"
    saw_kms_sign = False
    for source, doc in mcp_docs:
        for stmt in as_list(doc.get("Statement")):
            if stmt.get("Effect") != "Allow":
                continue
            if "NotAction" in stmt or "NotResource" in stmt:
                return False, f"{mcp_role} ({source}) uses forbidden NotAction/NotResource"
            actions = [str(a) for a in as_list(stmt.get("Action"))]
            resources = [str(r) for r in as_list(stmt.get("Resource"))]
            for act in actions:
                al = act.lower()
                if "*" in al or al.startswith("s3:"):
                    return False, f"{mcp_role} ({source}) allows forbidden or wildcard action {act}"
                if al not in ("kms:sign", "kms:getpublickey"):
                    return False, f"{mcp_role} ({source}) allows disallowed action {act}"
                if al == "kms:sign":
                    saw_kms_sign = True
            if not resources:
                return False, f"{mcp_role} ({source}) KMS Allow statement missing Resource"
            for res in resources:
                if res != active_key_arn:
                    return False, f"{mcp_role} ({source}) resource '{res}' != active key ARN"
                if next_key_id and next_key_id in res:
                    return False, f"{mcp_role} ({source}) references standby next KMS key {next_key_id}"
                if "agent-cosigner-next" in res:
                    return False, f"{mcp_role} ({source}) references alias/agent-cosigner-next"
    if not saw_kms_sign:
        return False, f"{mcp_role} missing kms:Sign permission on active key ARN"

    return True, f"{main_role} clean; {mcp_role} scoped to active key {active_key_id} only"


def check_s3_backup_object_lock():
    ver = aws_json("s3api", "get-bucket-versioning", "--bucket", BACKUP_BUCKET)
    if ver.get("Status") != "Enabled":
        return False, f"bucket {BACKUP_BUCKET} versioning status is {ver.get('Status')!r}"

    pab = aws_json("s3api", "get-public-access-block", "--bucket", BACKUP_BUCKET).get("PublicAccessBlockConfiguration", {})
    req_flags = ("BlockPublicAcls", "IgnorePublicAcls", "BlockPublicPolicy", "RestrictPublicBuckets")
    missing_pab = [f for f in req_flags if pab.get(f) is not True]
    if missing_pab:
        return False, f"bucket {BACKUP_BUCKET} public access block incomplete: {', '.join(missing_pab)}"

    ol = aws_json("s3api", "get-object-lock-configuration", "--bucket", BACKUP_BUCKET).get("ObjectLockConfiguration", {})
    if ol.get("ObjectLockEnabled") != "Enabled":
        return False, f"bucket {BACKUP_BUCKET} ObjectLockEnabled is {ol.get('ObjectLockEnabled')!r}"
    default_ret = (ol.get("Rule") or {}).get("DefaultRetention") or {}
    mode = default_ret.get("Mode")
    if mode not in ("GOVERNANCE", "COMPLIANCE"):
        return False, f"bucket {BACKUP_BUCKET} Object Lock DefaultRetention.Mode is {mode!r}, expected GOVERNANCE or COMPLIANCE"
    days_raw = default_ret.get("Days")
    if isinstance(days_raw, bool):
        days = 0
    else:
        try:
            days = int(days_raw)
        except (TypeError, ValueError):
            days = 0
    if days < 1:
        return False, f"bucket {BACKUP_BUCKET} Object Lock DefaultRetention.Days is {days_raw!r}, expected >= 1"

    return True, f"bucket {BACKUP_BUCKET} versioning, public access block, and Object Lock ({mode}, {days}d) enabled"


REMOTE_PROBE_PY = r"""
import datetime as dt, glob, json, os, subprocess, sys, time, urllib.error, urllib.request

host = sys.argv[1]
out = {"host": host}

# 1. PermitRootLogin
sshd_val = ""
try:
    r = subprocess.run(["sshd", "-T"], capture_output=True, text=True, timeout=10)
    if r.returncode == 0:
        for line in r.stdout.splitlines():
            if line.lower().startswith("permitrootlogin "):
                sshd_val = line.split(None, 1)[1].strip().lower()
                break
except Exception:
    pass
if not sshd_val:
    unreadable = False
    for path in ["/etc/ssh/sshd_config"] + sorted(glob.glob("/etc/ssh/sshd_config.d/*.conf")):
        if not os.path.isfile(path):
            continue
        try:
            with open(path) as fh:
                for line in fh:
                    s = line.strip()
                    if s and not s.startswith("#") and s.lower().startswith("permitrootlogin "):
                        sshd_val = s.split(None, 1)[1].strip().lower()
        except OSError:
            unreadable = True
    if unreadable:
        sshd_val = "unreadable"
out["permit_root_login"] = sshd_val

# 2. Failed systemd units
try:
    r = subprocess.run(["systemctl", "--failed", "--no-legend", "--plain", "--no-pager"], capture_output=True, text=True, timeout=10)
    out["failed_units"] = [line.split()[0] for line in r.stdout.splitlines() if line.strip()] if r.returncode == 0 else ["systemctl-failed-error"]
except Exception:
    out["failed_units"] = ["systemctl-failed-error"]

# 3. Stale Neon .a347 / .owner files (including loyal-web-app-db.{a347,owner})
stale = []
for explicit in ("/etc/credstore.encrypted/loyal-web-app-db.a347", "/etc/credstore.encrypted/loyal-web-app-db.owner"):
    if os.path.exists(explicit):
        stale.append(explicit)
for base in ("/etc/credstore.encrypted", "/etc/systemd/system", "/opt/loyal"):
    if not os.path.exists(base):
        continue
    for root, dirs, files in os.walk(base):
        depth = root[len(base):].count(os.sep)
        if depth >= 4:
            dirs[:] = []
        for fn in files:
            if fn.endswith(".a347") or fn.endswith(".owner"):
                p = os.path.join(root, fn)
                if p not in stale:
                    stale.append(p)
out["stale_neon_files"] = sorted(stale)


def unit_is_active(unit):
    try:
        r = subprocess.run(["systemctl", "is-active", unit], capture_output=True, text=True, timeout=5)
        return r.returncode == 0 and r.stdout.strip() == "active"
    except Exception:
        return False


def http_get_status(url):
    try:
        with urllib.request.urlopen(url, timeout=5) as resp:
            return int(resp.status)
    except urllib.error.HTTPError as exc:
        return int(exc.code)
    except Exception:
        return 0


if host == "loyal-main":
    latest_path = "/var/lib/loyal-db-health/latest.json"
    if not os.path.isfile(latest_path):
        out["db_health"] = {"verdict": "MISSING"}
    else:
        try:
            with open(latest_path) as fh:
                parsed = json.load(fh)
            obs = str(parsed.get("observed_at") or "")
            age_s = None
            if obs:
                ts = dt.datetime.fromisoformat(obs.replace("Z", "+00:00"))
                if ts.tzinfo is None:
                    ts = ts.replace(tzinfo=dt.timezone.utc)
                age_s = round(time.time() - ts.timestamp(), 1)
            out["db_health"] = {
                "verdict": parsed.get("verdict", "INVALID"),
                "observed_at": obs,
                "age_seconds": age_s,
            }
        except Exception as exc:
            out["db_health"] = {"verdict": "INVALID", "error": str(exc)}

    main_probes = [
        ("loyal-web.service", "http://127.0.0.1:10080/readyz"),
        ("loyal-admin.service", "http://127.0.0.1:10081/readyz"),
        ("loyal-stats.service", "http://127.0.0.1:10082/readyz"),
        ("loyal-telegram.service", "http://127.0.0.1:10083/healthz"),
        ("loyal-realtime.service", "http://127.0.0.1:10000/readyz"),
    ]
    out["core_services"] = [
        {
            "unit": unit,
            "active": unit_is_active(unit),
            "url": url,
            "http_status": http_get_status(url),
        }
        for unit, url in main_probes
    ]
else:
    out["agent_mcp_active"] = unit_is_active("loyal-agent-mcp.service")
    out["agent_mcp_readyz_status"] = http_get_status("http://127.0.0.1:10085/readyz")
    out["cloudflared_active"] = unit_is_active("cloudflared.service")

print(json.dumps(out))
"""


def check_host_health():
    probe_b64 = base64.b64encode(REMOTE_PROBE_PY.encode("utf-8")).decode("ascii")
    remote_cmd = (
        f"python3 -c \"import base64,sys; exec(base64.b64decode('{probe_b64}').decode())\" {HOST}"
    )
    out = run_cmd(
        [TEAM_SH, "--box", HOST, "run", remote_cmd],
        env_extra={"LOYAL_AWS_PROFILE": PROFILE, "AWS_REGION": REGION},
        timeout=90,
    )
    lines = [line.strip() for line in out.splitlines() if line.strip()]
    if not lines:
        return False, "team.sh run returned empty output"
    try:
        data = json.loads(lines[-1])
    except json.JSONDecodeError:
        return False, "team.sh run returned non-JSON output"

    if data.get("permit_root_login") != "no":
        return False, f"PermitRootLogin is {data.get('permit_root_login')!r}, expected 'no'"
    if data.get("failed_units"):
        return False, f"failed systemd units: {', '.join(str(u) for u in data['failed_units'])}"
    if data.get("stale_neon_files"):
        return False, f"stale Neon files present: {', '.join(str(p) for p in data['stale_neon_files'])}"

    if HOST == "loyal-main":
        db_h = data.get("db_health") or {}
        if db_h.get("verdict") != "PASS":
            return False, f"db-health latest.json verdict is {db_h.get('verdict')!r}"
        age_s = db_h.get("age_seconds")
        obs = db_h.get("observed_at")
        if not obs or age_s is None or isinstance(age_s, bool):
            return False, "db-health latest.json missing observed_at timestamp"
        if float(age_s) < -DB_HEALTH_FUTURE_SKEW_SECONDS or float(age_s) > DB_HEALTH_MAX_AGE_SECONDS:
            return False, f"db-health latest.json timestamp is stale (age_seconds={age_s})"

        expected_units = (
            "loyal-web.service",
            "loyal-admin.service",
            "loyal-stats.service",
            "loyal-telegram.service",
            "loyal-realtime.service",
        )
        svcs = {s.get("unit"): s for s in (data.get("core_services") or []) if isinstance(s, dict)}
        for unit in expected_units:
            info = svcs.get(unit)
            if not info:
                return False, f"missing probe result for {unit}"
            if not info.get("active"):
                return False, f"{unit} is not active"
            if int(info.get("http_status") or 0) != 200:
                return False, f"{unit} loopback probe {info.get('url')} returned HTTP {info.get('http_status')}"

        return True, f"PermitRootLogin no, 0 failed units, 0 stale Neon files, db-health PASS, {len(expected_units)} core services active + HTTP 200"

    if not data.get("agent_mcp_active", False):
        return False, "loyal-agent-mcp.service is not active"
    if int(data.get("agent_mcp_readyz_status") or 0) != 200:
        return False, f"loyal-agent-mcp 127.0.0.1:10085/readyz returned HTTP {data.get('agent_mcp_readyz_status')}"
    if not data.get("cloudflared_active", False):
        return False, "cloudflared.service is not active"
    return True, "PermitRootLogin no, 0 failed units, 0 stale Neon files, loyal-agent-mcp.service + 10085/readyz 200, cloudflared active"


def curl_response(url, stdin_cfg=None, include_headers=False):
    args = [CURL_BIN, "-sS", "-o", "/dev/null"]
    if include_headers:
        args.extend(["-D", "-"])
    args.extend(["-w", "\n%{http_code}", "--max-time", "10"])
    if stdin_cfg is not None:
        args.extend(["-K", "-"])
    args.append(url)
    out = run_cmd(args, stdin_text=stdin_cfg, timeout=20)
    return parse_curl_output(out, url, include_headers)


def parse_curl_output(out, url, include_headers):
    lines = out.splitlines()
    code_str = lines[-1].strip() if lines else ""
    if not re.fullmatch(r"[0-9]{3}", code_str):
        raise RuntimeError(f"curl returned unexpected status {code_str!r} for {url}")
    headers = []
    if include_headers:
        for line in lines[:-1]:
            if ":" in line:
                name, val = line.split(":", 1)
                headers.append((name.strip().lower(), val.strip()))
    return int(code_str), headers


def curl_status(url, stdin_cfg=None):
    code, _ = curl_response(url, stdin_cfg=stdin_cfg, include_headers=False)
    return code


def is_access_redirect(code, headers):
    locs = [val for name, val in headers if name == "location"]
    if code not in (302, 303, 307, 308) or not locs:
        return False
    parsed = urllib.parse.urlparse(locs[-1])
    return parsed.scheme == "https" and parsed.hostname == ACCESS_LOGIN_HOST


def check_edge_access():
    obs_code = curl_status(OBSERVABILITY_URL)
    if obs_code not in (302, 403):
        return False, f"{OBSERVABILITY_URL} returned HTTP {obs_code}, expected 302 or 403"
    # The panel's own login also answers 302, so only a redirect to Access counts.
    for url in ADMIN_URLS:
        code, headers = curl_response(url, include_headers=True)
        if code != 403 and not is_access_redirect(code, headers):
            return False, f"{url} returned HTTP {code} without a Cloudflare Access redirect"
    if HOST == "loyal-agent-mcp":
        mcp_code = curl_status(MCP_READYZ_URL)
        if mcp_code != 200:
            return False, f"{MCP_READYZ_URL} returned HTTP {mcp_code}, expected 200"
        return True, f"observability gated ({obs_code}); admin gated; mcp /readyz {mcp_code}"
    return True, f"observability gated ({obs_code}); admin gated"


def curl_escape(val):
    return val.replace("\\", "\\\\").replace('"', '\\"')


def read_secret_file(path_str, label):
    p = Path(path_str)
    if not p.is_file():
        raise RuntimeError(f"{label} file not found: {path_str}")
    val = p.read_text().strip()
    if not val:
        raise RuntimeError(f"{label} file is empty: {path_str}")
    if "\n" in val or "\r" in val:
        raise RuntimeError(f"{label} contains newline characters")
    return val


def admin_login_on_box(cfg):
    """Posts to the panel over loopback, because Cloudflare Access answers the public address first.
    The password travels on ssh stdin, so it stays out of argv and the Session Manager history."""
    remote_cmd = f"curl -sS -o /dev/null -D - -w '\\n%{{http_code}}' --max-time 10 -K - {ADMIN_LOOPBACK_LOGIN_URL}"
    out = run_cmd(
        [TEAM_SH, "--box", ADMIN_BOX, "ssh", remote_cmd],
        stdin_text=cfg,
        env_extra={"LOYAL_AWS_PROFILE": PROFILE, "AWS_REGION": REGION},
        timeout=90,
    )
    return parse_curl_output(out, ADMIN_LOOPBACK_LOGIN_URL, include_headers=True)


def check_negative_old_creds():
    probed = []
    if OLD_JWT_FILE:
        jwt = read_secret_file(OLD_JWT_FILE, "old-jwt")
        code = curl_status(
            OLD_JWT_PROBE_URL,
            stdin_cfg=f'header = "Cookie: loyal_wallet_session={curl_escape(jwt)}"\n',
        )
        if code not in (401, 403):
            return False, f"old JWT probe returned HTTP {code}, expected 401 or 403"
        probed.append(f"old_jwt={code}")

    if OLD_ADMIN_PASS_FILE:
        raw = read_secret_file(OLD_ADMIN_PASS_FILE, "old-admin-pass")
        form_body = urllib.parse.urlencode({"login": ADMIN_USER, "password": raw})
        cfg = (
            'request = "POST"\n'
            f'header = "Host: {OLD_ADMIN_HOST}"\n'
            f'header = "Origin: https://{OLD_ADMIN_HOST}"\n'
            f'data = "{curl_escape(form_body)}"\n'
        )
        code, headers = admin_login_on_box(cfg)
        for h_name, h_val in headers:
            if h_name == "set-cookie" and "loyal_admin_session=" in h_val.lower():
                return False, "old admin login emitted Set-Cookie: loyal_admin_session="
        locs = [val for name, val in headers if name == "location"]
        parsed = urllib.parse.urlparse(locs[-1]) if locs else None
        # Any other answer, such as 403 or 429, means the password itself was never checked.
        if (
            code not in (302, 303)
            or parsed is None
            or parsed.path != "/login"
            or "invalid" not in urllib.parse.parse_qs(parsed.query).get("error", [])
        ):
            return False, (
                f"old admin login probe returned HTTP {code} (Location {locs[-1] if locs else 'none'}), "
                "expected a redirect to /login?error=invalid"
            )
        probed.append(f"old_admin={code}(/login?error=invalid)")

    if not probed:
        return True, "no probe files supplied (skipped)"
    return True, f"old credentials rejected ({', '.join(probed)})"


def ensure_audit_log_group_exists():
    resp = aws_json("logs", "describe-log-groups", "--log-group-name-prefix", LOG_GROUP)
    names = [g.get("logGroupName") for g in resp.get("logGroups", []) if isinstance(g, dict)]
    if LOG_GROUP not in names:
        raise RuntimeError(f"CloudWatch log group '{LOG_GROUP}' missing in {REGION}")


def filter_cw_log_events(filter_pattern, start_ms):
    events = []
    token = None
    for _ in range(50):
        args = [
            "logs", "filter-log-events",
            "--log-group-name", LOG_GROUP,
            "--start-time", str(start_ms),
            "--filter-pattern", filter_pattern,
        ]
        if token:
            args.extend(["--next-token", token])
        resp = aws_json(*args)
        events.extend(resp.get("events", []))
        next_token = resp.get("nextToken")
        if not next_token or next_token == token:
            break
        token = next_token
    return events


def parse_cw_ct_event(ev):
    raw = ev.get("message")
    if isinstance(raw, dict):
        return raw
    if isinstance(raw, str) and raw.strip():
        try:
            return json.loads(raw)
        except json.JSONDecodeError as exc:
            raise RuntimeError(f"malformed CloudTrail JSON in {LOG_GROUP}: {exc}") from exc
    raise RuntimeError(f"empty CloudTrail log event message in {LOG_GROUP}")


def check_cloudtrail_clean(since_utc, since_ms):
    _, mcp_role = resolve_box_roles()
    ensure_audit_log_group_exists()

    sign_events = filter_cw_log_events(
        '{ ($.eventSource = "kms.amazonaws.com") && ($.eventName = "Sign") }',
        since_ms,
    )
    for ev in sign_events:
        detail = parse_cw_ct_event(ev)
        if detail.get("eventSource") == "kms.amazonaws.com" and detail.get("eventName") == "Sign":
            ui = detail.get("userIdentity") or {}
            issuer = ((ui.get("sessionContext") or {}).get("sessionIssuer") or {}).get("userName")
            arn = ui.get("arn") or ""
            vpce = detail.get("vpcEndpointId") or ""
            caller_ok = issuer == mcp_role or f":assumed-role/{mcp_role}/" in arn
            vpce_ok = (vpce == KMS_VPCE_ID) if KMS_VPCE_ID else vpce.startswith("vpce-")
            if not (caller_ok and vpce_ok):
                return False, (
                    f"unauthorized kms:Sign in {LOG_GROUP} since {since_utc} "
                    f"(caller={issuer or arn or 'unknown'}, vpce={vpce or 'none'})"
                )

    del_events = filter_cw_log_events(
        '{ ($.eventSource = "s3.amazonaws.com") && (($.eventName = "DeleteObject") || ($.eventName = "DeleteObjectVersion") || ($.eventName = "DeleteObjects")) }',
        since_ms,
    )
    for ev in del_events:
        detail = parse_cw_ct_event(ev)
        del_name = detail.get("eventName")
        if detail.get("eventSource") == "s3.amazonaws.com" and del_name in ("DeleteObject", "DeleteObjectVersion", "DeleteObjects"):
            rp = detail.get("requestParameters") or {}
            bucket = rp.get("bucketName")
            res_arns = [str(r.get("ARN") or "") for r in as_list(detail.get("resources")) if isinstance(r, dict)]
            matches_bucket = (
                bucket == BACKUP_BUCKET
                or any(arn == f"arn:aws:s3:::{BACKUP_BUCKET}" or arn.startswith(f"arn:aws:s3:::{BACKUP_BUCKET}/") for arn in res_arns)
                or (not bucket and not res_arns)
            )
            if not matches_bucket:
                continue
            if del_name == "DeleteObject" and not rp.get("versionId"):
                key = rp.get("key")
                object_arns = [a for a in res_arns if a.startswith(f"arn:aws:s3:::{BACKUP_BUCKET}/")]
                key_ok = (key == LATEST_BACKUP_KEY) or (key is None and object_arns == [LATEST_BACKUP_ARN])
                arns_ok = (not object_arns) or all(a == LATEST_BACKUP_ARN for a in object_arns)
                if key_ok and arns_ok:
                    continue
            return False, f"backup {del_name} on {BACKUP_BUCKET} in {LOG_GROUP} since {since_utc}"

    return True, f"0 unauthorized kms:Sign and 0 backup S3 deletes in {LOG_GROUP} since {since_utc}"


def run_check(name, fn):
    try:
        ok, detail = fn()
    except Exception as exc:
        return {"name": name, "status": "FAIL", "detail": str(exc)}
    return {"name": name, "status": "PASS" if ok else "FAIL", "detail": detail}


def main():
    try:
        since_utc, since_ms = resolve_since_utc(SINCE_UTC_RAW)
    except ValueError as exc:
        fail_args(str(exc))

    checks = [
        run_check("sg_no_public_ssh", check_sg_no_public_ssh),
        run_check("iam_least_privilege", check_iam_least_privilege),
        run_check("s3_backup_object_lock", check_s3_backup_object_lock),
        run_check("host_health", check_host_health),
        run_check("edge_access", check_edge_access),
        run_check("negative_old_creds", check_negative_old_creds),
        run_check("cloudtrail_clean", lambda: check_cloudtrail_clean(since_utc, since_ms)),
    ]
    verdict = "PASS" if all(c["status"] == "PASS" for c in checks) else "FAIL"
    receipt = {
        "verdict": verdict,
        "host": HOST,
        "profile": PROFILE,
        "region": REGION,
        "log_group": LOG_GROUP,
        "since_utc": since_utc,
        "checks": checks,
    }
    print(json.dumps(receipt, indent=2))
    return 0 if verdict == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
PY