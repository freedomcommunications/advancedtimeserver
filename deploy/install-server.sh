#!/usr/bin/env bash
# Advanced Time Server — server installer for Ubuntu / Debian (amd64, arm64, armhf).
# One command sets up everything the server needs. Time source (GPS or
# internet) is chosen afterwards on the web admin page.
#
# From a git clone (from GitHub) it builds from source, and
# afterwards  sudo advntp-update  pulls the latest commits and upgrades.
#
#   sudo ./install.sh                  install or upgrade
#   sudo ./install.sh --update         git pull + rebuild + restart (same as: sudo advntp-update)
#   sudo ./install.sh --check          show whether new commits are waiting
#   sudo ./install.sh --yes            no questions (random admin password is printed)
#   sudo ./install.sh --web-port 9443  use another port for the web page
#   sudo ./install.sh --uninstall      remove the service (keeps /var/lib/advntp)
#   sudo ./install.sh --uninstall --purge   also delete all data, keys and clients
#
# Everything it does is logged to /var/log/advntp-install.log
set -euo pipefail

WEB_PORT=8443
NTP_PORT=123
ASSUME_YES=0
MODE=install
PURGE=0

DATA=/var/lib/advntp
BIN=/usr/local/bin/advntpd
UNIT=/etc/systemd/system/advntpd.service
UPDATER=/usr/local/bin/advntp-update
WEBUPD_PATH=/etc/systemd/system/advntp-updater.path
WEBUPD_SVC=/etc/systemd/system/advntp-updater.service
GPS_PATH=/etc/systemd/system/advntp-gps.path
GPS_SVC=/etc/systemd/system/advntp-gps.service
CHANGES=/var/lib/advntp-installer-changes   # what we changed, so uninstall can undo it (root-only)
OLD_CHANGES="$DATA/.installer-changes"       # where older installers kept it (service user's folder)
LOG=/var/log/advntp-install.log

# ---------- output helpers ----------
if [ -t 1 ]; then B=$'\e[1m'; G=$'\e[32m'; Y=$'\e[33m'; R=$'\e[31m'; C=$'\e[36m'; N=$'\e[0m'; else B='' G='' Y='' R='' C='' N=''; fi
step() { echo "${C}==>${N} ${B}$*${N}"; echo "==> $*" >>"$LOG"; }
ok()   { echo "    ${G}✓${N} $*"; echo "    ok: $*" >>"$LOG"; }
warn() { echo "    ${Y}!${N} $*"; echo "    warn: $*" >>"$LOG"; }
die()  { echo "${R}error:${N} $*" >&2; echo "error: $*" >>"$LOG"; exit 1; }
run()  { echo "    \$ $*" >>"$LOG"; "$@" >>"$LOG" 2>&1; }
# Move the change list out of the service user's folder (older installers
# kept it there); only plain lines we write ourselves are carried over.
migrate_changes() {
  if [ -f "$OLD_CHANGES" ] && [ ! -L "$OLD_CHANGES" ]; then
    grep -xE 'chrony-port0|ufw-enabled|disabled:[A-Za-z0-9@._-]+|ufw-rules:[0-9]+,[0-9]+' "$OLD_CHANGES" >>"$CHANGES" 2>/dev/null || true
  fi
  rm -f "$OLD_CHANGES"
  [ -f "$CHANGES" ] && chmod 600 "$CHANGES"
  return 0
}
note_change() { grep -qxF "$1" "$CHANGES" 2>/dev/null || { echo "$1" >>"$CHANGES"; chmod 600 "$CHANGES"; }; }
ask_yn() { # ask_yn "question" default(Y/N)
  if [ "$INTERACTIVE" -ne 1 ]; then [ "$2" = Y ]; return; fi
  local a; read -r -p "    $1 [$( [ "$2" = Y ] && echo Y/n || echo y/N )]: " a
  a="${a:-$2}"; [[ "$a" =~ ^[Yy] ]]
}

usage() { sed -n '2,16p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0; }

while [ $# -gt 0 ]; do
  case "$1" in
    --yes|-y) ASSUME_YES=1 ;;
    --web-port) WEB_PORT="${2:?}"; shift ;;
    --ntp-port) NTP_PORT="${2:?}"; shift ;;
    --uninstall) MODE=uninstall ;;
    --update) MODE=update ;;
    --check) MODE=check ;;
    --purge) PURGE=1 ;;
    -h|--help) usage ;;
    *) die "unknown option: $1 (see --help)" ;;
  esac
  shift
