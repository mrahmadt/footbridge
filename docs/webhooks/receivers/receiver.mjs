#!/usr/bin/env node
// Minimal Footbridge webhook receiver using only Node.js built-in modules
// (Node 18 or later).
//
//   FOOTBRIDGE_WEBHOOK_SECRET=whsec_... node receiver.mjs [port]
//
// During secret rotation, set FOOTBRIDGE_WEBHOOK_SECRET to both secrets separated by
// a space; requests signed with either are accepted. Serve it behind HTTPS.
// Processed event IDs are kept in memory here; use durable storage in
// production so a restart does not process a retried event twice.

import { createHmac, timingSafeEqual } from "node:crypto";
import { createServer } from "node:http";

const MAX_BODY = 1 << 20;
const TOLERANCE_SECONDS = 5 * 60;

export function parseSecrets(value) {
  const secrets = (value ?? "").split(/\s+/).filter(Boolean).map((item) => {
    if (!item.startsWith("whsec_")) throw new Error("webhook secrets start with whsec_");
    return Buffer.from(item.slice("whsec_".length), "base64");
  });
  if (secrets.length === 0) throw new Error("set FOOTBRIDGE_WEBHOOK_SECRET");
  return secrets;
}

export function verify(secrets, webhookId, timestamp, body, header, now = Math.floor(Date.now() / 1000)) {
  if (!/^\d+$/.test(timestamp ?? "")) return false;
  const ts = Number(timestamp);
  if (Math.abs(now - ts) > TOLERANCE_SECONDS) return false;
  const signed = Buffer.concat([Buffer.from(`${webhookId}.${ts}.`), body]);
  const candidates = (header ?? "").split(" ").filter(Boolean).map((c) => Buffer.from(c));
  return secrets.some((secret) => {
    const expected = Buffer.from(`v1,${createHmac("sha256", secret).update(signed).digest("base64")}`);
    return candidates.some((c) => c.length === expected.length && timingSafeEqual(c, expected));
  });
}

// Replace with your own processing. Throw to have Footbridge retry.
async function handleEvent(event) {
  const d = event.data;
  console.log(`${event.event_type} ${event.event_id} ${d.subject ?? d.message ?? d.chat_id ?? ""}`);
}

export function createReceiver(secrets, processed = new Set()) {
  return createServer((req, res) => {
    const reply = (status) => res.writeHead(status, { "Content-Length": "0" }).end();
    if (req.method !== "POST") return reply(405);
    const chunks = [];
    let size = 0;
    req.on("data", (chunk) => {
      size += chunk.length;
      if (size > MAX_BODY) {
        reply(413);
        req.destroy();
      } else chunks.push(chunk);
    });
    req.on("end", async () => {
      if (res.writableEnded) return;
      const body = Buffer.concat(chunks);
      const h = req.headers;
      if (!verify(secrets, h["webhook-id"] ?? "", h["webhook-timestamp"], body, h["webhook-signature"])) return reply(401);
      let event;
      try {
        event = JSON.parse(body.toString("utf8"));
      } catch {
        return reply(400);
      }
      if (!String(event.schema_version ?? "").startsWith("1.")) return reply(422);
      if (processed.has(event.event_id)) return reply(200);
      try {
        await handleEvent(event);
      } catch (err) {
        console.error(`processing ${event.event_id} failed: ${err.message}`);
        return reply(500);
      }
      processed.add(event.event_id);
      reply(204);
    });
  });
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const port = Number(process.argv[2] ?? 8787);
  createReceiver(parseSecrets(process.env.FOOTBRIDGE_WEBHOOK_SECRET)).listen(port, "127.0.0.1", () => {
    console.log(`listening on http://127.0.0.1:${port}`);
  });
}
