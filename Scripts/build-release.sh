#!/bin/sh
# Builds a universal Footbridge release DMG for Apple silicon and Intel.
#
#   Scripts/build-release.sh [--unsigned | --skip-notarize | --notarize-app-with-xcode]
#
# A public release requires all of the following, and the script stops if any is missing:
#   FOOTBRIDGE_RELEASE_IDENTITY  a "Developer ID Application" code-signing identity in the keychain
#   FOOTBRIDGE_NOTARY_PROFILE    a notarytool keychain profile, created once with
#                                `xcrun notarytool store-credentials <profile>`; the script never
#                                reads or prints the stored credentials
#   Sparkle signing key          create once with generate_keys --account dev.footbridge.Footbridge
# With both, the app and the DMG are notarized and stapled, and the DMG has the release name.
#
# --notarize-app-with-xcode notarizes and staples the app through the Apple account signed in
# to Xcode (Xcode > Settings > Accounts) instead of a notarytool profile. Xcode re-signs the app
# for distribution and the script checks that the identifiers and entitlements are unchanged.
# Xcode cannot notarize a disk image, so without FOOTBRIDGE_NOTARY_PROFILE the DMG is signed but not
# notarized and its name says so.
# --skip-notarize signs with Developer ID but skips notarization (for a local check only).
# --unsigned builds an ad-hoc signed DMG for CI smoke tests. Neither output is release-ready,
# and both carry that in the file name.
#
# Output goes to dist/: the DMG, its SHA-256 checksum, and the third-party license inventory.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
NATIVE="$ROOT/Native"
DIST="$ROOT/dist"
WORK="$ROOT/.build/release-work"
ENTITLEMENTS="$NATIVE/Footbridge.entitlements"
ENGINE_TAGS="ts_omit_logtail,ts_omit_netlog"
BUNDLE_ID="dev.footbridge.Footbridge"

usage() { echo "usage: $0 [--unsigned | --skip-notarize | --notarize-app-with-xcode]" >&2; exit 2; }
[ "$#" -le 1 ] || usage
UNSIGNED=0
APP_NOTARY=notarytool  # how the app is notarized: notarytool, xcode, or none
case "${1:-}" in
    "") ;;
    --unsigned) UNSIGNED=1; APP_NOTARY=none ;;
    --skip-notarize) APP_NOTARY=none ;;
    --notarize-app-with-xcode) APP_NOTARY=xcode ;;
    *) usage ;;
esac
# Only notarytool can notarize the disk image itself.
DMG_NOTARY=0
[ "$APP_NOTARY" = notarytool ] && DMG_NOTARY=1
[ "$APP_NOTARY" = xcode ] && [ -n "${FOOTBRIDGE_NOTARY_PROFILE:-}" ] && DMG_NOTARY=1

fail() { echo "build-release: $*" >&2; exit 1; }

[ "$(uname -s)" = "Darwin" ] || fail "release builds require macOS"

if [ "$UNSIGNED" = 0 ]; then
    IDENTITY=${FOOTBRIDGE_RELEASE_IDENTITY:-}
    [ -n "$IDENTITY" ] || fail "set FOOTBRIDGE_RELEASE_IDENTITY to a Developer ID Application identity, or pass --unsigned"
    security find-identity -v -p codesigning | grep -F "$IDENTITY" | grep -q "Developer ID Application" \
        || fail "FOOTBRIDGE_RELEASE_IDENTITY does not name a valid Developer ID Application identity"
    if [ "$APP_NOTARY" = notarytool ]; then
        [ -n "${FOOTBRIDGE_NOTARY_PROFILE:-}" ] \
            || fail "set FOOTBRIDGE_NOTARY_PROFILE, or pass --notarize-app-with-xcode or --skip-notarize"
    fi
    if [ "$APP_NOTARY" = xcode ]; then
        command -v xcodebuild >/dev/null || fail "--notarize-app-with-xcode needs Xcode"
    fi
else
    IDENTITY="-"
fi

VERSION=$(/usr/libexec/PlistBuddy -c "Print :CFBundleShortVersionString" "$NATIVE/AppInfo.plist")
BUILD=$(/usr/libexec/PlistBuddy -c "Print :CFBundleVersion" "$NATIVE/AppInfo.plist")
MIN_MACOS=$(/usr/libexec/PlistBuddy -c "Print :LSMinimumSystemVersion" "$NATIVE/AppInfo.plist")
SDK=$(xcrun --sdk macosx --show-sdk-path)
SUFFIX=""
[ "$DMG_NOTARY" = 0 ] && SUFFIX="-DMG-NOT-NOTARIZED"
[ "$APP_NOTARY" = none ] && SUFFIX="-NOT-NOTARIZED"
[ "$UNSIGNED" = 1 ] && SUFFIX="-UNSIGNED"
DMG_NAME="Footbridge-$VERSION-universal$SUFFIX.dmg"

