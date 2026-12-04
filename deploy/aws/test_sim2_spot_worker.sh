#!/usr/bin/env bash
# Offline stub test for deploy/aws/sim2-spot-worker.sh (--dry-run, success, failure, and SIGTERM trap).
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
WORKER="$HERE/sim2-spot-worker.sh"

bash -n "$WORKER"

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/test-sim2-spot-worker.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT

STUB_BIN="$TMP_ROOT/bin"
S3_ROOT="$TMP_ROOT/s3"
mkdir -p "$STUB_BIN" "$S3_ROOT"

cat >"$STUB_BIN/aws" <<'EOF'
#!/usr/bin/env python3
import os, shutil, sys
from pathlib import Path

args = sys.argv[1:]
if len(args) >= 4 and args[0] == "s3" and args[1] == "cp":
    src, dst = args[2], args[3]
    if dst.startswith("s3://"):
        if os.environ.get("STUB_FAIL_ARTIFACT_UPLOAD") == "1" and dst.endswith("/winner.json"):
            sys.stderr.write("stubbed artifact upload failure\n")
            sys.exit(1)
        out = Path(os.environ["STUB_S3_ROOT"]) / dst[len("s3://"):]
        out.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(src, out)
        sys.exit(0)
sys.exit(2)
EOF
chmod +x "$STUB_BIN/aws"

cat >"$STUB_BIN/shutdown" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${STUB_SHUTDOWN_LOG}"
exit 0
EOF
chmod +x "$STUB_BIN/shutdown"

cp "$STUB_BIN/shutdown" "$STUB_BIN/poweroff"
chmod +x "$STUB_BIN/poweroff"

# 1. --dry-run test (zero AWS/shutdown calls, prints planned receipt)
DRY_OUT=$(SIM2_RUN_ID="dry-run-1" SIM2_ATTEMPT_ID="att-1" SIM2_S3_PREFIX="s3://test-bucket/bursts" \
	bash "$WORKER" --dry-run)
grep -q "DRY_RUN=true" <<<"$DRY_OUT"
grep -q '"run_id":"dry-run-1"' <<<"$DRY_OUT"
grep -q '"attempt_id":"att-1"' <<<"$DRY_OUT"
grep -q '"instance_id":"i-dryrun"' <<<"$DRY_OUT"
grep -q '"finished_at_utc":' <<<"$DRY_OUT"

# 2. Stubbed success run: uploads receipt.json & burst.log, invokes shutdown -h now, cleans temp dir
SHUTDOWN_LOG="$TMP_ROOT/shutdown.log"
: >"$SHUTDOWN_LOG"
mkdir -p "$TMP_ROOT/work-ok"
PATH="$STUB_BIN:$PATH" \
TMPDIR="$TMP_ROOT/work-ok" \
STUB_S3_ROOT="$S3_ROOT" \
STUB_SHUTDOWN_LOG="$SHUTDOWN_LOG" \
SIM2_RUN_ID="ok-run" \
SIM2_ATTEMPT_ID="att-ok" \
SIM2_S3_PREFIX="s3://test-bucket/bursts" \
SIM2_TTL_MINUTES="45" \
SIM2_INSTANCE_ID="i-0abc123" \
SIM2_JOB_CMD="echo hello-spot-worker" \
	bash "$WORKER"
python3 - "$S3_ROOT/test-bucket/bursts/ok-run/receipt.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
assert d["run_id"] == "ok-run", d
assert d["attempt_id"] == "att-ok", d
assert d["exit_code"] == 0, d
assert d["instance_id"] == "i-0abc123", d
assert d["ttl_minutes"] == 45, d
assert d["finished_at_utc"].endswith("Z"), d
PY
grep -q "hello-spot-worker" "$S3_ROOT/test-bucket/bursts/ok-run/burst.log"
grep -q -- "-h +45" "$SHUTDOWN_LOG"
grep -q -- "-h now" "$SHUTDOWN_LOG"
[ "$(find "$TMP_ROOT/work-ok" -maxdepth 1 -name 'sim2-worker.*' | wc -l | tr -d ' ')" = "0" ]

# 3. Stubbed failure run: still uploads receipt.json with non-zero exit_code + burst.log + shutdown -h now
: >"$SHUTDOWN_LOG"
mkdir -p "$TMP_ROOT/work-fail"
set +e
PATH="$STUB_BIN:$PATH" \
TMPDIR="$TMP_ROOT/work-fail" \
STUB_S3_ROOT="$S3_ROOT" \
STUB_SHUTDOWN_LOG="$SHUTDOWN_LOG" \
SIM2_RUN_ID="fail-run" \
SIM2_ATTEMPT_ID="att-fail" \
SIM2_S3_PREFIX="s3://test-bucket/bursts" \
SIM2_INSTANCE_ID="i-0fail99" \
SIM2_JOB_CMD="echo boom; exit 7" \
	bash "$WORKER"
