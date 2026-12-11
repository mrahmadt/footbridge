#!/usr/bin/env python3
"""Verify automatic on-quit installation in a disposable app, with no release credentials."""

import base64
import functools
import http.server
import os
from pathlib import Path
import plistlib
import subprocess
import tempfile
import threading
import time
import urllib.parse
import uuid

ROOT = Path(__file__).resolve().parents[2]
NATIVE = ROOT / "Native"
TOOLS = NATIVE / ".build/artifacts/native/Sparkle/bin"


def run(*args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)


def main(work):
    feed = work / "feed"
    feed.mkdir()
    requests = []

    class Handler(http.server.SimpleHTTPRequestHandler):
        def do_GET(self):
            requests.append(urllib.parse.urlsplit(self.path).path)
            super().do_GET()

    handler = functools.partial(Handler, directory=feed)
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            exercise(work, feed, f"http://127.0.0.1:{server.server_port}/", requests)
        finally:
            server.shutdown()
            thread.join()


def exercise(work, feed, url, requests):
    identifier = "dev.footbridge.fixture." + uuid.uuid4().hex
    app = work / "installed/UpdateFixture.app"
    contents = app / "Contents"
    macos = contents / "MacOS"
    macos.mkdir(parents=True)
    (contents / "Resources").mkdir()
    bin_dir = subprocess.check_output(["swift", "build", "--package-path", NATIVE, "--show-bin-path"], text=True).strip()
    run("swiftc", "-parse-as-library", "-F", bin_dir, "-framework", "Sparkle", "-Xlinker", "-rpath",
        "-Xlinker", "@executable_path/../Frameworks", NATIVE / "Sources/FootbridgeApp/ReleaseUpdates.swift",
        ROOT / "Scripts/tests/UpdateFixture.swift", "-o", macos / "UpdateFixture")
    run("sh", ROOT / "Scripts/embed-sparkle.sh", bin_dir, app, "-", "--timestamp=none")

    seed = work / "fixture-key"
    seed.write_bytes(base64.b64encode(os.urandom(32)))
    public_key = subprocess.check_output(["swift", "-e", """
import CryptoKit
import Foundation
let seed = try Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1]))
let key = try Curve25519.Signing.PrivateKey(rawRepresentation: Data(base64Encoded: seed)!)
print(key.publicKey.rawRepresentation.base64EncodedString())
""", seed], text=True).strip()
    info = plistlib.loads((NATIVE / "AppInfo.plist").read_bytes())
    info.update(CFBundleExecutable="UpdateFixture", CFBundleName="UpdateFixture", CFBundleIdentifier=identifier,
                SUPublicEDKey=public_key, SUFeedURL=url + "appcast.xml",
                NSAppTransportSecurity={"NSAllowsLocalNetworking": True})
    plist = contents / "Info.plist"
    archive = feed / "UpdateFixture.dmg"
    for build in (2, 1):
        info.update(CFBundleVersion=str(build), CFBundleShortVersionString=f"1.0.{build}")
        plist.write_bytes(plistlib.dumps(info))
        run("codesign", "--force", "--sign", "-", app)
        if build == 2:
            run("hdiutil", "create", "-quiet", "-format", "UDZO", "-srcfolder", app.parent, archive)

    run(TOOLS / "generate_appcast", "--ed-key-file", seed, "--download-url-prefix", url, feed)
    appcast = feed / "appcast.xml"
    run(TOOLS / "sign_update", "--ed-key-file", seed, "--verify", appcast)
    try:
        run(macos / "UpdateFixture", "--verify-choices", timeout=10)
        assert not requests
        run("defaults", "delete", identifier)
        for path in (appcast, archive):
            original = path.read_bytes()
            invalid = (original.replace(b"1.0.2", b"1.0.3") if path == appcast
                       else original[:1] + bytes([original[1] ^ 1]) + original[2:])
            assert invalid != original
            path.write_bytes(invalid)
            requests.clear()
            run(macos / "UpdateFixture", "--expect-rejection", timeout=60)
            assert "/appcast.xml" in requests and ("/UpdateFixture.dmg" in requests) == (path == archive)
            assert plistlib.loads(plist.read_bytes())["CFBundleVersion"] == "1"
            print(f"Verified: rejected modified {path.name} without installing.")
            path.write_bytes(original)
            run("defaults", "delete", identifier)

        run(macos / "UpdateFixture", timeout=90)
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            if plist.is_file() and plistlib.loads(plist.read_bytes())["CFBundleVersion"] == "2":
                run("codesign", "--verify", "--deep", "--strict", app)
                print("Verified: build 1 automatically downloaded build 2 and installed it on quit.")
                return
            time.sleep(0.2)
        raise RuntimeError("The installed build did not change.")
    finally:
        subprocess.run(["defaults", "delete", identifier], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="footbridge-update-") as directory:
        main(Path(directory))
