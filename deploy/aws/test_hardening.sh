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

# 1(a). box.sh loyal-main --dry-run: zero tcp:22:0.0.0.0/0, keeps 80/443/51820, attaches SSM policy on loyal-main-pgbackrest, sets cloud-init hostname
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
assert_contains "$BOX_MAIN_OUT" "--user-data" "box.sh loyal-main cloud-init"
assert_contains "$BOX_MAIN_OUT" "hostname: loyal-main" "box.sh loyal-main cloud-init"
echo "ok (a): box.sh loyal-main --dry-run has zero public port 22, attaches SSM profile, and sets cloud-init hostname"

# 1(b). box.sh loyal-agent-mcp: MUST fail closed without SUBNET_ID, and succeed with BOX_SUBNET_ID + ignore BOX_PUBKEY (PUBKEY=none)
set +e
BOX_MCP_NO_SUBNET=$(PATH="$OFFLINE_BIN:$PATH" bash "$HERE/box.sh" loyal-agent-mcp --dry-run 2>&1)
NO_SUBNET_RC=$?
set -e
[[ $NO_SUBNET_RC -ne 0 ]] || fail "box.sh loyal-agent-mcp without SUBNET_ID must fail closed"
assert_contains "$BOX_MCP_NO_SUBNET" "SUBNET_ID" "box.sh loyal-agent-mcp no subnet error"

BOX_MCP_OUT=$(PATH="$OFFLINE_BIN:$PATH" BOX_SUBNET_ID=subnet-0123456789abcdef0 BOX_PUBKEY="$FAKE_HOME/.ssh/id_ed25519.pub" \
  bash "$HERE/box.sh" loyal-agent-mcp --dry-run)
assert_not_contains "$BOX_MCP_OUT" "allocate-address" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "associate-address" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "elastic ip" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "authorize-security-group-ingress" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "tcp:22:0.0.0.0/0" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "--port 22" "box.sh loyal-agent-mcp"
assert_not_contains "$BOX_MCP_OUT" "import-key-pair" "box.sh loyal-agent-mcp PUBKEY=none"
assert_not_contains "$BOX_MCP_OUT" "--key-name" "box.sh loyal-agent-mcp PUBKEY=none"
assert_contains "$BOX_MCP_OUT" "--subnet-id subnet-0123456789abcdef0" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "--no-associate-public-ip-address" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "(no public IP)" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "AmazonSSMManagedInstanceCore" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "loyal-agent-mcp-ssm" "box.sh loyal-agent-mcp"
assert_contains "$BOX_MCP_OUT" "--user-data" "box.sh loyal-agent-mcp cloud-init"
assert_contains "$BOX_MCP_OUT" "hostname: loyal-agent-mcp" "box.sh loyal-agent-mcp cloud-init"
assert_contains "$BOX_MCP_OUT" "preserve_hostname: false" "box.sh loyal-agent-mcp cloud-init"
echo "ok (b): box.sh loyal-agent-mcp fails closed without SUBNET_ID, ignores BOX_PUBKEY (PUBKEY=none), sets hostname user-data"

# 1(b1). Online box.sh checks: private SSM egress verification (NAT or 3 VPC Interface Endpoints) + merged SG permissions
BOX_ONLINE_BIN="$TMP_ROOT/box-online-bin"
mkdir -p "$BOX_ONLINE_BIN"
cat >"$BOX_ONLINE_BIN/aws" <<'EOF'
#!/usr/bin/env python3
import json, os, sys

args = sys.argv[1:]
clean = []
i = 0
while i < len(args):
    if args[i] in ("--profile", "--region"):
        i += 2
    else:
        clean.append(args[i])
        i += 1

svc, op = clean[0], clean[1]
mode = os.environ.get("TEST_BOX_MODE", "no-egress")

if svc == "sts" and op == "get-caller-identity":
    print(json.dumps({"Account": "026852303320"}))
elif svc == "ec2" and op == "describe-subnets":
    print(json.dumps({"Subnets": [{"SubnetId": "subnet-0123456789abcdef0", "VpcId": "vpc-0priv1234"}]}))
