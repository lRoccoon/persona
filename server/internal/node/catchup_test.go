package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// hubEnd wires n.peer to a fake hub that records every session.items event.
type hubEnd struct {
	mu      sync.Mutex
	items   []proto.Item
	batches []pushed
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

func withHub(t *testing.T, n *Node) *hubEnd {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	end := &hubEnd{}
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event != "session.items" {
			return
		}
		var p struct {
			Items   []proto.Item `json:"items"`
			History string       `json:"history"`
			FromSeq int          `json:"from_seq"`
			ToSeq   int          `json:"to_seq"`
		}
		_ = json.Unmarshal(params, &p)
		end.mu.Lock()
		end.items = append(end.items, p.Items...)
		end.batches = append(end.batches, pushed{len(p.Items), p.History, p.FromSeq, p.ToSeq})
		end.mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return end
}

// shortTempDir is a temporary directory under /tmp, short enough for the Unix sockets a runner binds under it
// (<home>/.persona/run/runners/<conversation id>.sock.boot, and the mirror under <HOME>/.cache when that is too long).
// sun_path holds 108 bytes on Linux and 104 on macOS; t.TempDir() carries the test's name and sits under TMPDIR, which
// is long on macOS and under the server test runner (/tmp/pst-…/tmp). Like t.TempDir(), its removal must succeed: a
// process still writing there when the test ends is a failure, not a leftover.
//
// Like t.TempDir() too, every directory a test gets is removed by one cleanup, registered at the test's first call:
// cleanups run last-registered first, and the node fixture calls it before it registers its stop, so the removal runs
// after the node's conversations have stopped, even for a directory the test asks for later (a second fakeClaudeHome
// once the node exists). One cleanup per directory removed such a later one first, while the runner of a conversation
// stopping in it was still writing its exit record there (TestAssistantNewPrivateProfileMustBeSignedIn).
func shortTempDir(t testing.TB) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return t.TempDir()
	}
	dir, err := os.MkdirTemp("/tmp", "pn")
	if err != nil {
		t.Fatal(err)
	}
	v, registered := shortTempDirs.LoadOrStore(t, &shortDirs{})
	dirs := v.(*shortDirs)
	dirs.mu.Lock()
	dirs.list = append(dirs.list, dir)
	dirs.mu.Unlock()
	if !registered {
		t.Cleanup(func() {
			shortTempDirs.Delete(t)
			dirs.mu.Lock()
			list := dirs.list
			dirs.mu.Unlock()
			for _, dir := range list {
				if err := os.RemoveAll(dir); err != nil {
					t.Errorf("shortTempDir cleanup: %v", err)
				}
			}
		})
	}
	return dir
}

// shortTempDirs holds each running test's shortTempDir directories (testing.TB → *shortDirs) until its cleanup.
var shortTempDirs sync.Map

type shortDirs struct {
	mu   sync.Mutex
	list []string
}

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
	return n, home
}

// testNodeBeforePrepareHome is testNode with no state directory made in home yet: its data directory is the one
// identity.DataDir names, <home>/.persona, but nothing is there. Tests that lay out the state directory themselves (a
// custom PERSONA_HOME, the former name with or without an alias, a link, none at all) start from it.
func testNodeBeforePrepareHome(t testing.TB) (*Node, string) {
	t.Helper()
	// t.TempDir registers the removal of all the test's temporary directories at its first call, and cleanups run
	// last-registered first. Called here, before the stop registered below, that removal runs after every conversation
	// has stopped, whatever directory a test hands its conversations later.
	_ = t.TempDir()
	home := shortTempDir(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), paths: map[string]string{}, files: map[string]*transcript.File{}, procs: map[string]*assistantProc{},
		agents: map[string]host.Agent{}, watches: map[string]*watch{}, state: &stateFile{Sessions: map[string]sessionState{}},
		// The scripted shell is ready as soon as the fake creates it. Tests of shell readiness opt back into
		// observation with watchShell (shellsettle_test.go).
		shellSettled: true, readyPoll: 20 * time.Millisecond}
	t.Cleanup(n.resumeWait.Wait)
	t.Cleanup(n.starts.close)
	// A runner outlives the node that started it (that is how a conversation survives the node's restart), so a
	// conversation a test leaves running would keep its runner going after the test, writing into home while it is
	// removed, and after the test binary too. Before home goes, the cache runners close and every runner-hosted
	// conversation stops, and is waited for. Cleanups the test registers itself run before this one.
	t.Cleanup(func() {
		n.cacheWarmPool().close()
		n.stopHostedAssistants()
	})
	return n, home
}

// stopHostedAssistants stops every runner-hosted conversation n has, current, spare or retired, and waits until they
// have exited (stopAndWait). Only those, and only through their runner: the process of a test's fake assistant can be
// any process (one test gives it its parent's pid), and stopping it directly would signal that process's group.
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
	for _, p := range n.procs {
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
	n.mu.Lock()
	n.agents[id(1)] = host.Agent{}
	n.mu.Unlock()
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
