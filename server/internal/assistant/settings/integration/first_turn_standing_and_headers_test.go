package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type firstTurnStore struct {
	*platformtest.MemStore
	tracks []db.Track
	kinds  []db.TrackKind
}

func (s *firstTurnStore) Tracks(context.Context) ([]db.Track, error)         { return s.tracks, nil }
func (s *firstTurnStore) TrackKinds(context.Context) ([]db.TrackKind, error) { return s.kinds, nil }

type firstTurnDevices struct {
	*fleetTestDevices
	hub *kbVisitorHub
}

func (d firstTurnDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == assistant.DeviceAssistantPrepare {
		var p struct {
			Dir string `json:"dir"`
		}
		_ = json.Unmarshal(params, &p)
		cwd := "/home/user/.persona/assistant"
		if p.Dir != "" {
			cwd = "/home/user/.persona/" + p.Dir
		}
		return json.Marshal(map[string]string{"cwd": cwd})
	}
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}

func (firstTurnDevices) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.TrackSpaces || capability == nodeproto.StartSessionID || capability == nodeproto.VisitorIsolation
}

type fakeMemoryExt struct {
	assistant.ExtensionTools
	mu      sync.Mutex
	gen     uint64
	reads   []extmgr.MemorySourceRead
	onChang []func(context.Context)
	readHit chan struct{}
	queries []string
}

func (f *fakeMemoryExt) MemorySourceReads(_ context.Context, _ extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	f.mu.Lock()
	out := make([]extmgr.MemorySourceRead, len(f.reads))
	copy(out, f.reads)
	hit := f.readHit
	f.mu.Unlock()
	if hit != nil {
		select {
		case hit <- struct{}{}:
		default:
		}
	}
	return out
}

func (f *fakeMemoryExt) MemorySourcesGeneration() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}

func (f *fakeMemoryExt) OnMemorySourcesChanged(fn func(context.Context)) {
	f.mu.Lock()
	f.onChang = append(f.onChang, fn)
	f.mu.Unlock()
}

func (f *fakeMemoryExt) notify(ctx context.Context) {
	f.mu.Lock()
	fns := append([]func(context.Context){}, f.onChang...)
	f.mu.Unlock()
	for _, fn := range fns {
		fn(ctx)
	}
}

func (f *fakeMemoryExt) MemoryRecall(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	f.mu.Lock()
	f.queries = append(f.queries, p.Query)
	f.mu.Unlock()
	return wire.MemoryRecallResult{}, nil
}

func (f *fakeMemoryExt) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}

