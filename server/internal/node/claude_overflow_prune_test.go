package node

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The exact production gateway fixture (#24951), used verbatim as a positive.
const overflowFixtureText = "prompt length 1202961 exceeds max length 1040384"

// overflowSyntheticLine is the trailing <synthetic> assistant entry carrying the overflow error text.
func overflowSyntheticLine(uuid, text string) string {
	return pruneSynthetic(uuid, `"error":"invalid_request","isApiErrorMessage":true,`, pruneText(text))
}

// overflowCompactTailLines builds records (a)-(d) that Claude Code appends after the synthetic overflow entry
// when the user already clicked a failed /compact: the queue-operation for /compact, the isMeta caveat user row,
// the non-meta <command-name>/compact</command-name> invocation row (not a prompt start), and the
// system/local_command row with the compaction stderr.
func overflowCompactTailLines() []string {
	return []string{
		pruningLine("queue-operation", `"uuid":"q-compact"`, `"operation":"enqueue","content":"/compact"`, `"timestamp":"2026-12-07T00:00:00.000Z"`),
		pruningLine("user", `"uuid":"u-caveat"`, `"isMeta":true`, `"message":{"role":"user","content":`+
			quote("<local-command-caveat>Press enter to run the command</local-command-caveat>")+`}`),
		pruningLine("user", `"uuid":"u-command"`, `"isMeta":false`, `"message":{"role":"user","content":`+
			quote("<command-name>/compact</command-name><command-message>compact</command-message><command-args></command-args>")+`}`),
		pruningLine("system", `"uuid":"s-local"`, `"subtype":"local_command"`, `"commandRun":{"command":"compact","exitCode":1}`,
			`"message":{"role":"system","content":`+
				quote("<local-command-stderr>Error during compaction: "+overflowFixtureText+"</local-command-stderr>")+`}`),
	}
}

// overflowTurnLines builds one poisoned overflow prompt turn: its queue-operation prefix, the real prompt, a
// tool step and result, the synthetic overflow entry, and optionally the failed-/compact tail.
func overflowTurnLines(tag, promptText, overflowText string, withCompactTail bool) []string {
	lines := []string{
		pruningLine("queue-operation", `"uuid":"q-ov-`+tag+`"`, `"operation":"enqueue","content":`+quote(promptText)),
		prunePrompt("u-ov-"+tag, promptText),
		pruneAssistant("a-ov-"+tag, `"stop_reason":"tool_use",`, `[{"type":"tool_use","id":"t-ov-"+tag,"name":"Bash","input":{}}]`),
		pruneToolResult("tr-ov-" + tag),
		overflowSyntheticLine("e-ov-"+tag, overflowText),
	}
	if withCompactTail {
		lines = append(lines, overflowCompactTailLines()...)
	}
	return lines
}

// cleanBoundaryMeta are the short metadata rows Claude Code writes after a clean turn's final assistant entry.
func cleanBoundaryMeta() []string {
	return []string{
		pruningLine("last-prompt", `"leafUuid":"u-one"`),
		pruningLine("cost-state", `"cost":{"total":1}`),
	}
}

func assertOverflowBackup(t *testing.T, path, original string) {
	t.Helper()
	backup := path + overflowBackupSuffix
	if filepath.Ext(backup) != ".bak" || strings.HasSuffix(backup, ".jsonl") {
		t.Fatalf("the backup name must not be a session file: %s", backup)
	}
	st, err := os.Stat(backup)
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is %o, want 0600", st.Mode().Perm())
	}
	if got := readPruneFile(t, backup); got != original {
		t.Fatal("the backup is not the complete original transcript")
	}
}

// A clean transcript is untouched, has no backup and the predicate is false.
func TestOverflowPruneCleanTranscriptUntouched(t *testing.T) {
	path := writePruneFile(t, append(cleanTurn("one"), cleanTurn("two")...))
	before := readPruneFile(t, path)
	if hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the predicate flagged a clean transcript")
	}
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || pruned || !hasClean {
		t.Fatalf("clean transcript: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatalf("a clean transcript changed:\n%s", got)
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a clean transcript was backed up: %v", err)
	}
}

// A single overflow turn behind a clean turn is cut back to the clean boundary (metadata rows included), with a
// complete 0600 backup whose name is not *.jsonl.
func TestOverflowPruneSingleTurnTruncatesToLastCleanTurn(t *testing.T) {
	clean := cleanTurn("one")
	meta := cleanBoundaryMeta()
	lines := append(append(append([]string{}, clean...), meta...), overflowTurnLines("x", "overflowing request", overflowFixtureText, false)...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	if !hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the predicate did not see the trailing overflow")
	}

	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("overflow turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(append(append([]string{}, clean...), meta...), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("not truncated to the clean boundary:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(readPruneFile(t, path), overflowFixtureText) {
		t.Fatal("the overflow text survived truncation")
	}
	assertOverflowBackup(t, path, original)
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the truncated file's mode changed: %v %v", st, err)
	}
	if hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the predicate still flags the truncated transcript")
	}
}

