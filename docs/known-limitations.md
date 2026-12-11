# Known limitations

This page lists what Footbridge doesn't do, and what hasn't been verified yet. The [requirements-to-tests matrix](requirements-to-tests.md) has the detailed evidence for each feature.

## Verification status

Footbridge 0.1.0 is a pre-release. Features are covered by automated tests that use synthetic data and simulated Apple apps. The original 51 operations have live evidence on one Apple Silicon Mac (macOS 26) with permissions granted. The six new iCloud Drive operations have automated filesystem-fixture coverage; on a live iCloud Drive only listing, name search, and one download link (a 4.7 MB file, byte-identical) have been checked, and cloud-only files have not been tested. Contacts create/update and Mail/Notes text-attachment retrieval were verified with dedicated synthetic items; those records and the temporary test client were removed. The real-device run also included sending mail and an iMessage to the owner's own address, running a test shortcut, webhook deliveries to a receiver on the same Mac, public remote access, and two third-party MCP clients. See [Real-device results](requirements-to-tests.md#real-device-results). The following hasn't been verified yet:

- **The renamed build.** The project was renamed from Yana-Apple to Footbridge on 2026-12-11. The rename changed the bundle identifier, the app, helper and file names, the application-support folder, the Keychain item and several client-visible identifiers. The evidence on this page was gathered before the rename. Since then only the automated tests and an unsigned package build have been run: the renamed app has not been installed, granted permissions, run against the Apple apps, signed with Developer ID or notarized. The local disk images predate the rename and carry the former name.
- **Delivery to other people.** Test mail and iMessages went to the owner's own address and were reported as `accepted_locally`. SMS, and delivery to other recipients, weren't tested.
- **MCP Apps hosts.** Inspector web 2.18.0 and Claude Desktop 18.35363.2 rendered and exercised all four cards with synthetic native data. ChatGPT web rendered one Reminders card for a read-only search; write actions remain unverified. Cursor and VS Code card rendering remain unverified. See [tested clients](clients.md#tested-clients).
- **Clients with single-type schemas.** Some optional tool fields are declared as `"type": ["null", …]`. That is valid JSON Schema, but clients that accept only one type per field may reject or simplify those tools.
- **macOS 14 and 15.** Footbridge is built for macOS 14 and later but has only been run on macOS 26.
- **Remote access from another network.** Public remote access was tested from the same Mac through the provider's public address, not from a separate network.
- **Incoming webhooks.** One real forwarded SMS reached a receiver about 0.6 seconds after local observation. The [100-event measurement](webhooks/README.md#latency) used a simulated native source, not live incoming mail. Mail from another sender and timing across sleep/wake remain unverified.
- **Large libraries.** Deep paging in Mail and Messages and Mail checkpoint catch-up passed with 100,000-row synthetic libraries. This doesn't measure search performance across the range of real Apple databases or hardware.
- **Notarization and installation.** The current developer test image ends in `-NOT-NOTARIZED`. It and its app are signed, not notarized. Only the app in the **older** `-DMG-NOT-NOTARIZED` image was notarized and stapled; that image itself is not notarized. Neither image is for distribution. The local development app was upgraded with settings intact; a fresh installation on a second Mac remains unverified.

## Platform

- **Apple Silicon only.** Intel Macs aren't supported yet.
- **macOS 14 or later.**
- **Runs while you're signed in.** Footbridge runs in your user session. It doesn't run before you sign in or for other user accounts on the Mac.
- **Not available while asleep.** Clients can't connect, and new messages aren't detected, while the Mac is asleep or offline. Detection catches up after the Mac wakes. **Keep this Mac awake while plugged in** is on by default in **Settings › Server**. It prevents idle sleep while the service runs, but doesn't override battery, lid, or manual sleep behavior.

## Integrations

- **Contacts deletion is not available.** Footbridge can search and browse contacts and can create and update contacts. Create/update passed against a dedicated synthetic live contact, which was removed after testing.
- **Messages and SMS** need the Mac signed in to Messages with your Apple Account. SMS also needs an iPhone with Text Message Forwarding turned on for this Mac. The Mac can't send or receive carrier SMS on its own.
- **Sent isn't delivered.** For Messages and Mail, `accepted_locally` means the app accepted the message, not that the recipient received it.
- **Messages and Mail are read from their local data.** Footbridge reads these apps' databases read-only, with Full Disk Access. A macOS or app update can change their format; Footbridge then reports `unsupported_schema` or `unsupported_format` instead of guessing, until a release supports the new format.
- **Mail content must be downloaded.** Message text and attachments that Mail hasn't downloaded yet aren't available.
- **Mail attachments** can only be added from folders you list under **Settings › Integrations › Mail attachment folders**. There are none by default. Retrieving a synthetic text attachment passed; other attachment formats, sizes and configured-folder cases remain unverified.
- **Replying and forwarding** need the original message outside Trash and Drafts. In testing, Mail stopped answering automation requests after being asked to reply to a deleted draft, so Footbridge refuses these cases with `unsupported_operation`. If a reply or forward times out, Mail may be showing a dialog or be busy; check Mail and its Drafts mailbox before trying again. If Mail stops responding to requests, quit and reopen it.
- **Opening an event** shows it selected in Calendar. In testing this worked for single, all-day and recurring events and took about 3–4 seconds. If Calendar can't find the event, it opens on the event's date instead and `event_selected` is `false`.
- **Notes** with attachments, or locked notes, can't be rewritten. Locked notes can't be read. Retrieving a synthetic text attachment passed; image, cloud-only and locked-note attachment cases remain unverified.
- **Calendar and Reminders** use Apple's EventKit framework, so they support the fields and recurrence rules it exposes. Reminders features that EventKit doesn't expose, such as tags, sections, and subtasks, aren't available.
- **Shortcuts** run with a time limit of up to 5 minutes. A shortcut that waits for someone to answer a prompt on the Mac stops when the limit is reached.
- **Shortcuts is a broad trust grant.** A shortcut can use other apps, files, and network services. Turning another integration off doesn't stop a shortcut from using that app.
- **iCloud Drive changes are off by default and limited.** A client must have **Allow changes** turned on. It can create folders, create or upload files (1 MB inline, up to 100 MB through a single-use upload link), rename, move, copy, and move items to the Trash. It can replace a file only by saving a new one with `on_conflict: "replace"`, which moves the old file to the Trash; this was tested only on local fixtures, not on live iCloud Drive. It cannot edit a file in place, replace a folder or package, open up a package such as a `.pages` bundle, rename or remove a folder you selected for it, delete permanently, or empty the Trash. Whether Finder offers Put Back for trashed items has not been verified. The upload link was checked only over local HTTP, not through the private-network or remote address. Footbridge changes the local iCloud Drive folder and macOS syncs it; syncing to other devices was not checked. **Public share links** (Allow sharing, off by default) were tested only with simulated requests to the public address, not through a live remote connection or from a second device. A share link is a bearer URL: anyone who has it can download the file until it expires (30 minutes by default, up to 7 days), and only the owner's switch or the client's withdrawal stops it sooner. Links work only while Remote access is on and this Mac is awake, and the remote connection may throttle large transfers. Search covers names only; reads support UTF-8 text and extractable PDF text, and inline downloads are capped at 1 MB. Larger files, up to 100 MB, need a download link, which the client must fetch over HTTP within 10 minutes; chat-only clients without an HTTP tool can only show the link to the user. Name search scans at most 10,000 items, so searching a large whole iCloud Drive is partial. Reads, downloads, and changes were checked once on one live iCloud Drive; changes to files that are not yet downloaded, and large copies, were not.
- **Maps sends requests to Apple.** Every Maps search, address, and coordinate pair goes to Apple Maps, and Apple may limit how many requests a Mac can make in a short time; Footbridge then returns `rate_limited`. Results depend on Apple Maps' coverage and are in the Mac's language.
- **Maps limits.** Nearby search covers at most 2 km around a point. Transit gives a travel time but no step-by-step route. Addresses in trips use Apple Maps' first match, so check the returned place. The 33 newer place categories need macOS 15 or later. Behavior on macOS versions before 26, which use older Apple Maps interfaces, hasn't been tested.
- **Location is only as precise as the Mac.** A Mac usually locates itself from nearby Wi-Fi networks, so accuracy varies and is often tens to hundreds of meters. Without a usable Wi-Fi signal the tool returns `service_unavailable`. A client set to Approximate gets an area of about 5 km that can be up to 20 minutes old, because macOS decides when to update a reduced-accuracy location.
- **Weather setup needs Shortcuts approvals.** After the owner adds the Footbridge Weather shortcut, Footbridge runs its current, daily and hourly actions once for Cupertino, California so Shortcuts can ask for approval while the owner is present. Choose **Always Allow** for each action. If setup runs fail, the Weather row lists the affected actions and offers a retry. The sample place details are sent to Apple. If the shortcut is renamed, edited, deleted, or duplicated, Weather stops working until the owner fixes it; a later Footbridge version that changes the shortcut may require deleting and re-adding it.
- **Weather values follow the Mac.** Measurements use the Mac's units and number format, and times use the Mac's time zone. A daily period's `date` is worked out from its start time, which is midnight at the place; for places at UTC−11 or UTC+14 it is one day off. Footbridge recognizes `not_found` and `rate_limited` from the English messages Shortcuts shows, so on a Mac set to another language these come back as `shortcut_failed` with Apple's message.
- **Weather lookups can be throttled.** Apple's location service limits how many places a Mac can look up in a short time. In testing, about five quick lookups led to `rate_limited`, which cleared after about a minute. Weather has been run only on macOS 26.5.2, in English with Celsius temperatures.
- **Not included:** controlling the mouse or keyboard, screenshots, general UI automation, running arbitrary scripts, opening places or routes in the Maps app, and integrations other than the eleven listed.

## New-message detection

- **Polling.** Footbridge detects new mail and messages by checking their local files every 5 seconds and reading new items when the files change, or at least once a minute. It doesn't use an Apple push service.
- **Timing depends on sync.** An event can only be detected after Mail or Messages has received the message on this Mac.
- **No backfill.** Turning on a subscription doesn't send existing messages, and older history can't be requested.
- **At least once.** A receiver may get the same event more than once and should deduplicate by event ID. See [Webhooks](webhooks/README.md).

## Clients and access

- **App-level grants.** A client is granted whole integrations. There are no per-action permissions, such as read-only Mail.
- **Low-context mode and interactive results** don't work together. When low-context mode is on, the client gets standard results without cards.
- **The stdio relay** needs the Footbridge app to be running.
- **Operations already started** finish even if you revoke the client or turn the integration off meanwhile. A webhook already sent can't be recalled.

## Remote access

- **Needs a Tailscale account** with HTTPS certificates and Funnel enabled. Tailscale's plans, limits, and availability apply.
- **Client addresses aren't known** for public connections, so private-network allowlists don't apply to them. Every request still needs a valid key or OAuth token.
- **Device keys expire** unless you disable key expiry for the device in the Tailscale admin console.
