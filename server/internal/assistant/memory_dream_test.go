package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMemoryDreamUsesOnlyNewUserText(t *testing.T) {
	const legacyWake = "⏰（Persona 叫醒你，第 1 次）你上一轮停下时说在等「检查完成」" // i18n-ignore: legacy injected prompt
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "older"},
		{Seq: 2, Role: "user", Kind: proto.KindText, Text: "first"},
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "automation", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "reply"},
		{Seq: 5, Role: "user", Kind: proto.KindText, Text: "tool result", ToolUseID: "tool"},
		{Seq: 6, Role: "user", Kind: proto.KindText, Text: "second"},
		{Seq: 7, Role: "user", Kind: proto.KindText, Text: "truncated", FullSize: 42},
		{Seq: 8, Role: "user", Kind: proto.KindText, Text: legacyWake, ClientMsgID: "typed-by-user"},
		{Seq: 9, Role: "user", Kind: proto.KindText, Text: "new wake-up text", Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "wake"}},
		{Seq: 10, Role: "user", Kind: proto.KindText, Text: legacyWake},
		{Seq: 11, Role: "user", Kind: proto.KindText, Text: "relayed from another chat", From: "worker"},
	}
	messages, seq := memoryDreamMessages(items, 1)
	if !reflect.DeepEqual(messages, []string{"first", "second", legacyWake}) || seq != 8 {
		t.Fatalf("messages = %q, seq = %d", messages, seq)
	}
}

func TestMemoryDreamDefersMessagesWithoutSkippingTheirSequence(t *testing.T) {
	first := strings.Repeat("a", 2800)
	waiting := strings.Repeat("b", 1000)
	var items []proto.Item
	for seq := 1; seq <= 4; seq++ {
		items = append(items, proto.Item{Seq: seq, Role: "user", Kind: proto.KindText, Text: first})
	}
	items = append(items,
		proto.Item{Seq: 5, Role: "user", Kind: proto.KindText, Text: waiting},
		proto.Item{Seq: 6, Role: "user", Kind: proto.KindText, Text: "later but shorter"},
	)
	batch, seq := memoryDreamMessages(items, 0)
	if len(batch) != 4 || seq != 4 {
		t.Fatalf("first pass: %d messages, checkpoint %d", len(batch), seq)
	}
	batch, seq = memoryDreamMessages(items, seq)
	if !reflect.DeepEqual(batch, []string{waiting, "later but shorter"}) || seq != 6 {
		t.Fatalf("second pass: %d messages, checkpoint %d", len(batch), seq)
	}
}

func TestMemoryDreamIncludesExcerptOfAnOversizedMessage(t *testing.T) {
	prefix := strings.Repeat("a", memoryDreamMessageBytes-len(memoryDreamExcerptSuffix)-1)
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: prefix + "\u754c followed by more words that do not fit in this excerpt"},
		{Seq: 2, Role: "user", Kind: proto.KindText, Text: "next"},
	}
	batch, seq := memoryDreamMessages(items, 0)
	if !reflect.DeepEqual(batch, []string{prefix + memoryDreamExcerptSuffix, "next"}) || seq != 2 {
		t.Fatalf("unexpected batch of %d messages at checkpoint %d", len(batch), seq)
	}
}

type dreamTestHub struct {
	*fakeHub
	reads  int
	writes []struct {
		Cwd     string
		Content string
	}
}

func (h *dreamTestHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method != DeviceAssistantMemory {
		return h.fakeHub.DeviceCall(ctx, p)
	}
	var op struct {
		Op      string
		Cwd     string
		Content string
	}
	if err := json.Unmarshal(p.Params, &op); err != nil {
		return nil, err
	}
	if op.Op == "dream-read" {
		h.reads++
		return json.RawMessage(`{"note":null,"index":""}`), nil
	}
	h.writes = append(h.writes, struct {
		Cwd     string
		Content string
	}{op.Cwd, op.Content})
	return json.RawMessage(`{"ok":true}`), nil
}