done

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Running from a git checkout? (repo root holds go.mod + cmd/advntpd)
REPO=""
if [ -f "$HERE/../go.mod" ] && [ -d "$HERE/../cmd/advntpd" ]; then REPO="$(cd "$HERE/.." && pwd)"; fi
SELF="$HERE/$(basename "${BASH_SOURCE[0]}")"

[ "$(id -u)" -eq 0 ] || die "run with sudo:  sudo $0"
mkdir -p "$(dirname "$LOG")"; : >"$LOG" 2>/dev/null || LOG=/dev/null
command -v apt-get >/dev/null || die "this installer supports Ubuntu/Debian (apt) only"
command -v systemctl >/dev/null || die "systemd is required"
INTERACTIVE=0
if [ -t 0 ] && [ "$ASSUME_YES" -eq 0 ]; then INTERACTIVE=1; fi

# ---------- git helpers (git runs as the repo's owner, not root) ----------
repo_owner() { stat -c %U "$REPO"; }
git_repo() {
  local o; o="$(repo_owner)"
  if [ "$o" = root ]; then git -C "$REPO" "$@"; else sudo -u "$o" -H git -C "$REPO" "$@"; fi
}
repo_version() { git_repo describe --tags --always --dirty 2>/dev/null || echo dev; }

check_updates() {
  [ -n "$REPO" ] || die "not a git checkout — updates need the repo (git clone it from GitHub)"
  step "Checking $(git_repo remote get-url origin 2>/dev/null || echo origin) for updates"
  git_repo fetch --quiet --tags origin || die "git fetch failed (network / credentials?)"
  local br behind
  br="$(git_repo rev-parse --abbrev-ref HEAD)"
  behind="$(git_repo rev-list --count "HEAD..origin/$br" 2>/dev/null || echo 0)"
  echo "    running: $("$BIN" version 2>/dev/null | awk '{print $2}' || echo none)   checkout: $(repo_version)   branch: $br"
  if [ "$behind" -gt 0 ]; then
    ok "$behind new commit(s) available — run: sudo advntp-update"
    git_repo log --oneline "HEAD..origin/$br" | sed 's/^/      /'
  else
    ok "up to date"
  fi
}

if [ "$MODE" = check ]; then check_updates; exit 0; fi

if [ "$MODE" = update ]; then
  [ -n "$REPO" ] || die "not a git checkout — clone the repo from GitHub and run its install.sh"
  [ -f "$BIN" ] || die "Advanced Time Server is not installed yet — run: sudo $REPO/install.sh"
  if [ -n "$(git_repo status --porcelain --untracked-files=no)" ]; then
    die "the checkout in $REPO has local changes — commit or 'git stash' them first"
  fi
  OLD="$(git_repo rev-parse --short HEAD)"
  step "Pulling updates into $REPO"
  git_repo fetch --tags origin || die "git fetch failed (network / GitHub login)"
  BR="$(git_repo symbolic-ref -q --short HEAD || echo main)"
  if git_repo merge-base --is-ancestor HEAD "origin/$BR" 2>/dev/null; then
    git_repo merge --ff-only "origin/$BR" || die "git merge failed"
  else
    # the project moved to a new repo with its own history: take that one
    warn "this checkout doesn't share history with $(git_repo remote get-url origin) — switching to it"
    git_repo checkout -B "$BR" "origin/$BR" || die "couldn't switch to origin/$BR"
  fi
  NEW="$(git_repo rev-parse --short HEAD)"
  if [ "$OLD" = "$NEW" ]; then
    ok "already up to date ($(repo_version)) — reinstalling anyway"
  else
    ok "$OLD → $NEW"
    git_repo log --oneline "$OLD..$NEW" | sed 's/^/      /'
  fi
  # run the freshly pulled installer as a non-interactive upgrade
  exec "$REPO/deploy/install-server.sh" --yes
fi

