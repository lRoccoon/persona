#!/usr/bin/env python3
"""Validate a committed checkout and build a Hub release with optional matching node platforms."""
import argparse
import gzip
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
from urllib.parse import urlsplit

from node_artifacts import node_files

# Release checks run per release, not in every `go test ./...` (the releasecheck build tag): TestDistBudget bounds the
# runtime packages the programs embed (server/internal/runtimepkg/dist_budget_test.go; publish.sh runs it too).
RELEASE_CHECKS = ['go', 'test', '-tags', 'releasecheck', '-count=1', '-run', '^TestDistBudget$', '-v',
                  './internal/runtimepkg']


def run(args, cwd, env=None):
    print('+', ' '.join(map(str, args)), flush=True)
    subprocess.run(args, cwd=cwd, env=env, check=True)


def run_together(commands, cwd, env=None):
    """Start every command at once and wait for all of them; fail with the first that failed."""
    for args in commands:
        print('+', ' '.join(map(str, args)), flush=True)
    processes = []
    try:
        for args in commands:
            processes.append((args, subprocess.Popen(args, cwd=cwd, env=env)))
        failed = [(args, process.wait()) for args, process in processes]
    finally:
        alive = [process for _, process in processes if process.poll() is None]
        for process in alive:
            process.terminate()
        for process in alive:
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
    for args, status in failed:
        if status:
            raise subprocess.CalledProcessError(status, args)


def package_release(binary, bin_dir, out, platforms, version, build, sha, root, *, publish_nodes=False):
    # A retry may leave old content-addressed files in out; only this build's
    # canonical platform names belong in the manifest generator input.
    with tempfile.TemporaryDirectory(prefix='.packages-', dir=out) as directory:
        packages = Path(directory)
        programs = ('personad', 'persona-node') if publish_nodes else ('personad',)
        for program in programs:
            for platform in platforms:
                name = f'{program}-{platform}'
                with (bin_dir / name).open('rb') as src, gzip.open(packages / (name + '.gz'), 'wb') as dest:
                    shutil.copyfileobj(src, dest)
        run([str(binary), 'release', 'manifest', '--dir', str(packages), '--version', version,
             '--build', build, '--commit', sha, '--out', str(packages / 'manifest.json')], root)
        manifest = json.loads((packages / 'manifest.json').read_text())
        for program, platform, artifact in node_files(manifest):
            name = f'{program}-{platform}-{artifact["sha256"]}.gz'
            os.replace(packages / artifact['name'], out / name)
            artifact['name'] = name
        return manifest


def build_tags(root):
    """The -tags value every program is built with: server/build-tags.txt (server/internal/buildtags)."""
    tags = (root / 'server/build-tags.txt').read_text().strip()
    if not tags or not re.fullmatch(r'[A-Za-z0-9_.,-]+', tags):
        raise ValueError('Invalid build tags in server/build-tags.txt')
    return tags


def validate_inputs(build, update_url):
    if not isinstance(build, str) or not re.fullmatch(r'[0-9]{12}', build):
        raise ValueError('--build must be a 12-digit build number')
    if (not isinstance(update_url, str) or not update_url
            or any(ch.isspace() or ord(ch) < 0x20 or ord(ch) == 0x7F or ch in ('"', "'") for ch in update_url)):
        raise ValueError('--update-url must be a URL without whitespace or quotes')
    parsed = urlsplit(update_url)
    if parsed.scheme == 'file':
        # A private source, as the hub's parseUpdateURL takes it (docs/operations/hub-update.md): an absolute
        # directory, with no host, query or fragment.
        if parsed.netloc or not parsed.path.startswith('/') or '?' in update_url or '#' in update_url:
            raise ValueError('--update-url must name an absolute directory as file:///<directory>')
        return
    if parsed.scheme not in ('http', 'https') or not parsed.netloc:
        raise ValueError('--update-url must use https:// or http:// with a host, or file:/// with an absolute directory')


def is_unittest_suite(path):
    """True for scripts/**/test_*.py files that define unittest suites, matching scripts/ci/python-tests.py."""
    return 'unittest' in path.read_text(encoding='utf-8', errors='replace')


