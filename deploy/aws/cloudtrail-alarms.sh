#!/usr/bin/env bash
# Idempotently ensures CloudWatch Logs metric filters and CloudWatch alarms on the `loyal-audit` CloudTrail log group
# in account 026852303320 (us-east-1) for unauthorized kms:Sign, backup S3 deletes, IAM mutations, and public tcp/22 ingress.
set -euo pipefail

export AWS_PAGER='' AWS_EC2_METADATA_DISABLED=true

ACCOUNT=026852303320
REGION=${AWS_REGION:-us-east-1}
PROFILE=${LOYAL_AWS_PROFILE:-${AWS_PROFILE:-loyal-team}}
LOG_GROUP=loyal-audit
NAMESPACE=Loyal/Security/CloudTrail
SNS_TOPIC_ARN=${LOYAL_ALARM_SNS_ARN:-}
KMS_VPCE_ID=${LOYAL_KMS_VPCE_ID:-}
DRY=0
OFFLINE=0

usage() {
  cat >&2 <<EOF
usage: $0 [--dry-run] [--profile <aws-profile>] [--region <aws-region>] [--log-group <name>] [--sns-topic-arn <arn>] [--kms-vpce-id <vpce-id>]
Defaults: profile=$PROFILE, region=$REGION, log-group=$LOG_GROUP, account=$ACCOUNT.
Ensures CloudWatch Logs metric filters and CloudWatch alarms for:
  (a) kms:Sign outside the loyal-agent-mcp-ssm IAM role or outside a KMS VPCE
  (b) s3:DeleteObject / s3:DeleteObjectVersion / s3:DeleteObjects on loyal-pgbackrest-v2-026852303320
  (c) iam.amazonaws.com privilege changes and ec2:AuthorizeSecurityGroupIngress / ModifySecurityGroupRules exposing tcp/22 to 0.0.0.0/0 or ::/0
With --dry-run, prints planned AWS commands without mutating anything.
EOF
  exit 2
}

