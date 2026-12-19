#!/usr/bin/env bash
# Stages on loyal-main everything loyal-workers and loyal-db-primary run for Loyal: the arm64 release laid out as
# scripts/deploy-workers.sh lays it out, the unit files, drop-ins, timers and config trees, and every sealed
# credential re-sealed for loyal-main's host key. Enables, starts and activates nothing; runs daemon-reload only.
# Run from the Mac: deploy/aws/loyal-main-config.sh [stage|db-host|proof <dir>]. Idempotent; a rerun prints 0 change(s).
# Contents cross one boundary: an old host's read or `systemd-creds decrypt` piped straight into loyal-main's
# writer (deploy/aws/box-copy.py recv), which prints paths and rewrite counts, never contents.
# Each release family is staged at the commit it runs on loyal-workers, or at one with identical service source.
# The old hosts are only read. Env: ARTIFACTS (one directory per release sha, ARTIFACTS/<sha>/<artifact dir>, each
# artifact dir a gh run download of that sha's Production rollout artifact, referral-harvest of its Earn MAX referral
# harvest artifact), LAUNCHER (arm64 loyal-env-launcher built from the reviewed source), NEW (default loyal-main).
# db-host writes only loyal-main's database identity and the checks that read it, and needs neither ARTIFACTS nor LAUNCHER.
# DEPRECATED: copying secrets/config from retired Hetzner hosts is disabled by default; use deploy/aws/loyal-main-rebuild.sh.
set -euo pipefail

LEGACY_OVERRIDE=0
ARGS=()
for arg in "$@"; do
  case "$arg" in
    --legacy-hetzner-override) LEGACY_OVERRIDE=1 ;;
    *) ARGS+=("$arg") ;;
  esac
done
if ((LEGACY_OVERRIDE == 0)); then
  cat >&2 <<'EOF'
loyal-main-config.sh: REFUSED — box-to-box secret/config copying from retired Hetzner hosts is deprecated.
Use the git + 1Password clean-room rebuild kit instead:
  deploy/aws/loyal-main-rebuild.sh configs|secrets|pitr-restore|binaries|verify-staged [--dry-run]
Pass --legacy-hetzner-override ONLY for emergency forensics against a retired host.
EOF
  exit 1
fi
set -- "${ARGS[@]+"${ARGS[@]}"}"

DIR=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$DIR/../.." && pwd)
# shellcheck source=/dev/null
source "$REPO/deploy/hetzner/db/remote.sh"

NEW=${NEW:-loyal-main}
STAGED=/opt/loyal-db-staged
# family binary artifact-dir
FAMILIES=(
  "backyard loyal-engine workers" "earn-max loyal-engine workers" "retail loyal-engine workers"
  "observer loyal-observer workers" "telegram loyal-telegram workers" "web loyal-web web-arm64"
  "admin loyal-admin admin-arm64" "stats loyal-stats stats-arm64" "realtime loyal-yield-realtime realtime-arm64"
)
HARVEST=/opt/loyal/releases/referral-harvest
SERVICE_SOURCE=(go web crates migrations src Cargo.toml Cargo.lock bun.lock package.json Dockerfile.light-workers
  rust-toolchain.toml tools deploy/hetzner/activate.sh deploy/hetzner/activate-realtime.sh
  deploy/hetzner/retain-web-assets.sh deploy/hetzner/systemd deploy/hetzner/monitoring)

die() { echo "loyal-main-config: $*" >&2; exit 1; }
old() { ssh -o BatchMode=yes loyal-workers "$@"; }
new() { ssh -o BatchMode=yes "$NEW" "$@"; }
b64() { base64 | tr -d '\n'; }
j64() { python3 -I -c 'import base64, json, sys; print(base64.b64encode(json.dumps(json.load(sys.stdin)).encode()).decode())'; }
CODE=$(b64 <"$DIR/box-copy.py")
# shellcheck disable=SC2016 # expanded on the remote host
py() { printf 'python3 -I -c "$(echo %s | base64 -d)"' "$CODE"; }
total=0

