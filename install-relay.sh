#!/usr/bin/env bash
# Advanced Time Relay — Linux install/update (run from the git clone).
#   sudo ./install-relay.sh
# Downloads the newest relay installer (Advanced Time Relay) from this repo's GitHub Releases
# and runs it. It asks everything it needs (time server, relay name, admin
# login), waits for approval and makes this machine a relay that serves time
# to printers, clocks and other devices on its network. Run it again to update.
#
# A .run file you copied into release/Relay/ yourself is used instead
# (no download), e.g. on a machine without internet.
set -euo pipefail
cd "$(dirname "$0")"
[ "$(id -u)" -eq 0 ] || exec sudo bash "$0" "$@"

say() { printf '\n\033[1m%s\033[0m\n' "$*"; }
die() { printf '\n\033[31m%s\033[0m\n' "$*" >&2; exit 1; }

LOCAL="$(ls release/Relay/advanced-time-relay-*.run 2>/dev/null | sort -V | tail -n 1 || true)"
if [ -n "$LOCAL" ]; then
  echo "Using $LOCAL"
  exec bash "$LOCAL" "$@"
fi

command -v curl >/dev/null || { apt-get update -q >/dev/null && apt-get install -y -q curl >/dev/null; } || die "curl is needed: sudo apt install -y curl"
command -v python3 >/dev/null || { apt-get update -q >/dev/null && apt-get install -y -q python3 >/dev/null; } || die "python3 is needed: sudo apt install -y python3"

# owner/repo from the clone's GitHub address
URL="$(git remote get-url origin 2>/dev/null || true)"
SLUG="$(printf '%s' "$URL" | sed -E 's#^(https://|git@)github\.com[:/]##; s#\.git$##; s#/$##')"
case "$SLUG" in */*) ;; *) die "This clone's origin isn't a GitHub repo ($URL)." ;; esac
API="https://api.github.com/repos/$SLUG/releases/latest"

# The repo is private: use the GitHub login git already saved (git credential),
# or ask for it. The password is a GitHub personal access token.
TOKEN="${GITHUB_TOKEN:-}"
fetch() { # url [extra curl args]
  local u="$1"; shift
  if [ -n "$TOKEN" ]; then curl -fsSL -H "Authorization: Bearer $TOKEN" "$@" "$u"; else curl -fsSL "$@" "$u"; fi
}
if ! JSON="$(fetch "$API" -H 'Accept: application/vnd.github+json' 2>/dev/null)"; then
  if [ -z "$TOKEN" ]; then
    # run as the user who owns the clone, so their saved login is found
    OWNER="$(stat -c %U .)"
    TOKEN="$(printf 'protocol=https\nhost=github.com\n\n' | sudo -u "$OWNER" git credential fill 2>/dev/null | sed -n 's/^password=//p' || true)"
    if [ -z "$TOKEN" ]; then
      say "GitHub login needed to download the relay"
      read -r -s -p "GitHub personal access token (repo read access): " TOKEN; echo
    fi
  fi
  JSON="$(fetch "$API" -H 'Accept: application/vnd.github+json')" || die "Couldn't read the newest release of $SLUG on GitHub (check the token, and that a release exists)."
fi

read -r TAG ASSET NAME < <(printf '%s' "$JSON" | python3 -c '
import json, sys
r = json.load(sys.stdin)
for a in r.get("assets", []):
    n = a["name"]
    if n.startswith("advanced-time-relay-") and n.endswith(".run"):
        print(r.get("tag_name", "?"), a["url"], n); break
') || true
[ -n "${ASSET:-}" ] || die "The newest release on GitHub ($SLUG) has no advanced-time-relay-*.run file."

say "Downloading $NAME ($TAG) from GitHub"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
AUTH=(); [ -n "$TOKEN" ] && AUTH=(-H "Authorization: Bearer $TOKEN")
curl -fL --progress-bar "${AUTH[@]}" -H 'Accept: application/octet-stream' -o "$TMP/$NAME" "$ASSET" || die "Download failed."
chmod +x "$TMP/$NAME"
bash "$TMP/$NAME" "$@"