func TestMemoryDreamProcessesIdleMainOnce(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Online: true, Home: "/home/example"}}
	f.sessions["server"] = []proto.Session{{SessionID: "main", Assistant: true, Status: proto.StatusDone}}
	f.items = []proto.Item{{Seq: 6, Role: "user", Kind: proto.KindText, Text: "Automated reminder", Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "wake"}}}
	f.judge = `{"body":"Prefers tea."}`
	h := &dreamTestHub{fakeHub: f}
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.MachineID = "main", "server", "server"
	})
	s.memoryDream(ctx)
	if f.judged != 0 {
		t.Fatal("disabled dreaming called the model")
	}
	f.mu.Lock()
	f.hello.Assistant.MemoryDreaming = true
	f.mu.Unlock()
	s.memoryDream(ctx)
	if f.judged != 0 || len(h.writes) != 0 {
		t.Fatal("a transcript with only injected text triggered memory dreaming")
	}
	f.items = append(f.items, proto.Item{Seq: 7, Role: "user", Kind: proto.KindText, Text: "I always prefer tea."})
	s.memoryDream(ctx)
	s.memoryDream(ctx)
	calls := f.judged
	if calls != 1 || len(h.writes) != 1 || h.writes[0].Content != "Prefers tea." || h.writes[0].Cwd == "" {
		t.Fatalf("model calls = %d, writes = %+v", calls, h.writes)
	}
}

func TestMemoryDreamRecordsNoNewInputWithoutMovingCheckpoint(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Online: true, Home: "/home/example"}}
	f.sessions["server"] = []proto.Session{{SessionID: "main", Assistant: true, Status: proto.StatusDone}}
	f.hello.Assistant.MemoryDreaming = true
	f.judge = `{"body":""}`
	h := &dreamTestHub{fakeHub: f}
	st := &memStore{}
	s := newServiceOnOpts(t, f, st, Options{Hub: h, Logf: func(string, ...any) {}})
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.MachineID = "main", "server", "server"
	})
	before := memoryDreamProgress{
		Machine: "server", Session: "main", Seq: 10, History: "transcript",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}
	if err := st.PutSetting(ctx, memoryDreamKey, before); err != nil {
		t.Fatal(err)
	}
	items := []proto.Item{
		{Seq: 10, Role: "user", Kind: proto.KindText, Text: "Already processed"},
		{Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "A reply"},
		{Seq: 12, Role: "user", Kind: proto.KindText, Text: "An automated wake", Wake: true},
	}
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"history": before.History, "items": items}, nil
	})
	s.memoryDream(ctx)
	s.memoryDream(ctx)
	var after memoryDreamProgress
	if _, err := st.Setting(ctx, memoryDreamKey, &after); err != nil {
		t.Fatal(err)
	}
	if h.reads != 0 || f.judged != 0 || len(h.writes) != 0 || after != before {
		t.Fatalf("quiet pass: memory reads=%d, model calls=%d, writes=%d, progress=%+v", h.reads, f.judged, len(h.writes), after)
	}
	items = append(items, proto.Item{Seq: 13, Role: "user", Kind: proto.KindText, Text: "A new preference"})
	s.memoryDream(ctx)
	if _, err := st.Setting(ctx, memoryDreamKey, &after); err != nil {
		t.Fatal(err)
	}
	if h.reads != 1 || f.judged != 1 || after.Seq != 13 {
		t.Fatalf("new input: memory reads=%d, model calls=%d, progress=%+v", h.reads, f.judged, after)
	}
}

