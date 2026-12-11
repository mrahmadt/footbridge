#!/bin/sh
# Builds a local development copy of Footbridge.
#
# Signing: set FOOTBRIDGE_SIGN_IDENTITY to a code-signing identity (name or SHA-1). If unset, the first
# "Apple Development" identity in the keychain is used; otherwise the build is ad-hoc signed.
# A stable identity matters: macOS ties privacy permissions to the signature, so ad-hoc builds
# lose Contacts, Calendar, Automation, and Full Disk Access grants on every rebuild.
#
# Pass --install to replace ~/Applications/Footbridge.app with the new build.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
NATIVE="$ROOT/Native"
APP="$NATIVE/.build/Footbridge.app"
ENTITLEMENTS="$NATIVE/Footbridge.entitlements"
INSTALL=0
[ "${1:-}" = "--install" ] && INSTALL=1

IDENTITY=${FOOTBRIDGE_SIGN_IDENTITY:-}
if [ -z "$IDENTITY" ]; then
    IDENTITY=$(security find-identity -v -p codesigning 2>/dev/null \
        | awk -F'"' '/Apple Development:/ { print $2; exit }')
fi
[ -z "$IDENTITY" ] && IDENTITY="-"

ENGINE_TAGS="ts_omit_logtail,ts_omit_netlog"
VERSION=$(/usr/libexec/PlistBuddy -c "Print :CFBundleShortVersionString" "$NATIVE/AppInfo.plist")

swift build --package-path "$NATIVE" --configuration debug --product FootbridgeApp
swift build --package-path "$NATIVE" --configuration debug --product footbridge-native-bridge

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Helpers" "$APP/Contents/Resources"
cp "$NATIVE/.build/debug/FootbridgeApp" "$APP/Contents/MacOS/FootbridgeApp"
cp "$NATIVE/.build/debug/footbridge-native-bridge" "$APP/Contents/Helpers/footbridge-native-bridge"
# These tags remove the remote-access library's log and network-flow uploaders.
# The engine refuses to start remote access if they are missing.
(cd "$ROOT" && go build -trimpath -tags "$ENGINE_TAGS" -ldflags "-X main.version=$VERSION-dev" \
    -o "$APP/Contents/Helpers/footbridge-engine" ./engine/cmd/footbridge-engine)
cp "$NATIVE/AppInfo.plist" "$APP/Contents/Info.plist"
cp "$ROOT/LICENSE" "$ROOT/NOTICE" "$NATIVE/Resources/AppIcon.icns" "$APP/Contents/Resources/"
sh "$ROOT/Scripts/embed-sparkle.sh" "$NATIVE/.build/debug" "$APP" "$IDENTITY" --timestamp=none

# The native bridge is the only process that reads Apple-app data, so it alone carries the
# privacy entitlements. The engine handles networking and authorization and needs none.
if [ "$IDENTITY" = "-" ]; then
    echo "warning: no Apple Development identity found; using an ad-hoc signature" >&2
    codesign --force --sign - "$APP/Contents/Helpers/footbridge-native-bridge"
    codesign --force --sign - "$APP/Contents/Helpers/footbridge-engine"
    codesign --force --sign - "$APP"
else
    codesign --force --options runtime --timestamp=none --entitlements "$ENTITLEMENTS" \
        --identifier "dev.footbridge.Footbridge.footbridge-native-bridge" --sign "$IDENTITY" \
        "$APP/Contents/Helpers/footbridge-native-bridge"
    codesign --force --options runtime --timestamp=none \
        --identifier "dev.footbridge.Footbridge.footbridge-engine" --sign "$IDENTITY" \
        "$APP/Contents/Helpers/footbridge-engine"
    codesign --force --options runtime --timestamp=none --entitlements "$ENTITLEMENTS" \
        --sign "$IDENTITY" "$APP"
fi
codesign --verify --strict --deep "$APP"
printf 'Development app built at %s (signed with: %s)\n' "$APP" "$IDENTITY"

if [ "$INSTALL" = 1 ]; then
    DEST="$HOME/Applications/Footbridge.app"
    mkdir -p "$HOME/Applications"
    rm -rf "$DEST"
    ditto "$APP" "$DEST"
    printf 'Installed at %s\n' "$DEST"
fi
