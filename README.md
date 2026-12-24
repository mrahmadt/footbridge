<div align="center">

<img src="docs/images/logo.svg" width="128" alt="Footbridge logo">

# Footbridge

**Let your AI Agent work with the Apple apps on your Mac.**

Footbridge is a macOS app that connects AI assistants such as Claude and ChatGPT to your Messages, WhatsApp, Mail, Calendar, Reminders, Notes, and more. You decide which assistant can use which app.

<a href="https://github.com/mrahmadt/footbridge/releases/latest"><img src="docs/images/download-button.svg" width="320" alt="Download Footbridge for macOS"></a>

<a href="https://glama.ai/mcp/servers/mrahmadt/footbridge"><img src="https://glama.ai/mcp/servers/mrahmadt/footbridge/badges/score.svg" alt="Footbridge MCP server on Glama"></a>

[What it can do](#what-your-assistant-can-do) · [You stay in control](#you-stay-in-control) · [Install](#install) · [Quickstart](#quickstart) · [Documentation](#documentation)

</div>

https://github.com/user-attachments/assets/ae5c5a50-5fe0-41f6-aa01-060f3e56ef1b

## How it works

<img src="docs/images/how-it-works.png" alt="Your AI assistant connects to Footbridge on your Mac with its own key, and Footbridge gives it only the apps you allow.">

Footbridge sits in your menu bar and speaks [MCP](https://modelcontextprotocol.io) (Model Context Protocol), the standard AI apps use to connect to tools. Any assistant that supports MCP can read and act on your Apple apps and WhatsApp through it.

Each assistant you connect is a **client**. A client has its own key and can use only the apps you switch on for it.

## What your assistant can do

Footbridge has 12 integrations with 81 tools. Each name links to the full tool list.

<table>
<tr><th colspan="2" align="left">Integration</th><th align="left">What your assistant can do</th><th>Tools</th></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/messages.svg" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#messages"><b>Messages</b></a></td><td>Search and read conversations, and send iMessage or SMS.</td><td align="center">4</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/whatsapp.svg" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#whatsapp"><b>WhatsApp</b></a></td><td>Find chats, read conversations and unread messages, search messages, and send text messages in WhatsApp for Mac.</td><td align="center">6</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/mail.jpg" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#mail"><b>Mail</b></a></td><td>Search and read mail and attachments. Write, reply, and forward. Mark messages read, move them, or move them to the Trash.</td><td align="center">13</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/calendar.svg" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#calendar"><b>Calendar</b></a></td><td>Find events and free time. Create, change, reschedule, and cancel events, including one occurrence of a repeating event.</td><td align="center">8</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/reminders.png" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#reminders"><b>Reminders</b></a></td><td>Create, update, complete, and delete reminders and lists, with due dates, alerts, and repeats.</td><td align="center">10</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/notes.svg" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#notes"><b>Notes</b></a></td><td>Search, read, write, delete, and restore notes, as plain text, Markdown, or HTML.</td><td align="center">9</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/contacts.png" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#contacts"><b>Contacts</b></a></td><td>Search, browse, create, and update contacts.</td><td align="center">4</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/shortcuts.png" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#shortcuts"><b>Shortcuts</b></a></td><td>List your shortcuts and run them.</td><td align="center">3</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/icloud-drive.svg" width="32" alt=""></td><td nowrap><a href="docs/integrations.md#icloud-drive"><b>iCloud&nbsp;Drive</b></a></td><td>Browse, search, read, and download files in the folders you choose. If you allow it: create, upload, rename, move, copy, trash, and share files.</td><td align="center">16</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/maps.png" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#maps"><b>Maps</b></a></td><td>Search places, find what's nearby, and get directions, travel times, and addresses.</td><td align="center">5</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/location.svg" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#location"><b>Location</b></a></td><td>Get the Mac's current location, precise or approximate.</td><td align="center">1</td></tr>
<tr><td width="52" align="center"><img src="docs/images/icons/weather.png" width="32" height="32" alt=""></td><td nowrap><a href="docs/integrations.md#weather"><b>Weather</b></a></td><td>Get the current weather and daily or hourly forecasts for any city.</td><td align="center">2</td></tr>
</table>

Once an assistant is connected, ask in plain language:

- "What's on my calendar tomorrow, and when am I free for an hour?"
- "Find Maya's email about the offsite and draft a reply saying Thursday works."
- "Text Noor that I'm running ten minutes late."
- "Summarize my unread WhatsApp messages."
- "Remind me to renew my passport on Monday at 9."
- "Save these meeting notes to my Work folder in Notes."
- "Find the lease PDF in my iCloud Drive and summarize it."
- "How long is the drive from here to the airport?"
- "Will it rain in Lisbon, Portugal this weekend?"

## Interactive results

Assistants that support [MCP Apps](https://modelcontextprotocol.io/extensions/apps/overview) show Mail, Calendar, Notes, Reminders, and WhatsApp results as cards you can click: read a message and mark it read, tick off a reminder, open an event in Calendar, or read a WhatsApp chat and reply to it. Every other assistant gets the same results as text.

<table>
<tr>
<td width="50%" valign="top">
<picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/images/card-calendar-dark.png">
<img src="docs/images/card-calendar-light.png" alt="Calendar card listing today's and tomorrow's events, with one event opened to show its details and an Open in Calendar button">
</picture>
</td>
<td width="50%" valign="top">
<picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/images/card-reminders-dark.png">
<img src="docs/images/card-reminders-light.png" alt="Reminders card with reminders grouped by list, each with a checkbox, due date, and priority">
</picture>
</td>
</tr>
<tr>
<td width="50%" valign="top">
<picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/images/card-mail-dark.png">
<img src="docs/images/card-mail-light.png" alt="Mail card listing four messages, with one opened to show its text, attachments, and Open in Mail and Mark as read buttons">
</picture>
</td>
<td width="50%" valign="top">
<picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/images/card-notes-dark.png">
<img src="docs/images/card-notes-light.png" alt="Notes card listing four notes, with one opened to show its text and an Open in Notes button">
</picture>
</td>
</tr>
<tr>
<td colspan="2" valign="top">
<picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/images/card-whatsapp-dark.png">
<img src="docs/images/card-whatsapp-light.png" alt="WhatsApp card with unread chats on the left and a group conversation on the right, showing an unread divider, a voice message transcript, a photo, and a reply box">
</picture>
</td>
</tr>
</table>

The five cards, shown with sample data. [Tested clients](docs/clients.md#tested-clients) lists where they have been checked.

## You stay in control

- **Per-client access:** each integration starts Off. Choose Read Only or Full Access for Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, and iCloud Drive. You can change access, rotate the client's key, or revoke it at any time.
- **Global off switch:** turning an integration off in Settings blocks it for every client.
- **Drafts first:** Mail saves new messages, replies, and forwards to Drafts unless the assistant is told to send.
- **Recoverable deletes:** deleted mail and files go to the Trash, and deleted notes go to Recently Deleted. Deleting a reminder or cancelling an event is permanent.
- **Folder limits:** iCloud Drive access covers only the folders you pick. Changes require Full Access; public links require the separate Allow sharing switch, even with Read Only access.
- **No remote control:** Footbridge doesn't move the mouse, type, take screenshots, or run arbitrary scripts. It uses Apple's frameworks, the apps' own scripting interfaces, the shortcuts it adds for Weather and WhatsApp sending, and read-only access to the Messages, Mail, and WhatsApp databases.
- **Local data:** your data stays on your Mac unless it goes to an assistant you authorized, a webhook you set up, or remote access you turned on. Maps and Weather requests go to Apple to be answered.

## Ways to connect

| Where the assistant runs | How it connects |
|---|---|
| On this Mac | A local command (stdio), or `http://127.0.0.1:39281/mcp` |
| Another device on your network | One address you choose, with HTTPS and a list of allowed devices |
| Anywhere on the internet | A public HTTPS address through Tailscale Funnel, off until you turn it on |

Every request needs the client's key or an OAuth sign-in that you approve on the Mac.

- **One-click setup:** **Connect in…** adds Footbridge to Claude Desktop, Visual Studio Code (Copilot), or Cursor.
- **ChatGPT:** connects through the public address with OAuth sign-in.
- **Other MCP clients:** paste the configuration that Footbridge generates. See [Connecting clients](docs/clients.md).
- **Webhooks:** Footbridge can send a signed POST to your HTTPS endpoint when new mail, messages or WhatsApp messages arrive. See [Webhooks](docs/webhooks/README.md).
- **Low-context mode:** a per-client option that replaces the full tool list with two tools that find and run tools on demand, which keeps the assistant's context small.

## Requirements

- An Apple silicon or Intel Mac running macOS 14 Sonoma or later.
- The Apple apps you want to use, set up with your accounts.
- For WhatsApp, [WhatsApp for Mac](https://apps.apple.com/app/id310633997) installed and signed in on this Mac.
- For SMS, an iPhone with **Text Message Forwarding** turned on for this Mac.
- For public remote access, a Tailscale account.

## Install

1. Download `Footbridge-0.3.0-universal.dmg` from the [latest release](https://github.com/mrahmadt/footbridge/releases/latest). The same app runs natively on Apple silicon and Intel.
2. Open it and drag **Footbridge** to **Applications**.
3. Open Footbridge from Applications.

The app is signed with a Developer ID and notarized by Apple, and it updates itself from GitHub Releases. [Installing Footbridge](docs/install.md) covers checksums and updates.

To build from source instead, you need Xcode 15 or later and Go 1.27.4 or later:

```sh
git clone https://github.com/mrahmadt/footbridge.git
cd footbridge
Scripts/build-development-app.sh --install
open ~/Applications/Footbridge.app
```

[CONTRIBUTING.md](CONTRIBUTING.md) covers code signing and tests.

## Quickstart

1. Open Footbridge. It appears in the menu bar, with no Dock icon, and opens Settings.
2. In **Settings › Permissions**, allow the macOS permissions for the apps you plan to use.
3. In **Settings › Clients**, choose **New Client…**, name it, and select the apps it may use.
4. Choose **Connect in…** to set up Claude Desktop, Visual Studio Code, or Cursor. For another client, copy the key and configuration. The key is shown once.
5. Restart the assistant and ask it "What's on my calendar today?"

## Documentation

| Topic | Document |
|---|---|
| Installing, updating, and uninstalling | [docs/install.md](docs/install.md) |
| Connecting MCP clients (stdio, HTTP, OAuth, low-context, interactive results) | [docs/clients.md](docs/clients.md) |
| Tools and their behavior | [docs/integrations.md](docs/integrations.md) |
| macOS permissions, data flows, logs, and retention | [docs/permissions-and-privacy.md](docs/permissions-and-privacy.md) |
| OAuth sign-in | [docs/oauth.md](docs/oauth.md) |
| Public remote access | [docs/remote-access.md](docs/remote-access.md) |
| Webhooks, schema, and receiver examples | [docs/webhooks/README.md](docs/webhooks/README.md) |
| Troubleshooting | [docs/troubleshooting.md](docs/troubleshooting.md) |
| Known limitations | [docs/known-limitations.md](docs/known-limitations.md) |
| Release notes | [docs/release-notes/0.3.0.md](docs/release-notes/0.3.0.md) |
| Building and contributing | [CONTRIBUTING.md](CONTRIBUTING.md) |
| Reporting a vulnerability | [SECURITY.md](SECURITY.md) |

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE) and [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for third-party components.

Footbridge is an open-source project from the makers of Yana, a personal AI assistant platform.

Apple, Mac, macOS, iMessage, and the names of Apple apps are trademarks of Apple Inc. WhatsApp is a trademark of WhatsApp LLC. Tailscale is a trademark of Tailscale Inc. Footbridge is not affiliated with or endorsed by any of these companies.
