#!/bin/bash
# Double-click to build the Android app into release/Android/.
# Same as:  cd android && bash build-apk.sh --yes   (output also saved to build-apk.log)
cd "$(dirname "$0")"
export PATH="/opt/homebrew/bin:/usr/local/bin:$PATH"
{ echo "=== $(date)"; bash build-apk.sh --yes; echo "=== exit code $?"; } 2>&1 | tee build-apk.log
echo
echo "Finished. You can close this window."