FAIL_RC=$?
set -e
[ "$FAIL_RC" -eq 7 ]
python3 - "$S3_ROOT/test-bucket/bursts/fail-run/receipt.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
assert d["run_id"] == "fail-run", d
assert d["attempt_id"] == "att-fail", d
assert d["exit_code"] == 7, d
assert d["instance_id"] == "i-0fail99", d
assert d["finished_at_utc"].endswith("Z"), d
PY
grep -q "boom" "$S3_ROOT/test-bucket/bursts/fail-run/burst.log"
grep -q -- "-h now" "$SHUTDOWN_LOG"
[ "$(find "$TMP_ROOT/work-fail" -maxdepth 1 -name 'sim2-worker.*' | wc -l | tr -d ' ')" = "0" ]

# 4. Stubbed SIGTERM trap: uploads receipt.json with exit_code=143 + triggers shutdown -h now
: >"$SHUTDOWN_LOG"
mkdir -p "$TMP_ROOT/work-term"
PATH="$STUB_BIN:$PATH" \
TMPDIR="$TMP_ROOT/work-term" \
STUB_S3_ROOT="$S3_ROOT" \
STUB_SHUTDOWN_LOG="$SHUTDOWN_LOG" \
SIM2_RUN_ID="term-run" \
SIM2_ATTEMPT_ID="att-term" \
SIM2_S3_PREFIX="s3://test-bucket/bursts" \
SIM2_INSTANCE_ID="i-0term77" \
SIM2_JOB_CMD="sleep 30" \
	bash "$WORKER" &
WPID=$!
for _ in $(seq 1 50); do
	[ -f "$TMP_ROOT/work-term/sim2-burst-term-run.log" ] && break
	sleep 0.1
done
kill -TERM "$WPID"
set +e
wait "$WPID"
TERM_RC=$?
set -e
[ "$TERM_RC" -eq 143 ]
python3 - "$S3_ROOT/test-bucket/bursts/term-run/receipt.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
assert d["run_id"] == "term-run", d
assert d["attempt_id"] == "att-term", d
assert d["exit_code"] == 143, d
assert d["instance_id"] == "i-0term77", d
PY
grep -q -- "-h now" "$SHUTDOWN_LOG"
[ "$(find "$TMP_ROOT/work-term" -maxdepth 1 -name 'sim2-worker.*' | wc -l | tr -d ' ')" = "0" ]

# 5. Artifact upload uses attempt-specific S3 key, embeds sha256+uri in receipt, and blocks receipt on upload failure.
: >"$SHUTDOWN_LOG"
mkdir -p "$TMP_ROOT/work-art"
(
	cd "$TMP_ROOT/work-art"
	PATH="$STUB_BIN:$PATH" \
	TMPDIR="$TMP_ROOT/work-art" \
	STUB_S3_ROOT="$S3_ROOT" \
	STUB_SHUTDOWN_LOG="$SHUTDOWN_LOG" \
	SIM2_RUN_ID="art-run" \
	SIM2_ATTEMPT_ID="att-art-1" \
	SIM2_S3_PREFIX="s3://test-bucket/bursts" \
	SIM2_INSTANCE_ID="i-0art1" \
	SIM2_JOB_CMD='printf "{\"ok\":true}\n" > "$SIM2_ARTIFACT_FILE"' \
		bash "$WORKER"
)
[ ! -e "$S3_ROOT/test-bucket/bursts/art-run/winner.json" ]
[ -f "$S3_ROOT/test-bucket/bursts/art-run/att-art-1/winner.json" ]
python3 - "$S3_ROOT/test-bucket/bursts/art-run/receipt.json" "$S3_ROOT/test-bucket/bursts/art-run/att-art-1/winner.json" <<'PY'
import hashlib, json, sys
from pathlib import Path
rec = json.loads(Path(sys.argv[1]).read_text())
art_bytes = Path(sys.argv[2]).read_bytes()
want_sha = hashlib.sha256(art_bytes).hexdigest()
assert rec["artifact_s3_uri"] == "s3://test-bucket/bursts/art-run/att-art-1/winner.json", rec
assert rec["artifact_sha256"] == want_sha, rec
PY

: >"$SHUTDOWN_LOG"
mkdir -p "$TMP_ROOT/work-art-fail"
set +e
(
	cd "$TMP_ROOT/work-art-fail"
	PATH="$STUB_BIN:$PATH" \
	TMPDIR="$TMP_ROOT/work-art-fail" \
	STUB_S3_ROOT="$S3_ROOT" \
	STUB_SHUTDOWN_LOG="$SHUTDOWN_LOG" \
	STUB_FAIL_ARTIFACT_UPLOAD="1" \
	SIM2_RUN_ID="art-fail-run" \
	SIM2_ATTEMPT_ID="att-art-fail" \
	SIM2_S3_PREFIX="s3://test-bucket/bursts" \
	SIM2_INSTANCE_ID="i-0artfail" \
	SIM2_JOB_CMD='printf "{\"ok\":true}\n" > "$SIM2_ARTIFACT_FILE"' \
		bash "$WORKER"
)
ART_FAIL_RC=$?
set -e
[ "$ART_FAIL_RC" -ne 0 ]
[ ! -e "$S3_ROOT/test-bucket/bursts/art-fail-run/receipt.json" ]

echo "test_sim2_spot_worker: ALL PASS"