rm -rf "$WORK"
mkdir -p "$WORK" "$DIST"
APP="$WORK/stage/Footbridge.app"

mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Helpers" "$APP/Contents/Resources"
for arch in arm64 x86_64; do
    echo "==> Building native targets ($arch)"
    swift build --package-path "$NATIVE" --configuration release --arch "$arch" --product FootbridgeApp
    swift build --package-path "$NATIVE" --configuration release --arch "$arch" --product footbridge-native-bridge
    BIN=$(swift build --package-path "$NATIVE" --configuration release --arch "$arch" --show-bin-path)
    mkdir -p "$WORK/$arch"
    cp "$BIN/FootbridgeApp" "$BIN/footbridge-native-bridge" "$WORK/$arch/"

    echo "==> Building engine ($arch)"
    GO_ARCH=arm64
    [ "$arch" != x86_64 ] || GO_ARCH=amd64
    # Keep cgo enabled when cross-compiling, with the same SDK deployment target.
    (cd "$ROOT" && MACOSX_DEPLOYMENT_TARGET="$MIN_MACOS" \
        CC="$(xcrun --find clang)" CGO_ENABLED=1 \
        CGO_CFLAGS="$(go env CGO_CFLAGS) -isysroot \"$SDK\" -arch $arch -mmacosx-version-min=$MIN_MACOS" \
        CGO_LDFLAGS="$(go env CGO_LDFLAGS) -isysroot \"$SDK\" -arch $arch -mmacosx-version-min=$MIN_MACOS" \
        GOOS=darwin GOARCH="$GO_ARCH" go build -trimpath -tags "$ENGINE_TAGS" \
        -ldflags "-s -w -X main.version=$VERSION" -o "$WORK/$arch/footbridge-engine" ./engine/cmd/footbridge-engine)

    # Inspect each Go slice before combining them into a universal executable.
    go version -m "$WORK/$arch/footbridge-engine" | grep -q -- "-tags=$ENGINE_TAGS" \
        || fail "$arch engine was built without $ENGINE_TAGS"
    # Intel retains the log hostname in TLS verification even with uploads omitted.
    # Check the compiled logging implementation, not that unrelated string.
    strings -a "$WORK/$arch/footbridge-engine" | grep -q '/logtail/logtail_omit\.go$' \
        || fail "$arch engine is missing the no-op log uploader"
    if strings -a "$WORK/$arch/footbridge-engine" | grep -Eq '/logtail/logtail\.go$|/wgengine/netlog/(netlog|record)\.go$'; then
        fail "$arch engine contains provider log-upload or network-logging code"
    fi
done

echo "==> Assembling bundle"
lipo -create "$WORK/arm64/FootbridgeApp" "$WORK/x86_64/FootbridgeApp" -output "$APP/Contents/MacOS/FootbridgeApp"
for helper in footbridge-native-bridge footbridge-engine; do
    lipo -create "$WORK/arm64/$helper" "$WORK/x86_64/$helper" -output "$APP/Contents/Helpers/$helper"
done
cp "$NATIVE/AppInfo.plist" "$APP/Contents/Info.plist"
SPARKLE_TOOLS="$NATIVE/.build/artifacts/native/Sparkle/bin"
RELEASES="https://github.com/mrahmadt/footbridge/releases"
if [ "$DMG_NOTARY" = 1 ]; then
    PUBLIC_KEY=$("$SPARKLE_TOOLS/generate_keys" --account "$BUNDLE_ID" -p) \
        || fail "create the Footbridge Sparkle signing key before packaging a public release (see CONTRIBUTING.md)"
    [ -n "$PUBLIC_KEY" ] || fail "could not read the public update signing key"
    plutil -insert SUPublicEDKey -string "$PUBLIC_KEY" "$APP/Contents/Info.plist"
    plutil -insert SUFeedURL -string "$RELEASES/latest/download/appcast.xml" "$APP/Contents/Info.plist"
fi
cp "$ROOT/LICENSE" "$ROOT/NOTICE" "$NATIVE/Resources/AppIcon.icns" "$APP/Contents/Resources/"
python3 "$ROOT/Scripts/license-inventory.py" \
    --markdown "$WORK/THIRD_PARTY_LICENSES.md" \
    --notices "$APP/Contents/Resources/ThirdPartyNotices.txt"

for exe in "$APP/Contents/MacOS/FootbridgeApp" "$APP/Contents/Helpers/footbridge-native-bridge" "$APP/Contents/Helpers/footbridge-engine"; do
    lipo "$exe" -verify_arch arm64 x86_64 || fail "$(basename "$exe") is not universal"
    for arch in arm64 x86_64; do
        actual=$(xcrun vtool -arch "$arch" -show-build "$exe" | awk '$1 == "minos" {print $2}')
        [ "$actual" = "$MIN_MACOS" ] || fail "$(basename "$exe") ($arch) targets macOS $actual, expected $MIN_MACOS"
    done
