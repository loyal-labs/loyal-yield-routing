#!/usr/bin/env bash
# Dedicated clean-room host prepare for the private arm64 AWS host loyal-agent-mcp.
# Isolation invariants:
#   - Private VPC only (zero public IP, zero EIP, zero inbound SG rules; reached via SSM).
#   - Outbound Cloudflare Tunnel only (mcp.askloyal.com -> http://127.0.0.1:10085).
#   - Connects to loyal-main PgBouncer over private VPC TLS (port 6432, sslmode=require).
#   - NO Docker, NO Caddy, NO PostgreSQL server, NO raw Solana private keys on this host
#     (autonomous signing uses AWS KMS `kms:Sign` via IAM role only).
#
# Run on the host as root via SSM:
#   deploy/aws/team.sh --box loyal-agent-mcp ssh 'sudo bash -s' < deploy/aws/loyal-agent-mcp-prepare.sh
# Or preview locally without root/arm64:
#   bash deploy/aws/loyal-agent-mcp-prepare.sh --dry-run
#
# Idempotent. Leaves cloudflared and loyal-agent-mcp disabled/stopped until secrets and
# binaries are staged; enables only loopback prometheus-node-exporter.
set -euo pipefail

WANT_HOST=${WANT_HOST:-loyal-agent-mcp}
CLOUDFLARED_VER=2026.10.2
CLOUDFLARED_URL="https://github.com/cloudflare/cloudflared/releases/download/${CLOUDFLARED_VER}/cloudflared-linux-arm64.deb"
CLOUDFLARED_SHA256=2e5335ea0ef2fa98e5354357e77aaf453f3756d1f9023cf5b063409e1fb3baca

DRY=0
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY=1 ;;
    -h | --help)
      cat >&2 <<EOF
usage: $0 [--dry-run]
Prepares the dedicated private arm64 host loyal-agent-mcp (minimal OS packages,
pinned cloudflared, loopback node_exporter, /opt/loyal & /etc/credstore.encrypted tree,
SSH PermitRootLogin no, needrestart pinning). Installs NO Docker, NO Caddy, NO Postgres,
and NO raw Solana keys.
EOF
      exit 0
      ;;
    *)
      echo "loyal-agent-mcp-prepare.sh: unknown argument: $arg" >&2
      exit 2
      ;;
  esac
done

changes=0
change() {
  changes=$((changes + 1))
  if ((DRY)); then
    echo "would change: $*"
  else
    echo "changed: $*"
  fi
}
die() { echo "loyal-agent-mcp-prepare.sh: $*" >&2; exit 1; }

if ((!DRY)); then
  [[ $(id -u) -eq 0 ]] || die "run as root"
  arch=$(uname -m)
  [[ $arch == aarch64 ]] || die "this script prepares an arm64 host, found $arch"
fi
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1

put() { # put <mode> <path>: file from stdin, written only when different
  local mode=$1 path=$2 tmp
  if ((DRY)); then
    cat >/dev/null
    change "$path (mode $mode)"
    return 0
  fi
  tmp=$(mktemp "$path.XXXXXX")
  cat >"$tmp"
  chmod "$mode" "$tmp"
  local existing_mode=''
  if [[ -f $path ]]; then
    existing_mode=$(stat -c %a "$path")
  fi
  if [[ -f $path && $existing_mode == "${mode#0}" ]] && cmp -s "$tmp" "$path"; then
    rm -f "$tmp"
  else
    mv -f "$tmp" "$path"
    change "$path"
  fi
}

