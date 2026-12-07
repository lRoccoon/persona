# Install Persona Link independently on Mac

Persona Link connects this Mac to your Persona hub so the hub can use Agents running here. It is a background connector and resident-node service, with a menu bar App that shows the connection and pairs the Mac. It stands alone: no other Persona program is needed or manages it.

The independent helper package also contains **Persona Screen**, which owns the Screen Recording permission for live-screen capture, and **Persona Input**, which owns the Accessibility permission for scrolling the live screen by the point ([computer-use.md](../extensions/computer-use.md) "Pixel scrolling (#7775)"). See [link.md](link.md) for connection modes and protocol, and its "Tray and menu bar App" for what the menu shows.

Local installs reuse the configured or installed certificate, or select the only usable identity in the login keychain. An installation with no unambiguous signer can still use an ad-hoc build. Release builds use `./scripts/app/mac-link.sh release <out-dir>` with Developer ID inside-out signing, `notarytool` notarization, stapling, and a Sparkle 2 EdDSA-signed `appcast.xml` / `appcast-beta.xml` feed when the release secrets are configured.

## Prerequisites

| Requirement | Details |
| --- | --- |
| macOS 15 or later | Persona Screen's minimum OS version |
| Xcode (the full app, not just command-line tools) | Builds the menu bar App and Persona Screen with `xcodebuild` |
| Go | Builds persona-link and persona-node, using the version in `server/go.mod` |
| A running hub | And a browser already connected to it, to add this Mac |

No Apple developer account is needed for local ad-hoc signing. An ad-hoc build is not a notarized installer for other Macs.

## Build and install

```bash
git clone <repository-url> persona && cd persona
./scripts/app/mac-link.sh install
```

The command builds the menu bar App (`apple/PersonaLink/App`) with persona-link, persona-node, Persona Screen and Persona Input under `/Applications/Persona Link.app/Contents/Helpers/`, bundles `SMAppService` LaunchAgent property lists (`com.persona.link.agent.plist` for `com.persona.link.connector` and `com.persona.node.agent.plist` for `com.persona.link.node`) under `Contents/Library/LaunchAgents/`, installs/migrates the background agents, and then opens the App.

When running via bundled `SMAppService` agents (`--mac-service`):

- `com.persona.link.connector` runs `Contents/Helpers/persona-link run --mac-service` directly from the app bundle and writes rotated logs to `<PERSONA_HOME>/link.log`.
- `com.persona.link.node` runs `Contents/Helpers/persona-node node --attach --mac-service` directly from the app bundle (`ProcessType=Interactive`) and writes rotated logs to `<PERSONA_HOME>/node-attach.log`.
- Custom `PERSONA_HOME`, `PATH`, and extra environment overrides live outside the sealed app bundle in `~/.config/persona/mac-service.json` (`0600`), respecting `XDG_CONFIG_HOME`.

For direct CLI/scripted installs (`persona-link install` outside an active `SMAppService` session), loose `~/Library/LaunchAgents/` plists continue to use the labels `com.persona.link` and `com.persona.node`. On Macs where `SMAppService` agents are active, `persona-link install`, `persona-link node install`, `persona-link status`, `persona-link node status`, and `personad node doctor` recognize `com.persona.link.connector` / `com.persona.link.node` without overwriting them with conflicting loose plists, and maintain symlinks in `~/.persona/bin/` back to `/Applications/Persona Link.app/Contents/Helpers/`. If macOS holds an agent in Login Items pending approval, System Settings › General › Login Items shows the approval toggle, and the menu bar App offers an **Open Login Items Settings…** shortcut.

### Safe migration from legacy LaunchAgents

When `Persona Link.app` starts (or runs background service setup) with bundled `SMAppService` plists while loose `~/Library/LaunchAgents/com.persona.{node,link}.plist` agents exist:

