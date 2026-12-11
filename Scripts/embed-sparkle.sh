#!/bin/sh
# SwiftPM links Sparkle; our bundle builders (rather than Xcode) embed and sign it.
set -eu
BIN=$1
APP=$2
IDENTITY=$3
TIMESTAMP=$4
NATIVE=$(cd "$(dirname "$0")/../Native" && pwd)
FRAMEWORK="$APP/Contents/Frameworks/Sparkle.framework"
mkdir -p "$APP/Contents/Frameworks"
ditto "$BIN/Sparkle.framework" "$FRAMEWORK"
cp "$NATIVE/.build/artifacts/native/Sparkle/LICENSE" "$APP/Contents/Resources/Sparkle-LICENSE.txt"

sign() { codesign --force --options runtime "$TIMESTAMP" --sign "$IDENTITY" "$@"; }
CODE="$FRAMEWORK/Versions/Current"
sign "$CODE/XPCServices/Installer.xpc"
sign --preserve-metadata=entitlements "$CODE/XPCServices/Downloader.xpc"
sign "$CODE/Autoupdate"
sign "$CODE/Updater.app"
sign "$FRAMEWORK"
