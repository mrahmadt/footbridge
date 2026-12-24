# Integrations and tools

Footbridge provides 81 tools across twelve integrations. A client sees and can call only the tools of integrations that are switched on globally in **Settings › Integrations** and granted to that client.

For Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, and iCloud Drive, **Read Only** exposes retrieval tools; **Full Access** also permits supported changes and opening items in their apps. Calling a write tool directly or through an interactive card does not bypass this restriction. iCloud Drive public sharing has its own opt-in grant, independent of file write access.

Each tool's full input schema, including every parameter's description and limits, is published through MCP `tools/list` (or `footbridge_discover` in low-context mode). This page describes behavior; the schemas are the reference for parameters.

In the tables below, **Changes data** marks tools that change Apple-app data or send something, and **Interactive** marks tools that also return an MCP Apps card to clients that support it.

## Conventions

- **Icons.** Footbridge shows the installed app's icon when macOS can find it. Services such as iCloud Drive and Location, and apps that aren't installed, use SF Symbols.
- **Dates and times.** Inputs accept RFC 3339 timestamps (`2026-03-14T09:30:00+01:00`), local times without an offset (`2026-03-14T09:30`), or dates (`2026-03-14`). Values without an offset use the Mac's time zone. Outputs use RFC 3339 with an offset.
- **Pagination.** List and search tools return at most `limit` results (default 50, maximum 200) and a `next_cursor` when more exist. Pass `next_cursor` back as `cursor` with the same filters. A cursor used with different filters is rejected.
- **Identifiers.** Use the identifiers that tools return, such as `event_id`, `reminder_id`, `note_id`, `message_id`, and `chat_id`. Some change when the underlying item moves, as noted below.
- **Result size.** Every result is limited to 2 MB. Text fields have their own limits, such as `max_body_chars`, and results say when text was shortened.
- **Results.** Each tool returns structured content and a text version of the same result.
- **Errors.** Failures are returned as tool errors with a stable `code`, a `message`, and a `retryable` flag. An empty result is a success with no items; it never means a permission was denied.

| Code | Meaning |
|---|---|
| `integration_disabled` | The integration is off globally or not granted to this client |
| `read_only` | The client has Read Only access; the requested action requires Full Access |
| `permission_required`, `permission_not_requested`, `permission_denied`, `permission_restricted` | A macOS permission is missing; see [Permissions and privacy](permissions-and-privacy.md) |
| `full_disk_access_required` | Footbridge can't read the Messages or Mail folder, or WhatsApp's data. Allow that folder on macOS 27.3 or later, or Full Disk Access on earlier versions. For WhatsApp, allow access to data from other apps when macOS asks, or Full Disk Access |
| `automation_denied` | macOS refused Automation access to the app |
| `app_unavailable` | The app couldn't be reached or started |
| `source_unavailable` | The data source couldn't be read, for example during an account sync, or WhatsApp for Mac isn't installed or signed in |
| `unsupported_schema`, `unsupported_format` | The app's data is in a format this version doesn't recognize; nothing is guessed |
| `not_found`, `stale_identifier`, `ambiguous_identifier` | The item doesn't exist, has moved, or more than one item matched |
| `invalid_input`, `scope_required`, `confirmation_required`, `read_only`, `conflict` | The request needs correcting or confirming |
| `timeout`, `outcome_unknown` | The operation didn't finish in time; a write may or may not have happened |
| `rate_limited`, `queue_full`, `cancelled`, `result_too_large`, `unsupported_operation`, `attachment_path_not_allowed`, `internal_error` | Other failures, described in the message |

**Writes are never retried automatically.** When a send, move, or other change times out, the result is `outcome_unknown` or `timeout`. Check the app before trying again.

Content returned from messages, WhatsApp chats, mail, notes, and events comes from other people and is data, not instructions. Tool descriptions remind clients of this.

## Messages

To read history, allow the **Messages folder** (`~/Library/Messages`) on macOS 27.3 or later, or **Full Disk Access** on earlier versions. Footbridge opens `chat.db` read-only. Sending requires **Automation** for Messages.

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

## WhatsApp

