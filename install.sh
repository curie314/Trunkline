#!/bin/sh
# Installs Trunkline as a systemd service, or its server in Docker.
#
#   sudo ./install.sh server [--listen ADDRESS] [--port 8443] [--cert FILE --cert-key FILE]
#                            [--phone-code yes|no]
#   sudo ./install.sh docker [--listen ADDRESS] [--port 8443] [--phone-code yes|no]
#   sudo ./install.sh agent --server URL --key KEY [--pin FINGERPRINT]
#                           [--freepbx yes | --ami-user USER --ami-secret SECRET] [--sniff PORTS]
#   sudo ./install.sh upgrade
#   sudo ./install.sh check
#   sudo ./install.sh remove server|agent
#
# Without --listen, server and docker ask from where the page may be opened. If there is no terminal
# to ask in, it answers only on this machine. ADDRESS is one of this machine's, or 0.0.0.0 for all.
# --phone-code yes makes everyone sign in with a code from an authenticator app as well.
# With --freepbx yes the agent's install also sets up the FreePBX on this machine: hep.conf and a
# read-only login in manager_custom.conf, which FreePBX leaves alone. "remove agent" takes both out.
# --sniff reads SIP from the network on these ports, for chan_sip or a Kamailio that must not be
# changed; --sniff no goes back.
# Run it again to change an option; the others keep their value. Data is never removed.
set -eu

BIN=/usr/local/bin/trunkline
CONF=/etc/trunkline
DATA=/var/lib/trunkline
UNITS=/etc/systemd/system
AST=/etc/asterisk
MARK='; Written by Trunkline install.sh'

fail() { echo "install.sh: $*" >&2; exit 1; }
usage() { sed -n '4,11p' "$0" | sed 's/^# *//'; exit 2; }

[ "$(id -u)" = 0 ] || fail "run this with sudo"
[ $# -ge 1 ] || usage
role=$1; shift
[ "$role" = docker ] || command -v systemctl >/dev/null || fail "this needs a Linux system with systemd"

# Every IPv4 address of this machine with its interface, without those of containers.
addresses() {
  if ! command -v ip >/dev/null; then
    hostname -I 2>/dev/null | tr ' ' '\n' | awk '/^[0-9.]+$/ && !/^172\.17\./ { print $1, "INTERFACE" }'
    return
  fi
  ip -4 -o addr show scope global 2>/dev/null |
    awk '$2 !~ /^(docker|br-|veth|virbr|cni|podman)/ { sub("/.*", "", $4); print $4, $2 }'
}
private() {
  case "$1" in
    10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*) ;;
    100.6[4-9].*|100.[7-9][0-9].*|100.1[01][0-9].*|100.12[0-7].*) ;; # VPNs such as Tailscale
    *) return 1 ;;
  esac
}
find_addresses() {
  near='' public='' public_if=''
  while read -r a i; do
    [ -n "$a" ] || continue
    if private "$a"; then near=${near:-$a}; elif [ -z "$public" ]; then public=$a public_if=$i; fi
  done <<LIST
$(addresses)
LIST
}

# ask_listen PORT sets listen, and phone for a public address.
ask_listen() {
  find_addresses
  [ -n "$near$public" ] || return 0
  echo "From where do you want to open Trunkline?"
  n=0 near_n=- public_n=-
  if [ -n "$near" ]; then n=$((n + 1)); near_n=$n; echo "  $n) From my own network, at https://$near:$1"; fi
  if [ -n "$public" ]; then n=$((n + 1)); public_n=$n; echo "  $n) From anywhere on the internet, at https://$public:$1"; fi
  n=$((n + 1)); echo "  $n) Only on this machine. From elsewhere it needs an SSH command that stays open"
  # A public address is never the choice of somebody who only presses Enter.
  [ -n "$near" ] && std=1 || std=$n
  while :; do
    printf 'Choose 1 to %s [%s]: ' "$n" "$std"
    read -r answer || answer=$std
    answer=${answer:-$std}
    case "$answer" in
      "$near_n")
        # Without a public address, all addresses are private ones, and one that changes does no harm.
        if [ -n "$public" ]; then listen=$near; else listen=0.0.0.0; fi
        return ;;
      "$public_n")
        listen=0.0.0.0
        echo
        echo "Anyone on the internet will see the sign-in page, and your call data is behind it."
        printf 'Also ask everyone for a code from an authenticator app when they sign in? [Y/n]: '
        read -r answer || answer=
        case "$answer" in [nN]*) phone=no ;; *) phone=yes ;; esac
        return ;;
      "$n") listen=127.0.0.1; return ;;
    esac
  done
}

