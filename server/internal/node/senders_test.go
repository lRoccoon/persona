package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

var sendersT0 = time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)

// sendersWindow is the first 24 runes of words without whitespace, as owner_messages asks with.
func sendersWindow(words string) string {
	r := []rune(senderSquash(words, 1<<20))
	return string(r[:min(len(r), 24)])
}

// claudeToolLine is one Claude Code transcript line with a tool call.
func claudeToolLine(t *testing.T, at time.Time, cwd, tool string, input map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "assistant", "timestamp": at.Format(time.RFC3339Nano), "cwd": cwd,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": tool, "input": input}}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func sendersWrite(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sendersAppend(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "")); err != nil {
		t.Fatal(err)
	}
}

func sendersQuery(t *testing.T, x *senderIndex, roots senderRoots, lines ...proto.SenderQuery) proto.SendersResult {
	t.Helper()
	req := proto.SendersRequest{Lines: lines}
	if !req.Valid() {
		t.Fatalf("invalid request %+v", req)
	}
	return x.query(context.Background(), req, roots, sendersT0.Add(time.Hour))
}

func senderOf(res proto.SendersResult, id string) (proto.SenderMatch, bool) {
	for _, s := range res.Senders {
		if s.Key == id {
			return s, true
		}
	}
	return proto.SenderMatch{}, false
}

// A lane's herdr prompt, typed inline or read from the file it wrote first, names that lane's session, its tool, the
// pane it aimed at and the delay, from Claude Code's and Codex's transcripts both; the answer never carries the words.
func TestSendersNameTheSessionNeverTheWords(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, ".claude", "projects")
	codexSessions := filepath.Join(home, ".codex", "sessions")
	roots := senderRoots{claude: []string{projects}, codex: []string{codexSessions}}
	inline := "车道 relay：PR 已合并，门槛全过，等部署后再核对一次计数。"
	fromFile := "Lane web: the build is green and the screenshots are in the PR body."
	codexWords := "Lane api: migration done, nothing else changed on the hub."
	msg := filepath.Join(home, "lane", "msg.txt")
	sendersWrite(t, filepath.Join(projects, "-home-lane", "lane-session.jsonl"),
		claudeToolLine(t, sendersT0.Add(-time.Minute), filepath.Join(home, "lane"), "Bash", map[string]any{"command": `herdr agent prompt w1:p2 "` + inline + `"`}),
		claudeToolLine(t, sendersT0.Add(4*time.Minute), filepath.Join(home, "lane"), "Write", map[string]any{"file_path": msg, "content": fromFile}),
		claudeToolLine(t, sendersT0.Add(5*time.Minute), filepath.Join(home, "lane"), "Bash", map[string]any{"command": `herdr agent prompt w1:p3 "$(cat msg.txt)"`}),
	)
	thread := "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	args, _ := json.Marshal(map[string]any{"cmd": "herdr pane run w2:p1 '" + codexWords + "'"})
	sendersWrite(t, filepath.Join(codexSessions, "2026", "11", "25", "rollout-2026-11-25T08-50-00-"+thread+".jsonl"),
		`{"timestamp":"2026-11-25T08:50:00Z","type":"session_meta","payload":{"id":"`+thread+`","cwd":"/home/u/api"}}`+"\n",
		fmt.Sprintf(`{"timestamp":"2026-11-25T09:09:58Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c1","arguments":%q}}`+"\n", string(args)),
	)
	var x senderIndex
	res := sendersQuery(t, &x, roots,
		proto.SenderQuery{Key: "inline", At: sendersT0, Session: "main", Windows: []string{sendersWindow(inline)}, Lookback: 1800},
		proto.SenderQuery{Key: "file", At: sendersT0.Add(5*time.Minute + time.Second), Session: "main", Windows: []string{sendersWindow(fromFile)}, Lookback: 1800},
		proto.SenderQuery{Key: "codex", At: sendersT0.Add(10 * time.Minute), Session: "other", Windows: []string{sendersWindow(codexWords)}, Lookback: 1800},
		proto.SenderQuery{Key: "nobody", At: sendersT0, Session: "main", Windows: []string{sendersWindow("Words nobody's call carried at all, typed by hand.")}, Lookback: 1800},
	)
	for id, want := range map[string]proto.SenderMatch{
		"inline": {Key: "inline", Session: "lane-session", Tool: "Bash", Pane: "w1:p2", DelayMS: 60000},
		"file":   {Key: "file", Session: "lane-session", Tool: "Bash", Pane: "w1:p3", DelayMS: 1000},
		"codex":  {Key: "codex", Session: thread, Tool: "exec_command", Pane: "w2:p1", DelayMS: 2000},
	} {
		if got, ok := senderOf(res, id); !ok || got != want {
			t.Errorf("%s: got %+v (found %v), want %+v", id, got, ok, want)
		}
	}
	if _, ok := senderOf(res, "nobody"); ok {
		t.Error("a line no call carried has a sender")
	}
	raw, _ := json.Marshal(res)
	for _, words := range []string{inline, fromFile, codexWords} {
		if strings.Contains(string(raw), sendersWindow(words)) || strings.Contains(string(raw), words[:12]) {
			t.Fatalf("the answer carries a transcript's words: %s", raw)
		}
	}
}