def write_json(path, value):
    path = Path(path)
    payload = json.dumps(value, indent=2) + '\n'
    fd, name = tempfile.mkstemp(prefix='.' + path.name + '.', suffix='.tmp', dir=path.parent)
    temporary = Path(name)
    try:
        with os.fdopen(fd, 'w', encoding='utf-8') as handle:
            fd = None
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temporary, path)
    finally:
        if fd is not None:
            os.close(fd)
        temporary.unlink(missing_ok=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--build', required=True)
    parser.add_argument('--update-url', required=True)
    parser.add_argument('--publish-nodes', action='store_true')
    parser.add_argument('--publish-managers', action='store_true',
                        help='build matching manager platforms without publishing node packages')
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[2]
    validate_inputs(args.build, args.update_url)
    tags = build_tags(root)
    out = args.out.resolve()
    out.mkdir(parents=True, exist_ok=True)
    sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=root, text=True).strip()
    if subprocess.check_output(['git', 'status', '--porcelain', '--untracked-files=no'], cwd=root).strip():
        raise RuntimeError('Only committed source may be released')
    run(['python3', 'scripts/privacy_check.py'], root)
    run(['go', 'mod', 'verify'], root / 'server')
    run(['go', 'vet', './...'], root / 'server')
    # Before the tests: the runtime packages are git-ignored build output in this reused checkout, and tests read what
    # is embedded (internal/claudeplugin). Generated only after a passing run, a stale package failed every later one.
    run(['go', 'generate', './internal/runtimepkg'], root / 'server')
    sys.path.insert(0, str(root / 'scripts/test'))
    from server_test_env import clean_environment, with_trimpath
    test_env = clean_environment(os.environ)
    caches = json.loads(subprocess.check_output(
        ['go', 'env', '-json', 'GOCACHE', 'GOMODCACHE', 'GOPATH', 'GOFLAGS'], cwd=root / 'server'))
    goflags = caches.pop('GOFLAGS', '') or ''
    test_env.update(caches)
    test_env['GOFLAGS'] = with_trimpath(goflags)
    # The tests marked testkit.Slow skip in every other run and run here, per release (docs/operations/testing.md
    # "Slow server tests").
    test_env['PERSONA_SLOW_TESTS'] = '1'
    with tempfile.TemporaryDirectory(prefix='hub-release-tests-') as home:
        test_env.update(HOME=home, ZDOTDIR=home)
        # internal/node's and internal/assistant's serial runs outgrew Go's ten-minute -timeout: they run in
        # partitions beside the other packages, split exactly as CI's shards split them (scripts/test/go_partitions.py).
        import go_partitions
        others, parts = go_partitions.split(subprocess.check_output(['go', 'list', './...'], cwd=root / 'server',
                                                                    env=test_env, text=True).split())
        run_together([['go', 'test', '-count=1', *others]] +
                     [['go', 'test', '-count=1', '-run', pattern, package] for package in parts
                      for pattern in go_partitions.list_patterns(root / 'server', package, test_env)],
                     root / 'server', test_env)
        run(['go', 'test', '-race', '-count=1', './internal/hubedge', './internal/update',
             './internal/devices'], root / 'server', test_env)
        run(RELEASE_CHECKS, root / 'server', test_env)
    for suite in sorted((root / 'scripts').rglob('test_*.py')):
        if 'node_modules' not in suite.parts and is_unittest_suite(suite):
            run([sys.executable, '-B', '-m', 'unittest', '-v', suite.stem], suite.parent)
    run(['npm', 'test'], root / 'integrations/runtime-sdk')
    run(['npm', 'ci', '--no-audit', '--no-fund', '--registry', os.environ.get('PERSONA_NPM_REGISTRY', 'https://registry.npmjs.org/')], root / 'web')
    run(['npm', 'run', 'typecheck'], root / 'web')
    # Vitest starts a jsdom worker per core, and every worker's imports go through the one Vite process: on a
    # 64-core release machine, lazy chunks and 5-second tests time out at random. Eight workers pass every time,
    # in about three minutes.
    run(['npm', 'run', 'test', '--', f'--maxWorkers={min(8, os.cpu_count() or 1)}'], root / 'web')
    run(['npm', 'run', 'build'], root / 'web')
    version = f'master-{sha[:12]}-{args.build}'
    webdist = root / 'server/internal/hub/webdist'
    try:
        shutil.copytree(root / 'web/dist', webdist, dirs_exist_ok=True)
        # The binaries' privacy scan reads printable strings, which gzip hides: scan the web client as built, then
        # keep its hashed assets gzipped as the hub sends them (docs/web/web.md "Precompressed assets").
        run(['python3', 'scripts/release/check_bundle_privacy.py', '--whole-short', str(webdist)], root)
        run(['go', 'run', './internal/webasset/precompress', 'internal/hub/webdist'], root / 'server')
        flags = (f'-s -w -X main.version={version} -X main.channel=release '
                 f'-X main.build={args.build} -X main.commit={sha} -X main.updateURL={args.update_url}')
        bin_dir = out / 'bin'
        bin_dir.mkdir(exist_ok=True)
        binary = bin_dir / 'personad-linux-amd64'
        platforms = ['linux-amd64']
        if args.publish_nodes or args.publish_managers:
            platforms.append('darwin-arm64')
        programs = ('personad', 'persona-node') if args.publish_nodes else ('personad',)
        for program in programs:
            for platform in platforms:
                system, arch = platform.split('-')
                env = dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED='0')
                run(['go', 'build', '-tags', tags, '-trimpath', '-ldflags', flags,
                     '-o', str(bin_dir / f'{program}-{platform}'), f'./cmd/{program}'], root / 'server', env)
        run(['python3', 'scripts/release/check_bundle_privacy.py', '--whole-short', str(bin_dir)], root)
        manifest = package_release(binary, bin_dir, out, platforms, version, args.build, sha, root,
                                   publish_nodes=args.publish_nodes)
        if args.publish_nodes:
            write_json(out / 'node-manifest.json', manifest)
            # Only the node publisher uploads these archives. Keep Hub and Manager manifests scoped to their files.
            manifest.pop('nodes', None)
        if args.publish_managers:
            write_json(out / 'manager-manifest.json', manifest)
        manifest['files'] = {'linux-amd64': manifest['files']['linux-amd64']}
        write_json(out / 'latest.json', manifest)
    finally:
        if webdist.exists():
            for child in webdist.iterdir():
                if child.name != 'README.md':
                    if child.is_symlink() or not child.is_dir():
                        child.unlink()
                    else:
                        shutil.rmtree(child)


if __name__ == '__main__':
    main()
