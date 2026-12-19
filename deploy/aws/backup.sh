#!/usr/bin/env bash
# Ensures the pgBackRest backup storage and access for one box from boxes/<box>.conf, then its stanzas on the box, and converges on rerun.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
export AWS_PAGER='' AWS_EC2_METADATA_DISABLED=true

usage() {
  cat >&2 <<EOF
usage: $0 <box> [--dry-run] [--full] [--escrow-confirmed]
boxes: $(for f in "$HERE"/boxes/*.conf; do if grep -q '^BACKUP_BUCKET=.' "$f"; then basename "$f" .conf; fi; done | paste -sd' ' -)
Ensures, each step found again by name: the S3 bucket BACKUP_BUCKET from the conf in the box's account and region (all public
access blocked, SSE-S3 default encryption, versioning on, optional Object Lock default retention from OBJECT_LOCK,
bucket-owner-enforced ownership, a policy denying non-TLS requests, a lifecycle rule expiring noncurrent versions after 30 days
and aborting incomplete multipart uploads after 7 — plus current-version Expiration after BACKUP_LIFECYCLE_EXPIRE_DAYS, default
max(lock_days + 15, 45), when OBJECT_LOCK is set), the IAM role <box>-pgbackrest with one inline policy (append-only list/get/put
when OBJECT_LOCK is set, or list/get/put/delete when OBJECT_LOCK is empty; during bucket migration prior bucket(s) keep
list/get/put in an additive union until host cutover and pgbackrest check pass) plus AmazonSSMManagedInstanceCore attached, the
instance profile of the same name holding that role, and the profile attached to the instance (found by its Name tag).
Never deletes a bucket, object, role or policy. Prints "changed:" lines and ends "<box>: <n> change(s)". --dry-run prints each
aws command it would run. Reads need a live session; a dry run without one lists every step as missing and says so.
Then, via AWS SSM (when SSH_OPEN=false) or ssh to BOX_SSH (when SSH_OPEN=true), for a conf that lists STANZAS: the cipher escrow
gate before mutating /etc/pgbackrest/pgbackrest.conf (creating a new cipher.conf requires --escrow-confirmed or
PGBACKREST_CIPHER_ESCROW_CONFIRMED=1 so it is escrowed into the 1Password Prod vault), the pgBackRest config (S3 repo from the
instance role, no key on disk; expire-auto=n and resume=y when OBJECT_LOCK is set, else expire-auto=y and resume=n), the cipher
passphrase kept root:postgres 0640 in /etc/pgbackrest/conf.d/cipher.conf, the stanza, archive_command of the cluster
(reload only; a box whose archive_mode is off is reported and left alone), pgbackrest check, the backup unit files left disabled,
and with --full the first full as a transient niced, CPU- and read-capped unit that saves subscription lag before, during and
after. Never restarts Postgres, enables or starts a timer, or prints the passphrase.
EOF
  exit 2
}

BOX=${1:-}
[[ -n $BOX ]] || usage
shift
DRY=0 FULL=0 ESCROW_CONFIRMED=0
if [[ ${PGBACKREST_CIPHER_ESCROW_CONFIRMED:-0} == 1 ]]; then ESCROW_CONFIRMED=1; fi
for a in "$@"; do
  case $a in
    --dry-run) DRY=1 ;;
    --full) FULL=1 ;;
    --escrow-confirmed) ESCROW_CONFIRMED=1 ;;
    *) usage ;;
  esac
done
[[ $BOX =~ ^[a-z0-9-]+$ && -f $HERE/boxes/$BOX.conf ]] || { echo "backup.sh: no box $BOX ($HERE/boxes/$BOX.conf)" >&2; usage; }

die() { echo "backup.sh: $*" >&2; exit 1; }
command -v aws >/dev/null || die "aws CLI not found"
command -v jq >/dev/null || die "jq not found"

PROFILE='' ACCOUNT='' REGION='' BACKUP_BUCKET='' LEGACY_BACKUP_BUCKET='' OBJECT_LOCK='' BACKUP_LIFECYCLE_EXPIRE_DAYS=''
BOX_SSH='' SSH_OPEN=true PG_MAJOR=18
STANZAS=() UNITS=() VERIFY_UNITS=()
RETENTION_FULL=2 RETENTION_FULL_TYPE=count RETENTION_DIFF=7 BACKUP_PROCESS_MAX=2 BACKUP_READ_MBPS=60
# shellcheck source=/dev/null
source "$HERE/boxes/$BOX.conf"
PROFILE=${PROFILE:-${AWS_PROFILE:-}}
REGION=${REGION:-${AWS_REGION:-}}
[[ -n $PROFILE ]] || die "no AWS profile: set PROFILE in boxes/$BOX.conf or AWS_PROFILE"
[[ -n $REGION ]] || die "no region: set REGION in boxes/$BOX.conf or AWS_REGION"
[[ -n $ACCOUNT ]] || die "ACCOUNT missing in boxes/$BOX.conf"
[[ -n $BACKUP_BUCKET ]] || die "BACKUP_BUCKET missing in boxes/$BOX.conf"
[[ $BACKUP_BUCKET =~ ^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$ ]] || die "BACKUP_BUCKET '$BACKUP_BUCKET' is not a valid bucket name"
[[ $BACKUP_BUCKET == *"$ACCOUNT"* ]] || die "BACKUP_BUCKET '$BACKUP_BUCKET' must carry the account id $ACCOUNT"
if [[ -n $LEGACY_BACKUP_BUCKET ]]; then
  [[ $LEGACY_BACKUP_BUCKET =~ ^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$ ]] || die "LEGACY_BACKUP_BUCKET '$LEGACY_BACKUP_BUCKET' is not a valid bucket name"
fi
case $SSH_OPEN in
  true | false) ;;
  *) die "SSH_OPEN in boxes/$BOX.conf must be true or false" ;;
esac
OL_MODE='' OL_DAYS='' APPEND_ONLY=0 EXPIRE_DAYS=''
if [[ -n $OBJECT_LOCK ]]; then
  [[ $OBJECT_LOCK =~ ^(governance|compliance|GOVERNANCE|COMPLIANCE):([1-9][0-9]*)d$ ]] || die "OBJECT_LOCK '$OBJECT_LOCK' must be governance:<days>d or compliance:<days>d"
  case ${BASH_REMATCH[1]} in
    governance | GOVERNANCE) OL_MODE=GOVERNANCE ;;
    compliance | COMPLIANCE) OL_MODE=COMPLIANCE ;;
  esac
  OL_DAYS=${BASH_REMATCH[2]}
  APPEND_ONLY=1
  if [[ -z $BACKUP_LIFECYCLE_EXPIRE_DAYS ]]; then
    EXPIRE_DAYS=$((OL_DAYS + 15))
    if ((EXPIRE_DAYS < 45)); then EXPIRE_DAYS=45; fi
  else
    [[ $BACKUP_LIFECYCLE_EXPIRE_DAYS =~ ^[1-9][0-9]*$ ]] || die "BACKUP_LIFECYCLE_EXPIRE_DAYS '$BACKUP_LIFECYCLE_EXPIRE_DAYS' must be a positive integer"
    ((BACKUP_LIFECYCLE_EXPIRE_DAYS >= OL_DAYS)) || die "BACKUP_LIFECYCLE_EXPIRE_DAYS ($BACKUP_LIFECYCLE_EXPIRE_DAYS) must be >= OBJECT_LOCK days ($OL_DAYS)"
    EXPIRE_DAYS=$BACKUP_LIFECYCLE_EXPIRE_DAYS
  fi
fi

B=$BACKUP_BUCKET
ROLE=$BOX-pgbackrest
IPROFILE=$BOX-pgbackrest
POLICY=pgbackrest-s3
SSM_POLICY_ARN=arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore

A() { aws --profile "$PROFILE" --region "$REGION" "$@"; }

changes=0 OFFLINE=0 FRESH=0 OUT=''
change() { changes=$((changes + 1)); if ((DRY)); then echo "would change: $*"; else echo "changed: $*"; fi; }
warn() { echo "warning: $*"; }

get() {
  local re=$1 rc=0
  shift
  OUT=''
  if ((OFFLINE)); then return 0; fi
  OUT=$(A "$@" 2>&1) || rc=$?
  if ((rc)); then
    if grep -q -E "$re" <<<"$OUT"; then OUT=''; return 0; fi
    die "aws $* failed: $(grep -m1 . <<<"$OUT")"
  fi
}

sub() {
  local re=$1
  shift
  if ((DRY && FRESH)); then OUT=''; else get "$re" "$@"; fi
}

mut() {
  if ((DRY)); then
    printf '  aws --profile %q --region %q' "$PROFILE" "$REGION"
    printf ' %q' "$@"
    echo
    OUT=''
    return 0
  fi
  OUT=$(A "$@")
}

pick() { jq -r "$1" <<<"${OUT:-null}" 2>/dev/null | grep -v '^null$' || true; }
canon() { jq -S -c . 2>/dev/null <<<"${1:-null}" || echo null; }

if ! ident=$(A sts get-caller-identity --output json 2>&1); then
  if ((DRY)); then
    OFFLINE=1
    echo "dry run offline: sts get-caller-identity failed for profile $PROFILE ($(grep -m1 . <<<"$ident")); no state is read, every step is listed as missing"
  else
    die "no live session for profile $PROFILE: sts get-caller-identity failed: $(grep -m1 . <<<"$ident")"
  fi
else
  acct=$(jq -r .Account <<<"$ident")
  [[ $ACCOUNT == "$acct" ]] || die "profile $PROFILE is account $acct, boxes/$BOX.conf wants $ACCOUNT"
  echo "$BOX: account $acct, region $REGION, bucket $B"
fi

# bucket
head_rc=0
if ((OFFLINE)); then
  head_rc=1
  head_out='404 Not Found'
else
  head_out=$(A s3api head-bucket --bucket "$B" --expected-bucket-owner "$ACCOUNT" 2>&1) || head_rc=$?
fi
if ((head_rc)); then
  grep -q -E '\(404\)|NoSuchBucket|Not Found' <<<"$head_out" || die "bucket $B is not reachable in account $ACCOUNT: $(grep -m1 . <<<"$head_out")"
  create=(s3api create-bucket --bucket "$B" --object-ownership BucketOwnerEnforced)
  if [[ -n $OL_MODE ]]; then create+=(--object-lock-enabled-for-bucket); fi
  if [[ $REGION != us-east-1 ]]; then create+=(--create-bucket-configuration "LocationConstraint=$REGION"); fi
  create+=(--output json)
  change "bucket $B created (ownership BucketOwnerEnforced${OL_MODE:+, Object Lock enabled})"
  mut "${create[@]}"
  FRESH=1
fi

sub 'NoSuchPublicAccessBlockConfiguration' s3api get-public-access-block --bucket "$B" --output json
if [[ $(pick '.PublicAccessBlockConfiguration | [.BlockPublicAcls, .IgnorePublicAcls, .BlockPublicPolicy, .RestrictPublicBuckets] | all') != true ]]; then
  change "bucket $B blocks all public access"
  mut s3api put-public-access-block --bucket "$B" \
    --public-access-block-configuration BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
fi

sub 'ServerSideEncryptionConfigurationNotFoundError' s3api get-bucket-encryption --bucket "$B" --output json
if [[ $(pick '.ServerSideEncryptionConfiguration.Rules | map(.ApplyServerSideEncryptionByDefault.SSEAlgorithm) | index("AES256") != null') != true ]]; then
  change "bucket $B default encryption SSE-S3"
  mut s3api put-bucket-encryption --bucket "$B" \
    --server-side-encryption-configuration '{"Rules":[{"ApplyServerSideEncryptionByDefault":{"SSEAlgorithm":"AES256"},"BucketKeyEnabled":true}]}'
fi

sub 'NoSuchBucket' s3api get-bucket-versioning --bucket "$B" --output json
if [[ $(pick .Status) != Enabled ]]; then
  change "bucket $B versioning on"
  mut s3api put-bucket-versioning --bucket "$B" --versioning-configuration Status=Enabled
fi

if [[ -n $OL_MODE ]]; then
  sub 'ObjectLockConfigurationNotFoundError' s3api get-object-lock-configuration --bucket "$B" --output json
  have_ol_en=$(pick '.ObjectLockConfiguration.ObjectLockEnabled')
  have_ol_mode=$(pick '.ObjectLockConfiguration.Rule.DefaultRetention.Mode')
  have_ol_days=$(pick '.ObjectLockConfiguration.Rule.DefaultRetention.Days')
  if [[ $have_ol_en != Enabled || $have_ol_mode != "$OL_MODE" || $have_ol_days != "$OL_DAYS" ]]; then
    ol_cfg=$(jq -n -c --arg m "$OL_MODE" --argjson d "$OL_DAYS" '{ObjectLockEnabled:"Enabled",Rule:{DefaultRetention:{Mode:$m,Days:$d}}}')
    change "bucket $B Object Lock default retention $OL_MODE ${OL_DAYS}d"
    mut s3api put-object-lock-configuration --bucket "$B" --object-lock-configuration "$ol_cfg"
  fi
fi

sub 'OwnershipControlsNotFoundError' s3api get-bucket-ownership-controls --bucket "$B" --output json
if [[ $(pick '.OwnershipControls.Rules[0].ObjectOwnership') != BucketOwnerEnforced ]]; then
  change "bucket $B ownership BucketOwnerEnforced"
  mut s3api put-bucket-ownership-controls --bucket "$B" --ownership-controls 'Rules=[{ObjectOwnership=BucketOwnerEnforced}]'
fi

# Statements and rules with other ids are kept; only ours are set.
TLS_STMT=$(jq -n -c --arg b "$B" '{Sid:"DenyInsecureTransport",Effect:"Deny",Principal:"*",Action:"s3:*",Resource:["arn:aws:s3:::\($b)","arn:aws:s3:::\($b)/*"],Condition:{Bool:{"aws:SecureTransport":"false"}}}')
sub 'NoSuchBucketPolicy' s3api get-bucket-policy --bucket "$B" --output json
have_policy=$(pick .Policy)
[[ -n $have_policy ]] || have_policy='{"Version":"2012-10-17","Statement":[]}'
want_policy=$(jq -S -c --argjson s "$TLS_STMT" '{Version:"2012-10-17",Statement:([.Statement[]? | select(.Sid != "DenyInsecureTransport")] + [$s])}' <<<"$have_policy")
mine=$(jq -S -c '.Statement[]? | select(.Sid == "DenyInsecureTransport")' <<<"$have_policy")
if [[ $mine != "$(canon "$TLS_STMT")" ]]; then
  change "bucket $B policy denies non-TLS requests"
  mut s3api put-bucket-policy --bucket "$B" --policy "$want_policy"
fi

if ((APPEND_ONLY)); then
  RULE=$(jq -n -c --argjson ed "$EXPIRE_DAYS" '{ID:"pgbackrest-housekeeping",Status:"Enabled",Filter:{Prefix:""},Expiration:{Days:$ed},NoncurrentVersionExpiration:{NoncurrentDays:30},AbortIncompleteMultipartUpload:{DaysAfterInitiation:7}}')
  life_desc="bucket $B lifecycle: current versions expire after $EXPIRE_DAYS days, noncurrent versions expire after 30 days, incomplete multipart uploads abort after 7"
else
  RULE=$(jq -n -c '{ID:"pgbackrest-housekeeping",Status:"Enabled",Filter:{Prefix:""},NoncurrentVersionExpiration:{NoncurrentDays:30},AbortIncompleteMultipartUpload:{DaysAfterInitiation:7}}')
  life_desc="bucket $B lifecycle: noncurrent versions expire after 30 days, incomplete multipart uploads abort after 7"
fi
sub 'NoSuchLifecycleConfiguration' s3api get-bucket-lifecycle-configuration --bucket "$B" --output json
have_life=${OUT:-null}
lifeview='.Rules[]? | select(.ID == "pgbackrest-housekeeping") | {Status, ExpireDays: .Expiration.Days, NoncurrentDays: .NoncurrentVersionExpiration.NoncurrentDays, Abort: .AbortIncompleteMultipartUpload.DaysAfterInitiation, Prefix: (.Filter.Prefix // .Prefix // ""), Other: (del(.ID, .Status, .Filter, .Prefix, .Expiration, .NoncurrentVersionExpiration, .AbortIncompleteMultipartUpload) | keys)}'
have_rule=$(jq -S -c "$lifeview" <<<"$have_life" 2>/dev/null || true)
want_rule=$(jq -S -c "$lifeview" <<<"{\"Rules\":[$RULE]}")
if [[ $have_rule != "$want_rule" ]]; then
  change "$life_desc"
  lifecycle=$(jq -c --argjson r "$RULE" '{Rules: ([.Rules[]? | select(.ID != "pgbackrest-housekeeping")] + [$r])}' <<<"$have_life")
  mut s3api put-bucket-lifecycle-configuration --bucket "$B" --lifecycle-configuration "$lifecycle"
fi

# role, inline policy, managed SSM policy, instance profile
TRUST=$(jq -n -c '{Version:"2012-10-17",Statement:[{Effect:"Allow",Principal:{Service:"ec2.amazonaws.com"},Action:"sts:AssumeRole"}]}')
if ((APPEND_ONLY)); then
  ROLE_POLICY=$(jq -n -c --arg b "$B" '{Version:"2012-10-17",Statement:[{Sid:"ListBucket",Effect:"Allow",Action:"s3:ListBucket",Resource:"arn:aws:s3:::\($b)"},{Sid:"Objects",Effect:"Allow",Action:["s3:GetObject","s3:PutObject"],Resource:"arn:aws:s3:::\($b)/*"},{Sid:"LatestSymlinkOnly",Effect:"Allow",Action:"s3:DeleteObject",Resource:"arn:aws:s3:::\($b)/loyal/backup/loyal/latest"}]}')
  role_policy_desc="list on $B, get/put on its objects, delete only on /loyal/backup/loyal/latest"
  role_desc="$BOX pgBackRest (append-only S3) + SSM role for s3://$B"
  EXPIRE_AUTO=n
  RESUME_OPT=y
else
  ROLE_POLICY=$(jq -n -c --arg b "$B" '{Version:"2012-10-17",Statement:[{Sid:"ListBucket",Effect:"Allow",Action:"s3:ListBucket",Resource:"arn:aws:s3:::\($b)"},{Sid:"Objects",Effect:"Allow",Action:["s3:GetObject","s3:PutObject","s3:DeleteObject"],Resource:"arn:aws:s3:::\($b)/*"}]}')
  role_policy_desc="list on $B, get/put/delete on its objects"
  role_desc="$BOX pgBackRest + SSM role for s3://$B"
  EXPIRE_AUTO=y
  RESUME_OPT=n
fi

get 'NoSuchEntity' iam get-role --role-name "$ROLE" --output json
if [[ -z $OUT ]]; then
  change "role $ROLE created (trusted by ec2.amazonaws.com)"
  mut iam create-role --role-name "$ROLE" --assume-role-policy-document "$TRUST" \
    --description "$role_desc" --output json
  ROLE_FRESH=1
else
  ROLE_FRESH=0
  if [[ $(canon "$(pick .Role.AssumeRolePolicyDocument)") != "$(canon "$TRUST")" ]]; then
    change "role $ROLE trust policy set to ec2.amazonaws.com"
    mut iam update-assume-role-policy --role-name "$ROLE" --policy-document "$TRUST"
  fi
fi

if ((ROLE_FRESH)); then OUT=''; else get 'NoSuchEntity' iam get-role-policy --role-name "$ROLE" --policy-name "$POLICY" --output json; fi
HAVE_ROLE_POLICY=$(pick .PolicyDocument)
have_role_canon=$(canon "$HAVE_ROLE_POLICY")
PRIOR_BUCKETS_JSON=$(jq -n -c --argjson doc "${HAVE_ROLE_POLICY:-null}" --arg b "$B" --arg leg "$LEGACY_BACKUP_BUCKET" '
  (
    [
      ($doc.Statement // [])[]?
      | select(.Effect == "Allow")
      | .Resource
      | (if type == "array" then .[] else . end)
      | strings
      | capture("^arn:aws:s3:::(?<bkt>[a-z0-9][a-z0-9-]{1,61}[a-z0-9])(?:/.*)?$").bkt
    ] + (if $leg != "" then [$leg] else [] end)
  ) | unique | map(select(. != $b))
')
PRIOR_BUCKET_COUNT=$(jq 'length' <<<"$PRIOR_BUCKETS_JSON")
NEED_POLICY_NARROW=0
if ((PRIOR_BUCKET_COUNT > 0 && ${#STANZAS[@]} > 0)); then
  PRIOR_BUCKET_LIST=$(jq -r 'join(", ")' <<<"$PRIOR_BUCKETS_JSON")
  UNION_ROLE_POLICY=$(jq -n -c --argjson base "$ROLE_POLICY" --argjson prior "$PRIOR_BUCKETS_JSON" '
    $base | .Statement += [
      {Sid:"LegacyListBucket",Effect:"Allow",Action:"s3:ListBucket",Resource:($prior | map("arn:aws:s3:::\(.)"))},
      {Sid:"LegacyObjects",Effect:"Allow",Action:["s3:GetObject","s3:PutObject"],Resource:($prior | map("arn:aws:s3:::\(.)/*"))}
    ]
  ')
  want_union_canon=$(canon "$UNION_ROLE_POLICY")
  if [[ $have_role_canon != "$want_union_canon" ]]; then
    change "role $ROLE inline policy $POLICY (migration union): $role_policy_desc + keep list/get/put on prior bucket(s) $PRIOR_BUCKET_LIST until host cutover succeeds"
    mut iam put-role-policy --role-name "$ROLE" --policy-name "$POLICY" --policy-document "$UNION_ROLE_POLICY"
  fi
  NEED_POLICY_NARROW=1
else
  want_role_canon=$(canon "$ROLE_POLICY")
  if [[ $have_role_canon != "$want_role_canon" ]]; then
    change "role $ROLE inline policy $POLICY: $role_policy_desc"
    mut iam put-role-policy --role-name "$ROLE" --policy-name "$POLICY" --policy-document "$ROLE_POLICY"
  fi
fi

if ((ROLE_FRESH)); then OUT=''; else get 'NoSuchEntity' iam list-attached-role-policies --role-name "$ROLE" --output json; fi
have_ssm=$(jq --arg arn "$SSM_POLICY_ARN" '[.AttachedPolicies[]? | select(.PolicyArn == $arn)] | length' <<<"${OUT:-null}")
if ((have_ssm == 0)); then
  change "role $ROLE attaches managed policy AmazonSSMManagedInstanceCore"
  mut iam attach-role-policy --role-name "$ROLE" --policy-arn "$SSM_POLICY_ARN"
fi

if ((!ROLE_FRESH)); then
  get 'NoSuchEntity' iam list-role-policies --role-name "$ROLE" --output json
  others=$(pick "[.PolicyNames[] | select(. != \"$POLICY\")] | length")
  if ((${others:-0} > 0)); then warn "role $ROLE has $others other inline policy(ies); left as is, remove by hand"; fi
  get 'NoSuchEntity' iam list-attached-role-policies --role-name "$ROLE" --output json
  attached=$(jq --arg arn "$SSM_POLICY_ARN" '[.AttachedPolicies[]? | select(.PolicyArn != $arn)] | length' <<<"${OUT:-null}")
  if ((${attached:-0} > 0)); then warn "role $ROLE has $attached other managed policy(ies) attached; left as is, remove by hand"; fi
fi

get 'NoSuchEntity' iam get-instance-profile --instance-profile-name "$IPROFILE" --output json
if [[ -z $OUT ]]; then
  change "instance profile $IPROFILE created"
  mut iam create-instance-profile --instance-profile-name "$IPROFILE" --output json
  PROFILE_ROLES=''
else
  PROFILE_ROLES=$(pick '.InstanceProfile.Roles[].RoleName')
fi
if [[ -z $PROFILE_ROLES ]]; then
  change "instance profile $IPROFILE holds role $ROLE"
  mut iam add-role-to-instance-profile --instance-profile-name "$IPROFILE" --role-name "$ROLE"
elif [[ $PROFILE_ROLES != "$ROLE" ]]; then
  warn "instance profile $IPROFILE holds $PROFILE_ROLES, not $ROLE; left as is"
fi

# attach to the instance
get '^$' ec2 describe-instances --filters "Name=tag:Name,Values=$BOX" Name=instance-state-name,Values=pending,running,stopping,stopped --output json
n=$(pick '[.Reservations[].Instances[]] | length')
((${n:-0} <= 1)) || die "$n live instances are tagged Name=$BOX; leave one"
IID=$(pick '.Reservations[0].Instances[0].InstanceId')
if [[ -z $IID ]]; then
  if ((OFFLINE)); then IID=instance-id; else warn "no live instance tagged Name=$BOX; profile $IPROFILE not attached"; fi
fi
if [[ -n $IID ]]; then
  get '^$' ec2 describe-iam-instance-profile-associations --filters "Name=instance-id,Values=$IID" Name=state,Values=associated,associating --output json
  have_arn=$(pick '.IamInstanceProfileAssociations[0].IamInstanceProfile.Arn')
  if [[ -z $have_arn ]]; then
    change "instance profile $IPROFILE associated with $IID"
    if ((DRY)); then
      mut ec2 associate-iam-instance-profile --instance-id "$IID" --iam-instance-profile "Name=$IPROFILE" --output json
    else
      try=1
      while ! OUT=$(A ec2 associate-iam-instance-profile --instance-id "$IID" --iam-instance-profile "Name=$IPROFILE" --output json 2>&1); do
        if ((try < 10)) && grep -q 'Invalid IAM Instance Profile' <<<"$OUT"; then
          try=$((try + 1))
          sleep 6
        else
          die "associate-iam-instance-profile failed: $(grep -m1 . <<<"$OUT")"
        fi
      done
    fi
  elif [[ $have_arn != */"$IPROFILE" ]]; then
    warn "instance $IID has profile $have_arn, not $IPROFILE; left as is, replace by hand"
  fi