// Only another session's call, made before the line within its lookback, counts; a space's session (Health) is never
// a sender; of two senders the one aimed at the receiver's pane wins, else the latest.
func TestSendersRules(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	roots := senderRoots{claude: []string{projects}}
	words := "Lane docs: the guide is rewritten, links checked, nothing else touched."
	send := func(at time.Time, pane string) string {
		return claudeToolLine(t, at, "/home/u/code", "Bash", map[string]any{"command": "herdr agent prompt " + pane + " '" + words + "'"})
	}
	sendersWrite(t, filepath.Join(projects, "-p", "older.jsonl"), send(sendersT0.Add(-10*time.Minute), "w1:pA"))
	sendersWrite(t, filepath.Join(projects, "-p", "newer.jsonl"), send(sendersT0.Add(-2*time.Minute), "w1:pB"))
	sendersWrite(t, filepath.Join(projects, "-p", "receiver.jsonl"), send(sendersT0.Add(-time.Minute), "w1:pA"))
	sendersWrite(t, filepath.Join(projects, "-p", "late.jsonl"), send(sendersT0.Add(time.Minute), "w1:pA"))
	sendersWrite(t, filepath.Join(projects, "-h", "health.jsonl"),
		claudeToolLine(t, sendersT0.Add(-30*time.Second), filepath.Join(home, ".persona", "health"), "Bash", map[string]any{"command": "herdr agent prompt w1:pA '" + words + "'"}))
	w := []string{sendersWindow(words)}
	var x senderIndex
	res := sendersQuery(t, &x, roots,
		proto.SenderQuery{Key: "pane A", At: sendersT0, Session: "receiver", Pane: "w1:pA", Windows: w, Lookback: 1800},
		proto.SenderQuery{Key: "no pane", At: sendersT0, Session: "receiver", Windows: w, Lookback: 1800},
		proto.SenderQuery{Key: "short lookback", At: sendersT0, Session: "receiver", Pane: "w1:pA", Windows: w, Lookback: 300},
	)
	for id, want := range map[string]string{"pane A": "older", "no pane": "newer", "short lookback": "newer"} {
		if got, ok := senderOf(res, id); !ok || got.Session != want {
			t.Errorf("%s: got %+v (found %v), want %s", id, got, ok, want)
		}
	}
}