# ======================================================================
uninstall() {
  step "Removing Advanced Time Server server"
  run systemctl disable --now advntpd || true
  run systemctl disable --now advntp-updater.path || true
  run systemctl disable --now advntp-gps.path || true
  rm -f "$UNIT" "$BIN" "$BIN.prev" "$UPDATER" "$WEBUPD_PATH" "$WEBUPD_SVC" "$GPS_PATH" "$GPS_SVC" /etc/modules-load.d/advntp-gps.conf
  run systemctl daemon-reload || true
  ok "service and program removed"
  migrate_changes
  if [ -f "$CHANGES" ]; then
    while read -r c; do
      case "$c" in
        disabled:*) [[ "${c#disabled:}" =~ ^[A-Za-z0-9@._-]+$ ]] || continue ;;
        ufw-rules:*) [[ "${c#ufw-rules:}" =~ ^[0-9]+,[0-9]+$ ]] || continue ;;
      esac
      case "$c" in
        chrony-port0)
          sed -i '/^# advntp: client-only$/d;/^port 0$/d' /etc/chrony/chrony.conf 2>/dev/null || true
          run systemctl restart chrony || true; ok "chrony serves on port 123 again" ;;
        disabled:*)
          s="${c#disabled:}"; run systemctl enable --now "$s" || true; ok "re-enabled $s" ;;
        ufw-rules:*)
          p="${c#ufw-rules:}"
          run ufw delete allow "${p%,*}/udp" || true; run ufw delete allow "${p#*,}/tcp" || true
          ok "firewall rules for advntp removed (firewall itself left on)" ;;
      esac
    done <"$CHANGES"
    rm -f "$CHANGES"
  fi
  if [ "$PURGE" -eq 1 ]; then
    rm -rf "$DATA"; userdel advntp 2>/dev/null || true; ok "all data deleted"
  else
    echo "    data kept in $DATA (use --uninstall --purge to delete it)"
  fi
  exit 0
}
if [ "$MODE" = uninstall ]; then uninstall; fi
migrate_changes

# ======================================================================
echo "${B}Advanced Time Server — server installer${N}   (log: $LOG)"

# ---------- 1. this machine ----------
step "Checking this machine"
case "$(dpkg --print-architecture)" in
  amd64) ARCH=amd64 ;;
  arm64) ARCH=arm64 ;;
  armhf|armel) ARCH=arm ;;
  *) die "unsupported CPU architecture: $(dpkg --print-architecture)" ;;
esac
SRC_BIN=""
if [ -z "$REPO" ]; then
  for c in "$HERE/bin/advntpd-linux-$ARCH" "$HERE/advntpd-linux-$ARCH"; do
    if [ -f "$c" ]; then SRC_BIN="$c"; break; fi
  done
  [ -n "$SRC_BIN" ] || die "advntpd-linux-$ARCH not found next to the installer (expected in ./bin/)"
fi
# shellcheck disable=SC1091
. /etc/os-release 2>/dev/null || true
ok "${PRETTY_NAME:-Linux}, $ARCH"
if [ -n "$REPO" ]; then ok "installing from git checkout $REPO ($(repo_version))"; fi
UPGRADE=0; [ -f "$BIN" ] && UPGRADE=1

# ---------- 2. dependencies ----------
step "Installing dependencies"
# gpsd + tools: needed only if you pick GPS in the admin page, installed so it just works.
# A USB GPS is detected automatically when plugged in (gpsd USB hotplug).
PKGS=(ca-certificates iproute2 ufw gpsd gpsd-clients pps-tools)
if [ -n "$REPO" ]; then PKGS+=(git curl python3); fi   # to build from source
export DEBIAN_FRONTEND=noninteractive
echo "    (this can take a minute)"
run apt-get update || warn "apt-get update failed (offline?) — using cached package lists"
run apt-get install -y --no-install-recommends "${PKGS[@]}" || die "package install failed — see $LOG"
ok "${PKGS[*]}"
# Extra GPS tools where this Ubuntu has them (gpsmon/cgps/ubxtool live here on newer releases).
for p in gpsd-tools setserial; do
  if apt-cache show "$p" >/dev/null 2>&1; then run apt-get install -y --no-install-recommends "$p" || warn "couldn't install $p"; fi
