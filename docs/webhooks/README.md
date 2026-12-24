# Mail, Messages and WhatsApp webhooks

Footbridge can notify your own HTTPS service when new mail, a new SMS or iMessage, or a new WhatsApp message arrives on this Mac. Each subscription belongs to one client, covers one integration, and delivers JSON to one destination you approve.

Webhooks are optional and off until you create a subscription in **Settings → Webhooks**.

- [Request format](#request-format)
- [Verifying a request](#verifying-a-request)
- [What a payload contains](#what-a-payload-contains)
- [Delivery, retries and replay](#delivery-retries-and-replay)
- [How new messages are detected](#how-new-messages-are-detected)
- [Destination rules](#destination-rules)
- [Access control](#access-control)
- [Limits](#limits)

## Request format

Every delivery is an HTTP `POST` with a JSON body that matches [`schema/event-v1.schema.json`](schema/event-v1.schema.json). Examples generated from real delivered payloads are in [`examples/`](examples/).

| Header | Value |
|---|---|
| `Content-Type` | `application/json` |
| `User-Agent` | `Footbridge-Webhooks/1` |
| `webhook-id` | Delivery ID. Repeated on retries of the same delivery; a manual replay gets a new one. |
| `webhook-timestamp` | Unix time in seconds when this attempt was signed. |
| `webhook-signature` | One or more space-separated `v1,<base64>` signatures. |
| `Footbridge-Event-ID` | The event's stable ID, the same as `event_id` in the body. |
| `Footbridge-Event-Type` | `mail.message.received`, `messages.message.received`, `whatsapp.message.received` or `webhook.test`. |
| `Footbridge-Attempt` | Attempt number for this delivery, starting at 1. |
| `Footbridge-Replay-Of` | Present only on a manual replay: the original delivery ID. |

The response body is ignored, and only the first 64 KiB is read. Respond with any `2xx` status once you have stored or processed the event.

### Event identity

`event_id` identifies the message, not the delivery attempt. It stays the same across retries and manual replays and is never reused for a different message. **Delivery is at-least-once:** a receiver can see the same event more than once, for example when it processed a request but the response was lost. Deduplicate on `event_id`.

`occurred_at` is the time recorded by Mail, Messages or WhatsApp, or `null` when the source does not provide one. `observed_at` is when Footbridge first saw the message on this Mac. The difference includes the time Apple's or WhatsApp's services took to sync the message to the Mac, which Footbridge does not control.

### Versioning

`schema_version` is `"1.0"`. Changes within major version 1 only add fields or `event_type` values, so a 1.x receiver must ignore fields it does not recognise. A receiver should reject a different major version instead of guessing.

## Verifying a request

Each subscription has its own signing secret, shown once when you create or rotate it. The secret looks like `whsec_` followed by base64 of 32 random bytes. The signing scheme is compatible with the open [Standard Webhooks](https://www.standardwebhooks.com/) specification, so its libraries can verify Footbridge requests.

To verify a request:

1. Read the **raw request bytes** before parsing JSON. Re-serialized JSON will not verify.
2. Reject the request if `webhook-timestamp` is more than 5 minutes from your clock.
3. Base64-decode the part of the secret after `whsec_`.
4. Compute `HMAC-SHA256(key, "<webhook-id>.<webhook-timestamp>.<raw body>")` and base64-encode it.
5. Accept the request if any `v1,` entry in `webhook-signature` matches, using a constant-time comparison.
6. Parse the JSON, check that `schema_version` starts with `1.`, and skip events whose `event_id` you have already processed.

Reference receivers that follow these steps use only their language's standard library:

- [`receivers/receiver.py`](receivers/receiver.py): Python 3.9 or later.
- [`receivers/receiver.mjs`](receivers/receiver.mjs): Node.js 18 or later.

```sh
FOOTBRIDGE_WEBHOOK_SECRET='whsec_…' python3 receivers/receiver.py --port 8787
FOOTBRIDGE_WEBHOOK_SECRET='whsec_…' node receivers/receiver.mjs 8787
```

Both return `401` for a bad signature or stale timestamp, `400` for invalid JSON, `413` for a body over 1 MiB, `422` for an unsupported major version, `200` for an event already processed, and `204` after successful processing. They record an `event_id` as processed only after the handler succeeds, so a failure is retried. Put them behind HTTPS before using them outside the Mac.

### Rotating a secret

**Rotate secret** creates a new secret immediately. For the next 24 hours each request carries two signatures, one per secret. Configure the receiver with both secrets separated by a space (`FOOTBRIDGE_WEBHOOK_SECRET='whsec_new whsec_old'`) and remove the old one within that window.

Secrets are encrypted at rest with a key held in the macOS Keychain and never appear in logs or diagnostics. Until Footbridge unlocks that key after launch, deliveries wait without using up retry attempts.

## What a payload contains

Subscriptions are **metadata-only by default**. Metadata is personal data too: decide whether your destination should receive it before you subscribe.

| Field | Mail | Messages | WhatsApp |
|---|---|---|---|
| `source.integration` | `mail` | `messages` | `whatsapp` |
| `source.account_id` | Mail account identifier, or `null` when unavailable | `null` | `null` |
| `source.instance_id` | Random ID for this Footbridge installation | Same | Same |
| `data.message_id` | Local message ID accepted by `mail_get_messages`, `mail_get_thread` and `mail_get_attachment` | Local message ID | Message ID, the same one `whatsapp_get_chat` and `whatsapp_get_unread` return |
| `data.mailbox` | Mailbox path, such as `INBOX` | — | — |
| `data.subject` | **Subject line** | — | — |
| `data.from`, `data.to`, `data.cc` | **Names and email addresses** | — | — |
| `data.chat_id` | — | **Conversation identifier** | **Chat identifier** accepted by `whatsapp_get_chat` |
| `data.reply_to_message_id` | — | The ID of the message being replied to, when available | — |
| `data.chat_name`, `data.is_group` | — | — | **Contact or group name** as WhatsApp stores it, and whether the chat is a group |
| `data.sender` | — | **Handle (phone number or email)** and, only if available and the receiving client still has Contacts access, the contact name. Otherwise `name` is `null`. This is checked again for retries and replay. | **Name and phone number** as WhatsApp stores them; either can be `null`. Names come from WhatsApp, not from Contacts, so they don't depend on a Contacts grant. |
| `data.service` | — | `imessage`, `sms`, `rcs` or `null` | — |
| `data.kind` | — | — | `text`, `image`, `video`, `voice`, `audio`, `document`, `sticker`, `contact`, `location`, `link` or `other`. Treat values you don't recognise as `other`. |
| `data.attachment_count` | Count, or `null` when Mail has not indexed attachments yet | Count | — |
| `data.body_state`, `data.body` | See below | See below | See below |

The fields in bold identify people or reveal what a conversation is about. Treat the whole payload as sensitive.

### Message bodies

Message text is sent only when you turn on **Include message text** for a subscription. `body` is always present and is `null` unless that option is on and the text is available.

`body_state` tells the receiver why:

| `body_state` | Meaning |
|---|---|
| `not_requested` | The subscription is metadata-only. |
| `available` | `body.text` holds plain text, at most 64,000 characters. `body.truncated` is `true` when the message was longer. |
| `unavailable` | The subscription asked for text, but none could be read. This happens when Mail has not downloaded the message, the text is stored in a format Footbridge does not read, the message has only attachments, or a WhatsApp chat was hidden or locked before the delivery was sent. |

If text is not readable when a message is first seen, Footbridge waits up to 30 seconds for it before delivering with `unavailable`. HTML mail is converted to plain text. Turning the option on or off affects deliveries that have not been sent yet.

For WhatsApp, a photo, video or document delivers its caption, or empty text when it has none. A voice message's text starts with 🎤 so a receiver can tell it from typed text. On macOS 26 or later it's a transcript made on this Mac, such as `🎤 See you at eight`, in the language chosen in the WhatsApp row of **Settings › Integrations**. If WhatsApp hasn't downloaded the voice message yet, Footbridge waits up to 2 minutes for it before sending the delivery. Otherwise the text says why there's no transcript, such as `🎤 [Voice message, 0:12, not downloaded on this Mac]`. Transcripts can contain mistakes.

### Attachments

Payloads never contain attachment contents or file paths. Mail attachments can be fetched with the `mail_get_attachment` tool by a client that has the Mail integration. For Messages, the Messages tools return attachment names, types and sizes, but not their contents. For WhatsApp, `data.kind` says what kind of message it was, and a client with the WhatsApp integration can fetch a photo with `whatsapp_get_attachment`.

## Delivery, retries and replay

Footbridge stores each new event and its queued deliveries in a local database, in the same transaction that advances its read position in Mail, Messages or WhatsApp. A crash or restart resumes from the last committed position, so an event that was seen is either delivered, retried, or visibly marked failed or cancelled.

| Response | Result |
|---|---|
| `2xx` | Delivered. |
| `408`, `425`, `429`, `5xx`, timeout or network error | Retried. A `Retry-After` header is honoured, up to 1 hour. |
| `3xx` | Failed (`redirect_rejected`). Redirects are never followed. |
| Other `4xx` | Failed (`rejected_by_receiver`). |

Retries back off from 5 seconds, doubling up to 1 hour, with random jitter. A delivery stops retrying after 72 hours or 80 attempts, whichever comes first (`retry_window_exhausted`). Each attempt times out after 15 seconds. At most 4 deliveries run at once, and only one at a time per subscription.

A delivery is in one of these states:

| State | Reasons |
|---|---|
| `pending` | Waiting for its next attempt. `last_error` explains a postponement, such as `destination:destination_private` when the host now resolves to a disallowed address. |
| `delivered` | The receiver returned `2xx`. |
| `failed` | `rejected_by_receiver`, `redirect_rejected`, `retry_window_exhausted`, `event_expired`, `destination_invalid`, `configuration_unreadable` |
| `cancelled` | `subscription_deleted`, `subscription_disabled`, `client_revoked`, `client_removed`, `integration_disabled`, `filter_changed` |

**Settings → Webhooks → Deliveries** lists recent deliveries, including failed ones. **Replay** sends a failed or delivered event again with a new `webhook-id`, the same `event_id`, and a `Footbridge-Replay-Of` header. **Send test** delivers a `webhook.test` event without reading Mail, Messages or WhatsApp.

Events and delivery records are kept for 14 days, then deleted. An event still pending delivery is not deleted early. Message bodies are read from the source when a delivery is attempted; they are not stored in Footbridge's queue.

## How new messages are detected

Apple does not provide a public API that announces new mail or messages to other apps, and WhatsApp for Mac offers none either. Footbridge reads the Mail, Messages and WhatsApp databases **read-only** and checks them for new rows:

- Filesystem notifications trigger incremental database reads. Notifications are combined in fixed 250 ms windows, so a burst of writes does not start a read for every write and continuous activity does not keep postponing detection.
- Footbridge watches the database directories, including the SQLite write-ahead logs (`-wal`). It repairs monitoring after a database or directory is replaced and discovers new Mail version directories. Shared-memory-only (`-shm`) notifications and unrelated files do not trigger reads.
- Notifications are hints, not messages. The scanner reads committed rows above its saved position and applies the same receipt filters and deduplication as periodic checks.
- A lightweight file check still runs every 5 seconds. It scans for new rows when the files change, when an earlier scan has unfinished work, or at least once every 60 seconds. This recovers missed notifications; filesystem monitoring does not remove periodic checks.
- If monitoring fails, polling continues, Settings shows a warning, and monitoring is retried automatically. Source-read errors still back off up to once a minute, even if more file notifications arrive.
- Monitoring is active only for enabled, authorized subscriptions while the encryption key is unlocked. Revoking access or removing the last subscription stops it.
- Detection runs only while you are logged in and Footbridge is open. While the Mac is asleep, nothing is detected or delivered; missed messages are caught up after it wakes. By default, Footbridge prevents idle sleep on a plugged-in Mac while the service runs. You can turn this off in **Settings › Server**.

Each active source needs its own folder: `~/Library/Mail` for Mail or `~/Library/Messages` for Messages. On macOS 27.3 or later, you can allow just that folder. Earlier versions require **Full Disk Access**. WhatsApp's data is in its app group container (`~/Library/Group Containers/group.net.whatsapp.WhatsApp.shared`): allow Footbridge when macOS asks whether it may access data from other apps, or turn on **Full Disk Access**. Without access, that source's subscriptions stay idle and Settings shows why.

What counts as a newly received message:

- **Not messages you send.** Messages marked as sent by you, and Mail from your own account addresses, are skipped. If Mail can't provide account addresses, Mail detection pauses without advancing the checkpoint. Settings shows why, and detection retries automatically.
- **Not what the WhatsApp tools leave out.** Messages in hidden, locked or removed WhatsApp chats, broadcast lists, status updates and channels, WhatsApp system notices such as "joined the group", and message types with neither text nor a file are not sent. These are the same messages `whatsapp_get_unread` leaves out.
- **Not drafts or housekeeping mailboxes.** Mail in mailboxes named Sent, Sent Messages, Sent Items, Sent Mail, Drafts, Draft, Outbox, Trash, Deleted Messages, Deleted Items, Bin, Junk, Junk E-mail, Junk Email or Spam is skipped.
- **Not history.** Creating the first subscription records the current position; existing mail and messages are not sent. Messages dated more than 6 hours before the newest message already seen, such as a new account syncing its history, WhatsApp for Mac syncing chat history after you link it, or an imported mailbox, are skipped as historical. Footbridge does not offer a backfill of older messages in this version.
- **Not deleted messages.** A message deleted before it could be delivered is skipped.
- **Each message once.** A message seen again, for example after it moves mailbox, keeps its original `event_id` and is not announced twice. WhatsApp messages are recognised by their chat and WhatsApp's own message ID, not by database row.

After a restart or wake, messages that arrived while Footbridge was not running are delivered if they arrived within the last 7 days. If a longer gap occurs, or a source rebuilds its database, Footbridge starts again from the current position and shows the gap (`catch_up_window_exceeded` or `source_reset`) in Settings instead of skipping it silently.

### Messages prerequisites

Messages on this Mac must be signed in to your Apple Account. For SMS and RCS from non-Apple phones, turn on **Text Message Forwarding** for this Mac on your iPhone (Settings → Apps → Messages → Text Message Forwarding). The Mac does not receive carrier SMS on its own; a text appears only after your iPhone forwards it. See [Apple's instructions](https://support.apple.com/en-us/102545).

### WhatsApp prerequisites

[WhatsApp for Mac](https://apps.apple.com/app/id310633997) must be installed, linked to your phone, and turned on in **Settings › Integrations**, and the subscribing client needs the WhatsApp grant. Footbridge sees a message only after WhatsApp for Mac has stored it on this Mac. If WhatsApp for Mac isn't running, messages are delivered after you open it and it syncs them, if they're within the 7-day catch-up window.

If WhatsApp for Mac isn't installed, WhatsApp isn't offered in **Settings › Webhooks**. If you remove it, Footbridge turns the WhatsApp integration off and queued WhatsApp deliveries are cancelled with `integration_disabled`.

WhatsApp doesn't document how it stores data, so a WhatsApp update can change it. If that happens, **Settings › Webhooks** shows that this version of WhatsApp isn't supported and nothing is detected until Footbridge is updated. Footbridge never guesses at a changed format.

### Latency

Latency is measured from when a message is present in the local Mail, Messages or WhatsApp database to when the receiver gets the first attempt. It excludes the time Apple's services take to reach this Mac.

Targets on an awake Mac with a responsive receiver: p50 under 10 seconds and p95 under 30 seconds. The **loopback pipeline comparison** below ran on an Apple M5 with macOS 26.5.2, using two subscriptions, a persistent queue and a receiver that verified every signature. Each mode made 50 Mail and 50 Messages records available through a simulated native source, one pair every 400 ms. All 100 metadata-only events arrived in each mode.

The polling baseline disables filesystem monitoring and file-change probing, checking the source every five seconds. The hybrid mode uses **real macOS filesystem notifications** from temporary database/WAL paths, with the default five-second fallback still enabled. The temporary file writes signal fixture availability; these measurements do not query live Apple databases.

| Mode | Interval | p50 | p95 | p99 |
|---|---|---:|---:|---:|
| Polling | Available in the fixture → observed | 2.400 s | 4.611 s | 4.814 s |
| Polling | Observed → receiver | 0.216 s | 0.385 s | 0.410 s |
| Polling | Available in the fixture → receiver | 2.651 s | 4.805 s | 5.104 s |
| Hybrid | Available in the fixture → observed | 0.252 s | 0.261 s | 0.262 s |
| Hybrid | Observed → receiver | 0.024 s | 0.034 s | 0.037 s |
| Hybrid | Available in the fixture → receiver | 0.278 s | 0.294 s | 0.297 s |

The hybrid run met its tighter experimental thresholds: detection p95 below 1 second and first-delivery p95 below 2 seconds. Its end-to-end p95 was about 16 times lower than polling in this run. The queue database was 1,048,576 bytes in both modes.

These are **synthetic local measurements, not a live-service guarantee**. They do not measure native Apple query costs, sender-to-Mac sync, sleep/wake, a remote receiver, sustained load or energy use. The earlier polling-only measurement on an Apple M5 with macOS 26.5.2 reported end-to-end p50 2.591 s, p95 5.002 s and p99 5.189 s. Reproduce the comparison with `FOOTBRIDGE_MEASURE_WEBHOOKS=1 go test -tags ts_omit_logtail,ts_omit_netlog -count=1 -v ./engine/internal/webhooks -run '^TestLocalDeliveryLatency$'`.

## Destination rules

Webhook URLs are checked when you save them and again before every connection:

- `https` is required. Plain `http` is allowed only for a destination you approve as private.
- URLs with a user name, password or `#fragment` are rejected.
- Every address the host resolves to is checked, and the connection uses only the addresses checked. A DNS change to a disallowed address postpones delivery instead of sending.
- **Private addresses** (loopback, `10/8`, `172.16/12`, `192.168/16`, `100.64/10`, IPv6 unique-local, and their mapped forms) are allowed only after you approve that exact host and port with **Allow private-network destination**.
- **Always blocked:** link-local addresses (including cloud metadata addresses such as `169.254.169.254`), multicast, unspecified, broadcast, documentation and benchmark ranges, and IPv6 transition ranges that can reach arbitrary IPv4 hosts.
- Redirects are never followed, and system HTTP proxies are not used.

## Access control

A subscription belongs to one client and only works while that client is allowed to use the integration:

- Creating a subscription requires the client to have the Mail, Messages or WhatsApp grant.
- Every delivery rechecks the client, its grant and the integration's global switch. If any is off, queued deliveries are cancelled.
- Revoking or deleting a client cancels its queued and in-progress deliveries. Deleting a client also deletes its subscriptions.
- Changing a subscription's filter cancels queued deliveries that no longer match.

A request that has already reached the receiver cannot be recalled.

Filters narrow a subscription:

- Mail: `account_ids` and `mailboxes` (mailbox names are matched without regard to case).
- Messages and WhatsApp: `chat_ids`. For WhatsApp, use the `chat_id` values `whatsapp_search_chats` returns.

Empty filters match everything the subscription's integration receives. Each list holds up to 50 entries.

## Limits

| Limit | Value |
|---|---|
| Subscriptions | 100 in total |
| Concurrent deliveries | 4 in total, 1 per subscription |
| Request timeout | 15 seconds |
| Body text | 64,000 characters |
| Retry window | 72 hours or 80 attempts |
| Retention | 14 days |
| Secret overlap after rotation | 24 hours |
| Undelivered events | Detection pauses at 100,000 and Settings shows the backlog |

These limits protect the Mac and the receiver; they are not usage quotas.