// A shell command escapes the quotes in the words it sends: the words still match without the escapes.
func TestSendersReadThroughShellEscapes(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	words := `Lane cli: the "--json" flag now prints one object per line, as asked.`
	escaped := strings.ReplaceAll(words, `"`, `\"`)
	sendersWrite(t, filepath.Join(projects, "-p", "lane.jsonl"),
		claudeToolLine(t, sendersT0.Add(-3*time.Second), "/home/u/cli", "Bash", map[string]any{"command": `tmux send-keys -t main:1 "` + escaped + `" Enter`}))
	var x senderIndex
	r := []rune(senderSquash(words, 1<<20))
	mid := string(r[10:34]) // a run with a quote in it
	res := sendersQuery(t, &x, senderRoots{claude: []string{projects}},
		proto.SenderQuery{Key: "l", At: sendersT0, Session: "receiver", Windows: []string{mid}, Lookback: 120})
	if got, ok := senderOf(res, "l"); !ok || got.Tool != "Bash" || got.Pane != "main:1" {
		t.Fatalf("got %+v (found %v)", got, ok)
	}
}

// A second query reads nothing it read before: a file that did not change is not opened, one that grew is read from
// where the last read stopped, one that was rewritten from its start.
func TestSendersReadOnlyWhatChanged(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	roots := senderRoots{claude: []string{projects}}
	lane := filepath.Join(projects, "-p", "lane.jsonl")
	first := "Lane one: first report, the tests pass and the PR is open."
	second := "Lane one: second report, merged and the branch is deleted."
	sendersWrite(t, lane, claudeToolLine(t, sendersT0.Add(-time.Minute), "/home/u", "Bash", map[string]any{"command": "herdr agent prompt w1:p2 '" + first + "'"}))
	sendersWrite(t, filepath.Join(projects, "-p", "quiet.jsonl"), `{"type":"user","timestamp":"2026-11-25T08:00:00Z"}`+"\n")
	q := func(id, words string, at time.Time) proto.SenderQuery {
		return proto.SenderQuery{Key: id, At: at, Session: "main", Windows: []string{sendersWindow(words)}, Lookback: 1800}
	}
	var x senderIndex
	res := sendersQuery(t, &x, roots, q("1", first, sendersT0))
	if _, ok := senderOf(res, "1"); !ok || res.Stats.Read != 2 || res.Stats.Bytes == 0 {
		t.Fatalf("first query %+v", res)
	}
	res = sendersQuery(t, &x, roots, q("1", first, sendersT0))
	if _, ok := senderOf(res, "1"); !ok || res.Stats.Read != 0 || res.Stats.Bytes != 0 {
		t.Fatalf("an unchanged disk was read again: %+v", res.Stats)
	}
	added := claudeToolLine(t, sendersT0.Add(9*time.Minute), "/home/u", "Bash", map[string]any{"command": "herdr agent prompt w1:p2 '" + second + "'"})
	sendersAppend(t, lane, added)
	res = sendersQuery(t, &x, roots, q("1", first, sendersT0), q("2", second, sendersT0.Add(10*time.Minute)))
	if _, ok := senderOf(res, "2"); !ok || res.Stats.Read != 1 || res.Stats.Bytes != int64(len(added)) {
		t.Fatalf("after an append %+v", res)
	}
	sendersWrite(t, lane, claudeToolLine(t, sendersT0.Add(-time.Minute), "/home/u", "Bash", map[string]any{"command": "echo rewritten"}))
	res = sendersQuery(t, &x, roots, q("1", first, sendersT0))
	if _, ok := senderOf(res, "1"); ok {
		t.Fatalf("a rewritten file kept its old calls: %+v", res)
	}
}

