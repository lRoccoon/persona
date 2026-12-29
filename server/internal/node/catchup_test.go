package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/transcript"
)

// hubEnd wires n.peer to a fake hub that records transcript and live-text events.
type hubEnd struct {
	mu      sync.Mutex
	items   []proto.Item
	batches []pushed
	deltas  []string
}

type pushed struct {
	n              int
	history        string
	fromSeq, toSeq int
}

func (h *hubEnd) spans() []pushed {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]pushed(nil), h.batches...)
}

func (h *hubEnd) got() []proto.Item {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Item(nil), h.items...)
}

func (h *hubEnd) liveTextEvents() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.deltas...)
}

func withHub(t *testing.T, n *Node) *hubEnd {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	end := &hubEnd{}
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event != "session.items" && event != "session.delta" {
			return
		}
		var p struct {
			Items   []proto.Item `json:"items"`
			Text    string       `json:"text"`
			History string       `json:"history"`
			FromSeq int          `json:"from_seq"`
			ToSeq   int          `json:"to_seq"`
		}
		_ = json.Unmarshal(params, &p)
		end.mu.Lock()
		defer end.mu.Unlock()
		if event == "session.delta" {
			end.deltas = append(end.deltas, p.Text)
			return
		}
		end.items = append(end.items, p.Items...)
		end.batches = append(end.batches, pushed{len(p.Items), p.History, p.FromSeq, p.ToSeq})
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return end
}

// skipPOSIXOnWindows skips, on Windows, a test of what a macOS or Linux node does with a POSIX shell: bash or zsh as
// the login shell, launchers that are scripts on PATH found by their #! line and executable bit. A Windows node runs
// launchers, model lists and probes in PowerShell 7 and finds programs by PATHEXT, so the test has nothing to check
// there, and its fixtures are POSIX scripts that PowerShell would hand to Windows' "Choose an app" dialog (#32726). A
// bare bash found on PATH may be WSL's System32\bash.exe there, which runs in a Linux distro, and Git Bash splits a
// script on its command line by its own rules. A test of a fake CLI the node merely runs writes the fake with fakeexe
// instead, and runs on Windows too.
func skipPOSIXOnWindows(t testing.TB, what string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skipf("%s: macOS and Linux only, a Windows node runs PowerShell (#32726)", what)
	}
}

// shortTempDir keeps the node fixtures' socket paths short; the implementation and its cleanup registry live in testhome.
func shortTempDir(t testing.TB) string { return testhome.ShortTempDir(t) }

// testNode is a Node as New leaves it: identity.PrepareHome has made its private data directory, <home>/.persona,
// before anything runs. Every Claude and Codex conversation is hosted by a runner launched with --data-dir (the
// runner refuses an empty one), and tests derive the expected layout from home, so the fixture keeps the default
// layout rather than a separate temporary directory (which would make it a custom data directory). home is a
// shortTempDir, so the runner's sockets fit in the default layout wherever the tests run.
func testNode(t testing.TB) (*Node, string) {
	t.Helper()
	n, home := testNodeBeforePrepareHome(t)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeNodeClaudeSettings(t, n.dir, n.bin)
	return n, home
}

// writeNodeClaudeSettings writes the claude- and assistant-settings.json a running node generates (not the hooks
// plugins, which change how a start loads hooks). A Windows Claude start reads them for its PowerShell policy (#32725).
func writeNodeClaudeSettings(t testing.TB, dir, bin string) {
	if runtime.GOOS != "windows" {
		return
	}
	files, err := generatedFiles(bin, dir)
	for _, f := range files {
		if err == nil && strings.HasSuffix(f.Group, "-settings.json") {
			err = errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, f.Rel), f.Content, 0o600))
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