// The full failed-/compact tail (records a-d) is skipped with the overflow turn: the <command-name>/compact
// user row is not a prompt start, so the cut stays at the overflow turn's queue prefix.
func TestOverflowPruneSkipsFailedCompactTail(t *testing.T) {
	clean := cleanTurn("one")
	lines := append(append([]string{}, clean...), overflowTurnLines("x", "overflowing request", overflowFixtureText, true)...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("overflow with compact tail: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(clean, "\n") + "\n"
	got := readPruneFile(t, path)
	if got != want {
		t.Fatalf("the overflow turn and compact tail were not cut to the clean turn:\n%s", got)
	}
	for _, marker := range []string{overflowFixtureText, "<command-name>/compact</command-name>", "<local-command-stderr>", "queue-operation"} {
		if strings.Contains(got, marker) {
			t.Fatalf("the pruned file still contains %q", marker)
		}
	}
	assertOverflowBackup(t, path, original)
	// The backup keeps the exact production tail shape for recovery.
	backup := readPruneFile(t, path+overflowBackupSuffix)
	if !strings.Contains(backup, "<command-name>/compact</command-name>") || !strings.Contains(backup, overflowFixtureText) {
		t.Fatal("the backup lost the failed-compact tail or overflow entry")
	}
}

// Large payloads (beyond the old 512 KiB tail-peek window) do not break the line scan or the exact cut.
func TestOverflowPruneLargePayloads(t *testing.T) {
	big := strings.Repeat("x", 700<<10)

	t.Run("large clean turn before a small overflow tail", func(t *testing.T) {
		clean := append([]string{}, cleanTurn("head")...)
		clean = append(clean, prunePrompt("u-big", "big request"),
			pruneAssistant("a-big", `"stop_reason":"end_turn",`, pruneText(big)))
		lines := append(append([]string{}, clean...), overflowTurnLines("tail", "tail request", overflowFixtureText, false)...)
		path := writePruneFile(t, lines)
		if pruned, hasClean, err := pruneClaudeContextOverflowFile(path); err != nil || !pruned || !hasClean {
			t.Fatalf("large clean + overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		want := strings.Join(clean, "\n") + "\n"
		if got := readPruneFile(t, path); got != want {
			t.Fatalf("large transcript did not truncate cleanly (got %d bytes, want %d)", len(got), len(want))
		}
	})

	t.Run("large tool result inside the overflow turn", func(t *testing.T) {
		clean := cleanTurn("one")
		bigResult := pruningLine("user", `"uuid":"u-big-result"`,
			`"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t-big","content":`+quote(big)+`}]}`)
		ov := []string{
			prunePrompt("u-ov-big", "request with a huge tool result"),
			pruneAssistant("a-ov-big", `"stop_reason":"tool_use",`, `[{"type":"tool_use","id":"t-big","name":"Read","input":{}}]`),
			bigResult,
			overflowSyntheticLine("e-ov-big", overflowFixtureText),
		}
		lines := append(append([]string{}, clean...), ov...)
		path := writePruneFile(t, lines)
		if !hasTrailingClaudeContextOverflowFile(path) {
			t.Fatal("predicate missed the overflow behind a >512KiB tool result")
		}
		if pruned, hasClean, err := pruneClaudeContextOverflowFile(path); err != nil || !pruned || !hasClean {
			t.Fatalf("large overflow turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
			t.Fatalf("the large poisoned turn was not removed exactly (len=%d)", len(got))
		}
	})
}

// Several consecutive overflow turns (the last carrying the compact tail) are removed as one poisoned run.
func TestOverflowPruneConsecutiveOverflowTurns(t *testing.T) {
	clean := cleanTurn("one")
	lines := append([]string{}, clean...)
	lines = append(lines, overflowTurnLines("two", "second", overflowFixtureText, false)...)
	lines = append(lines, overflowTurnLines("three", "third", "maximum context length is 200000 tokens", true)...)
	path := writePruneFile(t, lines)
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("consecutive overflows: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("not every trailing overflow turn was pruned:\n%s", got)
	}
}

// The very first prompt turn overflowed (with the compact tail): no clean turn remains, so the file is removed and
// the complete original stays in the 0600 .overflow.bak.
func TestOverflowPruneFirstTurnRemoved(t *testing.T) {
	lines := overflowTurnLines("one", "first message", overflowFixtureText, true)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || hasClean {
		t.Fatalf("first-turn overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the poisoned transcript stayed: %v", err)
	}
	assertOverflowBackup(t, path, original)
}

// Other trailing synthetic errors (500/429/auth/output-limit/command-length) are not overflow: the file is
// untouched and no backup is created.
func TestOverflowPruneKeepsOtherSyntheticFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{"http 500", "API Error: 500 internal server error"},
		{"http 429", "API Error: 429 Too Many Requests"},
		{"auth", "Invalid API key · Fix external API key"},
		{"output token limit", "API Error: 400 max_tokens 1000000 exceeds the maximum output token limit of 64000"},
		{"command too long", "command too long"},
		{"refusal safeguards", "API Error: Opus can't help with this. Start a new session to continue."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := append(append([]string{}, cleanTurn("one")...),
				prunePrompt("u-r", "second request"),
				overflowSyntheticLine("e-r", tc.text))
			path := writePruneFile(t, lines)
			before := readPruneFile(t, path)
			if hasTrailingClaudeContextOverflowFile(path) {
				t.Fatal("predicate flagged a non-overflow trailing error")
			}
			pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
			if err != nil || pruned || !hasClean {
				t.Fatalf("other error: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
			}
			if got := readPruneFile(t, path); got != before {
				t.Fatalf("the transcript changed for %q", tc.text)
			}
			if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a non-overflow error was backed up: %v", err)
			}
		})
	}
}

// healClaudeContextOverflowTranscript clears the path/meta caches when the only turn is removed.
func TestOverflowHealClearsTheCaches(t *testing.T) {
	n := assistantNode(t)
	path := writePruneFile(t, overflowTurnLines("one", "first", overflowFixtureText, false))
	n.paths[pruneID] = path
	n.metas[path] = quickMeta{}
	pruned, hasClean := n.healClaudeContextOverflowTranscript(pruneID)
	if !pruned || hasClean {
		t.Fatalf("pruned=%v hasClean=%v", pruned, hasClean)
	}
	n.mu.Lock()
	_, hasPath := n.paths[pruneID]
	_, hasMeta := n.metas[path]
	n.mu.Unlock()
	if hasPath || hasMeta {
		t.Fatalf("the caches still hold the removed transcript: path=%v meta=%v", hasPath, hasMeta)
	}
	if got := n.transcriptPath(pruneID); got != "" {
		t.Fatalf("the removed transcript still resolves to %q", got)
	}
	if _, err := os.Stat(path + overflowBackupSuffix); err != nil {
		t.Fatalf("the backup must remain: %v", err)
	}
}

// A Claude session open elsewhere (a live sessions/<pid>.json naming the id) makes the heal skip entirely: no
// mutation and no backup.
func TestOverflowHealSkipsSessionOpenElsewhere(t *testing.T) {
	n, _, home := herdrNode(t)
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, true)...))
	n.paths[pruneID] = path
	n.metas[path] = quickMeta{}
	writeClaudeSession(t, home, os.Getpid(), pruneID, "sdk-cli") // this test process is alive
	before := readPruneFile(t, path)

	pruned, hasClean := n.healClaudeContextOverflowTranscript(pruneID)
	if pruned || !hasClean {
		t.Fatalf("open elsewhere: pruned=%v hasClean=%v", pruned, hasClean)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was mutated while open elsewhere")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a backup was made while the session was open elsewhere: %v", err)
	}
}

