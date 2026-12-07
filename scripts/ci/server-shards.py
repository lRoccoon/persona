#!/usr/bin/env python3
import argparse
import concurrent.futures
import collections
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/test"))
import go_partitions  # noqa: E402  (the partitioned packages' split, shared with the release build)
SHARDS = ("node", "managers", "other")
# scripts/ci/affected.sh: the packages a change affects (--packages-file), not a fixed shard.
AFFECTED = "affected"

# Every subprocess this shard starts runs in its own process group (POSIX: start_new_session makes the child a
# session leader whose PGID is its PID), so the whole descendant tree (server_test_env.py -> go test -> compile/link
# workers) can be reaped together on timeout or interruption. The grace period lets a group exit after SIGTERM before
# the SIGKILL backstop. It is longer than server_test_env's own 5s forwarding grace: when the direct child is the
# wrapper, its signal handler first reaps the go group, so the outer wait must outlast that inner sequence.
GROUP_TERM_GRACE_SECONDS = 10.0
# Poll interval while waiting for a process group to empty, and the bounded confirmation wait after SIGKILL (a
# process stuck in uninterruptible IO may take a moment to die even after SIGKILL).
GROUP_POLL_INTERVAL = 0.1
GROUP_KILL_CONFIRM_SECONDS = 5.0
# The conventional timeout exit status: run_grouped returns it after the group has been reaped.
GROUP_TIMEOUT_EXIT = 124
# The warm pre-compile covers only the non-partitioned ("rest") packages; the partitioned giant packages are warmed
# by their own concurrent `go test -list` calls. The defaults grew with the package tree (the managers shard held 169
# packages on 2026-12-07: 166 rest plus internal/assistant, internal/hub and internal/modules/voice), and both budgets
# are overridable with validated positive-integer environment variables for slower gate runners.
DEFAULT_WARM_TIMEOUT_SECONDS = 1200
DEFAULT_LISTING_TIMEOUT_SECONDS = 900
WARM_TIMEOUT_ENV = "PERSONA_SERVER_WARM_TIMEOUT_SECONDS"
LISTING_TIMEOUT_ENV = "PERSONA_SERVER_LISTING_TIMEOUT_SECONDS"


def positive_timeout_seconds(env_name, default):
    """Read a positive-integer seconds override from the environment. An empty value keeps the default; a bad value
    raises instead of silently shrinking or disabling the bound."""
    raw = os.environ.get(env_name)
    if raw is None or not raw.strip():
        return default
    try:
        value = int(raw.strip())
    except ValueError:
        raise ValueError(f"{env_name} must be a positive integer number of seconds, got {raw!r}") from None
    if value <= 0:
        raise ValueError(f"{env_name} must be a positive integer number of seconds, got {raw!r}")
    return value


def warm_timeout_seconds():
    return positive_timeout_seconds(WARM_TIMEOUT_ENV, DEFAULT_WARM_TIMEOUT_SECONDS)


def listing_timeout_seconds():
    return positive_timeout_seconds(LISTING_TIMEOUT_ENV, DEFAULT_LISTING_TIMEOUT_SECONDS)


# Import-time values kept as module constants for callers and tests that read them directly; the helpers re-read the
# environment on every call so an override (and a test patch) takes effect without reloading the module.
WARM_TIMEOUT_SECONDS = warm_timeout_seconds()
LISTING_TIMEOUT_SECONDS = listing_timeout_seconds()

# Timeout diagnostics keep only the last lines of a phase's output (the package being compiled or listed is usually
# the last thing printed) and cap the total so a noisy build cannot flood the lane log. Output is redacted first:
# gate checkouts live under per-user home directories and subprocess output can carry paths or credential-shaped text.
DIAG_TAIL_MAX_LINES = 40
DIAG_TAIL_MAX_CHARS = 4000
_DIAG_HOME_PATH = re.compile(r"(?i)(/home/|/Users/)[^/\s\"'<>]+")
_DIAG_SECRET = re.compile(
    r"(?i)((?:token|password|passwd|secret|api[_\-]?key|authorization)(?:[\"']?\s*[:=]\s*))[^\s,;\"']+")


