# Permissions and privacy

Footbridge runs entirely on your Mac, in your user account. It has no Footbridge account, server, analytics, crash reporting, or telemetry. Data leaves the Mac only in the ways listed under [Where data goes](#where-data-goes).

## macOS permissions

Request permissions in **Settings › Permissions**. Each permission only lets Footbridge reach that data. A client still needs the integration switched on globally and granted to that client. Request only the permissions for integrations you use; the others stay off.

| Permission | Needed by | Why |
|---|---|---|
| Contacts | Contacts; contact names in Messages results | Search, browse, create, and update contacts; no deletion tool |
| Calendars (full access) | Calendar | Read and change events through EventKit |
| Reminders (full access) | Reminders | Read and change reminders through EventKit |
| Location Services | Location | Find this Mac's current position through Core Location when a client asks for it |
| Automation: Mail | Mail | Compose drafts, send, reply, forward, move, mark, trash, and open messages through Mail's scripting interface |
| Automation: Notes | Notes | Read, create, update, delete, restore, and open notes through Notes' scripting interface |
| Automation: Messages | Messages | Send messages through Messages' scripting interface |
| Automation: Calendar | Calendar | Show an event in Calendar when a client asks to open it |
| Automation: Reminders | Reminders | Show a reminder in Reminders when a client asks to open it |
| Automation: Shortcuts Events | Shortcuts | List shortcuts and find the one a client asks to inspect or run |
| Mail folder | Mail and its webhooks | Read Mail's local index and messages (`~/Library/Mail`) |
| Messages folder | Messages and its webhooks | Read the local Messages database (`~/Library/Messages/chat.db`) |
| WhatsApp data | WhatsApp and its webhooks | Read WhatsApp for Mac's chat database (`~/Library/Group Containers/group.net.whatsapp.WhatsApp.shared`) |
| Folder selection | iCloud Drive | For each client, the system folder picker lets you choose iCloud Drive or folders inside it; no broad file-system permission is requested |
| Local Network | Private-network access and private webhook receivers | Serve clients and deliver webhooks on your local network |

Footbridge does not request Accessibility, Screen Recording, Input Monitoring, Camera, or Microphone. It never controls the mouse or keyboard or reads the screen.

**WhatsApp voice messages** are transcribed on this Mac with Apple's on-device speech recognition. In testing, macOS didn't ask for Speech Recognition permission for this. If it asks, allow it; otherwise voice messages come back without transcripts. Audio isn't sent anywhere, and transcripts are kept in memory only, never written to disk or logs.

**Automation status shows "Not checked"** when the target app isn't running, because macOS can only report Automation access for a running app. Open the app and check again, or request access, which opens the app.

**Local Network status shows "Not requested"** until you choose **Request**, because macOS has no way for an app to read this permission. Footbridge checks it by advertising and looking for its own Bonjour service on this Mac, and doing that before you've answered would show the macOS prompt. Once macOS has your answer, Footbridge checks again each time it starts or you return to it, showing "Checking…" at launch; these checks don't prompt. If you remove Footbridge from the Local Network list in System Settings, the next check shows the prompt again.

**Mail folder** and **Messages folder** are checked separately. Choose **Open System Settings**, then select Footbridge under **Privacy & Security › Full Disk Access**. On macOS 27.3 or later, choose just `~/Library/Mail`, `~/Library/Messages`, or both when macOS offers protected folders. On earlier versions, enable Full Disk Access. Footbridge opens the databases read-only and never writes to any Apple app's database.

**WhatsApp data shows "Not checked"** until the WhatsApp integration is on or you choose **Request**, because checking can make macOS ask whether Footbridge may access data from other apps. Allow it when asked. If you chose not to, choose **Open System Settings** and turn on Footbridge under **Privacy & Security › Full Disk Access**. If WhatsApp for Mac isn't installed, the row says so and offers **Get WhatsApp**. Footbridge opens WhatsApp's database read-only and never writes to it.

Mail, Messages and WhatsApp webhooks also monitor local database-directory change notifications, including SQLite write-ahead logs, while there is an enabled, authorized subscription and the encryption key is unlocked. Notifications only prompt a read-only check; they do not contain message payloads or leave the Mac. This adds no macOS permission category. Periodic checks continue if monitoring is unavailable.

**Revoking a permission** in System Settings takes effect immediately. Tools that need it return a permission error rather than an empty result, and the Permissions page shows the new status.

## Clients and grants

- Each client has its own key or OAuth sign-in and starts with no integrations.
- Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, and iCloud Drive have **Off**, **Read Only**, and **Full Access** levels per client. For WhatsApp, Full Access adds sending text messages. Read Only permits content retrieval, including attachments and webhook deliveries, but refuses changes and app-opening actions. It still exposes the content to the client; it is not a privacy filter. These are Footbridge permissions, separate from macOS privacy permissions.
- **Settings › Integrations** turns an integration off for every client, whatever their grants.
- Grants are checked on every request, for tool lists and calls, low-context discovery and dispatch, interactive-card actions, attachments, and webhook subscriptions and deliveries. A client can't reach a disabled integration by calling a tool name it already knows.
- **Shortcuts is a broad trust grant.** A shortcut can reach other apps, files, and network services on its own. Turning Mail off doesn't stop a shortcut from using Mail.
- **Location is precise unless you change it.** A client granted Location gets the Mac's precise position by default. Set its **Location precision** to **Approximate** to give it only an area of about 5 km. The engine enforces the setting on every request and refuses a result that doesn't match it.

## Where data goes

| Path | What leaves the Mac | Who controls it |
|---|---|---|
| MCP clients | Tool results: the Apple-app content the client requested, within its grants | You choose the clients. AI assistants usually send tool results to their own cloud models; read your client's privacy policy. |
| iCloud Drive | Files or metadata from the folders you choose for that client, only when it requests them; download links let whoever holds the link fetch that one file once within 10 minutes; with Full Access, the client can also create, rename, move, copy, and move to Trash items in those folders, upload links let whoever holds the link send one file once within 10 minutes; with Allow sharing on, a client can publish single files as public links that anyone on the internet who has the URL can download repeatedly until they expire (30 minutes by default, up to 7 days) | The owner selects/removes each client's folders in Settings › Clients; access starts Off, and **Allow sharing** is a separate switch, off by default and independent of file write access; sharing works only through the remote address and is checked again on every download; links can be withdrawn by the client, or all at once by turning the switch off; access is checked again when a link is used; a client can replace a file only by saving a new one in its place, which moves the old file to the Trash, and it can't delete permanently or empty the Trash |
| Apple Maps | For the Maps integration: the search text, addresses, and coordinates a client sends with each Maps request, along with the request metadata Apple's MapKit framework adds | Apple. Only clients granted Maps can send requests. See Apple's Maps privacy information. |
| Apple Weather | For the Weather integration: the city, state, and country a client sends, plus the Cupertino, California sample place used during setup, through the weather actions of the Footbridge Weather shortcut, which run in Shortcuts on this Mac. Adding the shortcut signs it with the `shortcuts` command, which may contact Apple. | Apple. Only clients granted Weather can send requests. Weather doesn't use the Mac's location. |
| WhatsApp | For WhatsApp sending: the text a client with Full Access sends with `whatsapp_send_message`, and your test messages, sent by WhatsApp for Mac through the Footbridge WhatsApp Send shortcut. Adding the shortcut signs it with the `shortcuts` command, which may contact Apple. Downloading a speech model for voice messages in the WhatsApp row contacts Apple; voice messages themselves are transcribed on this Mac. | WhatsApp and the recipients. Footbridge sends only when a client calls the tool, at most 30 messages an hour. |
| Webhooks | New-message events: metadata by default, and message text if you opt in per subscription | You add each destination and approve private-network ones. See [Webhooks](webhooks/README.md#what-a-payload-contains). |
| Public remote access | Encrypted MCP traffic relayed through Tailscale; Tailscale sees the device name, client IP addresses, and traffic timing and volume | Off by default. See [Public remote access](remote-access.md#what-tailscale-can-see). |
| Tailscale coordination | When remote access is on: this Mac's Tailscale identity, keys, and network metadata | Tailscale. See its privacy policy. |
| Software updates | Release builds request a signed update feed and, if enabled, the update itself from GitHub Releases and its asset hosts. Testing builds check `api.github.com` for the latest public release. GitHub receives the IP address and HTTP metadata such as the updater's user agent, not client keys or Apple-app content. System profiling is off. | Daily checks and automatic installation for release builds are on by default. Control both in **Settings › About**. |

The Location tool doesn't send your position anywhere except the client that asked; Core Location may use Apple's location service to work out where the Mac is, as it does for any app with Location Services.

Content returned to clients is treated as data. Text from messages, mail, notes, and events is never executed, and interactive cards display it sanitized, without loading remote images or scripts.

## What Footbridge stores

Everything is in `~/Library/Application Support/Footbridge/`, readable only by your user account, plus one Keychain item.

| Item | Contents | Retention |
|---|---|---|
| `clients.json` | Client names, integration grants, preferences, and SHA-256 hashes of keys; never the keys themselves | Until you delete the client |
| `config.json` | Server, network, remote access, and Mail attachment-folder settings | Until you change them |
| `oauth.db` | OAuth client registrations and SHA-256 digests of tokens | Tokens expire as described in [OAuth](oauth.md#tokens-and-limits) |
| `webhooks/webhooks.db` | Subscriptions, encrypted signing secrets, event metadata, and delivery attempts; message text is read from the source at delivery time and isn't stored | 14 days; events still pending delivery are kept until they finish |
| `logs/audit-*.jsonl` | One line per tool call: time, client ID, tool, integration, outcome, and connection type. Never arguments, results, or content | 30 days |
| `engine.log` | Operational messages and errors, without message content, keys, or tokens | Rotated at 5 MB; one previous file is kept |
| `remote/` | Tailscale device identity and certificates, encrypted | Until you choose **Forget This Mac…** |
| `runtime.json`, `engine.lock` | The running engine's local address and process lock | Replaced on each launch |
| Keychain item `Footbridge` / `engine-seal-key` | The key that encrypts webhook secrets and remote-access state | Until you delete it |

Recent activity appears in **Settings › Activity**. To delete everything, follow [Uninstall](install.md#uninstall).

## Limits

Footbridge has no usage quotas. To protect your Mac, it limits request size, concurrent requests, result size, failed sign-in attempts, and webhook queue size. See [Connecting clients](clients.md#limits) and [Webhooks](webhooks/README.md).