// The idle warm-process path in assistantCompact: a live, idle, zero-task Claude process on a poisoned transcript
// is stopped via takeAssistant+stopAndWait, its task inventory and ctxSent watermark cleared, and the cold-start
// branch runs even with only_running=true (the process was intentionally stopped to heal). The replacement process
// receives /compact and the transcript is pruned with a backup.
func TestAssistantCompactWarmOverflowHealsAndColdStarts(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "first", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	old := f.proc(id)
	if old == nil || old.cmd == nil || old.cmd.Process == nil {
		t.Fatal("no warm process for the first message")
	}

	path := filepath.Join(f.dir, id+".jsonl")
	lines := append(append([]string{}, cleanTurn("kept")...), overflowTurnLines("tail", "poisoned", overflowFixtureText, true)...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := readPruneFile(t, path)
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.metas[path] = quickMeta{}
	f.n.ctxSent = map[string]map[string]string{id: {"persona-context": "seen"}}
	f.n.mu.Unlock()
	if !f.n.state.update(id, func(st *sessionState) bool { st.Tasks = []string{"stale background task"}; return true }) {
		t.Fatal("the stale task inventory was not updated")
	}
	// The cold-start model decision must attest the origin so the healed cold branch is allowed to spawn.
	f.fh.mu.Lock()
	f.fh.model = map[string]any{"launcher": "claude", "origin_known": true}
	f.fh.mu.Unlock()

	// Regression: a real node-owned warm Claude writes <configDir>/sessions/<pid>.json with its own session id
	// and a live pid (the fake shell CLI never writes one, so the harness writes the same shape via
	// writeClaudeSession). The unfiltered guard therefore self-matches the node's own process; the warm heal's
	// ownership-aware exclusion must ignore the tracked group leader and still fire.
	warmPid := old.cmd.Process.Pid
	writeClaudeSession(t, f.n.home, warmPid, id, "sdk-cli")
	if _, _, ok := f.n.claudeOpenElsewhere(id); !ok {
		t.Fatal("the warm process's own sessions record was not visible to claudeOpenElsewhere")
	}
	if _, _, ok := f.n.claudeOpenElsewhereExcept(id, warmAssistantOwnedPids(old)...); ok {
		t.Fatal("claudeOpenElsewhereExcept counted the node-owned warm process as open elsewhere")
	}

	// onlyRunning=true (the hub's room-compaction flag): the healed warm process was running and is deliberately
	// stopped, so the call must not answer not_running.
	if err := f.n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("assistantCompact after warm overflow heal: %v", err)
	}

	// The poisoned warm process was stopped and a replacement cold process registered.
	cliWait(t, "the poisoned warm process to exit", func() bool { return !old.alive() })
	if got := f.proc(id); got == nil || got == old {
		t.Fatal("the poisoned warm process was not replaced by a cold process")
	}
	// ctxSent and the stale task inventory were cleared.
	f.n.mu.Lock()
	_, ctxSent := f.n.ctxSent[id]
	f.n.mu.Unlock()
	if ctxSent {
		t.Fatal("ctxSent entry was not cleared for the healed conversation")
	}
	st, _ := f.n.state.get(id)
	if len(st.Tasks) != 0 {
		t.Fatalf("task inventory not remembered empty: %v", st.Tasks)
	}
	// The transcript was pruned to the clean turn and backed up.
	want := strings.Join(cleanTurn("kept"), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("the warm heal did not prune to the clean turn:\n%s", got)
	}
	assertOverflowBackup(t, path, original)
	// The cold replacement was asked to compact (the fake CLI logs every stdin line).
	cliWait(t, "the cold process to receive /compact", func() bool {
		return strings.Contains(f.file("stdin.jsonl"), `"/compact"`)
	})
	f.idle(t, id)
}