def redact_diagnostic(text):
    """Replace the user segment of home-directory paths and credential-shaped values in subprocess output."""
    text = _DIAG_HOME_PATH.sub(lambda match: match.group(1) + "<user>", text)
    text = _DIAG_SECRET.sub(r"\1<redacted>", text)
    return text


def diagnostic_tail(text, max_lines=DIAG_TAIL_MAX_LINES, max_chars=DIAG_TAIL_MAX_CHARS):
    """The bounded, redacted tail of captured phase output for a timeout report."""
    lines = [line.rstrip() for line in (text or "").splitlines() if line.strip()]
    tail = redact_diagnostic("\n".join(lines[-max_lines:]))
    if len(tail) > max_chars:
        tail = "…[earlier output truncated]…\n" + tail[-max_chars:]
    return tail


def _listing_package(command):
    """The package argument of a `go test -list ... <package>` command (its last non-flag argument), so a listing
    timeout diagnostic can name the stuck partitioned package."""
    if command and isinstance(command[-1], str) and not command[-1].startswith("-"):
        return command[-1]
    return None

# Every live process started through spawn_group, so a top-level SIGTERM/SIGINT (for example the outer lane
# timeout signaling this shard's own group) can reap all child groups before the shard dies.
ACTIVE_GROUPS = set()
ACTIVE_GROUPS_LOCK = threading.Lock()
# Re-entry guard for the process signal handler (a second signal must not run the reap sequence twice).
_SIGNAL_REAP_IN_PROGRESS = False


def spawn_group(command, *, cwd=None, stdout=None, stderr=None, stdin=None, env=None, **popen_kwargs):
    """Start command in a dedicated process group on POSIX (start_new_session=True).

    Descendants inherit the group unless they create their own session, which is what lets reap_group collect the
    Go toolchain tree instead of killing only the direct child. The process is tracked in ACTIVE_GROUPS until
    reap_group collects it.
    """
    kwargs = {"cwd": cwd, "stdout": stdout, "stderr": stderr, "stdin": stdin, "env": env}
    kwargs.update(popen_kwargs)
    if os.name == "posix":
        kwargs["start_new_session"] = True
    process = subprocess.Popen(command, **kwargs)
    with ACTIVE_GROUPS_LOCK:
        ACTIVE_GROUPS.add(process)
    return process


def _unregister_process(process):
    """Remove a process from ACTIVE_GROUPS without blocking on the lock.

    A signal handler can interrupt the main thread while it already owns ACTIVE_GROUPS_LOCK (a plain Lock is not
    reentrant), so the discard must never block; a single set.discard under the GIL is atomic enough.
    """
    if ACTIVE_GROUPS_LOCK.acquire(blocking=False):
        try:
            ACTIVE_GROUPS.discard(process)
        finally:
            ACTIVE_GROUPS_LOCK.release()
    else:
        ACTIVE_GROUPS.discard(process)


def group_has_members(pgid):
    """True if the POSIX process group still has any member (signal 0 probe)."""
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        # The group exists but this process may not signal it; for our own children this does not happen.
        return True
    return True


def _wait_group_empty(process, pgid, deadline):
    """Reap the direct child and poll the whole group until it is empty or deadline passes.

    The direct child can exit before its descendants (a `go` driver dying while a compile worker ignores SIGTERM),
    so process.wait() alone is insufficient: the killpg(0) probe tracks every member of the group.
    """
    while time.monotonic() < deadline:
        try:
            process.wait(timeout=GROUP_POLL_INTERVAL)
        except subprocess.TimeoutExpired:
            pass
        if not group_has_members(pgid):
            try:
                process.wait(timeout=0)
            except subprocess.TimeoutExpired:
                pass
            return True
        time.sleep(GROUP_POLL_INTERVAL)
    return not group_has_members(pgid)