func TestMemoryDreamTracksTranscriptHistory(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Online: true, Home: "/home/example"}}
	f.sessions["server"] = []proto.Session{{SessionID: "main", Assistant: true, Status: proto.StatusDone}}
	f.hello.Assistant.MemoryDreaming = true
	f.judge = `{"body":""}`
	st := &memStore{}
	h := &dreamTestHub{fakeHub: f}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(v *Settings) { v.Main, v.MainMachineID, v.MachineID = "main", "server", "server" })
	for _, tc := range []struct {
		name, answer, wantHistory string
		seq, wantSeq              int
	}{
		{"changed transcript", "replacement", "replacement", 2, 2},
		{"older node omits history", "", "original", 101, 101},
		{"same transcript", "original", "original", 2, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := st.PutSetting(ctx, memoryDreamKey, memoryDreamProgress{Machine: "server", Session: "main", Seq: 100, History: "original", CheckedAt: time.Now().Add(-48 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
				return map[string]any{"history": tc.answer, "items": []proto.Item{{Seq: tc.seq, Role: "user", Kind: proto.KindText, Text: "I prefer tea."}}}, nil
			})
			before := f.judged
			s.memoryDream(ctx)
			var progress memoryDreamProgress
			if _, err := st.Setting(ctx, memoryDreamKey, &progress); err != nil {
				t.Fatal(err)
			}
			if progress.Seq != tc.wantSeq || progress.History != tc.wantHistory {
				t.Fatalf("checkpoint = %+v", progress)
			}
			if called := f.judged > before; called != (tc.name != "same transcript") {
				t.Fatalf("model called = %v", called)
			}
		})
	}
}

func TestMemoryDreamSettingsPrecedenceAndMidFlightAbort(t *testing.T) {
	ctx := t.Context()
	setup := func(t *testing.T, on bool, init func(*fakeHub, *memStore)) (*Service, *fakeHub, *dreamTestHub, *memStore) {
		t.Helper()
		f := newFakeHub().withMachine()
		f.devices = []Device{{ID: "server", Online: true, Home: "/home/example"}}
		f.sessions["server"] = []proto.Session{{SessionID: "main", Assistant: true, Status: proto.StatusDone}}
		f.items = []proto.Item{{Seq: 7, Role: "user", Kind: proto.KindText, Text: "I always prefer tea."}}
		h, st := &dreamTestHub{fakeHub: f}, &memStore{}
		if init != nil {
			init(f, st)
		}
		s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
		setSettings(t, s, func(v *Settings) {
			v.Main, v.MainMachineID, v.MachineID, v.MemoryDreaming = "main", "server", "server", &on
		})
		return s, f, h, st
	}
	disableOnJudge := func(t *testing.T, s *Service, reply string) func(string) string {
		return func(string) string {
			if _, err := s.updateSettings(context.Background(), func(v *Settings) error { off := false; v.MemoryDreaming = &off; return nil }); err != nil {
				t.Errorf("updateSettings: %v", err)
			}
			return reply
		}
	}
	progressSeq := func(t *testing.T, st *memStore) int {
		var progress memoryDreamProgress
		if _, err := st.Setting(ctx, memoryDreamKey, &progress); err != nil {
			t.Fatal(err)
		}
		return progress.Seq
	}

	t.Run("saved setting true enables dreaming without manager.json", func(t *testing.T) {
		s, f, h, _ := setup(t, true, func(f *fakeHub, _ *memStore) { f.judge = `{"body":"Prefers tea."}` })
		s.memoryDream(ctx)
		if f.judged != 1 || len(h.writes) != 1 || h.writes[0].Content != "Prefers tea." {
			t.Fatalf("model calls = %d, writes = %+v", f.judged, h.writes)
		}
	})
	t.Run("saved setting false overrides manager.json true", func(t *testing.T) {
		s, f, h, _ := setup(t, false, func(f *fakeHub, _ *memStore) {
			f.hello.Assistant.MemoryDreaming = true
			f.judge = `{"body":"Prefers tea."}`
		})
		s.memoryDream(ctx)
		if f.judged != 0 || len(h.writes) != 0 {
			t.Fatalf("saved false still ran dreaming: model calls = %d, writes = %+v", f.judged, h.writes)
		}
	})
	t.Run("turning off mid-flight aborts dream-write and skips checkpoint", func(t *testing.T) {
		s, f, h, st := setup(t, true, nil)
		f.judgeBy = disableOnJudge(t, s, `{"body":"Prefers tea."}`)
		s.memoryDream(ctx)
		if f.judged != 1 || len(h.writes) != 0 {
			t.Fatalf("aborted pass wrote memory: model calls = %d, writes = %+v", f.judged, h.writes)
		}
		if seq := progressSeq(t, st); seq != 0 {
			t.Fatalf("aborted pass advanced checkpoint to %d", seq)
		}
	})
	t.Run("turning off mid-flight with empty body still skips checkpoint", func(t *testing.T) {
		s, f, h, st := setup(t, true, func(_ *fakeHub, st *memStore) {
			if err := st.PutSetting(ctx, memoryDreamKey, memoryDreamProgress{Machine: "server", Session: "main", Seq: 3}); err != nil {
				t.Fatal(err)
			}
		})
		f.judgeBy = disableOnJudge(t, s, `{"body":""}`)
		s.memoryDream(ctx)
		if f.judged != 1 || len(h.writes) != 0 {
			t.Fatalf("aborted empty-body pass unexpected: model calls = %d, writes = %+v", f.judged, h.writes)
		}
		if seq := progressSeq(t, st); seq != 3 {
			t.Fatalf("aborted empty-body pass advanced checkpoint from 3 to %d", seq)
		}
	})
	t.Run("mid-flight standby skips write and checkpoint", func(t *testing.T) {
		s, f, h, st := setup(t, true, nil)
		f.judgeBy = func(string) string {
			f.setHello(func(h *Hello) { h.Assistant.Standby = true })
			return `{"body":"Prefers tea."}`
		}
		s.memoryDream(ctx)
		if f.judged != 1 || len(h.writes) != 0 {
			t.Fatalf("mid-flight standby wrote memory: model calls = %d, writes = %+v", f.judged, h.writes)
		}
		if seq := progressSeq(t, st); seq != 0 {
			t.Fatalf("mid-flight standby advanced checkpoint to %d", seq)
		}
	})
	t.Run("standby instance stays off even when saved setting is true", func(t *testing.T) {
		s, f, h, _ := setup(t, true, func(f *fakeHub, _ *memStore) {
			f.hello.Assistant.Standby = true
			f.judge = `{"body":"Prefers tea."}`
		})
		s.memoryDream(ctx)
		if f.judged != 0 || len(h.writes) != 0 {
			t.Fatalf("standby ran dreaming: model calls = %d, writes = %+v", f.judged, h.writes)
		}
	})
}

