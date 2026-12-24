# Connecting clients

A **client** is one app or device that connects to Footbridge, such as an AI assistant, an IDE, or an automation. Create a separate client for each so you can see its activity and revoke it on its own.

## Create a client

1. Open **Settings › Clients** and choose **New Client…**.
2. Enter a name that tells you which app or device holds the key.
3. Select the integrations this client may use. Nothing is selected by default.
4. Choose **Create Client**.
5. Copy the key and one of the generated configurations, or choose **Connect in…** for a supported local client. **The key is shown only once.** Footbridge stores only a hash of it, so a lost key must be rotated.

**Connect in…** can add the local stdio server to Claude Desktop, Visual Studio Code's Copilot global configuration, or Cursor's user configuration. It preserves unrelated settings, refuses a conflicting server entry, backs up an existing file before changing it, and restricts the resulting configuration file to the current macOS user. The API key is stored in that client configuration so the client can authenticate; protect the file like a credential. Restart the client after setup.

ChatGPT does not read a local stdio configuration. It connects only to a public HTTPS endpoint, such as the address from [public remote access](remote-access.md), or to an approved tunnel, and it cannot send an API key: use OAuth sign-in. Its own plan and workspace permissions decide who may add a custom MCP server and whether tools that change data are available. Set that up in ChatGPT itself; Footbridge does not change ChatGPT settings. A public URL is not authentication, and remote access remains off until you explicitly enable and configure it.

You can still copy either generated configuration and merge it manually into another client's settings.

## Connection methods

| Method | Use it when | Authentication |
|---|---|---|
| stdio | The client starts MCP servers as local commands | API key in `FOOTBRIDGE_API_KEY` |
| Streamable HTTP on this Mac | The client connects to an MCP URL | API key as a bearer token, or OAuth sign-in |
| Streamable HTTP on a private network | The client runs on another device on your network | Same as above, plus the address allowlist |
| Public remote access | The client runs elsewhere on the internet | Same as above; see [Public remote access](remote-access.md) |

Every method goes through the same server, so the client's identity, integration grants, interactive-result preference, and low-context setting are identical whichever one it uses.

### stdio

The generated configuration looks like this:

```json
{
  "mcpServers": {
    "footbridge": {
      "command": "/Applications/Footbridge.app/Contents/Helpers/footbridge-engine",
      "args": ["stdio"],
      "env": {
        "FOOTBRIDGE_API_KEY": "<the client's key>"
      }
    }
  }
}
```

`footbridge-engine stdio` is a small relay. It forwards the client's messages to the Footbridge app's local server with the key from `FOOTBRIDGE_API_KEY`; it has no access of its own. The Footbridge app must be running. If it isn't, each request returns an error that says to open the app. The relay refuses to start without a key and only connects to the app on this Mac.

Some clients store `env` values in plain text in their own configuration files. Protect those files like any other credential, and rotate the key if one is exposed.

### Streamable HTTP

```json
{
  "mcpServers": {
    "footbridge": {
      "type": "http",
      "url": "http://127.0.0.1:39281/mcp",
      "headers": {
        "Authorization": "Bearer <the client's key>"
      }
    }
  }
}
```

The default address is `http://127.0.0.1:39281/mcp`. **Settings › Server** shows the current address and lets you change the port. Field names such as `type`, `url`, and `headers` vary between clients; use the names your client documents.

The server rejects requests whose `Host` header isn't one of its own addresses, and browser requests whose `Origin` differs from the server's own address. This protects against DNS rebinding and cross-site requests. Web pages on other sites can't call Footbridge.

### OAuth sign-in

HTTP clients that support MCP authorization can sign in through the browser instead of using a pasted key. Add only the URL, without a header. You approve each sign-in on the Mac after comparing a match code. See [Signing in with OAuth](oauth.md).

### Private network

To connect from another device, open **Settings › Server › Private network**:

1. Turn on **Allow connections from other devices**.
2. Choose the address Footbridge listens on. It never listens on every interface.
3. Choose the encryption:
   - **HTTPS with a Footbridge certificate:** a self-signed certificate. Compare the fingerprint shown in Settings the first time a client connects, or trust the certificate on that device.
   - **HTTPS with my certificate:** a certificate and key you provide.
   - **None; my network path is already encrypted:** plain HTTP, only for an interface that belongs to an encrypted VPN such as WireGuard.
