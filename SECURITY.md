# Security policy

Footbridge gives software access to personal data on your Mac, so security reports are welcome and taken seriously.

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub's **Report a vulnerability** button on the repository's **Security** tab. Don't open a public issue, discussion, or pull request for a security problem.

Include:

- The Footbridge version and your macOS version.
- What an attacker can do, and what they need to start: for example, a client key, access to the local network, or only the public address.
- Steps to reproduce, using test data. Don't send real messages, mail, credentials, or keys.

You'll get an acknowledgement within 7 days. Once a problem is confirmed, a fix and an advisory are prepared together, and you'll be credited unless you'd rather not be.

## Supported versions

Only the latest release gets security fixes. Footbridge is pre-release software (0.x).

## Scope

In scope:

- Access to an integration, tool, resource, or webhook without a valid grant, including through low-context mode, interactive results, or a reused identifier.
- Authentication or OAuth flaws, such as token reuse, redirect handling, PKCE, or audience checks.
- Bypassing the Host and Origin checks, the private-network allowlist, or the failed-sign-in limits.
- Webhook signature weaknesses, or requests to destinations you didn't approve (SSRF).
- Keys, tokens, secrets, or message content appearing in logs, diagnostics, or files readable by other users.
- Script or HTML injection through message, mail, or note content in interactive results.
- Any write to an Apple app's database.

Out of scope:

- What an enabled shortcut does. A shortcut you allow can reach other apps, files, and network services; that's documented behavior.
- What an authorized client does with data it's allowed to read.
- Problems that need an attacker who already controls your macOS user account.
- Problems in Tailscale's service or in Apple's apps. Report those to Tailscale or Apple.

## Design

- [Permissions and privacy](docs/permissions-and-privacy.md): permissions, data flows, and stored data.
- [Connecting clients](docs/clients.md): authentication, network protection, and limits.
- [OAuth sign-in](docs/oauth.md) and [Public remote access](docs/remote-access.md).
- [Webhooks](docs/webhooks/README.md): signatures and destination checks.