def reap_group(process, grace=GROUP_TERM_GRACE_SECONDS):
    """Terminate a process started by spawn_group together with its whole group.

    POSIX: SIGTERM the group, then wait until EVERY group member is gone up to grace (not just the direct child);
    if members remain, SIGKILL the group and poll until the group is confirmed empty. Non-POSIX hosts degrade to
    terminate()/kill() on the direct child. Returns the direct child exit code and is safe to call on an
    already-reaped process.
    """
    try:
        if process.poll() is not None:
            return process.returncode
        if os.name == "posix":
            pgid = process.pid  # start_new_session makes the direct child the group leader with PGID == PID
            try:
                os.killpg(pgid, signal.SIGTERM)
            except ProcessLookupError:
                pass
            if not _wait_group_empty(process, pgid, time.monotonic() + grace):
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                _wait_group_empty(process, pgid, time.monotonic() + GROUP_KILL_CONFIRM_SECONDS)
            try:
                process.wait()
            except subprocess.TimeoutExpired:
                pass
            return process.returncode
        process.terminate()
        try:
            return process.wait(timeout=grace)
        except subprocess.TimeoutExpired:
            process.kill()
            return process.wait()
    finally:
        _unregister_process(process)


def _snapshot_active_groups(signal_context=False):
    """Snapshot tracked processes. In a signal handler never block on ACTIVE_GROUPS_LOCK: the interrupted main
    thread may already hold the non-reentrant lock, and a blocking acquire would deadlock the handler."""
    if not signal_context:
        with ACTIVE_GROUPS_LOCK:
            return list(ACTIVE_GROUPS)
    if ACTIVE_GROUPS_LOCK.acquire(blocking=False):
        try:
            return list(ACTIVE_GROUPS)
        finally:
            ACTIVE_GROUPS_LOCK.release()
    for _ in range(8):
        try:
            return list(ACTIVE_GROUPS)
        except RuntimeError:
            # A worker thread mutated the set during the unlocked copy; retry.
            time.sleep(GROUP_POLL_INTERVAL)
    return []


def reap_all_active_groups(signal_context=False):
    """Reap every tracked group (used by the top-level termination signal handler and tests)."""
    for process in _snapshot_active_groups(signal_context=signal_context):
        try:
            reap_group(process)
        except (OSError, subprocess.SubprocessError):
            pass


def handle_termination_signal(signum, frame):
    """SIGTERM/SIGINT handler for the shard process itself: reap all live child groups, then die by the default
    disposition so the caller (the lane wrapper or a terminal) sees the conventional signal exit."""
    global _SIGNAL_REAP_IN_PROGRESS
    if _SIGNAL_REAP_IN_PROGRESS:
        return
    _SIGNAL_REAP_IN_PROGRESS = True
    try:
        reap_all_active_groups(signal_context=True)
    finally:
        signal.signal(signum, signal.SIG_DFL)
        os.kill(os.getpid(), signum)


def run_grouped(command, *, label="command", timeout=None, cwd=None, stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL, env=None, grace=GROUP_TERM_GRACE_SECONDS):
    """Run command in its own group; on timeout reap the entire group and return GROUP_TIMEOUT_EXIT.

    This replaces subprocess.run(..., timeout=...): that path SIGKILLs only the direct child, which left the wrapper's
    go/compile descendants reparented to init and still consuming memory and the temporary sandbox. Here the timeout
    path reaps the group (SIGTERM, grace, SIGKILL, confirmed empty) and prints one concise diagnostic. The finally
    reaps/unregisters on every exit path, including a BaseException interrupt and normal completion.
    """
    process = spawn_group(command, cwd=cwd, stdout=stdout, stderr=stderr, env=env)
    try:
        try:
            return process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            reap_group(process, grace=grace)
            print(f"server-shards: {label} timed out after {timeout}s; its process group was reaped",
                  file=sys.stderr, flush=True)
            return GROUP_TIMEOUT_EXIT
    finally:
        reap_group(process, grace=grace)


