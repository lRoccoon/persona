"""mac-link.sh names Persona Link and its Persona Screen and Persona Input helpers (#7569, #7775, #7927).

macOS keeps Persona Screen's Screen Recording grant per bundle id, so a build must never fall back to a placeholder id:
without mac.link_bundle_id or PERSONA_LINK_BUNDLE_ID it takes the app's registered identity plus ".link", and with no
identity at all it stops and says what to set. Both helpers' grants are tied to their code while signed ad hoc, so each
build is kept by a hash of its own sources and its narrow kit (PersonaScreenCore, PersonaInputKit) and reused until they
change; a change elsewhere (PersonaScreenKit's tiers) builds nothing. With mac.link_signing_identity the helpers are
signed with that certificate. The script runs for real in a temporary copy of the files it reads, with xcrun, go, lipo,
codesign and git replaced by stubs, so nothing is built, signed or installed.
"""
import json
import os
from pathlib import Path
import plistlib
import shutil
import stat
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
COPIED = ('scripts/app/mac-link.sh', 'scripts/persona_config.py', 'scripts/persona_identity.py',
          'apple/PersonaLink/PersonaScreen-Info.plist', 'server/build-tags.txt',
          'apple/PersonaLink/Input/Package.swift', 'apple/PersonaLink/Input/PersonaInput-Info.plist',
          'apple/PersonaLink/Input/Sources/PersonaInput/main.swift', 'apple/PersonaLink/Input/Sources/PersonaInput/UnixSocket.swift',
          'apple/Packages/PersonaInputKit/Package.swift', 'apple/Packages/PersonaInputKit/Sources/PersonaInputKit/ScrollRecord.swift',
          'apple/PersonaLink/Package.swift', 'apple/PersonaLink/App/Info.plist', 'apple/PersonaLink/App/AppIcon.png',
          'apple/PersonaLink/App/LaunchAgents/com.persona.node.agent.plist',
          'apple/PersonaLink/App/LaunchAgents/com.persona.link.agent.plist')
# Whole folders: Persona Screen, the kit it is built from, and a PersonaScreenKit file it is not built from.
COPIED_TREES = ('apple/PersonaLink/Sources/PersonaScreen', 'apple/Packages/PersonaScreenCore/Sources',
                'apple/Packages/PersonaScreenKit/Sources')