fi

ssm_run_remote() {
  local iid=$1 b64=$2 ping params cmd_id inv state='' stdout_text stderr_text resp_code i
  [[ -n $iid && $iid == i-* ]] || die "no live EC2 instance tagged Name=$BOX; cannot reach box over SSM (failing closed)"
  get '^$' ssm describe-instance-information --filters "Key=InstanceIds,Values=$iid" --output json
  ping=$(pick '.InstanceInformationList[0].PingStatus')
  [[ $ping == Online ]] || die "SSM PingStatus for $BOX ($iid) is '${ping:-missing}', want Online (failing closed)"
  params=$(jq -n -c --arg cmd "printf '%s' '$b64' | base64 -d | bash" '{commands:[$cmd]}')
  cmd_id=$(A ssm send-command --instance-ids "$iid" --document-name AWS-RunShellScript --parameters "$params" \
    --query Command.CommandId --output text 2>&1) || die "ssm send-command on $BOX ($iid) failed: $(grep -m1 . <<<"$cmd_id")"
  for ((i = 0; i < 150; i++)); do
    inv=$(A ssm get-command-invocation --command-id "$cmd_id" --instance-id "$iid" --output json 2>/dev/null || true)
    state=$(jq -r '.Status // empty' <<<"${inv:-null}" 2>/dev/null || true)
    case $state in
      Success | Failed | Cancelled | TimedOut | DeliveryTimedOut | ExecutionTimedOut) break ;;
    esac
    sleep 2
  done
  stdout_text=$(jq -r '.StandardOutputContent // empty' <<<"${inv:-null}" 2>/dev/null || true)
  stderr_text=$(jq -r '.StandardErrorContent // empty' <<<"${inv:-null}" 2>/dev/null || true)
  resp_code=$(jq -r '.ResponseCode // 1' <<<"${inv:-null}" 2>/dev/null || echo 1)
  box_out="$stdout_text"
  if [[ -n $stderr_text ]]; then
    if [[ -n $box_out ]]; then box_out+=$'\n'"$stderr_text"; else box_out="$stderr_text"; fi
  fi
  if [[ $state == Success ]]; then
    rc=0
  else
    rc=${resp_code:-1}
    if ((rc == 0)); then rc=1; fi
  fi
}