def capture_grouped(command, *, timeout=None, cwd=None, env=None, label="command",
                    grace=GROUP_TERM_GRACE_SECONDS):
    """A check_output(text=True)-style capture whose group is fully reaped on timeout.

    Returns the stdout text. A non-zero exit raises subprocess.CalledProcessError like check_output; a timeout reaps
    the group first and then raises subprocess.TimeoutExpired with the partial stdout attached as ``output`` so the
    caller can print a bounded tail (the listing's stderr stays inherited and streams to the lane log). A reader thread
    drains the stdout pipe so a verbose child cannot block on a full pipe while the wait runs. The finally reaps and
    unregisters on every exit path, including a BaseException interrupt.
    """
    process = spawn_group(command, cwd=cwd, stdout=subprocess.PIPE, stderr=None, env=env)
    chunks = []

    def drain_stdout():
        while True:
            chunk = process.stdout.read(65536)
            if not chunk:
                break
            chunks.append(chunk)

    reader = threading.Thread(target=drain_stdout, daemon=True)
    reader.start()
    try:
        try:
            process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            reap_group(process, grace=grace)
            reader.join(timeout=5.0)
            partial = b"".join(chunks).decode("utf-8", errors="replace")
            raise subprocess.TimeoutExpired(command, timeout, output=partial) from None
        reader.join(timeout=5.0)
        text = b"".join(chunks).decode("utf-8", errors="replace")
        if process.returncode != 0:
            raise subprocess.CalledProcessError(process.returncode, command, output=text)
        return text
    finally:
        reap_group(process, grace=grace)
        if process.stdout is not None:
            try:
                process.stdout.close()
            except OSError:
                pass


def shard_for(package):
    # modules/voice: the voice module (#13431), in the managers shard as internal/voice was.
    for name in ("node", "hub", "voice", "modules/voice", "assistant"):
        suffix = "/internal/" + name
        if package.endswith(suffix) or suffix + "/" in package:
            return "node" if name == "node" else "managers"
    return "other"


def select_packages(packages, shard):
    if shard not in SHARDS:
        raise ValueError(f"Unknown server shard: {shard}")
    return [package for package in packages if shard_for(package) == shard]


def server_test_env(database_file):
    """The server_test_env.py wrapper shared by partition listing and partition go test runs so both use the exact
    same cleaned environment and GOFLAGS (including -trimpath) and share GOCACHE (#14633)."""
    return [sys.executable, str(ROOT / "scripts/test/server_test_env.py"), "--database-file", database_file, "--"]


def list_patterns(package, database_file, race=False):
    """List one partitioned package's tests through server_test_env.py so GOCACHE is warmed with the matching build
    action ID before the shard fans out its partition workers. The listing runs through capture_grouped so a timeout
    reaps the wrapper and its go/compile tree instead of killing only the direct child."""
    flags = ("-race",) if race else ()
    prefix = server_test_env(database_file)

    def run_listing(command, cwd, env):
        return capture_grouped(command, timeout=listing_timeout_seconds(), cwd=cwd, env=env,
                               label=f"list tests of {package}")

    return go_partitions.list_patterns(ROOT / "server", package, prefix=prefix, flags=flags,
                                       run_listing=run_listing)


