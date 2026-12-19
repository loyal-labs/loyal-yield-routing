#!/usr/bin/env bash
# Offline verification suite for AWS host SG, SSM transport, Object-Lock backup, and private box hardening.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)

bash -n "$HERE/box.sh"
bash -n "$HERE/backup.sh"
bash -n "$HERE/team.sh"

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/test-aws-hardening.XXXXXX")
cleanup() {
  python3 -c 'import shutil, sys; shutil.rmtree(sys.argv[1], ignore_errors=True)' "$TMP_ROOT"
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

# Offline AWS stub: sts get-caller-identity fails so --dry-run stays 100% offline regardless of host credentials.
OFFLINE_BIN="$TMP_ROOT/offline-bin"
mkdir -p "$OFFLINE_BIN"
cat >"$OFFLINE_BIN/aws" <<'EOF'
#!/usr/bin/env bash
echo "Unable to locate credentials (offline test stub)" >&2
exit 255
EOF
chmod +x "$OFFLINE_BIN/aws"

# Dummy ssh public key for tests that exercise existing SSH_OPEN=true boxes and team.sh
FAKE_HOME="$TMP_ROOT/home"
mkdir -p "$FAKE_HOME/.ssh"
printf 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDummyTestPublicKeyForOfflineSuiteOnly test@loyal\n' >"$FAKE_HOME/.ssh/id_ed25519.pub"
printf 'dummy-private-key\n' >"$FAKE_HOME/.ssh/id_ed25519"
chmod 600 "$FAKE_HOME/.ssh/id_ed25519"

# 1(a). box.sh loyal-main --dry-run: zero tcp:22:0.0.0.0/0, keeps 80/443/51820, attaches SSM policy on loyal-main-pgbackrest
BOX_MAIN_OUT=$(PATH="$OFFLINE_BIN:$PATH" bash "$HERE/box.sh" loyal-main --dry-run)
assert_not_contains "$BOX_MAIN_OUT" "tcp:22:0.0.0.0/0" "box.sh loyal-main"
assert_not_contains "$BOX_MAIN_OUT" "allows tcp 22" "box.sh loyal-main"
assert_not_contains "$BOX_MAIN_OUT" "--port 22" "box.sh loyal-main"
assert_contains "$BOX_MAIN_OUT" "allows udp 51820 from 0.0.0.0/0" "box.sh loyal-main"
assert_contains "$BOX_MAIN_OUT" "allows tcp 80 from 0.0.0.0/0" "box.sh loyal-main"
assert_contains "$BOX_MAIN_OUT" "allows tcp 443 from 0.0.0.0/0" "box.sh loyal-main"
assert_contains "$BOX_MAIN_OUT" "AmazonSSMManagedInstanceCore" "box.sh loyal-main"
assert_contains "$BOX_MAIN_OUT" "loyal-main-pgbackrest" "box.sh loyal-main"
assert_contains "$BOX_MAIN_OUT" "allocate-address" "box.sh loyal-main"
echo "ok (a): box.sh loyal-main --dry-run has zero public port 22 and attaches SSM profile"

# 1(b). box.sh loyal-agent-mcp --dry-run: zero EIP, zero public IP, zero inbound SG rules, attaches SSM policy
BOX_MCP_OUT=$(PATH="$OFFLINE_BIN:$PATH" bash "$HERE/box.sh" loyal-agent-mcp --dry-run)
assert_not_contains "$BOX_MCP_OUT" "allocate-address" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "associate-address" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "elastic ip" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "authorize-security-group-ingress" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "tcp:22:0.0.0.0/0" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "--port 22" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "--no-associate-public-ip-address" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "(no public IP)" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "AmazonSSMManagedInstanceCore" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "loyal-agent-mcp-ssm" "box.sh loyal-agent-mcp"
echo "ok (b): box.sh loyal-agent-mcp --dry-run has zero EIP, zero public IP, zero inbound SG rules"

# 1(b2). Backwards compatibility: existing SSH_OPEN=true box (robinx-main) still gets tcp 22 + EIP
BOX_ROBINX_OUT=$(PATH="$OFFLINE_BIN:$PATH" BOX_PUBKEY="$FAKE_HOME/.ssh/id_ed25519.pub" bash "$HERE/box.sh" robinx-main --dry-run)
assert_contains "$BOX_ROBINX_OUT" "allows tcp 22 from 0.0.0.0/0" "box.sh robinx-main"
assert_contains "$BOX_ROBINX_OUT" "allocate-address" "box.sh robinx-main"
echo "ok (b2): existing SSH_OPEN=true box keeps port 22 and EIP defaults"

# 1(b3). SG_INGRESS and SUBNET_ID support in box.sh (synthetic box in temp dir)
SYNTH_DIR="$TMP_ROOT/synth-box"
mkdir -p "$SYNTH_DIR/boxes"
cp "$HERE/box.sh" "$SYNTH_DIR/box.sh"
cat >"$SYNTH_DIR/boxes/test-sg.conf" <<'EOF'
PROFILE=loyal
ACCOUNT=026852303320
REGION=us-east-1
INSTANCE_TYPE=t4g.small
ARCH=arm64
VOLUMES=(root:20)
SSH_OPEN=false
PUBLIC_IP=false
SUBNET_ID=subnet-0123456789abcdef0
INGRESS=()
SG_INGRESS=(tcp:6432:loyal-agent-mcp-ssh)
EOF
SYNTH_OUT=$(PATH="$OFFLINE_BIN:$PATH" bash "$SYNTH_DIR/box.sh" test-sg --dry-run)
assert_contains "$SYNTH_OUT" "--source-group sg-id-loyal-agent-mcp-ssh" "box.sh SG_INGRESS"
assert_contains "$SYNTH_OUT" "--protocol tcp --port 6432" "box.sh SG_INGRESS"
assert_contains "$SYNTH_OUT" "--subnet-id subnet-0123456789abcdef0" "box.sh SUBNET_ID"
assert_contains "$SYNTH_OUT" "--no-associate-public-ip-address" "box.sh SUBNET_ID"
echo "ok (b3): box.sh supports SG_INGRESS (proto:port:sg-name) and optional SUBNET_ID"

# 1(c). backup.sh loyal-main --dry-run: zero s3:DeleteObject, expire-auto=n, v2 bucket + Object Lock, AmazonSSMManagedInstanceCore
BACKUP_OUT=$(PATH="$OFFLINE_BIN:$PATH" bash "$HERE/backup.sh" loyal-main --dry-run)
assert_not_contains "$BACKUP_OUT" "s3:DeleteObject" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "s3:ListBucket" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "s3:GetObject" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "s3:PutObject" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "expire-auto=n" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "loyal-pgbackrest-v2-026852303320" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "--object-lock-enabled-for-bucket" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "put-object-lock-configuration" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "GOVERNANCE" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "30" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "1Password Prod vault" "backup.sh loyal-main"
echo "ok (c): backup.sh loyal-main --dry-run has zero s3:DeleteObject, expire-auto=n, v2 Object Lock bucket, and SSM policy"

# 1(c2). backup.sh online stub: AmazonSSMManagedInstanceCore produces zero warning, and new cipher.conf fails closed without escrow confirmation
BACKUP_ONLINE_BIN="$TMP_ROOT/backup-online-bin"
mkdir -p "$BACKUP_ONLINE_BIN"
cat >"$BACKUP_ONLINE_BIN/aws" <<'EOF'
#!/usr/bin/env python3
import json, sys

args = sys.argv[1:]
# Strip --profile / --region pairs
clean = []
i = 0
while i < len(args):
    if args[i] in ("--profile", "--region"):
        i += 2
    else:
        clean.append(args[i])
        i += 1

svc, op = clean[0], clean[1]
if svc == "sts" and op == "get-caller-identity":
    print(json.dumps({"Account": "026852303320"}))
elif svc == "s3api" and op == "head-bucket":
    print("{}")
elif svc == "s3api" and op == "get-public-access-block":
    print(json.dumps({"PublicAccessBlockConfiguration": {
        "BlockPublicAcls": True, "IgnorePublicAcls": True,
        "BlockPublicPolicy": True, "RestrictPublicBuckets": True
    }}))
elif svc == "s3api" and op == "get-bucket-encryption":
    print(json.dumps({"ServerSideEncryptionConfiguration": {"Rules": [
        {"ApplyServerSideEncryptionByDefault": {"SSEAlgorithm": "AES256"}, "BucketKeyEnabled": True}
    ]}}))
elif svc == "s3api" and op == "get-bucket-versioning":
    print(json.dumps({"Status": "Enabled"}))
elif svc == "s3api" and op == "get-object-lock-configuration":
    print(json.dumps({"ObjectLockConfiguration": {
        "ObjectLockEnabled": "Enabled",
        "Rule": {"DefaultRetention": {"Mode": "GOVERNANCE", "Days": 30}}
    }}))
elif svc == "s3api" and op == "get-bucket-ownership-controls":
    print(json.dumps({"OwnershipControls": {"Rules": [{"ObjectOwnership": "BucketOwnerEnforced"}]}}))
elif svc == "s3api" and op == "get-bucket-policy":
    stmt = {
        "Sid": "DenyInsecureTransport", "Effect": "Deny", "Principal": "*", "Action": "s3:*",
        "Resource": ["arn:aws:s3:::loyal-pgbackrest-v2-026852303320", "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/*"],
        "Condition": {"Bool": {"aws:SecureTransport": "false"}}
    }
    print(json.dumps({"Policy": json.dumps({"Version": "2012-10-17", "Statement": [stmt]})}))
elif svc == "s3api" and op == "get-bucket-lifecycle-configuration":
    print(json.dumps({"Rules": [{
        "ID": "pgbackrest-housekeeping", "Status": "Enabled", "Filter": {"Prefix": ""},
        "NoncurrentVersionExpiration": {"NoncurrentDays": 30},
        "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 7}
    }]}))
elif svc == "iam" and op == "get-role":
    print(json.dumps({"Role": {"AssumeRolePolicyDocument": {
        "Version": "2012-10-17",
        "Statement": [{"Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}]
    }}}))
elif svc == "iam" and op == "get-role-policy":
    print(json.dumps({"PolicyDocument": {
        "Version": "2012-10-17",
        "Statement": [
            {"Sid": "ListBucket", "Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::loyal-pgbackrest-v2-026852303320"},
            {"Sid": "Objects", "Effect": "Allow", "Action": ["s3:GetObject", "s3:PutObject"], "Resource": "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/*"}
        ]
    }}))
elif svc == "iam" and op == "list-role-policies":
    print(json.dumps({"PolicyNames": ["pgbackrest-s3"]}))
elif svc == "iam" and op == "list-attached-role-policies":
    print(json.dumps({"AttachedPolicies": [
        {"PolicyName": "AmazonSSMManagedInstanceCore", "PolicyArn": "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"}
    ]}))
elif svc == "iam" and op == "get-instance-profile":
    print(json.dumps({"InstanceProfile": {"Roles": [{"RoleName": "loyal-main-pgbackrest"}]}}))
elif svc == "ec2" and op == "describe-instances":
    print(json.dumps({"Reservations": [{"Instances": [{"InstanceId": "i-0abc1234567890def"}]}]}))
elif svc == "ec2" and op == "describe-iam-instance-profile-associations":
    print(json.dumps({"IamInstanceProfileAssociations": [
        {"IamInstanceProfile": {"Arn": "arn:aws:iam::026852303320:instance-profile/loyal-main-pgbackrest"}}
    ]}))
else:
    sys.stderr.write(f"unexpected aws call: {clean}\n")
    sys.exit(99)
EOF
chmod +x "$BACKUP_ONLINE_BIN/aws"

CAPTURED_REMOTE="$TMP_ROOT/captured-remote.sh"
cat >"$BACKUP_ONLINE_BIN/ssh" <<EOF
#!/usr/bin/env bash
base64 -d >"$CAPTURED_REMOTE"
echo "remote: 0 change(s)"
exit 0
EOF
chmod +x "$BACKUP_ONLINE_BIN/ssh"

BACKUP_CONVERGED=$(PATH="$BACKUP_ONLINE_BIN:$PATH" bash "$HERE/backup.sh" loyal-main --dry-run)
assert_not_contains "$BACKUP_CONVERGED" "warning:" "backup.sh converged SSM role"
assert_contains "$BACKUP_CONVERGED" "loyal-main: 0 change(s)" "backup.sh converged SSM role"
REMOTE_TEXT=$(cat "$CAPTURED_REMOTE")
assert_contains "$REMOTE_TEXT" "expire-auto=n" "backup.sh remote script"
assert_contains "$REMOTE_TEXT" "ESCROW_CONFIRMED=0" "backup.sh remote script"
assert_contains "$REMOTE_TEXT" "1Password Prod vault" "backup.sh remote script"
# Also check --escrow-confirmed flips ESCROW_CONFIRMED=1
PATH="$BACKUP_ONLINE_BIN:$PATH" bash "$HERE/backup.sh" loyal-main --dry-run --escrow-confirmed >/dev/null
REMOTE_ESCROW_TEXT=$(cat "$CAPTURED_REMOTE")
assert_contains "$REMOTE_ESCROW_TEXT" "ESCROW_CONFIRMED=1" "backup.sh --escrow-confirmed"
echo "ok (c2): backup.sh converges with AmazonSSMManagedInstanceCore (0 warnings) and enforces cipher escrow gate"

# 1(d). team.sh: generates SSM ProxyCommand SSH config without ever querying or requiring PublicIpAddress
TEAM_BIN="$TMP_ROOT/team-bin"
mkdir -p "$TEAM_BIN"
AWS_LOG="$TMP_ROOT/team-aws.log"
SSH_LOG="$TMP_ROOT/team-ssh.log"
CAPTURED_SSH_CFG="$TMP_ROOT/captured-team-ssh.config"

cat >"$TEAM_BIN/aws" <<EOF
#!/usr/bin/env python3
import json, sys

args = sys.argv[1:]
with open("$AWS_LOG", "a") as fh:
    fh.write(" ".join(args) + "\n")

if any("PublicIpAddress" in a for a in args):
    sys.stderr.write("FORBIDDEN: team.sh queried PublicIpAddress\n")
    sys.exit(99)

svc, op = args[0], args[1]
if svc == "sts" and op == "get-caller-identity":
    if "--query" in args and args[args.index("--query") + 1] == "Arn":
        print("arn:aws:sts::026852303320:assumed-role/loyal-team-admin/test")
    else:
        print("026852303320")
elif svc == "ec2" and op == "describe-instances":
    # Private-only instance: InstanceId + PrivateIpAddress only, zero PublicIpAddress
    print("i-0private12345678\t10.0.1.42")
elif svc == "ssm" and op == "describe-instance-information":
    print("Online")
elif svc == "ssm" and op == "send-command":
    params = json.loads(args[args.index("--parameters") + 1])
    cmd = params["commands"][0]
    if "ssh_host_ed25519_key.pub" in cmd:
        print("cmd-hostkey")
    else:
        print("cmd-hostname")
elif svc == "ssm" and op == "get-command-invocation":
    cmd_id = args[args.index("--command-id") + 1]
    query = args[args.index("--query") + 1]
    if query == "Status":
        print("Success")
    elif cmd_id == "cmd-hostkey":
        print(json.dumps(["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestHostKeyStubOnly root@box\n", ""]))
    else:
        # Respond with target box hostname based on env
        import os
        print(json.dumps([os.environ.get("TEST_BOX_HOSTNAME", "loyal-agent-mcp") + "\n", ""]))
elif svc == "ec2-instance-connect" and op == "send-ssh-public-key":
    print("True")
else:
    sys.stderr.write(f"unexpected team aws call: {args}\n")
    sys.exit(98)
EOF
chmod +x "$TEAM_BIN/aws"

cat >"$TEAM_BIN/ssh" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >"$SSH_LOG"
# If invoked with -F <config>, capture the generated SSH config for assertion
while [[ \$# -gt 0 ]]; do
  if [[ \$1 == -F && \$# -ge 2 && -f \$2 ]]; then
    cp "\$2" "$CAPTURED_SSH_CFG"
    # Stop before deploy-workers.sh runs (we only test SSH config generation offline)
    if [[ " \$* " == *" -fN "* ]]; then
      exit 42
    fi
  fi
  shift
done
exit 0
EOF
chmod +x "$TEAM_BIN/ssh"
cp "$TEAM_BIN/ssh" "$TEAM_BIN/scp"
chmod +x "$TEAM_BIN/scp"

# Test team.sh --box loyal-agent-mcp check (zero PublicIpAddress)
CHECK_OUT=$(HOME="$FAKE_HOME" PATH="$TEAM_BIN:$PATH" TEST_BOX_HOSTNAME="loyal-agent-mcp" \
  bash "$HERE/team.sh" --box loyal-agent-mcp check)
assert_contains "$CHECK_OUT" "ok box: loyal-agent-mcp is i-0private12345678" "team.sh check"
assert_contains "$CHECK_OUT" "ok command: loyal-agent-mcp answers" "team.sh check"

# Test team.sh --box loyal-agent-mcp ssh
HOME="$FAKE_HOME" PATH="$TEAM_BIN:$PATH" LOYAL_SSH_PUBKEY="$FAKE_HOME/.ssh/id_ed25519.pub" \
  bash "$HERE/team.sh" --box loyal-agent-mcp ssh 'echo hello'
SSH_ARGS=$(cat "$SSH_LOG")
assert_contains "$SSH_ARGS" "ProxyCommand=aws ssm start-session --target %h --document-name AWS-StartSSHSession --parameters 'portNumber=%p'" "team.sh ssh"
assert_contains "$SSH_ARGS" "ubuntu@i-0private12345678" "team.sh ssh"
KNOWN_MCP=$(cat "$FAKE_HOME/.ssh/known_hosts.loyal-agent-mcp")
assert_contains "$KNOWN_MCP" "i-0private12345678 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestHostKeyStubOnly" "team.sh known_hosts"

# Test team.sh deploy (default loyal-main) generates SSM ProxyCommand + HostName $INSTANCE + ControlMaster/ControlPersist config
set +e
HOME="$FAKE_HOME" PATH="$TEAM_BIN:$PATH" LOYAL_SSH_PUBKEY="$FAKE_HOME/.ssh/id_ed25519.pub" \
  bash "$HERE/team.sh" deploy web >/dev/null 2>&1
DEPLOY_RC=$?
set -e
[[ $DEPLOY_RC -ne 0 ]] || fail "team.sh deploy stub should stop before running deploy-workers.sh"
DEPLOY_CFG=$(cat "$CAPTURED_SSH_CFG")
assert_contains "$DEPLOY_CFG" "Host loyal-main" "team.sh deploy ssh config"
assert_contains "$DEPLOY_CFG" "HostName i-0private12345678" "team.sh deploy ssh config"
assert_contains "$DEPLOY_CFG" "ProxyCommand aws ssm start-session --target %h --document-name AWS-StartSSHSession --parameters 'portNumber=%p'" "team.sh deploy ssh config"
assert_contains "$DEPLOY_CFG" "ControlMaster auto" "team.sh deploy ssh config"
assert_contains "$DEPLOY_CFG" "ControlPersist yes" "team.sh deploy ssh config"
assert_contains "$DEPLOY_CFG" "StrictHostKeyChecking yes" "team.sh deploy ssh config"
assert_not_contains "$(cat "$AWS_LOG")" "PublicIpAddress" "team.sh aws calls"
echo "ok (d): team.sh generates SSM ProxyCommand SSH config without requiring PublicIpAddress"

echo "test_hardening: ALL PASS"