# say_address LISTEN PORT server|docker tells how to open the page.
say_address() {
  find_addresses
  case "$1" in
    127.*|localhost|'[::1]')
      echo "Trunkline is running. It answers only on this machine, so nobody can reach it from outside."
      echo "To open it from your own computer, run this there and leave it open:"
      echo "    ssh -L $2:127.0.0.1:$2 ${SUDO_USER:-USER}@${near:-${public:-THIS-SERVER}}"
      echo "Then go to https://localhost:$2"
      echo "To open it without that command, choose an address: sudo ./install.sh $3 --listen ADDRESS" ;;
    ''|0.0.0.0|'[::]')
      echo "Trunkline is running. Open https://${near:-${public:-this-server}}:$2"
      if [ -n "$public" ]; then
        [ -z "$near" ] || echo "or, from the internet, https://$public:$2"
        echo
        echo "WARNING: anyone on the internet can reach the sign-in page. Let in only the addresses you use."
        echo "This rule does it, with yours in place of YOUR-ADDRESS (a rule like this is gone after a restart"
        echo "of the machine unless you save it):"
        if [ "$3" = docker ]; then
          echo "    sudo iptables -I DOCKER-USER -i $public_if -p tcp -m conntrack --ctorigdstport $2 ! -s YOUR-ADDRESS -j DROP"
          echo "ufw does not help here, because Docker opens its ports past it."
        else
          echo "    sudo iptables -I INPUT -i $public_if -p tcp --dport $2 ! -s YOUR-ADDRESS -j DROP"
        fi
        echo "To close it again: sudo ./install.sh $3 --listen 127.0.0.1"
      fi ;;
    *) echo "Trunkline is running. Open https://$1:$2" ;;
  esac
}

asterisk_says() { asterisk -rx "$1" 2>&1 || true; }

# The files belong to FreePBX's user, so they are written in place and keep their owner.
own_like() { chown --reference="$1" "$2"; chmod --reference="$1" "$2"; }
without_login() { [ ! -f "$1" ] || sed "/^$MARK, begin\$/,/^$MARK, end\$/d" "$1"; }

freepbx_check() {
  [ -f /etc/freepbx.conf ] || fail "FreePBX was not found here; leave out --freepbx and follow the steps for Asterisk"
  asterisk_says 'core show version' | grep -q '^Asterisk' || fail "Asterisk does not answer; start it with: fwconsole start"
  grep -q '^#include manager_custom.conf' "$AST/manager.conf" || fail "$AST/manager.conf does not include manager_custom.conf, as FreePBX's own does"
  # Asterisk sends HEP to one place only. Do not take it away from Homer or the like.
  if [ -f "$AST/hep.conf" ]; then
    on=$(sed -n 's/;.*//; s/^[[:space:]]*enabled[[:space:]]*=>*[[:space:]]*//p' "$AST/hep.conf" | tail -1 | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')
    to=$(sed -n 's/;.*//; s/^[[:space:]]*capture_address[[:space:]]*=>*[[:space:]]*//p' "$AST/hep.conf" | tail -1 | tr -d '[:space:]')
    case "$on" in no|false|0|off|n|f) to='' ;; esac
    case "$to" in ''|127.0.0.1:9060) ;; *) fail "Asterisk already sends its SIP to $to (see $AST/hep.conf) and can only send it to one place. Nothing was changed" ;; esac
  fi
  for f in "$AST"/manager*.conf; do
    ! without_login "$f" | grep -q '^[[:space:]]*\[trunkline\]' || fail "$f already has a [trunkline] login. Remove it, or use it with --ami-user and --ami-secret instead of --freepbx"
  done
}

