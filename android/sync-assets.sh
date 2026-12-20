#!/usr/bin/env bash
# Copies the shared client screens (desktop/renderer) into the Android app and
# adds the Android bridge. build-apk.sh runs this; run it by hand after changing
# desktop/renderer if you build from Android Studio.
set -euo pipefail
cd "$(dirname "$0")"
W=app/src/main/assets/www
rm -rf "$W" && mkdir -p "$W"
cp ../desktop/renderer/index.html ../desktop/renderer/app.js ../desktop/renderer/style.css "$W/"
cp ../desktop/build/icon.png "$W/icon.png"
cp bridge/android-bridge.js "$W/"
# icon path, the Android bridge before app.js, and a policy that allows the app's own file:// pages
perl -pi -e 's{\.\./build/icon\.png}{icon.png}; s{<script src="app.js"></script>}{<script src="android-bridge.js"></script>\n<script src="app.js"></script>}; s{content="default-src [^"]*"}{content="default-src \x27self\x27 file:; script-src \x27self\x27 file:; style-src \x27self\x27 \x27unsafe-inline\x27 file:; img-src \x27self\x27 file: data:"}' "$W/index.html"
echo "assets: $W"
