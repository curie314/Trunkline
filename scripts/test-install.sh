#!/bin/sh
# Tests install.sh with real systemd: a new install, options, the agent, and an upgrade from 1.0.0.
# It installs services on this machine, so run it only on a throwaway one. CI does.
set -eu
[ "${CI:-}" = true ] || { echo "only for a throwaway machine; set CI=true to run it anyway" >&2; exit 2; }
here="$(cd "$(dirname "$0")/.." && pwd)"
new="$here/release/trunkline"
old=$(mktemp -d)

step() { printf '\n== %s\n' "$*"; }
die() { echo "FAILED: $*" >&2; sudo journalctl -u trunkline -u trunkline-agent -n 40 --no-pager; exit 1; }
page() { curl -sk -o /dev/null -m 10 -w '%{http_code}' "https://$1:$2/" || true; }
answers() { [ "$(page "$1" "$2")" = 200 ] || die "no page at $1:$2"; }
closed() { [ "$(page "$1" "$2")" = 000 ] || die "$1:$2 should be closed"; }
running() { systemctl is-active --quiet "$1" || die "$1 is not running"; }
ip=$(hostname -I | cut -d' ' -f1)

step "1.0.0, as somebody has it today"
curl -fsSL https://github.com/curie314/Trunkline/releases/download/v1.0.0/trunkline.tar.gz | tar xz -C "$old"
sudo "$old/trunkline/install.sh" server >/dev/null
answers 127.0.0.1 8443; closed "$ip" 8443

step "upgrade keeps it private, and keeps the data"
before=$(sudo sha256sum /var/lib/trunkline/tls-cert.pem)
sudo "$new/install.sh" upgrade
running trunkline; answers 127.0.0.1 8443; closed "$ip" 8443
[ "$before" = "$(sudo sha256sum /var/lib/trunkline/tls-cert.pem)" ] || die "the certificate changed"

step "one address of the network"
sudo "$new/install.sh" server --listen "$ip"
answers "$ip" 8443; answers 127.0.0.1 8443

step "every address, with a phone code"
sudo "$new/install.sh" server --listen 0.0.0.0 --phone-code yes
answers "$ip" 8443
sudo "$new/install.sh" upgrade >/dev/null
systemctl cat trunkline | grep -q -- '-require-phone-code' || die "the upgrade lost the phone code"
answers "$ip" 8443

step "the agent starts under systemd"
# The key is made up and there is no Asterisk, so only the service itself is looked at.
sudo "$new/install.sh" agent --server https://127.0.0.1:8443 --key test || true
sleep 3
running trunkline-agent

step "a restart of the services, as after a reboot"
sudo systemctl restart trunkline trunkline-agent
sleep 3
running trunkline; running trunkline-agent; answers 127.0.0.1 8443
[ "$(systemctl is-enabled trunkline)" = enabled ] || die "it would not start after a reboot"

step "remove, then a new install"
sudo "$new/install.sh" remove agent
sudo "$new/install.sh" remove server
closed 127.0.0.1 8443
sudo rm -rf /var/lib/trunkline /etc/trunkline
sudo "$new/install.sh" server </dev/null | tee "$old/out"
grep -q 'Sign in as' "$old/out" || die "no password was printed"
answers 127.0.0.1 8443; closed "$ip" 8443
sudo "$new/install.sh" check
sudo "$new/install.sh" remove server

step "Docker"
sudo "$new/install.sh" docker --listen "$ip" --port 9443
answers "$ip" 9443; closed 127.0.0.1 9443
(cd "$new" && sudo docker compose down -v)
echo; echo "All install tests passed."