done

echo "==> Signing (identity: $IDENTITY)"
TIMESTAMP=--timestamp
[ "$UNSIGNED" = 0 ] || TIMESTAMP=--timestamp=none
sh "$ROOT/Scripts/embed-sparkle.sh" "$BIN" "$APP" "$IDENTITY" "$TIMESTAMP"
lipo "$APP/Contents/Frameworks/Sparkle.framework/Sparkle" -verify_arch arm64 x86_64 \
    || fail "Sparkle does not support both release architectures"
if [ "$UNSIGNED" = 1 ]; then
    codesign --force --sign - "$APP/Contents/Helpers/footbridge-native-bridge"
    codesign --force --sign - "$APP/Contents/Helpers/footbridge-engine"
    codesign --force --sign - "$APP"
else
    # Inside-out: helpers first, then the app. Only the bridge reads Apple-app data,
    # so only it and the app carry the privacy entitlements; the engine carries none.
    codesign --force --options runtime --timestamp --entitlements "$ENTITLEMENTS" \
        --identifier "$BUNDLE_ID.footbridge-native-bridge" --sign "$IDENTITY" \
        "$APP/Contents/Helpers/footbridge-native-bridge"
    codesign --force --options runtime --timestamp \
        --identifier "$BUNDLE_ID.footbridge-engine" --sign "$IDENTITY" \
        "$APP/Contents/Helpers/footbridge-engine"
    codesign --force --options runtime --timestamp --entitlements "$ENTITLEMENTS" \
        --sign "$IDENTITY" "$APP"
fi
codesign --verify --strict --deep --verbose=2 "$APP"

notarize() {
    echo "==> Notarizing $(basename "$1")"
    xcrun notarytool submit "$1" --keychain-profile "$FOOTBRIDGE_NOTARY_PROFILE" --wait --timeout 2h \
        --output-format json > "$WORK/notary.json" || { cat "$WORK/notary.json" >&2; fail "notarization request failed"; }
    status=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("status",""))' "$WORK/notary.json")
    if [ "$status" != "Accepted" ]; then
        id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("id",""))' "$WORK/notary.json")
        [ -n "$id" ] && xcrun notarytool log "$id" --keychain-profile "$FOOTBRIDGE_NOTARY_PROFILE" >&2 || true
        fail "notarization status: $status"
    fi
}

# Records each executable's signing identifier and entitlements so a re-signed copy can be compared.
signing_summary() {
    for exe in "$1" "$1/Contents/Helpers/footbridge-native-bridge" "$1/Contents/Helpers/footbridge-engine"; do
        codesign -d --verbose=2 "$exe" 2>&1 | grep -E "^(Identifier|TeamIdentifier|Runtime Version)=" \
            | sed 's/^Runtime Version=.*/Runtime=yes/'
        # An empty entitlements dictionary grants nothing, the same as no entitlements.
        codesign -d --entitlements :- "$exe" 2>/dev/null \
            | plutil -convert json -o - - 2>/dev/null | grep -v -x '{}' || echo "no entitlements"
        echo
    done
}