done
# gpsd settings: read the GPS even when nobody is connected (-n, so the time is
# ready at once) and find USB receivers when plugged in. The receiver itself
# is picked on the Dashboard (GPS card); an existing DEVICES line is kept.
GPSD_DEF=/etc/default/gpsd
[ -f "$GPSD_DEF" ] || printf 'START_DAEMON="true"\nUSBAUTO="true"\nDEVICES=""\nGPSD_OPTIONS="-n"\n' >"$GPSD_DEF"
gpsd_set() { # KEY value: add or replace KEY="value"
  if grep -q "^$1=" "$GPSD_DEF"; then sed -i "s|^$1=.*|$1=\"$2\"|" "$GPSD_DEF"; else echo "$1=\"$2\"" >>"$GPSD_DEF"; fi
}
gpsd_set START_DAEMON true
grep -q '^USBAUTO=' "$GPSD_DEF" || gpsd_set USBAUTO true
grep -q '^DEVICES=' "$GPSD_DEF" || gpsd_set DEVICES ""
OPTS="$(grep '^GPSD_OPTIONS=' "$GPSD_DEF" | head -1 | cut -d= -f2- | tr -d "\"'")"
case " $OPTS " in *" -n "*) ;; *) gpsd_set GPSD_OPTIONS "$(echo "$OPTS -n" | sed 's/^ *//')" ;; esac
# PPS (pulse-per-second) from a GPS on a serial port's DCD pin needs pps_ldisc.
echo pps_ldisc >/etc/modules-load.d/advntp-gps.conf
run modprobe pps_ldisc || true
run systemctl enable gpsd.socket || true
run systemctl restart gpsd.socket gpsd || true
ok "gpsd running (GPS is switched on later in Admin → Time Source)"

# ---------- 2b. build from source (git checkout only) ----------
GO_MIN=24   # go.mod needs Go 1.24+
go_ok() { local v; v="$("$1" env GOVERSION 2>/dev/null)" || return 1; v="${v#go1.}"; [ "${v%%.*}" -ge "$GO_MIN" ] 2>/dev/null; }
ensure_go() {
  local g
  for g in /usr/local/go/bin/go "$(command -v go 2>/dev/null || true)"; do
    if [ -n "$g" ] && [ -x "$g" ] && go_ok "$g"; then GO="$g"; return; fi
  done
  local ga meta file sum tmp
  case "$ARCH" in amd64) ga=amd64 ;; arm64) ga=arm64 ;; *) ga=armv6l ;; esac
  echo "    downloading Go (official release from go.dev)…"
  meta="$(curl -fsSL 'https://go.dev/dl/?mode=json')" || die "cannot reach go.dev to download Go"
  read -r file sum < <(printf '%s' "$meta" | python3 -c '
import json, sys
for r in json.load(sys.stdin):
    if not r.get("stable"): continue
    for f in r["files"]:
        if f["os"] == "linux" and f["arch"] == sys.argv[1] and f["kind"] == "archive":
            print(f["filename"], f["sha256"]); sys.exit()
' "$ga")
  [ -n "${file:-}" ] || die "could not find a Go download for linux/$ga"
  tmp="$(mktemp -d)"
  curl -fsSL "https://go.dev/dl/$file" -o "$tmp/$file" || die "Go download failed"
  echo "$sum  $tmp/$file" | sha256sum -c --quiet - || die "Go download checksum mismatch"
  rm -rf /usr/local/go && tar -C /usr/local -xzf "$tmp/$file" && rm -rf "$tmp"
  GO=/usr/local/go/bin/go
  ok "installed $("$GO" env GOVERSION) in /usr/local/go"
}
if [ -n "$REPO" ]; then
  step "Building advntpd from source"
  ensure_go
  BUILD_VER="$(repo_version)"
  BUILD_DIR="$(mktemp -d)"
  mkdir -p /var/cache/advntp-build
  if ( cd "$REPO" && CGO_ENABLED=0 GOFLAGS=-buildvcs=false GOTOOLCHAIN=local \
       GOCACHE=/var/cache/advntp-build/cache GOPATH=/var/cache/advntp-build/gopath \
       "$GO" build -trimpath -ldflags "-s -w -X main.version=$BUILD_VER" \
       -o "$BUILD_DIR/advntpd" ./cmd/advntpd ) >>"$LOG" 2>&1; then
    SRC_BIN="$BUILD_DIR/advntpd"
    ok "built $BUILD_VER with $("$GO" env GOVERSION)"
  else
    die "build failed — see $LOG"
  fi