def warm_packages(packages, shard, database_file, race=False, timeout=None):
    """Pre-compile a large non-partitioned package set with go test -list ^$ through server_test_env.py so
    cold-GOCACHE runs do not duplicate dependency builds or thrash parallel compilers across concurrent rest batches.

    Only the non-partitioned ("rest") packages belong here: the partitioned giant packages are compiled by the
    concurrent list_patterns calls in run_main with the same wrapper and flags, so warming them here too compiled each
    giant test binary twice in the same phase and could exhaust the warm budget before the shard's test segment.

    The command runs in its own process group with combined output captured to a temporary file; on timeout
    run_grouped reaps the whole group (the wrapper forwards termination to its own go group, and this outer reap is
    the backstop) and returns GROUP_TIMEOUT_EXIT, after which the last redacted output lines are printed to show the
    package that was stuck. A normal non-zero exit is returned to the caller and stays non-fatal here, matching the
    previous check=False behavior: the later listing/run steps report build errors.
    """
    if timeout is None:
        timeout = warm_timeout_seconds()
    workers = {"node": 1, "managers": 3, "other": 4, AFFECTED: 3}[shard]
    race_flags = ["-race"] if race else []
    command = server_test_env(database_file) + [
        "go", "test", *race_flags, "-p", str(workers), "-list", "^$", *packages]
    with tempfile.TemporaryFile(prefix="persona-warm-") as warm_log:
        status = run_grouped(command, label="warm-packages go test -list", timeout=timeout,
                             cwd=ROOT / "server", stdout=warm_log, stderr=subprocess.STDOUT)
        if status == GROUP_TIMEOUT_EXIT:
            warm_log.seek(0)
            tail = diagnostic_tail(warm_log.read().decode("utf-8", errors="replace"))
            if tail:
                print(f"server-shards: last output of the warm package compile after {timeout}s "
                      f"(redacted, bounded):\n{tail}", file=sys.stderr, flush=True)
    return status


def go_test(shard, database_file, race=False):
    """The go test command line a shard's processes start with, before their packages."""
    workers = {"node": 1, "managers": 3, "other": 4, AFFECTED: 3}[shard]
    command = [sys.executable, str(ROOT / "scripts/test/server_test_env.py"), "--database-file", database_file,
               "--", "go", "test", "-json", "-p", str(workers), "-count=1", "-timeout=10m"]
    if race:
        command.append("-race")
    return command


REST_BATCHES = 4
REST_BATCH_MIN = 24


def rest_batches(packages):
    """Split a large non-partitioned package list round-robin so slow rest packages run across concurrent go test
    processes instead of serializing behind one -p queue."""
    if not packages:
        return []
    if len(packages) < REST_BATCH_MIN:
        return [packages]
    return [packages[i::REST_BATCHES] for i in range(REST_BATCHES)]


def commands(packages, shard, database_file, partitions=None, race=False):
    """The go test processes a shard runs at once: one or more batches for its other packages, and one more per
    partition of each partitioned package it has (go_partitions: internal/node in the node shard, internal/assistant
    and internal/hub in the managers shard, internal/devices, internal/extmgr and internal/db in the other shard; the
    same split as the release build). partitions maps such a package to its -run patterns. Each process keeps -p and
    -timeout."""
    prefix = go_test(shard, database_file, race=race)
    rest, parts = go_partitions.split(packages)
    if not parts:
        return [prefix + batch for batch in rest_batches(packages)]
    partitions = partitions or {}
    for package in parts:
        if not partitions.get(package):
            raise ValueError(f"{package} needs its partitions")
    return [prefix + batch for batch in rest_batches(rest)] + [
        prefix + ["-run", pattern, package]
        for package in parts for pattern in partitions[package]
    ]