dir() { # dir <mode> <owner:group> <path>
  local mode=$1 own=$2 path=$3
  if ((DRY)); then
    change "$path dir $mode $own"
    return 0
  fi
  if [[ ! -d $path ]]; then
    install -d -m "$mode" -o "${own%%:*}" -g "${own##*:}" "$path"
    change "$path created $mode $own"
    return 0
  fi
  local have want_uid want_gid
  have=$(stat -c '%a %u:%g' "$path")
  want_uid=$(id -u "${own%%:*}" 2>/dev/null || echo "${own%%:*}")
  want_gid=$(getent group "${own##*:}" | cut -d: -f3 || true)
  want_gid=${want_gid:-${own##*:}}
  if [[ $have != "${mode#0} $want_uid:$want_gid" ]]; then
    chown "$own" "$path"
    chmod "$mode" "$path"
    change "$path set to $mode $own"
  fi
}

hostname_step() {
  if ((DRY)); then
    change "hostname $WANT_HOST + /etc/cloud/cloud.cfg.d/99-loyal-hostname.cfg"
    return 0
  fi
  local cur_host
  cur_host=$(hostnamectl --static)
  if [[ $cur_host != "$WANT_HOST" ]]; then
    hostnamectl set-hostname "$WANT_HOST"
    change "hostname $WANT_HOST"
  fi
  put 0644 /etc/cloud/cloud.cfg.d/99-loyal-hostname.cfg <<<'preserve_hostname: true'
  if ! grep -qE "^127\.0\.1\.1[[:space:]]+$WANT_HOST\$" /etc/hosts; then
    echo "127.0.1.1 $WANT_HOST" >>/etc/hosts
    change "/etc/hosts 127.0.1.1 $WANT_HOST"
  fi
}

tree_step() {
  local d
  for d in /opt/loyal /opt/loyal/bin /opt/loyal/ops /opt/loyal/releases /opt/loyal/releases/agent-mcp; do
    dir 0755 root:root "$d"
  done
  dir 0755 root:root /etc/loyal
  dir 0755 root:root /etc/cloudflared
  dir 0755 root:root /etc/loyal-db
  dir 0755 root:root /etc/loyal-db/tls
  dir 0700 root:root /etc/credstore.encrypted
  dir 0700 root:root /etc/credstore.encrypted/loyal-agent-mcp
  dir 0700 root:root /etc/credstore.encrypted/cloudflared
  dir 0755 root:root /var/lib/prometheus/node-exporter
}

policy_rc_d=''
no_start() {
  if ((!DRY)) && [[ ! -e /usr/sbin/policy-rc.d ]]; then
    printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d
    chmod 755 /usr/sbin/policy-rc.d
    policy_rc_d=1
  fi
}
cleanup() {
  if [[ -n $policy_rc_d ]]; then
    rm -f /usr/sbin/policy-rc.d
  fi
}
trap cleanup EXIT

installed() {
  dpkg-query -W -f '${db:Status-Abbrev}${Version}' "$1" 2>/dev/null | sed -n 's/^[ih]i //p' || true
}

apt_any() {
  if ((DRY)); then
    change "apt install $*"
    return 0
  fi
  local todo=() p ver
  for p in "$@"; do
    ver=$(installed "$p")
    [[ -n $ver ]] || todo+=("$p")
  done
  ((${#todo[@]} == 0)) && return 0
  SYSTEMD_OFFLINE=1 apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold "${todo[@]}" >/dev/null
  change "apt ${todo[*]}"
}

apt_pin() {
  if ((DRY)); then
    change "apt pin $*"
    return 0
  fi
  local todo=() spec ver
  for spec in "$@"; do
    ver=$(installed "${spec%%=*}")
    [[ $ver == "${spec#*=}" ]] || todo+=("$spec")
  done
  ((${#todo[@]} == 0)) && return 0
  SYSTEMD_OFFLINE=1 apt-get install -y --no-install-recommends --allow-downgrades -o Dpkg::Options::=--force-confold "${todo[@]}" >/dev/null
  change "apt ${todo[*]}"
}

fetch_deb() { # fetch_deb <pkg> <version> <url> <sha256>
  local pkg=$1 ver=$2 url=$3 sha=$4 tmp actual_sha
  if ((DRY)); then
    change "dpkg $pkg $ver from $url (sha256 $sha)"
    return 0
  fi
  local have
  have=$(installed "$pkg")
  [[ $have == "$ver" ]] && return 0
  tmp=$(mktemp -d)
  curl -fsSL "$url" -o "$tmp/$pkg.deb"
  actual_sha=$(sha256sum "$tmp/$pkg.deb" | cut -d' ' -f1)
  [[ $actual_sha == "$sha" ]] || die "$pkg: sha256 mismatch for $url"
  SYSTEMD_OFFLINE=1 apt-get install -y --no-install-recommends --allow-downgrades -o Dpkg::Options::=--force-confold "$tmp/$pkg.deb" >/dev/null
  rm -f "$tmp/$pkg.deb"
  rmdir "$tmp"
  change "dpkg $pkg $ver"
}

packages_step() {
  if ((!DRY)); then
    apt-get update -qq
  fi
  no_start
  put 0644 /etc/default/prometheus-node-exporter <<<'ARGS="--web.listen-address=127.0.0.1:9100 --collector.systemd --collector.systemd.unit-include=(loyal-agent-mcp|cloudflared)\.service --collector.systemd.enable-restarts-metrics --collector.textfile.directory=/var/lib/prometheus/node-exporter"'

  # Minimal base utilities ONLY: explicitly no docker, no caddy, no postgresql server.
  apt_any ca-certificates curl gnupg jq openssl
  apt_pin prometheus-node-exporter=1.7.0-1ubuntu0.3 prometheus-node-exporter-collectors=0.0~git20231018.f5c56e7-1
  fetch_deb cloudflared "$CLOUDFLARED_VER" "$CLOUDFLARED_URL" "$CLOUDFLARED_SHA256"
}

forbidden_packages_check() {
  if ((DRY)); then
    echo "dry-run check: ensure docker.io, containerd, caddy, pgbouncer, postgresql, and postgresql-[0-9]* are NOT installed on $WANT_HOST"
    return 0
  fi
  local pkg ver status
  for pkg in docker.io docker-ce containerd caddy postgresql pgbouncer; do
    ver=$(installed "$pkg")
    [[ -z $ver ]] || die "forbidden package $pkg ($ver) is installed on dedicated $WANT_HOST host"
  done
  while IFS=$'\t' read -r status pkg ver; do
    [[ -n $pkg ]] || continue
    case "$status" in
      ii* | hi*)
        if [[ $pkg =~ ^postgresql-[0-9]+($|-) ]]; then
          die "forbidden package $pkg ($ver) is installed on dedicated $WANT_HOST host"
        fi
        ;;
    esac
  done < <(dpkg-query -W -f '${db:Status-Abbrev}\t${Package}\t${Version}\n' 'postgresql-[0-9]*' 2>/dev/null || true)
}

quiet_step() {
  if ((DRY)); then
    change "disable/stop cloudflared until tunnel credentials and loyal-agent-mcp binary are staged"
    return 0
  fi
  local unit state
  while read -r unit; do
    [[ -n $unit ]] || continue
    [[ $unit == *@.* ]] && continue
    state=$(systemctl is-enabled "$unit" 2>/dev/null || true)
    if [[ $state == enabled ]]; then
      systemctl disable "$unit" >/dev/null 2>&1
      change "disabled $unit"
    fi
    if systemctl is-active --quiet "$unit"; then
      systemctl stop "$unit"
      change "stopped $unit"
    fi
  done < <(dpkg -L cloudflared 2>/dev/null | sed -n 's#^/\(usr/\)\?lib/systemd/system/\([^/]*\.\(service\|socket\|timer\|path\)\)$#\2#p' | sort -u)
}

node_exporter_step() {
  if ((DRY)); then
    change "enable/start loopback prometheus-node-exporter"
    return 0
  fi
  local state
  state=$(systemctl is-enabled prometheus-node-exporter 2>/dev/null || true)
  if [[ $state != enabled ]]; then
    systemctl enable prometheus-node-exporter >/dev/null 2>&1
    change "enabled prometheus-node-exporter"
  fi
  if ! systemctl is-active --quiet prometheus-node-exporter; then
    systemctl start prometheus-node-exporter
    change "started prometheus-node-exporter"
  fi
}

hardening_step() {
  # Enforces /etc/ssh/sshd_config.d/00-loyal-hardening.conf (validated via sshd -t -f and sshd -T).
  local ssh_dir=${SSH_CONFIG_D:-/etc/ssh/sshd_config.d}
  local ssh_main_cfg=${SSH_MAIN_CFG:-/etc/ssh/sshd_config}
  local reload_marker=${SSH_RELOAD_MARKER:-/run/loyal-sshd-reload-pending}
  local needrestart_dir=${NEEDRESTART_CONF_D:-/etc/needrestart/conf.d}
  dir 0755 root:root "$ssh_dir"
  local ssh_dst="$ssh_dir/00-loyal-hardening.conf"
  local ssh_content
  ssh_content=$(cat <<'EOF'
# Managed by deploy/aws/loyal-agent-mcp-prepare.sh
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
AllowUsers ubuntu loyal-ci
EOF
)
  if ((DRY)); then
    change "$ssh_dst (mode 0644, sshd -t -f + sshd -T validated + reload ssh.service)"
  else
    local existing_mode='' needs_write=1 reload_needed=0 reloaded=0 sshd_bin='' sshd_eff=''
    sshd_bin=$(command -v sshd || true)
    if [[ -z $sshd_bin && -x /usr/sbin/sshd ]]; then
      sshd_bin=/usr/sbin/sshd
    fi
    if [[ -f $ssh_dst ]]; then
      existing_mode=$(stat -c %a "$ssh_dst")
      if [[ $existing_mode == "644" && $(cat "$ssh_dst") == "$ssh_content" ]]; then
        needs_write=0
      fi
    fi
    if ((needs_write)); then
      local tmp_ssh tmp_cfg prev_ssh=''
      tmp_ssh=$(mktemp "$ssh_dir/.00-loyal-hardening.XXXXXX")
      printf '%s\n' "$ssh_content" >"$tmp_ssh"
      chown root:root "$tmp_ssh"
      chmod 0644 "$tmp_ssh"
      if [[ -n $sshd_bin ]]; then
        tmp_cfg=$(mktemp "${TMPDIR:-/tmp}/.sshd-validate.XXXXXX")
        {
          printf 'Include %s\n' "$tmp_ssh"
          printf 'Include %s\n' "$ssh_main_cfg"
        } >"$tmp_cfg"
        if ! "$sshd_bin" -t -f "$tmp_cfg"; then
          rm -f "$tmp_ssh" "$tmp_cfg"
          die "sshd -t -f validation failed for $ssh_dst; aborted before commit"
        fi
        rm -f "$tmp_cfg"
      fi
      if [[ -f $ssh_dst ]]; then
        prev_ssh=$(mktemp "$ssh_dir/.00-loyal-hardening-prev.XXXXXX")
        cp -p "$ssh_dst" "$prev_ssh"
      fi
      mv -f "$tmp_ssh" "$ssh_dst"
      rm -f "$ssh_dir/99-loyal-hardening.conf"
      if [[ -n $sshd_bin ]]; then
        if ! "$sshd_bin" -t -f "$ssh_main_cfg"; then
          if [[ -n $prev_ssh ]]; then
            mv -f "$prev_ssh" "$ssh_dst"
          else
            rm -f "$ssh_dst"
          fi
          die "post-commit sshd -t -f $ssh_main_cfg failed; rolled back $ssh_dst"
        fi
      fi
      [[ -z $prev_ssh ]] || rm -f "$prev_ssh"
      : >"$reload_marker"
      reload_needed=1
    elif [[ -f "$ssh_dir/99-loyal-hardening.conf" ]]; then
      rm -f "$ssh_dir/99-loyal-hardening.conf"
      : >"$reload_marker"
      reload_needed=1
      change "removed stale $ssh_dir/99-loyal-hardening.conf"
    fi

    if [[ -e $reload_marker ]]; then
      reload_needed=1
    fi

    [[ -n $sshd_bin ]] || die "sshd binary not found to verify effective PermitRootLogin no"
    sshd_eff=$("$sshd_bin" -T -f "$ssh_main_cfg" 2>/dev/null || true)
    if ! grep -qxE 'permitrootlogin no' <<<"$sshd_eff"; then
      reload_needed=1
    fi

    if ((reload_needed)); then
      if systemctl is-active --quiet ssh.service; then
        systemctl reload ssh.service || die "failed to reload ssh.service"
        reloaded=1
      elif systemctl is-active --quiet sshd.service; then
        systemctl reload sshd.service || die "failed to reload sshd.service"
        reloaded=1
      fi
      sshd_eff=$("$sshd_bin" -T -f "$ssh_main_cfg" 2>/dev/null || true)
      grep -qxE 'permitrootlogin no' <<<"$sshd_eff" ||
        die "effective sshd -T does not report 'permitrootlogin no' after reload"
      rm -f "$reload_marker"
      if ((needs_write)); then
        change "$ssh_dst (validated with sshd -t -f, sshd -T permitrootlogin no, and reloaded ssh)"
      elif ((reloaded)); then
        change "$ssh_dst (reloaded ssh and verified sshd -T permitrootlogin no)"
      else
        change "$ssh_dst (verified sshd -T permitrootlogin no)"
      fi
    fi
  fi

  dir 0755 root:root "$needrestart_dir"
  put 0644 "$needrestart_dir/99-loyal-agent-mcp.conf" <<'EOF'
# Never auto-restart daemons during unattended-upgrades; list pending restarts instead.
$nrconf{restart} = 'l';
$nrconf{override_rc}{qr(^loyal-agent-mcp)} = 0;
$nrconf{override_rc}{qr(^cloudflared)} = 0;
EOF
}

hostname_step
tree_step
packages_step
forbidden_packages_check
quiet_step
node_exporter_step
hardening_step

if ((DRY)); then
  echo "dry run: nothing ran"
fi
echo "loyal-agent-mcp-prepare: $changes change(s)"