# stanzas on the box
if ((${#STANZAS[@]} > 0)); then
  [[ -n $BOX_SSH ]] || BOX_SSH=$BOX
  blobs=''
  for u in ${UNITS[@]+"${UNITS[@]}"}; do
    [[ -f $HERE/boxes/$BOX.units/$u ]] || die "unit file $HERE/boxes/$BOX.units/$u missing"
    blobs+="$u:$(base64 <"$HERE/boxes/$BOX.units/$u" | tr -d '\n')"$'\n'
  done
  stanza_lines=$(printf '%s\n' "${STANZAS[@]}")
  verify_lines=$(printf '%s\n' ${VERIFY_UNITS[@]+"${VERIFY_UNITS[@]}"})
  unit_lines=$(printf '%s\n' ${UNITS[@]+"${UNITS[@]}"})
  pgbackrest_conf="[global]
repo1-type=s3
repo1-s3-bucket=$B
repo1-s3-endpoint=s3.$REGION.amazonaws.com
repo1-s3-region=$REGION
repo1-s3-key-type=auto
repo1-cipher-type=aes-256-cbc
repo1-retention-full-type=$RETENTION_FULL_TYPE
repo1-retention-full=$RETENTION_FULL
repo1-retention-diff=$RETENTION_DIFF
expire-auto=$EXPIRE_AUTO
process-max=$BACKUP_PROCESS_MAX
compress-type=zst
compress-level=3
start-fast=y
resume=$RESUME_OPT
archive-timeout=120
archive-async=y
spool-path=/var/spool/pgbackrest
log-path=/var/log/pgbackrest
log-level-console=warn
log-level-file=info

[global:archive-push]
process-max=2"
  while IFS='|' read -r st rpath _ port pgdata sock; do
    [[ -n $st ]] || continue
    pgbackrest_conf+="

[$st]
repo1-path=$rpath
pg1-path=$pgdata
pg1-port=$port
pg1-socket-path=$sock"
  done <<<"$stanza_lines"

  if ((DRY && OFFLINE)); then
    change "/etc/pgbackrest/pgbackrest.conf: S3 repo $B, instance-role credentials, expire-auto=$EXPIRE_AUTO, resume=$RESUME_OPT, retention full=$RETENTION_FULL ($RETENTION_FULL_TYPE) diff=$RETENTION_DIFF"
    printf '%s\n' "$pgbackrest_conf" | sed 's/^/  /'
    if ((!ESCROW_CONFIRMED)); then
      echo "note: creating a new /etc/pgbackrest/conf.d/cipher.conf requires --escrow-confirmed or PGBACKREST_CIPHER_ESCROW_CONFIRMED=1 (escrow into 1Password Prod vault; never printed)"
    fi
    if ((NEED_POLICY_NARROW)); then
      echo "note: role $ROLE inline policy $POLICY would be narrowed to $B only after remote host cutover and pgbackrest check pass"
    fi
    if [[ $SSH_OPEN == false ]]; then
      echo "dry run offline: skipped SSM send-command to $BOX; rendered /etc/pgbackrest/pgbackrest.conf preview above"
    else
      echo "dry run offline: skipped ssh to $BOX_SSH; rendered /etc/pgbackrest/pgbackrest.conf preview above"
    fi
  else
  remote_vars=$(
    printf '%s=%q\n' DRY "$DRY" FULL "$FULL" ESCROW_CONFIRMED "$ESCROW_CONFIRMED" BOX "$BOX" BUCKET "$B" REGION "$REGION" PG_MAJOR "$PG_MAJOR" \
      RET_FULL "$RETENTION_FULL" RET_TYPE "$RETENTION_FULL_TYPE" RET_DIFF "$RETENTION_DIFF" \
      EXPIRE_AUTO "$EXPIRE_AUTO" RESUME_OPT "$RESUME_OPT" \
      PROCESS_MAX "$BACKUP_PROCESS_MAX" READ_MBPS "$BACKUP_READ_MBPS" \
      PGBACKREST_CONF "$pgbackrest_conf" \
      STANZA_LINES "$stanza_lines" UNIT_BLOBS "$blobs" UNIT_LINES "$unit_lines" VERIFY_LINES "$verify_lines"
  )
  read -r -d '' remote_body <<'REMOTE' || true
set -euo pipefail
set +x
changes=0 bad=0
change() { changes=$((changes + 1)); if ((DRY)); then echo "would change: $*"; else echo "changed: $*"; fi; }
warn() { echo "warning: $*"; }
as_pg() { runuser -u postgres -- "$@" </dev/null; }
pgq() { as_pg psql -p "$1" -d postgres -Atqc "$2"; }

put_text() { # put_text <path> <mode> <owner:group> <text> <what>
  local path=$1 mode=$2 owner=$3 text=$4 what=$5 tmp
  if [[ -f $path && $(cat "$path") == "$text" && $(stat -c '%a %U:%G' "$path") == "${mode#0} $owner" ]]; then return 0; fi
  change "$what"
  if ((DRY)); then return 0; fi
  tmp=$(mktemp "$path.XXXXXX")
  chmod "$mode" "$tmp"
  chown "$owner" "$tmp"
  printf '%s\n' "$text" >"$tmp"
  mv -f "$tmp" "$path"
}
ensure_dir() { # ensure_dir <path> <mode> <owner:group>
  if [[ -d $1 && $(stat -c '%a %U:%G' "$1") == "${2#0} $3" ]]; then return 0; fi
  change "directory $1 $2 $3"
  if ((DRY)); then return 0; fi
  install -d -m "$2" -o "${3%%:*}" -g "${3##*:}" "$1"
}

OLD_BUCKET=''
if [[ -f /etc/pgbackrest/pgbackrest.conf ]]; then
  OLD_BUCKET=$(awk -F= '/^[[:space:]]*repo1-s3-bucket[[:space:]]*=/{gsub(/[[:space:]]/, "", $2); print $2; exit}' /etc/pgbackrest/pgbackrest.conf)
fi
BUCKET_DIFFERS=0
if ((DRY)) && [[ -n $OLD_BUCKET && $OLD_BUCKET != "$BUCKET" ]]; then
  BUCKET_DIFFERS=1
fi

# Verify cipher escrow precondition BEFORE mutating /etc/pgbackrest/pgbackrest.conf or any host state.
CIPHER=/etc/pgbackrest/conf.d/cipher.conf
NEED_NEW_CIPHER=0
if ! grep -q '^repo1-cipher-pass=.' "$CIPHER" 2>/dev/null; then
  NEED_NEW_CIPHER=1
  if ((!ESCROW_CONFIRMED)); then
    cat >&2 <<ESCROW
backup.sh: creating a new $CIPHER requires cipher escrow confirmation.
Before generating a new pgBackRest repo cipher passphrase for $BOX ($BUCKET):
  1. Prepare an item in the 1Password Prod vault (e.g. "pgBackRest cipher - $BOX ($BUCKET)").
  2. Rerun backup.sh with --escrow-confirmed or PGBACKREST_CIPHER_ESCROW_CONFIRMED=1.
  3. Immediately escrow $CIPHER into the 1Password Prod vault via root over SSM without printing the passphrase to terminal logs.
ESCROW
    if ((DRY)); then
      change "$CIPHER: new cipher passphrase would be generated once --escrow-confirmed is set (root:postgres 0640, never printed)"
    else
      exit 1
    fi
  fi
fi

ensure_dir /etc/pgbackrest 0750 root:postgres
ensure_dir /etc/pgbackrest/conf.d 0750 root:postgres
for d in /var/lib/pgbackrest /var/log/pgbackrest /var/spool/pgbackrest; do ensure_dir "$d" 0750 postgres:postgres; done

if ((NEED_NEW_CIPHER && ESCROW_CONFIRMED)); then
  change "$CIPHER: new cipher passphrase generated here, root:postgres 0640, never printed"
  if ((!DRY)); then
    umask 077
    tmp=$(mktemp /etc/pgbackrest/conf.d/.cipher.XXXXXX)
    { printf '[global]\nrepo1-cipher-pass='; openssl rand -base64 48 | tr -d '\n'; printf '\n'; } >"$tmp"
    chown root:postgres "$tmp"
    chmod 0640 "$tmp"
    mv -f "$tmp" "$CIPHER"
    cat <<ESCROW
IMPORTANT: $CIPHER was created for $BOX ($BUCKET). Its passphrase was never printed.
Escrow $CIPHER into the 1Password Prod vault immediately (e.g. item "pgBackRest cipher - $BOX ($BUCKET)") via root over SSM without printing it to terminal logs.
ESCROW
  fi
fi
if [[ -f $CIPHER && $(stat -c '%a %U:%G' "$CIPHER") != "640 root:postgres" ]]; then warn "$CIPHER is not root:postgres 0640"; bad=1; fi

put_text /etc/pgbackrest/pgbackrest.conf 0640 root:postgres "$PGBACKREST_CONF" "/etc/pgbackrest/pgbackrest.conf: S3 repo $BUCKET, instance-role credentials, expire-auto=$EXPIRE_AUTO, resume=$RESUME_OPT, retention full=$RET_FULL ($RET_TYPE) diff=$RET_DIFF"

LAGGED=/usr/local/sbin/pgbackrest-lagged-full
read -r -d '' lagged <<'WRAP' || true
#!/bin/sh
# usage: pgbackrest-lagged-full <stanza> <port> [full|diff]. One backup, with subscription lag saved before, every 60 s during and after.
set -u
S=$1 P=$2 T=${3:-full}
L=/var/log/pgbackrest/$S.$T
Q="select to_char(now() at time zone 'utc', 'YYYY-MM-DD HH24:MI:SS'), subname, worker_type, pg_wal_lsn_diff(latest_end_lsn, received_lsn), date_trunc('second', now() - last_msg_receipt_time) from pg_stat_subscription"
lag() { psql -p "$P" -d postgres -AtF'|' -c "$Q"; }
date -u +%FT%TZ >"$L.started"
lag >"$L.lag-before.txt"
: >"$L.lag-during.txt"
(while :; do lag >>"$L.lag-during.txt"; sleep 60; done) &
W=$!
pgbackrest --stanza="$S" --type="$T" backup
rc=$?
kill "$W" 2>/dev/null
lag >"$L.lag-after.txt"
date -u +%FT%TZ >"$L.finished"
echo "$rc" >"$L.rc"
exit "$rc"
WRAP
put_text "$LAGGED" 0755 root:root "$lagged" "$LAGGED: one backup with subscription lag saved before, during and after"

while IFS='|' read -r st rpath cluster port pgdata sock; do
  [[ -n $st ]] || continue
  echo "-- stanza $st: cluster $PG_MAJOR/$cluster port $port, repo path $rpath"
  amode=$(pgq "$port" 'show archive_mode')
  pend=$(pgq "$port" "select pending_restart from pg_settings where name = 'archive_mode'")
  if [[ $amode != on || $pend != f ]]; then
    warn "stanza $st: archive_mode is $amode (pending_restart $pend); STOP, a restart is the main session's call. The rest is done, archive_command is not touched."
    bad=1
    archive_ok=0
  else
    archive_ok=1
  fi

  code=99
  if ((BUCKET_DIFFERS)); then
    change "stanza $st: target bucket $BUCKET differs from host's current bucket ($OLD_BUCKET); would ensure stanza in $BUCKET$rpath"
  else
    if [[ -f /etc/pgbackrest/pgbackrest.conf && -s $CIPHER ]]; then
      code=$(as_pg pgbackrest --stanza="$st" --output=json info | jq -r '.[0].status.code')
    fi
    if [[ $code == 1 || ($code == 99 && ! -s $CIPHER) ]]; then
      change "stanza $st created in $BUCKET$rpath (encrypted repo)"
      if ((!DRY)); then as_pg pgbackrest --stanza="$st" stanza-create; fi
    elif [[ $code == 99 ]]; then
      echo "stanza $st: info answered code 99:"
      as_pg pgbackrest --stanza="$st" info | sed -n '1,12p' || true
      exit 1
    fi
  fi

  afile=/etc/postgresql/$PG_MAJOR/$cluster/conf.d/zz-pgmove-archive.conf
  acmd="pgbackrest --stanza=$st archive-push %p"
  if ((archive_ok)); then
    want="archive_mode = on
archive_command = '$acmd'"
    live=$(pgq "$port" 'show archive_command')
    if [[ $live != "$acmd" ]]; then
      put_text "$afile" 0644 postgres:postgres "$want" "$afile: archive_command pgbackrest archive-push for $st, applied by reload"
      if ((!DRY)); then
        systemctl reload "postgresql@$PG_MAJOR-$cluster"
        for _ in $(seq 20); do
          if [[ $(pgq "$port" 'show archive_command') == "$acmd" ]]; then break; fi
          sleep 1
        done
        row=$(pgq "$port" "select setting || ' ' || coalesce(sourcefile, '') || ' ' || pending_restart from pg_settings where name = 'archive_command'")
        [[ $row == "$acmd $afile false" ]] || { echo "archive_command is not live from $afile: $row"; exit 1; }
      fi
    fi
  fi

  if ((DRY)); then
    echo "dry run: pgbackrest check skipped"
  else
    rc=0
    as_pg pgbackrest --stanza="$st" check || rc=$?
    echo "check $st: rc=$rc"
    if ((rc)); then bad=1; fi
  fi

  if ((BUCKET_DIFFERS)); then
    if ((FULL)); then
      echo "stanza $st: target bucket $BUCKET differs from host's current bucket ($OLD_BUCKET); backup state on $BUCKET unknown in dry-run (would run full backup)"
    else
      echo "stanza $st: target bucket $BUCKET differs from host's current bucket ($OLD_BUCKET); backup state on $BUCKET unknown in dry-run (pass --full to run full backup)"
    fi
  else
    has_full=0
    if ((!DRY)) || [[ -f /etc/pgbackrest/pgbackrest.conf && -s $CIPHER && $code != 1 ]]; then
      has_full=$(as_pg pgbackrest --stanza="$st" --output=json info | jq -r '[.[0].backup[]? | select(.type == "full" and .timestamp.stop != null)] | length')
    fi
    if ((has_full > 0)); then
      echo "stanza $st: $has_full full backup(s) listed"
    elif ((FULL)) && ((!bad)); then
      unit=pgbackrest-first-full-$st.service
      sub=$(systemctl show -p SubState --value "$unit" 2>/dev/null || true)
      if [[ $sub == running ]]; then
        echo "stanza $st: first full running as $unit"
      else
        dev=$(findmnt -no SOURCE --target "$pgdata")
        change "first full of $st started as transient unit $unit (Nice 10, CPUQuota 200%, IOWeight 10, read cap ${READ_MBPS}M on $dev)"
        if ((!DRY)); then
          systemctl reset-failed "$unit" 2>/dev/null || true
          systemctl stop "$unit" 2>/dev/null || true
          systemd-run --unit="${unit%.service}" --description="first pgBackRest full of stanza $st" \
            -p User=postgres -p Group=postgres -p Nice=10 -p CPUQuota=200% -p CPUWeight=10 -p IOWeight=10 \
            -p IOSchedulingClass=best-effort -p IOSchedulingPriority=7 -p MemoryMax=4G -p RemainAfterExit=yes \
            -p "IOReadBandwidthMax=$dev ${READ_MBPS}M" \
            "$LAGGED" "$st" "$port" full
        fi
      fi
    else
      echo "stanza $st: no full listed; pass --full to start one"
    fi
  fi
done <<<"$STANZA_LINES"

reload=0
while IFS=: read -r name b64; do
  [[ -n $name ]] || continue
  text=$(printf '%s' "$b64" | base64 -d)
  before=$changes
  put_text "/etc/systemd/system/$name" 0644 root:root "$text" "unit file $name installed, not enabled"
  if ((changes != before)); then reload=1; fi
done <<<"$UNIT_BLOBS"
if ((reload)) && ((!DRY)); then systemctl daemon-reload; fi
for name in $UNIT_LINES $VERIFY_LINES; do
  en=$(systemctl is-enabled "$name" 2>&1 || true)
  case $name in *@.service) ac=template ;; *) ac=$(systemctl is-active "$name" 2>&1 || true) ;; esac
  echo "unit $name: $en, $ac"
  case $name in
    *.timer) if [[ $en == enabled || $ac == active ]]; then warn "timer $name is $en and $ac; it switches with its box, nothing here changes it"; fi ;;
  esac
  if [[ $en == *"No such file"* ]] && ((!DRY)); then warn "unit $name does not exist"; fi
