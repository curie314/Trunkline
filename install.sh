#!/bin/sh
# Installs Trunkline as a systemd service.
#
#   sudo ./install.sh server [--listen ADDRESS] [--port 8443] [--cert FILE --cert-key FILE]
#   sudo ./install.sh agent --server URL --key KEY [--pin FINGERPRINT]
#                           [--ami-user USER --ami-secret SECRET] [--sniff PORTS]
#   sudo ./install.sh upgrade
#   sudo ./install.sh check
#   sudo ./install.sh remove server|agent
#
# The server answers only on this machine unless you give --listen: one of its
# addresses, or 0.0.0.0 for all of them.
# Run it again to change an option; the others keep their value. Data is never removed.
set -eu

BIN=/usr/local/bin/trunkline
CONF=/etc/trunkline
DATA=/var/lib/trunkline
UNITS=/etc/systemd/system

fail() { echo "install.sh: $*" >&2; exit 1; }
usage() { sed -n '4,9p' "$0" | sed 's/^# *//'; exit 2; }

[ "$(id -u)" = 0 ] || fail "run this with sudo"
command -v systemctl >/dev/null || fail "this needs a Linux system with systemd"
[ $# -ge 1 ] || usage
role=$1; shift

if [ "$role" = remove ]; then
  case "${1:-}" in server) unit=trunkline ;; agent) unit=trunkline-agent ;; *) usage ;; esac
  systemctl disable --now "$unit" || true
  rm -f "$UNITS/$unit.service"
  systemctl daemon-reload
  echo "Removed the $1 service. Settings in $CONF and data in $DATA are kept."
  exit 0
fi

case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) fail "there is no build for $(uname -m); a Raspberry Pi needs a 64-bit system" ;;
esac
here="$(cd "$(dirname "$0")" && pwd)"
src="$here/bin/trunkline-linux-$arch"
[ -f "$src" ] || fail "$src is missing; copy the whole folder"
"$src" >/dev/null 2>&1 || [ $? = 2 ] || fail "$src does not run on this machine"

if [ "$role" = check ]; then exec "$src" check; fi
if [ "$role" = upgrade ]; then
  found=''
  for r in server agent; do
    [ "$r" = server ] && u=trunkline || u=trunkline-agent
    if [ -f "$UNITS/$u.service" ]; then found=1; "$here/install.sh" "$r"; fi
  done
  [ -n "$found" ] || fail "nothing is installed here yet"
  exit 0
fi

# Settings of an earlier install, so a new run only changes what it is given.
# old UNIT OPTION prints the option's value in that unit's command line.
old() {
  [ -f "$UNITS/$1.service" ] || return 0
  sed -n 's/^ExecStart=//p' "$UNITS/$1.service" | tr ' ' '\n' | awk -v o="$2" 'f { print; exit } $0 == o { f = 1 }'
}
oldkey() { [ ! -f "$CONF/agent.env" ] || sed -n "s/^$1=//p" "$CONF/agent.env"; }