// testNodeBeforePrepareHome leaves the state directory for tests that prepare a custom or aliased home.
func testNodeBeforePrepareHome(t testing.TB) (*Node, string) {
	t.Helper()
	// Register directory removal before cleanup so it runs after the conversations stop.
	_ = t.TempDir()
	home := shortTempDir(t)
	n := &Node{home: home, allowTempCodexHomes: true, dir: filepath.Join(home, ".persona"), paths: map[string]string{}, files: map[string]*transcript.File{},
		panes: panes.SeededForTest(nil, map[string]host.Agent{}, nil), watches: map[string]*watch{}, state: &stateFile{Sessions: map[string]sessionState{}},
		// The scripted shell is ready as soon as the fake creates it. Tests of shell readiness opt back into
		// observation with watchShell (shellsettle_test.go).
		shellSettled: true, readyPoll: 20 * time.Millisecond,
		// Work a turn leaves behind can log after its test ended (checkTurnUsage, once home is gone).
		logger: log.New(io.Discard, "", 0)}
	// A send looks at the box once after typing and confirms nothing: most fakes never write what was typed into the
	// transcript, and would wait out the window (#6428). sendconfirm_test.go sets one.
	n.claudeTiming = claude.DefaultPaneTiming()
	n.claudeTiming.Window = 0
	n.initFileEngines()
	t.Cleanup(n.listPush.drain)
	t.Cleanup(n.resumeWait.Wait)
	t.Cleanup(n.cursor.hooksWait.Wait)
	t.Cleanup(n.starts.close)
	// Runners survive a node restart. Stop them before the test removes home.
	t.Cleanup(func() {
		n.cacheWarmPool().close()
		n.stopHostedAssistants()
	})
	return n, home
}

// Close admission under the scheduler lock before waiting, including for late runtime callbacks.
func (b *listPush) drain() {
	b.mu.Lock()
	b.stopped = true
	b.mu.Unlock()
	b.wg.Wait()
}

// Stop active, spare and retired conversations through their runners. A fake PID may belong to the test itself.
func (n *Node) stopHostedAssistants() {
	seen := map[*assistantProc]bool{}
	var procs []*assistantProc
	add := func(p *assistantProc) {
		if p != nil && !seen[p] && p.runner != nil && p.runner.client != nil {
			seen[p] = true
			procs = append(procs, p)
		}
	}
	n.mu.Lock()
	for _, p := range n.processes.Active() {
		add(p)
	}
	add(n.spare)
	n.mu.Unlock()
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); p.owner.Load() == n {
			add(p)
		}
		return true
	})
	if left := stopAndWait(procs); left > 0 {
		n.logf("test teardown: %d runner-hosted conversations still running after SIGKILL", left)
	}
}

// writeCodexToolLines writes n Codex tool calls: two items (call + result) on every line.
func writeCodexToolLines(t *testing.T, path string, from, n int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i := from; i < from+n; i++ {
		fmt.Fprintf(f, `{"timestamp":"2026-01-01T00:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c%d","command":["ls"],"aggregated_output":"x","exit_code":0}}}`+"\n", i)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 5*time.Second, what, ok)
}