func TestSendersRequestBounds(t *testing.T) {
	ok := proto.SenderQuery{Key: "a", At: sendersT0, Windows: []string{"abc"}, Lookback: 60}
	for name, req := range map[string]proto.SendersRequest{
		"no lines":       {},
		"no id":          {Lines: []proto.SenderQuery{{At: sendersT0, Windows: []string{"abc"}, Lookback: 60}}},
		"no window":      {Lines: []proto.SenderQuery{{Key: "a", At: sendersT0, Lookback: 60}}},
		"four windows":   {Lines: []proto.SenderQuery{{Key: "a", At: sendersT0, Windows: []string{"a", "b", "c", "d"}, Lookback: 60}}},
		"no lookback":    {Lines: []proto.SenderQuery{{Key: "a", At: sendersT0, Windows: []string{"abc"}}}},
		"too many lines": {Lines: make([]proto.SenderQuery, proto.SendersMaxLines+1)},
	} {
		if req.Valid() {
			t.Errorf("%s was valid", name)
		}
	}
	if !(proto.SendersRequest{Lines: []proto.SenderQuery{ok}}).Valid() {
		t.Error("a good request was refused")
	}
	n, _ := testNode(t)
	if _, err := n.handleMethod(context.Background(), proto.MethodSessionsSenders, json.RawMessage(`{"lines":[]}`)); err == nil {
		t.Error("an empty request was answered")
	}
	res, err := n.handleMethod(context.Background(), proto.MethodSessionsSenders, json.RawMessage(`{"lines":[{"key":"a","at":"2026-11-25T09:00:00Z","session":"s","windows":["abcdef"],"lookback_s":60}]}`))
	if got, ok := res.(proto.SendersResult); err != nil || !ok || !got.Stats.Complete {
		t.Errorf("through the method table: %#v, %v", res, err)
	}
}

// A large file read for the first time is read from the window's place in it, not from its beginning; a later query
// for an earlier window reads only the part before, and finds a sender there.
func TestSendersSeekToTheWindow(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	path := filepath.Join(projects, "-p", "long.jsonl")
	filler := strings.Repeat("x", 2000)
	oldWords := "Lane old: the first report, long before the window we ask about now."
	newWords := "Lane new: the latest report, inside the window we ask about first."
	var lines []string
	at := sendersT0.Add(-72 * time.Hour)
	for i := 0; i < 2000; i++ { // about 4 MB, one line a minute
		if i == 100 {
			lines = append(lines, claudeToolLine(t, at, "/home/u", "Bash", map[string]any{"command": "herdr agent prompt w1:p2 '" + oldWords + "'"}))
		}
		lines = append(lines, fmt.Sprintf(`{"type":"user","message":{"content":%q},"timestamp":%q}`+"\n", filler, at.Format(time.RFC3339Nano)))
		at = at.Add(2 * time.Minute)
	}
	lines = append(lines, claudeToolLine(t, sendersT0.Add(-time.Minute), "/home/u", "Bash", map[string]any{"command": "herdr agent prompt w1:p2 '" + newWords + "'"}))
	sendersWrite(t, path, lines...)
	info, _ := os.Stat(path)
	var x senderIndex
	roots := senderRoots{claude: []string{projects}}
	res := sendersQuery(t, &x, roots, proto.SenderQuery{Key: "new", At: sendersT0, Session: "main", Windows: []string{sendersWindow(newWords)}, Lookback: 1800})
	if _, ok := senderOf(res, "new"); !ok || res.Stats.Bytes >= info.Size()/4 {
		t.Fatalf("read %d of %d bytes for a window at the end: %+v", res.Stats.Bytes, info.Size(), res)
	}
	first := res.Stats.Bytes
	oldAt := sendersT0.Add(-72*time.Hour + 200*time.Minute + time.Second)
	res = sendersQuery(t, &x, roots, proto.SenderQuery{Key: "old", At: oldAt, Session: "main", Windows: []string{sendersWindow(oldWords)}, Lookback: 1800})
	if _, ok := senderOf(res, "old"); !ok || first+res.Stats.Bytes > info.Size()+1<<20 {
		t.Fatalf("an earlier window: %+v (read %d before)", res, first)
	}
	res = sendersQuery(t, &x, roots, proto.SenderQuery{Key: "new", At: sendersT0, Session: "main", Windows: []string{sendersWindow(newWords)}, Lookback: 1800})
	if _, ok := senderOf(res, "new"); !ok || res.Stats.Bytes != 0 {
		t.Fatalf("both parts read, then: %+v", res)
	}
}

