#!/usr/bin/env bash
# Build a complete release for one version tag and collect the files to publish.
# GitHub runs this (see .github/workflows/release.yml) when you push a tag such
# as v1.2.0; you can also run it yourself on Linux to check a build:
#
#   bash ci/release.sh v1.2.0
#
# The version comes from the tag, so nothing in the code needs bumping first.
# Output: release-assets/  (every installer + update file, flat, plus
# SHA256SUMS) and release-notes.md (the tag's message).
set -euo pipefail
cd "$(dirname "$0")/.."

TAG=${1:?usage: ci/release.sh vX.Y.Z}
V=${TAG#v}
[[ $TAG =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "tag must look like v1.2.3 (got $TAG)"; exit 1; }
[ "$(git rev-parse "$TAG^{commit}")" = "$(git rev-parse HEAD)" ] || { echo "HEAD isn't at $TAG — check out the tag first"; exit 1; }

# The desktop app's version follows the tag. Git is told to ignore this
# edit so the build still reports exactly "$TAG" (not "$TAG-dirty").
(cd desktop && npm version "$V" --no-git-tag-version --allow-same-version >/dev/null)
git update-index --assume-unchanged desktop/package.json desktop/package-lock.json
trap 'git update-index --no-assume-unchanged desktop/package.json desktop/package-lock.json; git checkout -- desktop/package.json desktop/package-lock.json 2>/dev/null || true' EXIT
GV=$(git describe --tags --always --dirty)
[ "$GV" = "$TAG" ] || { echo "the code doesn't match $TAG exactly (git says $GV) — commit everything, then tag"; exit 1; }

# The release key signs the server and client update files. On GitHub it comes
# from the secret ADVNTP_SIGNING_KEY (the key file's contents); on your own
# computer from release/signing/. A release is never unsigned.
if [ -n "${ADVNTP_SIGNING_KEY_DATA:-}" ]; then
  K=$(mktemp); printf '%s\n' "$ADVNTP_SIGNING_KEY_DATA" > "$K"; chmod 600 "$K"
  export ADVNTP_SIGNING_KEY=$K
fi
KEY=${ADVNTP_SIGNING_KEY:-release/signing/advntp-update-signing.key}
[ -s "$KEY" ] || { echo "::error::No release signing key. On GitHub: Settings → Secrets and variables → Actions → New repository secret, name ADVNTP_SIGNING_KEY, value = the contents of release/signing/advntp-update-signing.key"; exit 1; }

echo "::group::server, clients and relay programs + signed update files"
bash ./build.sh
echo "::endgroup::"
echo "::group::desktop installers (Windows, Mac, Linux)"
bash ./desktop/build-all.sh
echo "::endgroup::"
mkdir -p release # a fresh copy may only have release/signing/, or nothing
bash ./make-release.sh

# Flat list of what gets attached to the GitHub release (names don't clash,
# so install-client.sh / install-relay.sh find their .run file by name).
OUT=release-assets
rm -rf "$OUT" && mkdir -p "$OUT"
R=release
cp "$R/Server/install-server-$V.tar.gz" "$R/Server/server-update-$V.advntp" "$R/Server/client-update-$V.advntp" "$OUT/"
cp "$R/Windows/Advanced-Time-Client-Setup-$V.exe"           "$OUT/"
cp "$R/Windows/command-line/advntp-client-x64.exe"          "$OUT/advntp-client-windows-x64.exe"
cp "$R/Windows/command-line/advntp-client-arm64.exe"        "$OUT/advntp-client-windows-arm64.exe"
cp "$R/Mac/Advanced-Time-Client-$V.zip"                     "$OUT/"
cp "$R/Mac/command-line/advntp-client"                      "$OUT/advntp-client-mac"
cp "$R/Linux/advanced-time-client-$V.run"                   "$OUT/"
cp "$R/Relay/advanced-time-relay-$V.run"                    "$OUT/"
(cd "$OUT" && sha256sum * > SHA256SUMS)

# Release notes: the tag's message (git tag -a v1.2.0 -m "what changed"),
# then where each file goes.
{
  MSG=$(git tag -l --format='%(contents)' "$TAG" | sed '/^-----BEGIN PGP/,$d')
  if [ -n "$MSG" ] && [ "$MSG" != "$(git log -1 --format=%B "$TAG")" ]; then printf '%s\n\n' "$MSG"; fi
  cat <<EOF
### Which file do I need?

| Computer | File |
|---|---|
| **Time server** (first install) | \`install-server-$V.tar.gz\` — or \`git pull\` + \`sudo advntp-update\` |
| **Time server** (update from its website) | \`server-update-$V.advntp\` → Settings → Server updates |
| **Clients** (push from the server's website) | \`client-update-$V.advntp\` → Settings → Client updates |
| **Windows** | \`Advanced-Time-Client-Setup-$V.exe\` |
| **Mac** | \`Advanced-Time-Client-$V.zip\` |
| **Linux** (desktop or headless) | \`advanced-time-client-$V.run\` — or \`sudo ./install-client.sh\` |
| **Relay** for printers and clocks (Linux) | \`advanced-time-relay-$V.run\` — or \`sudo ./install-relay.sh\` |
| Command line only | \`advntp-client-windows-x64.exe\`, \`advntp-client-windows-arm64.exe\`, \`advntp-client-mac\` |

\`SHA256SUMS\` lists every file's checksum.
EOF
} > release-notes.md

echo "release $TAG ready:"
ls -la "$OUT"