die() { echo "cloudtrail-alarms.sh: $*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case $1 in
    --dry-run) DRY=1; shift ;;
    --profile) [[ $# -ge 2 ]] || usage; PROFILE=$2; shift 2 ;;
    --profile=*) PROFILE=${1#--profile=}; shift ;;
    --region) [[ $# -ge 2 ]] || usage; REGION=$2; shift 2 ;;
    --region=*) REGION=${1#--region=}; shift ;;
    --log-group) [[ $# -ge 2 ]] || usage; LOG_GROUP=$2; shift 2 ;;
    --log-group=*) LOG_GROUP=${1#--log-group=}; shift ;;
    --sns-topic-arn) [[ $# -ge 2 ]] || usage; SNS_TOPIC_ARN=$2; shift 2 ;;
    --sns-topic-arn=*) SNS_TOPIC_ARN=${1#--sns-topic-arn=}; shift ;;
    --kms-vpce-id) [[ $# -ge 2 ]] || usage; KMS_VPCE_ID=$2; shift 2 ;;
    --kms-vpce-id=*) KMS_VPCE_ID=${1#--kms-vpce-id=}; shift ;;
    -h | --help) usage ;;
    *) usage ;;
  esac
done

command -v aws >/dev/null || die "aws CLI not found"
command -v jq >/dev/null || die "jq not found"

[[ $PROFILE =~ ^[A-Za-z0-9._-]+$ ]] || die "invalid profile '$PROFILE'"
[[ $REGION =~ ^[a-z0-9-]+$ ]] || die "invalid region '$REGION'"
[[ $LOG_GROUP =~ ^[A-Za-z0-9._/-]+$ ]] || die "invalid log group '$LOG_GROUP'"
if [[ -n $SNS_TOPIC_ARN && ! $SNS_TOPIC_ARN =~ ^arn:aws:sns:[a-z0-9-]+:[0-9]{12}:[A-Za-z0-9_-]+$ ]]; then
  die "invalid SNS topic ARN '$SNS_TOPIC_ARN'"
fi
if [[ -n $KMS_VPCE_ID && ! $KMS_VPCE_ID =~ ^vpce-[a-z0-9]+$ ]]; then
  die "invalid KMS VPC endpoint id '$KMS_VPCE_ID'"
fi

A() { aws --profile "$PROFILE" --region "$REGION" "$@"; }

changes=0

change() {
  changes=$((changes + 1))
  if ((DRY)); then
    echo "would change: $*"
  else
    echo "changed: $*"
  fi
}

mut() {
  if ((DRY)); then
    printf '  aws --profile %q --region %q' "$PROFILE" "$REGION"
    printf ' %q' "$@"
    echo
    return 0
  fi
  A "$@" >/dev/null
}

if ! ident=$(A sts get-caller-identity --output json 2>&1); then
  if ((DRY)); then
    OFFLINE=1
    first_err=$(grep -m1 . <<<"$ident" || true)
    echo "dry run offline: sts get-caller-identity failed for profile $PROFILE (${first_err:-no credentials}); printing planned commands"
  else
    first_err=$(grep -m1 . <<<"$ident" || true)
    die "no live session for profile $PROFILE (${first_err:-sts failed})"
  fi
else
  got_account=$(jq -r '.Account // empty' <<<"$ident")
  [[ $got_account == "$ACCOUNT" ]] || die "profile $PROFILE is account ${got_account:-unknown}, expected $ACCOUNT"
  echo "cloudtrail-alarms: account $got_account, region $REGION, log-group $LOG_GROUP"
fi

if ((!OFFLINE)); then
  lg_json=$(A logs describe-log-groups --log-group-name-prefix "$LOG_GROUP" --output json)
  lg_match=$(jq -r --arg name "$LOG_GROUP" '[.logGroups[]? | select(.logGroupName == $name)] | length' <<<"$lg_json")
  if [[ $lg_match == 0 ]]; then
    if ((DRY)); then
      echo "warning: CloudWatch log group '$LOG_GROUP' does not exist yet in $REGION"
    else
      die "CloudWatch log group '$LOG_GROUP' not found in account $ACCOUNT ($REGION)"
    fi
  fi
fi

ensure_filter() {
  local filter_name=$1
  local metric_name=$2
  local filter_pattern=$3

  local need_filter=1
  if ((!OFFLINE)); then
    local existing_filters existing_canon desired_canon
    existing_filters=$(A logs describe-metric-filters --log-group-name "$LOG_GROUP" --filter-name-prefix "$filter_name" --output json)
    existing_canon=$(jq -c --arg fn "$filter_name" '
      [.metricFilters[]? | select(.filterName == $fn) | {
        filterPattern: .filterPattern,
        metricName: .metricTransformations[0].metricName,
        metricNamespace: .metricTransformations[0].metricNamespace,
        metricValue: .metricTransformations[0].metricValue,
        defaultValue: (.metricTransformations[0].defaultValue // 0)
      }] | .[0] // null
    ' <<<"$existing_filters")
    desired_canon=$(jq -nc --arg fp "$filter_pattern" --arg mn "$metric_name" --arg ns "$NAMESPACE" \
      '{filterPattern: $fp, metricName: $mn, metricNamespace: $ns, metricValue: "1", defaultValue: 0}')
    if [[ $existing_canon != null ]] && jq -en --argjson a "$existing_canon" --argjson b "$desired_canon" '$a == $b' >/dev/null; then
      need_filter=0
    fi
  fi

  if ((need_filter)); then
    change "metric filter $filter_name -> $NAMESPACE/$metric_name on $LOG_GROUP"
    local tx
    tx="metricName=$metric_name,metricNamespace=$NAMESPACE,metricValue=1,defaultValue=0"
    mut logs put-metric-filter \
      --log-group-name "$LOG_GROUP" \
      --filter-name "$filter_name" \
      --filter-pattern "$filter_pattern" \
      --metric-transformations "$tx"
  fi
}

ensure_alarm() {
  local metric_name=$1
  local alarm_name=$2
  local alarm_desc=$3

  local need_alarm=1
  if ((!OFFLINE)); then
    local existing_alarms existing_alarm_canon desired_alarm_canon actions_json
    existing_alarms=$(A cloudwatch describe-alarms --alarm-names "$alarm_name" --output json)
    if [[ -n $SNS_TOPIC_ARN ]]; then
      actions_json=$(jq -nc --arg arn "$SNS_TOPIC_ARN" '[$arn]')
    else
      actions_json='[]'
    fi
    existing_alarm_canon=$(jq -c --arg an "$alarm_name" '
      [.MetricAlarms[]? | select(.AlarmName == $an) | {
        MetricName: .MetricName,
        Namespace: .Namespace,
        Statistic: .Statistic,
        Period: .Period,
        EvaluationPeriods: .EvaluationPeriods,
        DatapointsToAlarm: (.DatapointsToAlarm // .EvaluationPeriods),
        Threshold: (.Threshold | tonumber),
        ComparisonOperator: .ComparisonOperator,
        TreatMissingData: (.TreatMissingData // ""),
        AlarmActions: ((.AlarmActions // []) | sort)
      }] | .[0] // null
    ' <<<"$existing_alarms")
    desired_alarm_canon=$(jq -nc --arg mn "$metric_name" --arg ns "$NAMESPACE" --argjson act "$actions_json" '{
      MetricName: $mn,
      Namespace: $ns,
      Statistic: "Sum",
      Period: 300,
      EvaluationPeriods: 1,
      DatapointsToAlarm: 1,
      Threshold: 1,
      ComparisonOperator: "GreaterThanOrEqualToThreshold",
      TreatMissingData: "notBreaching",
      AlarmActions: ($act | sort)
    }')
    if [[ $existing_alarm_canon != null ]] && jq -en --argjson a "$existing_alarm_canon" --argjson b "$desired_alarm_canon" '$a == $b' >/dev/null; then
      need_alarm=0
    fi
  fi

  if ((need_alarm)); then
    change "CloudWatch alarm $alarm_name ($NAMESPACE/$metric_name >= 1)"
    local alarm_args=(
      cloudwatch put-metric-alarm
      --alarm-name "$alarm_name"
      --alarm-description "$alarm_desc"
      --metric-name "$metric_name"
      --namespace "$NAMESPACE"
      --statistic Sum
      --period 300
      --evaluation-periods 1
      --datapoints-to-alarm 1
      --threshold 1
      --comparison-operator GreaterThanOrEqualToThreshold
      --treat-missing-data notBreaching
    )
    if [[ -n $SNS_TOPIC_ARN ]]; then
      alarm_args+=(--alarm-actions "$SNS_TOPIC_ARN")
    fi
    mut "${alarm_args[@]}"
  fi
}

ensure_filter_and_alarm() {
  local filter_name=$1
  local metric_name=$2
  local alarm_name=$3
  local alarm_desc=$4
  local filter_pattern=$5
  ensure_filter "$filter_name" "$metric_name" "$filter_pattern"
  ensure_alarm "$metric_name" "$alarm_name" "$alarm_desc"
}

# (a) kms:Sign outside the loyal-agent-mcp-ssm IAM role or outside a KMS VPCE
if [[ -n $KMS_VPCE_ID ]]; then
  FILTER_KMS_SIGN="{ (\$.eventSource = \"kms.amazonaws.com\") && (\$.eventName = \"Sign\") && ((\$.userIdentity.sessionContext.sessionIssuer.userName NOT EXISTS) || (\$.userIdentity.sessionContext.sessionIssuer.userName != \"loyal-agent-mcp-ssm\") || (\$.vpcEndpointId NOT EXISTS) || (\$.vpcEndpointId != \"$KMS_VPCE_ID\")) }"
else
  FILTER_KMS_SIGN='{ ($.eventSource = "kms.amazonaws.com") && ($.eventName = "Sign") && (($.userIdentity.sessionContext.sessionIssuer.userName NOT EXISTS) || ($.userIdentity.sessionContext.sessionIssuer.userName != "loyal-agent-mcp-ssm") || ($.vpcEndpointId NOT EXISTS)) }'
fi
ensure_filter_and_alarm \
  "loyal-audit-unauthorized-kms-sign" \
  "UnauthorizedKmsSignCount" \
  "loyal-audit-unauthorized-kms-sign" \
  "Triggers on kms:Sign calls outside the loyal-agent-mcp-ssm IAM role or outside a KMS VPC endpoint." \
  "$FILTER_KMS_SIGN"

# (b) s3:DeleteObject / s3:DeleteObjectVersion / s3:DeleteObjects on the Object-Lock pgBackRest bucket (excluding non-versioned DeleteObject on loyal/backup/loyal/latest)
FILTER_S3_DELETE='{ ($.eventSource = "s3.amazonaws.com") && ($.requestParameters.bucketName = "loyal-pgbackrest-v2-026852303320") && (($.eventName = "DeleteObjectVersion") || ($.eventName = "DeleteObjects") || (($.eventName = "DeleteObject") && (($.requestParameters.key NOT EXISTS) || ($.requestParameters.key != "loyal/backup/loyal/latest") || ($.requestParameters.versionId = "*")))) }'
ensure_filter_and_alarm \
  "loyal-audit-backup-s3-delete" \
  "BackupBucketDeleteObjectCount" \
  "loyal-audit-backup-s3-delete" \
  "Triggers on S3 DeleteObjectVersion, DeleteObjects, or DeleteObject outside non-versioned loyal/backup/loyal/latest on loyal-pgbackrest-v2-026852303320." \
  "$FILTER_S3_DELETE"

# (c1) ec2:AuthorizeSecurityGroupIngress / ModifySecurityGroupRules exposing tcp/22 to 0.0.0.0/0 or ::/0
# Split into two metric filters feeding PublicSshIngressCount so each pattern stays under CloudWatch's 1024-byte limit.
FILTER_SG_SSH='{ ($.eventSource = "ec2.amazonaws.com") && ($.eventName = "AuthorizeSecurityGroupIngress") && (($.requestParameters.cidrIp = "0.0.0.0/0") || ($.requestParameters.ipPermissions.items[0].ipRanges.items[0].cidrIp = "0.0.0.0/0") || ($.requestParameters.ipPermissions.items[0].ipv6Ranges.items[0].cidrIpv6 = "::/0")) && (($.requestParameters.fromPort <= 22 && $.requestParameters.toPort >= 22) || ($.requestParameters.ipPermissions.items[0].fromPort <= 22 && $.requestParameters.ipPermissions.items[0].toPort >= 22) || ($.requestParameters.ipPermissions.items[0].ipProtocol = "-1") || ($.requestParameters.ipProtocol = "-1")) }'
FILTER_SG_MODIFY_SSH='{ ($.eventSource = "ec2.amazonaws.com") && ($.eventName = "ModifySecurityGroupRules") && (($.requestParameters.ModifySecurityGroupRulesRequest.SecurityGroupRule.SecurityGroupRule.CidrIpv4 = "0.0.0.0/0") || ($.requestParameters.ModifySecurityGroupRulesRequest.SecurityGroupRule.SecurityGroupRule.CidrIpv6 = "::/0")) && (($.requestParameters.ModifySecurityGroupRulesRequest.SecurityGroupRule.SecurityGroupRule.FromPort <= 22 && $.requestParameters.ModifySecurityGroupRulesRequest.SecurityGroupRule.SecurityGroupRule.ToPort >= 22) || ($.requestParameters.ModifySecurityGroupRulesRequest.SecurityGroupRule.SecurityGroupRule.IpProtocol = "-1")) }'
ensure_filter "loyal-audit-sg-public-ssh" "PublicSshIngressCount" "$FILTER_SG_SSH"
ensure_filter "loyal-audit-sg-modify-public-ssh" "PublicSshIngressCount" "$FILTER_SG_MODIFY_SSH"
ensure_alarm \
  "PublicSshIngressCount" \
  "loyal-audit-sg-public-ssh" \
  "Triggers on EC2 security group ingress changes exposing tcp/22 to 0.0.0.0/0 or ::/0."

# (c2) IAM privilege / key mutations on the Loyal account
FILTER_IAM_CHANGE='{ ($.eventSource = "iam.amazonaws.com") && (($.eventName = "PutRolePolicy") || ($.eventName = "AttachRolePolicy") || ($.eventName = "PutUserPolicy") || ($.eventName = "AttachUserPolicy") || ($.eventName = "CreateAccessKey") || ($.eventName = "CreateUser") || ($.eventName = "UpdateAssumeRolePolicy") || ($.eventName = "DeleteRolePolicy") || ($.eventName = "DetachRolePolicy")) }'
ensure_filter_and_alarm \
  "loyal-audit-iam-privilege-change" \
  "IamPrivilegeChangeCount" \
  "loyal-audit-iam-privilege-change" \
  "Triggers on IAM role/user policy, trust policy, user, or access-key mutations in account 026852303320." \
  "$FILTER_IAM_CHANGE"

echo "$LOG_GROUP: $changes change(s)"