1. Hub and Manager hosts (`<PERSONA_HOME>/hub.json` or `<PERSONA_HOME>/managers/*/manager.json`) are left on their existing `personad` setup instead of silently replacing `personad`.
2. Multiple active node LaunchAgents pointing to distinct `PERSONA_HOME` directories pause migration rather than silently overwriting one profile.
3. For a single client profile, extracted `PERSONA_HOME`, `PATH`, and safe custom environment variables are written atomically to `~/.config/persona/mac-service.json`, originals are backed up to `<PERSONA_HOME>/migration-backup/<timestamp>/`, legacy plists are booted out and removed, stale `.node-update-*` staging files in `<PERSONA_HOME>/bin/` are cleaned, `<PERSONA_HOME>/bin/persona-{node,link}` become symlinks to `Contents/Helpers/`, and `SMAppService` registration runs with automatic rollback if registration or startup fails.
4. When `Persona Screen.app` and `Persona Input.app` carry an official certificate signature, the node runs them directly from the app bundle and removes legacy re-signed copies from `<PERSONA_HOME>/bin/`; ad-hoc local builds keep the existing helper copy fallback.

All services start after installation and at login, and restart on exit, whether or not the App runs. The App is the Persona helper in the menu bar: it reads the connector's state files every 1.5 seconds and launches `persona-link` for each action (preferring `Contents/Helpers/persona-link` when bundled `SMAppService` agents are packaged); quitting it leaves the Mac connected. Its **Launch at login** shows the App at login (`SMAppService`, off by default; if macOS wants approval, the menu points to System Settings › General › Login Items). On first LAN use, macOS may ask for local-network permission; allow it if this Mac connects to the hub over the LAN.

