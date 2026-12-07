"""Interrupted build leftovers cannot become extra node platforms on retry."""
import gzip
import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import types

import build_hub_release as builder


class PackageReleaseTests(unittest.TestCase):
    def test_retry_manifest_only_sees_this_builds_canonical_archives(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory)
            binaries = out / 'bin'
            binaries.mkdir()
            platforms = ['linux-amd64', 'darwin-arm64']
            programs = ['personad', 'persona-node']
            for program in programs:
                for platform in platforms:
                    name = f'{program}-{platform}'
                    (binaries / name).write_bytes(name.encode())
            stale = out / ('persona-node-linux-amd64-' + 'a' * 64 + '.gz')
            stale.write_bytes(b'interrupted old build')

            def generate(args, root):
                source = Path(args[args.index('--dir') + 1])
                self.assertEqual({p.name for p in source.iterdir()},
                                 {f'{program}-{platform}.gz' for program in programs for platform in platforms})
                files = {}
                for program in programs:
                    files[program] = {}
                    for platform in platforms:
                        name = f'{program}-{platform}.gz'
                        data = (source / name).read_bytes()
                        files[program][platform] = {'name': name, 'size': len(data),
                            'sha256': hashlib.sha256(data).hexdigest(),
                            'binary_sha256': hashlib.sha256(gzip.decompress(data)).hexdigest()}
                manifest = {'files': files['personad'], 'nodes': {'persona-node': files['persona-node']}}
                (source / 'manifest.json').write_text(json.dumps(manifest))

            with patch.object(builder, 'run', generate):
                manifest = builder.package_release(binaries / 'personad-linux-amd64', binaries, out,
                    platforms, 'fixture', '202611070001', 'a' * 40, out, publish_nodes=True)
            self.assertEqual(stale.read_bytes(), b'interrupted old build')
            self.assertFalse(list(out.glob('.packages-*')))
            for program, artifacts in [('personad', manifest['files']), ('persona-node', manifest['nodes']['persona-node'])]:
                self.assertEqual(set(artifacts), set(platforms))
                for platform, artifact in artifacts.items():
                    name = f'{program}-{platform}'
                    self.assertEqual(artifact['name'], f'{name}-{artifact["sha256"]}.gz')
                    self.assertEqual(gzip.decompress((out / artifact['name']).read_bytes()), name.encode())