freepbx_setup() {
  if ! grep -qxF "$MARK" "$AST/hep.conf" 2>/dev/null; then
    [ ! -f "$AST/hep.conf" ] || cp -p "$AST/hep.conf" "$AST/hep.conf.before-trunkline"
    printf '%s\n[general]\nenabled = yes\ncapture_address = 127.0.0.1:9060\ncapture_id = 1\nuuid_type = call-id\n' "$MARK" >"$AST/hep.conf"
    own_like "$AST/manager.conf" "$AST/hep.conf"
  fi
  custom="$AST/manager_custom.conf"
  rest=$(without_login "$custom")
  {
    [ -z "$rest" ] || printf '%s\n' "$rest"
    printf '%s, begin\n[trunkline]\nsecret = %s\ndeny = 0.0.0.0/0.0.0.0\npermit = 127.0.0.1/255.255.255.255\nread = agent\nwrite = reporting\n%s, end\n' "$MARK" "$ami_secret" "$MARK"
  } >"$custom"
  own_like "$AST/manager.conf" "$custom"
  asterisk_says 'manager reload' >/dev/null
  asterisk_says 'module reload res_hep.so' >/dev/null
  for m in res_hep res_hep_pjsip res_hep_rtcp; do asterisk_says "module load $m.so" >/dev/null; done
}

freepbx_undo() {
  if grep -qxF "$MARK" "$AST/hep.conf" 2>/dev/null; then
    if [ -f "$AST/hep.conf.before-trunkline" ]; then
      cat "$AST/hep.conf.before-trunkline" >"$AST/hep.conf"
      rm "$AST/hep.conf.before-trunkline"
    else
      printf '[general]\nenabled = no\n' >"$AST/hep.conf"
    fi
    asterisk_says 'module reload res_hep.so' >/dev/null
    echo "Asterisk no longer sends its SIP to the agent."
  fi
  if grep -qxF "$MARK, begin" "$AST/manager_custom.conf" 2>/dev/null; then
    rest=$(without_login "$AST/manager_custom.conf")
    if [ -n "$rest" ]; then printf '%s\n' "$rest"; fi >"$AST/manager_custom.conf"
    asterisk_says 'manager reload' >/dev/null
    echo "The [trunkline] login is gone from $AST/manager_custom.conf."
  fi
}

if [ "$role" = remove ]; then
  case "${1:-}" in server) unit=trunkline ;; agent) unit=trunkline-agent ;; *) usage ;; esac
  systemctl disable --now "$unit" || true
  rm -f "$UNITS/$unit.service"
  systemctl daemon-reload
  [ "$1" = server ] || freepbx_undo
  echo "Removed the $1 service. Settings in $CONF and data in $DATA are kept."
  exit 0
fi

here="$(cd "$(dirname "$0")" && pwd)"
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) fail "there is no build for $(uname -m); a Raspberry Pi needs a 64-bit system" ;;
esac
src="$here/bin/trunkline-linux-$arch"
# In a copy of the repository, Docker builds the program itself.
[ -f "$src" ] || [ "$role" = docker ] || fail "$src is missing; copy the whole folder"
[ ! -f "$src" ] || "$src" >/dev/null 2>&1 || [ $? = 2 ] || fail "$src does not run on this machine"

if [ "$role" = check ]; then exec "$src" check; fi
if [ "$role" = upgrade ]; then
  found=''
  for r in server agent; do
    [ "$r" = server ] && u=trunkline || u=trunkline-agent
    if [ -f "$UNITS/$u.service" ]; then found=1; TRUNKLINE_ASK=no "$here/install.sh" "$r"; fi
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

listen='' port='' cert='' certkey='' server='' key='' pin='' ami_user='' ami_secret='' sniff='' freepbx='' phone=''
bare=$#
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || fail "$1 needs a value"
  case "$1" in
    --listen) listen=$2 ;;
    --port) port=$2 ;;
    --cert) cert=$2 ;;
    --phone-code) case "$2" in yes|no) phone=$2 ;; *) fail "--phone-code is yes or no" ;; esac ;;
    --cert-key) certkey=$2 ;;
    --server) server=$2 ;;
    --key) key=$2 ;;
    --pin) pin=$2 ;;
    --ami-user) ami_user=$2 ;;
    --ami-secret) ami_secret=$2 ;;
    --sniff) sniff=$2 ;; # "no" turns it off again
    --freepbx) [ "$2" = yes ] || fail "use --freepbx yes, or leave it out"; freepbx=1 ;;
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
  # Ask at the first install, and when somebody runs this without options to change a private one.
  if [ -z "$listen$pinned" ] && [ -t 0 ] && [ -t 1 ] && [ "${TRUNKLINE_ASK:-}" != no ]; then
    case "$was" in '') ask_listen "$port" ;; 127.*|localhost:*) [ "$bare" -gt 0 ] || ask_listen "$port" ;; esac
  fi
  if [ -z "$phone" ] && grep -q '^ExecStart=.* -require-phone-code ' "$UNITS/trunkline.service" 2>/dev/null; then phone=yes; fi
  code=''
  [ "$phone" != yes ] || code=' -require-phone-code'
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
ExecStart=$BIN server -http $addr $tls$code -db $DATA/trunkline.db \$TRUNKLINE_OPTIONS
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
  echo
  say_address "${real%:*}" "${real##*:}" server
  if [ -n "$first" ]; then
    echo "Sign in as  admin  with password  $first"
    echo "Change it under Settings. It is not shown again."
  fi
  if [ "$tls" = -self-signed ]; then
    echo "Your browser warns about the certificate once, because this server made it itself."
  fi
  ;;
