#!/usr/bin/env bash
# Generic AWS Spot worker harness for ephemeral Sim v2 compute bursts.
# Public harness: contains zero strategy logic, zero secrets, and zero internal pool addresses.
#
# Environment / S3 receipt contract (matching xstock/scripts/sim2-burst.sh):
#   SIM2_RUN_ID       Run identifier (default: generated UTC timestamp + PID)
#   SIM2_ATTEMPT_ID   Attempt identifier (default: generated UTC timestamp + PID + random hex)
#   SIM2_S3_PREFIX    S3 destination prefix (uploads to <prefix>/<run_id>/{receipt.json,burst.log})
#   SIM2_TTL_MINUTES  Hard shutdown TTL watchdog in minutes (default: 60)
#   SIM2_JOB_CMD      Command executed in worker subshell
#   SIM2_AWS_REGION   AWS region for S3 receipt/log upload (default: us-east-1)
#   SIM2_INSTANCE_ID  Optional EC2 instance ID override (otherwise read via IMDSv2)
#
# Usage:
#   sim2-spot-worker.sh [--dry-run] [--run-id ID] [--attempt-id ID] [--s3-prefix URI]
#                       [--ttl-minutes N] [--region REGION] [--job-cmd CMD]
set -euo pipefail

export PATH="$PATH:/snap/bin:/usr/local/bin"

RUN_ID="${SIM2_RUN_ID:-}"
ATTEMPT_ID="${SIM2_ATTEMPT_ID:-}"
S3_PREFIX="${SIM2_S3_PREFIX:-}"
TTL_MINUTES="${SIM2_TTL_MINUTES:-60}"
AWS_REGION="${SIM2_AWS_REGION:-${AWS_REGION:-us-east-1}}"
JOB_CMD="${SIM2_JOB_CMD:-}"
DRY_RUN="false"

