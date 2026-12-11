# Footbridge

Footbridge is a native macOS menu-bar app that gives MCP clients, such as AI assistants and automations, structured access to your Messages, Mail, Calendar, Reminders, Notes, Contacts, and Shortcuts. You decide which clients connect and which apps each one may use.

Footbridge is an open-source project from the makers of Yana, a personal AI assistant platform.

> **Pre-release (0.1.0), for local testing.** The 51 tools in the original seven integrations have live evidence on one Mac with macOS 26. Sixteen new iCloud Drive tools (six read, eight change, two public sharing) have automated filesystem-fixture coverage. The read and change tools were each checked once on a live iCloud Drive on one Mac; public share links have not been tried through the real public address. Six new Maps and Location tools passed one live run through the app on macOS 26.5.2. Synthetic Contacts create/update and Mail/Notes text-attachment retrieval passed, and the test records and temporary client were removed. MCP Inspector web rendered all four interactive cards and exercised their actions with synthetic data. The current local DMG is Developer ID-signed, **not notarized**. This evidence predates the rename from Yana-Apple to Footbridge on 2026-12-11: the DMG carries the former name, and the renamed build has passed only the automated tests and an unsigned package build. A clean install on macOS 14 or 15, third-party desktop-host card rendering, and access from a different network remain unverified. See [known limitations](docs/known-limitations.md) and the [requirements-to-tests matrix](docs/requirements-to-tests.md) for operation-specific results.

## What it does

- **Eleven integrations, 75 tools.** Search and read conversations and send messages; search, read, draft, send, reply, forward, move, and trash mail; manage events with correct occurrence and series handling; manage reminders and lists; read, write, delete, and restore notes; search, browse, create, and update contacts; list and run shortcuts; browse, search, read, download, create, upload, rename, move, copy, move to Trash, and share by public link files in the iCloud Drive folders you choose for each client; search places, find what's nearby, and get directions, travel times, and addresses with Apple Maps; get the Mac's current location; and get the current weather and daily or hourly forecasts for any city through a shortcut that runs on your Mac. Changes to iCloud Drive are off until you turn on Allow changes for a client, and public share links are off until you turn on Allow sharing for it; a replaced file goes to the Trash and nothing is deleted permanently. Maps and Weather requests go to Apple. See [Integrations](docs/integrations.md).
- **Per-client app grants.** Each client has its own key and starts with no integrations. You switch on the apps each client may use. Turning an integration off in Settings blocks it for every client.
- **Local, private-network, and public access.** Clients on this Mac connect over stdio or Streamable HTTP on `127.0.0.1`. You can also serve one private-network address with HTTPS and an allowlist, or turn on a public HTTPS address through Tailscale Funnel. Every request needs a client key or an approved OAuth sign-in.
- **Interactive results.** Clients that support MCP Apps show Mail, Calendar, Notes, and Reminders results as interactive cards. Every client also gets plain structured results.
- **Low-context mode.** A per-client option that replaces the full tool list with two tools that find and run tools on demand.
- **Mail and Messages webhooks.** Signed JSON POSTs to your own HTTPS endpoint when new mail or messages arrive, with durable at-least-once delivery. See [Webhooks](docs/webhooks/README.md).
- **No quotas or accounts.** No daily call limits, paid unlocks, client-count limits, or Footbridge service account. Safety limits on request size, concurrency, and failures still apply.

Footbridge does not control the mouse or keyboard, take screenshots, or drive arbitrary app interfaces. It uses Apple frameworks (EventKit, Contacts), the apps' own scripting interfaces, and read-only access to the Messages and Mail databases.

## Requirements

- A Mac with Apple silicon running macOS 14 Sonoma or later.
- The Apple apps you want to use, set up with your accounts.
- For SMS, an iPhone with **Text Message Forwarding** turned on for this Mac.
- For public remote access, a Tailscale account.

## Getting started

1. [Install Footbridge](docs/install.md) and open it. It appears in the menu bar.
2. In **Settings › Permissions**, allow the macOS permissions for the apps you plan to use.
3. In **Settings › Integrations**, check that the integrations you want are on.
4. In **Settings › Clients**, create a client, choose its integrations, and copy its key and configuration. The key is shown once.
5. Add the configuration to your MCP client. See [Connecting clients](docs/clients.md).

## Documentation

| Topic | Document |
|---|---|
| Approved next steps | [Roadmap](docs/roadmap.md) |
| Installing, updating, and uninstalling | [docs/install.md](docs/install.md) |
| Connecting MCP clients (stdio, HTTP, OAuth, low-context, interactive results) | [docs/clients.md](docs/clients.md) |
| Tools and their behavior | [docs/integrations.md](docs/integrations.md) |
| macOS permissions, data flows, logs, and retention | [docs/permissions-and-privacy.md](docs/permissions-and-privacy.md) |
| OAuth sign-in | [docs/oauth.md](docs/oauth.md) |
| Public remote access | [docs/remote-access.md](docs/remote-access.md) |
| Webhooks, schema, and receiver examples | [docs/webhooks/README.md](docs/webhooks/README.md) |
| Troubleshooting | [docs/troubleshooting.md](docs/troubleshooting.md) |
| Known limitations | [docs/known-limitations.md](docs/known-limitations.md) |
| Mac App Store assessment | [docs/app-store-feasibility.md](docs/app-store-feasibility.md) |
| Release notes | [docs/release-notes/0.1.0.md](docs/release-notes/0.1.0.md) |
| Requirements and test evidence | [docs/requirements-to-tests.md](docs/requirements-to-tests.md) |

## Building from source

See [CONTRIBUTING.md](CONTRIBUTING.md). You need Xcode 15 or later and Go 1.27.4 or later; people who install the app need neither.

## Security

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

Footbridge is licensed under the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) and [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for third-party components.

Apple, Mac, macOS, iMessage, and the names of Apple apps are trademarks of Apple Inc. Tailscale is a trademark of Tailscale Inc. Footbridge is not affiliated with or endorsed by either company.
