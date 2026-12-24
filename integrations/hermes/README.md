# Footbridge for Hermes

Gives Hermes access to the Apple apps on your Mac through [Footbridge](https://github.com/mrahmadt/footbridge), a menu-bar app that speaks MCP: SMS and iMessage in Messages, WhatsApp, iCloud Drive, Reminders, Notes, Mail, Calendar, Contacts, Shortcuts, Maps, Location, and Weather (81 tools in 12 integrations).

This is a portable Agent Plugins v1 package: `mcp.json` registers the Footbridge stdio server and `skills/footbridge/` tells Hermes how to use it safely.

## Install

1. Install Footbridge on an Apple silicon or Intel Mac running macOS 14 or later. Download it from the [latest release](https://github.com/mrahmadt/footbridge/releases/latest), drag it to Applications, and open it. Footbridge must be running.
2. In Footbridge, open **Settings > Permissions** and allow the macOS permissions for the apps you plan to use.
3. In **Settings > Clients**, choose **New Client...**, name it `Hermes`, and switch on only the apps Hermes may use. Copy the key. It is shown once.
4. Add the key to `~/.hermes/.env`:

   ```sh
   FOOTBRIDGE_API_KEY=<the key from step 3>
   ```

5. Install and enable the plugin:

   ```sh
   hermes plugins install footbridge
   hermes plugins enable footbridge
   ```

Then ask Hermes "What's on my calendar today?" or "Remind me to renew my passport on Monday at 9."

## Disclosure

- The plugin runs `bin/footbridge-mcp`, a short shell script (read it before you install) that starts `footbridge-engine stdio` from `/Applications/Footbridge.app` or `~/Applications/Footbridge.app`. That relay forwards MCP messages to the Footbridge app on this Mac over loopback and has no access of its own. If Footbridge is not installed or not running, tool calls fail with an error that says to install or open the app.
- The plugin ships no binary and downloads nothing. The relay comes from the Footbridge app you installed.
- The only credential is `FOOTBRIDGE_API_KEY`, read through Hermes's secret scope and sent to the relay as an environment variable. Hermes never sees your Apple data except in tool results you ask for.
- Footbridge decides what Hermes can reach. A new client can use no app until you switch apps on for it, and you can revoke or rotate its key at any time.
- Tools can change data: send messages and WhatsApp messages, write mail drafts, create or delete reminders, notes, calendar events, and iCloud Drive files. Mail is saved as a draft unless Hermes is told to send. Footbridge never retries a write that timed out.
- The plugin marks the Footbridge server as untrusted, so Hermes asks you before every tool call (Once, Session, or Always, per tool) and refuses tool calls in unattended runs such as cron.
- Maps and Weather requests go to Apple to be answered. Everything else stays on your Mac unless you configure a webhook or remote access in Footbridge.
- No telemetry.

See the [Footbridge documentation](https://github.com/mrahmadt/footbridge/tree/main/docs) for permissions, privacy, and the full tool list.