class Results:
    """What a shard's go test -json events add up to: the slowest tests, and each failed test with the first lines it
    printed. Among thousands of passing tests' output a failure is easy to lose, all the more in a report that keeps
    only its head and tail (the PR watcher's), so the shard repeats the failures last."""

    PACKAGE_LINES = 20  # a package that fails outside its tests (build, panic, timeout): its last lines

    def __init__(self):
        self.slow, self.failed, self.output, self.package_output, self.build_output = [], [], {}, {}, {}

    def take(self, event, process=0):
        """Record one event of a go test process (a shard runs a partitioned package in several); return the text to
        print, if it has any."""
        package, test, action = event.get("Package", ""), event.get("Test"), event.get("Action")
        if action == "build-output":
            # Since Go 1.24 a package that does not compile (or fails go test's vet) reports its errors only as
            # build-output events. Dropping them made such a shard exit in seconds with no error text.
            text = event.get("Output", "")
            self.build_output.setdefault(event.get("ImportPath", ""), []).append(text)
            return text
        if action == "output":
            text = event.get("Output", "")
            if test:
                self.output.setdefault((process, package, test), []).append(text)
            else:
                lines = self.package_output.setdefault((process, package), collections.deque(maxlen=self.PACKAGE_LINES))
                lines.append(text)
            return text
        if action in ("pass", "fail", "skip") and test:
            printed = self.output.pop((process, package, test), [])
            if action != "skip":
                self.slow.append((event.get("Elapsed", 0), package, test))
            if action == "fail":
                self.failed.append((package, test, event.get("Elapsed", 0), printed))
        elif action == "fail":
            # A panic or timeout ends the package inside the tests still running, which never end on their own.
            for name in [name for name in self.output if name[:2] == (process, package)]:
                self.failed.append((package, name[2], None, self.output.pop(name)))
            lines = list(self.package_output.get((process, package), ()))
            if event.get("FailedBuild"):
                # The package's fail event names the build that failed; its errors are that build's output.
                lines = self.build_output.pop(event["FailedBuild"], [])[-self.PACKAGE_LINES:] + lines
            self.failed.append((package, None, event.get("Elapsed", 0), lines))
        return None

    def failures(self, tests=5, lines=5, width=300):
        """Each failed test and the first lines it printed (from its panic, if it has one); a parent failed only by
        its subtests is left out, and a package that failed outside its tests shows its last lines."""
        names = {(package, test) for package, test, _, _ in self.failed if test}
        blocks = []
        for package, test, elapsed, printed in self.failed:
            own = [line.rstrip()[:width] for line in printed if line.strip()]
            if test is None:
                if any(name[0] == package for name in names):
                    continue
                blocks.append([f"--- FAIL: {package} ({elapsed:.2f}s), outside any test; its last output:"] + own[-lines:])
                continue
            own = [line for line in own if not line.lstrip().startswith(("=== ", "--- "))]
            if not own and any(name[0] == package and name[1].startswith(test + "/") for name in names):
                continue
            panic = next((i for i, line in enumerate(own) if line.startswith("panic: ")), 0)
            took = "did not finish" if elapsed is None else f"{elapsed:.2f}s"
            blocks.append([f"--- FAIL: {test} ({package}, {took})"] + own[panic:panic + lines])
        summary = [line for block in blocks[:tests] for line in block]
        if len(blocks) > tests:
            summary.append(f"... and {len(blocks) - tests} more failed")
        return summary

    def report(self, shard, packages, runs, status):
        lines = [f"Server shard {shard}: {packages} packages in {runs} go test processes; exit {status}",
                 "Slowest test events (parent/subtest durations may overlap):"]
        lines += [f"SLOW {elapsed:.3f}s {package} {test}" for elapsed, package, test in sorted(self.slow, reverse=True)[:20]]
        failed = self.failures()
        if failed:
            lines += ["Failed tests (repeated from above with their first lines):"] + failed
        return lines


def guard_lists(check_fast=ROOT / "scripts/test/check-fast.sh"):
    """check-fast's repo-wide guards (#12842): the packages that run whole and (packages, -run pattern) for the guard
    tests of the others. One list for both, read from check-fast.sh, which scripts/test/test_check_fast_guards.py
    keeps in step with the tests. Only read: nothing here runs check-fast or takes a heavy-build slot, so there is no
    PERSONA_HEAVY_SLOTS=0 to set."""
    text = check_fast.read_text()

    def array(name):
        body = re.search(name + r"=\(([^)]*)\)", text).group(1)
        return [word for word in body.split() if word.startswith("./")]
    pattern = "".join(re.findall(r"'([^']*)'", re.search(r"GO_GUARD_TESTS=((?:'[^']*'\\?\n?)+)", text).group(1)))
    return array("GO_GUARD_PKGS"), array("GO_GUARD_TEST_PKGS"), pattern