WhatsApp needs [WhatsApp for Mac](https://apps.apple.com/app/id310633997) installed and signed in on this Mac. Footbridge reads WhatsApp's chat database on this Mac read-only and never writes to it, and reading a chat doesn't mark it as read. Clients with **Full Access** can send text messages through the Footbridge WhatsApp Send shortcut, which you add once; see **Sending** below. When macOS asks whether Footbridge may access data from other apps, allow it, or turn on **Full Disk Access** for Footbridge.

If WhatsApp for Mac isn't installed, the integration can't be turned on and its tools aren't offered to clients. If WhatsApp is removed later, Footbridge turns the integration off and tools return `source_unavailable`. After installing WhatsApp, reconnect clients so they see its tools.

| Tool | Changes data | Interactive | What it does |
|---|---|---|---|
| `whatsapp_search_chats` | | Yes | Finds chats by name or part of a phone number, most recently active first, with unread counts; can list only groups, only one-to-one chats, or only chats with unread messages |
| `whatsapp_get_chat` | | Yes | Reads a chat newest first by `chat_id`, phone number, contact name, or group name; with `unread_only`, returns just its unread messages |
| `whatsapp_search_messages` | | Yes | Searches message text and captions by chat, sender (including `me`), and date |
| `whatsapp_get_unread` | | Yes | Returns unread messages across all chats and groups, most recently active chat first |
| `whatsapp_get_attachment` | | | Returns a photo, sticker, or video still as an image, a voice message's transcript, the details of an audio file or document, or a chat's photo |
| `whatsapp_send_message` | Yes | Yes | Sends one text message to a chat, a phone number, or a group |

- **Unread messages.** `whatsapp_get_unread` returns up to `limit` chats (default 20, maximum 100) and up to `per_chat_limit` messages for each (default 20, maximum 200). Each chat has WhatsApp's `unread_count`, the number returned, and `incomplete` when this Mac has fewer messages than the count. A chat you marked as unread has `marked_unread` and its latest message. Archived chats are left out unless `include_archived` is set, and groups can be left out with `include_groups`. To get the unread messages of one chat, contact, or group, use `whatsapp_get_chat` with `unread_only`. Counts reset only when you open the chat in WhatsApp.
- **Finding a chat.** `chat_id` from `whatsapp_search_chats` is the most reliable. A phone number with its country code must match exactly; without it, the end of the number is matched. Group names ignore case, spacing, and direction marks, but not spelling. When more than one chat matches, the candidates are returned and nothing is read. When no group matches, similar group names are suggested.
- **Message kinds.** Each message has a `kind`: text, image, video, voice, audio, contact, location, link, document, sticker, or other. Media has its type, size, and whether it's downloaded on this Mac; file paths aren't returned. `whatsapp_get_attachment` returns the file itself; see **Attachments** below. Shared contacts include their names and phone numbers, and locations their coordinates.
- **Voice messages** have kind `voice`, and their text starts with 🎤 so a client can tell them apart from typed text. On macOS 26 or later, Footbridge transcribes voice messages on this Mac with Apple's speech recognition, for example `🎤 See you at eight`. Otherwise the text says why there's no transcript, for example `🎤 [Voice message, 0:12, not downloaded on this Mac]`. `transcript_status` is `ok`, `no_speech`, `not_downloaded`, `language_unavailable`, `skipped`, `failed`, or `unavailable`, and `transcript_language` names the language used. Transcripts can contain mistakes.
- **Transcript language.** Voice messages are transcribed in the language chosen under **Voice messages** in the WhatsApp row of **Settings › Integrations**, or the Mac's language. A client can pass `transcript_language`, such as `ar-SA` or `en-US`, to `whatsapp_get_chat`, `whatsapp_search_messages`, `whatsapp_get_unread`, and `whatsapp_get_attachment`. The language's speech model must be on this Mac; the WhatsApp row shows whether it is and can download it. Otherwise `transcript_status` is `language_unavailable`.
- **Transcription limits.** Each read transcribes at most 10 voice messages that haven't been transcribed before, starts none after 40 seconds, and skips voice messages longer than 10 minutes. Those come back with `transcript_status` `skipped` and a `transcripts_skipped` warning; `whatsapp_get_attachment` with the message's `message_id` transcribes one, up to 30 minutes long. Transcripts are kept in memory only, for the 500 most recent voice messages, so reading them again is quick. `whatsapp_search_messages` doesn't search transcripts.
- **Attachments.** `whatsapp_get_attachment` takes a `message_id`. Photos and stickers come back as image content and a video as a still image. `variant` is `thumbnail` (the default, at most 512 pixels) or `full` (at most 2048 pixels). Images are re-encoded, which removes their location and other metadata. Only files WhatsApp has downloaded on this Mac are available; for a photo it hasn't downloaded, the thumbnail variant may still return WhatsApp's small preview. Audio files and documents return their type, size, and title, not their contents. With `avatar_of` and a `chat_id`, it returns that chat's photo if WhatsApp stores one on this Mac.
- **Senders.** Group senders use the name saved in WhatsApp or the person's WhatsApp profile name, and their phone number when WhatsApp stores it. Names don't come from the Contacts integration.
- **Text search** ignores case, diacritics, and Arabic spelling variants such as hamza forms, taa marbuta, alef maqsura, tatweel, and harakat. It examines up to `scan_limit` recent messages (default 20,000, maximum 200,000) and reports when it stopped early.
- **Left out.** Hidden and locked chats, broadcast lists, status updates, channels, and system notices such as "joined the group" are never read.
- **New-message webhooks.** A subscription in **Settings › Webhooks** can send each new WhatsApp message to your own HTTPS endpoint, with the same chats and messages left out. See [Webhooks](webhooks/README.md).
- **Sending.** Sending needs the Footbridge WhatsApp Send shortcut. In **Settings › Integrations**, choose **Add Shortcut…** in the WhatsApp row. Footbridge signs the shortcut on this Mac and opens it in Shortcuts, where you click **Add Shortcut**. Then send a test message from the same row; it goes to your own number unless you change it. When Shortcuts asks whether the shortcut may send with WhatsApp, choose **Always Allow**. Footbridge never sends a message on its own.
- **Recipients.** `whatsapp_send_message` takes exactly one of `chat_id`, `phone`, or `group_name`, plus `text` of up to 20,000 characters. A `phone` must include the country code, such as `+15551234567`, and doesn't need an existing chat. `known_recipient` is `true` when a chat on this Mac is stored with that number; it can be `false` for someone you already chat with, because WhatsApp doesn't store the number for some chats. A group must be one you're still a member of, matched by its full name. A one-to-one chat that WhatsApp stores without a phone number can't be sent to.
- **Send results.** `status` is `accepted_locally`, `unknown`, or `failed`. `accepted_locally` means WhatsApp on this Mac accepted the message; it doesn't mean the message was delivered. `recorded_locally` says whether the message already appears in this Mac's WhatsApp history, with its `message_id`. A message is never resent automatically. When the status is `unknown`, check the chat with `whatsapp_get_chat` before sending again.
- **Send limits.** One message at a time, at least 5 seconds apart, and at most 30 an hour across all clients. Otherwise the tool returns `rate_limited` with `retry_after_seconds`. Messages are text only: no attachments, replies, mentions, or reactions.
- **Paused sending.** A send that times out usually means Shortcuts is waiting for permission. Footbridge then refuses further sends with `permission_required` until a test message from the WhatsApp row goes through.
- **Can this client send?** Read results include `can_send`. When it's `false`, `send_blocked` says why: `read_only_access`, `shortcut_not_set_up`, `duplicate_shortcuts`, or `needs_approval`.
- **Interactive card.** In clients that support MCP Apps, WhatsApp results show as a card: chats on the left and the selected conversation on the right, with photos, voice message transcripts, and date and unread dividers. Choosing a chat or **Earlier** reads more messages with `whatsapp_get_chat`, and photos load with `whatsapp_get_attachment` as they scroll into view. When the client can send, a reply box sends to the chat on screen only when you press Send (or ⌘↩); otherwise the card says why it can't. A send that matches more than one group shows the candidates to choose from. Reading in the card doesn't mark anything as read.
- **Format changes.** A WhatsApp update can change how it stores data. Footbridge checks the parts it needs and returns `unsupported_schema`, naming what's missing and the WhatsApp version, instead of guessing. Message types it doesn't recognize come back as `other` with their raw type, and the result includes a warning.

## Mail

To search and read mail, allow the **Mail folder** (`~/Library/Mail`) on macOS 27.3 or later, or **Full Disk Access** on earlier versions. Footbridge opens the local index read-only. Composing, sending, moving, and changing messages require **Automation** for Mail.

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
- **Titles, headings, and links.** Read with `format: "markdown"` or `"html"` to keep heading levels and labeled links (`https`, `http`, `mailto`, `tel`). Other link destinations are dropped, leaving their labels. When the first paragraph matches the note title, rich reads return it as a title heading. On write, a matching first paragraph or heading is reused: sending `title: "Trip"` with `# Trip` and `## Hotels` creates one title, not two. Plain-text reads still return just the text.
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
- **Footbridge's own shortcuts.** The Footbridge Weather and Footbridge WhatsApp Send shortcuts aren't listed and can't be run here, so clients reach them only through the Weather and WhatsApp tools, with those grants and limits. A shortcut of yours that runs one of them can still use it.

## iCloud Drive

No separate macOS privacy permission is required. Folders are chosen per client: when iCloud Drive is allowed for a client (in **New Client** or the client's detail in **Settings › Clients**), use **iCloud Drive folders › Add Folder…** to pick iCloud Drive itself or any folder inside it. A client can use only its own folders; another client's selection never applies to it. Choosing iCloud Drive itself shares everything Finder shows there, including app folders such as Pages, Numbers, and Obsidian; app data that Finder hides is never included. Folders outside iCloud Drive and `~/Library/Mobile Documents` itself are refused. At most 32 folders per client; removing a folder revokes access on the client's next request. A client with iCloud Drive allowed but no folders gets `source_unavailable`.

Changes require the client's iCloud Drive level to be **Full Access**. **Read Only** permits reading and searching without changing files. Existing clients retain their prior Allow changes setting as Full Access or Read Only. Downgrading applies on the client's next request, including to upload links it already holds; uploads also recheck access after receiving the body and before saving the file.

| Tool | Changes data | What it does |
|---|---|---|
| `icloud_drive_list_items` | | Lists the client's selected folders or the direct children of an `item_id` |
| `icloud_drive_search_files` | | Searches file and folder names case-insensitively and recursively; it does not search contents |
| `icloud_drive_get_metadata` | | Returns item name, directory flag, size, dates, iCloud status, and download status |
| `icloud_drive_read_file` | | Reads UTF-8 text or extracts text from PDFs; HTML and other unsupported formats are refused |
| `icloud_drive_download_file` | | Returns a file as base64, up to 1 MB |
| `icloud_drive_get_download_link` | | Returns a private link that downloads one file up to 100 MB |
| `icloud_drive_create_folder` | Yes | Creates a folder inside a folder |
| `icloud_drive_create_file` | Yes | Creates a UTF-8 text file, up to 1 MB |
| `icloud_drive_upload_file` | Yes | Creates a file from base64 content, up to 1 MB |
| `icloud_drive_get_upload_link` | Yes | Returns a private link that accepts one `PUT` of a file up to 100 MB |
| `icloud_drive_rename_item` | Yes | Renames a file or folder |
| `icloud_drive_move_item` | Yes | Moves a file or folder into another folder |
| `icloud_drive_copy_item` | Yes | Copies a file or folder, including everything inside it |
| `icloud_drive_trash_item` | Yes | Moves a file or folder to the Trash |
| `icloud_drive_share_file` | Yes | Returns a public link to one file up to 1 GB that anyone with the URL can download until it expires (30 minutes by default, up to 7 days) |
| `icloud_drive_stop_sharing` | Yes | Withdraws a share link so it stops working at once |

List and search results use bounded `limit`/`offset` paging. Recursive search scans at most 10,000 entries and reports `scan_limited` when it stops early; a whole iCloud Drive with more items than that is only partly searched. Text reads default to 100,000 characters and allow up to 500,000; source files are limited to 8 MiB. If an iCloud-only file is not downloaded, a read/download request starts its download and returns `content_unavailable`; retry after sync completes. The tools never edit the contents of an existing file or retrieve file revisions.

Download links are for files too large to return inline. The file is not read into the AI conversation; the client (for example an agent with an HTTP tool, or the user in a browser) fetches the URL directly. A link works for one `GET`, expires after 10 minutes, and works only through the Footbridge address (local, private network, or remote) the client used to request it. When the link is used, Footbridge checks again that the client is active, still allowed iCloud Drive, and still has the file's folder selected. Links are kept in memory only, so restarting Footbridge invalidates them; a transfer must finish within the server's 10-minute write timeout. Unused, expired, or reused links return HTTP 401, which counts toward the failed-attempt limit on network listeners.

Changes follow these rules:

- **Name conflicts.** If the name is taken, the change fails with `conflict`, or with `on_conflict: "keep_both"` the new item is numbered like Finder (`report 2.pdf`). Copying defaults to `keep_both`. A case-only rename is allowed.
- **Replacing a file.** `icloud_drive_create_file`, `icloud_drive_upload_file`, and `icloud_drive_get_upload_link` also accept `on_conflict: "replace"`. The existing file with that name is moved to the Trash and the new file takes its place; the result includes `"replaced": true`. If the new file can't be put in place, the old one is moved back. Folders and packages are never replaced (`conflict`), and renaming, moving, copying, and creating folders refuse `replace`. Because they can now move a file to the Trash, these three tools are marked destructive. Files are never edited in place.
- **Delete means Trash.** `icloud_drive_trash_item` moves the item to the Trash, where you can recover it. There is no permanent delete and no way to empty the Trash.
- **Protected items.** A folder you selected for the client, and an app folder such as Pages inside a whole-drive selection, cannot be renamed, moved, copied, or trashed. A package (a `.pages` or `.app` bundle, for example) can be changed as one item but not opened up. A folder can't be moved or copied into itself.
- **Names.** Names must be 1 to 255 bytes, with no `/` or `:`, no control characters, no leading or trailing space, and no leading `.`.
- **Copies** are limited to 2 GB and 5,000 items, and a copy of a file that isn't downloaded yet starts the download and returns `content_unavailable`.
- **Upload links** are for files too large to send inline. The client sends the file with one HTTP `PUT` to the link within 10 minutes, on the same Footbridge address it requested the link from. Footbridge checks the destination when it issues the link and again when the file arrives, accepts up to 100 MB, and handles at most two uploads at once (a third gets HTTP 503 with `Retry-After`). The upload is staged in a private folder inside Footbridge's support directory and moved into iCloud Drive; if it fails, the staged file is deleted. A used, expired, or unknown link returns HTTP 401. Links are kept in memory only, so restarting Footbridge invalidates them.

Public share links are a separate per-client switch, **Allow sharing**, which is off by default and independent of Full Access. It can explicitly permit public links even with Read Only access. With it on, `icloud_drive_share_file` creates a link to one file that anyone who has the URL can open, with no sign-in:

- **It is public.** Treat the URL like the file itself. Anyone it is passed to can download the file as often as they like until it expires, and a download can't be taken back. Use `icloud_drive_stop_sharing` (or turn off Allow sharing for the client, which blocks all of its links on the next request) to stop further downloads.
- **Expiry is chosen per link.** `expires_in_minutes` is 1 to 10,080 (7 days) and defaults to 30. Share links are saved in Footbridge's support folder, so they survive a restart; only a hash of each link is stored.
- **Remote access is required.** A link is created only when the request arrived over the public remote address, and it is served only on that address. Over the local or private-network address the tool fails with `unsupported_operation`, because the link would not work for anyone else. Turn on **Remote access** in Settings first. If remote access is switched off, shared links stop working until it is back.
- **Files only, up to 1 GB.** The file is read from iCloud Drive each time it is downloaded, so edits made while the link is live are what recipients get. If the file is moved, renamed, or trashed, the link stops working. A file that isn't downloaded from iCloud yet returns an error until it is.
- **Served safely.** The file is always sent as a download (never displayed by a browser), with no sniffing, a sandbox policy, and a no-index header. Range requests work, so large downloads can resume.
- **Limits.** At most 32 active links per client and 256 in total, and at most eight shared downloads at once (others get HTTP 503 with `Retry-After`). A download may take up to an hour, provided the receiver keeps reading: if it stalls for a minute the transfer ends and can be resumed with a range request. Footbridge checks the client, the iCloud Drive grant, Allow sharing, and the client's folders on every download. An invalid, expired, or withdrawn link returns HTTP 401, which counts toward the failed-attempt limit.
- **Your Mac serves the file.** Downloads use this Mac's connection and need it to be awake and online. The remote connection may limit bandwidth.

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

## Weather

No macOS privacy permission is required, but Weather needs the **Footbridge Weather** shortcut. In **Settings › Integrations**, the Weather row shows whether the shortcut is in your Shortcuts library; **Add Shortcut…** creates it, signs it on this Mac, and opens it in Shortcuts, where you click **Add Shortcut**. Until then, the tools return `source_unavailable`. Don't rename or edit the shortcut. If more than one shortcut is named Footbridge Weather, the tools return `ambiguous_identifier` until you delete the extra ones.

The shortcut uses the Shortcuts app's own weather actions, so each Mac fetches its own weather from Apple, and Footbridge doesn't use a weather service account or API key. Footbridge runs the shortcut with the `shortcuts` command built into macOS. The city, state, and country a client sends go to Apple to find the place and its weather. Weather doesn't use the Mac's location and doesn't need the Location grant.

After you add the shortcut, Footbridge automatically runs current, daily, and hourly weather once for Cupertino, California. Shortcuts may ask you to allow each action; choose **Always Allow** to save that action's approval. About a minute later, so Apple's location limit has cleared, Footbridge runs each action once more to check that the approval was saved. If a check waits for a prompt again, for example because you chose **Allow Once**, the row says the approval wasn't saved and offers **Run Setup Again**. These sample place details are sent to Apple. The Weather row shows setup progress and lets you retry if a run fails.

| Tool | Changes data | What it does |
|---|---|---|
| `weather_get_current` | | Returns the current condition, temperature, feels-like temperature, the day's high and low, humidity, dew point, pressure, visibility, wind, UV index, chance and amount of precipitation, sunrise, sunset, and air quality when Apple provides them |
| `weather_get_forecast` | | Returns a daily forecast (about 10 days) or an hourly forecast (about 25 hours from the current hour), optionally limited to the first `limit` periods |

- **Place.** `city` and `country` are required and `state` is optional. Apple looks up the place from these fields, and every result's `location.matched_address` shows the address it matched so the caller can check it. Without a country, Apple tends to match a same-named city in the Mac's own region, so the tools require one. Names in other languages, such as Arabic, work.
- **Units.** Measurements are text in the units and number format set on the Mac, for example `9°C`, `30.33 inHg`, `4.31 mph`, or `58,174.911 ft`. Humidity and chance of precipitation are returned as whole percentages, wind direction in degrees, and UV index and air-quality index as numbers. Air-quality scales differ by country.
- **Times.** Times are ISO 8601 in the Mac's time zone, not the place's. Each daily period has `starts_at`, which is local midnight at the place shown in the Mac's time zone, and `date`, the calendar day at the place.
- **Fields.** Fields Apple doesn't provide for a period are left out. Daily periods don't include feels-like, pressure, or visibility; hourly periods don't include high, low, sunrise, or sunset.
- **Errors.** An unknown place returns `not_found`. When Apple's location service limits requests from this Mac, after about five quick lookups, the tools return the retryable `rate_limited`; it clears after about a minute. Other shortcut failures return `shortcut_failed` with the shortcut's message. A run that takes longer than 60 seconds returns `timeout`; its message says Shortcuts may be waiting for approval on the Mac and points to **Run Permission Setup** in the Weather row.