STUBS = {
    'go': 'while [ $# -gt 0 ]; do [ "$1" = -o ] && : > "$2"; shift; done',
    'lipo': 'while [ $# -gt 0 ]; do [ "$1" = -output ] && : > "$2"; shift; done',
    'codesign': 'echo "$*" >> "$CODESIGN_LOG"\n'
                'if [ "${1:-}" = -d ]; then\n'
                '  target="${!#}"\n'
                '  case "$target" in\n'
                '    *Downloader.xpc)\n'
                '      if [ -f "${target}.dropped_ent" ]; then\n'
                '        echo \'<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict></dict></plist>\'\n'
                '      else\n'
                '        echo \'<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>com.apple.security.app-sandbox</key><true/><key>com.apple.security.network.client</key><true/></dict></plist>\'\n'
                '      fi\n'
                '      ;;\n'
                '    *)\n'
                '      echo \'<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict></dict></plist>\'\n'
                '      ;;\n'
                '  esac\n'
                'elif [ "${1:-}" = --force ]; then\n'
                '  target="${!#}"\n'
                '  case "$target" in\n'
                '    *Downloader.xpc)\n'
                '      if [ "${MOCK_DROP_DOWNLOADER_ENTITLEMENTS:-0}" = 1 ] || [[ " $* " != *" --preserve-metadata=entitlements "* ]]; then\n'
                '        : > "${target}.dropped_ent"\n'
                '      fi\n'
                '      ;;\n'
                '  esac\n'
                'fi',
    'git': 'echo v0.0.0-test',
    'xcodebuild': 'while [ $# -gt 0 ]; do case $1 in -derivedDataPath) d=$2;; esac; shift; done\n'
                  'p="$d/Build/Products/Release"; mkdir -p "$p/PersonaLink_PersonaLink.bundle"; '
                  ': > "$p/PersonaLink"; chmod +x "$p/PersonaLink"\n'
                  'if [ "${MOCK_OMIT_SPARKLE:-0}" != 1 ]; then '
                  '  fw="$p/Sparkle.framework/Versions/Current"\n'
                  '  if [ "${MOCK_SPARKLE_NESTED:-0}" = 1 ]; then '
                  '    fw="$d/SourcePackages/artifacts/custom/Sparkle/Sparkle.framework/Versions/Current"; '
                  '  fi\n'
                  '  mkdir -p "$fw/XPCServices/Downloader.xpc/Contents/MacOS" "$fw/XPCServices/Installer.xpc/Contents/MacOS" "$fw/Updater.app/Contents/MacOS"\n'
                  '  : > "$fw/Autoupdate"\n'
                  'fi',
    'ditto': 'cp -R "$1" "$2"',
    'otool': 'if [ "${MOCK_OTOOL_FAIL_RPATH:-0}" = 1 ]; then exit 0; fi\n'
             '[ "${1:-}" = -l ] && [ -f "${2:-}.rpaths" ] && cat "${2}.rpaths" || true',
    'install_name_tool': 'if [ "${MOCK_INSTALL_NAME_TOOL_FAIL:-0}" = 1 ]; then exit 1; fi\n'
                         'if [ "${1:-}" = -add_rpath ]; then printf "%s\\n" "$2" >> "$3.rpaths"; fi',
    'PlistBuddy': 'echo 15.0',
    'vtool': '[ "${1:-}" != -show-build ] || echo "        sdk 27.2"',
    'sips': 'while [ $# -gt 0 ]; do case $1 in --out) o=$2;; esac; shift; done; : > "$o"',
    'iconutil': 'while [ $# -gt 0 ]; do case $1 in -o) o=$2;; esac; shift; done; : > "$o"',
    # `swift build` of a helper: an empty executable named for --product in its scratch path, each real build logged by
    # product; --show-bin-path says where. The SDK query feeds the menu App's vtool check.
    'xcrun': 'if [ "${1:-}" = --sdk ]; then echo 27.2; exit 0; fi\n'
             'while [ $# -gt 0 ]; do case $1 in --scratch-path) s=$2;; --product) p=$2;; --show-bin-path) show=1;; esac; shift; done\n'
             'if [ -n "${show:-}" ]; then echo "$s/release"; else mkdir -p "$s/release" && : > "$s/release/$p" && chmod +x "$s/release/$p" && echo "$p" >> "$SWIFT_LOG"; fi',
}


class MacLinkBundleIdTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.root = self.tmp / 'repo'
        for name in COPIED:
            target = self.root / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(ROOT / name, target)
        for name in COPIED_TREES:
            shutil.copytree(ROOT / name, self.root / name)
        # Keep the real build logic, but route macOS's absolute PlistBuddy path through the portable tool stub.
        menu_script = self.root / 'scripts/app/mac-link.sh'
        menu_script.write_text(menu_script.read_text().replace('/usr/libexec/PlistBuddy', 'PlistBuddy'))
        bin_dir = self.tmp / 'bin'
        bin_dir.mkdir()
        for name, body in STUBS.items():
            stub = bin_dir / name
            stub.write_text('#!/bin/bash\n' + body + '\n')
            stub.chmod(stub.stat().st_mode | stat.S_IXUSR)
        self.home = self.tmp / 'home'
        self.home.mkdir()
        self.config = self.tmp / 'config.json'
        self.log = self.tmp / 'codesign.log'
        self.swift = self.tmp / 'swift.log'
        self.env = {'PATH': f'{bin_dir}:{os.environ["PATH"]}', 'HOME': str(self.home), 'PERSONA_CONFIG': str(self.config),
                    'CODESIGN_LOG': str(self.log), 'SWIFT_LOG': str(self.swift),
                    'PERSONA_INPUT_CACHE': str(self.tmp / 'input-cache'), 'PERSONA_SCREEN_CACHE': str(self.tmp / 'screen-cache')}

    def build(self, config=None, **env):
        if config is not None:
            self.config.write_text(json.dumps(config))
        return subprocess.run(['bash', str(self.root / 'scripts/app/mac-link.sh'), 'build'],
                              env={**self.env, **env}, capture_output=True, text=True, timeout=60)

    def built_ids(self, result):
        """The Persona Screen bundle id and the Link App's and helpers' signing identifiers of a finished build."""
        self.assertEqual(result.returncode, 0, result.stderr)
        app = self.root / 'apple/PersonaLink/build/Persona Link.app/Contents/Helpers'
        with open(app / 'Persona Screen.app/Contents/Info.plist', 'rb') as f:
            screen = plistlib.load(f)['CFBundleIdentifier']
        identifiers = sorted(line.split('--identifier ')[1].split()[0]
                             for line in self.log.read_text().splitlines() if '--identifier ' in line)
        return screen, identifiers

    def input_id(self):
        app = self.root / 'apple/PersonaLink/build/Persona Link.app/Contents/Helpers'
        with open(app / 'Persona Input.app/Contents/Info.plist', 'rb') as f:
            return plistlib.load(f)['CFBundleIdentifier']

    def swift_builds(self, product='PersonaInput'):
        return self.swift.read_text().splitlines().count(product) if self.swift.exists() else 0

    def touch(self, name):
        path = self.root / name
        path.write_text(path.read_text() + '// changed\n')

    def signed_with(self, bundle):
        """The identity each codesign of `bundle` (a path ending) used."""
        return [line.split('--sign ')[1].split()[0] for line in self.log.read_text().splitlines()
                if '--sign ' in line and line.endswith(bundle)]

    def test_without_a_link_id_the_app_identity_names_link_and_screen(self):
        screen, signed = self.built_ids(self.build({'app': {'bundle_id': 'org.sample.assistant'}}))
        self.assertEqual(screen, 'org.sample.assistant.link.screen')
        self.assertEqual(self.input_id(), 'org.sample.assistant.link.input')
        self.assertEqual(signed, ['org.sample.assistant.link', 'org.sample.assistant.link.helper', 'org.sample.assistant.link.persona-node'])

    def test_persona_input_is_built_once_until_its_sources_change(self):
        config = {'app': {'bundle_id': 'org.sample.assistant'}}
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds(), 1)
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds(), 1, 'the same sources: the kept helper, not a new build')
        source = self.root / 'apple/PersonaLink/Input/Sources/PersonaInput/main.swift'
        source.write_text(source.read_text() + '// changed\n')
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds(), 2, 'changed sources: built again')
        kit = self.root / 'apple/Packages/PersonaInputKit/Sources/PersonaInputKit/ScrollRecord.swift'
        kit.write_text(kit.read_text() + '// changed\n')
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds(), 3, "the record's kit changed: built again")
        self.built_ids(self.build(config, UNIVERSAL='1'))
        self.assertEqual(self.swift_builds(), 4, 'other architectures: a build of their own')

    def test_persona_screen_is_built_once_until_its_own_sources_or_its_core_change(self):
        config = {'app': {'bundle_id': 'org.sample.assistant'}}
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds('PersonaScreen'), 1)
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds('PersonaScreen'), 1, 'the same sources: the kept helper, not a new build')
        # the phone's side of the live screen (quality tiers, route session): not in Persona Screen, so nothing is built
        self.touch('apple/Packages/PersonaScreenKit/Sources/PersonaScreenKit/TierPolicy.swift')
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds('PersonaScreen'), 1, "PersonaScreenKit's tiers changed: the helper is kept")
        self.touch('apple/Packages/PersonaScreenCore/Sources/PersonaScreenCore/RateController.swift')
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds('PersonaScreen'), 2, 'its core changed: built again')
        self.touch('apple/PersonaLink/Sources/PersonaScreen/ScreenCaptureSource.swift')
        self.built_ids(self.build(config))
        self.assertEqual(self.swift_builds('PersonaScreen'), 3, 'its own sources changed: built again')
        self.assertEqual(self.swift_builds('PersonaInput'), 1, 'Persona Input is kept all along')

    def test_helpers_are_signed_ad_hoc_unless_a_certificate_is_set(self):
        config = {'app': {'bundle_id': 'org.sample.assistant'}}
        self.built_ids(self.build(config))
        self.assertEqual(self.signed_with('Persona Screen.app') + self.signed_with('Persona Input.app'), ['-', '-'])
        self.log.unlink()
        config['mac'] = {'link_signing_identity': 'Apple Development: Sample (TEAM123456)'}
        self.built_ids(self.build(config))
        self.assertEqual(self.signed_with('Persona Screen.app'), ['Apple'], 'the certificate, as configured')
        self.assertEqual(self.signed_with('Persona Input.app'), ['Apple'])
        self.assertTrue(all('--sign Apple Development: Sample (TEAM123456) ' in line for line in self.log.read_text().splitlines() if '--identifier ' in line),
                        'the app, connector and node keep the same certificate as the screen and input helpers')
        self.assertEqual(self.swift_builds('PersonaScreen'), 1, 'a signature is not a build: the kept helpers are signed')

    def test_the_exported_app_identity_names_it_without_a_config(self):
        screen, signed = self.built_ids(self.build(PERSONA_BUNDLE_ID='org.sample.exported'))
        self.assertEqual(screen, 'org.sample.exported.link.screen')
        self.assertEqual(signed, ['org.sample.exported.link', 'org.sample.exported.link.helper', 'org.sample.exported.link.persona-node'])

    def test_mac_link_bundle_id_wins_over_the_app_identity(self):
        config = {'app': {'bundle_id': 'org.sample.assistant'}, 'mac': {'link_bundle_id': 'org.sample.link'}}
        screen, signed = self.built_ids(self.build(config, PERSONA_BUNDLE_ID='org.sample.exported'))
        self.assertEqual(screen, 'org.sample.link.screen')
        self.assertEqual(signed, ['org.sample.link', 'org.sample.link.helper', 'org.sample.link.persona-node'])

    def test_the_environment_wins_over_the_config(self):
        config = {'app': {'bundle_id': 'org.sample.assistant'}, 'mac': {'link_bundle_id': 'org.sample.link'}}
        screen, _ = self.built_ids(self.build(config, PERSONA_LINK_BUNDLE_ID='org.sample.env'))
        self.assertEqual(screen, 'org.sample.env.screen')

    def test_without_any_identity_it_stops_and_says_what_to_set(self):
        for name, config in (('no config file', None), ('no app.bundle_id', {'hub': {'url': 'https://hub.example.com'}})):
            with self.subTest(name):
                self.config.unlink(missing_ok=True)
                result = self.build(config)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('mac.link_bundle_id', result.stderr)
                self.assertIn('app.bundle_id', result.stderr)
                self.assertFalse(self.log.exists(), 'nothing may be signed without an identity')
                self.assertFalse((self.root / 'apple/PersonaLink/build').exists())

    def test_no_placeholder_id_is_left_in_the_script(self):
        self.assertNotIn('com.example', (ROOT / 'scripts/app/mac-link.sh').read_text())

    def test_bundled_smappservice_launchagents_substitute_bundle_id(self):
        self.built_ids(self.build({'app': {'bundle_id': 'org.sample.assistant'}}))
        launch_agents = self.root / 'apple/PersonaLink/build/Persona Link.app/Contents/Library/LaunchAgents'
        expected = {
            'com.persona.node.agent.plist': {
                'Label': 'com.persona.link.node',
                'BundleProgram': 'Contents/Helpers/persona-node',
                'ProgramArguments': ['Contents/Helpers/persona-node', 'node', '--attach', '--mac-service'],
                'ProcessType': 'Interactive',
                'KeepAlive': True,
                'ThrottleInterval': 10,
            },
            'com.persona.link.agent.plist': {
                'Label': 'com.persona.link.connector',
                'BundleProgram': 'Contents/Helpers/persona-link',
                'ProgramArguments': ['Contents/Helpers/persona-link', 'run', '--mac-service'],
                'KeepAlive': True,
                'ThrottleInterval': 5,
            },
        }
        for filename, fields in expected.items():
            plist_path = launch_agents / filename
            self.assertTrue(plist_path.is_file(), f'missing {plist_path}')
            with open(plist_path, 'rb') as f:
                parsed = plistlib.load(f)
            self.assertEqual(parsed['AssociatedBundleIdentifiers'], ['org.sample.assistant.link'])
            for key, value in fields.items():
                self.assertEqual(parsed[key], value)

    def test_release_signing_orders_sparkle_and_helpers_inside_out_with_timestamp(self):
        # Provide a fake Sparkle.framework in the temp repo's Xcodebuild product layout to test signing order.
        xcode_stub = self.tmp / 'bin/xcodebuild'
        xcode_stub.write_text(
            '#!/bin/bash\n'
            'while [ $# -gt 0 ]; do case $1 in -derivedDataPath) d=$2;; esac; shift; done\n'
            'p="$d/Build/Products/Release"; mkdir -p "$p/PersonaLink_PersonaLink.bundle"\n'
            ': > "$p/PersonaLink"; chmod +x "$p/PersonaLink"\n'
            'fw="$p/Sparkle.framework/Versions/Current"\n'
            'mkdir -p "$fw/XPCServices/Downloader.xpc/Contents/MacOS" "$fw/XPCServices/Installer.xpc/Contents/MacOS" "$fw/Updater.app/Contents/MacOS"\n'
            ': > "$fw/Autoupdate"\n'
        )
        xcode_stub.chmod(xcode_stub.stat().st_mode | stat.S_IXUSR)

        # Refuse ad-hoc '-' when release signing is enabled.
        bad = self.build(
            {'app': {'bundle_id': 'org.sample.assistant'}},
            PERSONA_LINK_RELEASE_SIGNING='1',
        )
        self.assertNotEqual(bad.returncode, 0)
        self.assertIn('PERSONA_LINK_SIGNING_IDENTITY', bad.stderr)

        screen, signed = self.built_ids(self.build(
            {'app': {'bundle_id': 'org.sample.assistant'}},
            PERSONA_LINK_RELEASE_SIGNING='1',
            PERSONA_LINK_SIGNING_IDENTITY='Developer ID Application: Sample (TEAM123)',
            PERSONA_LINK_VERSION='1.2.3',
            PERSONA_LINK_BUILD='202611301200',
            PERSONA_LINK_SPARKLE_FEED_URL='https://github.com/nwverse/persona/releases/latest/download/appcast.xml',
            PERSONA_LINK_SPARKLE_PUBLIC_ED_KEY='dGVzdC1wdWJsaWMta2V5',
        ))
        self.assertEqual(screen, 'org.sample.assistant.link.screen')
        self.assertEqual(signed, ['org.sample.assistant.link', 'org.sample.assistant.link.helper', 'org.sample.assistant.link.persona-node'])

        log_lines = [line for line in self.log.read_text().splitlines() if line.startswith('--force ')]
        self.assertTrue(all('--options runtime' in line and '--timestamp ' in line for line in log_lines), log_lines)
        self.assertTrue(all('--timestamp=none' not in line and '--deep' not in line for line in log_lines), log_lines)

        def idx(suffix):
            return next(i for i, line in enumerate(log_lines) if line.endswith(suffix))

        # Inside-out order: nested Sparkle XPCs/Updater/Autoupdate -> Sparkle.framework -> Helpers -> Outer App.
        self.assertLess(idx('XPCServices/Downloader.xpc'), idx('Sparkle.framework'))
        self.assertLess(idx('XPCServices/Installer.xpc'), idx('Sparkle.framework'))
        self.assertLess(idx('Autoupdate'), idx('Sparkle.framework'))
        self.assertLess(idx('Updater.app'), idx('Sparkle.framework'))
        self.assertLess(idx('Sparkle.framework'), idx('Persona Link.app'))
        self.assertLess(idx('Contents/Helpers/persona-link'), idx('Persona Link.app'))
        self.assertLess(idx('Contents/Helpers/persona-node'), idx('Persona Link.app'))
        self.assertLess(idx('Contents/Helpers/Persona Screen.app'), idx('Persona Link.app'))
        self.assertLess(idx('Contents/Helpers/Persona Input.app'), idx('Persona Link.app'))

        # Preserve upstream XPC entitlements only on Downloader.xpc and Installer.xpc, never on Autoupdate.
        self.assertIn('--preserve-metadata=entitlements', log_lines[idx('XPCServices/Downloader.xpc')])
        self.assertIn('--preserve-metadata=entitlements', log_lines[idx('XPCServices/Installer.xpc')])
        self.assertNotIn('--preserve-metadata=entitlements', log_lines[idx('Autoupdate')])
        self.assertNotIn('--preserve-metadata=entitlements', log_lines[idx('Updater.app')])
        self.assertNotIn('--preserve-metadata=entitlements', log_lines[idx('Sparkle.framework')])

        all_log = self.log.read_text()
        self.assertTrue(any(line.startswith('--verify --strict --verbose=2 ') and line.endswith('Sparkle.framework')
                            for line in all_log.splitlines()))
        self.assertTrue(any(line.startswith('-d --entitlements - --xml ') and line.endswith('XPCServices/Downloader.xpc')
                            for line in all_log.splitlines()))

        with open(self.root / 'apple/PersonaLink/build/Persona Link.app/Contents/Info.plist', 'rb') as f:
            info = plistlib.load(f)
        self.assertEqual(info['CFBundleShortVersionString'], '1.2.3')
        self.assertEqual(info['CFBundleVersion'], '202611301200')
        self.assertEqual(info['SUFeedURL'], 'https://github.com/nwverse/persona/releases/latest/download/appcast.xml')
        self.assertEqual(info['SUPublicEDKey'], 'dGVzdC1wdWJsaWMta2V5')

    def test_missing_sparkle_nested_fallback_and_rpath_fail_closed(self):
        missing = self.build(
            {'app': {'bundle_id': 'org.sample.assistant'}},
            MOCK_OMIT_SPARKLE='1',
        )
        self.assertNotEqual(missing.returncode, 0)
        self.assertIn('Sparkle.framework', missing.stderr)

        nested_bad_rpath = self.build(
            {'app': {'bundle_id': 'org.sample.assistant'}},
            MOCK_SPARKLE_NESTED='1',
            MOCK_OTOOL_FAIL_RPATH='1',
        )
        self.assertNotEqual(nested_bad_rpath.returncode, 0)
        self.assertIn('rpath', nested_bad_rpath.stderr)

        nested_ok = self.build(
            {'app': {'bundle_id': 'org.sample.assistant'}},
            MOCK_SPARKLE_NESTED='1',
        )
        self.assertEqual(nested_ok.returncode, 0, nested_ok.stderr)
        self.assertTrue((self.root / 'apple/PersonaLink/build/Persona Link.app/Contents/Frameworks/Sparkle.framework').is_dir())

    def test_release_signing_fails_closed_if_downloader_network_entitlement_missing(self):
        dropped = self.build(
            {'app': {'bundle_id': 'org.sample.assistant'}},
            PERSONA_LINK_RELEASE_SIGNING='1',
            PERSONA_LINK_SIGNING_IDENTITY='Developer ID Application: Sample (TEAM123)',
            PERSONA_LINK_VERSION='1.2.3',
            PERSONA_LINK_BUILD='202611301200',
            PERSONA_LINK_SPARKLE_FEED_URL='https://github.com/nwverse/persona/releases/latest/download/appcast.xml',
            PERSONA_LINK_SPARKLE_PUBLIC_ED_KEY='dGVzdC1wdWJsaWMta2V5',
            MOCK_DROP_DOWNLOADER_ENTITLEMENTS='1',
        )
        self.assertNotEqual(dropped.returncode, 0)
        self.assertIn('com.apple.security.network.client', dropped.stderr)

    def test_release_failure_removes_temp_dir_and_private_key_file(self):
        isolated_tmp = self.tmp / 'release-tmp'
        isolated_tmp.mkdir()
        out_dir = self.tmp / 'release-out'
        key_seen = self.tmp / 'notary-key-seen.txt'
        ditto_stub = self.tmp / 'bin/ditto'
        ditto_stub.write_text(
            '#!/bin/bash\n'
            'if [ "${1:-}" = -c ]; then : > "${!#}"; else cp -R "$1" "$2"; fi\n'
        )
        ditto_stub.chmod(ditto_stub.stat().st_mode | stat.S_IXUSR)
        xcrun_stub = self.tmp / 'bin/xcrun'
        xcrun_stub.write_text(
            '#!/bin/bash\n'
            'if [ "${1:-}" = --sdk ]; then echo 27.2; exit 0; fi\n'
            'if [ "${1:-}" = notarytool ]; then\n'
            '  while [ $# -gt 0 ]; do\n'
            '    if [ "$1" = --key ]; then [ -f "$2" ] && echo "$2" > "$NOTARY_KEY_SEEN"; shift 2; else shift; fi\n'
            '  done\n'
            '  echo "notarytool failed" >&2\n'
            '  exit 1\n'
            'fi\n'
            'while [ $# -gt 0 ]; do case $1 in --scratch-path) s=$2;; --product) p=$2;; --show-bin-path) show=1;; esac; shift; done\n'
            'if [ -n "${show:-}" ]; then echo "$s/release"; else mkdir -p "$s/release" && : > "$s/release/$p" && chmod +x "$s/release/$p" && echo "$p" >> "$SWIFT_LOG"; fi\n'
        )
        xcrun_stub.chmod(xcrun_stub.stat().st_mode | stat.S_IXUSR)
        result = subprocess.run(
            ['bash', str(self.root / 'scripts/app/mac-link.sh'), 'release', str(out_dir)],
            env={
                **self.env,
                'TMPDIR': str(isolated_tmp),
                'NOTARY_KEY_SEEN': str(key_seen),
                'PERSONA_LINK_BUNDLE_ID': 'org.sample.assistant.link',
                'PERSONA_LINK_SIGNING_IDENTITY': 'Developer ID Application: Sample (TEAM123)',
                'PERSONA_LINK_VERSION': '1.2.3',
                'PERSONA_LINK_BUILD': '202611301200',
                'APPLE_API_KEY_ID': 'KEY123',
                'APPLE_API_ISSUER': 'ISSUER123',
                'APPLE_API_KEY': 'TEST-PRIVATE-KEY-MATERIAL',
            },
            capture_output=True, text=True, timeout=60,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(key_seen.is_file(), 'notarytool did not see the generated AuthKey.p8')
        seen_path = Path(key_seen.read_text().strip())
        self.assertFalse(seen_path.exists(), f'private key file leaked after release failure: {seen_path}')
        self.assertEqual(list(isolated_tmp.iterdir()), [], 'release temp directory leaked after failure')

    def test_cached_helper_replaces_stale_incomplete_cache_directory(self):
        config = {'app': {'bundle_id': 'org.sample.assistant'}}
        self.built_ids(self.build(config))
        cache_entries = list((self.tmp / 'screen-cache').iterdir())
        self.assertEqual(len(cache_entries), 1)
        stale_dir = cache_entries[0]
        (stale_dir / 'PersonaScreen').unlink()
        self.assertTrue(stale_dir.is_dir())

        result = self.build(config)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((stale_dir / 'PersonaScreen').is_file())
        self.assertFalse(any(p.name.endswith('.part') for p in stale_dir.iterdir()))

    def test_cached_helper_cleans_scratch_dir_on_swift_build_failure(self):
        isolated_tmp = self.tmp / 'scratch-tmp'
        isolated_tmp.mkdir()
        xcrun_stub = self.tmp / 'bin/xcrun'
        xcrun_stub.write_text(
            '#!/bin/bash\n'
            'if [ "${1:-}" = --sdk ]; then echo 27.2; exit 0; fi\n'
            'echo "swift build failed" >&2\n'
            'exit 1\n'
        )
        xcrun_stub.chmod(xcrun_stub.stat().st_mode | stat.S_IXUSR)
        result = self.build({'app': {'bundle_id': 'org.sample.assistant'}}, TMPDIR=str(isolated_tmp))
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(list(isolated_tmp.iterdir()), [], 'swift build scratch directory leaked on failure')
        screen_cache = self.tmp / 'screen-cache'
        self.assertEqual(list(screen_cache.iterdir()) if screen_cache.exists() else [], [],
                         'failed swift build poisoned helper cache directory')
        self.assertNotIn('/PersonaScreen', result.stderr)


if __name__ == '__main__':
    unittest.main()
