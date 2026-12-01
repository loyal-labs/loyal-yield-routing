#!/usr/bin/env bash
# Prepares an Ubuntu 24.04 x86_64 AWS box as a credential-free edge host
# (xstock-edge-fra / xstock-edge-tyo): sysctl latency tuning, Amazon Time Sync chrony,
# cross-region WireGuard 10.99.0.0/24 mesh template (avoiding AWS default VPC 172.31.0.0/16 overlap),
# and stateless edgefwd listener setup (10.99.0.x:9440, left disabled and stopped).
#
# Run on the host as root:
#   ssh <box> 'sudo bash -s' < deploy/aws/edge-observer-setup.sh
#
# Tokyo (xstock-edge-tyo) restricted lrelay SSH note:
#   When using Tokyo as an SSH port-forward relay, create a dedicated nologin user `lrelay`:
#     useradd --create-home --home-dir /home/lrelay --shell /usr/sbin/nologin lrelay
#   restrict /home/lrelay/.ssh/authorized_keys (mode 0600, owned by lrelay:lrelay) to:
#     restrict,port-forwarding,permitopen="<TARGET_HOST>:<TARGET_PORT>",permitlisten="none" ssh-ed25519 <RELAY_PUBLIC_KEY>
#   and add an sshd_config `Match User lrelay` block with:
#     AllowTcpForwarding local
#     AllowStreamLocalForwarding no
#     GatewayPorts no
#
# Idempotent. Installs no wallet/signing keys, trading secrets, or real auth tokens.
set -euo pipefail

changes=0
change() { changes=$((changes + 1)); echo "changed: $*"; }
die() { echo "edge-observer-setup.sh: $*" >&2; exit 1; }

[[ $(id -u) -eq 0 ]] || die "run as root"
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1

put() { # put <mode> <path>: file from stdin, written only when different
  local mode=$1 path=$2 tmp
  [[ -d $(dirname "$path") ]] || install -d -m 0755 "$(dirname "$path")"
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
  local missing=() pkg status
  for pkg in chrony wireguard-tools ethtool curl jq; do
    status=$(dpkg-query -W -f '${Status}' "$pkg" 2>/dev/null || true)
    if [[ $status != 'install ok installed' ]]; then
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
# Cross-region WireGuard mesh template (interface: xstock-edge).
# IMPORTANT: AWS default VPCs in every region overlap on 172.31.0.0/16.
# Keep WireGuard strictly on 10.99.0.0/24 with /32 AllowedIPs per peer — NEVER route 172.31.0.0/16.
#
# Overlay peer layout:
#   10.99.0.1/24  xstock-live      (us-east-1, Virginia)
#   10.99.0.2/24  xstock-edge-fra  (eu-central-1, Frankfurt)
#   10.99.0.3/24  xstock-edge-tyo  (ap-northeast-1, Tokyo)
#
# Generate keypair directly on the host (never commit keys):
#   umask 077 && wg genkey | tee /etc/wireguard/edge.key | wg pubkey > /etc/wireguard/edge.pub
# Open UDP 51820 strictly to peer EIPs via INGRESS=("udp:51820:<PEER_EIP>/32" ...) in boxes/<box>.conf (never 0.0.0.0/0).
# Copy to /etc/wireguard/xstock-edge.conf (mode 0600) with host key + peer EIPs, then:
#   systemctl enable --now wg-quick@xstock-edge

[Interface]
Address = 10.99.0.<HOST_OCTET>/24
ListenPort = 51820
MTU = 1420
PrivateKey = <LOCAL_PRIVATE_KEY_GENERATED_ON_HOST>

[Peer]
# Virginia hub (xstock-live)
PublicKey = <XSTOCK_LIVE_PUBLIC_KEY>
Endpoint = <XSTOCK_LIVE_PUBLIC_EIP>:51820
AllowedIPs = 10.99.0.1/32
PersistentKeepalive = 25

[Peer]
# Sibling edge host (xstock-edge-tyo on FRA, or xstock-edge-fra on TYO)
PublicKey = <SIBLING_EDGE_PUBLIC_KEY>
Endpoint = <SIBLING_EDGE_PUBLIC_EIP>:51820
AllowedIPs = 10.99.0.<SIBLING_OCTET>/32
PersistentKeepalive = 25
EOF
}

edgefwd_step() {
  install -d -m 0750 /etc/xstock-edge
  # Zero private/signing keys on edge hosts. Listener binds strictly to 10.99.0.x:9440 over WireGuard.
  put 0600 /etc/xstock-edge/edgefwd.env.template <<'EOF'
# Copy to /etc/xstock-edge/edgefwd.env (mode 0600, root-owned) before starting xstock-edgefwd.service.
# Security invariant: ZERO wallet or signing private keys live on edge hosts.
# Never expose 9440/tcp in AWS Security Groups; bind strictly to the WireGuard overlay IP:
#   xstock-edge-fra: XSTOCK_EDGEFWD_LISTEN=10.99.0.2:9440  XSTOCK_EDGEFWD_REGION=fra
#   xstock-edge-tyo: XSTOCK_EDGEFWD_LISTEN=10.99.0.3:9440  XSTOCK_EDGEFWD_REGION=tyo
XSTOCK_EDGEFWD_TOKEN=<GENERATE_SHARED_BEARER_TOKEN_OUT_OF_BAND>
XSTOCK_EDGEFWD_LISTEN=10.99.0.<HOST_OCTET>:9440
XSTOCK_EDGEFWD_REGION=<fra|tyo>
EOF

  local before=$changes
  put 0644 /etc/systemd/system/xstock-edgefwd.service <<'EOF'
# Stateless regional signed-blob forwarder for xstock-edge-fra (10.99.0.2:9440)
# and xstock-edge-tyo (10.99.0.3:9440) over WireGuard (wg-quick@xstock-edge).
#
# Security invariant: ZERO signing/wallet private keys live on edge hosts.
# Left disabled and stopped by edge-observer-setup.sh; enable only after provisioning
# /opt/xstock-edge/edgefwd, /etc/wireguard/xstock-edge.conf, and /etc/xstock-edge/edgefwd.env.
[Unit]
Description=xstock-edgefwd: stateless regional signed-blob forwarder (zero signing keys)
Wants=network-online.target wg-quick@xstock-edge.service
After=network-online.target wg-quick@xstock-edge.service
StartLimitIntervalSec=0

[Service]
Type=exec
Environment=XSTOCK_EDGEFWD_LISTEN=127.0.0.1:9440
Environment=XSTOCK_EDGEFWD_REGION=fra
EnvironmentFile=/etc/xstock-edge/edgefwd.env
ExecStart=/opt/xstock-edge/edgefwd -listen ${XSTOCK_EDGEFWD_LISTEN} -region ${XSTOCK_EDGEFWD_REGION}
Restart=always
RestartSec=2s
TimeoutStopSec=10s

DynamicUser=yes
User=xstock-edgefwd
StandardOutput=journal
StandardError=journal
SyslogIdentifier=xstock-edgefwd

NoNewPrivileges=yes
CapabilityBoundingSet=
AmbientCapabilities=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
ProcSubset=pid
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallFilter=~@privileged
SystemCallErrorNumber=EPERM
UMask=0077

[Install]
WantedBy=multi-user.target
EOF
  if ((changes > before)); then
    systemctl daemon-reload
    change "systemd daemon-reload"
  fi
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
edgefwd_step
dirs_step

echo "edge-observer-setup: $changes change(s)"
