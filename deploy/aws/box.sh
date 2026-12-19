#!/usr/bin/env bash
# Creates one AWS box from boxes/<box>.conf and converges on rerun. Formatting and mounting the data volumes is not this script's job.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
export AWS_PAGER='' AWS_EC2_METADATA_DISABLED=true

usage() {
  cat >&2 <<EOF
usage: $0 <box> [--dry-run]
boxes: $(for f in "$HERE"/boxes/*.conf; do basename "$f" .conf; done | paste -sd' ' -)
Ensures, each step found again by its Name tag: optional key pair (required unless SSH_OPEN=false; PUBKEY=none skips static key import and ignores BOX_PUBKEY), security group
(tcp 22 in when SSH_OPEN=true, plus the conf's INGRESS CIDR rules and SG_INGRESS sg-to-sg rules),
instance (Ubuntu 24.04 from Canonical's SSM parameter, cloud-init first-boot hostname user-data, IMDSv2 required, termination protection on, optional SUBNET_ID / BOX_SUBNET_ID — required with NAT or SSM VPC Interface Endpoints when PUBLIC_IP=false and SSM_ENABLED=true — and --no-associate-public-ip-address when PUBLIC_IP=false),
SSM IAM role/instance profile (AmazonSSMManagedInstanceCore when SSM_ENABLED=true, default when SSH_OPEN=false),
gp3 volumes attached and tagged, and one Elastic IP associated when PUBLIC_IP=true. Never deletes or terminates; stops an instance only to change its type, and only with BOX_RESIZE=1.
Prints "changed:" lines and ends "<box>: <n> change(s)". --dry-run prints each aws command it would run.
Reads need a live session; a dry run without one lists every step as missing and says so.
EOF
  exit 2
}

BOX=${1:-}
[[ -n $BOX ]] || usage
shift
DRY=0
for a in "$@"; do
  case $a in
    --dry-run) DRY=1 ;;
    *) usage ;;
  esac
done
[[ $BOX =~ ^[a-z0-9-]+$ && -f $HERE/boxes/$BOX.conf ]] || { echo "box.sh: no box $BOX ($HERE/boxes/$BOX.conf)" >&2; usage; }

die() { echo "box.sh: $*" >&2; exit 1; }
command -v aws >/dev/null || die "aws CLI not found"
command -v jq >/dev/null || die "jq not found"

PROFILE='' ACCOUNT='' REGION='' INSTANCE_TYPE='' ARCH='' PUBKEY='' BACKUP_BUCKET=''
VOLUMES=() INGRESS=() SG_INGRESS=()
SSH_OPEN=true PUBLIC_IP=true SUBNET_ID='' VPC_ID='' SSM_ENABLED=''
# shellcheck source=/dev/null
source "$HERE/boxes/$BOX.conf"
PROFILE=${PROFILE:-${AWS_PROFILE:-}}
REGION=${REGION:-${AWS_REGION:-}}
SUBNET_ID=${SUBNET_ID:-${BOX_SUBNET_ID:-}}
[[ -n $PROFILE ]] || die "no AWS profile: set PROFILE in boxes/$BOX.conf or AWS_PROFILE"
[[ -n $REGION ]] || die "no region: set REGION in boxes/$BOX.conf or AWS_REGION"
[[ -n $INSTANCE_TYPE ]] || die "INSTANCE_TYPE missing in boxes/$BOX.conf"
case $ARCH in
  arm64) CANON_ARCH=arm64 ;;
  x86_64) CANON_ARCH=amd64 ;;
  *) die "ARCH in boxes/$BOX.conf must be arm64 or x86_64" ;;
esac
case $SSH_OPEN in
  true | false) ;;
  *) die "SSH_OPEN in boxes/$BOX.conf must be true or false" ;;
esac
case $PUBLIC_IP in
  true | false) ;;
  *) die "PUBLIC_IP in boxes/$BOX.conf must be true or false" ;;
esac
if [[ -z $SSM_ENABLED ]]; then
  if [[ $SSH_OPEN == false ]]; then SSM_ENABLED=true; else SSM_ENABLED=false; fi
fi
case $SSM_ENABLED in
  true | false) ;;
  *) die "SSM_ENABLED in boxes/$BOX.conf must be true or false" ;;
esac
if [[ $PUBLIC_IP == false && $SSM_ENABLED == true && -z $SUBNET_ID ]]; then
  die "PUBLIC_IP=false with SSM_ENABLED=true requires SUBNET_ID (set in boxes/$BOX.conf or BOX_SUBNET_ID) in a private subnet with NAT egress or VPC Interface Endpoints (ssm, ssmmessages, ec2messages)"
fi
if [[ -n $SUBNET_ID ]]; then
  [[ $SUBNET_ID =~ ^subnet-[a-z0-9]+$ ]] || die "SUBNET_ID '$SUBNET_ID' must be subnet-..."
fi
if [[ -n $VPC_ID ]]; then
  [[ $VPC_ID =~ ^vpc-[a-z0-9]+$ ]] || die "VPC_ID '$VPC_ID' must be vpc-..."
fi
if [[ $PUBKEY == none ]]; then
  [[ $SSH_OPEN == false ]] || die "PUBKEY=none cannot be used when SSH_OPEN=true"
  PUBKEY=''
else
  PUBKEY=${PUBKEY:-${BOX_PUBKEY:-}}
fi
if [[ -n $PUBKEY ]]; then
  PUBKEY=${PUBKEY/#\~/$HOME}
  [[ -f $PUBKEY ]] || die "public key $PUBKEY does not exist"
  case $(cut -d' ' -f1 "$PUBKEY") in
    ssh-ed25519 | ssh-rsa | ecdsa-sha2-*) ;;
    *) die "$PUBKEY is not an ssh public key" ;;
  esac
elif [[ $SSH_OPEN == true ]]; then
  die "no public key: set PUBKEY in boxes/$BOX.conf or BOX_PUBKEY (path to a .pub file)"
fi
((${#VOLUMES[@]} > 0)) || die "VOLUMES missing in boxes/$BOX.conf"

A() { aws --profile "$PROFILE" --region "$REGION" "$@"; }

changes=0 OFFLINE=0 OUT=''
change() { changes=$((changes + 1)); if ((DRY)); then echo "would change: $*"; else echo "changed: $*"; fi; }
warn() { echo "warning: $*"; }

rd() {
  if ((OFFLINE)); then OUT=''; return 0; fi
  OUT=$(A "$@")
}

rd_or() {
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

if ! ident=$(A sts get-caller-identity --output json 2>&1); then
  if ((DRY)); then
    OFFLINE=1
    echo "dry run offline: sts get-caller-identity failed for profile $PROFILE ($(grep -m1 . <<<"$ident")); no state is read, every step is listed as missing"
  else
    die "no live session for profile $PROFILE: sts get-caller-identity failed: $(grep -m1 . <<<"$ident")"
  fi
else
  acct=$(jq -r .Account <<<"$ident")
  [[ -z $ACCOUNT || $ACCOUNT == "$acct" ]] || die "profile $PROFILE is account $acct, boxes/$BOX.conf wants $ACCOUNT"
  echo "$BOX: account $acct, region $REGION, $INSTANCE_TYPE ($ARCH)"
fi

parse_vol() { IFS=: read -r V_NAME V_SIZE V_IOPS V_TP <<<"$1"; }
vol_flags() {
  VF=(--size "$V_SIZE")
  if [[ -n ${V_IOPS:-} ]]; then VF+=(--iops "$V_IOPS"); fi
  if [[ -n ${V_TP:-} ]]; then VF+=(--throughput "$V_TP"); fi
}
root_mapping() {
  local ebs="VolumeSize=$V_SIZE,VolumeType=gp3,DeleteOnTermination=true"
  if [[ -n ${V_IOPS:-} ]]; then ebs+=",Iops=$V_IOPS"; fi
  if [[ -n ${V_TP:-} ]]; then ebs+=",Throughput=$V_TP"; fi
  echo "DeviceName=/dev/sda1,Ebs={$ebs}"
}

ROOT_SPEC=''
DATA_SPECS=()
for spec in "${VOLUMES[@]}"; do
  [[ $spec =~ ^[a-z0-9]+:[0-9]+(:[0-9]*){0,2}$ ]] || die "VOLUMES entry '$spec' must be name:sizeGB[:iops[:throughputMBps]]"
  if [[ $spec == root:* ]]; then ROOT_SPEC=$spec; else DATA_SPECS+=("$spec"); fi
done
[[ -n $ROOT_SPEC ]] || die "VOLUMES in boxes/$BOX.conf needs a root:<GB> entry"

# key pair
KEY=''
if [[ -n $PUBKEY ]]; then
  rd ec2 describe-key-pairs --filters "Name=tag:Name,Values=$BOX" --output json
  KEY=$(pick '.KeyPairs[0].KeyName')
  if [[ -z $KEY ]]; then
    change "key pair $BOX imported from $PUBKEY"
    mut ec2 import-key-pair --key-name "$BOX" --public-key-material "fileb://$PUBKEY" \
      --tag-specifications "ResourceType=key-pair,Tags=[{Key=Name,Value=$BOX}]" --output json
    KEY=$BOX
  fi
fi

# security group
if [[ -n $VPC_ID ]]; then
  VPC=$VPC_ID
elif [[ -n $SUBNET_ID ]]; then
  rd ec2 describe-subnets --subnet-ids "$SUBNET_ID" --output json
  VPC=$(pick '.Subnets[0].VpcId')
  if [[ -z $VPC ]]; then
    if ((OFFLINE)); then VPC=vpc-for-$SUBNET_ID; else die "subnet $SUBNET_ID not found in $REGION on profile $PROFILE"; fi
  fi
else
  rd ec2 describe-vpcs --filters Name=is-default,Values=true --output json
  VPC=$(pick '.Vpcs[0].VpcId')
  if [[ -z $VPC ]]; then
    if ((OFFLINE)); then VPC=default-vpc-id; else die "no default VPC in $REGION on profile $PROFILE"; fi
  fi
fi
SGNAME=$BOX-ssh
if [[ $SSH_OPEN == true ]]; then
  SGDESC="$BOX: key-only ssh"
else
  SGDESC="$BOX: no public ssh (SSM-managed)"
fi
rd ec2 describe-security-groups --filters "Name=tag:Name,Values=$SGNAME" "Name=vpc-id,Values=$VPC" --output json
SG=$(pick '.SecurityGroups[0].GroupId')
SGPERMS=$(pick '.SecurityGroups[0].IpPermissions // []' | jq -c . 2>/dev/null || true)
[[ -n $SGPERMS ]] || SGPERMS='[]'
if [[ -z $SG ]]; then
  change "security group $SGNAME in $VPC"
  mut ec2 create-security-group --group-name "$SGNAME" --description "$SGDESC" --vpc-id "$VPC" \
    --tag-specifications "ResourceType=security-group,Tags=[{Key=Name,Value=$SGNAME}]" --output json
  SG=$(pick .GroupId)
  if ((DRY)); then SG=new-security-group-id; fi
fi
RULES=()
if [[ $SSH_OPEN == true ]]; then RULES+=("tcp:22:0.0.0.0/0"); fi
for r in ${INGRESS[@]+"${INGRESS[@]}"}; do RULES+=("$r"); done
for r in ${RULES[@]+"${RULES[@]}"}; do
  [[ $r =~ ^(tcp|udp):[0-9]+:[0-9./]+$ ]] || die "INGRESS entry '$r' must be tcp|udp:port:cidr"
  IFS=: read -r R_PROTO R_PORT R_CIDR <<<"$r"
  have=$(jq --arg p "$R_PROTO" --argjson port "$R_PORT" --arg c "$R_CIDR" '[.[] | select(.IpProtocol==$p and .FromPort==$port and .ToPort==$port and ([.IpRanges[].CidrIp] | index($c)))] | length' <<<"$SGPERMS")
  if ((have == 0)); then
    change "security group $SGNAME allows $R_PROTO $R_PORT from $R_CIDR"
    mut ec2 authorize-security-group-ingress --group-id "$SG" --protocol "$R_PROTO" --port "$R_PORT" --cidr "$R_CIDR" --output json
  fi
done
SG_RULE_ENTRIES=()
for r in ${SG_INGRESS[@]+"${SG_INGRESS[@]}"}; do
  [[ $r =~ ^(tcp|udp):[0-9]+:[a-z0-9-]+$ ]] || die "SG_INGRESS entry '$r' must be tcp|udp:port:sg-name"
  IFS=: read -r R_PROTO R_PORT R_SRC <<<"$r"
  if [[ $R_SRC == sg-* ]]; then
    SRC_SG=$R_SRC
  else
    rd ec2 describe-security-groups --filters "Name=group-name,Values=$R_SRC" "Name=vpc-id,Values=$VPC" --output json
    SRC_SG=$(pick '.SecurityGroups[0].GroupId')
    if [[ -z $SRC_SG ]]; then
      if ((OFFLINE || DRY)); then SRC_SG="sg-id-$R_SRC"; else die "SG_INGRESS source security group $R_SRC not found in VPC $VPC"; fi
    fi
  fi
  SG_RULE_ENTRIES+=("$R_PROTO:$R_PORT:$SRC_SG")
  have=$(jq --arg p "$R_PROTO" --argjson port "$R_PORT" --arg sg "$SRC_SG" '[.[] | select(.IpProtocol==$p and .FromPort==$port and .ToPort==$port and ([.UserIdGroupPairs[].GroupId] | index($sg)))] | length' <<<"$SGPERMS")
  if ((have == 0)); then
    change "security group $SGNAME allows $R_PROTO $R_PORT from security group $R_SRC ($SRC_SG)"
    mut ec2 authorize-security-group-ingress --group-id "$SG" --protocol "$R_PROTO" --port "$R_PORT" --source-group "$SRC_SG" --output json
  fi
done
if ((${#RULES[@]} > 0)); then
  RULES_JSON=$(printf '%s\n' "${RULES[@]}" | jq -R 'split(":") | {p: .[0], port: (.[1] | tonumber), c: .[2]}' | jq -sc .)
else
  RULES_JSON='[]'
fi
if ((${#SG_RULE_ENTRIES[@]} > 0)); then
  SG_RULES_JSON=$(printf '%s\n' "${SG_RULE_ENTRIES[@]}" | jq -R 'split(":") | {p: .[0], port: (.[1] | tonumber), sg: .[2]}' | jq -sc .)
else
  SG_RULES_JSON='[]'
fi
extra=$(jq --argjson rules "$RULES_JSON" --argjson sgrules "$SG_RULES_JSON" '
  [
    .[] as $x |
    (
      ($x.IpRanges[]? | {kind: "cidr", p: $x.IpProtocol, from: $x.FromPort, to: $x.ToPort, v: .CidrIp}),
      ($x.UserIdGroupPairs[]? | {kind: "sg", p: $x.IpProtocol, from: $x.FromPort, to: $x.ToPort, v: .GroupId}),
      ($x.Ipv6Ranges[]? | {kind: "ipv6", p: $x.IpProtocol, from: $x.FromPort, to: $x.ToPort, v: .CidrIpv6}),
      ($x.PrefixListIds[]? | {kind: "pl", p: $x.IpProtocol, from: $x.FromPort, to: $x.ToPort, v: .PrefixListId})
    )
    | select((
        (.kind == "cidr" and (. as $e | any($rules[]; .p == $e.p and .port == $e.from and .port == $e.to and .c == $e.v)))
        or
        (.kind == "sg" and (. as $e | any($sgrules[]; .p == $e.p and .port == $e.from and .port == $e.to and .sg == $e.v)))
      ) | not)
  ] | length
' <<<"$SGPERMS")
if ((extra > 0)); then warn "security group $SGNAME has $extra inbound rule(s) besides the conf's; left as is, remove by hand"; fi

# instance
rd ec2 describe-instances --filters "Name=tag:Name,Values=$BOX" Name=instance-state-name,Values=pending,running,stopping,stopped --output json
n=$(pick '[.Reservations[].Instances[]] | length')
((${n:-0} <= 1)) || die "$n live instances are tagged Name=$BOX; leave one"
IID=$(pick '.Reservations[0].Instances[0].InstanceId')
AZ=$(pick '.Reservations[0].Instances[0].Placement.AvailabilityZone')
PRIV_IP=$(pick '.Reservations[0].Instances[0].PrivateIpAddress')
PUB_IP=$(pick '.Reservations[0].Instances[0].PublicIpAddress')
if [[ -z $IID ]]; then
  if [[ $PUBLIC_IP == false && $SSM_ENABLED == true ]] && ((!OFFLINE)); then
    rd ec2 describe-route-tables --filters "Name=association.subnet-id,Values=$SUBNET_ID" --output json
    if [[ $(pick '.RouteTables | length') == 0 ]]; then
      rd ec2 describe-route-tables --filters "Name=vpc-id,Values=$VPC" "Name=association.main,Values=true" --output json
    fi
    has_nat=$(jq '
      [
        .RouteTables[]?.Routes[]?
        | select(
            (.State == "active")
            and (.DestinationCidrBlock == "0.0.0.0/0")
            and (
              ((.NatGatewayId // "") | startswith("nat-"))
              or ((.TransitGatewayId // "") | startswith("tgw-"))
              or ((.NetworkInterfaceId // "") | startswith("eni-"))
              or ((.InstanceId // "") | startswith("i-"))
            )
          )
      ] | length
    ' <<<"${OUT:-null}")
    if ((has_nat == 0)); then
      rd ec2 describe-vpc-endpoints --filters "Name=vpc-id,Values=$VPC" "Name=vpc-endpoint-type,Values=Interface" --output json
      has_vpce=$(jq --arg r "$REGION" '
        [
          .VpcEndpoints[]?
          | select(((.State // "") | ascii_downcase) == "available")
          | .ServiceName
        ] as $svcs
        | ["com.amazonaws.\($r).ssm", "com.amazonaws.\($r).ssmmessages", "com.amazonaws.\($r).ec2messages"]
        | all(. as $need | $svcs | index($need) != null)
      ' <<<"${OUT:-null}")
      if [[ $has_vpce != true ]]; then
        die "subnet $SUBNET_ID in VPC $VPC has neither an active NAT route (0.0.0.0/0 -> nat-/tgw-/eni-/i-) nor available VPC Interface Endpoints for ssm, ssmmessages, and ec2messages; refusing to launch an unreachable private SSM box"
      fi
    fi
  fi
  SSMPARAM=/aws/service/canonical/ubuntu/server/24.04/stable/current/$CANON_ARCH/hvm/ebs-gp3/ami-id
  rd ssm get-parameter --name "$SSMPARAM" --output json
  AMI=$(pick .Parameter.Value)
  [[ -n $AMI ]] || { if ((OFFLINE)); then AMI=ami-from-ssm-parameter; else die "ssm parameter $SSMPARAM returned no AMI"; fi; }
  parse_vol "$ROOT_SPEC"
  USER_DATA="#cloud-config
hostname: $BOX
preserve_hostname: false
manage_etc_hosts: true
"
  change "instance $BOX ($INSTANCE_TYPE, $AMI)"
  run_args=(ec2 run-instances --image-id "$AMI" --instance-type "$INSTANCE_TYPE" --count 1)
  if [[ -n $KEY ]]; then run_args+=(--key-name "$KEY"); fi
  run_args+=(--security-group-ids "$SG")
  if [[ -n $SUBNET_ID ]]; then run_args+=(--subnet-id "$SUBNET_ID"); fi
  if [[ $PUBLIC_IP == false ]]; then run_args+=(--no-associate-public-ip-address); fi
  run_args+=(
    --user-data "$USER_DATA"
    --block-device-mappings "$(root_mapping)"
    --metadata-options "HttpTokens=required,HttpEndpoint=enabled,HttpPutResponseHopLimit=1"
    --disable-api-termination
    --tag-specifications "ResourceType=instance,Tags=[{Key=Name,Value=$BOX}]" "ResourceType=volume,Tags=[{Key=Name,Value=$BOX-root}]"
    --output json
  )
  mut "${run_args[@]}"
  IID=$(pick '.Instances[0].InstanceId')
  if ((DRY)); then IID=new-instance-id; AZ=new-instance-az; fi
  mut ec2 wait instance-running --instance-ids "$IID"
  if ((!DRY)); then
    rd ec2 describe-instances --instance-ids "$IID" --output json
    AZ=$(pick '.Reservations[0].Instances[0].Placement.AvailabilityZone')
    PRIV_IP=$(pick '.Reservations[0].Instances[0].PrivateIpAddress')
  fi
else
  if [[ $PUBLIC_IP == false && -n $PUB_IP ]]; then
    warn "instance $BOX has public IP $PUB_IP, but PUBLIC_IP=false"
  fi
  have_type=$(pick '.Reservations[0].Instances[0].InstanceType')
  if [[ $have_type != "$INSTANCE_TYPE" ]]; then
    if [[ ${BOX_RESIZE:-} == 1 ]]; then
      have_state=$(pick '.Reservations[0].Instances[0].State.Name')
      change "instance $BOX $have_type -> $INSTANCE_TYPE (stop, modify, start; address and termination protection stay)"
      if [[ $have_state != stopped ]]; then
        mut ec2 stop-instances --instance-ids "$IID" --output json
        mut ec2 wait instance-stopped --instance-ids "$IID"
      fi
      mut ec2 modify-instance-attribute --instance-id "$IID" --instance-type "{\"Value\":\"$INSTANCE_TYPE\"}"
      if [[ $have_state != stopped ]]; then
        mut ec2 start-instances --instance-ids "$IID" --output json
        mut ec2 wait instance-running --instance-ids "$IID"
      fi
      rd ec2 describe-instances --instance-ids "$IID" --output json
    else
      warn "instance $BOX is $have_type, conf says $INSTANCE_TYPE; set BOX_RESIZE=1 to stop, modify and start it"
    fi
  fi
  tokens=$(pick '.Reservations[0].Instances[0].MetadataOptions.HttpTokens')
  if [[ $tokens != required ]]; then
    change "instance $BOX requires IMDSv2"
    mut ec2 modify-instance-metadata-options --instance-id "$IID" --http-tokens required --http-endpoint enabled --output json
  fi
  rd ec2 describe-instance-attribute --instance-id "$IID" --attribute disableApiTermination --output json
  if [[ $(pick '.DisableApiTermination.Value') != true ]]; then
    change "instance $BOX termination protection on"
    mut ec2 modify-instance-attribute --instance-id "$IID" --disable-api-termination
  fi
fi

# SSM IAM role and instance profile (shares <box>-pgbackrest when BACKUP_BUCKET is set, else <box>-ssm)
if [[ $SSM_ENABLED == true ]]; then
  SSM_POLICY_ARN=arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore
  if [[ -n $BACKUP_BUCKET ]]; then
    SSM_ROLE=$BOX-pgbackrest
  else
    SSM_ROLE=$BOX-ssm
  fi
  SSM_IPROFILE=$SSM_ROLE
  SSM_TRUST=$(jq -n -c '{Version:"2012-10-17",Statement:[{Effect:"Allow",Principal:{Service:"ec2.amazonaws.com"},Action:"sts:AssumeRole"}]}')

  rd_or 'NoSuchEntity' iam get-role --role-name "$SSM_ROLE" --output json
  if [[ -z $OUT ]]; then
    change "role $SSM_ROLE created (trusted by ec2.amazonaws.com)"
    mut iam create-role --role-name "$SSM_ROLE" --assume-role-policy-document "$SSM_TRUST" \
      --description "$BOX SSM management role" --output json
    SSM_ROLE_FRESH=1
  else
    SSM_ROLE_FRESH=0
  fi

  if ((SSM_ROLE_FRESH)); then
    OUT=''
  else
    rd_or 'NoSuchEntity' iam list-attached-role-policies --role-name "$SSM_ROLE" --output json
  fi
  have_ssm=$(jq --arg arn "$SSM_POLICY_ARN" '[.AttachedPolicies[]? | select(.PolicyArn == $arn)] | length' <<<"${OUT:-null}")
  if ((have_ssm == 0)); then
    change "role $SSM_ROLE attaches managed policy AmazonSSMManagedInstanceCore"
    mut iam attach-role-policy --role-name "$SSM_ROLE" --policy-arn "$SSM_POLICY_ARN"
  fi

  rd_or 'NoSuchEntity' iam get-instance-profile --instance-profile-name "$SSM_IPROFILE" --output json
  if [[ -z $OUT ]]; then
    change "instance profile $SSM_IPROFILE created"
    mut iam create-instance-profile --instance-profile-name "$SSM_IPROFILE" --output json
    SSM_PROFILE_ROLES=''
  else
    SSM_PROFILE_ROLES=$(pick '.InstanceProfile.Roles[].RoleName')
  fi
  if [[ -z $SSM_PROFILE_ROLES ]]; then
    change "instance profile $SSM_IPROFILE holds role $SSM_ROLE"
    mut iam add-role-to-instance-profile --instance-profile-name "$SSM_IPROFILE" --role-name "$SSM_ROLE"
  elif [[ $SSM_PROFILE_ROLES != "$SSM_ROLE" ]]; then
    warn "instance profile $SSM_IPROFILE holds $SSM_PROFILE_ROLES, not $SSM_ROLE; left as is"
  fi

  rd_or '^$' ec2 describe-iam-instance-profile-associations --filters "Name=instance-id,Values=$IID" Name=state,Values=associated,associating --output json
  have_arn=$(pick '.IamInstanceProfileAssociations[0].IamInstanceProfile.Arn')
  if [[ -z $have_arn ]]; then
    change "instance profile $SSM_IPROFILE associated with $IID"
    if ((DRY)); then
      mut ec2 associate-iam-instance-profile --instance-id "$IID" --iam-instance-profile "Name=$SSM_IPROFILE" --output json
    else
      try=1
      while ! OUT=$(A ec2 associate-iam-instance-profile --instance-id "$IID" --iam-instance-profile "Name=$SSM_IPROFILE" --output json 2>&1); do
        if ((try < 10)) && grep -q 'Invalid IAM Instance Profile' <<<"$OUT"; then
          try=$((try + 1))
          sleep 6
        else
          die "associate-iam-instance-profile failed: $(grep -m1 . <<<"$OUT")"
        fi
      done
    fi
  elif [[ $have_arn != */"$SSM_IPROFILE" ]]; then
    warn "instance $IID has profile $have_arn, not $SSM_IPROFILE; left as is, replace by hand"
  fi
