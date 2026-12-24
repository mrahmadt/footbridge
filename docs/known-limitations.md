# Known limitations

This page lists what Footbridge doesn't do.

## Platform

- **Apple silicon and Intel.** Releases contain native arm64 and x86_64 binaries. Intel hardware validation remains separate from cross-compilation and Rosetta testing.
- **macOS 14 or later.**
- **Runs while you're signed in.** Footbridge runs in your user session. It doesn't run before you sign in or for other user accounts on the Mac.
- **Not available while asleep.** Clients can't connect, and new messages aren't detected, while the Mac is asleep or offline. Detection catches up after the Mac wakes. **Keep this Mac awake while plugged in** is on by default in **Settings › Server**. It prevents idle sleep while the service runs, but doesn't override battery, lid, or manual sleep behavior.

## Integrations

- **Contacts deletion is not available.** Footbridge can search and browse contacts and can create and update contacts.
- **Messages and SMS** need the Mac signed in to Messages with your Apple Account. SMS also needs an iPhone with Text Message Forwarding turned on for this Mac. The Mac can't send or receive carrier SMS on its own.
- **Sent isn't delivered.** For Messages, WhatsApp, and Mail, `accepted_locally` means the app accepted the message, not that the recipient received it.
- **Messages and Mail are read from their local data.** Footbridge reads these apps' databases read-only, with Full Disk Access or, on macOS 27.3 and later, access to just their folders. A macOS or app update can change their format; Footbridge then reports `unsupported_schema` or `unsupported_format` instead of guessing, until a release supports the new format.
- **WhatsApp needs WhatsApp for Mac.** Footbridge can find chats, read messages, search, return unread messages, transcribe voice messages, return photos, send new-message webhooks, and send text messages, but can't mark chats as read or download media. It reads WhatsApp's own data on this Mac, which WhatsApp doesn't document, so a WhatsApp update can stop it working; Footbridge then returns `unsupported_schema` until a release supports the new format.
- **WhatsApp unread counts reset only in WhatsApp.** Reading a chat through Footbridge doesn't mark it as read. An unread chat can show `incomplete` when WhatsApp counts more unread messages than this Mac has stored.
- **WhatsApp data on this Mac only.** Only messages WhatsApp for Mac has synced are available. Media and voice messages that WhatsApp hasn't downloaded are reported as not downloaded, and their contents can't be returned or transcribed. Opening the chat in WhatsApp for Mac usually downloads them.
- **WhatsApp voice transcripts.** Transcribing needs macOS 26 or later and a speech model for the message's language on this Mac. Apple's speech recognition doesn't support every language, a voice message in a different language than the one chosen is transcribed poorly, and transcripts can contain mistakes. Each read transcribes at most 10 new voice messages, and transcripts aren't searchable.
- **WhatsApp attachments.** Footbridge returns photos, stickers, video stills, and chat photos as images, but not videos, audio files, or documents.
- **Some WhatsApp chats have no phone number.** WhatsApp doesn't store a phone number for some one-to-one chats and group members, so they can only be found by name. Some business messages come back as `other`.
- **Locked WhatsApp chats** are recognized by a marker in WhatsApp's data. If a WhatsApp update changes that marker, Footbridge stops recognizing locked chats until a release supports the change, so a client could read them.
- **WhatsApp sending needs a shortcut and one approval.** Footbridge sends through the Footbridge WhatsApp Send shortcut, because WhatsApp offers no other way for an app to send. The first send asks for permission in Shortcuts; choose **Always Allow**. If the shortcut is renamed, edited, deleted, or duplicated, sending stops until the owner fixes it in the WhatsApp row.
- **WhatsApp sending is text only.** Footbridge can't send attachments, replies, mentions, or reactions, and can't send to a one-to-one chat that WhatsApp stores without a phone number. Sends are limited to one every 5 seconds and 30 an hour.
- **After installing WhatsApp for Mac,** turn WhatsApp on in **Settings › Integrations**, then reconnect clients so they see its tools.
- **Mail content must be downloaded.** Message text and attachments that Mail hasn't downloaded yet aren't available.
- **Mail attachments** can only be added from folders you list under **Settings › Integrations › Mail attachment folders**. There are none by default.
- **Replying and forwarding** need the original message outside Trash and Drafts. Mail can stop answering automation requests after being asked to reply to a deleted draft, so Footbridge refuses these cases with `unsupported_operation`. If a reply or forward times out, Mail may be showing a dialog or be busy; check Mail and its Drafts mailbox before trying again. If Mail stops responding to requests, quit and reopen it.
- **Opening an event** shows it selected in Calendar. If Calendar can't find the event, it opens on the event's date instead and `event_selected` is `false`.
- **Notes** with attachments, or locked notes, can't be rewritten. Locked notes can't be read.
- **Calendar and Reminders** use Apple's EventKit framework, so they support the fields and recurrence rules it exposes. Reminders features that EventKit doesn't expose, such as tags, sections, and subtasks, aren't available.
- **Shortcuts** run with a time limit of up to 5 minutes. A shortcut that waits for someone to answer a prompt on the Mac stops when the limit is reached.
- **Shortcuts is a broad trust grant.** A shortcut can use other apps, files, and network services. Turning another integration off doesn't stop a shortcut from using that app.
- **iCloud Drive changes are off by default and limited.** A client must have **Full Access** turned on. It can create folders, create or upload files (1 MB inline, up to 100 MB through a single-use upload link), rename, move, copy, and move items to the Trash. It can replace a file only by saving a new one with `on_conflict: "replace"`, which moves the old file to the Trash. It cannot edit a file in place, replace a folder or package, open up a package such as a `.pages` bundle, rename or remove a folder you selected for it, delete permanently, or empty the Trash. Footbridge changes the local iCloud Drive folder and macOS syncs it. **Public share links** (Allow sharing, off by default) are bearer URLs: anyone who has one can download the file until it expires (30 minutes by default, up to 7 days), and only the owner's switch or the client's withdrawal stops it sooner. Links work only while Remote access is on and this Mac is awake, and the remote connection may throttle large transfers. Search covers names only; reads support UTF-8 text and extractable PDF text, and inline downloads are capped at 1 MB. Larger files, up to 100 MB, need a download link, which the client must fetch over HTTP within 10 minutes; chat-only clients without an HTTP tool can only show the link to the user. Name search scans at most 10,000 items, so searching a large whole iCloud Drive is partial.
- **Maps sends requests to Apple.** Every Maps search, address, and coordinate pair goes to Apple Maps, and Apple may limit how many requests a Mac can make in a short time; Footbridge then returns `rate_limited`. Results depend on Apple Maps' coverage and are in the Mac's language.
- **Maps limits.** Nearby search covers at most 2 km around a point. Transit gives a travel time but no step-by-step route. Addresses in trips use Apple Maps' first match, so check the returned place. The 33 newer place categories need macOS 15 or later.
- **Location is only as precise as the Mac.** A Mac usually locates itself from nearby Wi-Fi networks, so accuracy varies and is often tens to hundreds of meters. Without a usable Wi-Fi signal the tool returns `service_unavailable`. A client set to Approximate gets an area of about 5 km that can be up to 20 minutes old, because macOS decides when to update a reduced-accuracy location.
- **Weather setup needs Shortcuts approvals.** After the owner adds the Footbridge Weather shortcut, Footbridge runs its current, daily and hourly actions once for Cupertino, California so Shortcuts can ask for approval while the owner is present. Choose **Always Allow** for each action. About a minute later, each action runs once more to check the approval was saved, and the row asks you to run setup again if Shortcuts asked again. If setup runs fail, the Weather row lists the affected actions and offers a retry. A check that takes longer than 8 seconds for another reason, such as a slow network, also asks you to run setup again. Setup looks a place up 6 times, so a setup started within a minute of the last one first waits for the rest of that minute. The sample place details are sent to Apple. If the shortcut is renamed, edited, deleted, or duplicated, Weather stops working until the owner fixes it; a later Footbridge version that changes the shortcut may require deleting and re-adding it.
- **Weather values follow the Mac.** Measurements use the Mac's units and number format, and times use the Mac's time zone. A daily period's `date` is worked out from its start time, which is midnight at the place; for places at UTC−11 or UTC+14 it is one day off. Footbridge recognizes `not_found` and `rate_limited` from the English messages Shortcuts shows, so on a Mac set to another language these come back as `shortcut_failed` with Apple's message.
- **Weather lookups can be throttled.** Apple's location service limits how many places a Mac can look up in a short time. Footbridge then returns `rate_limited`, which clears after about a minute.
- **Not included:** controlling the mouse or keyboard, screenshots, general UI automation, running arbitrary scripts, opening places or routes in the Maps app, and integrations other than the twelve listed.