// Guard intent: a live sessions record naming a pid the node does NOT own (a Claude in the desktop app or an
// undriven terminal holding the same session id) must still make the warm block skip the kill and preserve the
// ordinary in-place /compact path, even when the transcript has a trailing overflow.
func TestAssistantCompactWarmOverflowExternalClaudeElsewhereSkipsKill(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "first", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	old := f.proc(id)
	if old == nil || old.cmd == nil || old.cmd.Process == nil {
		t.Fatal("no warm process for the first message")
	}

	path := filepath.Join(f.dir, id+".jsonl")
	lines := append(append([]string{}, cleanTurn("kept")...), overflowTurnLines("tail", "poisoned", overflowFixtureText, true)...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readPruneFile(t, path)
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.metas[path] = quickMeta{}
	f.n.mu.Unlock()

	// The test binary itself is a live pid the node does not own; write an external-client session record for it.
	externalPid := os.Getpid()
	writeClaudeSession(t, f.n.home, externalPid, id, "claude-desktop")
	if _, _, ok := f.n.claudeOpenElsewhereExcept(id, warmAssistantOwnedPids(old)...); !ok {
		t.Fatal("the external session record was not reported as open elsewhere after owned-pid exclusion")
	}

	if err := f.n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("in-place compact with an external Claude open elsewhere: %v", err)
	}
	// The node-owned warm process is untouched and remains the registered process.
	if got := f.proc(id); got != old {
		t.Fatal("the warm process was stopped/replaced despite an external Claude holding the session")
	}
	if !old.alive() {
		t.Fatal("the owned warm process exited although the heal must skip the kill")
	}
	// The heal never ran: the transcript is unchanged and no backup exists.
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was pruned while an external Claude had the session open")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a backup was made despite the external open session: %v", err)
	}
	// The ordinary in-place /compact was written to the still-warm process (the fake CLI logs stdin lines).
	cliWait(t, "the warm process to receive the in-place /compact", func() bool {
		return strings.Contains(f.file("stdin.jsonl"), `"/compact"`)
	})
	f.idle(t, id)
}

// A warm Claude process still running a background task is never killed for the overflow heal: the ordinary
// in-place /compact is written to it and the transcript is left for the cold heal on a later restart.
func TestAssistantCompactWarmOverflowWithTasksKeepsProcess(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	in := &stdinBuf{}
	p := &assistantProc{id: id, agent: "claude", stdin: in, tasks: []string{"tail -f deploy.log"}}
	n.procs[id] = p
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, false)...))
	n.paths[id] = path
	before := readPruneFile(t, path)

	if err := n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("compact with background tasks: %v", err)
	}
	if got := n.procs[id]; got != p {
		t.Fatal("the process with background tasks was stopped/replaced")
	}
	p.mu.Lock()
	compacting := p.compacting
	p.mu.Unlock()
	if !compacting {
		t.Fatal("the idle process was not put into compaction")
	}
	if got := strings.TrimSpace(in.String()); !strings.Contains(got, "/compact") {
		t.Fatalf("/compact was not written in place: %s", got)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was pruned while the task-bearing process stayed warm")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a backup was made despite the task protection")
	}
}