Build without installing: `./scripts/app/mac-link.sh build`; output is `apple/PersonaLink/build/Persona Link.app`. `./scripts/app/mac-link.sh snapshot <directory>` renders every menu state, the pairing window and the icons offscreen, light and dark, without Screen Recording permission. Use `UNIVERSAL=1` for Apple silicon and Intel. `mac.link_bundle_id` or `PERSONA_LINK_BUNDLE_ID` controls Persona Screen's bundle-id prefix, defaulting to `app.bundle_id` + `.link`; without either the build stops and says what to set. Keep it the same from build to build: macOS keeps Persona Screen's Screen Recording grant per bundle id, so a Mac that ran a build with another id (such as an earlier `com.example.persona.link` placeholder build) asks for Screen Recording again once (#7569).

### Keeping the helpers' permissions across updates

When signed ad hoc, Persona Screen (Screen Recording) and Persona Input (Accessibility) keep their privacy grants only while their bytes stay the same. `mac-link.sh` keeps each helper by a hash of its own sources and the one narrow kit it is built from (`PersonaScreenCore`, `PersonaInputKit`). It reuses the same build for every later Persona Link build until those sources change, so most updates leave both permissions alone (#7927). A change to a helper's own code still means allowing its permission again once.

To keep the permissions across any change, sign the helpers with a code signing certificate of your own, once per Mac:

1. Have a code signing certificate in the login keychain. An Apple Development certificate works; Xcode › Settings › Accounts › Manage Certificates makes one for any Apple ID. `security find-identity -v -p codesigning` lists them.
2. Put its name, exactly as that list prints it between the quotes, in `~/.config/persona/config.json` as `mac.link_signing_identity`, or export it as `PERSONA_LINK_SIGNING_IDENTITY`. It stays on this Mac: never in the repository.
3. Build in a Terminal window of your login session: from ssh, codesign can't reach the login keychain. The first time, macOS asks whether codesign may use the key. Answer with your login password and **Always Allow**.
4. Install or copy the new `Persona Link.app`, then allow Screen Recording for Persona Screen and Accessibility for Persona Input once more: the certificate's signature is a new program to macOS.

From then on, macOS matches the helpers by their bundle ids and the certificate, so later builds keep both permissions, even ones that change the helpers' code. A renewed certificate with the same name keeps them too. A different certificate means allowing both once more. Without the setting, builds are signed ad hoc as before.

### Optional: a faster live screen with your own ffmpeg (x264)

On a Mac you watch from an iPhone on the same network, the live screen can be encoded by x264 instead of the Mac's
built-in encoder: each frame is ready about 6 ms sooner, for some CPU. Persona doesn't include x264 or ffmpeg (they
are GPL software). To use it, install ffmpeg yourself, for example with Homebrew:

```bash
brew install ffmpeg
```

The node looks for it at `/opt/homebrew/bin`, `/usr/local/bin` and `/opt/local/bin` and checks that it works. Then
the Mac's page in the iPhone app shows **Live Screen with x264** under Control Computer; it is off until you turn it
on, and it is used only while the iPhone is on the same network as the Mac. Uninstalling ffmpeg turns it back to the
built-in encoder. Details: [computer-use.md](../extensions/computer-use.md) "x264 on a direct LAN (#8859)".

### Moving from the earlier menu bar app

The earlier menu bar App ran the connector itself (`persona-link run --parent`). Keep the existing `~/.persona/link.json` and node service; `mac-link.sh install` quits a running Persona Link App before it replaces it. Stop any foreground `persona-link run` yourself; otherwise two connectors will contend for the same run lock. The installer does not kill or replace an unmanaged running connector. Do not use `persona-link uninstall --purge`, which would delete the pairing you want to keep.

The historical record is in [link-menu-tray.md](../archive/operations/link-menu-tray.md).

## Pairing

1. Open **Machines › Add computer** in the signed-in web app, choose Mac, name the computer and copy its pairing link.
2. Send the link to this Mac and open it: the menu bar App opens its pairing window with the link filled in and shows which hub it goes to (macOS knows the `persona://` links only after the App has been opened once). Click **Pair**; it never pairs on its own. You can also paste the link in **Pair / Change connection…**. If the background service is not installed yet, the App installs it after pairing.
3. Or pair in a terminal:

   ```bash
   ~/.persona/bin/persona-link pair - <<< '<pairing-link>'
   ```

4. Return to the web screen and confirm **This is my computer**. A link is valid for 10 minutes and can be used once; never post it publicly.
5. Verify with `~/.persona/bin/persona-link status`. The command reports the connector's mode, connection, resident-node state as seen by the hub, and the launchd agent. `status --json` is available for the desktop's allowlisted bridge and scripts.

For passive mode, use `persona-link pair --listen` and paste the printed link into hub admin **Computers › Add computer › Hub connects**. SSH tunnel setup and other advanced options remain in the CLI; see [link.md](link.md), "SSH tunnel".

## Everyday commands

Human-readable command output follows the terminal locale (`PERSONA_LANG`, then `LC_ALL`, `LC_MESSAGES` and `LANG`), with English as the fallback and `en`, `zh-Hans` and `ja` shipped together. JSON, saved status and peer messages keep their canonical form. The Electron setup window and `scripts/deploy/install.sh` do not currently forward their independently selected interface language as `PERSONA_LANG`; set it explicitly on a Link invocation when its output needs a particular language.

| Command | Purpose |
| --- | --- |
| `persona-link status [--json]` | Connector and service state; no credential contents |
| `persona-link reconnect` | Ask the running connector to reconnect immediately |
| `persona-link node status [--json]` | Resident-node service state without connecting to its socket |
| `persona-link logs -f` | Follow `~/.persona/link.log` |
| `persona-link pair --listen` | Generate a passive-mode pairing link |
| `persona-link name <new>` | Rename this computer on the hub while connected |
| `persona-link plugin status\|install\|uninstall\|on\|off` | The Persona plugin for Claude Code, which the resident node keeps installed for this Mac's Claude Code and the desktop app's Code sessions ([link.md](link.md) "Claude Code plugin") |

## Upgrade and uninstall

A local `mac-link.sh install` stages the new app beside the installed copy and verifies its helpers before replacing
the bundle atomically. The app, connector, node, Screen and Input helpers share the configured signing identity.
With no Link identity configured, installation uses the local node signing preference, the already installed
certificate, or the sole available certificate, in that order. Subsequent builds must satisfy the installed certificate-backed requirements to replace them.

Signed release installs of `Persona Link.app` embed Sparkle 2 (`apple/PersonaLink/App/Sources/PersonaLink/AppUpdater.swift`) with automatic background updates enabled by default (`SUAllowsAutomaticUpdates` and `SUAutomaticallyUpdate` in `apple/PersonaLink/App/Info.plist`) and an **Install Updates Automatically** menu opt-out toggle. Updates also trigger manually via **Check for Updates…** or `persona://check-updates?channel=stable|beta` from `persona-node`; `feedURLString(for:)` resolves only the rolling `/releases/latest/download/appcast.xml` or `/releases/download/beta-channel/appcast-beta.xml` feed within the signed GitHub repository. Before Sparkle swaps `/Applications/Persona Link.app`, the updater coordinates over `node.sock` (`bundle_update.prepare` with a 60 s park TTL), retrying with bounded backoff while active turns finish (zero `SIGKILL`, never dropping the install handler unless aborted). After launch, if a fresh handoff exists, `LinkModel` runs `reconcileAfterLaunch` before legacy `SMAppService` migration (`apple/PersonaLink/App/Sources/PersonaLink/LegacyMigration.swift`), retrying/re-parking if needed for `bundle_update.commit_exit` and verifying a new live PID plus matching `Contents/Helpers/persona-node version`. Legacy `SMAppService` migration itself excludes pre-migration live PIDs within a 20 s startup readiness window before rolling back. Existing pairing, `mac-service.json`, and TCC permissions tied to the Developer ID bundle identity are preserved across upgrades.

For local source builds, upgrade by running `./scripts/app/mac-link.sh install` again. The app and helpers are replaced at their stable paths and services are reconciled cleanly. Existing pairing and node-service files stay. Reinstalling Link via CLI alone does **not** replace an already installed standalone resident-node binary; see [node-update.md](node-update.md).

To remove the connector while keeping its pairing and resident node:

```bash
~/.persona/bin/persona-link uninstall
```

To take the Persona plugin out of Claude Code too, run `~/.persona/bin/persona-link plugin uninstall` while the node is still installed. To remove the resident node too, inspect its actual service and binary first, then run `persona-link node uninstall`. `--purge` is a separate, explicit destructive operation that removes connector credentials, status, logs and its installed executable; revoke this computer on the hub as well. Persona Screen can then be removed with `/Applications/Persona Link.app` if no longer needed. Do not run those removal commands merely to troubleshoot a connection.

## Troubleshooting

- **Connector not running**: `launchctl print gui/$(id -u)/com.persona.link.connector` (or `com.persona.link` for loose plist installs) and `persona-link logs -f`.
- **Hub cannot reach the local node**: `persona-link node status`; logs are in `~/.persona/node-attach.log`.
- **LAN unreachable**: check macOS local-network permission for the connector. Other routes and TLS errors are explained by `persona-link status`.
- **Persona Input permission**: `Contents/Helpers/Persona Input.app`; its Accessibility grant is its own. `mac-link.sh` rebuilds it only when its sources change (it keeps the built helper in `~/.persona/cache/persona-input`), so an update leaves the grant alone; `./scripts/app/mac-link.sh verify-input` checks that two clean builds are the same.
- **No "Live Screen with x264" switch**: the node found no ffmpeg with libx264 at the paths above, or the one it
  found failed its 3-frame self-test. The node's log says which ("screen x264: … doesn't qualify: <why>"); it tries
  the same ffmpeg again a minute after a failure, and at once after `brew upgrade ffmpeg`.
- **Persona Screen permission**: the helper remains at `/Applications/Persona Link.app/Contents/Helpers/Persona Screen.app`, the path the node already searches. Its Screen Recording grant is separate from the Electron app and the connector. Like Persona Input, it is rebuilt only when its own sources or `PersonaScreenCore` change (`~/.persona/cache/persona-screen`); `./scripts/app/mac-link.sh verify-screen` checks that two clean builds are the same. Deleting the cache, or building on another Mac or with another Xcode with nothing cached, can make different bytes, which means allowing it again once. "Keeping the helpers' permissions across updates" above avoids that.