listen='' port='' cert='' certkey='' server='' key='' pin='' ami_user='' ami_secret='' sniff=''
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || fail "$1 needs a value"
  case "$1" in
    --listen) listen=$2 ;;
    --port) port=$2 ;;
    --cert) cert=$2 ;;
    --cert-key) certkey=$2 ;;
    --server) server=$2 ;;
    --key) key=$2 ;;
    --pin) pin=$2 ;;
    --ami-user) ami_user=$2 ;;
    --ami-secret) ami_secret=$2 ;;
    --sniff) sniff=$2 ;;
    *) fail "unknown option $1" ;;
  esac
  # Values end up in a service file, one per line.
  case "$2" in ''|*[[:space:]\"\\\$%]*) fail "$1 may not be empty or contain spaces, quotes, backslashes, \$ or %" ;; esac
  shift 2
done

put_binary() {
  install -m 0755 "$src" "$BIN.new"
  # Kept so that a bad upgrade can be undone.
  if [ -f "$BIN" ] && ! cmp -s "$BIN" "$BIN.new"; then cp -p "$BIN" "$BIN.previous"; fi
  mv -f "$BIN.new" "$BIN"
  mkdir -p "$CONF"
  chmod 0755 "$CONF"
}

hardening='NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes'

case "$role" in
server)
  was=$(old trunkline -http)
  # An address in server.env wins over the one written here.
  pinned=$(sed -n 's/^TRUNKLINE_OPTIONS=//p' "$CONF/server.env" 2>/dev/null | tr -d "\"'" | tr ' ' '\n' | awk 'f { a = $0; f = 0 } $0 == "-http" { f = 1 } END { print a }')
  if [ -n "$pinned" ] && [ -n "$listen$port" ]; then
    fail "$CONF/server.env already sets -http $pinned; remove it there to use --listen or --port"
  fi
  case "$port" in *[!0-9]*) fail "--port must be a number" ;; esac
  if [ -z "$port" ]; then port=${was##*:}; port=${port:-8443}; fi
  if [ -z "$listen" ]; then
    if [ -n "$was" ]; then listen=${was%:*}; else listen=127.0.0.1; fi
  else
    case "$listen" in \[*) ;; *:*) listen="[$listen]" ;; esac
  fi
  addr="$listen:$port"
  real=${pinned:-$addr}
  # Try the address first, so that a typo does not take down a running server.
  why=$("$src" can-listen "${real%:*}:0" 2>&1) || fail "${real%:*} is not an address of this machine: ${why#trunkline: }"
  now=${pinned:-$was}
  if [ "${now##*:}" != "${real##*:}" ] || ! systemctl is-active --quiet trunkline; then
    why=$("$src" can-listen "$real" 2>&1) || fail "cannot use $real: ${why#trunkline: }. Choose another port with --port"
  fi

  if [ -n "$cert$certkey" ]; then
    [ -n "$cert" ] && [ -n "$certkey" ] || fail "--cert and --cert-key go together"
    [ -f "$cert" ] && [ -f "$certkey" ] || fail "the certificate or its key was not found"
  else
    cert=$(old trunkline -tls-cert) certkey=$(old trunkline -tls-key)
  fi
  tls=-self-signed
  [ -n "$cert" ] && tls="-tls-cert $cert -tls-key $certkey"
  id trunkline >/dev/null 2>&1 || useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin trunkline
  if [ -n "$certkey" ] && command -v runuser >/dev/null; then
    runuser -u trunkline -- test -r "$certkey" || fail "the user 'trunkline' cannot read $certkey"
  fi
  put_binary
  mkdir -p "$DATA"
  chown trunkline:trunkline "$DATA"
  chmod 0750 "$DATA"
  # The first password is made here so it does not end up in the system log.
  first=''
  if [ ! -f "$DATA/trunkline.db" ]; then
    first=$(od -An -N9 -tx1 /dev/urandom | tr -d ' \n')
    (umask 077; echo "TRUNKLINE_ADMIN_PASSWORD=$first" >"$CONF/first-start.env")
  fi
  caps='CapabilityBoundingSet='
  [ "$port" -lt 1024 ] && caps='CapabilityBoundingSet=CAP_NET_BIND_SERVICE
AmbientCapabilities=CAP_NET_BIND_SERVICE'
  cat >"$UNITS/trunkline.service" <<UNIT
[Unit]
Description=Trunkline call center monitoring
After=network-online.target
Wants=network-online.target