func TestMemoryDreamSettingHTTP(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, &memStore{})
	get := func() assistantView {
		t.Helper()
		w, v := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", s.managerIdentity(), "full", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET: %d %s", w.Code, w.Body.String())
		}
		return v
	}
	if get().MemoryDreaming {
		t.Fatal("default memory_dreaming = true, want false")
	}

	// manager.json fallback applies while Settings.MemoryDreaming is nil.
	f.setHello(func(h *Hello) { h.Assistant.MemoryDreaming = true })
	if !get().MemoryDreaming {
		t.Fatal("manager.json fallback did not surface in GET")
	}

	// Explicit manager target required and read-only rejected.
	if w := putAssistantSettingsReq(s, `{"memory_dreaming":false}`, false); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT without manager: %d, want 400", w.Code)
	}
	if w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", "other-manager", "full", `{"memory_dreaming":false}`); w.Code != http.StatusForbidden {
		t.Fatalf("PUT wrong manager: %d, want 403", w.Code)
	}
	if w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "answer", `{"memory_dreaming":false}`); w.Code != http.StatusForbidden {
		t.Fatalf("PUT read-only role: %d, want 403", w.Code)
	}
	if w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"memory_dreaming":"yes"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT non-bool: %d, want 400", w.Code)
	}
	if !get().MemoryDreaming {
		t.Fatal("rejected PUT mutated memory_dreaming")
	}

	// Saved false overrides manager.json true, and saved true overrides manager.json false.
	for _, want := range []bool{false, true} {
		if !want {
			f.mu.Lock()
			f.hello.Assistant.MemoryDreaming = true
			f.mu.Unlock()
		} else {
			f.mu.Lock()
			f.hello.Assistant.MemoryDreaming = false
			f.mu.Unlock()
		}
		w, view := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full",
			map[bool]string{false: `{"memory_dreaming":false}`, true: `{"memory_dreaming":true}`}[want])
		if w.Code != http.StatusOK || view.MemoryDreaming != want || get().MemoryDreaming != want || s.memoryDreaming(ctx) != want {
			t.Fatalf("PUT %v: code=%d view=%v get=%v effective=%v", want, w.Code, view.MemoryDreaming, get().MemoryDreaming, s.memoryDreaming(ctx))
		}
	}

	// Null or unrelated PUT leaves the saved setting untouched.
	for _, body := range []string{`{"memory_dreaming":null}`, `{"recent_task_chats":true}`} {
		w, view := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", body)
		if w.Code != http.StatusOK || !view.MemoryDreaming {
			t.Fatalf("PUT %s cleared memory_dreaming: %d %+v", body, w.Code, view.MemoryDreaming)
		}
	}

	// Extension role and conflicting header/query targets are rejected; ?manager= query succeeds and reload preserves saved &false.
	if w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "extension", `{"memory_dreaming":false}`); w.Code != http.StatusForbidden {
		t.Fatalf("PUT extension role: %d, want 403", w.Code)
	}
	if w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant?manager=other", s.managerIdentity(), "full", `{"memory_dreaming":false}`); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT conflicting target: %d, want 400", w.Code)
	}

	st := &memStore{}
	f2 := newFakeHub().withMachine()
	f2.hello.Assistant.MemoryDreaming = true
	s2 := newServiceOn(t, f2, st)
	r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant?manager="+s2.managerIdentity(), strings.NewReader(`{"memory_dreaming":false}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	s2.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT ?manager=: %d %s", w.Code, w.Body.String())
	}
	reloaded := newServiceOn(t, f2, st)
	wr, vr := permissionSettingsRequest(t, reloaded, http.MethodGet, "/api/v1/assistant", reloaded.managerIdentity(), "full", "")
	if wr.Code != http.StatusOK || vr.MemoryDreaming {
		t.Fatalf("reloaded GET after saved false over manager.json true: code=%d got=%v, want false", wr.Code, vr.MemoryDreaming)
	}
}

