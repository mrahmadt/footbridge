# Contributing to Footbridge

Thanks for helping. This guide covers building, testing, and the rules every change must follow.

## Layout

| Path | Contents |
|---|---|
| `Native/` | Swift package: the menu-bar app (`FootbridgeApp`) and the native bridge (`FootbridgeNative`, `footbridge-native-bridge`) that talks to EventKit, Contacts, MapKit, the apps' scripting interfaces, and the read-only Messages and Mail readers. Location is the exception: the app reads it, because macOS doesn't extend the app's Location Services access to the bridge |
| `engine/` | Go engine: MCP server and transports, client identity and grants, OAuth, tool definitions, interactive views, webhooks, private-network and remote access |
| `engine/internal/apps/views/` | MCP Apps views, embedded into the engine |
| `Scripts/` | Development build, release build, and license inventory |
| `docs/` | User and developer documentation |

## Requirements

- A Mac with Apple silicon running macOS 14 or later.
- Xcode 15 or later. Development and CI currently use Xcode 26.
- Go 1.27.4 or later.
- Python 3, for the license inventory.

## Build and test

The engine builds with two tags that leave out Tailscale's log upload and network logging. Always use them:

```sh
gofmt -l engine/
go vet -tags ts_omit_logtail,ts_omit_netlog ./engine/...
go test -race -count=1 -timeout 600s -tags ts_omit_logtail,ts_omit_netlog ./engine/...

swift build --package-path Native
swift test --package-path Native
```

`gofmt -l` must print nothing. CI runs the same commands; see `.github/workflows/ci.yml`.

## Run a development build

```sh
Scripts/build-development-app.sh --install
open ~/Applications/Footbridge.app
```

macOS ties privacy permissions to the code signature. The script signs with `FOOTBRIDGE_SIGN_IDENTITY` if set, or with the first Apple Development identity in your keychain. Without one, the build is ad-hoc signed and loses its permissions on every rebuild.

## Release build

```sh
Scripts/build-release.sh --unsigned
```

This builds an ad-hoc signed disk image in `dist/` for testing. Its name ends in `UNSIGNED` and it isn't for distribution. A release build needs a Developer ID Application identity in `FOOTBRIDGE_RELEASE_IDENTITY` and a notarytool keychain profile in `FOOTBRIDGE_NOTARY_PROFILE`; see the comments at the top of the script. `--notarize-app-with-xcode` notarizes the app through the Apple account signed in to Xcode instead; without a notary profile the disk image stays unnotarized and its name ends in `DMG-NOT-NOTARIZED`. Never commit credentials or print them in logs.

The application icon is drawn by `Scripts/make-app-icon.swift`. After changing the drawing, run `swift Scripts/make-app-icon.swift` and commit the regenerated `Native/Resources/AppIcon.icns`. The menu-bar glyph in `Native/Sources/FootbridgeApp/MenuBarIcon.swift` draws the same bridge and keystone shapes; update it when the mark changes.

### Publishing updates

1. Once on the release Mac, run `swift build --package-path Native` and `Native/.build/artifacts/native/Sparkle/bin/generate_keys --account dev.footbridge.Footbridge`. Keep the private Ed25519 key in Keychain and back it up securely. Do not commit it. The release builder reads the public key for the app; the Sparkle tools use the private key for signing.
2. Set `CFBundleShortVersionString` (`X.Y.Z`) and **increase `CFBundleVersion`** in `Native/AppInfo.plist`. About displays both; Sparkle compares build numbers. Run the signed, notarized release build. Only that build embeds the feed URL and public key before signing, and generates `dist/appcast.xml` against the final stapled DMG.
3. Attach `appcast.xml`, `Footbridge-X.Y.Z-arm64.dmg`, and its checksum to **the same draft GitHub Release** with tag `vX.Y.Z`. Publish as **Latest** only once all assets are attached. The app requests `https://github.com/mrahmadt/footbridge/releases/latest/download/appcast.xml`; the signed feed points to the immutable tag's DMG. Both must be publicly readable without credentials. Never edit the generated XML or replace the DMG after signing.

Ad-hoc, development, and non-notarized disk images are notice-only. They never generate a publishable update feed. To exercise installation locally without a production key or changing an installed Footbridge, run `swift build --package-path Native` followed by `python3 Scripts/tests/signed-update.py`.

## Dependencies

All dependencies must have licenses compatible with Apache-2.0. After adding, removing, or updating a Go module, regenerate the inventory and commit it:

```sh
python3 Scripts/license-inventory.py --markdown THIRD_PARTY_LICENSES.md
```

CI fails if `THIRD_PARTY_LICENSES.md` is out of date. Update `NOTICE` when a dependency requires attribution there.

## Rules for changes

- **Authorization is enforced in the engine.** Every path that reaches an integration (tool calls, low-context dispatch, resources, interactive actions, attachments, and webhooks) must check the client's grant and the global integration switch on every request. Hiding a tool isn't authorization. Add a test that a client without the grant is refused.
- **Prefer public Apple frameworks.** Use a public framework when one can do the operation. Otherwise use the app's scripting interface or a command Apple documents, and read an app's database only when neither can provide the data. Never use private frameworks. [AGENTS.md](AGENTS.md) gives the full order and the checks to make.
- **Never write to an Apple app's database.** The Messages and Mail readers open their databases read-only. Changes go through public frameworks or the app's scripting interface.
- **Report, don't guess.** Unknown database schemas and content formats return `unsupported_schema` or `unsupported_format`. Missing permissions return a permission error, never an empty result.
- **Never retry a write automatically** after a timeout or an unknown outcome.
- **Pass values to scripts as parameters**, never by building script text from client input. Don't add tools that run arbitrary scripts or shell commands.
- **Don't log content or secrets.** Logs and audit records hold metadata only: no message text, keys, tokens, or attachment contents.
- **Keep the app-level grant model.** Grants are per integration, not per action.
- **Request only needed permissions.** Don't add Accessibility, Screen Recording, or similar permissions.
- **Write your own code.** Contributions must be your own work or properly licensed, and must keep required license notices. Don't copy code, text, or assets from other products.
- **Use synthetic test data.** Fixtures and test evidence must never contain real personal data or credentials.

Update the documentation in `docs/` when behavior changes, and the [requirements-to-tests matrix](docs/requirements-to-tests.md) when evidence changes.

## License

By contributing, you agree that your contributions are licensed under the [Apache License 2.0](LICENSE).