fi

# ---------- 2c. migrate from the old name (ntpauth, v0.2.x) ----------
OLD=ntpauth
if [ -f "/etc/systemd/system/${OLD}d.service" ] || [ -d "/var/lib/$OLD" ]; then
  step "Moving your old '$OLD' server over to the new name"
  run systemctl disable --now "${OLD}d" || true
  rm -f "/etc/systemd/system/${OLD}d.service" "/usr/local/bin/${OLD}d" "/usr/local/bin/${OLD}-update"
  run systemctl daemon-reload || true
  if [ -d "/var/lib/$OLD" ] && [ ! -f "$DATA/state.json" ]; then
    rm -rf "$DATA" && mv "/var/lib/$OLD" "$DATA"
    ok "clients, keys, settings, admin login and certificate kept (now in $DATA)"
  fi
  if [ -f /etc/chrony/chrony.conf ]; then sed -i "s/^# $OLD: client-only\$/# advntp: client-only/" /etc/chrony/chrony.conf; fi
  rm -rf "/var/cache/$OLD-build"
  userdel "$OLD" 2>/dev/null || true
  UPGRADE=1
  ok "old $OLD service removed"
fi

# ---------- 3. conflicts on port 123 ----------
step "Clearing anything else that serves NTP"
for s in ntp ntpsec openntpd; do
  if systemctl is-enabled "$s" >/dev/null 2>&1 || systemctl is-active "$s" >/dev/null 2>&1; then
    run systemctl disable --now "$s" || true
    note_change "disabled:$s"; ok "stopped $s (it used port 123)"
  fi
done
if [ -f /etc/chrony/chrony.conf ] && ! grep -q '^port 0' /etc/chrony/chrony.conf; then
  # chrony stays as this machine's own clock sync, it just stops serving on 123.
  printf '\n# advntp: client-only\nport 0\n' >>/etc/chrony/chrony.conf
  run systemctl restart chrony || true
  note_change chrony-port0
  ok "chrony switched to client-only (still keeps this server's own clock)"
fi
if ! systemctl is-active --quiet advntpd && ss -lun 2>/dev/null | grep -q ":$NTP_PORT "; then
  warn "something still listens on UDP $NTP_PORT: $(ss -lunp 2>/dev/null | grep ":$NTP_PORT " | head -1)"
else
  ok "UDP $NTP_PORT is free for advntp"
fi
if ! systemctl is-active --quiet advntpd && ss -ltn 2>/dev/null | grep -q ":$WEB_PORT "; then
  die "TCP $WEB_PORT is already used by another program — pick another with --web-port 9443"
fi

# ---------- 4. program + service ----------
step "Installing advntpd"
id advntp >/dev/null 2>&1 || run useradd --system --no-create-home --home-dir "$DATA" --shell /usr/sbin/nologin advntp
mkdir -p "$DATA"; chmod 700 "$DATA"
if systemctl is-active --quiet advntpd; then run systemctl stop advntpd || true; fi
install -m 0755 "$SRC_BIN" "$BIN"
cat >"$UNIT" <<EOF
[Unit]
Description=Advanced Time Server (NTP server with client approval)
After=network-online.target gpsd.service
Wants=network-online.target

[Service]
User=advntp
Group=advntp
ExecStart=$BIN -data $DATA -ntp :$NTP_PORT -web :$WEB_PORT
Restart=on-failure
RestartSec=3
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=$DATA
StateDirectory=advntp
StateDirectoryMode=0700

[Install]
WantedBy=multi-user.target
EOF
# Web updates: the web page (unprivileged) stages a signed update file and
# touches $DATA/updates/ready; this root job verifies and applies it.
cat >"$WEBUPD_PATH" <<EOF
[Unit]
Description=Advanced Time Server — watch for updates uploaded on the web page

[Path]
PathExists=$DATA/updates/ready
Unit=advntp-updater.service

[Install]
WantedBy=multi-user.target
EOF
cat >"$WEBUPD_SVC" <<EOF
[Unit]
Description=Advanced Time Server — apply an uploaded update (signature-checked)

