# Keeping a Mac node's privacy permissions across updates

For people who run Agents on their own Mac through its resident node and have given that node macOS privacy
permissions (Full Disk Access, Accessibility, Documents and the like). Nothing here is needed to use Persona: without
the setting nothing changes. Issue: #6368 (and #6239 for what an unanswered prompt does).

## Why the permissions go away

macOS privacy permissions (TCC) remember a program by its designated requirement (DR). Go's linker signs darwin builds
ad hoc, with the identifier `a.out` and no certificate:

```console
$ codesign -dv ~/.persona/bin/personad
Identifier=a.out
CodeDirectory v=20400 size=… flags=0x20002(adhoc,linker-signed) …
Signature=adhoc
TeamIdentifier=not set
$ codesign -d -r- ~/.persona/bin/personad
# designated => cdhash H"…"
```

An ad-hoc DR is the build's cdhash, so every node update (Redeploy, the hub's ssh deploy, tailcat,
`scripts/deploy/deploy.sh`, `install.sh`) installs a program TCC has never seen: the permissions stop applying and macOS
asks again, or a prompt waits on a screen nobody is looking at. Signing ad hoc again under a fixed identifier
(`codesign -f -s - -i com.nwverse.personad`) changes the name only; the DR stays `cdhash H"…"`.

A certificate's signature has a DR made of the identifier and the certificate:

```text
designated => identifier "com.nwverse.personad" and anchor apple generic and certificate leaf[subject.CN] = "Apple Development: <name> (<id>)" and certificate 1[field.1.2.840.113635.100.6.2.1] /* exists */
```

Every build signed with the same certificate under the same identifier meets it, so permissions granted once keep
applying through updates.

## Setting it up

1. **A code signing certificate in the Mac's login keychain.** An Apple Development certificate works: Xcode › Settings ›
   Accounts › Manage Certificates makes one for any Apple ID. List what this Mac can sign with:

   ```sh
   security find-identity -v -p codesigning
   #   1) <40 hex digits> "Apple Development: me@example.com (ABCDE12345)"
   ```

2. **Let codesign use the key once, in Terminal**, so the keychain never holds the node up asking. Sign any copy and
   answer the dialog with the login password and **Always Allow**:

   ```sh
   cp /usr/bin/true /tmp/sign-check && codesign -f -s "<certificate name>" /tmp/sign-check
   ```