usage() {
	cat <<'EOF'
Usage: sim2-spot-worker.sh [OPTIONS]

Generic AWS Spot worker harness with TTL watchdog, S3 receipt/log upload,
and self-termination trap on exit, failure, or Spot interruption signals.

Options:
  --dry-run            Validate inputs, preview receipt/uploads, and exit 0 (no shutdown/AWS calls)
  --run-id ID          Override SIM2_RUN_ID
  --attempt-id ID      Override SIM2_ATTEMPT_ID
  --s3-prefix URI      Override SIM2_S3_PREFIX (e.g. s3://bucket/prefix)
  --ttl-minutes N      Override SIM2_TTL_MINUTES (default: 60)
  --region REGION      Override AWS region (default: us-east-1)
  --job-cmd CMD        Override SIM2_JOB_CMD
  -h, --help           Show this help
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run)
		DRY_RUN="true"
		shift
		;;
	--run-id)
		[ $# -ge 2 ] || { echo "sim2-spot-worker: --run-id requires a value" >&2; exit 2; }
		RUN_ID="$2"
		shift 2
		;;
	--attempt-id)
		[ $# -ge 2 ] || { echo "sim2-spot-worker: --attempt-id requires a value" >&2; exit 2; }
		ATTEMPT_ID="$2"
		shift 2
		;;
	--s3-prefix)
		[ $# -ge 2 ] || { echo "sim2-spot-worker: --s3-prefix requires a value" >&2; exit 2; }
		S3_PREFIX="$2"
		shift 2
		;;
	--ttl-minutes)
		[ $# -ge 2 ] || { echo "sim2-spot-worker: --ttl-minutes requires a value" >&2; exit 2; }
		TTL_MINUTES="$2"
		shift 2
		;;
	--region)
		[ $# -ge 2 ] || { echo "sim2-spot-worker: --region requires a value" >&2; exit 2; }
		AWS_REGION="$2"
		shift 2
		;;
	--job-cmd)
		[ $# -ge 2 ] || { echo "sim2-spot-worker: --job-cmd requires a value" >&2; exit 2; }
		JOB_CMD="$2"
		shift 2
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "sim2-spot-worker: unknown argument: $1" >&2
		usage >&2
		exit 2
		;;
	esac
done

if ! printf '%s' "$TTL_MINUTES" | grep -Eq '^[0-9]+$' || [ "$TTL_MINUTES" -lt 1 ]; then
	echo "sim2-spot-worker: invalid TTL_MINUTES '$TTL_MINUTES': want positive integer" >&2
	exit 2
fi

if [ -z "$RUN_ID" ]; then
	RUN_ID="sim2-$(date -u +%Y%m%dT%H%M%SZ)-$$"
fi
if [ -z "$ATTEMPT_ID" ]; then
	ATTEMPT_RAND=$(od -An -tx1 -N6 /dev/urandom 2>/dev/null | tr -d ' \n' || true)
	if [ -z "$ATTEMPT_RAND" ]; then
		ATTEMPT_RAND=$(awk 'BEGIN{srand(); printf "%08x", int(rand()*4294967296)}' 2>/dev/null || echo "0")
	fi
	ATTEMPT_ID="$(date -u +%Y%m%dT%H%M%SZ)-$$-$ATTEMPT_RAND"
fi

if [ -z "$S3_PREFIX" ]; then
	if [ "$DRY_RUN" = "true" ]; then
		S3_PREFIX="s3://example-sim2-receipts/bursts"
	else
		echo "sim2-spot-worker: SIM2_S3_PREFIX (or --s3-prefix) is required" >&2
		exit 2
	fi
fi

if [ -z "$JOB_CMD" ]; then
	if [ "$DRY_RUN" = "true" ]; then
		JOB_CMD="true"
	else
		echo "sim2-spot-worker: SIM2_JOB_CMD (or --job-cmd) is required" >&2
		exit 2
	fi
fi

S3_DEST="${S3_PREFIX%/}/$RUN_ID"
if [ -w /var/log ]; then
	LOG_FILE="/var/log/sim2-burst-$RUN_ID.log"
else
	LOG_FILE="${TMPDIR:-/tmp}/sim2-burst-$RUN_ID.log"
fi

write_receipt_json() {
	local out_path="$1"
	local exit_code="$2"
	local instance_id="$3"
	local finished_at_utc="$4"
	if command -v python3 >/dev/null 2>&1; then
		python3 -I - "$out_path" "$RUN_ID" "$ATTEMPT_ID" "$exit_code" "$instance_id" "$TTL_MINUTES" "$finished_at_utc" <<'PY'
import json, sys
out_path, run_id, attempt_id, ec, inst_id, ttl, finished = sys.argv[1:]
payload = {
    "run_id": run_id,
    "attempt_id": attempt_id,
    "exit_code": int(ec),
    "instance_id": inst_id,
    "ttl_minutes": int(ttl),
    "finished_at_utc": finished,
}
with open(out_path, "w", encoding="utf-8") as fh:
    json.dump(payload, fh, separators=(",", ":"))
    fh.write("\n")
PY
	else
		printf '{"run_id":"%s","attempt_id":"%s","exit_code":%d,"instance_id":"%s","ttl_minutes":%d,"finished_at_utc":"%s"}\n' \
			"$RUN_ID" "$ATTEMPT_ID" "$exit_code" "$instance_id" "$TTL_MINUTES" "$finished_at_utc" >"$out_path"
	fi
}

resolve_instance_id() {
	if [ -n "${SIM2_INSTANCE_ID:-}" ]; then
		printf '%s\n' "$SIM2_INSTANCE_ID"
		return 0
	fi
	if [ "$DRY_RUN" = "true" ]; then
		printf 'i-dryrun\n'
		return 0
	fi
	if command -v curl >/dev/null 2>&1; then
		local token inst
		token=$(curl -fsS --connect-timeout 1 --max-time 2 -X PUT \
			"http://169.254.169.254/latest/api/token" \
			-H "X-aws-ec2-metadata-token-ttl-seconds: 60" 2>/dev/null || true)
		if [ -n "$token" ]; then
			inst=$(curl -fsS --connect-timeout 1 --max-time 2 \
				-H "X-aws-ec2-metadata-token: $token" \
				"http://169.254.169.254/latest/meta-data/instance-id" 2>/dev/null || true)
			if [ -n "$inst" ]; then
				printf '%s\n' "$inst"
				return 0
			fi
		fi
	fi
	printf 'unknown\n'
}

INSTANCE_ID=$(resolve_instance_id)

if [ "$DRY_RUN" = "true" ]; then
	DRY_TMP=$(mktemp -d "${TMPDIR:-/tmp}/sim2-worker-dryrun.XXXXXX")
	trap 'rm -rf "$DRY_TMP"' EXIT INT TERM
	DRY_RECEIPT="$DRY_TMP/receipt.json"
	write_receipt_json "$DRY_RECEIPT" 0 "$INSTANCE_ID" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo "DRY_RUN=true"
	echo "RUN_ID=$RUN_ID"
	echo "ATTEMPT_ID=$ATTEMPT_ID"
	echo "INSTANCE_ID=$INSTANCE_ID"
	echo "TTL_MINUTES=$TTL_MINUTES"
	echo "AWS_REGION=$AWS_REGION"
	echo "S3_DEST=$S3_DEST"
	echo "LOG_FILE=$LOG_FILE"
	echo "PLANNED_RECEIPT=$(cat "$DRY_RECEIPT")"
	echo "PLANNED_UPLOAD_RECEIPT=aws s3 cp $DRY_RECEIPT $S3_DEST/receipt.json --region $AWS_REGION"
	echo "PLANNED_UPLOAD_LOG=aws s3 cp $LOG_FILE $S3_DEST/burst.log --region $AWS_REGION"
	echo "PLANNED_SHUTDOWN=shutdown -h now"
	exit 0
fi

WORK_TMP=$(mktemp -d "${TMPDIR:-/tmp}/sim2-worker.XXXXXX")
RECEIPT_FILE="$WORK_TMP/receipt.json"
JOB_DONE=0
EXIT_CODE=1
JOB_PID=""

# Hard TTL watchdog: ensures Spot self-termination via InstanceInitiatedShutdownBehavior=terminate.
shutdown -h +"$TTL_MINUTES" "sim2-spot-worker TTL ($TTL_MINUTES min) expired for $RUN_ID" >/dev/null 2>&1 || true

upload_and_shutdown() {
	trap - EXIT INT TERM
	set +e
	if [ "$JOB_DONE" -ne 1 ] && [ "$EXIT_CODE" -eq 0 ]; then
		EXIT_CODE=1
	fi
	write_receipt_json "$RECEIPT_FILE" "$EXIT_CODE" "$INSTANCE_ID" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	if command -v aws >/dev/null 2>&1; then
		aws s3 cp "$RECEIPT_FILE" "$S3_DEST/receipt.json" --region "$AWS_REGION" || true
		[ -f "$LOG_FILE" ] && aws s3 cp "$LOG_FILE" "$S3_DEST/burst.log" --region "$AWS_REGION" || true
	fi
	rm -rf "$WORK_TMP"
	shutdown -h now >/dev/null 2>&1 || poweroff -f >/dev/null 2>&1 || true
	exit "$EXIT_CODE"
}

on_int() {
	JOB_DONE=0
	EXIT_CODE=130
	[ -n "$JOB_PID" ] && kill -INT "$JOB_PID" 2>/dev/null || true
	upload_and_shutdown
}

on_term() {
	JOB_DONE=0
	EXIT_CODE=143
	[ -n "$JOB_PID" ] && kill -TERM "$JOB_PID" 2>/dev/null || true
	upload_and_shutdown
}

on_exit() {
	local rc="$?"
	if [ "$JOB_DONE" -eq 1 ]; then
		EXIT_CODE=0
	elif [ "$rc" -ne 0 ]; then
		EXIT_CODE="$rc"
	elif [ "$EXIT_CODE" -eq 0 ]; then
		EXIT_CODE=1
	fi
	upload_and_shutdown
}

trap on_exit EXIT
trap on_int INT
trap on_term TERM

set +e
(
	set -euo pipefail
	echo "START run_id=$RUN_ID attempt_id=$ATTEMPT_ID instance_id=$INSTANCE_ID ttl=$TTL_MINUTES"
	bash -c "$JOB_CMD"
	echo "DONE run_id=$RUN_ID attempt_id=$ATTEMPT_ID"
) >"$LOG_FILE" 2>&1 &
JOB_PID="$!"
wait "$JOB_PID"
job_rc="$?"
set -e

if [ "$job_rc" -eq 0 ]; then
	JOB_DONE=1
	EXIT_CODE=0
else
	JOB_DONE=0
	EXIT_CODE="$job_rc"
	exit "$EXIT_CODE"
fi
