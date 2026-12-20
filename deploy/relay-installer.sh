#!/usr/bin/env bash
# Advanced Time Relay — Linux installer (one file for x86-64, ARM64 and 32-bit ARM).
#
#   sudo ./advanced-time-relay-<ver>.run
#
# Guided: asks for the time server, a name for this relay and an admin (or
# installer) login, waits until you approve it on the server, then makes it
# the relay: it keeps this machine's clock with its key and serves plain time
# (NTP, port 123) to printers, clocks and other devices on its local network.
# Run it again later to update.
set -euo pipefail
[ "$(id -u)" -eq 0 ] || { echo "run with sudo:  sudo $0 $*"; exit 1; }

case "$(uname -m)" in
  x86_64|amd64)        GOARCH=amd64; NAME="64-bit PC (x86-64)" ;;
  aarch64|arm64)       GOARCH=arm64; NAME="64-bit ARM" ;;
  armv7l|armv6l|armhf) GOARCH=arm;   NAME="32-bit ARM" ;;
  *) echo "Sorry, this processor ($(uname -m)) isn't supported."; exit 1 ;;
esac
command -v systemctl >/dev/null || { echo "The relay needs a Linux with systemd (Ubuntu, Debian, Raspberry Pi OS…)."; exit 1; }
echo "Advanced Time Relay installer — this machine: $NAME"

if [ -f /etc/systemd/system/advntp-client.service ]; then
  echo
  echo "Advanced Time Client is installed on this machine. A machine is either a client or a relay."
  echo "Remove the client first:  sudo advntp-client uninstall-service"
  exit 1
fi

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
LINE=$(awk '/^__PAYLOAD_BELOW__$/{print NR + 1; exit 0}' "$0")
tail -n +"$LINE" "$0" | tar -xz -C "$TMP"

install -m 0755 "$TMP/advntp-relay-linux-$GOARCH" /usr/local/bin/advntp-relay
echo "Installed /usr/local/bin/advntp-relay ($(advntp-relay version))."
CFG=/etc/advntp/client.json

# Already set up (re-running the installer to update): just restart it.
if systemctl is-active --quiet advntp-relay 2>/dev/null; then
  systemctl restart advntp-relay
  echo "This relay is already registered and serving time; it was restarted with the new version."
  exit 0
fi

ask() { local a; read -r -p "$1" a </dev/tty; echo "$a"; }
if [ -f "$CFG" ] && grep -q '"key"' "$CFG"; then
  echo "This machine is already registered."
else
  echo
  echo "Let's register this relay with your time server."
  SERVER=""
  while [ -z "$SERVER" ]; do SERVER="$(ask "Time server address (IP or name): ")"; done
  DEFNAME="$(hostname)-relay"
  DEVNAME="$(ask "Name for this relay [$DEFNAME]: ")"; DEVNAME="${DEVNAME:-$DEFNAME}"
  echo
  until advntp-relay register -config "$CFG" -server "$SERVER" -name "$DEVNAME" </dev/tty; do
    echo
    [ "$(ask "That didn't work. Try again? [Y/n]: ")" = n ] && {
      echo "You can register later with:  sudo advntp-relay register -config $CFG -server $SERVER"
      exit 1; }
    S2="$(ask "Time server address [$SERVER]: ")"; SERVER="${S2:-$SERVER}"
  done
fi

echo
echo "Setting up the relay: it takes over this machine's clock (other time services are"
echo "switched off) and answers time requests from devices on its local network:"
ip -o -4 addr show scope global 2>/dev/null | awk '{print "   " $4 "  (" $2 ")"}' || true
advntp-relay install-service -config "$CFG"
echo
echo "Done. Point your printers, clocks and other devices at this machine's address for NTP"
echo "(port 123). It shows on the server's Dashboard as a relay, with how many devices it serves."
exit 0
__PAYLOAD_BELOW__