elif svc == "ec2" and op == "describe-security-groups":
    if mode == "merged-sg":
        print(json.dumps({"SecurityGroups": [{
            "GroupId": "sg-0target",
            "IpPermissions": [{
                "IpProtocol": "tcp",
                "FromPort": 6432,
                "ToPort": 6432,
                "IpRanges": [{"CidrIp": "10.0.1.0/24"}, {"CidrIp": "10.0.2.0/24"}],
                "Ipv6Ranges": [],
                "PrefixListIds": [],
                "UserIdGroupPairs": [{"GroupId": "sg-0src1"}, {"GroupId": "sg-0src2"}]
            }]
        }]}))
    elif mode == "merged-sg-extra":
        print(json.dumps({"SecurityGroups": [{
            "GroupId": "sg-0target",
            "IpPermissions": [{
                "IpProtocol": "tcp",
                "FromPort": 6432,
                "ToPort": 6432,
                "IpRanges": [{"CidrIp": "10.0.1.0/24"}, {"CidrIp": "10.0.2.0/24"}, {"CidrIp": "192.0.2.0/24"}],
                "Ipv6Ranges": [],
                "PrefixListIds": [],
                "UserIdGroupPairs": [{"GroupId": "sg-0src1"}, {"GroupId": "sg-0src2"}]
            }]
        }]}))
    else:
        print(json.dumps({"SecurityGroups": []}))
elif svc == "ec2" and op == "describe-instances":
    if mode in ("merged-sg", "merged-sg-extra"):
        print(json.dumps({"Reservations": [{"Instances": [{
            "InstanceId": "i-0merged12345",
            "InstanceType": "t4g.small",
            "PrivateIpAddress": "10.0.1.50",
            "Placement": {"AvailabilityZone": "us-east-1a"},
            "MetadataOptions": {"HttpTokens": "required"},
            "State": {"Name": "running"}
        }]}]}))
    else:
        print(json.dumps({"Reservations": []}))
elif svc == "ec2" and op == "describe-instance-attribute":
    print(json.dumps({"DisableApiTermination": {"Value": True}}))
elif svc == "ec2" and op == "describe-volumes":
    print(json.dumps({"Volumes": [{"VolumeId": "vol-0root", "Size": 20, "Iops": 3000, "Throughput": 125}]}))
elif svc == "ec2" and op == "describe-route-tables":
    if mode == "nat-egress":
        print(json.dumps({"RouteTables": [{"Routes": [
            {"DestinationCidrBlock": "10.0.0.0/16", "GatewayId": "local", "State": "active"},
            {"DestinationCidrBlock": "0.0.0.0/0", "NatGatewayId": "nat-0abc12345", "State": "active"}
        ]}]}))
    else:
        # Default-VPC style IGW-only route: useless without a public IP
        print(json.dumps({"RouteTables": [{"Routes": [
            {"DestinationCidrBlock": "10.0.0.0/16", "GatewayId": "local", "State": "active"},
            {"DestinationCidrBlock": "0.0.0.0/0", "GatewayId": "igw-0default", "State": "active"}
        ]}]}))
elif svc == "ec2" and op == "describe-vpc-endpoints":
    if mode == "vpce-egress":
        print(json.dumps({"VpcEndpoints": [
            {"ServiceName": "com.amazonaws.us-east-1.ssm", "State": "available", "VpcEndpointType": "Interface"},
            {"ServiceName": "com.amazonaws.us-east-1.ssmmessages", "State": "available", "VpcEndpointType": "Interface"},
            {"ServiceName": "com.amazonaws.us-east-1.ec2messages", "State": "available", "VpcEndpointType": "Interface"}
        ]}))
    elif mode == "vpce-partial":
        print(json.dumps({"VpcEndpoints": [
            {"ServiceName": "com.amazonaws.us-east-1.ssm", "State": "available", "VpcEndpointType": "Interface"},
            {"ServiceName": "com.amazonaws.us-east-1.ssmmessages", "State": "available", "VpcEndpointType": "Interface"}
        ]}))
    else:
        print(json.dumps({"VpcEndpoints": []}))
elif svc == "ssm" and op == "get-parameter":
    print(json.dumps({"Parameter": {"Value": "ami-0ubuntu2404arm64"}}))
elif svc == "iam" and op == "get-role":
    print(json.dumps({"Role": {"RoleName": "test-role"}}))
elif svc == "iam" and op == "list-attached-role-policies":
    print(json.dumps({"AttachedPolicies": [
        {"PolicyArn": "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"}
    ]}))
elif svc == "iam" and op == "get-instance-profile":
    print(json.dumps({"InstanceProfile": {"Roles": [{"RoleName": "test-merged-ssm"}]}}))
elif svc == "ec2" and op == "describe-iam-instance-profile-associations":
    print(json.dumps({"IamInstanceProfileAssociations": [
        {"IamInstanceProfile": {"Arn": "arn:aws:iam::026852303320:instance-profile/test-merged-ssm"}}
    ]}))
else:
    sys.stderr.write(f"unexpected box online aws call: {clean}\n")
    sys.exit(99)
EOF
chmod +x "$BOX_ONLINE_BIN/aws"