func TestMemoryDreamApprovalTitleLocalized(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	var setting ownSetting
	for _, candidate := range s.ownSettings() {
		if candidate.Key == "assistant.memory_dreaming" {
			setting = candidate
			break
		}
	}
	if setting.Key != "assistant.memory_dreaming" {
		t.Fatal("assistant.memory_dreaming is not an own setting")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			f.setLocale(string(lang))
			type result struct {
				out string
				err error
			}
			done := make(chan result, 1)
			go func() {
				out, err := s.ownSettingAction(ctx, ToolCall{MachineID: "server", SessionID: "c1"}, setting, "set", json.RawMessage(`true`))
				done <- result{out, err}
			}()
			card, ok := awaitCard(s)
			if !ok {
				t.Fatal("no approval card")
			}
			var shown struct{ Setting string }
			if err := json.Unmarshal(card.ToolInput, &shown); err != nil {
				t.Fatal(err)
			}
			wantTitle := i18n.T(lang, "assistant-settings_tool.title_memory_dreaming")
			wantChange := i18n.T(lang, "assistant-settings_tool.change_memory_dreaming", i18n.Args{"before": i18n.T(lang, "assistant-settings_tool.off"), "after": i18n.T(lang, "assistant-settings_tool.on")})
			if shown.Setting != wantTitle || cardChange(card.Summary) != wantChange {
				t.Fatalf("title = %q (want %q), summary = %q (want %q)", shown.Setting, wantTitle, cardChange(card.Summary), wantChange)
			}
			allow := false
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.err != nil || !strings.Contains(got.out, "declined") {
					t.Fatalf("declined result = %+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the declined setting change did not finish")
			}
		})
	}
}