[Service]
User=trunkline
Group=trunkline
EnvironmentFile=-$CONF/first-start.env
EnvironmentFile=-$CONF/server.env
ExecStart=$BIN server -http $addr $tls -db $DATA/trunkline.db \$TRUNKLINE_OPTIONS
Restart=always
RestartSec=3
UMask=0077
ReadWritePaths=$DATA
LimitNOFILE=65536
$caps
$hardening

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable trunkline
  systemctl restart trunkline
  sleep 3
  systemctl is-active --quiet trunkline || fail "the service did not start; see: journalctl -u trunkline"
  rm -f "$CONF/first-start.env"
  ip=$(hostname -I 2>/dev/null | cut -d' ' -f1)
  p=${real##*:}
  echo
  case "${real%:*}" in
    127.*|localhost|'[::1]')
      echo "Trunkline is running. It answers only on this machine, so nobody can reach it from outside."
      echo "To open it from your own computer, run this there and leave it open:"
      echo "    ssh -L $p:127.0.0.1:$p ${SUDO_USER:-USER}@${ip:-THIS-SERVER}"
      echo "Then go to https://localhost:$p" ;;
    ''|0.0.0.0|'[::]')
      echo "Trunkline is running at https://${ip:-this-server}:$p"
      echo "It answers on every network of this machine. Let only your Asterisk servers and its"
      echo "users through your firewall, or close it with: sudo ./install.sh server --listen 127.0.0.1" ;;
    *) echo "Trunkline is running at https://$real" ;;
  esac
  if [ -n "$first" ]; then
    echo "Sign in as  admin  with password  $first"
    echo "Change it under Settings. It is not shown again."
  fi
  if [ "$tls" = -self-signed ]; then
    echo "Your browser warns about the certificate once, because this server made it itself."
  fi
  ;;
agent)
  # The fingerprint belongs to one address. A new address or a full new command
  # comes with its own, or with none when a proxy there has its own certificate.
  oldserver=$(old trunkline-agent -server)
  if [ -z "$pin$key" ] && [ "${server:-$oldserver}" = "$oldserver" ]; then pin=$(old trunkline-agent -pin); fi
  server=${server:-$oldserver} sniff=${sniff:-$(old trunkline-agent -sniff)}
  key=${key:-$(oldkey TRUNKLINE_KEY)} ami_user=${ami_user:-$(oldkey AMI_USER)} ami_secret=${ami_secret:-$(oldkey AMI_SECRET)}
  [ -n "$server" ] && [ -n "$key" ] || fail "--server and --key are needed; copy the command from Servers, Connection steps"
  [ -z "$ami_user$ami_secret" ] || { [ -n "$ami_user" ] && [ -n "$ami_secret" ]; } || fail "--ami-user and --ami-secret go together"
  put_binary
  args="-server $server"
  [ -n "$pin" ] && args="$args -pin $pin"
  [ -n "$ami_user" ] && args="$args -ami 127.0.0.1:5038"
  caps='CapabilityBoundingSet='
  if [ -n "$sniff" ]; then
    args="$args -sniff $sniff"
    caps='CapabilityBoundingSet=CAP_NET_RAW
AmbientCapabilities=CAP_NET_RAW'
  fi
  (umask 077; printf 'TRUNKLINE_KEY=%s\nAMI_USER=%s\nAMI_SECRET=%s\n' "$key" "$ami_user" "$ami_secret" >"$CONF/agent.env")
  chmod 0600 "$CONF/agent.env"
  cat >"$UNITS/trunkline-agent.service" <<UNIT
[Unit]
Description=Trunkline agent
After=network-online.target
Wants=network-online.target

[Service]
DynamicUser=yes
EnvironmentFile=$CONF/agent.env
ExecStart=$BIN agent $args
Restart=always
RestartSec=5
# Monitoring must never compete with calls.
Nice=10
MemoryMax=256M
$caps
$hardening

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable trunkline-agent
  systemctl restart trunkline-agent
  sleep 2
  systemctl is-active --quiet trunkline-agent || fail "the agent did not start; see: journalctl -u trunkline-agent"
  echo
  echo "The agent is running. It shows up under Servers within a few seconds."
  echo "Checking the rest of the setup:"
  "$BIN" check || echo "After a fix, check again with: sudo ./install.sh check"
  ;;
*) usage ;;
esac
