#!/usr/bin/env bash
# Builds the Android app:  release/Android/Advanced-Time-Client-<version>.apk
#
#   cd android && ./build-apk.sh          (asks before installing anything)
#   ./build-apk.sh --yes                  (installs what's missing without asking)
#
# Needs Java 17+ and the Android SDK. On a Mac with Homebrew it installs them
# if they're missing (or uses Android Studio's if you have it). First run
# downloads Gradle and the Android build tools (a few hundred MB), later runs
# take about a minute.
set -euo pipefail
cd "$(dirname "$0")"
YES=0; [ "${1:-}" = "--yes" ] && YES=1
ROOT=..
V=$(sed -n 's/.*"version": "\(.*\)".*/\1/p' $ROOT/desktop/package.json | head -n1)
say() { printf '\n== %s\n' "$*"; }
ask() { [ $YES = 1 ] && return 0; read -r -p "$1 [Y/n] " a; [ -z "$a" ] || [ "$a" = y ] || [ "$a" = Y ]; }
have() { command -v "$1" >/dev/null 2>&1; }
OS=$(uname -s)
ARCH=$(uname -m)
TOOLS="$HOME/.advntp-build"   # Java downloaded here when it isn't installed

# ---------- Java 17+ ----------
say "Java"
jok() { "$1/bin/java" -version 2>&1 | grep -Eq 'version "(1[7-9]|2[0-9])'; }
if [ -n "${JAVA_HOME:-}" ] && jok "$JAVA_HOME"; then :
elif [ -d "/Applications/Android Studio.app/Contents/jbr/Contents/Home" ] && jok "/Applications/Android Studio.app/Contents/jbr/Contents/Home"; then
  JAVA_HOME="/Applications/Android Studio.app/Contents/jbr/Contents/Home"
elif [ "$OS" = Darwin ] && /usr/libexec/java_home -v 17+ >/dev/null 2>&1; then
  JAVA_HOME=$(/usr/libexec/java_home -v 17+)
elif have java && java -version 2>&1 | grep -Eq 'version "(1[7-9]|2[0-9])'; then
  JAVA_HOME=$(dirname "$(dirname "$(readlink -f "$(command -v java)" 2>/dev/null || command -v java)")")
elif [ -d "$TOOLS/jdk17" ] && jok "$TOOLS/jdk17"; then
  JAVA_HOME="$TOOLS/jdk17"
elif ask "Java 17 is missing. Download Eclipse Temurin 17 from adoptium.net into $TOOLS (no admin password needed)?"; then
  case "$OS-$ARCH" in
    Darwin-arm64) J=mac/aarch64 ;; Darwin-x86_64) J=mac/x64 ;; Linux-aarch64) J=linux/aarch64 ;; *) J=linux/x64 ;;
  esac
  mkdir -p "$TOOLS" && rm -rf "$TOOLS/jdk17.tmp" && mkdir "$TOOLS/jdk17.tmp"
  curl -fL --progress-bar "https://api.adoptium.net/v3/binary/latest/17/ga/$J/jdk/hotspot/normal/eclipse" -o "$TOOLS/jdk17.tar.gz"
  tar -xzf "$TOOLS/jdk17.tar.gz" -C "$TOOLS/jdk17.tmp" && rm "$TOOLS/jdk17.tar.gz"
  H=$(find "$TOOLS/jdk17.tmp" -maxdepth 6 -type f -path "*/bin/java" | head -n1)
  rm -rf "$TOOLS/jdk17" && mv "$(dirname "$(dirname "$H")")" "$TOOLS/jdk17" && rm -rf "$TOOLS/jdk17.tmp"
  JAVA_HOME="$TOOLS/jdk17"
else
  echo "Java 17 or newer is needed. Install Android Studio, or: brew install --cask temurin@17 (Linux: sudo apt install openjdk-17-jdk)"; exit 1
fi
export JAVA_HOME; echo "using $JAVA_HOME"

# ---------- Android SDK ----------
say "Android SDK"
SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
for d in "$SDK" "$HOME/Library/Android/sdk" "$HOME/Android/Sdk"; do
  [ -n "$d" ] && [ -d "$d" ] && { SDK="$d"; break; }
done
SDKMANAGER=""
for c in "$SDK/cmdline-tools/latest/bin/sdkmanager" "$(have brew && echo "$(brew --prefix)/share/android-commandlinetools/cmdline-tools/latest/bin/sdkmanager")" "$(command -v sdkmanager || true)"; do
  [ -n "$c" ] && [ -x "$c" ] && { SDKMANAGER="$c"; break; }