## New-message detection

- **Polling.** Footbridge detects new mail and messages by checking their local files every 5 seconds and reading new items when the files change, or at least once a minute. It doesn't use an Apple push service.
- **Timing depends on sync.** An event can only be detected after Mail or Messages has received the message on this Mac.
- **No backfill.** Turning on a subscription doesn't send existing messages, and older history can't be requested.
- **At least once.** A receiver may get the same event more than once and should deduplicate by event ID. See [Webhooks](webhooks/README.md).

## Clients and access

- **Integration-level grants.** Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, and iCloud Drive support Off, Read Only, and Full Access per client. There are no individual action toggles, send-only modes, or per-mailbox/contact/note restrictions. iCloud Drive additionally restricts folders and gates public sharing separately.
- **Low-context mode and interactive results** don't work together. When low-context mode is on, the client gets standard results without cards.
- **Clients with single-type schemas.** Some optional tool fields are declared as `"type": ["null", …]`. That is valid JSON Schema, but clients that accept only one type per field may reject or simplify those tools.
- **The stdio relay** needs the Footbridge app to be running.
- **Operations already started** finish even if you revoke the client or turn the integration off meanwhile. A webhook already sent can't be recalled.

## Remote access

- **Needs a Tailscale account** with HTTPS certificates and Funnel enabled. Tailscale's plans, limits, and availability apply.
- **Client addresses aren't known** for public connections, so private-network allowlists don't apply to them. Every request still needs a valid key or OAuth token.
- **Device keys expire** unless you disable key expiry for the device in the Tailscale admin console.