3. **Write `~/.persona/node-signing.json`** (the node's data directory; `PERSONA_HOME` moves it):

   ```json
   {"identity": "Apple Development: me@example.com (ABCDE12345)"}
   ```

   `identity` is the name exactly as `security find-identity` prints it between the quotes, or its 40-digit SHA-1.
   `identifier` is optional: `com.nwverse.personad`, or `com.nwverse.persona-node` for a node that runs `persona-node`.

4. **Restart the node**: `launchctl kickstart -k gui/$(id -u)/com.persona.node`. At start it signs its program and runs
   the signed file. Check:

   ```sh
   codesign -dv ~/.persona/bin/personad      # Identifier=com.nwverse.personad, TeamIdentifier=<your team>, no Signature=adhoc
   codesign -d -r- ~/.persona/bin/personad   # designated => identifier "com.nwverse.personad" and … certificate leaf …
   grep 'node signing' ~/.persona/node-attach.log
   ```

5. **Grant the permissions once more.** The first signed build is a new program to macOS. In System Settings › Privacy &
   Security, for Full Disk Access and every other list the node is in, turn `personad` off and on again, or remove it and
   add `~/.persona/bin/personad` again. From then on updates keep the permissions.

**Turning it off**: delete the file and restart the node. The program stays signed until the next update replaces it;
after that builds run with the signature they come with, and permissions last one build again.

## When the node signs

Only the resident node launchd runs (`com.persona.node`, `node --attach`) signs, in the login session, where the login
keychain is open: from an ssh session codesign fails with `errSecInternalComponent`.

- **An update over the node RPC** (Redeploy of a computer connected through Persona Link): once the upload's size,
  sha256, build info and self-check pass, the node signs a copy of it, runs the signed copy's `node-update-check`, and
  swaps in that copy. The transaction records the signed file's sha256, so confirmation and rollback
  ([node-update.md](node-update.md) ("Restart and rollback")) compare the installed program with what was actually
  installed. The upload stays as it came until the swap, so a retried commit checks it against the hub's sha256 again.
- **Any other path** (the hub's ssh deploy script, tailcat, `scripts/deploy/deploy.sh`, `install.sh`, a copy by hand):
  the resident node signs its program at start and before a reload when the file does not meet the setting. A signed,
  checked copy replaces the file only while the file is still the build it was copied from, and the node then runs the
  signed file (an exec: same process). An update awaiting confirmation is left alone.
- **Nothing else compares the program's bytes.** The hub, its deploy scripts and Redeploy compare versions
  (`personad version`, `node.info`), which signing does not change; persona-link copies a program only where there is
  none.
- **A failure never stops the node.** It is logged (`node signing: …` in `node-attach.log`). An update then installs
  signed ad hoc under the identifier (a new build has a new cdhash anyway), or as it came when even that fails. At start
  the program keeps the signature it has, which may still match the permissions given to it. Usual causes: the
  certificate's name is not exact, the keychain is locked or asks (codesign gets 15 seconds), the certificate expired.

On the Hub's own Mac, the hub or manager program can be responsible for the node's privacy access.
Local source deploys and native builds from Settings → Updates also sign these programs (see “Builds” below).

**The live-screen video helper (Persona Screen) uses the same setting.** Its Screen Recording grant is its own, so
signing the node alone wouldn't keep it. With this setting the node runs its own copy, `~/.persona/bin/Persona
Screen.app`, signed with the same certificate under the helper's bundle id (`<link id>.screen`). It copies and signs
again only when Persona Link installs a different helper, and checks the copy meets the requirement before it replaces
the old one. It never re-signs the helper inside Persona Link.app, since that would break the app's own seal. When
signing fails it runs the installed helper, as the node itself does. The first signed copy is a new program to macOS:
allow **Persona Screen** under Screen & System Audio Recording once more. Without the setting the installed helper
runs; Persona Link builds it the same way each time, so its grant lasts until the helper itself changes
([computer-use.md](../extensions/computer-use.md) ("Live screen video (#3954)")).

## Builds

On a Mac, a local source deploy and a Web development update sign the native binaries before installation.
The Web builder signs before computing the manifest hashes. Both use `PERSONA_LINK_SIGNING_IDENTITY` when set,
then the identity in the local `node-signing.json`. With neither configured, a certificate-backed installation
reuses its signing key. An ad-hoc installation adopts the only valid identity when the keychain offers exactly
one. With several keys, choose one in the signing setting. A signing failure or a candidate that fails the
installed designated requirement stops the replacement. Moving from ad-hoc signing to a certificate may need
one final grant in System Settings.

Cross-built development packages retain their build signatures. Self-published release packaging on a Mac gives
ad-hoc binaries a readable identifier; official release signing is described below.

A self-built hub that builds its own node on Linux and redeploys that darwin binary to Mac nodes therefore always
ships the Go linker's ad-hoc `a.out` signature: every overnight redeploy installs a program whose cdhash TCC has
never seen, so Full Disk Access, Accessibility and folder grants are asked for again on every Mac without this
setting. `node-signing.json` with a certificate from that Mac's login keychain is the only way such a Linux-built
deployment keeps the grants across updates — the signing happens on the Mac node itself when it installs the new
executable ([#21415](https://github.com/nwverse/persona/issues/21415)). The node reports the state in `node.info`'s
optional `signing` field (`ad_hoc`, `configured`, `suggest`, `identities`; see
[protocol.md](../protocol/protocol.md) "Mac code signing state") so the app can point the owner at this setting when
a usable identity exists and the running build is still ad-hoc.

## Official releases: options for the maintainers

The `darwin-cli-sign` job in `release.yml` signs `personad`, `persona-node`,
`persona-link`, `persona-hub` and `persona-manager` for both darwin architectures
under fixed `com.nwverse.<program>` identifiers on standalone stable and prerelease
version tags. For formal release PRs (`release-pr.yml` → `release-publish.yml`),
`release.yml`'s `publish` job synchronously resolves any merged `release:` PR owner via
`scripts/operations/release_pr.py` (`find-release-pr`) so `darwin-cli-sign` never races.
In `release-publish.yml`, `darwin-sign-gate` first checks boolean secret presence in
`persona-desktop-release` for all five signing and notarization credentials (`MAC_CSC_LINK`,
`MAC_CSC_KEY_PASSWORD`, `APPLE_API_KEY`, `APPLE_API_KEY_ID`, `APPLE_API_ISSUER`): when any
secret is absent, `darwin-sign` is skipped with a notice and `cli-web` publishes the
verified `release-pr-verified-...` artifacts unchanged; once all five are configured,
`darwin-sign` runs fail-closed (`sign_darwin_cli.py --notarize`, rebuilt `SHA256SUMS` and
`latest.json`, and `rebind-signed-darwin` auditing every unchanged non-Darwin digest)
before `cli-web` attaches the signed `release-pr-signed-...` artifacts.
On standalone tags, `darwin-cli-sign` uses the existing Developer ID certificate in the protected
`persona-desktop-release` environment, never an ad-hoc signature. Its availability
check needs only `MAC_CSC_LINK` and `MAC_CSC_KEY_PASSWORD`, independently of the
desktop package version gate and its notarization credentials. If either is
missing, the gate reports `Darwin CLI signing blocked` with the missing secret
names and the job does not build or upload. `sign_darwin_cli.py` signs with
Hardened Runtime and a secure Apple timestamp (`--options runtime --timestamp`),
verifies each signature and rejects a remaining ad-hoc `cdhash`, and runs
`xcrun notarytool submit --wait` (`--notarize`) when `APPLE_API_KEY`,
`APPLE_API_KEY_ID`, and `APPLE_API_ISSUER` are supplied; the downloads are then
recompressed from the signed binaries and the manifest is rebuilt before upload, so
a release feed never carries stale ad-hoc bytes or a mismatched binary digest.

On the same version tags, when the `Persona Link` secrets in `persona-desktop-release`
(`PERSONA_LINK_BUNDLE_ID`, `MAC_CSC_LINK`, `MAC_CSC_KEY_PASSWORD`, `APPLE_API_KEY`,
`APPLE_API_KEY_ID`, `APPLE_API_ISSUER`, `SPARKLE_EDDSA_PRIVATE_KEY`,
`SPARKLE_PUBLIC_ED_KEY`) are present, `.github/workflows/release.yml`'s
`persona-link-mac` job runs `scripts/app/mac-link.sh` (`release` subcommand):

1. **Inside-out Developer ID signing** (`--options runtime --timestamp`, never `--deep`):
   nested `Sparkle.framework` XPC services (`Downloader.xpc`, `Installer.xpc` with
   `--preserve-metadata=entitlements`), `Autoupdate` (re-signed without upstream
   `org.sparkle-project.Sparkle.Autoupdate` entitlements), `Updater.app`, and
   `Sparkle.framework` (verified with `codesign --verify --strict --verbose=2`),
   followed by `Contents/Helpers/persona-link`, `Contents/Helpers/persona-node`,
   `Persona Screen.app`, `Persona Input.app`, and finally `Persona Link.app` itself.
2. **Notarization and stapling**: archives the `.app` with `ditto`, submits to `xcrun notarytool`,
   staples and assesses via `xcrun stapler` and `spctl --assess --type execute`, then builds,
   signs, notarizes, and staples the universal `.dmg`.
3. **Sparkle 2 rolling feeds & appcast generation**: `persona-link-mac` embeds the rolling feed URL
   in `Info.plist` (`releases/download/beta-channel/appcast-beta.xml` for `-beta.*`,
   `releases/latest/download/appcast.xml` for stable) while pinning `<enclosure url>` downloads to
   `$RELEASE_TAG`. `scripts/release/sparkle_appcast.py` signs the stapled universal `.zip` with
   `SPARKLE_EDDSA_PRIVATE_KEY` (verified against `SPARKLE_PUBLIC_ED_KEY`) and emits `appcast.xml`
   or `appcast-beta.xml`. `desktop-publish` uploads packages before tag appcast XML files, and
   then runs `sparkle_appcast.py merge` to retain both the highest stable and highest beta item on
   the `beta-channel` prerelease's `appcast-beta.xml` (verified by remote SHA-256 digest).

When this job is enabled, it produces
CI's artifact set: every non-Windows archive, `install.sh`, `VERSION` and the
staging `ci-latest.json` and `ci-SHA256SUMS`, without `--clobber`. An existing asset with the same
digest is skipped, a missing one is uploaded and read back for digest
verification, and different bytes are a conflict that stops the job. Before
building, `resume_github_release.py` selects the existing staging manifest's
build number or the Release creation timestamp; after signing it restores existing assets with
digest verification, so failed-job reruns reuse bytes instead of rejecting a new
timestamp. A final coordinator-owned `latest.json` or `SHA256SUMS` instead marks
the Release as already coordinated: no build, signing or restore runs, and final
feed files are never imported into CI staging. The resume step runs only when release-publish owns the tag, not for a
release PR's already-owned artifacts. The hub coordinator waits for the current
run, including while it is queued before the signing job has been registered,
then downloads the staging manifest and CI files, merges them with the locally verified Windows archives and reports,
and publishes the only final `latest.json` and `SHA256SUMS`. A failed job stops
publication; a skipped job keeps the unsigned private-build path. A prerelease
manifest belongs to that prerelease and does not move `releases/latest`. This is
a CI publication choice, not a local signing requirement for other builders.

The first certificate-signed build after the historical ad-hoc ones is a new
program to macOS, so grant the privacy permissions once more. Subsequent updates
signed by the same certificate and identifier keep their designated requirement.
`nodeupdate` preserves an already valid official signature rather than replacing
it with a local certificate or ad-hoc signature. Local `node-signing.json` remains
available for development or custom builds. Signature presence does not bypass the
existing source, build, executable SHA-256 or node-update self-checks.

This setting is per computer and needs the owner's own certificate. For the builds everyone downloads, the choice is the
maintainers':

1. **Developer ID Application certificate and notarization** for the darwin `personad`, `persona-node` and
   `persona-link`: one fixed DR for everyone, no setup on any Mac, and Gatekeeper accepts downloaded builds. It takes a
   paid Apple Developer membership, a Mac signing step in the release with access to the key, and a `notarytool`
   submission per release. A bare executable cannot have its ticket stapled, so its first launch checks with Apple
   online.
2. **Keep releases ad hoc** and leave stable signatures to this per-computer setting, as now.

Either way, a change of signing identity is a new DR: everyone grants the permissions once more after it.