done

echo "remote: $changes change(s)"
exit "$bad"
REMOTE
  script=$(printf '%s\n%s\n' "$remote_vars" "$remote_body" | base64 | tr -d '\n')
  rc=0
  box_out=''
  if [[ $SSH_OPEN == false ]]; then
    ssm_run_remote "$IID" "$script"
  else
    box_out=$(ssh -o BatchMode=yes -o ConnectTimeout=15 "$BOX_SSH" 'sudo -n bash -c "$(base64 -d)"' <<<"$script" 2>&1) || rc=$?
  fi
  printf '%s\n' "$box_out"
  n=$(grep -c -E '^(changed|would change):' <<<"$box_out" || true)
  changes=$((changes + n))
  if ((rc)); then
    if ((DRY)) && [[ $SSH_OPEN == true ]] && ! grep -q '^remote:' <<<"$box_out"; then
      echo "dry run: the box part could not read $BOX_SSH (rc=$rc), its steps are not listed"
    else
      die "box part on $BOX exited $rc"
    fi
  elif ((NEED_POLICY_NARROW)); then
    change "role $ROLE inline policy $POLICY narrowed to $B only ($role_policy_desc) after host cutover and pgbackrest check"
    mut iam put-role-policy --role-name "$ROLE" --policy-name "$POLICY" --policy-document "$ROLE_POLICY"
  fi
  fi
fi

if ((DRY)); then echo "dry run: nothing ran"; fi
echo "$BOX: $changes change(s)"
