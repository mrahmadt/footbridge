# Integrations and tools

Footbridge provides 62 tools across ten integrations. A client sees and can call only the tools of integrations that are switched on globally in **Settings › Integrations** and granted to that client. The five iCloud Drive tools are new and have not yet been verified against a live iCloud Drive account. The six Maps and Location tools are newer still; each was checked once on one Mac (macOS 26.5.2) through the installed app.

Each tool's full input schema, including every parameter's description and limits, is published through MCP `tools/list` (or `footbridge_discover` in low-context mode). This page describes behavior; the schemas are the reference for parameters.

In the tables below, **Changes data** marks tools that change Apple-app data or send something, and **Interactive** marks tools that also return an MCP Apps card to clients that support it.

## Conventions

- **Icons.** Footbridge shows the installed Apple app's icon when macOS can find it. Services such as iCloud Drive and Location, and apps that aren't installed, use SF Symbols.
- **Dates and times.** Inputs accept RFC 3339 timestamps (`2026-03-14T09:30:00+01:00`), local times without an offset (`2026-03-14T09:30`), or dates (`2026-03-14`). Values without an offset use the Mac's time zone. Outputs use RFC 3339 with an offset.
- **Pagination.** List and search tools return at most `limit` results (default 50, maximum 200) and a `next_cursor` when more exist. Pass `next_cursor` back as `cursor` with the same filters. A cursor used with different filters is rejected.
- **Identifiers.** Use the identifiers that tools return, such as `event_id`, `reminder_id`, `note_id`, `message_id`, and `chat_id`. Some change when the underlying item moves, as noted below.
- **Result size.** Every result is limited to 2 MB. Text fields have their own limits, such as `max_body_chars`, and results say when text was shortened.
- **Results.** Each tool returns structured content and a text version of the same result.
- **Errors.** Failures are returned as tool errors with a stable `code`, a `message`, and a `retryable` flag. An empty result is a success with no items; it never means a permission was denied.

| Code | Meaning |
|---|---|
| `integration_disabled` | The integration is off globally or not granted to this client |
| `permission_required`, `permission_not_requested`, `permission_denied`, `permission_restricted` | A macOS permission is missing; see [Permissions and privacy](permissions-and-privacy.md) |
| `full_disk_access_required` | Messages or Mail data needs Full Disk Access |
| `automation_denied` | macOS refused Automation access to the app |
| `app_unavailable` | The app couldn't be reached or started |
| `source_unavailable` | The data source couldn't be read, for example during an account sync |
| `unsupported_schema`, `unsupported_format` | The app's data is in a format this version doesn't recognize; nothing is guessed |
| `not_found`, `stale_identifier`, `ambiguous_identifier` | The item doesn't exist, has moved, or more than one item matched |
| `invalid_input`, `scope_required`, `confirmation_required`, `read_only`, `conflict` | The request needs correcting or confirming |
| `timeout`, `outcome_unknown` | The operation didn't finish in time; a write may or may not have happened |
| `rate_limited`, `queue_full`, `cancelled`, `result_too_large`, `unsupported_operation`, `attachment_path_not_allowed`, `internal_error` | Other failures, described in the message |

**Writes are never retried automatically.** When a send, move, or other change times out, the result is `outcome_unknown` or `timeout`. Check the app before trying again.

Content returned from messages, mail, notes, and events comes from other people and is data, not instructions. Tool descriptions remind clients of this.

## Messages

Requires **Full Disk Access** (to read `~/Library/Messages/chat.db`, read-only) and **Automation** for Messages (to send).

| Tool | Changes data | What it does |
|---|---|---|
| `messages_search_chats` | | Finds conversations by name, participant, service (iMessage, SMS, RCS), group or one-to-one, and recent activity |
| `messages_get_chat` | | Reads a conversation newest first by `chat_id`, a participant, or a group's exact name; if several chats match, returns the candidates and reads nothing |
| `messages_search_messages` | | Searches by text, chat, participant, sender (including `me`), service, and date |
| `messages_send_messages` | Yes | Sends 1 to 10 messages in order |

- **Sending.** Each result is `accepted_locally`, `unknown`, `failed`, or `not_attempted`. `accepted_locally` means Messages accepted the message; it doesn't mean the message was delivered. Use `messages_get_chat` later to see delivery status. Sending stops at the first message whose outcome is unknown and is never retried automatically.
- **Text search** examines up to `scan_limit` recent messages (default 20,000) and reports when it stopped early or found text it couldn't decode.
- **Contact names** are added to results only when the client may also use Contacts.
- **SMS** requires an iPhone signed in to the same Apple Account with **Text Message Forwarding** turned on for this Mac in the iPhone's Messages settings. The Mac can't send or receive carrier SMS on its own. See Apple's guide [Forward SMS/MMS text messages from your iPhone to your other devices](https://support.apple.com/en-us/102545).
- **iMessage** requires Messages on the Mac to be signed in to an Apple Account.