done
if [ -z "$SDK" ] || [ ! -d "$SDK" ] || [ -z "$SDKMANAGER" ]; then
  [ -n "$SDK" ] && [ -d "$SDK" ] || { [ "$OS" = Darwin ] && SDK="$HOME/Library/Android/sdk" || SDK="$HOME/Android/Sdk"; }
  if ask "Download Google's Android command-line tools into $SDK (no admin password needed)?"; then
    [ "$OS" = Darwin ] && Z=commandlinetools-mac-11076708_latest.zip || Z=commandlinetools-linux-11076708_latest.zip
    mkdir -p "$SDK/cmdline-tools" && rm -rf "$SDK/cmdline-tools/latest" "$SDK/cmdline-tools/cmdline-tools"
    curl -fL --progress-bar "https://dl.google.com/android/repository/$Z" -o "$SDK/cmdline-tools/tools.zip"
    (cd "$SDK/cmdline-tools" && unzip -q tools.zip && rm tools.zip && mv cmdline-tools latest)
    SDKMANAGER="$SDK/cmdline-tools/latest/bin/sdkmanager"
  else
    echo "The Android SDK is needed: install Android Studio (it sets up ~/Library/Android/sdk)"; exit 1
  fi
fi
echo "using $SDK"
if [ ! -d "$SDK/platforms/android-34" ] || [ ! -d "$SDK/build-tools/34.0.0" ]; then
  [ -n "$SDKMANAGER" ] || { echo "Android 14 (API 34) SDK parts are missing: in Android Studio open Settings → Android SDK and install Android 14 + Build-Tools 34, or install the command-line tools."; exit 1; }
  ask "Download Android 14 (API 34) platform + build tools from Google now?" || exit 1
  yes | "$SDKMANAGER" --sdk_root="$SDK" --licenses >/dev/null || true
  "$SDKMANAGER" --sdk_root="$SDK" "platform-tools" "platforms;android-34" "build-tools;34.0.0"
fi
echo "sdk.dir=$SDK" > local.properties

# ---------- time engine (advntp-client for Android's processors) ----------
say "Time engine"
if have go; then
  for pair in arm64:arm64-v8a arm:armeabi-v7a amd64:x86_64; do
    a=${pair%%:*}; abi=${pair#*:}
    mkdir -p app/src/main/jniLibs/$abi
    (cd $ROOT && GOOS=linux GOARCH=$a GOARM=7 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=v$V" \
       -o android/app/src/main/jniLibs/$abi/libadvntp.so ./cmd/advntp-client)
  done
  echo "built from ../cmd/advntp-client (v$V)"
else
  echo "Go not installed: using the time engine already in app/src/main/jniLibs"
fi

# ---------- screens + build ----------
say "Building"
./sync-assets.sh
[ -f $ROOT/release/signing/android/keystore.properties ] || {
  echo "No app signing key at release/signing/android — creating one (keep it: updates must be signed with the same key)"
  mkdir -p $ROOT/release/signing/android
  PW=$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 28)
  "$JAVA_HOME/bin/keytool" -genkeypair -keystore $ROOT/release/signing/android/advntp-android.jks -storetype PKCS12 -alias advntp \
     -keyalg RSA -keysize 3072 -validity 36500 -storepass "$PW" -keypass "$PW" -dname "CN=Advanced Time Client, O=advntp"
  printf 'storeFile=advntp-android.jks\nstorePassword=%s\nkeyAlias=advntp\nkeyPassword=%s\n' "$PW" "$PW" > $ROOT/release/signing/android/keystore.properties
}
./gradlew --no-daemon -q assembleRelease

# ---------- into release/ ----------
OUT=$ROOT/release/Android
mkdir -p "$OUT"
find "$OUT" -name 'Advanced-Time-Client-*.apk' -delete
APK="$OUT/Advanced-Time-Client-$V.apk"
cp app/build/outputs/apk/release/app-release.apk "$APK"
# checksums + the all-in-one zip include the APK too
if [ -f $ROOT/release/SHA256SUMS ]; then
  (cd $ROOT/release && { grep -v '^.*  Android/' SHA256SUMS || true; } > SHA256SUMS.new && \
     (sha256sum "Android/Advanced-Time-Client-$V.apk" 2>/dev/null || shasum -a 256 "Android/Advanced-Time-Client-$V.apk") >> SHA256SUMS.new && mv SHA256SUMS.new SHA256SUMS)
fi
if [ -f "$ROOT/release/advntp-$V.zip" ] && have zip; then
  T=$(mktemp -d); mkdir -p "$T/advntp-$V/Android"; cp "$APK" "$T/advntp-$V/Android/"; cp $ROOT/release/SHA256SUMS "$T/advntp-$V/"
  ZIP=$(cd $ROOT/release && pwd)/advntp-$V.zip
  (cd "$T" && zip -qr "$ZIP" "advntp-$V/Android" "advntp-$V/SHA256SUMS")
  rm -r "$T"
fi
say "Done"
echo "$APK"
echo "Copy it to the phone and open it (allow installing from this source when Android asks)."
