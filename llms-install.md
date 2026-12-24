# Installing Footbridge for an AI agent

Footbridge is a macOS menu-bar app that runs an MCP server. An agent cannot finish the setup alone, because the user must install the app, allow macOS permissions, and create a client key. Do these steps in order and ask the user to do the parts marked **User**.

Requirements: an Apple silicon or Intel Mac running macOS 14 or later.

1. **User:** download `Footbridge-<version>-universal.dmg` from https://github.com/mrahmadt/footbridge/releases/latest, open it, drag **Footbridge** to **Applications**, and open Footbridge. It lives in the menu bar and must keep running.
2. **User:** in Footbridge, open **Settings > Permissions** and allow only the apps you need. To read Mail or Messages, grant the matching folder on macOS 27.3 or later, or Full Disk Access on earlier versions. WhatsApp needs WhatsApp for Mac signed in on this Mac; when macOS asks whether Footbridge may access data from other apps, allow it. Sending and other changes need Automation. Calendar, Reminders, Contacts, and Location have their own prompts.
3. **User:** in **Settings > Clients**, choose **New Client...**, name it after the agent, switch on only the apps that agent may use, and copy the key. The key is shown once.
4. Add this server to the agent's MCP configuration. Use the key from step 3, and do not echo it back or write it into the repository.

```json
{
  "mcpServers": {
    "footbridge": {
      "command": "/Applications/Footbridge.app/Contents/Helpers/footbridge-engine",
      "args": ["stdio"],
      "env": {
        "FOOTBRIDGE_API_KEY": "<the key from step 3>"
      }
    }
  }
}
```

5. Restart the client and call a tool such as `calendar_search_events` to check the connection.

Notes:

- `footbridge-engine stdio` is a relay to the running Footbridge app. It refuses to start without `FOOTBRIDGE_API_KEY`, and each request returns an error that says to open the app if Footbridge is not running.
- For clients that use HTTP, the app also serves `http://127.0.0.1:39281/mcp` with the key as a bearer token, or OAuth sign-in. See [docs/clients.md](docs/clients.md).
- Footbridge can add itself to Claude Desktop, Visual Studio Code (Copilot), and Cursor from **Connect in...** on the client's page.