class ManagerPackageScopeTests(unittest.TestCase):
    def build(self, manager=False, parent_environment=None, nodes=False):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        webdist = root / 'server/internal/hub/webdist'
        webdist.mkdir(parents=True)
        (webdist / 'README.md').write_text('fixture')
        (root / 'server/build-tags.txt').write_text('public,ts_omit_fixture\n')
        out = root / 'artifacts'
        calls = []
        manifest = dict(version='master-' + 'a' * 12 + '-202611070001',
                        build=202611070001, commit='a' * 40,
                        files={'linux-amd64': {}, 'darwin-arm64': {}})

        if nodes:
            manifest['nodes'] = {'persona-node': {'linux-amd64': {}, 'darwin-arm64': {}}}

        def output(args, cwd, **kwargs):
            if args[:3] == ['go', 'test', '-list']:
                calls.append((args, kwargs.get('env')))
                return 'TestA\nTestB\nTestC\nBenchmarkD\nok  \texample/server/internal/node\t0.1s\n'
            if args[:2] == ['go', 'list']:
                return ('example/server/internal/assistant\nexample/server/internal/kb\nexample/server/internal/node\n'
                        'example/server/internal/node/sub\n')
            if args[:2] == ['go', 'env']:
                goflags = (parent_environment or {}).get('GOFLAGS', '')
                return json.dumps({
                    'GOCACHE': '/example/cache', 'GOMODCACHE': '/example/mod',
                    'GOPATH': '/example/go', 'GOFLAGS': goflags,
                }).encode()
            return 'a' * 40 if args[1] == 'rev-parse' else b''

        environment = types.ModuleType('server_test_env')
        source = Path(__file__).resolve().parents[1] / 'test/server_test_env.py'
        spec = importlib.util.spec_from_file_location('release_test_environment', source)
        isolation = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(isolation)
        environment.clean_environment = isolation.clean_environment
        environment.with_trimpath = isolation.with_trimpath
        partitions_spec = importlib.util.spec_from_file_location(
            'go_partitions', Path(__file__).resolve().parents[1] / 'test/go_partitions.py')
        partitions = importlib.util.module_from_spec(partitions_spec)
        partitions_spec.loader.exec_module(partitions)
        argv = ['builder', '--out', str(out), '--build', '202611070001',
                '--update-url', 'https://example.invalid/dl']
        if manager:
            argv.append('--publish-managers')
        if nodes:
            argv.append('--publish-nodes')
        with patch('sys.argv', argv), patch.dict('sys.modules', server_test_env=environment, go_partitions=partitions), \
                patch.dict(builder.os.environ, parent_environment or {}), \
                patch.object(builder, '__file__', str(root / 'scripts/release/build_hub_release.py')), \
                patch.object(builder.subprocess, 'check_output', output), \
                patch.object(builder, 'run', lambda args, cwd, env=None: calls.append((args, env))), \
                patch.object(builder, 'run_together',
                             lambda commands, cwd, env=None: calls.extend((args, env) for args in commands)), \
                patch.object(builder.shutil, 'copytree'), \
                patch.object(builder, 'package_release', return_value=manifest) as package:
            builder.main()
        return out, calls, package.call_args.args[3]

    def test_only_test_children_drop_the_release_services_proxy(self):
        proxies = {key: 'http://proxy.example.invalid:8080' for key in (
            'HTTP_PROXY', 'http_proxy', 'HTTPS_PROXY', 'https_proxy',
            'ALL_PROXY', 'all_proxy', 'NO_PROXY', 'no_proxy')}
        _, calls, _ = self.build(parent_environment=proxies)
        tests = [env for args, env in calls if args[:2] == ['go', 'test'] and args[2:3] != ['-list']]
        # the other packages, three assistant and three node partitions, the race run, the release checks
        self.assertEqual(len(tests), 9)
        for environment in tests:
            self.assertFalse(set(proxies) & set(environment))
        # Network preparation and production artifact construction retain the
        # parent's routing; do not sanitize os.environ or every subprocess.
        builds = [env for args, env in calls if args[:2] == ['go', 'build']]
        self.assertTrue(builds)
        for environment in builds:
            self.assertEqual({key: environment[key] for key in proxies}, proxies)
        npm = [env for args, env in calls if args[:2] == ['npm', 'ci']]
        self.assertEqual(npm, [None])
        preparation = [env for args, env in calls if args[:2] in (['go', 'mod'], ['go', 'vet'])]
        self.assertEqual(preparation, [None, None])

    def test_node_and_assistant_tests_run_in_partitions_beside_the_other_packages(self):
        _, calls, _ = self.build()
        tests = [args for args, _ in calls if args[:3] == ['go', 'test', '-count=1']]
        self.assertEqual(tests[0], ['go', 'test', '-count=1', 'example/server/internal/kb',
                                    'example/server/internal/node/sub'])
        self.assertEqual(tests[1:7], [['go', 'test', '-count=1', '-run', '^(TestA)$', './internal/assistant'],
                                      ['go', 'test', '-count=1', '-run', '^(TestB)$', './internal/assistant'],
                                      ['go', 'test', '-count=1', '-run', '^(TestC)$', './internal/assistant'],
                                      ['go', 'test', '-count=1', '-run', '^(TestA)$', './internal/node'],
                                      ['go', 'test', '-count=1', '-run', '^(TestB)$', './internal/node'],
                                      ['go', 'test', '-count=1', '-run', '^(TestC)$', './internal/node']])
        environments = [env for args, env in calls if args[:2] == ['go', 'test']]
        self.assertTrue(all(env is environments[0] for env in environments))  # one clean test environment
        listings = [args for args, _ in calls if args[:3] == ['go', 'test', '-list']]
        self.assertEqual(len(listings), 2)
        self.assertEqual(environments[0]['GOFLAGS'], '-trimpath')

    def test_every_server_test_run_includes_the_slow_tests(self):
        _, calls, _ = self.build()
        tests = [env for args, env in calls if args[:2] == ['go', 'test'] and args[2:3] != ['-list']]
        self.assertEqual(len(tests), 9)
        for environment in tests:
            self.assertEqual(environment['PERSONA_SLOW_TESTS'], '1')
        builds = [env for args, env in calls if args[:2] == ['go', 'build']]
        self.assertTrue(builds)
        self.assertFalse([env for env in builds if 'PERSONA_SLOW_TESTS' in env])

    def test_partition_listing_and_runs_share_trimpath_and_existing_goflags(self):
        _, calls, _ = self.build(parent_environment={'GOFLAGS': '-mod=readonly'})
        listings = [env for args, env in calls if args[:3] == ['go', 'test', '-list']]
        runs = [env for args, env in calls if args[:3] == ['go', 'test', '-count=1']]
        self.assertTrue(listings)
        self.assertTrue(runs)
        for env in listings + runs:
            self.assertIs(env, listings[0])
            self.assertEqual(env['GOFLAGS'], '-mod=readonly -trimpath')

    def test_manager_build_has_two_platforms_and_no_node_manifest(self):
        out, calls, platforms = self.build(manager=True)
        self.assertEqual(platforms, ['linux-amd64', 'darwin-arm64'])
        self.assertEqual(set(json.loads((out / 'manager-manifest.json').read_text())['files']),
                         {'linux-amd64', 'darwin-arm64'})
        self.assertEqual(set(json.loads((out / 'latest.json').read_text())['files']), {'linux-amd64'})
        self.assertFalse((out / 'node-manifest.json').exists())
        builds = [(args, env) for args, env in calls if args[:2] == ['go', 'build']]
        self.assertEqual([env['GOOS'] for args, env in builds], ['linux', 'darwin'])
        self.assertEqual([args[args.index('-tags') + 1] for args, env in builds], ['public,ts_omit_fixture'] * 2)
        self.assertEqual(builds[0][0][builds[0][0].index('-ldflags') + 1],
                         builds[1][0][builds[1][0].index('-ldflags') + 1])
        self.assertTrue(any(args[:2] == ['go', 'vet'] for args, _ in calls))
        self.assertTrue(any(args[:3] == ['go', 'test', '-count=1'] for args, _ in calls))
        self.assertTrue(any('scripts/release/check_bundle_privacy.py' in args for args, _ in calls))

    def test_runtime_packages_are_generated_before_any_test(self):
        _, calls, _ = self.build()
        args = [args for args, _ in calls]
        generate = args.index(['go', 'generate', './internal/runtimepkg'])
        self.assertEqual(args.count(['go', 'generate', './internal/runtimepkg']), 1)
        self.assertLess(generate, next(i for i, a in enumerate(args) if a[:2] == ['go', 'test']))

    def test_release_checks_run_the_runtime_package_budget(self):
        # TestDistBudget builds only with the releasecheck tag: `go test ./...` leaves it out, and the release runs it,
        # here and in publish.sh. go test -run matches nothing, silently, once the test or its tag is renamed.
        _, calls, _ = self.build()
        command = ['go', 'test', '-tags', 'releasecheck', '-count=1', '-run', '^TestDistBudget$', '-v',
                   './internal/runtimepkg']
        self.assertIn(command, [args for args, _ in calls])
        repo = Path(__file__).resolve().parents[2]
        source = (repo / 'server/internal/runtimepkg/dist_budget_test.go').read_text()
        self.assertTrue(source.startswith('//go:build releasecheck\n'))
        self.assertIn('\nfunc TestDistBudget(t *testing.T) {\n', source)
        publish = (repo / 'scripts/release/publish.sh').read_text()
        self.assertIn("(cd server && go test -tags releasecheck -count=1 -run '^TestDistBudget$' -v ./internal/runtimepkg)",
                      publish)

    def test_web_client_is_scanned_as_built_then_precompressed_before_go_build(self):
        out, calls, _ = self.build()
        args = [args for args, _ in calls]
        # The builder resolves its root (Path(__file__).resolve()): resolve here too, or macOS's /var → /private/var
        # temporary directory reads as another path.
        webdist = str((out.parent / 'server/internal/hub/webdist').resolve())
        scan = args.index(['python3', 'scripts/release/check_bundle_privacy.py', '--whole-short', webdist])
        precompress = args.index(['go', 'run', './internal/webasset/precompress', 'internal/hub/webdist'])
        build = next(i for i, a in enumerate(args) if a[:2] == ['go', 'build'])
        self.assertLess(scan, precompress)
        self.assertLess(precompress, build)

    def test_node_build_includes_both_programs_without_expanding_other_manifests(self):
        for manager in (False, True):
            with self.subTest(manager=manager):
                out, calls, platforms = self.build(manager=manager, nodes=True)
                builds = [(args, env) for args, env in calls if args[:2] == ['go', 'build']]
                self.assertEqual([(args[-1], env['GOOS'], env['GOARCH']) for args, env in builds], [
                    (f'./cmd/{program}', system, arch) for program in ('personad', 'persona-node')
                    for system, arch in [('linux', 'amd64'), ('darwin', 'arm64')]])
                self.assertTrue(all(env['CGO_ENABLED'] == '0' for _, env in builds))
                for flag in ('-tags', '-ldflags'):
                    self.assertEqual(len({args[args.index(flag) + 1] for args, _ in builds}), 1)
                nodes = json.loads((out / 'node-manifest.json').read_text())
                self.assertEqual(set(nodes['nodes']['persona-node']), set(platforms))
                self.assertNotIn('nodes', json.loads((out / 'latest.json').read_text()))
                if manager:
                    self.assertNotIn('nodes', json.loads((out / 'manager-manifest.json').read_text()))
                else:
                    self.assertFalse((out / 'manager-manifest.json').exists())

    def test_default_hub_build_retains_single_platform(self):
        out, calls, platforms = self.build()
        self.assertEqual(platforms, ['linux-amd64'])
        self.assertFalse((out / 'manager-manifest.json').exists())
        self.assertFalse((out / 'node-manifest.json').exists())

    def test_run_together_terminates_and_waits_spawned_children_on_spawn_error(self):
        class FakeProc:
            def __init__(self):
                self.killed = False
                self.waited = False
                self._code = None

            def poll(self):
                return self._code

            def terminate(self):
                self.killed = True
                self._code = -15

            def kill(self):
                self.killed = True
                self._code = -9

            def wait(self, timeout=None):
                self.waited = True
                if self._code is None:
                    self._code = 0
                return self._code

        first = FakeProc()

        def fake_popen(args, cwd=None, env=None):
            if args == ['cmd1']:
                return first
            raise FileNotFoundError('cmd2 missing')

        with patch.object(builder.subprocess, 'Popen', side_effect=fake_popen):
            with self.assertRaises(FileNotFoundError):
                builder.run_together([['cmd1'], ['cmd2']], Path('.'))
        self.assertTrue(first.killed)
        self.assertTrue(first.waited)

    def _fake_test_modules(self):
        env_mod = types.ModuleType('server_test_env')
        env_mod.clean_environment = lambda env: dict(env)
        env_mod.with_trimpath = lambda flags: (flags + ' -trimpath').strip()
        part_mod = types.ModuleType('go_partitions')
        part_mod.split = lambda pkgs: (pkgs, [])
        part_mod.list_patterns = lambda *a: []
        return {'server_test_env': env_mod, 'go_partitions': part_mod}

    def test_main_rejects_invalid_build_update_url_and_tags_before_running_commands(self):
        cases = [
            ('123', 'https://example.invalid/dl', 'public\n'),
            ('202611070001 -w', 'https://example.invalid/dl', 'public\n'),
            ('202611070001', '', 'public\n'),
            ('202611070001', 'ftp://example.invalid/dl', 'public\n'),
            ('202611070001', 'file://example.invalid/releases/hub', 'public\n'),
            ('202611070001', 'file:releases/hub', 'public\n'),
            ('202611070001', 'file:///srv/releases/hub?channel=dev', 'public\n'),
            ('202611070001', 'file:///srv/releases/hub#dev', 'public\n'),
            ('202611070001', 'https://example.invalid/dl -X main.channel=dev', 'public\n'),
            ('202611070001', 'https://example.invalid/dl', '\n'),
            ('202611070001', 'https://example.invalid/dl', 'public bad\n'),
        ]
        for build_num, update_url, tags_text in cases:
            with self.subTest(build=build_num, update_url=update_url, tags=tags_text), \
                    tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                (root / 'server/internal/hub/webdist').mkdir(parents=True)
                (root / 'server/internal/hub/webdist/README.md').write_text('fixture')
                (root / 'server/build-tags.txt').write_text(tags_text)
                calls = []
                argv = ['builder', '--out', str(root / 'out'), '--build', build_num, '--update-url', update_url]
                with patch('sys.argv', argv), \
                        patch.dict('sys.modules', self._fake_test_modules()), \
                        patch.object(builder, '__file__', str(root / 'scripts/release/build_hub_release.py')), \
                        patch.object(builder.subprocess, 'check_output',
                                     side_effect=lambda args, **kw: (
                                         json.dumps({'GOCACHE': '/c', 'GOMODCACHE': '/m', 'GOPATH': '/g', 'GOFLAGS': ''}).encode()
                                         if args[:2] == ['go', 'env']
                                         else ('example/server/internal/kb\n' if args[:2] == ['go', 'list']
                                               else ('a' * 40 if args[1] == 'rev-parse' else b''))
                                     )), \
                        patch.object(builder.shutil, 'copytree'), \
                        patch.object(builder, 'run_together', lambda *a, **kw: None), \
                        patch.object(builder, 'package_release', return_value={
                            'version': 'master-' + 'a' * 12 + '-202611070001',
                            'build': 202611070001, 'commit': 'a' * 40, 'files': {'linux-amd64': {}},
                        }), \
                        patch.object(builder, 'run', side_effect=lambda args, cwd, env=None: calls.append(args)):
                    with self.assertRaises((ValueError, RuntimeError, SystemExit)):
                        builder.main()
                self.assertEqual(calls, [])

    def test_validate_inputs_accepts_the_update_urls_the_hub_accepts(self):
        # The hub's parseUpdateURL takes https://, and file:/// for a private source (docs/operations/hub-update.md);
        # hub_release.py passes its configured update_url through unchanged (#24960).
        for update_url in ('https://example.invalid/dl', 'http://127.0.0.1:8080/dl',
                           'file:///srv/releases/hub', 'file:///srv/releases/hub/'):
            with self.subTest(update_url=update_url):
                builder.validate_inputs('202611070001', update_url)

    def test_webdist_cleanup_unlinks_symlink_to_directory_without_deleting_target(self):
        with tempfile.TemporaryDirectory() as ext_dir, tempfile.TemporaryDirectory() as repo_dir:
            outside = Path(ext_dir) / 'target_dir'
            outside.mkdir()
            kept = outside / 'keep.txt'
            kept.write_text('do-not-delete')

            root = Path(repo_dir)
            webdist = root / 'server/internal/hub/webdist'
            webdist.mkdir(parents=True)
            (webdist / 'README.md').write_text('fixture')
            (root / 'server/build-tags.txt').write_text('public\n')

            def fake_copytree(src, dst, dirs_exist_ok=False):
                (Path(dst) / 'index.html').write_text('built')
                (Path(dst) / 'assets').mkdir(exist_ok=True)
                (Path(dst) / 'linked_dir').symlink_to(outside, target_is_directory=True)

            with patch('sys.argv', ['builder', '--out', str(root / 'out'),
                                    '--build', '202611070001', '--update-url', 'https://example.invalid/dl']), \
                    patch.dict('sys.modules', self._fake_test_modules()), \
                    patch.object(builder, '__file__', str(root / 'scripts/release/build_hub_release.py')), \
                    patch.object(builder.shutil, 'copytree', side_effect=fake_copytree), \
                    patch.object(builder.subprocess, 'check_output',
                                 side_effect=lambda args, **kw: (
                                     json.dumps({'GOCACHE': '/c', 'GOMODCACHE': '/m', 'GOPATH': '/g', 'GOFLAGS': ''}).encode()
                                     if args[:2] == ['go', 'env']
                                     else ('example/server/internal/kb\n' if args[:2] == ['go', 'list']
                                           else ('a' * 40 if args[1] == 'rev-parse' else b''))
                                 )), \
                    patch.object(builder, 'run', lambda *a, **kw: None), \
                    patch.object(builder, 'run_together', lambda *a, **kw: None), \
                    patch.object(builder, 'package_release', return_value={
                        'version': 'master-' + 'a' * 12 + '-202611070001',
                        'build': 202611070001, 'commit': 'a' * 40, 'files': {'linux-amd64': {}},
                    }):
                builder.main()
            self.assertEqual([p.name for p in webdist.iterdir()], ['README.md'])
            self.assertTrue(kept.exists())

    def test_python_suite_discovery_skips_non_unittest_cli_scripts(self):
        with tempfile.TemporaryDirectory() as repo_dir:
            root = Path(repo_dir)
            webdist = root / 'server/internal/hub/webdist'
            webdist.mkdir(parents=True)
            (webdist / 'README.md').write_text('fixture')
            (root / 'server/build-tags.txt').write_text('public\n')
            (root / 'scripts/test').mkdir(parents=True)
            (root / 'scripts/test/test_real_suite.py').write_text(
                'import unittest\nclass Sample(unittest.TestCase):\n    pass\n', encoding='utf-8')
            (root / 'scripts/test/test_cli_verifier.py').write_text(
                '#!/usr/bin/env python3\nimport argparse\n', encoding='utf-8')
            (root / 'scripts/node_modules').mkdir(parents=True)
            (root / 'scripts/node_modules/test_ignored.py').write_text(
                'import unittest\n', encoding='utf-8')

            calls = []
            with patch('sys.argv', ['builder', '--out', str(root / 'out'),
                                    '--build', '202611070001', '--update-url', 'https://example.invalid/dl']), \
                    patch.dict('sys.modules', self._fake_test_modules()), \
                    patch.object(builder, '__file__', str(root / 'scripts/release/build_hub_release.py')), \
                    patch.object(builder.shutil, 'copytree'), \
                    patch.object(builder.subprocess, 'check_output',
                                 side_effect=lambda args, **kw: (
                                     json.dumps({'GOCACHE': '/c', 'GOMODCACHE': '/m', 'GOPATH': '/g', 'GOFLAGS': ''}).encode()
                                     if args[:2] == ['go', 'env']
                                     else ('example/server/internal/kb\n' if args[:2] == ['go', 'list']
                                           else ('a' * 40 if args[1] == 'rev-parse' else b''))
                                 )), \
                    patch.object(builder, 'run', side_effect=lambda args, cwd, env=None: calls.append(args)), \
                    patch.object(builder, 'run_together', lambda *a, **kw: None), \
                    patch.object(builder, 'package_release', return_value={
                        'version': 'master-' + 'a' * 12 + '-202611070001',
                        'build': 202611070001, 'commit': 'a' * 40, 'files': {'linux-amd64': {}},
                    }):
                builder.main()

            unittest_stems = [args[-1] for args in calls if '-m' in args and 'unittest' in args]
            self.assertEqual(unittest_stems, ['test_real_suite'])

    def test_write_json_fsyncs_replaces_atomically_and_cleans_temp_on_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory)
            target = out / 'latest.json'
            target.write_text('{"build": 1}\n', encoding='utf-8')

            with patch.object(builder.os, 'replace', side_effect=OSError('simulated replace failure')):
                with self.assertRaises(OSError):
                    builder.write_json(target, {'build': 2})
            self.assertEqual(json.loads(target.read_text(encoding='utf-8')), {'build': 1})
            self.assertEqual([p.name for p in out.iterdir()], ['latest.json'])

            fsync_calls = []
            real_fsync = builder.os.fsync

            def record_fsync(fd):
                fsync_calls.append(fd)
                return real_fsync(fd)

            with patch.object(builder.os, 'fsync', side_effect=record_fsync):
                builder.write_json(target, {'build': 2})
            self.assertEqual(len(fsync_calls), 1)
            self.assertEqual(json.loads(target.read_text(encoding='utf-8')), {'build': 2})
            self.assertEqual([p.name for p in out.iterdir()], ['latest.json'])


if __name__ == '__main__':
    unittest.main()
