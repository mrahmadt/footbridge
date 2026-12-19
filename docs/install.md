# Installing Footbridge

## Requirements

- An Apple silicon (M1 or later) or Intel Mac.
- macOS 14 Sonoma or later.
- About 100 MB for the app, plus space for downloads and updates.

You don't need Xcode, Homebrew, Node, Python, or Go. The app includes everything it runs.

## Install

1. Download `Footbridge-<version>-universal.dmg` from the project's [GitHub Releases](https://github.com/mrahmadt/footbridge/releases/latest) page. It includes native Apple silicon and Intel versions of the app and its helpers.
2. Optionally, check the download against the published `.sha256` file:

   ```sh
   shasum -a 256 -c Footbridge-<version>-universal.dmg.sha256
   ```

3. Open the DMG and drag **Footbridge** to the **Applications** folder.
4. Eject the DMG and open Footbridge from Applications.

Release builds are signed with a Developer ID certificate and notarized by Apple, so macOS opens them normally. If macOS reports that the app is damaged or can't be checked, don't open it. Download it again from the Releases page. Never turn off Gatekeeper or remove the quarantine attribute to open Footbridge. A file name ending in `-UNSIGNED`, `-NOT-NOTARIZED` or `-DMG-NOT-NOTARIZED` is a test build, not a release.

## First run

Footbridge runs in the menu bar and has no Dock icon. Select its menu-bar icon to see the service status and open **Settings…** (⌘,). Settings opens on the Permissions page when the app starts, until you turn off **Show this window when Footbridge starts** at the bottom of that page.

1. **Permissions.** Request the permissions for the apps you plan to use. For Mail and Messages, choose **Open System Settings**. On macOS 27.3 or later, select just the protected folders you need when offered. On earlier versions, enable Full Disk Access for Footbridge. See [Permissions and privacy](permissions-and-privacy.md) for what each permission is for.
2. **Integrations.** Integrations you won't use can be turned off for every client.
3. **Clients.** Create a client for each app that will connect, choose its integrations, and copy its key and configuration. The key is shown once. See [Connecting clients](clients.md).
4. **Server.** Optionally, turn on **Open Footbridge at login**. macOS may ask you to allow it in **System Settings › General › Login Items**. **Keep this Mac awake while plugged in** is on by default. Turn it off to let the Mac follow its usual idle sleep settings while the service runs.

The engine listens only on `127.0.0.1:39281` until you turn on private-network or public remote access.

## Update

Open **About Footbridge** from the menu bar (or **Settings › About**) to see the installed version and build or choose **Check Now**. Release builds check the project's [GitHub Releases](https://github.com/mrahmadt/footbridge/releases) daily and download signed updates automatically, even when the MCP service is stopped. A menu-bar arrow indicates an available update. Once it's ready, quitting Footbridge installs it; the new version runs the next time you open it. To install and relaunch sooner, choose **Check Now** and follow the updater. If macOS requires permission to replace the app, the updater asks.

In About, turn off **Download and install updates automatically** to review updates first, or turn off **Automatically check for updates** to check only on demand. Checks don't use a GitHub account. Development builds and test disk images can notify you of a new version, but cannot install it automatically.

To update manually, including the first time you switch from a testing build to a release build:

1. Select the Footbridge menu-bar icon and choose **Quit**.
2. Install the new version the same way, replacing the app in Applications.
3. Open it.

Clients, keys, integration grants, OAuth sign-ins, network settings, and webhook subscriptions are stored outside the app bundle and carry over. Each version migrates older settings automatically. macOS usually keeps permissions for an update signed by the same developer. If a permission shows as not allowed after an update, allow it again in **Settings › Permissions**.

## Uninstall

1. If you used public remote access, open **Settings › Server › Public remote access** and choose **Forget This Mac…**. This signs the Mac out of Tailscale and deletes its stored identity. Then remove the device from the Tailscale admin console if it is still listed.
2. Select the Footbridge menu-bar icon and choose **Quit**.
3. If you turned on **Open Footbridge at login**, turn it off first, or remove Footbridge in **System Settings › General › Login Items**.
4. Move `/Applications/Footbridge.app` to the Trash.
5. To delete all settings, keys, logs, OAuth sign-ins, and queued webhook events, delete this folder:

   ```sh
   rm -rf ~/Library/Application\ Support/Footbridge
   ```

6. Delete the stored encryption key. In **Keychain Access**, search for **Footbridge** and delete the item with the account `engine-seal-key`, or run:

   ```sh
   security delete-generic-password -s Footbridge -a engine-seal-key
   ```

7. Delete the app's preferences:

   ```sh
   defaults delete dev.footbridge.Footbridge
   ```

8. Optionally, remove Footbridge from the lists in **System Settings › Privacy & Security** (Contacts, Calendars, Reminders, Automation, Full Disk Access, and Local Network).

Deleting the app does not change your Apple-app data. Webhook events that were already delivered and data that clients already received stay with those receivers and clients.
