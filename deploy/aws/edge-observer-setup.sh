#!/usr/bin/env bash
# Prepares an Ubuntu 24.04 x86_64 AWS box as a credential-free read-only edge observer
# (xstock-edge-fra / xstock-edge-tyo): sysctl latency tuning, Amazon Time Sync chrony,
# and a cross-region WireGuard template avoiding AWS default VPC 172.31.0.0/16 overlap.
#
# Run on the host as root:
#   ssh <box> 'sudo bash -s' < deploy/aws/edge-observer-setup.sh
# Idempotent. Installs no wallet keys, trading secrets, or trading units.
set -euo pipefail

changes=0
change() { changes=$((changes + 1)); echo "changed: $*"; }
die() { echo "edge-observer-setup.sh: $*" >&2; exit 1; }

[[ $(id -u) -eq 0 ]] || die "run as root"
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1

put() { # put <mode> <path>: file from stdin, written only when different
  local mode=$1 path=$2 tmp
  install -d -m 0755 "$(dirname "$path")"
  tmp=$(mktemp "$path.XXXXXX")
  cat >"$tmp"
  chmod "$mode" "$tmp"
  if [[ -f $path && $(cmp -s "$tmp" "$path" && echo same) == same && $(stat -c %a "$path") == "${mode#0}" ]]; then
    rm "$tmp"
  else
    mv "$tmp" "$path"
    change "$path"
  fi
}

packages_step() {
  local missing=() pkg
  for pkg in chrony wireguard-tools ethtool curl jq; do
    if ! dpkg-query -W -f '${Status}' "$pkg" 2>/dev/null | grep -q '^install ok installed$'; then
      missing+=("$pkg")
    fi
  done
  if ((${#missing[@]} > 0)); then
    apt-get update -qq
    apt-get install -y -qq "${missing[@]}"
    change "apt installed: ${missing[*]}"
  fi
}

sysctl_step() {
  modprobe tcp_bbr 2>/dev/null || true
  local before=$changes
  put 0644 /etc/sysctl.d/99-xstock-edge-observer.conf <<'EOF'
# Read-only edge observer network & socket latency tuning
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
net.core.rmem_max = 16777216
net.core.wmem_max = 16777216
net.core.rmem_default = 1048576
net.core.wmem_default = 1048576
net.ipv4.tcp_rmem = 4096 1048576 16777216
net.ipv4.tcp_wmem = 4096 1048576 16777216
net.core.optmem_max = 65536
net.core.netdev_max_backlog = 16384
net.core.busy_poll = 50
net.core.busy_read = 50
net.ipv4.tcp_fastopen = 3
net.ipv4.tcp_slow_start_after_idle = 0
net.ipv4.tcp_mtu_probing = 1
EOF
  if ((changes > before)); then
    sysctl --system >/dev/null
    change "sysctl --system applied"
  fi
}

chrony_step() {
  local before=$changes
  put 0644 /etc/chrony/conf.d/99-aws-time-sync.conf <<'EOF'
# Amazon Time Sync Service link-local PTP/NTP source (no external UDP required)
server 169.254.169.123 prefer iburst minpoll 4 maxpoll 4
makestep 1.0 3
EOF
  systemctl enable chrony >/dev/null 2>&1 || true
  if ((changes > before)) || ! systemctl is-active --quiet chrony; then
    systemctl restart chrony
    change "chrony restarted"
  fi
  chronyc tracking || true
}

wireguard_template_step() {
  install -d -m 0700 /etc/wireguard
  # All AWS default VPCs (us-east-1, eu-central-1, ap-northeast-1) use 172.31.0.0/16.
  # Never assign or route 172.31.0.0/16 over WireGuard; use dedicated 10.99.0.0/24 /32s.
  put 0600 /etc/wireguard/xstock-edge.conf.template <<'EOF'
# Cross-region WireGuard mesh template for read-only telemetry / clock comparison.
# IMPORTANT: AWS default VPCs in every region overlap on 172.31.0.0/16.
# Keep WireGuard strictly on 10.99.0.0/24 with /32 AllowedIPs per peer — NEVER route 172.31.0.0/16.
#
# Suggested overlay addressing:
#   10.99.0.1/24  xstock-live      (us-east-1)
#   10.99.0.2/24  xstock-edge-fra  (eu-central-1)
#   10.99.0.3/24  xstock-edge-tyo  (ap-northeast-1)
#
# Generate keypair directly on the host (never commit keys):
#   wg genkey | tee /etc/wireguard/edge.key | wg pubkey > /etc/wireguard/edge.pub
# Open UDP 51820 only to peer EIPs via INGRESS=("udp:51820:<PEER_EIP>/32") in boxes/<box>.conf.

[Interface]
Address = 10.99.0.<HOST_OCTET>/24
ListenPort = 51820
MTU = 1420
PrivateKey = <LOCAL_PRIVATE_KEY_GENERATED_ON_HOST>

[Peer]
# Example peer (e.g., xstock-live or sibling edge observer)
PublicKey = <PEER_PUBLIC_KEY>
Endpoint = <PEER_PUBLIC_EIP>:51820
AllowedIPs = 10.99.0.<PEER_OCTET>/32
PersistentKeepalive = 25
EOF
}

dirs_step() {
  local d
  for d in /opt/xstock-edge /var/log/xstock-edge; do
    if [[ ! -d $d ]]; then
      install -d -m 0755 "$d"
      change "$d created"
    fi
  done
}

packages_step
sysctl_step
chrony_step
wireguard_template_step
dirs_step

echo "edge-observer-setup: $changes change(s)"