// What was read is kept on disk, owner-only: after a restart a query reads nothing that did not change.
func TestSendersCacheOutlivesARestart(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	words := "Lane cache: the report that should be found again without reading."
	sendersWrite(t, filepath.Join(projects, "-p", "lane.jsonl"),
		claudeToolLine(t, sendersT0.Add(-time.Minute), "/home/u", "Bash", map[string]any{"command": "herdr agent prompt w1:p2 '" + words + "'"}))
	roots := senderRoots{claude: []string{projects}}
	q := proto.SenderQuery{Key: "l", At: sendersT0, Session: "main", Windows: []string{sendersWindow(words)}, Lookback: 1800}
	cache := filepath.Join(dir, "persona", sendersCacheFile)
	first := sendersQuery(t, &senderIndex{path: cache}, roots, q)
	if _, ok := senderOf(first, "l"); !ok || first.Stats.Read != 1 {
		t.Fatalf("first %+v", first)
	}
	info, err := os.Stat(cache)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache %v %v", info, err)
	}
	again := sendersQuery(t, &senderIndex{path: cache}, roots, q) // a new process
	if got, ok := senderOf(again, "l"); !ok || again.Stats.Read != 0 || again.Stats.Bytes != 0 || got != first.Senders[0] {
		t.Fatalf("after a restart %+v, first %+v", again, first)
	}
	if err := os.WriteFile(cache, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := sendersQuery(t, &senderIndex{path: cache}, roots, q); res.Stats.Read != 1 {
		t.Fatalf("an unreadable cache was trusted: %+v", res)
	}
}

// findSenders is the node's one matcher for its own callers: queries built with proto.SenderQueryFor, the same answer
// as the method, and lines it cannot look for left out rather than refused.
func TestFindSendersForNodeCallers(t *testing.T) {
	n, home := testNode(t)
	projects := filepath.Join(home, ".claude", "projects")
	words := "Lane report: the owner-line queue drains on reconnect, tested twice."
	sendersWrite(t, filepath.Join(projects, "-p", "lane.jsonl"),
		claudeToolLine(t, sendersT0.Add(-20*time.Second), "/home/u", "Bash", map[string]any{"command": "herdr pane run w1:p4 '" + words + "'"}))
	q, ok := proto.SenderQueryFor("line-1", sendersT0, "receiver", "w1:p4", words)
	if !ok {
		t.Fatal("no query for a full line")
	}
	if _, ok := proto.SenderQueryFor("short", sendersT0, "receiver", "", "ok ok"); ok {
		t.Fatal("a line too short to tell was given a query")
	}
	var x senderIndex
	roots := senderRoots{claude: []string{projects}}
	direct := x.query(context.Background(), proto.SendersRequest{Lines: []proto.SenderQuery{q}}, roots, sendersT0.Add(time.Hour))
	got := n.findSenders(context.Background(), []proto.SenderQuery{q, {Key: "no windows", At: sendersT0, Lookback: 60}})
	if len(got.Senders) != 1 || got.Senders[0] != (proto.SenderMatch{Key: "line-1", Session: "lane", Tool: "Bash", Pane: "w1:p4", DelayMS: 20000}) ||
		len(direct.Senders) != 1 || direct.Senders[0] != got.Senders[0] {
		t.Fatalf("findSenders %+v, query %+v", got, direct)
	}
}