// Non-Claude warm agents keep the current in-place compaction behavior and never run the Claude transcript heal.
func TestAssistantCompactWarmOverflowNonClaudeUnaffected(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	in := &stdinBuf{}
	// An absolute cwd lets checkLiveAssistantDir's Codex branch verify the directory (the bare proc has no
	// codex connection); the heal guard itself is what must skip this non-Claude agent.
	p := &assistantProc{id: id, agent: "codex", cwd: t.TempDir(), stdin: in}
	n.procs[id] = p
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, false)...))
	n.paths[id] = path
	before := readPruneFile(t, path)

	if err := n.assistantCompact(context.Background(), id, false); err != nil {
		t.Fatalf("codex compact: %v", err)
	}
	if got := n.procs[id]; got != p {
		t.Fatal("the codex process was replaced by the Claude overflow heal")
	}
	if !strings.Contains(in.String(), "/compact") {
		t.Fatalf("codex compaction input not written: %s", in.String())
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the Claude overflow prune touched a Codex conversation transcript")
	}
}

// First-turn overflow in the cold branch: pruned with no clean turns, the compaction is settled Done through the
// normal completion bookkeeping (including the automatic-compact record and context caches), and no process starts.
func TestAssistantCompactFirstTurnOverflowSettlesDone(t *testing.T) {
	n := assistantNode(t)
	fh := withFakeHub(t, n)
	fh.model = map[string]any{"launcher": "claude", "origin_known": true}
	const id = pruneID
	dir := t.TempDir()
	path := filepath.Join(dir, id+".jsonl")
	lines := overflowTurnLines("one", "first message", overflowFixtureText, true)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := readPruneFile(t, path)
	n.paths[id] = path
	n.metas[path] = quickMeta{}
	n.ctxSent = map[string]map[string]string{id: {"persona-context": "seen"}}
	n.state.put(id, sessionState{
		Launcher: "claude", Cwd: dir, OriginKnown: true, IsMain: true,
		AutomaticCompacts: []automaticCompact{{AfterSeq: 7, History: "old-history"}},
	})

	if err := n.assistantCompact(context.Background(), id, false, "auto"); err != nil {
		t.Fatalf("first-turn overflow shortcut returned an error: %v", err)
	}

	// No process was spawned.
	n.mu.Lock()
	_, hasProc := n.procs[id]
	_, ctxSent := n.ctxSent[id]
	n.mu.Unlock()
	if hasProc {
		t.Fatal("a Claude process was started for a first-turn overflow with nothing to compact")
	}
	if ctxSent {
		t.Fatal("the context snapshot watermark was not cleared")
	}
	// The transcript is removed and the backup retained.
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the first-turn poisoned transcript was not removed: %v", err)
	}
	assertOverflowBackup(t, path, original)
	// Compaction recorded Done with a finish time, and the pending automatic-compact record was closed.
	st, _ := n.state.get(id)
	if st.Compaction == nil || st.Compaction.State != proto.CompactionDone || st.Compaction.FinishedAt == nil {
		t.Fatalf("compaction not settled Done: %+v", st.Compaction)
	}
	if len(st.AutomaticCompacts) != 0 {
		t.Fatalf("the automatic-compact record was not finished: %+v", st.AutomaticCompacts)
	}

	// Regression for the first-turn delivery gap: the conversation now has neither a process nor a JSONL, so the
	// ordinary row sources would omit it and Web's waitForAssistantCompaction would time out. The done snapshot
	// must be published as a session row and pushed to the hub with Compaction=Done.
	cliWait(t, "the sessions.changed push carrying Compaction=Done for the fileless conversation", func() bool {
		fh.mu.Lock()
		row, ok := fh.pushedSessions[id]
		fh.mu.Unlock()
		return ok && row.Compaction != nil && row.Compaction.State == proto.CompactionDone && row.Compaction.FinishedAt != nil
	})
	fh.mu.Lock()
	pushed := fh.pushedSessions[id]
	fh.mu.Unlock()
	if pushed.Agent != "claude" || pushed.Status != proto.StatusIdle {
		t.Fatalf("the done snapshot row identity is wrong: agent=%q status=%q", pushed.Agent, pushed.Status)
	}
	list := n.sessionList(context.Background(), false)
	foundSnapshotRow := false
	for i := range list {
		if list[i].SessionID == id {
			row := list[i]
			if row.Compaction == nil || row.Compaction.State != proto.CompactionDone {
				t.Fatalf("the session list snapshot row lacks Compaction=Done: %+v", row.Compaction)
			}
			foundSnapshotRow = true
		}
	}
	if !foundSnapshotRow {
		t.Fatal("the session list dropped the fileless healed conversation's done snapshot")
	}
}