[Service]
Type=oneshot
ExecStart=$BIN apply-update -data $DATA
EOF
# GPS receiver picker: the Dashboard stages the choice and touches
# $DATA/gps/apply; this root job writes /etc/default/gpsd and restarts gpsd.
cat >"$GPS_PATH" <<EOF
[Unit]
Description=Advanced Time Server — watch for a GPS receiver picked on the Dashboard

[Path]
PathExists=$DATA/gps/apply
Unit=advntp-gps.service

[Install]
WantedBy=multi-user.target
EOF
cat >"$GPS_SVC" <<EOF
[Unit]
Description=Advanced Time Server — apply the GPS receiver picked on the Dashboard

[Service]
Type=oneshot
ExecStart=$BIN apply-gps -data $DATA
EOF
ok "$("$BIN" version 2>/dev/null || echo advntpd) → $BIN"
if [ -n "$REPO" ]; then
  {
    echo '#!/bin/sh'
    echo "# Update advntp from the git checkout in $REPO (git pull + rebuild + restart)."
    echo '#   sudo advntp-update          update now'
    echo '#   sudo advntp-update --check  only show whether new commits are waiting'
    echo '[ "$(id -u)" -eq 0 ] || exec sudo "$0" "$@"'
    echo "if [ \"\${1:-}\" = --check ]; then exec \"$REPO/deploy/install-server.sh\" --check; fi"
    echo "exec \"$REPO/deploy/install-server.sh\" --update"
  } >"$UPDATER"
  chmod 755 "$UPDATER"
  ok "update command installed: sudo advntp-update"
fi