4. Under **Allowed devices**, enter IPv4 or IPv6 addresses or CIDR ranges, one per line. Other devices are refused before authentication.
5. Optionally, add the hostnames clients will use, such as `mac.lan`.
6. Choose **Apply** and copy the address shown.

The allowlist adds to authentication; every request still needs a key or sign-in. A VLAN or other network isolation must be set up on your router or switch. Footbridge can't create or verify it.

## Interactive results (MCP Apps)

Clients that support the [MCP Apps extension](https://modelcontextprotocol.io/extensions/apps/overview) can show Mail, Calendar, Notes, Reminders, and WhatsApp results as interactive cards. Cards run in the client's sandbox, use only resources bundled in Footbridge, load no remote scripts, images, or fonts, and display message and note content as sanitized data. Every action a card takes is a normal tool call with the same permission checks.

The WhatsApp card shows photos that `whatsapp_get_attachment` returns as `data:` images, which the MCP Apps specification allows in every card. A client that blocks them, as MCP Inspector 2.18.0 does, shows a placeholder instead.

- **Settings › Clients › Default for clients › Show interactive results** sets the default.
- Each client's **Interactive results** setting can be **Use default**, **On**, or **Off**. Clients set to On or Off keep that choice when the default changes.

Clients without MCP Apps support ignore the cards and use the structured result and text that every tool returns.

## Low-context mode

Low-context mode replaces the full tool list with two tools:

- `footbridge_discover` lists the tools this client may use, optionally filtered by integration or words, and returns full input schemas for the tools you name.
- `footbridge_dispatch` runs one of those tools with its arguments.

This keeps the client's context small when it doesn't need the full tool list in every request. The same integration grants apply: `footbridge_discover` lists only allowed tools, and `footbridge_dispatch` refuses tools from integrations the client may not use. Interactive results aren't available in low-context mode; the client gets plain results.

Turn it on per client under **Results › Low-context mode**.

## Packages for other platforms

The repository carries listing files for MCP directories and agent platforms. They contain no new behavior: each one starts the same `footbridge-engine stdio` relay and needs the Footbridge app installed and running. These packages are not part of the tested-clients list below.

| File | Used by |
|---|---|
| `server.json` | The official MCP Registry. It points to the MCP Bundle attached to the release |
| `integrations/mcpb/manifest.json` | The MCP Bundle (`.mcpb`). `Scripts/package-mcpb.sh /path/to/Footbridge.app` packs the relay from a release build |
| `gemini-extension.json` | Gemini CLI extensions |
| `integrations/hermes/` | A Hermes Agent plugin: the relay plus a skill for using the tools safely |
| `integrations/openclaw/footbridge/` | An OpenClaw skill that registers the relay with `openclaw mcp add` |
| `llms-install.md` | Setup steps for an agent that installs MCP servers from a README |

## Managing access

| Action | Where | Effect |
|---|---|---|
| Change access | Client's **Allowed integrations** | Choose **Off**, **Read Only**, or **Full Access** for Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, and iCloud Drive; applies to the next request, including open connections |
| Turn an integration off for everyone | **Settings › Integrations** | Blocks it for every client regardless of their grants |
| Rotate the key | **Rotate Key…** | The old key stops working immediately; OAuth sign-ins for the client end |
| Revoke | **Revoke…** | The key stops working immediately and can't be restored |
| Delete | **Delete Client…**, shown after the client is revoked | Removes the client and its settings |

Revoking or removing access affects every later request and every webhook delivery not yet sent. An operation already handed to an Apple app, such as a message accepted by Messages, finishes. A webhook already transmitted can't be recalled.

New clients start with every integration **Off**, including clients created during OAuth approval. **Read Only** is recommended when enabling an integration: it allows search, lists, content, and attachments, but not creating, sending, editing, deleting, marking items read or complete, or opening items in another app. **Full Access** adds supported changes; it does not override macOS permissions, global switches, or folder limits. Shortcuts, Maps, Location, and Weather retain their on/off switches.

Existing clients keep their permissions after upgrading: previously enabled integrations become Full Access, except iCloud Drive, whose level preserves its previous Allow changes setting. Disabled integrations stay Off. New grants made through the legacy boolean control API default to Read Only for the seven integrations above.

iCloud Drive's **Allow sharing** remains independent of the access level. Turning on Full Access does not enable public links or add folders. Allow sharing can explicitly permit public links even with Read Only access. Clients can withdraw their own links while the integration is enabled, even after Allow sharing is turned off.

**Shortcuts is a broad trust grant.** A shortcut can use other apps, files, and network services even when the client isn't allowed to use those integrations directly. Grant Shortcuts only to clients you would trust with everything your shortcuts can do.

## Limits

These limits protect your Mac. They aren't usage quotas.

| Limit | Value |
|---|---|
| Request body | 4 MB |
| Tool result | 2 MB |
| Requests in progress per listener | 32 (more receive `503`) |
| Apple-app operations in progress | 6 (others wait) |
| Failed authentication (private-network and public addresses) | After 10 failures in a minute from one address, that address receives `429` for 5 minutes; while there are 200 or more failures a minute across all addresses, any address with a recent failure is refused and addresses without failures keep working |

## Tested clients

These tests used 0.1.0 builds, with dedicated test clients. Client versions and environment details are listed where captured; an unexposed version or omitted environment detail was not retained. Other MCP clients may work, but haven't been verified.

| Client | Version | Tested |
|---|---|---|
| MCP Inspector CLI | 2.18.0 | stdio with an API key; Streamable HTTP with an API key; OAuth sign-in, including registration, approval on the Mac, and a client limited to its granted integration; the interactive-result metadata and resources |
| MCP Inspector web | 2.18.0, Chromium 158.0.8127.18 | Rendered all five bundled cards over loopback HTTP with sample data. Mail loaded a body and marked a message read; Calendar opened the requested recurring occurrence; Notes loaded a body and opened the note; Reminders completed and reopened a reminder; WhatsApp showed unread messages, opened a chat, loaded earlier messages, and sent a reply to the synthetic fixture, with the photo placeholder because Inspector blocks `data:` images. With cards off, Inspector CLI returned matching text and structured results for each search. |
| Claude Desktop | 18.35363.2; 19.56994.1 for WhatsApp | stdio through the bundled relay. With sample data, all four cards rendered inline. Mail loaded a body, opened the message and marked it read; Calendar expanded and opened the event; Notes loaded a body and opened the note; Reminders completed, reopened and opened a reminder. With a 0.2.1 development build and sample data, the WhatsApp card rendered inline with its photo and a chat photo, switched chats, and loaded earlier messages through a tool call from the card. With the signed 0.3.0 release and real WhatsApp data, the card showed unread chats with photos and voice message transcripts, and a reply sent from the card arrived. |
| ChatGPT web | Version not exposed | Streamable HTTP with OAuth through public remote access. A Reminders-only client searched for one dedicated test reminder; the matching result and an interactive Reminders card rendered. No write action was tested. The temporary client and custom app were removed and public remote access was turned off after the test. |
| Claude Code | 2.1.330 | stdio and Streamable HTTP with an API key, calling a tool through each |
| GitHub Copilot CLI | 1.0.112 | `mcp get footbridge --json` recognized the app-installed Copilot Global stdio entry and helper command in a disposable profile. This tested config parsing, not a tool invocation or VS Code rendering. |

Claude Code was given both configurations above in a file passed with `--mcp-config`, with `"type": "stdio"` on the stdio entry. It expands environment variables in values, such as `"Bearer ${FOOTBRIDGE_KEY}"`, so the key didn't have to be written into the file.

A follow-up used a temporary stdio configuration derived from the app-generated Claude Desktop entry: Claude Code CLI connected and called `notes_search_notes` once with a unique query. The call returned non-error output, but its result count was not confirmed. This verifies neither the Claude Desktop app configuration nor MCP Apps rendering.

Not yet tested:

- ChatGPT write actions, including interactive completion/reopen actions; the web test covered only a read-only Reminders search and card rendering.
- Rendering interactive results in Cursor or VS Code. VS Code loaded the tools from a Streamable HTTP entry, but no card has been rendered there yet.
- The WhatsApp card in ChatGPT.
- Claude Desktop with real Apple data and the app-generated configuration. The rendering test used a temporary relay entry and sample data.
- Clients that accept only one JSON Schema type per field. Some optional fields are declared as `"type": ["null", …]`, which such clients may reject or simplify.
