#!/usr/bin/env bash
# Put a finished build into release/ (one folder per computer type, newest only).
# Run after ./build.sh and desktop/build-all.sh:
#   ./make-release.sh
#
# release/
#   Server/   install-server-X.tar.gz, server-update-X.advntp, client-update-X.advntp
#   Windows/  Advanced-Time-Client-Setup-X.exe, command-line/
#   Mac/      Advanced-Time-Client-X.zip, command-line/
#   Linux/    advanced-time-client-X.run
#   Relay/    advanced-time-relay-X.run    (Advanced Time Relay, Linux)
#   Android/  Advanced-Time-Client-X.apk   (made on a Mac by android/build-apk.sh; kept here)
#   signing/         the release keys (kept; the only part of release/ in git)
#
# Then publish the files on GitHub: Releases → Draft a new release.
set -euo pipefail
cd "$(dirname "$0")"
V=$(sed -n 's/.*"version": "\(.*\)".*/\1/p' desktop/package.json | head -n1)
GV=v$V
R=release
need() { [ -f "$1" ] || { echo "missing $1 — run ./build.sh and desktop/build-all.sh first"; exit 1; }; }
for f in dist/advntp-server-$GV.tar.gz dist/advntp-server-update-$GV.advntp dist/advntp-client-update-$GV.advntp \
         desktop/dist/advntp-$V-windows-setup.exe desktop/dist/advntp-$V-mac-universal.zip desktop/dist/advntp-$V-linux.run \
         dist/advanced-time-relay-$V.run \
         bin/advntp-client-windows-amd64.exe bin/advntp-client-windows-arm64.exe bin/advntp-client-darwin-amd64 bin/advntp-client-darwin-arm64; do
  need "$f"
done

# everything except the signing keys and the Android app (built separately) is replaced
find "$R" -mindepth 1 -maxdepth 1 ! -name signing ! -name Android -exec rm -rf {} +
mkdir -p "$R/Server" "$R/Windows/command-line" "$R/Mac/command-line" "$R/Linux" "$R/Relay"

cp dist/advntp-server-$GV.tar.gz          "$R/Server/install-server-$V.tar.gz"
cp dist/advntp-server-update-$GV.advntp   "$R/Server/server-update-$V.advntp"
cp dist/advntp-client-update-$GV.advntp   "$R/Server/client-update-$V.advntp"
cp desktop/dist/advntp-$V-windows-setup.exe "$R/Windows/Advanced-Time-Client-Setup-$V.exe"
cp bin/advntp-client-windows-amd64.exe    "$R/Windows/command-line/advntp-client-x64.exe"
cp bin/advntp-client-windows-arm64.exe    "$R/Windows/command-line/advntp-client-arm64.exe"
cp desktop/dist/advntp-$V-mac-universal.zip "$R/Mac/Advanced-Time-Client-$V.zip"
lipo -create bin/advntp-client-darwin-amd64 bin/advntp-client-darwin-arm64 -output "$R/Mac/command-line/advntp-client"
cp desktop/dist/advntp-$V-linux.run       "$R/Linux/advanced-time-client-$V.run"
cp dist/advanced-time-relay-$V.run         "$R/Relay/advanced-time-relay-$V.run"
chmod +x "$R/Linux/advanced-time-client-$V.run" "$R/Mac/command-line/advntp-client" "$R/Relay/advanced-time-relay-$V.run"

echo "release $V ready in $R/:"
find "$R" -path "$R/signing" -prune -o -type f -print | sort
