#!/usr/bin/env bash
# Build all binaries into ./bin (needs Go 1.24+)
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p bin
VER=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
LD="-s -w -X main.version=$VER"
for t in linux/amd64 linux/arm64 linux/arm; do
  GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -ldflags "$LD" -o bin/advntpd-${t%/*}-${t#*/} ./cmd/advntpd
done
for t in linux/amd64 linux/arm64 linux/arm darwin/arm64 darwin/amd64 windows/amd64 windows/arm64; do
  ext=""; [ "${t%/*}" = windows ] && ext=".exe"
  GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -ldflags "$LD" -o bin/advntp-client-${t%/*}-${t#*/}$ext ./cmd/advntp-client
done
# Advanced Time Relay: the client built with -tags relay (Linux only)
for t in linux/amd64 linux/arm64 linux/arm; do
  GOOS=${t%/*} GOARCH=${t#*/} GOARM=7 CGO_ENABLED=0 go build -tags relay -ldflags "$LD" -o bin/advntp-relay-${t%/*}-${t#*/} ./cmd/advntp-client
done
ls -la bin

# Server bundle: extract on the server and run  sudo ./install.sh
V=$VER
D=dist/advntp-server-$V
rm -rf "$D" && mkdir -p "$D/bin"
cp deploy/install-server.sh "$D/install.sh"
cp bin/advntpd-linux-* "$D/bin/"
tar -C dist -czf "dist/advntp-server-$V.tar.gz" "advntp-server-$V"
echo "server bundle: dist/advntp-server-$V.tar.gz"

# Relay installer: one self-extracting file for all Linux processors
R=$(mktemp -d)
cp bin/advntp-relay-linux-* "$R/"
{ cat deploy/relay-installer.sh; tar -C "$R" -cz .; } > "dist/advanced-time-relay-${V#v}.run"
chmod +x "dist/advanced-time-relay-${V#v}.run"
rm -rf "$R"
echo "relay installer: dist/advanced-time-relay-${V#v}.run"

# Signed web-update file (upload it on the server: Settings → Updates).
# Needs your release key (never in git): release/signing/advntp-update-signing.key
KEY=${ADVNTP_SIGNING_KEY:-release/signing/advntp-update-signing.key}
if [ -f "$KEY" ]; then
  go run ./cmd/advntp-release pack -key "$KEY" -version "$VER" ${ADVNTP_REBOOT:+-reboot} \
     -notes "${ADVNTP_NOTES:-}" -out "dist/advntp-server-update-$VER.advntp" bin/advntpd-linux-*
  # client update: pushed to Linux/Windows clients from the server (Settings → Updates → Client updates)
  go run ./cmd/advntp-release pack -client -key "$KEY" -version "$VER" \
     -notes "${ADVNTP_NOTES:-}" -out "dist/advntp-client-update-$VER.advntp" bin/advntp-client-linux-* bin/advntp-client-windows-* bin/advntp-client-darwin-* bin/advntp-relay-linux-*
else
  echo "no signing key at $KEY — skipped the web-update file (see README: Updating from the web page)"
fi