def affected_commands(packages, database_file, partitions, guards, race=False):
    """affected.sh's go test processes: the affected packages as commands() runs a shard, then the guard packages
    that are not among them, whole, and the guard tests of the guard test packages that are not."""
    runs = commands(packages, AFFECTED, database_file, partitions, race=race) if packages else []
    if guards:
        whole, tested, pattern = guard_lists()
        prefix = go_test(AFFECTED, database_file, race=race)
        listed = set(packages)
        module = "github.com/nwverse/persona/server/"
        whole = [p for p in whole if module + p[2:] not in listed]
        tested = [p for p in tested if module + p[2:] not in listed]
        runs += [prefix + whole] if whole else []
        runs += [prefix + ["-run", pattern] + tested] if tested else []
    return runs


def run_commands(runs, results, max_procs=0):
    """Execute go test command lines, streaming JSON events into results. max_procs=0 runs all commands at once; a
    positive value caps concurrent go test processes (useful for high-partition -race runs on shared hosts). Every
    worker is its own process group and every exit/error/interrupt path reaps the whole group."""
    if not runs:
        return 0
    lock = threading.Lock()
    active = set()

    def execute(item):
        index, command = item
        process = spawn_group(command, cwd=ROOT / "server", stdout=subprocess.PIPE, text=True)
        with lock:
            active.add(process)
        try:
            for line in process.stdout:
                try:
                    event = json.loads(line)
                except json.JSONDecodeError:
                    with lock:
                        print(line, end="", flush=True)
                    continue
                with lock:
                    text = results.take(event, index)
                    if text is not None:
                        print(text, end="", flush=True)
            return process.wait()
        finally:
            process.stdout.close()
            # reap_group is idempotent: on a normal exit it only unregisters the tracked process; on a still-live
            # worker it TERM/KILLs the whole group. This runs on every exit path, including a worker exception.
            reap_group(process)
            with lock:
                active.discard(process)

    workers = len(runs) if max_procs <= 0 else min(max_procs, len(runs))
    pool = concurrent.futures.ThreadPoolExecutor(max_workers=workers)
    try:
        try:
            codes = list(pool.map(execute, enumerate(runs)))
        except BaseException:
            # Ctrl-C or a worker failure must reap the still-running shard groups now; the pool's default shutdown
            # would wait on the workers while their go test trees keep running.
            with lock:
                remaining = list(active)
            for process in remaining:
                reap_group(process)
            pool.shutdown(wait=False, cancel_futures=True)
            raise
        pool.shutdown(wait=True)
        return next((code for code in codes if code), 0)
    finally:
        with lock:
            remaining = list(active)
        for process in remaining:
            reap_group(process)