recv() { # recv <params json>: frames on stdin into loyal-main's writer
  local out
  out=$(new "sudo $(py) recv $(j64 <<<"$1")") || die "loyal-main writer failed"
  grep -v '^recv: ' <<<"$out" || true
  total=$((total + $(sed -n 's/^recv: \([0-9]*\) change(s)$/\1/p' <<<"$out")))
  grep -q '^changed: /etc/systemd/system/' <<<"$out" && reload=1 || true
}

have_commit() { git -C "$REPO" cat-file -e "$1^{commit}" 2>/dev/null || git -C "$REPO" fetch -q origin main; }

# pick <running sha> <artifact dir> <binary>: the sha whose artifacts stage a family running <running sha>, itself or
# one with identical service source.
pick() {
  local d s
  [[ -f $ARTIFACTS/$1/$2/arm64/$3 ]] && { echo "$1"; return 0; }
  for d in "$ARTIFACTS"/*/"$2"/arm64/"$3"; do
    s=${d#"$ARTIFACTS"/} && s=${s%%/*}
    [[ -f $d && $s =~ ^[0-9a-f]{40}$ ]] || continue
    have_commit "$s"
    git -C "$REPO" diff --quiet "$1" "$s" -- "${SERVICE_SOURCE[@]}" && { echo "$s"; return 0; }
  done
  return 1
}

# The generated drop-in of a family running <sha>, as deploy/hetzner/activate.sh writes it.
dropin_text() { # dropin_text <unit dir> <family> <binary> <sha>
  case $1 in
    loyal-realtime.service.d) printf '[Service]\nEnvironment=LOYAL_IMAGE_VERSION=sha-%s\n' "$4" ;;
    loyal-web-cron@.service.d) printf '[Service]\nExecStart=\nExecStart=/opt/loyal/releases/web/%s/loyal-web cron %%i\n' "$4" ;;
    *) printf '[Service]\nExecStart=\nExecStart=/opt/loyal/releases/%s/%s/%s\n' "$2" "$4" "$3" ;;
  esac
}

preflight() {
  ARTIFACTS=${ARTIFACTS:?ARTIFACTS holds one directory per release sha, ARTIFACTS/<sha>/<artifact dir>}
  LAUNCHER=${LAUNCHER:?LAUNCHER is the arm64 loyal-env-launcher}
  [[ $(new uname -m) == aarch64 ]] || die "$NEW is not arm64"
  local fam bin art r s i drop sums want have units checked=' ' h arm
  drop=$(old "cd /etc/systemd/system && grep -H . loyal-*.service.d/40-verified-release.conf") || die "loyal-workers did not list its release drop-ins"
  sums=$(old "cd /etc/systemd/system && sha256sum loyal-*.service.d/40-verified-release.conf") || die "loyal-workers did not hash its release drop-ins"
  units=loyal-web-cron@.service.d
  RUN=() STAGE=()
  for i in "${!FAMILIES[@]}"; do
    read -r fam bin art <<<"${FAMILIES[$i]}"
    units+=" loyal-$fam.service.d"
    if [[ $fam == realtime ]]; then
      r=$(sed -n 's|^loyal-realtime[.]service[.]d/40-verified-release[.]conf:Environment=LOYAL_IMAGE_VERSION=sha-\([0-9a-f]\{40\}\)$|\1|p' <<<"$drop")
    else
      r=$(sed -n "s|^loyal-${fam}[.]service[.]d/40-verified-release[.]conf:ExecStart=/opt/loyal/releases/$fam/\([0-9a-f]\{40\}\)/$bin\$|\1|p" <<<"$drop")
    fi
    [[ $r =~ ^[0-9a-f]{40}$ ]] || die "loyal-$fam: loyal-workers' 40-verified-release.conf names no single release"
    have_commit "$r"
    s=$(pick "$r" "$art" "$bin") || die "loyal-$fam runs $r: no ARTIFACTS/<sha>/$art/arm64/$bin at $r or at a commit with identical service source"
    RUN[i]=$r STAGE[i]=$s
    [[ $checked == *" $s/$art "* ]] || {
      (cd "$ARTIFACTS/$s/$art/arm64" && shasum -a 256 -c --quiet ./*-SHA256SUMS) || die "$s/$art artifacts fail their checksums"
      checked+="$s/$art "
    }
    [[ $fam == web ]] && web_sha=$s web_run=$r
  done
  # The release drop-ins are generated, not copied: prove the old ones are exactly that format for each running sha,
  # and that no family runs there that is not staged here.
  have=$(awk '{ print $2 }' <<<"$sums" | xargs -n1 dirname | sort | paste -sd' ' -)
  want=$(tr ' ' '\n' <<<"$units" | sort | paste -sd' ' -)
  [[ -n $have && $have == "$want" ]] || die "loyal-workers' release drop-ins are in $have, not exactly $want"
  for i in "${!FAMILIES[@]}"; do
    read -r fam bin _ <<<"${FAMILIES[$i]}"
    want=$(dropin_text "loyal-$fam.service.d" "$fam" "$bin" "${RUN[i]}" | shasum -a 256 | cut -d' ' -f1)
    have=$(awk -v f="loyal-$fam.service.d/40-verified-release.conf" '$2 == f { print $1 }' <<<"$sums")
    [[ $want == "$have" ]] || die "loyal-$fam 40-verified-release.conf is not the activate.sh format"
  done
  want=$(dropin_text loyal-web-cron@.service.d web loyal-web "$web_run" | shasum -a 256 | cut -d' ' -f1)
  have=$(awk '$2 == "loyal-web-cron@.service.d/40-verified-release.conf" { print $1 }' <<<"$sums")
  [[ $want == "$have" ]] || die "loyal-web-cron@ 40-verified-release.conf is not the activate.sh format"
  # The referral harvest is installed by hand from its sealed artifact: stage the arm64 build of the sha whose amd64
  # build loyal-workers runs.
  harvest=$(old "readlink $HARVEST/current") || die "loyal-workers has no $HARVEST/current"
  [[ $harvest =~ ^[0-9a-f]{40}$ ]] || die "$HARVEST/current on loyal-workers names no release sha"
  h=$ARTIFACTS/$harvest/referral-harvest
  [[ $(cat "$h/COMMIT" 2>/dev/null) == "$harvest" ]] || die "$h/COMMIT does not name $harvest"
  (cd "$h" && shasum -a 256 -c --quiet SHA256SUMS) || die "$h fails its checksums"
  arm=$(awk '$2 == "arm64/loyal-referral-harvest" { print $1 }' "$h/SHA256SUMS")
  [[ $arm =~ ^[0-9a-f]{64}$ ]] || die "$h/SHA256SUMS has no arm64/loyal-referral-harvest line"
  [[ $(shasum -a 256 "$h/arm64/loyal-referral-harvest" | cut -d' ' -f1) == "$arm" ]] || die "$h/arm64/loyal-referral-harvest is not the digest in $h/SHA256SUMS"
  want=$(awk '$2 == "amd64/loyal-referral-harvest" { print $1 }' "$h/SHA256SUMS")
  have=$(old "sha256sum <$HARVEST/$harvest/loyal-referral-harvest" | cut -d' ' -f1)
  [[ $want =~ ^[0-9a-f]{64}$ && $want == "$have" ]] || die "loyal-workers' referral harvest binary is not the amd64 build in $h"
  launcher_sha=$(shasum -a 256 "$LAUNCHER" | cut -d' ' -f1)
  old_launcher=$(old "ls /opt/loyal-hetzner" | sed -n 's/^env-launcher-\([0-9a-f]\{64\}\)$/\1/p')
  [[ $old_launcher =~ ^[0-9a-f]{64}$ ]] || die "loyal-workers has no single /opt/loyal-hetzner/env-launcher-<sha256>"
  old_ip=$(old "ip -4 -o addr show scope global" | awk '{ sub("/.*", "", $4); print $4 }' |
    grep -v -E '^(10\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.)')
  # shellcheck disable=SC2016 # expanded on loyal-main
  new_ip=$(new 't=$(curl -fsS -m 5 -X PUT -H "X-aws-ec2-metadata-token-ttl-seconds: 60" http://169.254.169.254/latest/api/token) && curl -fsS -m 5 -H "X-aws-ec2-metadata-token: $t" http://169.254.169.254/latest/meta-data/public-ipv4')
  [[ $old_ip =~ ^[0-9.]+$ && $new_ip =~ ^[0-9.]+$ ]] || die "public addresses not found (old '$old_ip', new '$new_ip')"
}

release_spec() {
  local fam bin art dir src i e=() first=1
  dropin() { printf '{"k":"file","dst":"/etc/systemd/system/%s/40-verified-release.conf","mode":"0644","own":"root:root","data":"%s"}' "$1" "$(dropin_text "$@" | b64)"; }
  ent() { printf '{"k":"file","src":"%s","dst":"%s","mode":"%s","own":"root:root"}' "$1" "$2" "$3"; }
  rdir() { printf '{"k":"dir","dst":"%s","mode":"0755","own":"root:root"}' "$1"; }
  for i in "${!FAMILIES[@]}"; do
    read -r fam bin art <<<"${FAMILIES[$i]}"
    dir=/opt/loyal/releases/$fam/${STAGE[i]} src=$ARTIFACTS/${STAGE[i]}/$art/arm64
    e+=("$(rdir "/opt/loyal/releases/$fam")" "$(rdir "$dir")" "$(ent "$src/$bin" "$dir/$bin" 0555)"
      "$(dropin "loyal-$fam.service.d" "$fam" "$bin" "${STAGE[i]}")")
    if [[ $fam == realtime ]]; then
      e+=("$(ent "$src/$bin" "/opt/loyal/bin/$bin" 0555)")
      continue
    fi
    e+=("{\"k\":\"file\",\"dst\":\"$dir/activate.sh\",\"mode\":\"0555\",\"own\":\"root:root\",\"data\":\"$(git -C "$REPO" show "${STAGE[i]}:deploy/hetzner/activate.sh" | b64)\"}")
    if [[ $fam == web ]]; then
      e+=("{\"k\":\"tree\",\"src\":\"$src/web-assets\",\"dst\":\"$dir/assets\",\"dmode\":\"0755\",\"fmode\":\"0644\",\"own\":\"root:root\"}"
        "{\"k\":\"file\",\"dst\":\"$dir/retain-web-assets.sh\",\"mode\":\"0644\",\"own\":\"root:root\",\"data\":\"$(git -C "$REPO" show "${STAGE[i]}:deploy/hetzner/retain-web-assets.sh" | b64)\"}"
        "$(dropin loyal-web-cron@.service.d web "$bin" "${STAGE[i]}")")
    fi
  done
  e+=("$(rdir "$HARVEST")" "$(rdir "$HARVEST/$harvest")"
    "$(ent "$ARTIFACTS/$harvest/referral-harvest/arm64/loyal-referral-harvest" "$HARVEST/$harvest/loyal-referral-harvest" 0555)"
    "{\"k\":\"link\",\"dst\":\"$HARVEST/current\",\"target\":\"$harvest\",\"own\":\"root:root\"}"
    "$(ent "$LAUNCHER" /opt/loyal/bin/loyal-env-launcher 0555)"
    "$(ent "$LAUNCHER" "/opt/loyal-hetzner/env-launcher-$launcher_sha" 0755)")
  printf '{"have":"%s","entries":[' "$1"
  for x in "${e[@]}"; do ((first)) || printf ','; first=0; printf '%s' "$x"; done
  printf ']}'
}

stage_release() {
  local spec have
  have=$(mktemp)
  # shellcheck disable=SC2064
  trap "rm -f '$have'" RETURN
  spec=$(release_spec /dev/null)
  python3 -I -c "import json,sys; [print(e['dst']) for e in json.loads(sys.argv[1])['entries'] if e['k'] == 'file']" "$spec" |
    new "sudo $(py) have" >"$have"
  find "$ARTIFACTS/$web_sha/web-arm64/arm64/web-assets" -type f | sed "s|^$ARTIFACTS/$web_sha/web-arm64/arm64/web-assets|/opt/loyal/releases/web/$web_sha/assets|" |
    new "sudo $(py) have" >>"$have"
  spec=$(release_spec "$have")
  recv '{}' < <(python3 -I -c "$(cat "$DIR/box-copy.py")" local "$(j64 <<<"$spec")")
}

# The skip: setup.lock beside the referral harvest's credentials is the empty lock file of its hand install, not a credential.
stage_workers() {
  local spec params ids cs_new relay_new cs_old relay_old image_args='' cs_rules='' relay_rules=''
  # The two docker images are built natively on loyal-main (deploy/aws/loyal-images.sh), which records their ids; the
  # amd64 ids in the old units would not run here.
  ids=$(new "cat /opt/loyal/ops/arm64-images 2>/dev/null || true")
  cs_new=$(sed -n 's/^clickstack=\(sha256:[0-9a-f]\{64\}\)$/\1/p' <<<"$ids")
  relay_new=$(sed -n 's/^relay=\(sha256:[0-9a-f]\{64\}\)$/\1/p' <<<"$ids")
  if [[ -n $cs_new && -n $relay_new ]]; then
    cs_old=$(old "grep -o -E ' sha256:[0-9a-f]{64} --service' /etc/systemd/system/loyal-clickstack.service" | awk '{ print $1 }')
    relay_old=$(old "grep -o -E ' sha256:[0-9a-f]{64} --service' /etc/systemd/system/loyal-clickstack-relay.service" | awk '{ print $1 }')
    [[ $cs_old =~ ^sha256:[0-9a-f]{64}$ && $relay_old =~ ^sha256:[0-9a-f]{64}$ ]] || die "old clickstack units name no single image id"
    image_args=", \"old_cs_image\": \"$cs_old\", \"new_cs_image\": \"$cs_new\", \"old_relay_image\": \"$relay_old\", \"new_relay_image\": \"$relay_new\""
    cs_rules=', "sub:cs_image"' relay_rules=', "sub:relay_image"'
  else
    echo "warning: /opt/loyal/ops/arm64-images missing on $NEW; the clickstack units keep the amd64 image ids (run deploy/aws/loyal-images.sh build, then stage again)" >&2
  fi
  spec=$(cat <<EOF
{"skip": "/40-verified-release\\\\.conf$|^/etc/credstore[.]encrypted/loyal-referral-harvest/setup[.]lock$",
 "entries": [
  {"k": "glob", "src": "/etc/systemd/system/loyal-*"},
  {"src": "/etc/systemd/system/cloudflared.service"},
  {"src": "/etc/systemd/system/otelcol-contrib.service.d"},
  {"src": "/etc/systemd/system/prometheus-alertmanager.service.d"},
  {"src": "/etc/prometheus/prometheus.yml"}, {"src": "/etc/prometheus/alertmanager.yml"},
  {"src": "/etc/prometheus/loyal.rules.yml"}, {"src": "/etc/prometheus/loyal.rules.yml.sha"},
  {"src": "/etc/otelcol-contrib/loyal.yaml"}, {"src": "/etc/otelcol-contrib/config.yaml"},
  {"src": "/etc/otelcol-contrib/otelcol-contrib.conf"},
  {"src": "/etc/cloudflared/config.yml"},
  {"src": "/etc/caddy/Caddyfile"},
  {"src": "/etc/wireguard"}, {"src": "/etc/systemd/system/wg-quick@loyal-ci.service.d"},
  {"src": "/etc/loyal"}, {"src": "/etc/loyal-clickstack"},
  {"k": "creds"},
  {"k": "seal", "src": "/etc/cloudflared/loyal-workers.json", "name": "loyal-workers.json",
   "dst": "/etc/credstore.encrypted/cloudflared/loyal-workers.json"}
 ]}
EOF
)
  params=$(cat <<EOF
{"args": {"old_pubip": "$old_ip", "new_pubip": "$new_ip",
          "old_obs": "https://observability.$old_ip.sslip.io", "new_obs": "https://observability.askloyal.com",
          "old_launcher": "/opt/loyal-hetzner/env-launcher-$old_launcher",
          "new_launcher": "/opt/loyal-hetzner/env-launcher-$launcher_sha"$image_args},
 "cred_rules": ["db"],
 "rules": {"/etc/caddy/Caddyfile": ["pubip"],
           "/etc/systemd/system/loyal-admin.service.d/60-env.conf": ["sub:obs", "pubip"],
           "/etc/systemd/system/loyal-clickstack.service": ["pubip", "launcher"$cs_rules],
           "/etc/systemd/system/loyal-clickstack-relay.service": ["launcher"$relay_rules]}}
EOF
)
  recv "$params" < <(old "sudo $(py) send $(j64 <<<"$spec")")
}

stage_db() {
  # db_host installs the health and volume checks from this repo.
  local spec skip='^/usr/local/sbin/loyal-db-(health|volume)-check$'
  # The receivers are re-pinned for the single-box layout (loyal-receivers-repin.sh); a restage must not put the
  # db-primary originals back over the nine files it rewrote.
  if [[ -n $(new "ls /opt/loyal/ops/receivers-repinned 2>/dev/null || true") ]]; then
    skip+='|^(/opt/loyal-observer-monitor/observer-monitor/push/private-tls/transport[.]py|/opt/loyal-squads-watch-recovery-v2/(transport[.]py|dependencies/transport[.]py|PINS[.]json)|/etc/loyal-squads-watch/(firewall[.]nft|policy[.]json)|/etc/loyal-observer-monitor/(monitor-ca[.]pem|monitor-server[.]pem|private-tls[.]json))$'
  fi
  spec=$(cat <<EOF
{"skip": "$skip", "entries": [
  {"k": "glob", "src": "/etc/systemd/system/loyal-*"},
  {"src": "/etc/systemd/system/postgresql@18-main.service.d", "dst": "$STAGED/etc/systemd/system/postgresql@18-main.service.d"},
  {"src": "/etc/postgresql/18/main", "dst": "$STAGED/etc/postgresql/18/main"},
  {"src": "/etc/pgbouncer/loyal.ini"}, {"src": "/etc/pgbouncer/loyal-users.txt"},
  {"src": "/etc/loyal-db/replica"}, {"src": "/etc/loyal-db/tls"},
  {"src": "/etc/loyal-observer-monitor"}, {"src": "/etc/loyal-squads-watch"},
  {"src": "/opt/loyal-observer-monitor"}, {"src": "/opt/loyal-squads-watch-recovery-v2"},
  {"k": "glob", "src": "/usr/local/sbin/loyal-db-*"},
  {"k": "creds"}
 ]}
EOF
)
  recv "{\"rules\": {\"/etc/pgbouncer/loyal.ini\": [\"listen\"], \"$STAGED/etc/postgresql/18/main/conf.d/loyal.conf\": [\"listen\"]}, \"cred_rules\": [\"db\"]}" < <(box "$(py) send $(j64 <<<"$spec")")
}

# loyal-main's database identity, born from its own AWS facts: the instance, the EBS volume under /srv/postgresql and
# the filesystem loyal-main-prepare.sh put in fstab there. loyal-db-primary's identity.json and backup schedule marker
# name its Hetzner server and volume and are never copied. The marker is written once, beside the staged backup timers.
db_host() {
  local facts iid uuid serial state e=() x first=1 spec
  facts=$(new 'sudo bash -s' <<'EOF'
set -euo pipefail
t=$(curl -fsS -m 5 -X PUT -H "X-aws-ec2-metadata-token-ttl-seconds: 60" http://169.254.169.254/latest/api/token)
iid=$(curl -fsS -m 5 -H "X-aws-ec2-metadata-token: $t" http://169.254.169.254/latest/meta-data/instance-id)
echo "$iid"
f=$(findmnt --fstab -n -o UUID /srv/postgresql)
[[ -n $f && $(findmnt -n -o UUID /srv/postgresql) == "$f" ]] || { echo "/srv/postgresql is not mounted from its fstab filesystem" >&2; exit 1; }
echo "$f"
lsblk -dno SERIAL "$(findmnt -n -o SOURCE /srv/postgresql)"
# A marker that names another instance (a rebuild, a restored root disk) is written again.
if grep -qsF "\"server_id\":\"$iid\"" /root/loyal-db/backup-schedule-installed.json; then echo marker
elif [[ -f /etc/systemd/system/loyal-db-backup-full.timer && -f /etc/systemd/system/loyal-db-backup-diff.timer ]]; then echo timers
else echo none; fi
EOF
) || die "$NEW did not report its database identity"
  { read -r iid; read -r uuid; read -r serial; read -r state; } <<<"$facts"
  [[ $iid =~ ^i-[0-9a-f]{8,17}$ ]] || die "$NEW instance id '$iid' is not an EC2 instance id"
  [[ $uuid =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]] || die "/srv/postgresql on $NEW has no filesystem UUID ('$uuid')"
  [[ $serial =~ ^vol[0-9a-f]{17}$ ]] || die "/srv/postgresql on $NEW is not on an EBS volume (serial '$serial')"
  [[ $state == marker || $state == timers ]] || die "$NEW has no staged loyal-db-backup-full.timer and loyal-db-backup-diff.timer; run stage first"
  e+=('{"k":"dir","dst":"/root/loyal-db","mode":"0700","own":"root:root"}'
    "{\"k\":\"file\",\"dst\":\"/root/loyal-db/identity.json\",\"mode\":\"0600\",\"own\":\"root:root\",\"data\":\"$(printf '{"server_id":"%s","volume_id":"vol-%s","volume_uuid":"%s"}\n' "$iid" "${serial#vol}" "$uuid" | b64)\"}")
  [[ $state == marker ]] || e+=("{\"k\":\"file\",\"dst\":\"/root/loyal-db/backup-schedule-installed.json\",\"mode\":\"0600\",\"own\":\"root:root\",\"data\":\"$(
    printf '{"schema_version":1,"kind":"loyal-db-backup-schedule-enabled","server_id":"%s","installed_at":"%s","required_after_install":true,"timers":["loyal-db-backup-full.timer","loyal-db-backup-diff.timer"],"failure_destination":"local systemd journal"}\n' \
      "$iid" "$(date -u +%Y-%m-%dT%H:%M:%S+00:00)" | b64)\"}")
  e+=('{"k":"dir","dst":"/var/lib/loyal-db-health","mode":"0750","own":"root:root"}'
    "{\"k\":\"file\",\"src\":\"$DIR/db/loyal-db-health-check\",\"dst\":\"/usr/local/sbin/loyal-db-health-check\",\"mode\":\"0755\",\"own\":\"root:root\"}"
    "{\"k\":\"file\",\"src\":\"$DIR/db/loyal-db-volume-check\",\"dst\":\"/usr/local/sbin/loyal-db-volume-check\",\"mode\":\"0755\",\"own\":\"root:root\"}")
  spec='{"entries":['
  for x in "${e[@]}"; do ((first)) || spec+=','; first=0; spec+=$x; done
  spec+=']}'
  recv '{}' < <(python3 -I -c "$(cat "$DIR/box-copy.py")" local "$(j64 <<<"$spec")")
}

stage() {
  local states i
  reload=0
  preflight
  for i in "${!FAMILIES[@]}"; do
    echo "${FAMILIES[$i]%% *}: loyal-workers runs ${RUN[i]}, staged ${STAGE[i]}$([[ ${RUN[i]} == "${STAGE[i]}" ]] || echo ' (service source identical)')"
  done
  echo "referral-harvest: loyal-workers runs $harvest, staged its arm64 build"
  new "sudo install -d -m 0700 -o root -g root $STAGED"
  stage_workers
  stage_db
  db_host
  stage_release
  ((reload == 0)) || new "sudo systemctl daemon-reload"
  [[ -z $(new "systemctl list-unit-files 'loyal-*' --state=enabled --no-legend") ]] || die "a loyal-* unit is enabled on $NEW"
  states=$(new "for u in caddy.service wg-quick@loyal-ci.service; do echo \$u \$(systemctl is-enabled \$u 2>&1) \$(systemctl is-active \$u 2>&1); done")
  [[ $(grep -c ' disabled inactive$' <<<"$states") -eq 2 ]] || die "caddy or wg-quick@loyal-ci is enabled or running on $NEW: $states"
  echo "$NEW: $total change(s)"
}

proof() { # proof <dir>: the evidence files, names and exit codes only
  local p=$1 units u
  mkdir -p "$p"
  new "sudo $(py) creds e30=" >"$p/creds-new.txt" || true
  old "sudo $(py) creds e30=" >"$p/creds-old-workers.txt" || true
  box "$(py) creds e30=" >"$p/creds-old-db.txt" || true
  units=$(new "cd /etc/systemd/system && ls -d loyal-*.service loyal-*.timer cloudflared.service" |
    sed -E 's/@\.service$/@probe.service/')
  for u in $units otelcol-contrib.service prometheus-alertmanager.service; do
    new "out=\$(sudo systemd-analyze verify $u 2>&1); echo \"$u rc=\$? \$(tr '\n' ' ' <<<\"\$out\")\""
  done >"$p/verify.txt"
  new "echo '# enabled loyal-* unit files:'; systemctl list-unit-files 'loyal-*' --state=enabled --no-legend;
    echo '# active loyal-* units:'; systemctl list-units 'loyal-*' --all --state=active --no-legend;
    for u in cloudflared otelcol-contrib prometheus prometheus-alertmanager prometheus-node-exporter caddy wg-quick@loyal-ci docker pgbouncer postgresql; do
      echo \"\$u \$(systemctl is-enabled \$u 2>&1) \$(systemctl is-active \$u 2>&1)\"; done
    echo '# listening:'; sudo ss -lntu" >"$p/enabled.txt"
  new "for b in \$(sed -n 's|^ExecStart=\(/opt/loyal/releases/[^ ]*\).*|\1|p' /etc/systemd/system/loyal-*.service.d/40-verified-release.conf | sort -u) $HARVEST/current/loyal-referral-harvest /opt/loyal/bin/loyal-env-launcher /opt/loyal/bin/loyal-yield-realtime /opt/loyal-hetzner/env-launcher-*; do
      for a in --version --help; do
        out=\$(sudo unshare -n setpriv --reuid=nobody --regid=nogroup --clear-groups timeout 5 \$b \$a 2>&1); rc=\$?
        echo \"\$b \$a rc=\$rc \$(head -1 <<<\"\$out\" | cut -c1-120)\"; done; done" >"$p/binaries.txt"
}

case ${1:-stage} in
  stage) stage ;;
  db-host) total=0; db_host; echo "$NEW: $total change(s)" ;;
  proof) proof "${2:?proof <dir>}" ;;
  *) echo "usage: $0 [stage|db-host|proof <dir>]" >&2; exit 2 ;;
esac
