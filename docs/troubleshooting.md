# Troubleshooting

Start with **Settings › Permissions** and **Settings › Activity**. Permissions shows what macOS currently allows; Activity shows each recent tool call, which client made it, and the outcome.

Footbridge's log is `~/Library/Application Support/Footbridge/engine.log`. It contains operational errors only, never message content, keys, or tokens.

## The app

**Settings doesn't open.** Click the Footbridge icon in the menu bar and choose **Settings…**, or press ⌘, while the menu-bar window is open. If the icon is missing, the menu bar may be full; quit some menu-bar apps or widen the screen, then open Footbridge again from Applications.

**The menu shows that the service is stopped.** Choose **Start Service**. If it stops again, Settings shows the reason, and `engine.log` has details. Footbridge restarts the service automatically after an unexpected exit.

**"Open Footbridge at login" doesn't stay on.** macOS may need you to allow it. Choose **Open Login Items** under **Settings › Server** and switch Footbridge on under **Allow in the Background**.

**The local server shows "Not listening" with a port error.** Another program is using the port, which is 39281 by default. Enter a different port under **Settings › Server › Port**, choose **Apply**, and update your clients' configurations.

## Clients

**`unauthorized` or HTTP 401.** The key is wrong, was rotated or revoked, or its client was deleted. Create a new key in **Settings › Clients** and update the client. Keys are shown only once.

**HTTP 403 from a browser-based client.** Requests from a web page must come from the same origin as the endpoint. Footbridge rejects other origins to block DNS rebinding. Use a desktop client or the stdio relay instead.

**HTTP 403 on the private-network address.** The client's address isn't in **Allowed devices**, or the hostname the client uses isn't in **Hostnames**. See [Private network](clients.md#private-network).

**HTTP 429.** The client's address had 10 failed sign-ins within a minute and is blocked for 5 minutes. Fix the key, then wait. This applies to private-network and public connections only.

**A stdio client says "Footbridge is not running or its local server is unavailable".** The stdio relay forwards to the running app. Open Footbridge, check that the service is running, and restart the client.

**A tool is missing from the client's list.** The integration is off in **Settings › Integrations**, or it isn't granted to this client in **Settings › Clients**. With low-context mode on, the client sees only `footbridge_discover` and `footbridge_dispatch`.

**`integration_disabled`.** The same cause as a missing tool. The client called a tool it isn't allowed to use.

## Permissions

**`permission_required`, `permission_not_requested`, or `permission_denied`.** Open **Settings › Permissions** and request the permission, or switch it on in System Settings. If you denied it earlier, macOS won't ask again; use **Open System Settings**.

**`permission_restricted`.** A configuration profile or Screen Time blocks the permission. Only the administrator of that profile can change it.

**`full_disk_access_required`.** Footbridge can't read the Mail or Messages folder. Switch Footbridge on under **System Settings › Privacy & Security › Full Disk Access**, or on macOS 27.3 and later allow only the folder the error names (`~/Library/Mail` or `~/Library/Messages`).

**`automation_denied`.** Switch Footbridge's access to that app on under **System Settings › Privacy & Security › Automation**. If Footbridge isn't listed, request the permission from **Settings › Permissions**.

**Automation shows "Not checked".** macOS reports Automation access only while the target app is running. Open the app, or request access from Footbridge, which opens it.

**`app_unavailable`.** The app couldn't complete the request: it didn't answer, couldn't open the item, couldn't save the change, or returned an unexpected result. Open the app, finish any setup or sign-in it asks for, and check the item before trying again.

## Data and results

**`unsupported_schema` or `unsupported_format`.** A macOS or app update changed how Messages or Mail stores data, or a message uses a format Footbridge doesn't read. Footbridge reports the problem rather than guessing. Check for a newer Footbridge release.

**`source_unavailable`.** Footbridge couldn't find or open the app's local data, or it was busy. If the app has never been set up on this Mac, open it and finish setup. If the error says the data store is busy, try again.

**`stale_identifier` or `not_found`.** The item changed, moved, or was deleted since the client read it. Search again for a fresh identifier.

**`result_too_large` or `truncated: true`.** Narrow the search, lower `limit`, or page with `cursor`. Results are limited to 2 MB.

**`outcome_unknown` after sending.** Footbridge can't tell whether Mail or Messages sent the message. Check Sent, Outbox, or the conversation before trying again; Footbridge never resends automatically.

**SMS doesn't arrive.** Check that your iPhone is on and that **Text Message Forwarding** is turned on for this Mac. See [Messages](integrations.md#messages).

## Remote access

| Status | What to do |
|---|---|
| **Waiting for sign-in** | Select **Sign In in Browser** and sign in to Tailscale. Also shown after the device key expires. |
| **Waiting for device approval** | Select **Open Admin Console** and approve the device. |
| **Needs a tailnet setting** | Turn on HTTPS certificates or allow Funnel, as the message says, then wait up to 20 seconds. |
| **Reconnecting** | The network changed or the Mac woke from sleep. Wait; it recovers by itself. |

**The public address doesn't answer.** Remote access is off, the service is stopped, or the Mac is asleep or offline. Requests can't reach a sleeping Mac. If the Mac sleeps while idle, check that it's plugged in and **Keep this Mac awake while plugged in** is on under **Settings › Server**. See [Public remote access](remote-access.md).

## Webhooks

Open **Settings › Webhooks** and select the subscription to see deliveries, their attempts, and the last error. Failed deliveries can be retried with **Replay**. See [Webhooks](webhooks/README.md) for status codes, retries, and signature checks.

## Reporting a problem

Include your macOS version, the Footbridge version (select the app in Finder and choose **File › Get Info**), the error code, and the matching lines from `engine.log`. Check that the lines don't contain personal data before sharing them. Report security problems privately as described in [SECURITY.md](../SECURITY.md).
