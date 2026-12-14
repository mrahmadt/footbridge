#!/bin/sh
# Packs the footbridge-engine stdio relay from a built Footbridge.app into an
# MCP Bundle (.mcpb) for MCP directories and MCPB-aware clients.
#
# Usage: Scripts/package-mcpb.sh /path/to/Footbridge.app [output-dir]
#
# Pass the signed, notarized app from a release build so the bundled relay keeps
# its Developer ID signature. Needs Node.js (npx) to run @anthropic-ai/mcpb.
set -eu

app="${1:?usage: package-mcpb.sh /path/to/Footbridge.app [output-dir]}"
out="${2:-dist}"
root="$(cd "$(dirname "$0")/.." && pwd)"
engine="$app/Contents/Helpers/footbridge-engine"

[ -x "$engine" ] || { echo "no footbridge-engine in $app" >&2; exit 1; }
codesign --verify --strict "$engine"

version="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$app/Contents/Info.plist")"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

mkdir -p "$stage/server" "$out"
cp "$engine" "$stage/server/footbridge-engine"
cp "$root/docs/images/logo-512.png" "$stage/icon.png"
sed "s/\"version\": \"[^\"]*\"/\"version\": \"$version\"/" "$root/integrations/mcpb/manifest.json" > "$stage/manifest.json"

npx -y @anthropic-ai/mcpb@2.1.2 validate "$stage/manifest.json"
architectures=$(lipo -archs "$engine")
case "$architectures" in
    "arm64 x86_64" | "x86_64 arm64") architecture=universal ;;
    arm64 | x86_64) architecture="$architectures" ;;
    *) echo "unsupported relay architectures: $architectures" >&2; exit 1 ;;
esac
bundle="$out/footbridge-$version-darwin-$architecture.mcpb"
npx -y @anthropic-ai/mcpb@2.1.2 pack "$stage" "$bundle"
shasum -a 256 "$bundle"