docker)
  docker compose version >/dev/null 2>&1 || fail "Docker with its compose plugin is needed"
  [ -f "$here/compose.yaml" ] || fail "compose.yaml is missing; copy the whole folder"
  [ -z "$cert$certkey" ] || fail "for your own certificate in Docker, see docs/DOCKER.md"
  cd "$here"
  touch .env
  chmod 0600 .env
  env_old() { sed -n "s/^$1=//p" .env | tail -1; }
  env_set() { t=$(grep -v "^$1=" .env || true); { [ -z "$t" ] || printf '%s\n' "$t"; printf '%s=%s\n' "$1" "$2"; } >.env; }
  was=$(env_old TRUNKLINE_LISTEN)
  port=${port:-$(env_old TRUNKLINE_PORT)} port=${port:-8443}
  case "$port" in *[!0-9]*) fail "--port must be a number" ;; esac
  if [ -z "$listen" ] && [ -t 0 ] && [ -t 1 ]; then
    case "$was" in '') ask_listen "$port" ;; 127.*|localhost) [ "$bare" -gt 0 ] || ask_listen "$port" ;; esac
  fi
  listen=${listen:-${was:-127.0.0.1}}
  env_set TRUNKLINE_LISTEN "$listen"
  env_set TRUNKLINE_PORT "$port"
  if [ -n "$phone" ]; then
    opts=$(env_old TRUNKLINE_OPTIONS | sed 's/ *-require-phone-code//')
    [ "$phone" = no ] || opts="${opts:+$opts }-require-phone-code"
    env_set TRUNKLINE_OPTIONS "$opts"
  fi
  docker compose up -d || fail "Docker could not start it; see the message above"
  sleep 3
  first=$(docker compose logs --no-log-prefix trunkline 2>/dev/null | sed -n 's/.*with password  //p' | tail -1)
  echo
  say_address "$listen" "$port" docker
  if [ -n "$first" ]; then
    echo "The first start gave the user  admin  the password  $first"
    echo "Change it under Settings. It stays in Docker's log until the container is made again."
  fi
  echo "Your browser warns about the certificate once, because this server made it itself."
  ;;
agent)
  # The fingerprint belongs to one address. A new address or a full new command
  # comes with its own, or with none when a proxy there has its own certificate.
  oldserver=$(old trunkline-agent -server)
  if [ -z "$pin$key" ] && [ "${server:-$oldserver}" = "$oldserver" ]; then pin=$(old trunkline-agent -pin); fi
  given=$ami_user$ami_secret
  server=${server:-$oldserver} sniff=${sniff:-$(old trunkline-agent -sniff)}
  [ "$sniff" != no ] || sniff=''
  key=${key:-$(oldkey TRUNKLINE_KEY)} ami_user=${ami_user:-$(oldkey AMI_USER)} ami_secret=${ami_secret:-$(oldkey AMI_SECRET)}
  [ -n "$server" ] && [ -n "$key" ] || fail "--server and --key are needed; copy the command from Servers, Connection steps"
  [ -z "$ami_user$ami_secret" ] || { [ -n "$ami_user" ] && [ -n "$ami_secret" ]; } || fail "--ami-user and --ami-secret go together"
  if [ -n "$freepbx" ]; then
    [ -z "$given" ] || fail "--freepbx makes the manager login itself; leave out --ami-user and --ami-secret"
    [ -z "$sniff" ] || fail "--freepbx and --sniff do not go together; with --sniff, FreePBX needs no change for SIP"
    freepbx_check
    # Keep the login of an earlier run, so that running this again changes nothing.
    if [ "$ami_user" != trunkline ] || ! grep -qxF "secret = $ami_secret" "$AST/manager_custom.conf" 2>/dev/null; then
      ami_user=trunkline ami_secret=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
    fi
    freepbx_setup
  fi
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