// All four Claude Code local-command wrapper tags are recognized on a user string, including a leading BOM and
// surrounding whitespace; ordinary prose that merely mentions a tag is not a local command record.
func TestIsLocalCommandRecordTags(t *testing.T) {
	yes := []string{
		"<command-name>/compact</command-name>",
		"<command-name>/compact<command-message>compact</command-message></command-name>",
		"  <local-command-stderr>Error during compaction: boom</local-command-stderr>  ",
		"\ufeff<local-command-stdout>Compacted.</local-command-stdout>",
		"<local-command-caveat>Press enter to run the command</local-command-caveat>",
	}
	for _, text := range yes {
		if !isLocalCommandRecord(text) {
			t.Errorf("isLocalCommandRecord(%q) = false, want true", text)
		}
	}
	no := []string{
		"please compact this conversation",
		`the <command-name> tag marks a slash command in the transcript`,
		`see <local-command-stderr> handling in the docs`,
		`"<command-name>/compact</command-name>" is an example in prose`,
		"Prompt is too long",
		"<other-tag>not a local command wrapper</other-tag>",
		"",
	}
	for _, text := range no {
		if isLocalCommandRecord(text) {
			t.Errorf("isLocalCommandRecord(%q) = true, want false", text)
		}
	}
}

// A failed /compact can write its <local-command-stderr> (and the stdout/caveat/command wrappers) as a non-meta
// type:"user" row. Such a row must not start a new prompt turn: the trailing overflow turn is still cut back to the
// last clean turn with the whole local-command tail.
func TestOverflowPruneUserLocalCommandOutputTail(t *testing.T) {
	tags := []string{
		"<command-name>/compact</command-name><command-message>compact</command-message>",
		"<local-command-stderr>Error during compaction: " + overflowFixtureText + "</local-command-stderr>",
		"<local-command-stdout>Compacted.</local-command-stdout>",
		"<local-command-caveat>Press enter to run the command</local-command-caveat>",
	}
	for _, tag := range tags {
		t.Run(tag, func(t *testing.T) {
			clean := cleanTurn("one")
			lines := append(append([]string{}, clean...), overflowTurnLines("x", "overflowing request", overflowFixtureText, false)...)
			lines = append(lines, pruningLine("user", `"uuid":"u-local-out"`, `"isMeta":false`,
				`"message":{"role":"user","content":`+quote(tag)+`}`))
			path := writePruneFile(t, lines)
			if !hasTrailingClaudeContextOverflowFile(path) {
				t.Fatal("the trailing overflow was not detected with the user local-command tail")
			}
			pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
			if err != nil || !pruned || !hasClean {
				t.Fatalf("pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
			}
			want := strings.Join(clean, "\n") + "\n"
			if got := readPruneFile(t, path); got != want {
				t.Fatalf("the user local-command row was counted as a new prompt turn or the cut was wrong:\n%s", got)
			}
		})
	}
}

// A successful compaction after the overflow writes a main-chain compact_boundary and/or an isCompactSummary row.
// That barrier clears the preceding overflow candidate: the transcript is left untouched (no truncation across the
// barrier, no backup), so a later compaction cannot remove the successful summary.
func TestOverflowPruneStopsAtSuccessfulCompactBarrier(t *testing.T) {
	clean := cleanTurn("one")
	lines := append(append([]string{}, clean...), overflowTurnLines("x", "overflowing request", overflowFixtureText, true)...)
	lines = append(lines,
		pruningLine("system", `"uuid":"s-boundary"`, `"subtype":"compact_boundary"`, `"compactMetadata":{"trigger":"manual","preTokens":42}`),
		pruningLine("user", `"uuid":"u-summary"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("Summary of the earlier conversation.")+`}`),
	)
	path := writePruneFile(t, lines)
	before := readPruneFile(t, path)
	if hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the compact barrier did not clear the trailing overflow candidate")
	}
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || pruned || !hasClean {
		t.Fatalf("a barrier-closed transcript must be untouched: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the barrier-closed transcript was mutated")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a barrier-closed transcript was backed up: %v", err)
	}

	// Either barrier marker alone is sufficient (an isCompactSummary without a boundary row).
	summaryOnly := append(append([]string{}, clean...), overflowTurnLines("y", "req", overflowFixtureText, false)...)
	summaryOnly = append(summaryOnly, pruningLine("user", `"uuid":"u-summary2"`, `"isCompactSummary":true`,
		`"message":{"role":"user","content":`+quote("another compact summary")+`}`))
	path2 := writePruneFile(t, summaryOnly)
	if hasTrailingClaudeContextOverflowFile(path2) {
		t.Fatal("an isCompactSummary barrier did not clear the overflow candidate")
	}
	if pruned, _, err := pruneClaudeContextOverflowFile(path2); err != nil || pruned {
		t.Fatalf("an isCompactSummary barrier transcript was pruned: pruned=%v err=%v", pruned, err)
	}
}

// After a successful compact barrier, a NEW overflow in a later prompt turn is still healed, but the cut stops at
// the new turn and preserves the barrier and summary (and the older history) byte-for-byte.
func TestOverflowPruneAfterBarrierCutsOnlyNewOverflow(t *testing.T) {
	clean := cleanTurn("one")
	oldOverflow := overflowTurnLines("old", "old big request", overflowFixtureText, true)
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary2"`, `"subtype":"compact_boundary"`),
		pruningLine("user", `"uuid":"u-summary3"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("compact summary preserved")+`}`),
	}
	newOverflow := overflowTurnLines("new", "new request after compact", "maximum context length is 4096 tokens", false)
	lines := append(append(append([]string{}, clean...), oldOverflow...), barrier...)
	lines = append(lines, newOverflow...)
	path := writePruneFile(t, lines)
	if !hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the post-barrier overflow was not detected")
	}
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("post-barrier overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(append(append(append([]string{}, clean...), oldOverflow...), barrier...), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("the cut crossed the compact barrier:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	got := readPruneFile(t, path)
	if !strings.Contains(got, `"subtype":"compact_boundary"`) || !strings.Contains(got, "compact summary preserved") {
		t.Fatal("the successful compaction boundary or summary was truncated away")
	}
	if strings.Contains(got, "new request after compact") {
		t.Fatal("the new post-barrier overflow prompt survived truncation")
	}
}

// Case A (#24951 final tuning): the first round overflowed, a later /compact succeeded and wrote the main-chain
// compact_boundary + isCompactSummary barrier, and Claude auto-continued from the summary but received a synthetic
// context-overflow reply BEFORE any new user prompt. The barrier is a hard boundary: the orphan overflow must be
// modeled as a tail turn starting strictly after the summary, so the prune removes only that orphan error line
// (and what follows it), never truncates before the summary and never deletes the whole JSONL. The boundary, the
// summary and the first round's history all survive byte-for-byte.
func TestOverflowPruneBarrierOrphanOverflowBeforeNewPrompt(t *testing.T) {
	firstRound := overflowTurnLines("first", "first message that overflowed", overflowFixtureText, true)
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary-orphan"`, `"subtype":"compact_boundary"`, `"compactMetadata":{"trigger":"auto","preTokens":42}`),
		pruningLine("user", `"uuid":"u-summary-orphan"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("Compacted summary of the first round, preserved.")+`}`),
	}
	// No new user prompt between the summary and this synthetic overflow line.
	orphanText := "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion)."
	orphan := overflowSyntheticLine("e-orphan-after-summary", orphanText)
	lines := append(append(append([]string{}, firstRound...), barrier...), orphan)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	if !hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the post-barrier orphan overflow was not detected as the trailing overflow")
	}
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("barrier orphan overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	got := readPruneFile(t, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the JSONL must survive a barrier-bound orphan overflow: %v", err)
	}
	for _, marker := range []string{
		`"subtype":"compact_boundary"`,
		"Compacted summary of the first round, preserved.",
		"first message that overflowed",
		overflowFixtureText, // the first round's own overflow text is behind the successful compaction and stays
	} {
		if !strings.Contains(got, marker) {
			t.Fatalf("the prune crossed the compact barrier and lost %q:\n%s", marker, got)
		}
	}
	if strings.Contains(got, orphanText) {
		t.Fatal("the orphan synthetic overflow line after the summary survived the prune")
	}
	// The cut point is strictly after the summary record: the last non-empty line of the kept file is the summary.
	tailLines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	lastLine := tailLines[len(tailLines)-1]
	if !strings.Contains(lastLine, `"isCompactSummary":true`) || !strings.Contains(lastLine, "Compacted summary") {
		t.Fatalf("the kept file does not end on the compact summary line:\n%s", lastLine)
	}
	assertOverflowBackup(t, path, original)
	if hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the pruned transcript still flags a trailing overflow")
	}
}

// Case B (#24951 final tuning): after a successful compact barrier a NEW user prompt starts a fresh post-barrier
// turn that ends on a synthetic overflow (here the swapped vLLM accounting whose input share exceeds the ceiling,
// which the three-end classifier must still call context overflow). Only that new user turn is cut; the barrier,
// the summary and the first round remain complete.
func TestOverflowPruneBarrierThenNewUserOverflowCutsOnlyNewTurn(t *testing.T) {
	first := cleanTurn("first")
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary-new"`, `"subtype":"compact_boundary"`),
		pruningLine("user", `"uuid":"u-summary-new"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("compact summary before the new question")+`}`),
	}
	newOverflowText := "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion)."
	newTurn := overflowTurnLines("new", "new question after compaction", newOverflowText, false)
	lines := append(append(append([]string{}, first...), barrier...), newTurn...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	if !hasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the post-barrier new-turn overflow was not detected")
	}
	pruned, hasClean, err := pruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("post-barrier new turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(append(append([]string{}, first...), barrier...), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("the cut did not stop at the new post-barrier turn's start:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	got := readPruneFile(t, path)
	for _, marker := range []string{`"subtype":"compact_boundary"`, "compact summary before the new question", "done first"} {
		if !strings.Contains(got, marker) {
			t.Fatalf("the barrier or earlier history was truncated away: missing %q", marker)
		}
	}
	if strings.Contains(got, "new question after compaction") || strings.Contains(got, newOverflowText) {
		t.Fatal("the new post-barrier overflow turn survived truncation")
	}
	assertOverflowBackup(t, path, original)
}

// backupOverflowFile atomically replaces a pre-existing 0644 backup: the replacement is mode 0600 and holds the
// complete current transcript, with no temp file left in the directory.
func TestOverflowBackupAtomicReplacesOldBackupWith0600(t *testing.T) {
	lines := append(append([]string{}, cleanTurn("one")...), overflowTurnLines("x", "req", overflowFixtureText, false)...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	oldBackup := path + overflowBackupSuffix
	if err := os.WriteFile(oldBackup, []byte("stale complete old backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := backupOverflowFile(f, path); err != nil {
		_ = f.Close()
		t.Fatalf("backupOverflowFile: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(oldBackup)
	if err != nil {
		t.Fatalf("the backup was not replaced: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("the replaced backup is mode %o, want 0600", st.Mode().Perm())
	}
	if got := readPruneFile(t, oldBackup); got != original {
		t.Fatal("the replaced backup is not the complete current transcript")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".overflow-bak-") {
			t.Fatalf("a temp backup file was left behind: %s", e.Name())
		}
	}
}

// A failed backup copy (the source is a directory fd, whose reads fail) removes the temp file and leaves the
// previous backup's content and 0644 mode untouched.
func TestOverflowBackupFailureKeepsOldBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pruneID+".jsonl")
	if err := os.WriteFile(path, []byte("transcript"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldBackup := path + overflowBackupSuffix
	oldContent := "the previous complete backup"
	if err := os.WriteFile(oldBackup, []byte(oldContent), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := backupOverflowFile(src, path); err == nil {
		t.Fatal("expected the directory-source copy to fail")
	}
	if got := readPruneFile(t, oldBackup); got != oldContent {
		t.Fatalf("the old backup was destroyed or overwritten on copy failure: %q", got)
	}
	st, err := os.Stat(oldBackup)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("the old backup mode changed to %o after a failed copy", st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".overflow-bak-") {
			t.Fatalf("a temp file was left after the failed backup: %s", e.Name())
		}
	}
}

// takeWarmOverflowHeal claims an idle registered process and atomically removes it, but refuses a process holding a
// queued/delivered message (workingLocked) and leaves it registered.
func TestTakeWarmOverflowHealAtomicGuard(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	p := &assistantProc{id: id, agent: "claude", stdin: &stdinBuf{}}
	n.procs[id] = p
	held, ok := n.takeWarmOverflowHeal(id, p)
	if !ok || held != p {
		t.Fatalf("an idle proc was not claimed: held=%v ok=%v", held, ok)
	}
	n.mu.Lock()
	_, still := n.procs[id]
	n.mu.Unlock()
	if still {
		t.Fatal("the claimed proc was not removed from the process map")
	}

	queued := assistantInput{id: "m-queued", text: "delivered but not started", queued: true, at: time.Now()}
	p2 := &assistantProc{id: id, agent: "claude", stdin: &stdinBuf{}, written: []assistantInput{queued}}
	n.procs[id] = p2
	held, ok = n.takeWarmOverflowHeal(id, p2)
	if ok || held != nil {
		t.Fatalf("a proc holding a queued message must not be claimed: held=%v ok=%v", held, ok)
	}
	n.mu.Lock()
	current := n.procs[id]
	n.mu.Unlock()
	if current != p2 {
		t.Fatal("the guarded proc was removed or replaced in the process map")
	}
	p2.mu.Lock()
	var kept bool
	for _, w := range p2.written {
		if w.id == queued.id && w.queued {
			kept = true
		}
	}
	p2.mu.Unlock()
	if !kept {
		t.Fatal("the queued message inventory was lost")
	}
}

// End-to-end guard for the warm compaction path: when a queued delivered message is already held by the warm
// Claude process while the overflow scan runs, the atomic re-check skips the kill. The process stays registered,
// takes the ordinary in-place /compact, keeps the queued input, and the poisoned transcript is not pruned or backed
// up (the heal is deferred to a later cold path).
func TestAssistantCompactWarmOverflowQueuedMessageNotKilled(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	in := &stdinBuf{}
	queued := assistantInput{id: "m-queued", text: "the message already delivered to Claude", queued: true, at: time.Now()}
	p := &assistantProc{id: id, agent: "claude", stdin: in, written: []assistantInput{queued}}
	n.procs[id] = p
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, true)...))
	n.paths[id] = path
	before := readPruneFile(t, path)

	if err := n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("assistantCompact with a queued message: %v", err)
	}
	if got := n.procs[id]; got != p {
		t.Fatal("the process holding a queued message was stopped or replaced")
	}
	p.mu.Lock()
	compacting := p.compacting
	var keptQueued bool
	for _, w := range p.written {
		if w.id == queued.id && w.queued {
			keptQueued = true
		}
	}
	p.mu.Unlock()
	if !compacting {
		t.Fatal("the guarded process did not take the ordinary in-place compaction")
	}
	if got := strings.TrimSpace(in.String()); !strings.Contains(got, "/compact") {
		t.Fatalf("/compact was not written in place: %s", got)
	}
	if !keptQueued {
		t.Fatal("the queued delivered message was dropped from the process inventory")
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was pruned despite the queued-message guard skipping the heal")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a backup was made despite the queued-message guard")
	}
}