def run_main():
    parser = argparse.ArgumentParser()
    parser.add_argument("shard", choices=SHARDS + (AFFECTED,))
    parser.add_argument("--database-file", required=True)
    parser.add_argument("--packages-file", help="affected: the import paths to test, one per line")
    parser.add_argument("--guards", action="store_true", help="affected: also run check-fast's repo-wide guards")
    parser.add_argument("--race", action="store_true",
                        help="run go test with -race on the command line (never via GOFLAGS) and auto-scale partitions")
    parser.add_argument("--max-procs", type=int, default=0,
                        help="cap concurrent go test processes (0: run all shard processes at once)")
    args = parser.parse_args()
    if args.max_procs < 0:
        parser.error("--max-procs must be >= 0")
    if args.shard == AFFECTED:
        if not args.packages_file:
            parser.error("affected needs --packages-file")
        packages = [line.strip() for line in Path(args.packages_file).read_text().splitlines() if line.strip()]
        if not packages and not args.guards:
            print("Server affected: no Go package to test", flush=True)
            return 0
    else:
        try:
            listed = capture_grouped(["go", "list", "./..."], timeout=120, cwd=ROOT / "server",
                                     label="go list server packages")
        except subprocess.TimeoutExpired:
            print("Server shard: `go list ./...` timed out and its process group was reaped.",
                  file=sys.stderr, flush=True)
            return GROUP_TIMEOUT_EXIT
        packages = select_packages(listed.splitlines(), args.shard)
    if not packages and args.shard != AFFECTED:
        parser.error(f"No packages in server shard {args.shard}")
    rest, listed = go_partitions.split(packages)
    if len(rest) >= REST_BATCH_MIN:
        # Warm only the non-partitioned packages. The partitioned giants are compiled by the concurrent listings
        # below with the same wrapper and flags; warming them here too was a second, contention-heavy compile of the
        # same test binaries that the old 600s warm budget could not cover for the managers shard.
        warm_status = warm_packages(rest, args.shard, args.database_file, race=args.race)
        if warm_status == GROUP_TIMEOUT_EXIT:
            print(f"Server shard {args.shard}: package warming timed out and its process group was reaped; "
                  "stopping before the shard workers.", file=sys.stderr, flush=True)
            return GROUP_TIMEOUT_EXIT
    try:
        # Listing compiles each partitioned package's tests; after a change most of them compile from scratch, so they
        # are listed at once rather than one after another (an affected run reaching five of them: 161 s in turn, 113 s
        # at once, on a busy CI machine).
        with concurrent.futures.ThreadPoolExecutor(max_workers=max(len(listed), 1)) as pool:
            patterns = list(pool.map(lambda package: list_patterns(package, args.database_file, race=args.race), listed))
        partitions = dict(zip(listed, patterns))
    except subprocess.TimeoutExpired as error:
        # capture_grouped already reaped the timed-out listing's whole group; fail the shard instead of tracing back.
        package = _listing_package(error.cmd)
        print(f"Server shard {args.shard}: listing the tests of {package or 'a partitioned package'} timed out "
              f"after {listing_timeout_seconds()}s and its process group was reaped.", file=sys.stderr, flush=True)
        tail = diagnostic_tail(getattr(error, "output", "") or "")
        if tail:
            print(f"server-shards: last captured listing output (redacted, bounded):\n{tail}",
                  file=sys.stderr, flush=True)
        print("server-shards: the listing's stderr (compile progress and errors) was streamed to the lane log.",
              file=sys.stderr, flush=True)
        return GROUP_TIMEOUT_EXIT
    except subprocess.CalledProcessError as error:
        # Listing a partitioned package's tests compiles it; a compile error ends the shard here, before any test.
        print(f"Server shard {args.shard}: could not list the tests of a partitioned package "
              f"(go test -list exit {error.returncode}); its build errors are printed above.", flush=True)
        return error.returncode or 1
    if args.shard == AFFECTED:
        runs = affected_commands(packages, args.database_file, partitions, args.guards, race=args.race)
    else:
        runs = commands(packages, args.shard, args.database_file, partitions, race=args.race)
    results = Results()
    status = run_commands(runs, results, max_procs=args.max_procs)
    print("\n".join(results.report(args.shard, len(packages), len(runs), status)))
    return status


def main():
    """Entry point: install group-reaping termination handlers for the process's own signals, run the shard, and
    restore the previous handlers afterwards (the module is also imported and called directly by unit tests)."""
    previous_handlers = {}
    if os.name == "posix":
        for signum in (signal.SIGTERM, signal.SIGINT):
            previous_handlers[signum] = signal.getsignal(signum)
            signal.signal(signum, handle_termination_signal)
    try:
        return run_main()
    finally:
        if os.name == "posix":
            for signum, handler in previous_handlers.items():
                signal.signal(signum, handler)


if __name__ == "__main__":
    sys.exit(main())