// Complete says whether every transcript in the window was read through: a last line still being written (no newline
// yet) leaves it false, and the next query, once the line is whole, reads on from where this one stopped.
func TestSendersCompleteOnlyWhenEverythingWasRead(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	path := filepath.Join(projects, "-p", "lane.jsonl")
	words := "Lane partial: this report is still being written when the search reads."
	line := claudeToolLine(t, sendersT0.Add(-time.Second), "/home/u", "Bash", map[string]any{"command": "herdr agent prompt w1:p2 '" + words + "'"})
	sendersWrite(t, path, line[:len(line)/2])
	roots := senderRoots{claude: []string{projects}}
	q := proto.SenderQuery{Key: "l", At: sendersT0, Session: "main", Windows: []string{sendersWindow(words)}, Lookback: 1800}
	var x senderIndex
	res := sendersQuery(t, &x, roots, q)
	if res.Stats.Complete || len(res.Senders) != 0 {
		t.Fatalf("a half-written line: %+v", res)
	}
	sendersAppend(t, path, line[len(line)/2:])
	res = sendersQuery(t, &x, roots, q)
	if !res.Stats.Complete || len(res.Senders) != 1 {
		t.Fatalf("the whole line: %+v", res)
	}
}

// A lane that sends through its own wrapper script (a Bash call running a .sh file whose content runs herdr or tmux)
// is a sender, the message inline in the call or written to a file there; a script that sends nothing, one that is
// gone, and one named through a variable are not (#25394).
func TestSendersThroughAWrapperScript(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	roots := senderRoots{claude: []string{projects}}
	lane := filepath.Join(home, "lane")
	sendersWrite(t, filepath.Join(lane, "send-main.sh"), "#!/bin/bash\npane=$(herdr agent list | pick)\nherdr agent prompt \"$pane\" \"$(cat \"$1\")\"\n")
	sendersWrite(t, filepath.Join(home, "lane-send.sh"), "#!/bin/bash\nprintf '%s' \"$2\" | tmux load-buffer - && tmux paste-buffer -t \"$1\"\ntmux send-keys -t \"$1\" Enter\n")
	sendersWrite(t, filepath.Join(lane, "notify.sh"), "#!/bin/bash\necho \"$*\" >> notes.log\n")
	viaFile := "Lane cards: the rounded corners are merged, screenshots on the PR, please look."
	inline := "pHT to p1: the dry run found more rows than expected, stopped as you asked."
	notSent := "Lane logs: a note kept for myself only, written to a log and never sent."
	gone := "Lane gone: this script was deleted, so nothing on disk says it sends."
	sendersWrite(t, filepath.Join(projects, "-lane", "lane-a.jsonl"),
		claudeToolLine(t, sendersT0.Add(-40*time.Second), lane, "Bash", map[string]any{"command": "cat > msg.txt <<'EOF'\n" + viaFile + "\nEOF\nbash send-main.sh msg.txt"}),
		claudeToolLine(t, sendersT0.Add(-30*time.Second), lane, "Bash", map[string]any{"command": "bash " + filepath.Join(home, "lane-send.sh") + " p1 '" + inline + "'"}),
		claudeToolLine(t, sendersT0.Add(-20*time.Second), lane, "Bash", map[string]any{"command": "./notify.sh '" + notSent + "'"}),
		claudeToolLine(t, sendersT0.Add(-10*time.Second), lane, "Bash", map[string]any{"command": "bash /nowhere/send.sh p1 '" + gone + "'"}),
	)
	q := func(key, words string) proto.SenderQuery {
		return proto.SenderQuery{Key: key, At: sendersT0, Session: "main", Windows: []string{sendersWindow(words)}, Lookback: 1800}
	}
	var x senderIndex
	res := sendersQuery(t, &x, roots, q("file", viaFile), q("inline", inline), q("not sent", notSent), q("gone", gone))
	for _, id := range []string{"file", "inline"} {
		if got, ok := senderOf(res, id); !ok || got.Session != "lane-a" || got.Tool != "Bash" {
			t.Errorf("%s: got %+v (found %v), want lane-a's Bash call", id, got, ok)
		}
	}
	for _, id := range []string{"not sent", "gone"} {
		if got, ok := senderOf(res, id); ok {
			t.Errorf("%s: a call through a script that sends nothing is a sender: %+v", id, got)
		}
	}
}
