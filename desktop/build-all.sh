#!/usr/bin/env bash
# Build every client installer (run on Linux or macOS). Needs Go 1.24+, Node 20+,
# makensis (apt install nsis / brew install makensis) and lipo (macOS has it;
# on Linux: apt install llvm && ln -s "$(command -v llvm-lipo-18)" /usr/local/bin/lipo).
#
# Output (dist/):
#   advntp-<v>-windows-setup.exe        one installer for x64 and ARM64 PCs
#   advntp-<v>-mac-universal.zip        one app for Intel and Apple Silicon Macs
#   advntp-<v>-linux.run                one installer for x86-64 / ARM64 / 32-bit ARM
#                                       (desktop app or headless command line)
set -euo pipefail
cd "$(dirname "$0")"
V=$(node -p "require('./package.json').version")
GV=$(git describe --tags --always --dirty 2>/dev/null || echo "v$V")
LD="-s -w -X main.version=$GV"

echo "== client program for every platform"
rm -rf bin && mkdir -p bin
build() { mkdir -p "bin/$1"; (cd .. && GOOS=$2 GOARCH=$3 CGO_ENABLED=0 go build -ldflags "$LD" -o "desktop/bin/$1/advntp-client$4" ./cmd/advntp-client); }
build win-x64 windows amd64 .exe;  build win-arm64 windows arm64 .exe
build mac-x64 darwin amd64 "";     build mac-arm64 darwin arm64 ""
build linux-x64 linux amd64 "";    build linux-arm64 linux arm64 ""
mkdir -p bin/cli
for t in linux/amd64 linux/arm64 linux/arm; do
  (cd .. && GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -ldflags "$LD" -o "desktop/bin/cli/advntp-client-${t%/*}-${t#*/}" ./cmd/advntp-client)
done

npm install --no-audit --no-fund
rm -rf dist

echo "== Windows (x64 + ARM64 in one installer)"
npx electron-builder --win dir --x64 --arm64 -p never
(cd build && makensis -V2 -DSRC_X64=../dist/win-unpacked -DSRC_ARM64=../dist/win-arm64-unpacked \
   -DVERSION="$V" -DOUT="../dist/advntp-$V-windows-setup.exe" installer.nsi)

echo "== macOS (universal: Intel + Apple Silicon)"
npx electron-builder --mac -p never || true   # packages both halves; the merge below makes the universal app
APP="Advanced Time Client.app"
python3 build/mac-universal.py "dist/mac-universal-x64-temp/$APP" "dist/mac-universal-arm64-temp/$APP" "dist/mac-universal/$APP"
(cd dist/mac-universal && zip -qry "../advntp-$V-mac-universal.zip" "$APP")

echo "== Linux (one .run for all processors)"
npx electron-builder --linux -p never
P=$(mktemp -d)
cp "dist/advntp-$V-linux-amd64.deb" "$P/advntp-desktop-amd64.deb"
cp "dist/advntp-$V-linux-arm64.deb" "$P/advntp-desktop-arm64.deb"
cp bin/cli/advntp-client-linux-* "$P/"
{ cat build/linux-installer.sh; tar -C "$P" -cz .; } > "dist/advntp-$V-linux.run"
chmod +x "dist/advntp-$V-linux.run"
rm -rf "$P"

ls -la dist/*.exe dist/*.zip dist/*.run