fi

# root volume: converge size, IOPS and throughput
fix_volume() {
  local vol=$1 have_size have_iops have_tp
  have_size=$(pick '.Volumes[0].Size')
  have_iops=$(pick '.Volumes[0].Iops')
  have_tp=$(pick '.Volumes[0].Throughput')
  [[ -z $have_size ]] && return 0
  if ((have_size > V_SIZE)); then warn "volume $V_NAME is $have_size GB, conf says $V_SIZE; gp3 cannot shrink"; fi
  local args=()
  if ((have_size < V_SIZE)); then args+=(--size "$V_SIZE"); fi
  if [[ -n ${V_IOPS:-} && $have_iops != "$V_IOPS" ]]; then args+=(--iops "$V_IOPS"); fi
  if [[ -n ${V_TP:-} && $have_tp != "$V_TP" ]]; then args+=(--throughput "$V_TP"); fi
  if ((${#args[@]} > 0)); then
    change "volume $BOX-$V_NAME $vol: ${args[*]}"
    mut ec2 modify-volume --volume-id "$vol" "${args[@]}" --output json
  fi
}
if ((!OFFLINE)); then
  parse_vol "$ROOT_SPEC"
  rd ec2 describe-volumes --filters "Name=attachment.instance-id,Values=$IID" Name=attachment.device,Values=/dev/sda1 --output json
  rvol=$(pick '.Volumes[0].VolumeId')
  if [[ -n $rvol ]]; then fix_volume "$rvol"; fi
fi

# data volumes
letters=(f g h i j k l m n o p)
i=0
for spec in ${DATA_SPECS[@]+"${DATA_SPECS[@]}"}; do
  parse_vol "$spec"
  dev=/dev/sd${letters[$i]}
  i=$((i + 1))
  rd ec2 describe-volumes --filters "Name=tag:Name,Values=$BOX-$V_NAME" --output json
  VOL=$(pick '.Volumes[0].VolumeId')
  attached=$(pick '.Volumes[0].Attachments[0].InstanceId')
  if [[ -z $VOL ]]; then
    vol_flags
    change "volume $BOX-$V_NAME ($V_SIZE GB gp3${V_IOPS:+, $V_IOPS IOPS}${V_TP:+, $V_TP MB/s})"
    mut ec2 create-volume --availability-zone "$AZ" --volume-type gp3 "${VF[@]}" \
      --tag-specifications "ResourceType=volume,Tags=[{Key=Name,Value=$BOX-$V_NAME}]" --output json
    VOL=$(pick .VolumeId)
    if ((DRY)); then VOL=new-volume-id-$V_NAME; fi
    mut ec2 wait volume-available --volume-ids "$VOL"
    attached=''
  else
    fix_volume "$VOL"
  fi
  if [[ -z $attached ]]; then
    change "volume $BOX-$V_NAME attached to $BOX as $dev"
    mut ec2 attach-volume --volume-id "$VOL" --instance-id "$IID" --device "$dev" --output json
  elif [[ $attached != "$IID" ]]; then
    warn "volume $BOX-$V_NAME is attached to $attached, not $IID; left as is"
  fi
done

# Elastic IP
IP=''
if [[ $PUBLIC_IP == true ]]; then
  rd ec2 describe-addresses --filters "Name=tag:Name,Values=$BOX" --output json
  ALLOC=$(pick '.Addresses[0].AllocationId')
  IP=$(pick '.Addresses[0].PublicIp')
  assoc=$(pick '.Addresses[0].InstanceId')
  if [[ -z $ALLOC ]]; then
    change "elastic ip $BOX allocated"
    mut ec2 allocate-address --domain vpc --tag-specifications "ResourceType=elastic-ip,Tags=[{Key=Name,Value=$BOX}]" --output json
    ALLOC=$(pick .AllocationId)
    IP=$(pick .PublicIp)
    if ((DRY)); then ALLOC=new-allocation-id; IP=new-address; fi
    assoc=''
  fi
  if [[ -z $assoc ]]; then
    change "elastic ip $BOX ($IP) associated with $IID"
    mut ec2 associate-address --allocation-id "$ALLOC" --instance-id "$IID" --no-allow-reassociation --output json
  elif [[ $assoc != "$IID" ]]; then
    warn "elastic ip $BOX is associated with $assoc, not $IID; left as is"
  fi
fi

if ((DRY)); then echo "dry run: nothing ran"; fi
if [[ $PUBLIC_IP == true ]]; then
  echo "address: ${IP:-unknown}"
else
  echo "address: ${PRIV_IP:-private-only} (no public IP)"
fi
echo "$BOX: $changes change(s)"