set +e
EGRESS_FAIL=$(PATH="$BOX_ONLINE_BIN:$PATH" TEST_BOX_MODE=no-egress BOX_SUBNET_ID=subnet-0123456789abcdef0 \
  bash "$HERE/box.sh" loyal-agent-mcp --dry-run 2>&1)
EGRESS_FAIL_RC=$?
set -e
[[ $EGRESS_FAIL_RC -ne 0 ]] || fail "box.sh private SSM box without NAT or VPC endpoints must fail closed"
assert_not_contains "$EGRESS_FAIL" "run-instances" "box.sh no-egress must not reach run-instances"

set +e
VPCE_PARTIAL_FAIL=$(PATH="$BOX_ONLINE_BIN:$PATH" TEST_BOX_MODE=vpce-partial BOX_SUBNET_ID=subnet-0123456789abcdef0 \
  bash "$HERE/box.sh" loyal-agent-mcp --dry-run 2>&1)
VPCE_PARTIAL_RC=$?
set -e
[[ $VPCE_PARTIAL_RC -ne 0 ]] || fail "box.sh private SSM box missing ec2messages endpoint must fail closed"
assert_not_contains "$VPCE_PARTIAL_FAIL" "run-instances" "box.sh vpce-partial must not reach run-instances"

NAT_OK=$(PATH="$BOX_ONLINE_BIN:$PATH" TEST_BOX_MODE=nat-egress BOX_SUBNET_ID=subnet-0123456789abcdef0 \
  bash "$HERE/box.sh" loyal-agent-mcp --dry-run)
assert_contains "$NAT_OK" "run-instances" "box.sh nat-egress"

VPCE_OK=$(PATH="$BOX_ONLINE_BIN:$PATH" TEST_BOX_MODE=vpce-egress BOX_SUBNET_ID=subnet-0123456789abcdef0 \
  bash "$HERE/box.sh" loyal-agent-mcp --dry-run)
assert_contains "$VPCE_OK" "run-instances" "box.sh vpce-egress"

# Merged IpPermissions regression check
SYNTH_MERGED_DIR="$TMP_ROOT/synth-merged"
mkdir -p "$SYNTH_MERGED_DIR/boxes"
cp "$HERE/box.sh" "$SYNTH_MERGED_DIR/box.sh"
cat >"$SYNTH_MERGED_DIR/boxes/test-merged.conf" <<'EOF'
PROFILE=loyal
ACCOUNT=026852303320
REGION=us-east-1
INSTANCE_TYPE=t4g.small
ARCH=arm64
PUBKEY=none
VOLUMES=(root:20)
SSH_OPEN=false
PUBLIC_IP=false
SUBNET_ID=subnet-0123456789abcdef0
INGRESS=(tcp:6432:10.0.1.0/24 tcp:6432:10.0.2.0/24)
SG_INGRESS=(tcp:6432:sg-0src1 tcp:6432:sg-0src2)
EOF
MERGED_OK=$(PATH="$BOX_ONLINE_BIN:$PATH" TEST_BOX_MODE=merged-sg bash "$SYNTH_MERGED_DIR/box.sh" test-merged --dry-run)
assert_not_contains "$MERGED_OK" "warning:" "box.sh merged SG permissions must not false-positive"
assert_contains "$MERGED_OK" "test-merged: 0 change(s)" "box.sh merged SG permissions"

MERGED_EXTRA=$(PATH="$BOX_ONLINE_BIN:$PATH" TEST_BOX_MODE=merged-sg-extra bash "$SYNTH_MERGED_DIR/box.sh" test-merged --dry-run)
assert_contains "$MERGED_EXTRA" "warning: security group test-merged-ssh has 1 inbound rule(s) besides the conf's" "box.sh merged SG extra rule"
echo "ok (b1): box.sh verifies private SSM egress (NAT or 3 VPC endpoints) and handles AWS-merged SG permissions"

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
PUBKEY=none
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

