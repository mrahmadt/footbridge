# Public remote access

Public remote access gives this Mac an HTTPS address on the internet, so MCP clients that are not on your Mac or your network can reach Footbridge. It uses [Tailscale Funnel](https://tailscale.com/kb/1223/funnel), which Footbridge runs inside its own engine. You do not install the Tailscale app or run terminal commands.

Remote access is **off** until you turn it on. A public address is not a password: every request still needs a client key or an approved OAuth sign-in, and each client only reaches the integrations you granted it.

- [Before you start](#before-you-start)
- [Turning it on](#turning-it-on)
- [Connecting a client](#connecting-a-client)
- [Who can connect](#who-can-connect)
- [What Tailscale can see](#what-tailscale-can-see)
- [When remote access runs](#when-remote-access-runs)
- [Forget This Mac](#forget-this-mac)
- [Stored files](#stored-files)
- [Building from source](#building-from-source)
- [Limitations](#limitations)

## Before you start

You need:

- A Tailscale account. Check Tailscale's current plans for Funnel availability and limits; Footbridge does not pay for or manage your account.
- Permission to change your tailnet's settings, or help from its administrator:
  - **MagicDNS** and **HTTPS certificates** turned on in the [DNS settings](https://login.tailscale.com/admin/dns).
  - The `funnel` node attribute granted to this device in the [tailnet policy file](https://login.tailscale.com/admin/acls/file), with port 443 allowed. A policy that grants Funnel to every member looks like this:

    ```json
    "nodeAttrs": [
      { "target": ["autogroup:member"], "attr": ["funnel"] }
    ]
    ```

- Your Mac awake, online and signed in, with Footbridge running. By default, Footbridge prevents idle sleep while the service is on and the Mac is plugged in. You can turn this off in **Settings › Server**.

See Tailscale's [Funnel documentation](https://tailscale.com/kb/1223/funnel) for the current requirements.

## Turning it on

1. Open **Settings › Server** and scroll to **Public remote access**.
2. Turn on **Allow connections from the internet**.
3. When the status shows **Waiting for sign-in**, select **Sign In in Browser** and sign in to Tailscale. Footbridge only opens the sign-in page; it never sees your Tailscale password.
4. If your tailnet requires device approval, the status shows **Waiting for device approval**. Select **Open Admin Console** and approve the device.
5. If the status shows **Needs a tailnet setting**, the message names what is missing. Select **Open DNS Settings** or **Open Access Controls**, make the change, and wait. Footbridge checks again every 20 seconds.
6. The first certificate can take a minute. When the status shows **Online**, the **Endpoint** row shows an address such as `https://footbridge.your-tailnet.ts.net/mcp`. Select **Copy**.

The menu-bar window also shows the public address while remote access is online.

**Device name** sets the first part of the address (1–63 letters, digits or hyphens, not starting or ending with a hyphen). Changing it restarts remote access. Tailscale may add a suffix if the name is taken, and a name you set in the admin console takes priority, so always copy the address Footbridge shows.

Tailscale node keys expire after a period your tailnet sets. When the key expires, the status returns to **Waiting for sign-in** and the address stops working until you sign in again. To avoid this for an always-on Mac, disable key expiry for the device in the [admin console](https://login.tailscale.com/admin/machines).

## Connecting a client

Use the public address exactly as you would the local Streamable HTTP endpoint.

With an API key, send it as a bearer token. For example, a client that accepts JSON server definitions:

```json
{
  "mcpServers": {
    "footbridge": {
      "type": "http",
      "url": "https://footbridge.your-tailnet.ts.net/mcp",
      "headers": { "Authorization": "Bearer yk_your_client_key" }
    }
  }
}
```

The exact format depends on the client. Keep keys out of shared files and repositories.

With OAuth, add only the address. A request without credentials receives `401 Unauthorized` with a challenge that points to `https://<your address>/.well-known/oauth-protected-resource/mcp`, and the authorization server's issuer is the same public HTTPS origin. Sign-ins are approved on the Mac as described in [Signing in with OAuth](oauth.md). The approval sheet appears on the Mac, so someone must be at the Mac to approve a new sign-in.

## Who can connect

- **Credentials:** every request is checked against the same client keys, OAuth sign-ins, integration switches and per-client grants as local requests. Revoking a key, signing out a connection or deleting a client takes effect on the next public request.
- **Host name:** the public listener accepts only its own address (with or without `:443`). Any other `Host`, including `localhost` and IP addresses, receives `403 Forbidden`.
- **Funnel only:** the listener accepts connections relayed by Funnel. Other devices in your tailnet cannot use it as a private shortcut.
- **Failed sign-in attempts:** after 10 requests from one client address fail authentication within a minute, that address receives `429 Too Many Requests` for five minutes, even with a valid key. If more than 200 public requests fail within a minute, every address with a recent failure is refused until the rate drops.
- **Concurrency:** at most 32 public requests run at once. Extra requests receive `503 Service Unavailable`.

### Client addresses

Tailscale reports each public client's IP address to Footbridge. Footbridge cannot verify that address, so:

- It is used only to throttle failed attempts.
- It never satisfies the **Allowed devices** list in **Private network**. That list does not apply to public access.
- If Tailscale ever reported no address, every public client would share one throttling bucket, and repeated failures from anyone could block valid clients for five minutes.

## What Tailscale can see

- **Your requests and results:** encrypted. The HTTPS certificate is issued for your device name, and its private key stays on the Mac. TLS ends inside Footbridge, and Tailscale relays the encrypted connection without decrypting it.
- **Connection metadata:** Tailscale's relay sees the address name (TLS SNI), each client's IP address, connection times and the amount of data.
- **Device details:** like any Tailscale device, the engine talks to Tailscale's coordination service at `controlplane.tailscale.com` for sign-in, keys, DNS and certificate issuance. Tailscale receives the device name, operating system, Tailscale version and network addresses.
- **Public certificate logs:** certificates are recorded in public Certificate Transparency logs, so the address can be discovered by anyone. That is one reason every request needs credentials.
- **Logs and diagnostics:** Footbridge is built without Tailscale's log and network-flow upload components, so it sends no Tailscale diagnostic logs.

AI clients you connect may send the results they receive to their own cloud providers. That applies to local and remote connections alike.

## When remote access runs

- **Off by default.** A new installation never starts remote access on its own.
- **Turn on when Footbridge opens** is a separate choice, available after this Mac has signed in once. Without it, remote access is off each time Footbridge starts, even if it was on before.
- **Turning it off**, **Stop Service** or quitting Footbridge closes the public listener and withdraws Funnel forwarding. The address stops answering.
- **Unexpected exits:** if the engine stops without cleaning up, the provider can no longer reach it, and leftover forwarding settings are cleared the next time remote access starts.
- **Sleep, network changes and new IP addresses:** the connection to Tailscale recovers by itself, and the status shows **Reconnecting** until it does. The address stays the same. Requests fail while the Mac is asleep or offline.
- **Signed out by Tailscale** (for example, the device was removed or its key expired): forwarding stops and the status returns to **Waiting for sign-in**.

## Forget This Mac

**Forget This Mac…** asks for confirmation, then:

1. Stops remote access.
2. Signs the device out of your tailnet if it had finished signing in.
3. Deletes the device identity, certificates and sign-in record, and turns off **Turn on when Footbridge opens**.

If the sign-out cannot reach Tailscale, Footbridge still deletes its local copy and tells you to remove the device in the [admin console](https://login.tailscale.com/admin/machines).

## Stored files

Remote access keeps its files in `~/Library/Application Support/Footbridge/remote/`:

| File | Contents |
|---|---|
| `state.sealed` | Device identity and keys, encrypted with Footbridge's storage key from the macOS Keychain |
| `signed-in` | Records that this Mac has finished signing in once |
| `node/` | Tailscale working files, including the HTTPS certificate and its private key |

The folder does not exist until you first turn remote access on. Forget This Mac deletes it.

## Building from source

The engine must be built with the `ts_omit_logtail` and `ts_omit_netlog` build tags, which leave out Tailscale's log upload components:

```sh
go build -tags ts_omit_logtail,ts_omit_netlog ./engine/cmd/footbridge-engine
```

`Scripts/build-development-app.sh` does this. An engine built without these tags refuses to start remote access and reports that the build includes provider log uploading.

## Limitations

- Funnel is a beta Tailscale service with bandwidth limits. Tailscale outages affect the public address.
- Only Tailscale Funnel is supported, on port 443.
- The address is available only while the Mac is awake, online and running Footbridge.
- Client IP addresses cannot be verified, so network allowlists do not apply to public access.
- New OAuth sign-ins need someone at the Mac to approve them.
- Footbridge cannot create or change your tailnet settings for you.

Tailscale is distributed under the BSD-3-Clause license; see [NOTICE](../NOTICE).
