#!/usr/bin/env python3
"""Minimal Footbridge webhook receiver using only the Python standard library.

Usage:
    FOOTBRIDGE_WEBHOOK_SECRET=whsec_... python3 receiver.py [--port 8787]

During secret rotation, set FOOTBRIDGE_WEBHOOK_SECRET to both secrets separated by
a space; requests signed with either are accepted.

Serve it behind HTTPS (a reverse proxy or tunnel you control). Footbridge only
sends to plain-HTTP or private-network destinations that the Mac owner has
explicitly approved.
"""

import argparse
import base64
import hashlib
import hmac
import json
import os
import sqlite3
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MAX_BODY = 1 << 20
TOLERANCE_SECONDS = 5 * 60


def parse_secrets(value):
    secrets = []
    for item in value.split():
        if not item.startswith("whsec_"):
            raise ValueError("webhook secrets start with whsec_")
        secrets.append(base64.b64decode(item[len("whsec_"):]))
    if not secrets:
        raise ValueError("set FOOTBRIDGE_WEBHOOK_SECRET")
    return secrets


def verify(secrets, webhook_id, timestamp, body, header, now=None):
    """Return True when header carries a valid signature for these bytes."""
    try:
        ts = int(timestamp)
    except (TypeError, ValueError):
        return False
    now = int(time.time()) if now is None else now
    if abs(now - ts) > TOLERANCE_SECONDS:
        return False
    signed = webhook_id.encode() + b"." + str(ts).encode() + b"." + body
    for secret in secrets:
        expected = "v1," + base64.b64encode(hmac.new(secret, signed, hashlib.sha256).digest()).decode()
        for candidate in (header or "").split():
            if hmac.compare_digest(candidate, expected):
                return True
    return False


class Store:
    """Remembers processed event IDs so retries are handled once."""

    def __init__(self, path):
        self.db = sqlite3.connect(path, check_same_thread=False, isolation_level=None)
        self.db.execute("CREATE TABLE IF NOT EXISTS processed (event_id TEXT PRIMARY KEY, at INTEGER)")

    def seen(self, event_id):
        return self.db.execute("SELECT 1 FROM processed WHERE event_id = ?", (event_id,)).fetchone() is not None

    def mark(self, event_id):
        self.db.execute("INSERT OR IGNORE INTO processed VALUES (?, ?)", (event_id, int(time.time())))


def handle_event(event):
    """Replace with your own processing. Raise to have Footbridge retry."""
    data = event["data"]
    summary = data.get("subject") or data.get("message") or data.get("chat_id") or ""
    print(f'{event["event_type"]} {event["event_id"]} {summary}', flush=True)


def make_handler(secrets, store):
    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            length = int(self.headers.get("Content-Length") or 0)
            if length <= 0 or length > MAX_BODY:
                return self.reply(413 if length > MAX_BODY else 400)
            body = self.rfile.read(length)
            ok = verify(
                secrets,
                self.headers.get("webhook-id", ""),
                self.headers.get("webhook-timestamp"),
                body,
                self.headers.get("webhook-signature"),
            )
            if not ok:
                return self.reply(401)
            try:
                event = json.loads(body)
            except ValueError:
                return self.reply(400)
            if not str(event.get("schema_version", "")).startswith("1."):
                return self.reply(422)
            event_id = event["event_id"]
            if store.seen(event_id):
                return self.reply(200)
            try:
                handle_event(event)
            except Exception as exc:  # noqa: BLE001 - report and let the sender retry
                print(f"processing {event_id} failed: {exc}", file=sys.stderr, flush=True)
                return self.reply(500)
            store.mark(event_id)
            return self.reply(204)

        def reply(self, status):
            self.send_response(status)
            self.send_header("Content-Length", "0")
            self.end_headers()

        def log_message(self, *args):
            pass

    return Handler


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=8787)
    parser.add_argument("--db", default="processed-events.sqlite")
    args = parser.parse_args()
    secrets = parse_secrets(os.environ.get("FOOTBRIDGE_WEBHOOK_SECRET", ""))
    server = ThreadingHTTPServer((args.host, args.port), make_handler(secrets, Store(args.db)))
    print(f"listening on http://{args.host}:{args.port}", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