# 1(c). backup.sh offline dry-run: OBJECT_LOCK box (loyal-main) vs non-OBJECT_LOCK box (robinx-main)
BACKUP_OUT=$(PATH="$OFFLINE_BIN:$PATH" bash "$HERE/backup.sh" loyal-main --dry-run)
assert_contains "$BACKUP_OUT" "LatestSymlinkOnly" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/loyal/backup/loyal/latest" "backup.sh loyal-main"
assert_not_contains "$BACKUP_OUT" "s3:DeleteObjectVersion" "backup.sh loyal-main"
assert_not_contains "$BACKUP_OUT" "s3:DeleteObjects" "backup.sh loyal-main"
python3 - "$BACKUP_OUT" <<'PY'
import json, shlex, sys
line = next((l for l in sys.argv[1].splitlines() if "iam put-role-policy" in l), "")
assert line, "expected iam put-role-policy line in dry-run output"
toks = shlex.split(line)
doc = json.loads(toks[toks.index("--policy-document") + 1])
stmts = {s["Sid"]: s for s in doc["Statement"]}
assert set(stmts) == {"ListBucket", "Objects", "LatestSymlinkOnly"}, stmts
assert stmts["Objects"]["Action"] == ["s3:GetObject", "s3:PutObject"]
assert stmts["Objects"]["Resource"] == "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/*"
assert stmts["LatestSymlinkOnly"]["Action"] == "s3:DeleteObject"
assert stmts["LatestSymlinkOnly"]["Resource"] == "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/loyal/backup/loyal/latest"
PY
assert_contains "$BACKUP_OUT" "s3:ListBucket" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "s3:GetObject" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "s3:PutObject" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "expire-auto=n" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "resume=y" "backup.sh loyal-main must set resume=y"
assert_not_contains "$BACKUP_OUT" "resume=n" "backup.sh loyal-main must never set resume=n"
assert_contains "$BACKUP_OUT" "loyal-pgbackrest-v2-026852303320" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "--object-lock-enabled-for-bucket" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "put-object-lock-configuration" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "GOVERNANCE" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" 'Expiration' "backup.sh loyal-main current-version lifecycle expiration"
assert_contains "$BACKUP_OUT" '45' "backup.sh loyal-main lifecycle expire days"
assert_contains "$BACKUP_OUT" "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore" "backup.sh loyal-main"
assert_contains "$BACKUP_OUT" "1Password Prod vault" "backup.sh loyal-main"

ROBINX_BACKUP_OUT=$(PATH="$OFFLINE_BIN:$PATH" bash "$HERE/backup.sh" robinx-main --dry-run)
assert_contains "$ROBINX_BACKUP_OUT" "s3:DeleteObject" "backup.sh robinx-main preserves s3:DeleteObject"
assert_contains "$ROBINX_BACKUP_OUT" "expire-auto=y" "backup.sh robinx-main preserves expire-auto=y"
assert_contains "$ROBINX_BACKUP_OUT" "resume=n" "backup.sh robinx-main preserves resume=n"
assert_not_contains "$ROBINX_BACKUP_OUT" '"Expiration"' "backup.sh robinx-main keeps pgBackRest-managed retention"
echo "ok (c): backup.sh gates append-only + resume=y + 45d lifecycle Expiration on OBJECT_LOCK, preserving robinx-main retention"

# 1(c2). backup.sh online stub: SSM transport (never ssh when SSH_OPEN=false), fail-closed if SSM offline,
#        additive IAM union before host switch & narrow-after-success, cipher escrow before pgbackrest.conf,
#        and dry-run --full wrong-repository preview guard.
BACKUP_ONLINE_BIN="$TMP_ROOT/backup-online-bin"
mkdir -p "$BACKUP_ONLINE_BIN"
CAPTURED_REMOTE="$TMP_ROOT/captured-remote.sh"
BACKUP_CALL_LOG="$TMP_ROOT/backup-calls.jsonl"

cat >"$BACKUP_ONLINE_BIN/aws" <<EOF
#!/usr/bin/env python3
import base64, json, os, re, sys

args = sys.argv[1:]
clean = []
i = 0
while i < len(args):
    if args[i] in ("--profile", "--region"):
        i += 2
    else:
        clean.append(args[i])
        i += 1

svc, op = clean[0], clean[1]
mode = os.environ.get("TEST_BACKUP_MODE", "converged")
log_path = "$BACKUP_CALL_LOG"

def log(event):
    with open(log_path, "a") as fh:
        fh.write(json.dumps(event) + "\n")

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
        "Expiration": {"Days": 45},
        "NoncurrentVersionExpiration": {"NoncurrentDays": 30},
        "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 7}
    }]}))
