#!/usr/bin/env bash
# Advanced Time Client — Linux installer (one file for x86-64, ARM64 and 32-bit ARM).
#
#   sudo ./advntp-<ver>-linux.run   asks everything it needs:
#     desktop app or headless, then (headless) the time server, a device name and
#     the admin login, waits for approval and makes it the system time client.
#   --desktop / --headless          skip the first question
#
# It picks the build that matches this machine's processor.
set -euo pipefail
MODE=""
for a in "$@"; do
  case "$a" in
    --desktop) MODE=desktop ;;
    --headless) MODE=headless ;;
    -h|--help) sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $a"; exit 2 ;;
  esac
done
[ "$(id -u)" -eq 0 ] || { echo "run with sudo:  sudo $0 $*"; exit 1; }

case "$(uname -m)" in
  x86_64|amd64)   GOARCH=amd64; DEB=amd64; NAME="64-bit PC (x86-64)" ;;
  aarch64|arm64)  GOARCH=arm64; DEB=arm64; NAME="64-bit ARM" ;;
  armv7l|armv6l|armhf) GOARCH=arm; DEB=""; NAME="32-bit ARM" ;;
  *) echo "Sorry, this processor ($(uname -m)) isn't supported."; exit 1 ;;
esac
echo "Advanced Time Client installer — this machine: $NAME"

if [ -z "$MODE" ]; then
  if [ -n "$DEB" ] && command -v apt-get >/dev/null; then
    DEF=1; [ -n "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] || DEF=2
    echo "  1) Desktop app (window with clock, registration pop-up)"
    echo "  2) Headless (command line only — servers, Raspberry Pi without a screen)"
    read -r -p "Choose 1 or 2 [$DEF]: " c </dev/tty
    [ "${c:-$DEF}" = 2 ] && MODE=headless || MODE=desktop
  else
    MODE=headless
  fi
fi

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
LINE=$(awk '/^__PAYLOAD_BELOW__$/{print NR + 1; exit 0}' "$0")
tail -n +"$LINE" "$0" | tar -xz -C "$TMP"

if [ "$MODE" = desktop ]; then
  [ -n "$DEB" ] || { echo "The desktop app needs a 64-bit system; use --headless on 32-bit ARM."; exit 1; }
  command -v apt-get >/dev/null || { echo "The desktop app installs as a .deb (Debian/Ubuntu family). Use --headless here."; exit 1; }
  echo "Installing the desktop app ($DEB)…"
  cp "$TMP/advntp-desktop-$DEB.deb" /tmp/advntp-desktop.deb
  apt-get install -y /tmp/advntp-desktop.deb
  rm -f /tmp/advntp-desktop.deb
  echo
  echo "Done. Open 'Advanced Time Client' from your applications menu and register this computer."
  echo "After the registration is successful you can make it the system time client from the app."
else
  install -m 0755 "$TMP/advntp-client-linux-$GOARCH" /usr/local/bin/advntp-client
  echo "Installed /usr/local/bin/advntp-client ($(advntp-client version))."
  CFG=/etc/advntp/client.json

  # Already set up (re-running the installer to update): just restart it.
  if systemctl is-active --quiet advntp-client 2>/dev/null; then
    systemctl restart advntp-client
    echo "This machine is already registered and keeping time; the service was restarted with the new version."
    exit 0
  fi

  ask() { local a; read -r -p "$1" a </dev/tty; echo "$a"; }
  if [ -f "$CFG" ] && grep -q '"key"' "$CFG"; then
    echo "This machine is already registered."
  else
    echo
    echo "Let's register this machine with your time server."
    SERVER=""
    while [ -z "$SERVER" ]; do SERVER="$(ask "Time server address (IP or name): ")"; done
    DEFNAME="$(hostname)"
    DEVNAME="$(ask "Name for this machine [$DEFNAME]: ")"; DEVNAME="${DEVNAME:-$DEFNAME}"
    echo
    until advntp-client register -server "$SERVER" -name "$DEVNAME" </dev/tty; do
      echo
      [ "$(ask "That didn't work. Try again? [Y/n]: ")" = n ] && {
        echo "You can register later with:  sudo advntp-client register -server $SERVER"
        exit 1; }
      S2="$(ask "Time server address [$SERVER]: ")"; SERVER="${S2:-$SERVER}"
    done
  fi

  echo
  a="$(ask "Make this machine's clock follow the time server (replaces timesyncd/chrony)? [Y/n]: ")"
  if [ "${a,,}" = n ] || [ "${a,,}" = no ]; then
    echo "Skipped. To do it later:  sudo advntp-client install-service"
  else
    advntp-client install-service
    echo
    echo "Done. This machine now gets its time from the server and starts it at boot."
    echo "Check it any time with:  sudo advntp-client query"
  fi
fi
exit 0
__PAYLOAD_BELOW__
