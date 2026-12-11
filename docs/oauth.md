# Signing in with OAuth

Footbridge includes an OAuth 2.1 authorization server for MCP clients that connect over Streamable HTTP and support the [MCP authorization specification](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization). Use it when your client prefers browser sign-in over a pasted API key. API keys still work for every client, and stdio connections always use API keys.

## How a sign-in works

1. Add Footbridge's MCP endpoint to the client, for example `http://127.0.0.1:39281/mcp`. Do not add a key.
2. The client receives `401 Unauthorized` with a `WWW-Authenticate` header that points to the protected-resource metadata at `/.well-known/oauth-protected-resource/mcp`. It then discovers the authorization server at `/.well-known/oauth-authorization-server`.
3. The client registers itself (dynamic client registration) and opens your browser at the authorization endpoint.
4. The browser shows a waiting page with a six-character **match code**. On the Mac, Footbridge opens **Settings › Clients** with an approval sheet showing the same code.
5. Check that the codes match, then choose how the client connects:
   - **New client:** creates a Footbridge client with the integrations you select. Nothing is selected by default.
   - **Existing client:** the sign-in uses that client's current integrations.
6. Select **Approve** or **Deny**. The browser page continues on its own and returns to the client.

Nothing is approved automatically. If no one responds, the request expires after 10 minutes and the client receives an error.

The name in the approval sheet is supplied by the requesting software and is not verified. Approve only sign-ins you started yourself.

## What a sign-in can access

A sign-in acts as the client you chose. It gets exactly the same access as that client's API key: the same integration grants, global integration switches, interactive-result preference, and low-context setting. Changes to the client apply to the sign-in on its next request.

These actions end a sign-in immediately:

- **Sign Out** next to the connection in Settings › Clients.
- Rotating or revoking the client's API key.
- Deleting the client.

The client must then sign in again and be approved again.

## Tokens and limits

| Item | Behavior |
|---|---|
| Access token | Opaque, valid for 1 hour, bound to the endpoint it was issued for |
| Refresh token | Issued only when the client registered the `refresh_token` grant and requests `offline_access`; rotated on every use; expires after 30 days without use |
| Authorization code | Single use, valid for 2 minutes; requires PKCE with `S256` |
| Replay protection | Reusing an authorization code or an already-rotated refresh token ends that sign-in |
| Storage | Footbridge stores only SHA-256 digests of tokens, in its Application Support folder |
| Waiting requests | At most 10 at a time |
| Registered clients | At most 100; registrations that never complete a sign-in are removed after 24 hours |
| Registration rate | At most 20 registrations per minute |

## Endpoints and addresses

Each listener is its own resource. A token issued for `http://127.0.0.1:39281/mcp` is not accepted at `http://localhost:39281/mcp` or at the private-network address. A client should send the `resource` parameter. If it does, it must name the endpoint the client is connecting to, or the request is refused with `invalid_target`. If it doesn't, the token is still bound to the endpoint the client connected to.

Redirect URIs must be registered exactly and must not contain fragments. Accepted forms are `https://` redirects, loopback `http://` redirects (`127.0.0.1`, `[::1]`, `localhost`), and a native app's private-use scheme such as `com.example.app:/callback` ([RFC 8252](https://www.rfc-editor.org/rfc/rfc8252)). Other `http://` redirects and schemes such as `javascript:`, `data:` and `file:` are rejected.

## Turning off new sign-ins

Turn off **Allow new sign-ins** in Settings › Clients to stop new registrations and approvals. Existing sign-ins keep working until you sign them out. Requests that were still waiting are cancelled.

## Standards and scope

Footbridge implements authorization-code grants with PKCE, refresh tokens, token revocation ([RFC 7009](https://www.rfc-editor.org/rfc/rfc7009)), authorization-server metadata ([RFC 8414](https://www.rfc-editor.org/rfc/rfc8414)), protected-resource metadata ([RFC 9728](https://www.rfc-editor.org/rfc/rfc9728)), dynamic client registration ([RFC 7591](https://www.rfc-editor.org/rfc/rfc7591)), and resource indicators ([RFC 8707](https://www.rfc-editor.org/rfc/rfc8707)). The protocol handling is provided by the [zitadel/oidc](https://github.com/zitadel/oidc) library (Apache-2.0).

It is not a general identity provider. Token responses contain no ID token, and it does not offer OpenID Connect user sign-in, the client-credentials or device grants, or client ID metadata documents.