elif svc == "iam" and op == "get-role":
    print(json.dumps({"Role": {"AssumeRolePolicyDocument": {
        "Version": "2012-10-17",
        "Statement": [{"Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}]
    }}}))
elif svc == "iam" and op == "get-role-policy":
    if mode in ("migrate-fail", "migrate-ok"):
        # Existing v1 role policy
        print(json.dumps({"PolicyDocument": {
            "Version": "2012-10-17",
            "Statement": [
                {"Sid": "ListBucket", "Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::loyal-pgbackrest-026852303320"},
                {"Sid": "Objects", "Effect": "Allow", "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], "Resource": "arn:aws:s3:::loyal-pgbackrest-026852303320/*"}
            ]
        }}))
    else:
        print(json.dumps({"PolicyDocument": {
            "Version": "2012-10-17",
            "Statement": [
                {"Sid": "ListBucket", "Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::loyal-pgbackrest-v2-026852303320"},
                {"Sid": "Objects", "Effect": "Allow", "Action": ["s3:GetObject", "s3:PutObject"], "Resource": "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/*"},
                {"Sid": "LatestSymlinkOnly", "Effect": "Allow", "Action": "s3:DeleteObject", "Resource": "arn:aws:s3:::loyal-pgbackrest-v2-026852303320/loyal/backup/loyal/latest"}
            ]
        }}))
elif svc == "iam" and op == "put-role-policy":
    doc = json.loads(clean[clean.index("--policy-document") + 1])
    log({"op": "put-role-policy", "doc": doc})
    print("{}")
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
elif svc == "ssm" and op == "describe-instance-information":
    status = "ConnectionLost" if mode == "ssm-offline" else "Online"
    print(json.dumps({"InstanceInformationList": [{"InstanceId": "i-0abc1234567890def", "PingStatus": status}]}))
elif svc == "ssm" and op == "send-command":
    params = json.loads(clean[clean.index("--parameters") + 1])
    cmd = params["commands"][0]
    m = re.search(r"'([A-Za-z0-9+/=]+)'", cmd)
    if m:
        with open("$CAPTURED_REMOTE", "wb") as fh:
            fh.write(base64.b64decode(m.group(1)))
    log({"op": "send-command"})
    print("cmd-backup-001")
elif svc == "ssm" and op == "get-command-invocation":
    if mode == "migrate-fail":
        print(json.dumps({
            "Status": "Failed",
            "ResponseCode": 1,
            "StandardOutputContent": "check loyal: rc=1\nremote: 1 change(s)\n",
            "StandardErrorContent": "backup.sh: simulated remote check failure\n"
        }))
    else:
        print(json.dumps({
            "Status": "Success",
            "ResponseCode": 0,
            "StandardOutputContent": "remote: 0 change(s)\n",
            "StandardErrorContent": ""
        }))
else:
    sys.stderr.write(f"unexpected aws call: {clean}\n")
    sys.exit(99)
EOF
chmod +x "$BACKUP_ONLINE_BIN/aws"

# Forbidden ssh stub: proves SSH_OPEN=false boxes NEVER call ssh
cat >"$BACKUP_ONLINE_BIN/ssh" <<'EOF'
#!/usr/bin/env bash
echo "FORBIDDEN: backup.sh invoked ssh for SSH_OPEN=false box" >&2
exit 99
EOF
chmod +x "$BACKUP_ONLINE_BIN/ssh"

# 1(c2-a): Converged loyal-main over SSM (0 warnings, 0 changes, zero ssh calls)
: >"$BACKUP_CALL_LOG"
BACKUP_CONVERGED=$(PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=converged bash "$HERE/backup.sh" loyal-main --dry-run)
assert_not_contains "$BACKUP_CONVERGED" "warning:" "backup.sh converged SSM role"
assert_contains "$BACKUP_CONVERGED" "loyal-main: 0 change(s)" "backup.sh converged SSM role"
REMOTE_TEXT=$(cat "$CAPTURED_REMOTE")
assert_contains "$REMOTE_TEXT" "expire-auto=n" "backup.sh remote script"
assert_contains "$REMOTE_TEXT" "resume=y" "backup.sh remote script"
assert_contains "$REMOTE_TEXT" "ESCROW_CONFIRMED=0" "backup.sh remote script"
assert_contains "$REMOTE_TEXT" "1Password Prod vault" "backup.sh remote script"

# 1(c2-b): --escrow-confirmed flips ESCROW_CONFIRMED=1
PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=converged bash "$HERE/backup.sh" loyal-main --dry-run --escrow-confirmed >/dev/null
REMOTE_ESCROW_TEXT=$(cat "$CAPTURED_REMOTE")
assert_contains "$REMOTE_ESCROW_TEXT" "ESCROW_CONFIRMED=1" "backup.sh --escrow-confirmed"

# 1(c2-c): SSM offline fails closed without invoking send-command
: >"$BACKUP_CALL_LOG"
set +e
SSM_OFFLINE_OUT=$(PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=ssm-offline bash "$HERE/backup.sh" loyal-main --dry-run 2>&1)
SSM_OFFLINE_RC=$?
set -e
[[ $SSM_OFFLINE_RC -ne 0 ]] || fail "backup.sh must fail closed when SSM PingStatus != Online"
assert_contains "$SSM_OFFLINE_OUT" "ConnectionLost" "backup.sh SSM offline error"
assert_not_contains "$(cat "$BACKUP_CALL_LOG")" "send-command" "backup.sh SSM offline must not call send-command"

# 1(c2-d): Live v1 -> v2 migration when remote FAILS: union policy applied BEFORE send-command, NEVER narrowed after failure!
: >"$BACKUP_CALL_LOG"
set +e
MIG_FAIL_OUT=$(PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=migrate-fail bash "$HERE/backup.sh" loyal-main 2>&1)
MIG_FAIL_RC=$?
set -e
[[ $MIG_FAIL_RC -ne 0 ]] || fail "backup.sh migration must fail when remote fails"
assert_contains "$MIG_FAIL_OUT" "migration union" "backup.sh migration union output"
assert_not_contains "$MIG_FAIL_OUT" "narrowed to" "backup.sh migration must not narrow on failure"
python3 - "$BACKUP_CALL_LOG" <<'PY'
import json, sys
events = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
ops = [e["op"] for e in events]
assert ops == ["put-role-policy", "send-command"], f"expected union then send-command only, got {ops}"
def assert_append_only_doc(doc, expected_sids):
    stmts = {s["Sid"]: s for s in doc["Statement"]}
    assert set(stmts) == expected_sids, f"unexpected SIDs: {set(stmts)} != {expected_sids}"
    for s in doc["Statement"]:
        acts = [s["Action"]] if isinstance(s["Action"], str) else list(s["Action"])
        res = [s["Resource"]] if isinstance(s["Resource"], str) else list(s["Resource"])
        assert "s3:DeleteObjectVersion" not in acts and "s3:DeleteObjects" not in acts, s
        if "s3:DeleteObject" in acts:
            assert s["Sid"] == "LatestSymlinkOnly", s
            assert acts == ["s3:DeleteObject"], s
            assert res == ["arn:aws:s3:::loyal-pgbackrest-v2-026852303320/loyal/backup/loyal/latest"], s

assert_append_only_doc(events[0]["doc"], {"ListBucket", "Objects", "LatestSymlinkOnly", "LegacyListBucket", "LegacyObjects"})
doc_str = json.dumps(events[0]["doc"])
assert "loyal-pgbackrest-026852303320" in doc_str, "union policy must keep v1 bucket"
assert "loyal-pgbackrest-v2-026852303320" in doc_str, "union policy must add v2 bucket"
PY

# 1(c2-e): Live v1 -> v2 migration when remote SUCCEEDS: union BEFORE send-command, narrowed to v2-only AFTER send-command!
: >"$BACKUP_CALL_LOG"
PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=migrate-ok bash "$HERE/backup.sh" loyal-main --escrow-confirmed >/dev/null
python3 - "$BACKUP_CALL_LOG" <<'PY'
import json, sys
events = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
ops = [e["op"] for e in events]
assert ops == ["put-role-policy", "send-command", "put-role-policy"], f"expected union -> send-command -> narrow, got {ops}"
def assert_append_only_doc(doc, expected_sids):
    stmts = {s["Sid"]: s for s in doc["Statement"]}
    assert set(stmts) == expected_sids, f"unexpected SIDs: {set(stmts)} != {expected_sids}"
    for s in doc["Statement"]:
        acts = [s["Action"]] if isinstance(s["Action"], str) else list(s["Action"])
        res = [s["Resource"]] if isinstance(s["Resource"], str) else list(s["Resource"])
        assert "s3:DeleteObjectVersion" not in acts and "s3:DeleteObjects" not in acts, s
        if "s3:DeleteObject" in acts:
            assert s["Sid"] == "LatestSymlinkOnly", s
            assert acts == ["s3:DeleteObject"], s
            assert res == ["arn:aws:s3:::loyal-pgbackrest-v2-026852303320/loyal/backup/loyal/latest"], s

assert_append_only_doc(events[0]["doc"], {"ListBucket", "Objects", "LatestSymlinkOnly", "LegacyListBucket", "LegacyObjects"})
assert_append_only_doc(events[2]["doc"], {"ListBucket", "Objects", "LatestSymlinkOnly"})
first = json.dumps(events[0]["doc"])
second = json.dumps(events[2]["doc"])
assert "loyal-pgbackrest-026852303320" in first and "loyal-pgbackrest-v2-026852303320" in first, "first put must be union"
assert "loyal-pgbackrest-026852303320" not in second, "second put must narrow away v1 bucket"
assert "loyal-pgbackrest-v2-026852303320" in second, "second put must keep v2 bucket"
PY

# 1(c2-f): Execute captured remote script in a sandboxed fake host to verify:
#   (i) Live mode without --escrow-confirmed fails BEFORE mutating /etc/pgbackrest/pgbackrest.conf
#   (ii) --dry-run --full with old v1 bucket reports target-bucket mismatch and never calls pgbackrest info on v1
FAKE_HOST="$TMP_ROOT/fakehost"
FAKE_HOST_BIN="$TMP_ROOT/fakehost-bin"
mkdir -p "$FAKE_HOST/etc/pgbackrest/conf.d" "$FAKE_HOST/var/lib/pgbackrest" "$FAKE_HOST/var/log/pgbackrest" \
  "$FAKE_HOST/var/spool/pgbackrest" "$FAKE_HOST/usr/local/sbin" "$FAKE_HOST/etc/postgresql/18/main/conf.d" "$FAKE_HOST_BIN"

cat >"$FAKE_HOST_BIN/runuser" <<'EOF'
#!/usr/bin/env bash
# Strip `-u postgres --`
shift 3
exec "$@"
EOF
chmod +x "$FAKE_HOST_BIN/runuser"

cat >"$FAKE_HOST_BIN/psql" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *"show archive_mode"*) echo "on" ;;
  *"pending_restart"*) echo "f" ;;
  *"show archive_command"*) echo "pgbackrest --stanza=loyal archive-push %p" ;;
  *) echo "" ;;
esac
EOF
chmod +x "$FAKE_HOST_BIN/psql"

cat >"$FAKE_HOST_BIN/pgbackrest" <<'EOF'
#!/usr/bin/env bash
echo "FORBIDDEN: pgbackrest called against wrong/v1 repo during dry-run: $*" >&2
exit 88
EOF
chmod +x "$FAKE_HOST_BIN/pgbackrest"

cat >"$FAKE_HOST_BIN/stat" <<'EOF'
#!/usr/bin/env bash
# Portable fake Linux `stat -c '%a %U:%G'` for macOS/Linux sandbox
if [[ $1 == -c ]]; then
  path=$3
  case $path in
    */conf.d/cipher.conf) echo "640 root:postgres" ;;
    */pgbackrest.conf) echo "640 root:postgres" ;;
    */etc/pgbackrest|*/etc/pgbackrest/conf.d) echo "750 root:postgres" ;;
    */var/*/pgbackrest) echo "750 postgres:postgres" ;;
    *) echo "755 root:root" ;;
  esac
  exit 0
fi
exec /usr/bin/stat "$@"
EOF
chmod +x "$FAKE_HOST_BIN/stat"

cat >"$FAKE_HOST_BIN/chown" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod +x "$FAKE_HOST_BIN/chown"

cat >"$FAKE_HOST_BIN/install" <<'EOF'
#!/usr/bin/env bash
# Handle `install -d -m ... -o ... -g ... <dir>`
mkdir -p "${@: -1}"
EOF
chmod +x "$FAKE_HOST_BIN/install"

cat >"$FAKE_HOST_BIN/systemctl" <<'EOF'
#!/usr/bin/env bash
case ${1:-} in
  is-enabled) echo "disabled" ;;
  is-active) echo "inactive" ;;
  *) exit 0 ;;
esac
EOF
chmod +x "$FAKE_HOST_BIN/systemctl"

rewrite_remote_for_sandbox() {
  local src=$1 dst=$2
  python3 - "$src" "$dst" "$FAKE_HOST" <<'PY'
import sys
text = open(sys.argv[1]).read()
root = sys.argv[3]
for p in ("/etc/pgbackrest", "/var/lib/pgbackrest", "/var/log/pgbackrest", "/var/spool/pgbackrest", "/usr/local/sbin/pgbackrest-lagged-full", "/etc/postgresql", "/etc/systemd/system"):
    text = text.replace(p, root + p)
open(sys.argv[2], "w").write(text)
PY
}

# (i) Live mode (DRY=0, ESCROW_CONFIRMED=0), missing cipher.conf -> must fail BEFORE touching pgbackrest.conf!
printf '[global]\nrepo1-s3-bucket=loyal-pgbackrest-026852303320\n' >"$FAKE_HOST/etc/pgbackrest/pgbackrest.conf"
rm -f "$FAKE_HOST/etc/pgbackrest/conf.d/cipher.conf"
PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=converged bash "$HERE/backup.sh" loyal-main >/dev/null
SANDBOX_ESCROW="$TMP_ROOT/sandbox-escrow.sh"
rewrite_remote_for_sandbox "$CAPTURED_REMOTE" "$SANDBOX_ESCROW"
set +e
ESCROW_LIVE_OUT=$(PATH="$FAKE_HOST_BIN:$PATH" bash "$SANDBOX_ESCROW" 2>&1)
ESCROW_LIVE_RC=$?
set -e
[[ $ESCROW_LIVE_RC -ne 0 ]] || fail "live remote script without --escrow-confirmed must fail closed"
assert_contains "$ESCROW_LIVE_OUT" "requires cipher escrow confirmation" "remote escrow failure message"
assert_contains "$(cat "$FAKE_HOST/etc/pgbackrest/pgbackrest.conf")" "loyal-pgbackrest-026852303320" "pgbackrest.conf must remain untouched on escrow failure"

# (ii) --dry-run --full with host on v1 bucket and cipher.conf present -> must NOT query v1 via pgbackrest info
printf '[global]\nrepo1-s3-bucket=loyal-pgbackrest-026852303320\n' >"$FAKE_HOST/etc/pgbackrest/pgbackrest.conf"
printf '[global]\nrepo1-cipher-pass=dummy-existing-passphrase\n' >"$FAKE_HOST/etc/pgbackrest/conf.d/cipher.conf"
PATH="$BACKUP_ONLINE_BIN:$PATH" TEST_BACKUP_MODE=converged bash "$HERE/backup.sh" loyal-main --dry-run --full >/dev/null
SANDBOX_DRYFULL="$TMP_ROOT/sandbox-dryfull.sh"
rewrite_remote_for_sandbox "$CAPTURED_REMOTE" "$SANDBOX_DRYFULL"
DRYFULL_OUT=$(PATH="$FAKE_HOST_BIN:$PATH" bash "$SANDBOX_DRYFULL" 2>&1)
assert_contains "$DRYFULL_OUT" "stanza loyal: target bucket loyal-pgbackrest-v2-026852303320 differs from host's current bucket (loyal-pgbackrest-026852303320); backup state on loyal-pgbackrest-v2-026852303320 unknown in dry-run (would run full backup)" "backup.sh dry-run --full wrong-repository preview"
echo "ok (c2): backup.sh uses SSM when SSH_OPEN=false, keeps additive IAM union during migration, checks escrow before pgbackrest.conf, and guards dry-run --full repo preview"

# 1(d). team.sh: checks session-manager-plugin before admit in ssh/deploy, and generates SSM ProxyCommand SSH config without PublicIpAddress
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

# Build a clean PATH without session-manager-plugin to test the preflight check
NO_PLUGIN_PATH="$TEAM_BIN:/usr/bin:/bin"
: >"$AWS_LOG"
set +e
NO_PLUG_SSH=$(HOME="$FAKE_HOME" PATH="$NO_PLUGIN_PATH" LOYAL_SSH_PUBKEY="$FAKE_HOME/.ssh/id_ed25519.pub" \
  bash "$HERE/team.sh" --box loyal-agent-mcp ssh 'echo hello' 2>&1)
NO_PLUG_SSH_RC=$?
NO_PLUG_DEPLOY=$(HOME="$FAKE_HOME" PATH="$NO_PLUGIN_PATH" LOYAL_SSH_PUBKEY="$FAKE_HOME/.ssh/id_ed25519.pub" \
  bash "$HERE/team.sh" deploy web 2>&1)
NO_PLUG_DEPLOY_RC=$?
set -e
[[ $NO_PLUG_SSH_RC -ne 0 ]] || fail "team.sh ssh must fail when session-manager-plugin is missing"
[[ $NO_PLUG_DEPLOY_RC -ne 0 ]] || fail "team.sh deploy must fail when session-manager-plugin is missing"
assert_contains "$NO_PLUG_SSH" "brew install --cask session-manager-plugin" "team.sh ssh missing plugin"
assert_contains "$NO_PLUG_DEPLOY" "brew install --cask session-manager-plugin" "team.sh deploy missing plugin"
[[ ! -s $AWS_LOG ]] || fail "team.sh must check session-manager-plugin BEFORE admit (zero aws calls expected)"

# Test team.sh --box loyal-agent-mcp check still works without session-manager-plugin (zero PublicIpAddress)
CHECK_OUT=$(HOME="$FAKE_HOME" PATH="$NO_PLUGIN_PATH" TEST_BOX_HOSTNAME="loyal-agent-mcp" \
  bash "$HERE/team.sh" --box loyal-agent-mcp check)
assert_contains "$CHECK_OUT" "ok box: loyal-agent-mcp is i-0private12345678" "team.sh check"
assert_contains "$CHECK_OUT" "ok command: loyal-agent-mcp answers" "team.sh check"

# Add stub session-manager-plugin for ssh and deploy tests
cat >"$TEAM_BIN/session-manager-plugin" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod +x "$TEAM_BIN/session-manager-plugin"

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
echo "ok (d): team.sh checks session-manager-plugin before admit and generates SSM ProxyCommand SSH config without PublicIpAddress"

echo "test_hardening: ALL PASS"