func requestContextText(t *testing.T, s *assistant.Service, ctx context.Context, machine, session, cwd, query string) string {
	t.Helper()
	raw, err := json.Marshal(assistantwire.ContextParams{
		SessionID: session,
		Cwd:       cwd,
		Query:     query,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := s.NodeAnswer(ctx, machine, assistantwire.MethodContext, raw)
	if err != nil || !handled {
		t.Fatalf("assistant.context(%s): handled=%v err=%v", session, handled, err)
	}
	switch v := out.(type) {
	case assistantwire.ContextResult:
		return v.Text
	default:
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var res assistantwire.ContextResult
		if err := json.Unmarshal(b, &res); err != nil {
			t.Fatal(err)
		}
		return res.Text
	}
}

func TestFirstTurnStandingHeadersRefreshAndCacheResilience(t *testing.T) {
	const machine = "server"
	ctx := t.Context()
	store := &firstTurnStore{
		MemStore: &platformtest.MemStore{},
		kinds: []db.TrackKind{{
			Slug:   "work",
			Title:  "Work",
			Config: json.RawMessage(`{"schema":1,"template":"space","context":"track","supervision":"none","assembly":"track","domain":"work","attention":{"push_cap":"P1","deep_default":"quick","enter_mode":"none"}}`),
		}},
		tracks: []db.Track{{
			Slug:     "work",
			Kind:     "work",
			Title:    "Work",
			Template: "space",
			DirName:  "tracks/work",
		}},
	}
	must(t, store.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": machine, "main": "start-main-1"}))

	fleet := newFleetTestHub(false, assistant.Device{ID: machine, Home: "/home/user", Online: true, Reachable: true})
	fleet.whole = map[string]bool{machine: true}
	hub := &kbVisitorHub{trustSettingsTestHub: fleet.trustSettingsTestHub, during: map[string]func(){}}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: firstTurnDevices{fleetTestDevices: &fleetTestDevices{hub: fleet}, hub: hub},
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(s.Close)

	standingKeep := wire.MemoryEntry{
		ID:       "stand-keep",
		Status:   "active",
		Standing: true,
		Domain:   "work",
		Text:     "Always attach test evidence before closing",
	}
	standingRevoke := wire.MemoryEntry{
		ID:       "stand-revoke",
		Status:   "active",
		Standing: true,
		Domain:   "work",
		Text:     "Temporary release freeze standing rule",
	}
	entityNotify := wire.MemoryEntry{
		ID:       "ent-notify",
		Status:   "active",
		Layer:    "fact",
		Domain:   "work",
		Text:     "Supervision tool rule for notify_user and ask_user closeout",
		Subjects: []string{"notify_user", "ask_user", "supervision_finish"},
	}
	entityAlpha := wire.MemoryEntry{
		ID:       "ent-alpha",
		Status:   "active",
		Layer:    "fact",
		Domain:   "work",
		Text:     "Alpha gateway listens on port 8443",
		Subjects: []string{"alpha-gateway"},
	}

	memExt := &fakeMemoryExt{
		gen:     1,
		readHit: make(chan struct{}, 16),
		reads: []extmgr.MemorySourceRead{{
			Extension: "memory-ext",
			Pages: []wire.MemoryEntriesResult{{
				Tagged:  true,
				Entries: []wire.MemoryEntry{standingKeep, standingRevoke, entityNotify, entityAlpha},
			}},
		}},
	}
	s.SetExtensions(memExt)

	// Warm the memory extension cache deterministically before first-turn checks.
	_ = requestContextText(t, s, ctx, machine, "warmup-main", "/home/user/.persona/assistant", "")
	<-memExt.readHit
	warmed := false
	for range 1000 {
		runtime.Gosched()
		if strings.Contains(requestContextText(t, s, ctx, machine, "warmup-main", "/home/user/.persona/assistant", ""), standingKeep.Text) {
			warmed = true
			break
		}
	}
	if !warmed {
		t.Fatal("warmup-main did not load standing memory into cache")
	}

	// Defect A: first-turn standing memory during Start() must allow trusted starts and fail closed on untrusted/non-owner starts.
	cases := []struct {
		name      string
		params    assistant.StartParams
		sessionID string
		wantRule  bool
	}{
		{
			name:      "trusted owner main",
			sessionID: "start-main-1",
			params:    assistant.StartParams{Text: "hello", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-main-1", Untitled: true},
			wantRule:  true,
		},
		{
			name:      "trusted owner ordinary space",
			sessionID: "start-space-1",
			params:    assistant.StartParams{Text: "hello", MachineID: machine, Cwd: "/home/user/.persona/tracks/work", Space: "work", NewSessionID: "start-space-1", Untitled: true},
			wantRule:  true,
		},
		{
			name:      "trusted channel topic",
			sessionID: "start-channel-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginChannel, OriginRef: "feishu", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-channel-1", Untitled: true},
			wantRule:  true,
		},
		{
			name:      "trusted supervisor task",
			sessionID: "start-task-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginTask, OriginRef: "todo_1", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-task-1", Untitled: true},
			wantRule:  true,
		},
		{
			name:      "blocked external visitor",
			sessionID: "start-visitor-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginChannel, Visitor: true, MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-visitor-1", Untitled: true},
			wantRule:  false,
		},
		{
			name:      "blocked dm visitor",
			sessionID: "start-dm-visitor-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginChannel, DMVisitor: "visitor-root", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-dm-visitor-1", Untitled: true},
			wantRule:  false,
		},
		{
			name:      "blocked inbox twin",
			sessionID: "start-inbox-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginInbox, OriginRef: "item-1", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-inbox-1", Untitled: true},
			wantRule:  false,
		},
		{
			name:      "blocked lark agent",
			sessionID: "start-lark-agent-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginLarkAgent, OriginRef: "lark", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-lark-agent-1", Untitled: true},
			wantRule:  false,
		},
		{
			name:      "blocked extension opened",
			sessionID: "start-ext-1",
			params:    assistant.StartParams{Text: "hello", Origin: assistant.OriginUser, OpenedBy: "ext-plugin", MachineID: machine, Cwd: "/home/user/.persona/assistant", NewSessionID: "start-ext-1", Untitled: true},
			wantRule:  false,
		},
		{
			name:      "blocked guest tools",
			sessionID: "start-guest-1",
			params:    assistant.StartParams{Text: "hello", GuestTools: []string{"reply"}, MachineID: machine, Cwd: "/home/user/.persona/guest", NewSessionID: "start-guest-1", Untitled: true},
			wantRule:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var firstTurnText string
			hub.mu.Lock()
			hub.during[tc.sessionID] = func() {
				firstTurnText = requestContextText(t, s, ctx, machine, tc.sessionID, tc.params.Cwd, "")
			}
			hub.mu.Unlock()
			if _, err := s.Start(ctx, tc.params); err != nil {
				t.Fatalf("Start(%s): %v", tc.name, err)
			}
			gotRule := strings.Contains(firstTurnText, standingKeep.Text)
			if gotRule != tc.wantRule {
				t.Fatalf("%s first-turn standing rule present=%v, want %v\ntext:\n%s", tc.name, gotRule, tc.wantRule, firstTurnText)
			}
		})
	}

	// Defect B: Feishu bot header and supervision prompt header must be stripped before enkeep recall.
	t.Setenv(memrecall.EnvMemoryRecall, "1")
	memExt.mu.Lock()
	memExt.queries = nil
	memExt.mu.Unlock()
	botQuery := prompts.RenderBotMessage(prompts.BotMessage{
		Persona:  true,
		Topic:    true,
		Language: "English",
		Text:     "Check alpha-gateway health",
		Todo:     &prompts.BotTodo{ID: "todo_demo", Title: "Review notify_user and ask_user alerts"},
	})
	botCtx := requestContextText(t, s, ctx, machine, "start-space-1", "/home/user/.persona/tracks/work", botQuery)
	if strings.Contains(botCtx, entityNotify.Text) {
		t.Fatalf("Feishu bot header triggered supervision tool entity rule:\n%s", botCtx)
	}
	memExt.mu.Lock()
	queries := append([]string{}, memExt.queries...)
	memExt.mu.Unlock()
	if len(queries) != 1 || queries[0] != "Check alpha-gateway health" {
		t.Fatalf("enkeep queries after Feishu header = %q, want only the owner text", queries)
	}

	supQuery := prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, Leader: true})
	supCtx := requestContextText(t, s, ctx, machine, "start-space-1", "/home/user/.persona/tracks/work", supQuery)
	if strings.Contains(supCtx, entityNotify.Text) {
		t.Fatalf("supervision system header triggered entity rule:\n%s", supCtx)
	}
	memExt.mu.Lock()
	queries = append([]string{}, memExt.queries...)
	memExt.mu.Unlock()
	if len(queries) != 1 {
		t.Fatalf("supervision header produced another enkeep query: %q", queries)
	}

	// Defect D + C: generation bump with timeout retains previous standing rules; subsequent recovery revokes removed rule immediately.
	openSession := "start-main-1"
	turn1 := requestContextText(t, s, ctx, machine, openSession, "/home/user/.persona/assistant", "")
	if !strings.Contains(turn1, standingKeep.Text) || !strings.Contains(turn1, standingRevoke.Text) {
		t.Fatalf("open session turn 1 missing standing rules:\n%s", turn1)
	}

	// Settings edit bumps generation and memory.entries fails (timeout).
	memExt.mu.Lock()
	memExt.gen = 2
	memExt.reads = []extmgr.MemorySourceRead{{Extension: "memory-ext", Err: errors.New("memory.entries timeout")}}
	memExt.mu.Unlock()
	turn2 := requestContextText(t, s, ctx, machine, openSession, "/home/user/.persona/assistant", "")
	if !strings.Contains(turn2, standingKeep.Text) || !strings.Contains(turn2, standingRevoke.Text) {
		t.Fatalf("generation bump + timeout wiped standing memory:\n%s", turn2)
	}
	<-memExt.readHit
	// After the failed background read commits, standing memory must still be retained.
	turn2After := requestContextText(t, s, ctx, machine, openSession, "/home/user/.persona/assistant", "")
	if !strings.Contains(turn2After, standingKeep.Text) || !strings.Contains(turn2After, standingRevoke.Text) {
		t.Fatalf("standing memory vanished after failed generation read committed:\n%s", turn2After)
	}

	// Extension recovers with standingRevoke removed; NotifyChange refreshes cache and open conversation drops revoked rule immediately.
	memExt.mu.Lock()
	memExt.reads = []extmgr.MemorySourceRead{{
		Extension: "memory-ext",
		Pages: []wire.MemoryEntriesResult{{
			Tagged:  true,
			Entries: []wire.MemoryEntry{standingKeep, entityNotify, entityAlpha},
		}},
	}}
	memExt.mu.Unlock()
	memExt.notify(ctx)
	<-memExt.readHit
	var turn3 string
	for range 1000 {
		runtime.Gosched()
		turn3 = requestContextText(t, s, ctx, machine, openSession, "/home/user/.persona/assistant", "")
		if !strings.Contains(turn3, standingRevoke.Text) {
			break
		}
	}
	if strings.Contains(turn3, standingRevoke.Text) || !strings.Contains(turn3, standingKeep.Text) {
		t.Fatalf("revoked standing rule did not disappear on next turn:\n%s", turn3)
	}

	// Regression lock 1: post-compaction first full snapshot during a memory.entries timeout does not
	// reuse pre-compaction empty cache and still delivers the last retained non-empty standing list.
	hookRaw, err := json.Marshal(assistantwire.ContextParams{
		SessionID:    openSession,
		Cwd:          "/home/user/.persona/assistant",
		RecoveryID:   "compact-e2e-1",
		RecoveryOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, handled, err := s.NodeAnswer(ctx, machine, assistantwire.MethodContext, hookRaw); err != nil || !handled {
		t.Fatalf("compaction recovery_only: handled=%v err=%v", handled, err)
	}
	memExt.mu.Lock()
	memExt.gen = 3
	memExt.reads = []extmgr.MemorySourceRead{{Extension: "memory-ext", Err: errors.New("memory.entries timeout after compaction")}}
	memExt.mu.Unlock()
	postCompactRaw, err := json.Marshal(assistantwire.ContextParams{
		SessionID:       openSession,
		Cwd:             "/home/user/.persona/assistant",
		RecoveryID:      "compact-e2e-1",
		PrepareRecovery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	postCompactOut, handled, err := s.NodeAnswer(ctx, machine, assistantwire.MethodContext, postCompactRaw)
	if err != nil || !handled {
		t.Fatalf("post-compaction context: handled=%v err=%v", handled, err)
	}
	postCompactText := ""
	switch v := postCompactOut.(type) {
	case assistantwire.ContextResult:
		postCompactText = v.Text
	default:
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var res assistantwire.ContextResult
		if err := json.Unmarshal(b, &res); err != nil {
			t.Fatal(err)
		}
		postCompactText = res.Text
	}
	<-memExt.readHit
	if !strings.Contains(postCompactText, standingKeep.Text) || strings.Contains(postCompactText, standingRevoke.Text) {
		t.Fatalf("post-compaction first full snapshot during timeout lost retained standing or revived revoked rule:\n%s", postCompactText)
	}

	// Regression lock 2: when base snapshot overflows livesnapshot.Fit budget (6000 runes) and truncates,
	// standing memory is still appended completely and never trimmed away.
	oversizedDevices := []assistant.Device{{ID: machine, Name: "Primary Server", Home: "/home/user", Online: true, Reachable: true}}
	for i := range 220 {
		oversizedDevices = append(oversizedDevices, assistant.Device{
			ID:        fmt.Sprintf("worker-node-%03d", i),
			Name:      fmt.Sprintf("Oversized Snapshot Fixture Machine %03d", i),
			Home:      "/home/user",
			Online:    true,
			Reachable: true,
		})
	}
	fleet2 := newFleetTestHub(false, oversizedDevices...)
	fleet2.whole = map[string]bool{machine: true}
	hub2 := &kbVisitorHub{trustSettingsTestHub: fleet2.trustSettingsTestHub, during: map[string]func(){}}
	s2 := assistant.New(assistant.Options{
		Hub:     hub2,
		Devices: firstTurnDevices{fleetTestDevices: &fleetTestDevices{hub: fleet2}, hub: hub2},
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(s2.Close)
	memExt2 := &fakeMemoryExt{
		gen:     1,
		readHit: make(chan struct{}, 8),
		reads: []extmgr.MemorySourceRead{{
			Extension: "memory-ext",
			Pages: []wire.MemoryEntriesResult{{
				Tagged:  true,
				Entries: []wire.MemoryEntry{standingKeep},
			}},
		}},
	}
	s2.SetExtensions(memExt2)
	_ = requestContextText(t, s2, ctx, machine, openSession, "/home/user/.persona/assistant", "")
	<-memExt2.readHit
	var truncatedText string
	for range 1000 {
		runtime.Gosched()
		truncatedText = requestContextText(t, s2, ctx, machine, openSession, "/home/user/.persona/assistant", "")
		if strings.Contains(truncatedText, standingKeep.Text) {
			break
		}
	}
	if !strings.Contains(truncatedText, prompts.SnapshotCut()) {
		t.Fatalf("expected livesnapshot.Fit to truncate oversized base snapshot (missing %q):\nlen=%d", prompts.SnapshotCut(), len(truncatedText))
	}
	if !strings.Contains(truncatedText, standingKeep.Text) {
		t.Fatalf("standing memory was dropped when livesnapshot.Fit truncated base snapshot:\n%s", truncatedText)
	}
}

type recallSourceExt struct{ *fakeMemoryExt }

func (*recallSourceExt) MemorySceneConfigured() bool   { return true }
func (*recallSourceExt) LocalPrimaryMemory() bool      { return true }
func (*recallSourceExt) PrimaryMemoryConfigured() bool { return true }
func (e *recallSourceExt) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queries = append(e.queries, p.Query)
	return []extmgr.MemorySourceRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}}
}

func TestContextRecallByMessageSource(t *testing.T) {
	const machine, main, leader, query = "server", "start-main-1", "direction-1", "orchard irrigation schedule"
	ctx := t.Context()
	store := &firstTurnStore{MemStore: &platformtest.MemStore{}}
	must(t, store.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": machine, "main": main, "leaders": []string{leader}}))
	fleet := newFleetTestHub(false, assistant.Device{ID: machine, Home: "/home/user", Online: true, Reachable: true})
	fleet.whole = map[string]bool{machine: true}
	for _, id := range []string{main, leader} {
		fleet.sessions[machine] = append(fleet.sessions[machine], proto.Session{MachineID: machine, SessionID: id, Assistant: true, Cwd: "/home/user/.persona/assistant"})
	}
	hub := &kbVisitorHub{trustSettingsTestHub: fleet.trustSettingsTestHub, during: map[string]func(){}}
	var mu sync.Mutex
	var logs []string
	s := assistant.New(assistant.Options{
		KB:  &knowledge.Options{Dir: t.TempDir()},
		Hub: hub, Devices: firstTurnDevices{fleetTestDevices: &fleetTestDevices{hub: fleet}, hub: hub},
		Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if line := fmt.Sprintf(format, args...); strings.Contains(line, "memory auto_inject") {
				mu.Lock()
				defer mu.Unlock()
				logs = append(logs, line)
			}
		},
	})
	t.Cleanup(s.Close)
	ext := &recallSourceExt{&fakeMemoryExt{gen: 1}}
	s.SetExtensions(ext)
	for _, session := range []string{main, leader} {
		for _, tc := range []struct {
			name, kind string
			reads      int
		}{
			{"supervision", proto.SourceSupervision, 0},
			{"notice", proto.SourceNotice, 0},
			{"user", "", 1},
			{"interjection", "", 1},
			{"quoted owner", proto.SourceConversation, 1},
			{"channel user", proto.SourceExtension, 1},
		} {
			t.Run(session+"/"+tc.name, func(t *testing.T) {
				body := map[string]any{"session_id": session, "query": query}
				if tc.kind != "" {
					body["message_source_kind"] = tc.kind
				}
				raw, err := json.Marshal(body)
				must(t, err)
				_, handled, err := s.NodeAnswer(ctx, machine, assistantwire.MethodContext, raw)
				if !handled || err != nil {
					t.Fatalf("handled=%v err=%v", handled, err)
				}
				ext.mu.Lock()
				queries := ext.queries
				reads := len(queries)
				ext.queries = nil
				ext.mu.Unlock()
				mu.Lock()
				defer mu.Unlock()
				t.Logf("reads=%d logs=%v", reads, logs)
				if reads != tc.reads || reads == 1 && queries[0] != query {
					t.Errorf("queries = %q, want %d reads of the original query", queries, tc.reads)
				}
				if len(logs) != 1 || strings.Contains(logs[0], "orchard") || strings.Contains(logs[0], "reason=system_message") != (tc.reads == 0) {
					t.Errorf("unexpected recall trace: %v", logs)
				}
				logs = nil
			})
		}
	}
}