notarize_app_with_xcode() {
    echo "==> Notarizing Footbridge.app with the Apple account signed in to Xcode"
    team=$(codesign -dv "$APP" 2>&1 | sed -n 's/^TeamIdentifier=//p')
    [ -n "$team" ] && [ "$team" != "not set" ] || fail "cannot read the app's signing team"
    archive="$WORK/Footbridge.xcarchive"
    mkdir -p "$archive/Products/Applications" "$archive/dSYMs"
    ditto "$APP" "$archive/Products/Applications/Footbridge.app"
    python3 - "$archive/Info.plist" "$WORK/export-options.plist" "$BUNDLE_ID" "$VERSION" "$BUILD" "$team" <<'PY'
import datetime, plistlib, sys
archive_info, export_options, bundle_id, version, build, team = sys.argv[1:]
with open(archive_info, "wb") as f:
    plistlib.dump({
        "ArchiveVersion": 2,
        "CreationDate": datetime.datetime.now(),
        "Name": "Footbridge",
        "SchemeName": "Footbridge",
        "ApplicationProperties": {
            "ApplicationPath": "Applications/Footbridge.app",
            "Architectures": ["arm64", "x86_64"],
            "CFBundleIdentifier": bundle_id,
            "CFBundleShortVersionString": version,
            "CFBundleVersion": build,
            "SigningIdentity": "Developer ID Application",
            "Team": team,
        },
    }, f)
with open(export_options, "wb") as f:
    plistlib.dump({
        "method": "developer-id",
        "destination": "upload",
        "signingStyle": "manual",
        "signingCertificate": "Developer ID Application",
        "teamID": team,
    }, f)
PY
    signing_summary "$APP" > "$WORK/signing-before.txt"
    xcodebuild -exportArchive -archivePath "$archive" -exportOptionsPlist "$WORK/export-options.plist" \
        -exportPath "$WORK/xcode-upload" -allowProvisioningUpdates > "$WORK/xcode-upload.log" 2>&1 \
        || { tail -n 40 "$WORK/xcode-upload.log" >&2; fail "Xcode could not upload the app for notarization"; }

    # Xcode exports the app only after the notary service accepts it.
    deadline=$(( $(date +%s) + 7200 ))
    until xcodebuild -exportNotarizedApp -archivePath "$archive" -exportPath "$WORK/xcode-notarized" \
            > "$WORK/xcode-notarized.log" 2>&1; do
        if grep -q -i -E "invalid|rejected" "$WORK/xcode-notarized.log"; then
            cat "$WORK/xcode-notarized.log" >&2
            fail "the notary service rejected the app"
        fi
        [ "$(date +%s)" -lt "$deadline" ] || { cat "$WORK/xcode-notarized.log" >&2; fail "notarization timed out"; }
        echo "    waiting for the notary service"
        sleep 30
    done

    rm -rf "$APP"
    ditto "$WORK/xcode-notarized/Footbridge.app" "$APP"
    signing_summary "$APP" > "$WORK/signing-after.txt"
    diff -u "$WORK/signing-before.txt" "$WORK/signing-after.txt" >&2 \
        || fail "Xcode changed the signing identifiers or entitlements"
    codesign --verify --strict --deep "$APP"
    xcrun stapler validate "$APP"
}

# Staple the app itself so it passes Gatekeeper offline after it is copied out of the DMG.
if [ "$APP_NOTARY" = notarytool ]; then
    ditto -c -k --keepParent "$APP" "$WORK/Footbridge.zip"
    notarize "$WORK/Footbridge.zip"
    xcrun stapler staple "$APP"
    xcrun stapler validate "$APP"
elif [ "$APP_NOTARY" = xcode ]; then
    notarize_app_with_xcode
fi
if [ "$APP_NOTARY" != none ]; then
    spctl --assess --type execute --verbose=2 "$APP"
fi

echo "==> Creating disk image"
ln -s /Applications "$WORK/stage/Applications"
rm -f "$DIST/$DMG_NAME"
hdiutil create -volname "Footbridge $VERSION" -srcfolder "$WORK/stage" -fs HFS+ \
    -format UDZO -imagekey zlib-level=9 -ov "$DIST/$DMG_NAME" >/dev/null

if [ "$UNSIGNED" = 0 ]; then
    codesign --force --timestamp --sign "$IDENTITY" "$DIST/$DMG_NAME"
    codesign --verify --verbose=2 "$DIST/$DMG_NAME"
fi
if [ "$DMG_NOTARY" = 1 ]; then
    notarize "$DIST/$DMG_NAME"
    xcrun stapler staple "$DIST/$DMG_NAME"
    xcrun stapler validate "$DIST/$DMG_NAME"
    spctl --assess --type open --context context:primary-signature --verbose=2 "$DIST/$DMG_NAME"
    # Sign the final stapled bytes. Keep older and testing DMGs out of this feed.
    mkdir "$WORK/feed"
    cp "$DIST/$DMG_NAME" "$WORK/feed/"
    "$SPARKLE_TOOLS/generate_appcast" --account "$BUNDLE_ID" --maximum-deltas 0 \
        --download-url-prefix "$RELEASES/download/v$VERSION/" "$WORK/feed"
    "$SPARKLE_TOOLS/sign_update" --account "$BUNDLE_ID" --verify "$WORK/feed/appcast.xml"
    cp "$WORK/feed/appcast.xml" "$DIST/appcast.xml"
fi

cp "$WORK/THIRD_PARTY_LICENSES.md" "$DIST/THIRD_PARTY_LICENSES-$VERSION.md"
(cd "$DIST" && shasum -a 256 "$DMG_NAME" > "$DMG_NAME.sha256")

echo
echo "Built $DIST/$DMG_NAME (version $VERSION, build $BUILD)"
if [ "$DMG_NOTARY" = 1 ]; then
    echo "Signed with Developer ID; the app and the disk image are notarized and stapled."
elif [ "$APP_NOTARY" = xcode ]; then
    echo "NOT RELEASE-READY: the app is notarized and stapled, but the disk image is not notarized."
    echo "Set FOOTBRIDGE_NOTARY_PROFILE to notarize the disk image as well."
else
    echo "NOT RELEASE-READY: this image is not notarized${SUFFIX:+ ($SUFFIX)}."
fi