// waitWithin is waitFor with its own limit, for waits on real programs (the live tests) that take longer.
func waitWithin(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A watch that resumes after since must push everything appended since, not just the first 500 items; and never half
// a line (the result of a tool call without its call).
func TestWatchCatchUpSendsEverything(t *testing.T) {
	n, home := testNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	dir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	writeCodexToolLines(t, path, 0, 10)
	f, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Refresh(); err != nil { // the hub has seen these 10 lines
		t.Fatal(err)
	}
	writeCodexToolLines(t, path, 10, 700) // 1400 items while nobody watched
	hub := withHub(t, n)
	if err := n.watch(id, 10); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(id)
	waitFor(t, "1400 items", func() bool { return len(hub.got()) >= 1400 })
	got := hub.got()
	if len(got) != 1400 {
		t.Fatalf("got %d items, want 1400", len(got))
	}
	for i, it := range got {
		if want := 11 + i/2; it.Seq != want {
			t.Fatalf("item %d has seq %d, want %d", i, it.Seq, want)
		}
	}
	covered := 10
	for _, b := range hub.spans() {
		if b.fromSeq != covered || b.history == "" {
			t.Fatalf("batch %+v does not continue from %d", b, covered)
		}
		covered = b.toSeq
	}
	if covered != 710 {
		t.Fatalf("batches cover through %d, want 710", covered)
	}
}

// Lines without items (an ai-title after a turn) still go out as an empty batch: the apps learn they are complete
// through it, and the next batch does not look like it skipped lines.
func TestWatchPushesItemlessLines(t *testing.T) {
	n, home := testNode(t)
	const id = "11111111-2222-3333-4444-555555555557"
	dir := filepath.Join(home, ".claude", "projects", "-work")
	_ = os.MkdirAll(dir, 0o700)
	path := filepath.Join(dir, id+".jsonl")
	writeCodexToolLines(t, path, 0, 3)
	hub := withHub(t, n)
	if err := n.watch(id, 0); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(id)
	fh, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = fh.WriteString(`{"type":"ai-title","aiTitle":"t"}` + "\n")
	fh.Close()
	waitFor(t, "an empty batch", func() bool { return len(hub.spans()) >= 1 })
	if b := hub.spans()[0]; b.n != 0 || b.fromSeq != 3 || b.toSeq != 4 {
		t.Fatalf("want an empty batch for line 4, got %+v", b)
	}
}

// The first watch of a session the hub has not seen (since 0) must not push the whole history it reads.
func TestWatchFromZeroDoesNotPushHistory(t *testing.T) {
	n, home := testNode(t)
	const id = "11111111-2222-3333-4444-555555555556"
	dir := filepath.Join(home, ".claude", "projects", "-work")
	_ = os.MkdirAll(dir, 0o700)
	writeCodexToolLines(t, filepath.Join(dir, id+".jsonl"), 0, 50)
	hub := withHub(t, n)
	if err := n.watch(id, 0); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(id)
	writeCodexToolLines(t, filepath.Join(dir, id+".jsonl"), 50, 1) // then one new line: streamed
	waitFor(t, "the new line", func() bool { return len(hub.got()) >= 2 })
	time.Sleep(300 * time.Millisecond)
	if got := hub.got(); len(got) != 2 || got[0].Seq != 51 {
		t.Fatalf("want only the new line's 2 items, got %d (first seq %d)", len(got), got[0].Seq)
	}
}

func TestQuickMetaCountsBigToolResultsAsActivity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	big := strings.Repeat("x", 20<<10)
	lines := []string{
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:05Z","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","timestamp":"2026-01-01T00:03:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + big + `"}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	m := readQuickMeta(path, st)
	if want := time.Date(2026, 1, 1, 0, 3, 0, 0, time.UTC); !m.activity.Equal(want) {
		t.Fatalf("activity %v, want %v (the big tool result)", m.activity, want)
	}
}

// Parsed transcripts are kept for the maxFiles offline sessions used last; a watched one and a live one stay however old.
func TestParsedTranscriptsAreEvicted(t *testing.T) {
	n, home := testNode(t)
	dir := filepath.Join(home, ".claude", "projects", "-work")
	_ = os.MkdirAll(dir, 0o700)
	id := func(i int) string { return fmt.Sprintf("11111111-2222-3333-4444-%012d", i) }
	total := maxFiles + 4
	for i := 0; i < total; i++ {
		writeCodexToolLines(t, filepath.Join(dir, id(i)+".jsonl"), 0, 1)
	}
	withHub(t, n)
	if err := n.watch(id(0), 0); err != nil {
		t.Fatal(err)
	}
	defer n.unwatch(id(0))
	seedLiveAgent(n, id(1), host.Agent{})
	for i := 1; i < total; i++ {
		if _, err := n.file(id(i)); err != nil {
			t.Fatal(err)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.files) != maxFiles {
		t.Fatalf("%d parsed transcripts kept, want %d", len(n.files), maxFiles)
	}
	if n.files[id(0)] == nil || n.files[id(1)] == nil || n.files[id(total-1)] == nil || n.files[id(2)] != nil {
		t.Fatal("want the watched one, the live one and the newest kept, the oldest offline one dropped")
	}
}