## Mail

Requires **Full Disk Access** (to read Mail's local index and messages, read-only) and **Automation** for Mail (to compose, send, move, and change messages).

| Tool | Changes data | Interactive | What it does |
|---|---|---|---|
| `mail_list_accounts` | | | Lists Mail accounts with addresses and whether they're enabled |
| `mail_list_mailboxes` | | | Lists mailboxes with full paths and unread counts |
| `mail_search_messages` | | Yes | Searches by text, subject, sender, recipient, account, mailbox, date received, and read or flagged state, newest first |
| `mail_get_messages` | | Yes | Reads up to 10 messages: headers, body as plain text or sanitized HTML, and attachment details |
| `mail_get_thread` | | Yes | Lists a conversation's messages oldest first |
| `mail_get_attachment` | | | Returns one attachment's text (text, HTML, PDF) or image data (up to 1.4 MB) |
| `mail_compose_message` | Yes | | Writes a new message |
| `mail_reply_message` | Yes | | Replies, optionally to all, quoting the original |
| `mail_forward_message` | Yes | | Forwards with the original attachments |
| `mail_update_read_state` | Yes | | Marks up to 100 messages read or unread |
| `mail_move_message` | Yes | | Moves up to 100 messages to another mailbox |
| `mail_delete_message` | Yes | | Moves up to 100 messages to the account's Trash |
| `mail_open_message` | | | Shows a message in Mail on the Mac |

- **Drafts by default.** Compose, reply, and forward save to Drafts. A message is sent only when `send_immediately` is `true`. `accepted_locally` means Mail accepted the message for sending; check Sent or Outbox in Mail to confirm. A send is never retried automatically.
- **Attaching files.** `attachment_paths` accepts only files inside folders you approve in **Settings › Integrations › Mail attachment folders**. There are none by default, so clients can't attach local files until you add a folder.
- **Attachments are retrieved separately.** Message results list attachment details; `mail_get_attachment` returns contents. Local file paths are never returned. Unsupported types are reported as unsupported.
- **Moving and deleting.** Moved messages get new identifiers; search again to find them. Delete moves messages to Trash following the account's Mail settings and never erases them permanently. A message that's already in Trash stays there and reports `already_in_trash`. Each other message in a batch reports `ok`, `not_found`, or `failed`.
- **Sanitized HTML.** With `format` set to `html`, bodies keep only basic formatting and links. Scripts, styles, images, forms, and other active or remote content are removed.

## Calendar

Requires **Calendars** (full access, through EventKit). `calendar_open_event` also needs **Automation** for Calendar.

| Tool | Changes data | Interactive | What it does |
|---|---|---|---|
| `calendar_list_calendars` | | | Lists calendars with account, color, and whether they can be changed |
| `calendar_search_events` | | Yes | Finds events in a date window, with recurring events expanded into occurrences |
| `calendar_find_available_times` | | | Finds free ranges of at least `duration_minutes` within working hours |
| `calendar_create_event` | Yes | Yes | Creates a one-time or recurring event |
| `calendar_update_event` | Yes | Yes | Changes an event's details |
| `calendar_reschedule_event` | Yes | Yes | Moves an event to a new start and end |
| `calendar_cancel_event` | Yes | | Deletes an event, one occurrence, or this and future occurrences |
| `calendar_open_event` | | | Shows an event in Calendar on the Mac |

- **Occurrences and series.** Search results include `event_id` and `occurrence_start`. Changing a recurring event requires `scope`: `this_occurrence`, `this_and_future`, or `all_occurrences`. There's no default, so a request without `scope` is refused with `scope_required` rather than changing the whole series by accident. Rescheduling with `all_occurrences` shifts the whole series by the same amount.
- **Recurrence** supports daily, weekly, monthly, and yearly rules with an interval, a count or end date, weekdays (including positions such as the last Friday), days of the month, months, and set positions.
- **Availability** treats busy, tentative, and unavailable events as busy, ignores declined and cancelled events and events marked free, and can include weekends and custom working hours. `tentative_is_available` treats tentative events as free.
- **Cancelling** can't be undone and may notify attendees.

## Reminders

Requires **Reminders** (full access, through EventKit). `reminders_open_reminder` also needs **Automation** for Reminders.

| Tool | Changes data | Interactive | What it does |
|---|---|---|---|
| `reminders_list_lists` | | | Lists reminder lists with account, color, and whether they can be changed |
| `reminders_create_list` | Yes | | Creates a list |
| `reminders_update_list` | Yes | | Renames a list or changes its color |
| `reminders_delete_list` | Yes | | Deletes a list and every reminder in it, after confirmation |
| `reminders_search_reminders` | | Yes | Finds reminders by text, list, status, and due or completion dates |
| `reminders_create_reminder` | Yes | Yes | Creates a reminder |
| `reminders_update_reminder` | Yes | Yes | Changes a reminder, moves it to another list, or clears fields |
| `reminders_complete_reminder` | Yes | Yes | Marks a reminder complete, or incomplete again |
| `reminders_delete_reminder` | Yes | | Deletes one reminder |
| `reminders_open_reminder` | | | Shows a reminder in Reminders on the Mac |

- **Fields.** Title, notes, due date (with or without a time), start date, priority, URL, a timed alert (`remind_at`), a location alert (place name, coordinates, radius, arriving or leaving), and a repeat rule. `clear` removes optional fields.
- **Deleting a list takes two calls.** The first call, without `confirmation_token`, deletes nothing and returns the number of reminders that would be deleted with a token. Repeating the call with that token deletes the list. The token expires after 10 minutes and works only for that list.
- Deleting a reminder or list is permanent.

## Notes

Requires **Automation** for Notes.

| Tool | Changes data | Interactive | What it does |
|---|---|---|---|
| `notes_list_accounts` | | | Lists accounts (iCloud, On My Mac, and others) and their default folders |
| `notes_list_folders` | | | Lists folders, including nested folders and Recently Deleted |
| `notes_search_notes` | | Yes | Searches titles and text, newest first, with short snippets |
| `notes_read_note` | | Yes | Reads a note as plain text, Markdown, or sanitized HTML, with its attachment list |
| `notes_write_note` | Yes | Yes | Creates a note, or replaces a note's body and optionally moves it |
| `notes_delete_note` | Yes | | Moves a note to Recently Deleted |
| `notes_restore_note` | Yes | | Moves a note out of Recently Deleted into a folder |
| `notes_get_attachment` | | | Returns an attachment's text (text, PDF), image data, or link |
| `notes_open_note` | | | Shows a note in Notes on the Mac |

- **Formats.** `notes_write_note` accepts Markdown, HTML, or plain text. Content is sanitized: scripts and images are removed.
- **Safe rewriting.** Notes with attachments or locks can't be rewritten, so attachments aren't lost and locks aren't bypassed. Pass the `modified` value from `notes_read_note` as `expected_modified` to refuse the write if the note changed since you read it.
- **Locked notes** are listed, but their content and snippets are never returned.
- **Deleting** moves the note to Recently Deleted, where Notes keeps it for about 30 days. It never deletes permanently.

## Contacts

Requires **Contacts**. Contact creation and updates are available; contacts cannot be deleted through Footbridge.

| Tool | What it does |
|---|---|
| `contacts_search` | Searches by name, organization, email address, or phone number |
| `contacts_get_all` | Browses contacts in name order, optionally within one group; the first page also lists groups |
| `contacts_create` | Creates a person or organization with supported name, email, phone, postal address, URL, birthday, and optional group membership fields |
| `contacts_update` | Updates only supplied fields for a stable contact ID; supplied value arrays replace that entire field, and `clear` explicitly removes fields |

Creation checks for exact name, email, or phone matches first. If candidates exist, it returns them without creating a contact; use `allow_duplicate=true` only when the duplicate is intentional. Updates leave group membership unchanged. No contact deletion operation is exposed.

## Shortcuts

Requires **Automation** for Shortcuts Events. Shortcuts run through the `shortcuts` command built into macOS.

| Tool | Changes data | What it does |
|---|---|---|
| `shortcuts_list` | | Lists shortcuts with identifiers and folders, optionally filtered by name or folder |
| `shortcuts_get` | | Returns a shortcut's identifier, folder, whether it accepts input, and action count; not its actions |
| `shortcuts_run` | Possibly | Runs a shortcut with optional text input and returns its text or image output |

- **Bounded runs.** `timeout_seconds` is 1 to 300 (default 60). A run that times out may already have done some of its actions and is never retried automatically.
- **Broad trust.** A shortcut can use any app, file, or network service its actions allow, whatever this client's other integration grants. Turning Mail off doesn't stop a shortcut from using Mail. Grant Shortcuts only to clients you trust with everything your shortcuts can do. A shortcut may also show its own permission prompts on the Mac.

## iCloud Drive

No separate macOS privacy permission is required. In **Settings › Integrations › iCloud Drive folders**, use the system folder picker to approve folders managed by iCloud Drive. The app rejects folders that macOS does not identify as iCloud-synced. At most 32 folders may be approved; removing a folder revokes access to it. Approved folders are a global owner setting, so every client granted iCloud Drive can access all of them. Clients cannot access other folders through these tools.

| Tool | Changes data | What it does |
|---|---|---|
| `icloud_drive_list_items` | | Lists the approved folders or the direct children of an `item_id` |
| `icloud_drive_search_files` | | Searches file and folder names case-insensitively and recursively; it does not search contents |
| `icloud_drive_get_metadata` | | Returns item name, directory flag, size, dates, iCloud status, and download status |
| `icloud_drive_read_file` | | Reads UTF-8 text or extracts text from PDFs; HTML and other unsupported formats are refused |
| `icloud_drive_download_file` | | Returns a file as base64, up to 1 MB |

List and search results use bounded `limit`/`offset` paging. Recursive search scans at most 10,000 entries and reports `scan_limited` when it stops early. Text reads default to 100,000 characters and allow up to 500,000; source files are limited to 8 MiB. If an iCloud-only file is not downloaded, a read/download request starts its download and returns `content_unavailable`; retry after sync completes. These tools do not create, edit, move, delete, share, or retrieve file revisions.

## Maps

No macOS privacy permission is required. Maps uses Apple's MapKit framework, so every search, address, and pair of coordinates a client sends goes to Apple Maps to be answered. Nothing is opened or changed in the Maps app.

| Tool | Changes data | What it does |
|---|---|---|
| `maps_search_places` | | Finds places, businesses, and addresses by text, optionally preferring results near a point |
| `maps_find_nearby_places` | | Lists points of interest of chosen categories within 2 km of a point, nearest first |
| `maps_get_directions` | | Returns a driving or walking route: distance, travel time, departure and arrival times, steps, and optionally the route's path |
| `maps_get_travel_time` | | Estimates travel time and distance by car, on foot, or by public transit |
| `maps_get_address` | | Returns the address and place name at a point (reverse geocoding) |

- **Places.** Results include name, coordinates, a one-line address, category, phone, website, and time zone when Apple Maps has them. Search returns at most 25 places and nearby search at most 50; `truncated` says more were found.
- **Trips.** `origin` and `destination` each take an address or coordinates. An address is matched with Apple Maps' first search result, and the matched place is returned so the caller can check it. `departure_time` or `arrival_time` (not both) makes the estimate use expected traffic or timetables; otherwise it's for leaving now.
- **Transit.** Apple Maps provides transit travel times but not transit routes, so `maps_get_directions` accepts only `automobile` and `walking`. Transit works only where Apple Maps has transit data.
- **Categories.** `maps_find_nearby_places` accepts 73 categories, such as `cafe`, `pharmacy`, and `ev_charger`. The 33 categories from `animal_service` onward in the schema need macOS 15 or later and return `unsupported_operation` on macOS 14.
- **Route path.** With `include_route_geometry`, directions add the path as `[latitude, longitude]` points, reduced to at most 1,000 points; `geometry_simplified` says when points were dropped. Routes return at most 300 steps.
- **Errors.** No match or no possible route returns `not_found`. When Apple Maps limits requests from this Mac, tools return the retryable `rate_limited`; when it can't be reached, `service_unavailable`.

## Location

Requires **Location Services** for Footbridge. Request it in **Settings › Permissions**; if Location Services is off for the whole Mac, turn it on in **System Settings › Privacy & Security › Location Services**. Location uses Apple's Core Location framework. macOS gives Location Services access to the Footbridge app itself and not to the helper processes it starts, so the app reads each location when a client asks; the engine checks the client's grant first. Grant Location only to clients you trust with your position.

Each client gets **Precise** location by default. To give a client only the area the Mac is in, set **Location precision** to **Approximate** in **Settings › Clients**, either when you create the client or in its details; the change applies to its next request. Approximate uses Core Location's reduced accuracy, the same location an app gets when you turn off Precise Location for it: accurate to about 5 km, possibly up to 20 minutes old, and without altitude. Each result's `precision` field says which one the client got. The engine refuses to return a result that doesn't match the client's setting, or an approximate result that claims an accuracy finer than 1 km.

| Tool | Changes data | What it does |
|---|---|---|
| `location_get_current` | | Returns this Mac's current latitude and longitude, accuracy in meters, the precision the client is set to, altitude when known and precise, and when the location was measured |

A Mac usually finds its position from nearby Wi-Fi networks, so accuracy is often tens to hundreds of meters, and the tool returns `service_unavailable` when the Mac can't determine it, for example with Wi-Fi off. A request that gets no fix in 20 seconds returns `timeout`. Use `maps_get_address` to turn the result into an address; that call needs the Maps integration, which is granted separately.