# ---------- 5. admin user ----------
NEW_PW=""; GENERATED=0; ADMIN_USER="admin"
if [ ! -f "$DATA/state.json" ] || ! "$BIN" has-admin -data "$DATA" 2>/dev/null; then
  step "Creating the admin login for the web page"
  if [ "$INTERACTIVE" -eq 1 ]; then
    read -r -p "    Admin username [admin]: " u; ADMIN_USER="${u:-admin}"
    while :; do
      read -r -s -p "    Admin password (8+ characters, Enter = make one for me): " p1; echo
      [ -z "$p1" ] && break
      if [ ${#p1} -lt 8 ]; then echo "    too short, try again"; continue; fi
      read -r -s -p "    Repeat password: " p2; echo
      if [ "$p1" = "$p2" ]; then break; fi
      echo "    passwords do not match, try again"
    done
    NEW_PW="${p1:-}"
  fi
  if [ -z "$NEW_PW" ]; then NEW_PW="$(head -c 9 /dev/urandom | base64 | tr '+/' 'xy')"; GENERATED=1; fi
  printf '%s\n' "$NEW_PW" | "$BIN" set-admin -data "$DATA" -user "$ADMIN_USER" -password-stdin >>"$LOG" 2>&1 \
    || die "could not create the admin user — see $LOG"
  ok "admin user '$ADMIN_USER' created"
else
  step "Admin login"
  ok "kept your existing admin login (upgrade)"
fi
chown -R advntp:advntp "$DATA"

# ---------- 6. firewall ----------
step "Firewall"
if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
  run firewall-cmd --permanent --add-port="$NTP_PORT/udp" --add-port="$WEB_PORT/tcp" || warn "firewall-cmd failed"
  run firewall-cmd --reload || true
  ok "firewalld: opened $NTP_PORT/udp (NTP) and $WEB_PORT/tcp (web)"
else
  if run ufw allow "$NTP_PORT/udp" comment 'advntp NTP' && run ufw allow "$WEB_PORT/tcp" comment 'advntp web'; then
    note_change "ufw-rules:$NTP_PORT,$WEB_PORT"
    ok "allowed $NTP_PORT/udp (NTP) and $WEB_PORT/tcp (web)"
  else
    warn "could not add ufw rules — see $LOG"
  fi
  if ufw status | grep -q "Status: active"; then
    ok "ufw already on"
  elif [ "$UPGRADE" -eq 1 ]; then
    ok "ufw is off — left as it was (turn on with: sudo ufw enable)"
  else
    # Never lock you out: allow every port sshd is listening on first.
    SSH_PORTS="$(ss -ltnpH 2>/dev/null | grep -E '"sshd' | awk '{print $4}' | sed 's/.*://' | sort -u)" || true
    SSH_PORTS="${SSH_PORTS:-22}"
    SSH_LIST="$(echo "$SSH_PORTS" | tr '\n' ' ' | sed 's/ $//')"
    if ask_yn "Turn on the ufw firewall? (SSH port $SSH_LIST stays open)" Y; then
      for p in $SSH_PORTS; do run ufw allow "$p/tcp" comment 'SSH' || true; done
      if run ufw --force enable; then
        note_change ufw-enabled
        ok "ufw on: SSH ($SSH_LIST), NTP and web allowed; everything else blocked"
      else
        warn "could not turn on ufw — see $LOG"
      fi
    else
      warn "ufw left off (rules are added and apply if you enable it: sudo ufw enable)"
    fi
  fi
fi

# ---------- 7. start & check ----------
step "Starting advntp"
run systemctl daemon-reload
run systemctl enable advntpd
run systemctl enable --now advntp-updater.path || warn "could not enable web updates (advntp-updater.path)"
run systemctl enable --now advntp-gps.path || warn "could not enable the Dashboard GPS picker (advntp-gps.path)"
# system setup is done by this installer: tell web updates not to redo it
# (written as the service user: root never writes through a link in its folder)
[ -L "$DATA/updates" ] && rm -f "$DATA/updates"
runuser -u advntp -- mkdir -p "$DATA/updates"
rm -f "$DATA/updates/setup" "$DATA/updates/setup-failed" "$DATA/updates/setup-done"
"$BIN" setup-version 2>/dev/null | runuser -u advntp -- tee "$DATA/updates/setup-done" >/dev/null || true
run systemctl restart advntpd
UP=0
for _ in $(seq 1 30); do
  if systemctl is-active --quiet advntpd && ss -ltn 2>/dev/null | grep -q ":$WEB_PORT "; then UP=1; break; fi
  sleep 0.5
done
if [ "$UP" -ne 1 ]; then
  journalctl -u advntpd -n 30 --no-pager >>"$LOG" 2>&1 || true
  die "advntpd did not start — see: journalctl -u advntpd -n 50"
fi
if ss -lun 2>/dev/null | grep -q ":$NTP_PORT "; then ok "NTP listening on UDP $NTP_PORT"; else warn "NTP port $NTP_PORT not seen yet"; fi
ok "web page listening on TCP $WEB_PORT"
FP=""
for _ in $(seq 1 10); do
  FP="$(journalctl -u advntpd --no-pager -n 200 2>/dev/null | grep -o 'cert SHA-256 [0-9a-f]*' | tail -1 | awk '{print $3}')" || true
  [ -n "$FP" ] && break; sleep 0.5
done

# ---------- summary ----------
IP="$(hostname -I 2>/dev/null | awk '{print $1}')"; IP="${IP:-SERVER-IP}"
WEB="https://$IP:$WEB_PORT"
echo
echo "${G}${B}Advanced Time Server is $( [ "$UPGRADE" -eq 1 ] && echo upgraded || echo installed ) and running.${N}"
echo
echo "  Admin page:   ${B}$WEB/admin${N}"
if [ -n "$NEW_PW" ]; then
  if [ "$GENERATED" -eq 1 ]; then
    echo "  Login:        ${B}$ADMIN_USER${N} / ${B}$NEW_PW${N}   ← write this down (change it in Settings → Admin users)"
  else
    echo "  Login:        ${B}$ADMIN_USER${N} / the password you just typed"
  fi
fi
echo "  Clock page:   $WEB/"
echo "  Version:      $("$BIN" version 2>/dev/null | awk '{print $2}')"
[ -n "$FP" ] && echo "  Fingerprint:  $FP"
echo "                (clients show this when registering — it should match)"
echo
echo "  Next: open the admin page → ${B}Time Source${N} → pick Internet or GPS."
echo "  Your browser will warn about the self-signed certificate once; that's expected."
echo
echo "  Status: sudo systemctl status advntpd    Logs: sudo journalctl -u advntpd -f"
if [ -n "$REPO" ]; then
  echo "  Update: sudo advntp-update     (pulls from $(git_repo remote get-url origin 2>/dev/null || echo your repo), rebuilds, restarts)"
  echo "  Remove: sudo $REPO/install.sh --uninstall"
else
  echo "  Remove: sudo $SELF --uninstall"
fi
