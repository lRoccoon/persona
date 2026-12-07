//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// originOf is a conversation's origin and ref in the last snapshot the hub got.
func originOf(f *fakeHub, id string) (string, string) {
	for _, v := range f.lastSnapshot().Sessions {
		if v.SessionID == id {
			return v.Origin, v.OriginRef
		}
	}
	return "", ""
}

func titleIn(f *fakeHub, id string) string {
	for _, v := range f.lastSnapshot().Sessions {
		if v.SessionID == id {
			return v.Title
		}
	}
	return ""
}

// Every way the hub opens a conversation notes where it comes from (#3264): the app's own and a channel's /new are
// the user's, the rest are the hub's.
func TestOriginNotedAtStart(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Timezone: "Asia/Shanghai"}
	s := newTestService(t, f)

	app, err := s.Start(ctx, StartParams{Text: "帮我看看明天的会"})
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := originOf(f, app.SessionID); o != OriginUser || app.Origin != OriginUser {
		t.Fatalf("the app's conversation: %q / %q", o, app.Origin)
	}
	ch, err := s.Start(ctx, StartParams{Text: "/new 你好", Origin: OriginChannel, OriginRef: "wechat"})
	if err != nil {
		t.Fatal(err)
	}
	if o, ref := originOf(f, ch.SessionID); o != OriginChannel || ref != "wechat" {
		t.Fatalf("a channel's /new: %q %q", o, ref)
	}
	main, err := s.Start(ctx, StartParams{Text: "早", Main: true, Origin: OriginChannel, OriginRef: "feishu"})
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := originOf(f, main.SessionID); o != OriginUser {
		t.Fatalf("the main conversation is the user's whatever opened it: %q", o)
	}

	// conversation_new: spawned, of the conversation that asked.
	res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: app.SessionID, Name: "conversation_new", Arguments: json.RawMessage(`{"text":"去查一下"}`)})
	if res.IsError {
		t.Fatalf("conversation_new: %+v", res)
	}
	spawned := f.lastSend(t)
	var spawnedID string
	for _, v := range f.lastSnapshot().Sessions {
		if v.Origin == OriginSpawned {
			spawnedID = v.SessionID
			if v.OriginRef != app.SessionID {
				t.Fatalf("spawned of %q", v.OriginRef)
			}
		}
	}
	if spawnedID == "" || !strings.Contains(spawned["text"].(string), "去查一下") {
		t.Fatalf("no spawned conversation: %+v", f.lastSnapshot().Sessions)
	}

	// A scheduled task: task, of the task, titled after it at once.
	setTasks(s, schedule.Task{ID: "r", Title: "早报", Prompt: "给我今天的早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
	run, err := runNow(t, s, "r")
	if err != nil {
		t.Fatal(err)
	}
	if o, ref := originOf(f, run.SessionID); o != OriginTask || ref != "r" {
		t.Fatalf("a task's conversation: %q %q", o, ref)
	}
	if got := titleIn(f, run.SessionID); !strings.HasSuffix(got, " | 定时 | 早报") {
		t.Fatalf("a task's title: %q", got)
	}
}

// A plugin's request opens an extension's conversation; on lark.agent's model it is a Feishu /agent. An app's
// request is the user's whatever header it sends.
func TestOriginOfARequest(t *testing.T) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server"}
	s := newTestService(t, f)
	post := func(role, ext, purpose string) string {
		t.Helper()
		body := `{"prompt":"看看这个群在聊什么"`
		if purpose != "" {
			body += `,"purpose":"` + purpose + `"`
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(body+"}"))
		if role != "" {
			r.Header.Set(RoleHeader, role)
		}
		if ext != "" {
			r.Header.Set(ExtensionHeader, ext)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		var out struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Session.SessionID
	}
	for _, c := range []struct{ role, ext, purpose, origin, ref string }{
		{"", "", "", OriginUser, ""},
		{"full", "larkext", "", OriginUser, ""},
		{"extension", "larkext", "lark.agent", OriginLarkAgent, "larkext"},
		{"extension", "github", "", OriginExtension, "github"},
	} {
		id := post(c.role, c.ext, c.purpose)
		if o, ref := originOf(f, id); o != c.origin || ref != c.ref {
			t.Errorf("%+v: %q %q", c, o, ref)
		}
	}
}

// The AI twin's conversation is the inbox's, of its item, and named after the item from the start instead of its
// prompt's first line (the sidebar's "This is an item from the inbox; as…").
func TestInboxAgentOriginAndTitle(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	it := actionItem("lark:f1:11", time.Now())
	it.Title = "张三问 1013 合了吗"
	it.Agent = &InboxAgent{State: AgentQueued, Task: "查 1013 是否合入"}
	h.Service.inbox.items[it.ID] = it
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	id := it.Agent.SessionID
	if o, ref := originOf(h.f, id); o != OriginInbox || ref != it.ID {
		t.Fatalf("origin %q %q", o, ref)
	}
	if got := titleIn(h.f, id); !strings.HasSuffix(got, " | 收件箱 | 张三问 1013 合了吗") {
		t.Fatalf("title %q", got)
	}
	for _, v := range h.f.lastSnapshot().Sessions {
		if v.SessionID == id && !v.Archived {
			t.Fatal("a new Inbox handling chat must stay out of the default conversation lists")
		}
	}
}

// The backfill fills what has no origin yet from what the hub still knows, never touches one the start noted, and
// can run again: nothing changes the second time, and a redo never takes one back to the user's.
func TestBackfillOrigins(t *testing.T) {
	ctx := context.Background()
	h := agentHub(t)
	f := h.f
	setSettings(t, h.Service, func(v *Settings) { v.MachineID, v.Main = "server", "main" })
	dir := "/home/me/.persona/assistant"
	it := actionItem("mail:1", time.Now())
	it.Title, it.Agent = "李四的周报", &InboxAgent{State: AgentDrafted, SessionID: "old-inbox"}
	h.Service.inbox.items[it.ID] = it
	setTasks(h.Service, schedule.Task{ID: "r", Title: "早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true, RunSessionID: "old-task"})

	started, err := h.Service.Start(ctx, StartParams{Text: "x", Origin: OriginExtension, OriginRef: "github"})
	if err != nil {
		t.Fatal(err)
	}
	relay := prompts.RenderRelay(prompts.Relay{FromID: "main", FromTitle: "主对话", Tool: "conversation_new", Hop: 1, MaxHops: 3, Text: "去查"})
	h.Service.titleNew("server", "old-spawned", time.Now())
	f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: relay})
	list := []proto.Session{
		{SessionID: "main", Cwd: dir, Title: "早"},
		{SessionID: "old-inbox", Cwd: dir, Title: "这是收件箱里的一件事，你作为我的 AI 分身先处理它…"},
		{SessionID: "old-inbox2", Cwd: dir, Title: "这是收件箱里的一件事，你作为我的 AI 分身先处理它…"},
		{SessionID: "old-task", Cwd: dir, Title: "⏰ 早报"},
		{SessionID: "old-spawned", Cwd: dir, Title: "去查"},
		{SessionID: "old-user", Cwd: dir, Title: "帮我写周报"},
		{SessionID: started.SessionID, Cwd: dir, Title: "x"},
		{SessionID: "agent", Cwd: "/home/me/code/app", PaneID: "w1:p1", Title: "这是收件箱里的一件事"}, // not an assistant conversation
	}
	res, err := h.Service.backfillOrigins(ctx, "server", list, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"main": {OriginUser, ""}, "old-inbox": {OriginInbox, "mail:1"}, "old-inbox2": {OriginInbox, ""}, "old-task": {OriginTask, "r"},
		"old-spawned": {OriginSpawned, "main"}, "old-user": {OriginUser, ""}, started.SessionID: {OriginExtension, "github"},
	}
	for id, w := range want {
		if o, ref := originOf(f, id); o != w[0] || ref != w[1] {
			t.Errorf("%s: %q %q, want %v", id, o, ref, w)
		}
	}
	if o, _ := originOf(f, "agent"); o != "" {
		t.Errorf("an agent got an origin: %q", o)
	}
	if res.Checked != 6 || res.Filled[OriginInbox] != 2 || res.Filled[OriginUser] != 2 {
		t.Errorf("result %+v", res)
	}
	if got := titleIn(f, "old-inbox"); !strings.HasSuffix(got, " | 收件箱 | 李四的周报") {
		t.Errorf("the AI 分身's old conversation is named after its item: %q", got)
	}

	again, err := h.Service.backfillOrigins(ctx, "server", list, false)
	if err != nil || again.Checked != 0 || len(again.Filled) != 0 {
		t.Fatalf("a second run: %+v %v", again, err)
	}
	// A redo over the hub's decorated list (titles over the first messages, the item forgotten) keeps what it found.
	delete(h.Service.inbox.items, it.ID)
	f.setItems()
	decorated := []proto.Session{{SessionID: "old-spawned", Cwd: dir, Assistant: true, Title: "1105 | 研究 | 竞品"},
		{SessionID: "old-inbox", Cwd: dir, Assistant: true, Title: "1105 | 收件箱 | 李四的周报"}}
	if _, err := h.Service.backfillOrigins(ctx, "server", decorated, true); err != nil {
		t.Fatal(err)
	}
	if o, _ := originOf(f, "old-spawned"); o != OriginSpawned {
		t.Errorf("redo took it back: %q", o)
	}
	if o, _ := originOf(f, "old-inbox"); o != OriginInbox {
		t.Errorf("redo: %q", o)
	}
}

// The route runs the backfill on the assistant's machine's list, for a full device only.
func TestBackfillRoute(t *testing.T) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server"}
	f.sessions["server"] = []proto.Session{{SessionID: "old", Cwd: "/home/me/.persona/assistant", Title: "⏰ 早报"}}
	s := newTestService(t, f)
	call := func(role string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/origins/backfill", strings.NewReader(`{}`))
		if role != "" {
			r.Header.Set(RoleHeader, role)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := call("extension"); w.Code != http.StatusForbidden {
		t.Fatalf("an extension ran it: %d", w.Code)
	}
	w := call("")
	var res BackfillResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if w.Code != http.StatusOK || res.Filled[OriginTask] != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if o, _ := originOf(f, "old"); o != OriginTask {
		t.Fatalf("origin %q", o)
	}
}

// The lists the manager decorates for the apps carry the origin of the assistant's conversations.
func TestFleetListsOrigins(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	ft.d.add("server", "服务器")
	ft.d.setSessions("server", []proto.Session{
		{SessionID: "conv-0001", Cwd: "/home/me/.persona/assistant", Title: "这是收件箱里的一件事", Status: proto.StatusDone},
		{SessionID: "agent-0001", Cwd: "/home/me/code/app", PaneID: "w1:p1", Title: "修登录", Status: proto.StatusDone},
	})
	view := SessionView{MachineID: "server", SessionID: "conv-0001", Origin: OriginInbox, OriginRef: "mail:1"}
	s.fleetTakeSnapshot(Snapshot{Sessions: []SessionView{view}})
	if c := listed(t, s, "server", "conv-0001"); c.Origin != OriginInbox || c.OriginRef != "mail:1" {
		t.Fatalf("the conversation: %q %q", c.Origin, c.OriginRef)
	}
	if c := listed(t, s, "server", "agent-0001"); c.Origin != "" {
		t.Fatalf("an agent has no origin: %q", c.Origin)
	}
}

// On Postgres (the test database): the backfill's origins are saved, read back by an assistant started afresh (a
// restart), and running it again there changes nothing.
func TestBackfillOriginsOnPostgres(t *testing.T) {
	store := scheduleStore(t)
	ctx := context.Background()
	if err := store.PutSetting(ctx, originsKey, nil); err != nil {
		t.Fatal(err)
	}
	dir := "/home/me/.persona/assistant"
	list := []proto.Session{
		{SessionID: "pg-inbox", Cwd: dir, Title: "这是收件箱里的一件事，你作为我的 AI 分身先处理它…"},
		{SessionID: "pg-task", Cwd: dir, Title: "⏰ 早报（定时任务）"},
		{SessionID: "pg-user", Cwd: dir, Title: "帮我写周报"},
	}
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server"}
	s := newServiceOn(t, f, store)
	res, err := s.backfillOrigins(ctx, "server", list, false)
	if err != nil || res.Checked != 3 || res.Filled[OriginInbox] != 1 || res.Filled[OriginTask] != 1 || res.Filled[OriginUser] != 1 {
		t.Fatalf("first run: %+v %v", res, err)
	}

	var saved map[string]*convOrigin
	if _, err := store.Setting(ctx, originsKey, &saved); err != nil || saved["pg-inbox"] == nil || saved["pg-inbox"].Origin != OriginInbox || saved["pg-inbox"].By != originByBackfill {
		t.Fatalf("saved: %+v %v", saved, err)
	}

	f2 := newFakeHub().withMachine()
	f2.settings = &Settings{MachineID: "server"}
	again := newServiceOn(t, f2, store)
	res, err = again.backfillOrigins(ctx, "server", list, false)
	if err != nil || res.Checked != 0 || len(res.Filled) != 0 {
		t.Fatalf("after a restart: %+v %v", res, err)
	}
	res, err = again.backfillOrigins(ctx, "server", list, true) // a redo finds the same
	if err != nil || len(res.Filled) != 0 {
		t.Fatalf("a redo: %+v %v", res, err)
	}
	again.publish(ctx)
	if o, _ := originOf(f2, "pg-task"); o != OriginTask {
		t.Fatalf("read back: %q", o)
	}
}

// The hub's snapshot says which extension's token opened a conversation, noted when it opened and from the hub's
// headers only: none for the main conversation an extension opens, one the owner makes main later (for good, also
// once main moves on), a conversation the hub's features or a channel start (whatever their origin's ref), a bus
// caller naming one, a request whose role is not an extension's, or a conversation noted before opened_by was (it is
// never backfilled).
func TestOpenedByIsTheExtensionThatAsked(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server"}
	s := newTestService(t, f)
	openedBy := func(id string) string {
		t.Helper()
		for _, v := range f.lastSnapshot().Sessions {
			if v.SessionID == id {
				return v.OpenedBy
			}
		}
		t.Fatalf("%s is not in the snapshot", id)
		return ""
	}
	open := func(role, body string) proto.Session {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(body))
		r.Header.Set(RoleHeader, role)
		r.Header.Set(ExtensionHeader, "example-notes")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var out struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return out.Session
	}
	c := open("extension", `{"prompt":"x"}`)
	if got := openedBy(c.SessionID); got != "example-notes" || c.OpenedBy != "example-notes" {
		t.Fatalf("an extension's request: %q, answered %q", got, c.OpenedBy)
	}
	if c := open("full", `{"prompt":"x"}`); openedBy(c.SessionID) != "" || c.OpenedBy != "" {
		t.Fatalf("an app's request naming an extension: %+v", c)
	}
	if c := open("extension", `{"prompt":"x","main":true}`); openedBy(c.SessionID) != "" || c.OpenedBy != "" {
		t.Fatalf("the main conversation: %+v", c)
	}
	put := func(body string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", body, w.Code, w.Body)
		}
	}
	adopted := open("extension", `{"prompt":"x"}`)
	put(`{"main":"` + adopted.SessionID + `"}`)
	if got := openedBy(adopted.SessionID); got != "" || s.settings(ctx).Main != adopted.SessionID {
		t.Fatalf("a conversation the owner makes main keeps its opener: %q", got)
	}
	put(`{"main":"-"}`)
	if got := openedBy(adopted.SessionID); got != "" {
		t.Fatalf("once main moved on: %q", got)
	}
	if got := openedBy(c.SessionID); got != "example-notes" {
		t.Fatalf("another conversation of the extension: %q", got)
	}

	var fromBus StartParams
	if err := json.Unmarshal([]byte(`{"text":"v","origin":"extension","origin_ref":"example-notes","opened_by":"example-notes"}`), &fromBus); err != nil {
		t.Fatal(err)
	}
	for _, p := range []StartParams{{Text: "y"}, {Text: "/new z", Origin: OriginChannel, OriginRef: "example-chat"}, fromBus} {
		c, err := s.Start(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if got := openedBy(c.SessionID); got != "" {
			t.Fatalf("%+v: opened by %q", p, got)
		}
	}

	if err := s.store().PutSetting(ctx, originsKey, map[string]any{"old": map[string]any{"machine_id": "server",
		"origin": OriginExtension, "ref": "example-notes", "by": originByStart, "at": time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	s.origins.mu.Lock()
	s.origins.loaded = false
	s.origins.mu.Unlock()
	s.publish(ctx)
	if got := openedBy("old"); got != "" {
		t.Fatalf("noted before opened_by was: %q", got)
	}
}

func originBackfillFixture(t *testing.T, store Store, ids ...string) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server"}
	origins := map[string]*convOrigin{}
	for _, id := range ids {
		origins[id] = &convOrigin{MachineID: "server", Origin: OriginUser, By: originByBackfill}
	}
	if err := store.PutSetting(t.Context(), originsKey, origins); err != nil {
		t.Fatal(err)
	}
	return newServiceOn(t, f, store), f
}

func TestOriginsSkipAndPruneAgentIntroducedSessionsInAssistantDir(t *testing.T) {
	s, f := originBackfillFixture(t, &memStore{}, "sub")
	row := proto.Session{SessionID: "sub", Assistant: true, Cwd: "/home/me/.persona/assistant"}
	row.SetAgentIntroduced(true)
	if isAssistantSession(&row, row.Cwd, s.id) || s.assistantsConversation(t.Context(), "server", row) {
		t.Fatal("an agent-introduced session was classified as an assistant conversation")
	}
	s.publish(t.Context())
	for _, machine := range []string{"other", "server"} {
		if _, err := s.backfillOrigins(t.Context(), machine, []proto.Session{row}, false); err != nil {
			t.Fatal(err)
		}
		if got, _ := originOf(f, "sub"); (got != "") != (machine == "other") {
			t.Fatalf("after processing %s, published origin = %q", machine, got)
		}
	}
}

type originFailStore struct {
	Store
	err error
}

func (st *originFailStore) PutSetting(ctx context.Context, key string, val any) error {
	if key == originsKey && st.err != nil {
		return st.err
	}
	return st.Store.PutSetting(ctx, key, val)
}

func TestBackfillOriginsRollsBackOnSaveError(t *testing.T) {
	st := &originFailStore{Store: &memStore{}}
	s, f := originBackfillFixture(t, st, "sub")
	rows := []proto.Session{{SessionID: "sub"}, {SessionID: "real", Assistant: true, Title: "Ordinary chat"}}
	rows[0].SetAgentIntroduced(true)
	st.err = errors.New("db write failed")
	for _, list := range [][]proto.Session{rows[:1], rows} {
		if _, err := s.backfillOrigins(t.Context(), "server", list, false); !errors.Is(err, st.err) {
			t.Fatalf("backfill error = %v, want %v", err, st.err)
		}
		s.publish(t.Context())
		sub, _ := originOf(f, "sub")
		real, _ := originOf(f, "real")
		if sub != OriginUser || real != "" {
			t.Fatalf("after failed save: sub = %q, real = %q", sub, real)
		}
	}
	st.err = nil
	if res, err := s.backfillOrigins(t.Context(), "server", rows, false); err != nil || res.Filled[OriginUser] != 1 {
		t.Fatalf("retry after save failure: %+v, %v", res, err)
	}
}

func TestOriginsChangedQueuesConcurrentMachines(t *testing.T) {
	s, f := originBackfillFixture(t, &memStore{})
	f.sessions["other"] = nil
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	f.answerNodeLoopback(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		close(started)
		<-release
		return map[string]any{"items": []proto.Item{}}, nil
	})
	s.originsChanged("server", []proto.Session{{SessionID: "first", Assistant: true}})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first machine did not start its transcript read")
	}
	s.originsChanged("other", []proto.Session{{SessionID: "second", Title: "Ordinary chat", Assistant: true}})
	unblock()
	waitFor(t, "the other machine's queued backfill", func() bool {
		o, _ := originOf(f, "second")
		s.origins.mu.Lock()
		defer s.origins.mu.Unlock()
		return o == OriginUser && !s.origins.running
	})
}

func TestBackfillPrunesInternalSubagentNotice(t *testing.T) {
	s, f := originBackfillFixture(t, &memStore{}, "offline", "ordinary")
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		item := proto.Item{Role: "system", Kind: proto.KindNotice, Text: "Subagent · Worker"}
		if p.SessionID == "ordinary" {
			item = proto.Item{Role: "user", Kind: proto.KindText, Text: "Ordinary chat"}
		}
		return map[string]any{"items": []proto.Item{item}}, nil
	})
	live := []proto.Session{{SessionID: "live", Assistant: true, LogicalPlaceholder: true}}
	for _, redo := range []bool{false, true} {
		if res, err := s.backfillOrigins(t.Context(), "server", live, redo); err != nil || len(res.Filled) != 0 {
			t.Fatalf("backfill redo=%v: %+v, %v", redo, res, err)
		}
	}
	for id, want := range map[string]string{"live": OriginSubagent, "offline": OriginSubagent, "ordinary": OriginUser} {
		if got, _ := originOf(f, id); got != want {
			t.Fatalf("%s origin = %q, want %q", id, got, want)
		}
	}
	s.fleet.rep.sessions = map[string]SessionView{}
	for _, view := range f.lastSnapshot().Sessions {
		s.fleet.rep.sessions[view.SessionID] = view
	}
	if other := s.decorateInventory("other", []proto.Session{live[0]}, true)[0]; other.IsSubagent || other.IsAgentIntroduced() {
		t.Fatalf("subagent markers leaked across machines: %+v", other)
	}
	decorated := s.decorateInventory("server", live, true)
	if len(decorated) != 1 || !decorated[0].IsSubagent || !decorated[0].IsAgentIntroduced() || decorated[0].Origin != "" {
		t.Fatalf("expected a hidden subagent, got %+v", decorated)
	}
	if _, err := s.backfillOrigins(t.Context(), "server", decorated, true); err != nil {
		t.Fatal(err)
	}
	if origin, _ := originOf(f, "live"); origin != OriginSubagent {
		t.Fatalf("redo with decorated rows lost the subagent origin: %q", origin)
	}
}

func TestDecorateInventorySameHostView(t *testing.T) {
	s := newFleetTestNoStore(t).s
	view := SessionView{MachineID: "m1", SessionID: "shared", Title: "Private title", Archived: true,
		Tags: []string{"tag"}, Origin: OriginInbox, OriginRef: "mail:1", OpenedBy: "example",
		ModelPick: &proto.ModelPick{Launcher: "test"}, Queued: []string{"queued"}, Undelivered: []proto.UndeliveredMessage{{ID: "pending"}}}
	s.fleet.rep.sessions = map[string]SessionView{"shared": view}
	row := func(machine string) proto.Session {
		return s.decorateInventory(machine, []proto.Session{{SessionID: "shared", Title: "Local", Assistant: true, LogicalPlaceholder: true}}, true)[0]
	}
	if got := row("m1"); got.Title != view.Title || !got.Archived || got.Tags == nil || len(*got.Tags) != 1 || got.Origin != view.Origin ||
		got.OriginRef != view.OriginRef || got.OpenedBy != view.OpenedBy || got.ModelPick == nil || len(got.Queued) != 1 || got.Undelivered == nil {
		t.Fatalf("local view did not apply: %+v", got)
	}
	if got := row("m4"); got.Title != "Local" || got.Archived || got.Tags != nil || got.Origin != "" ||
		got.OriginRef != "" || got.OpenedBy != "" || got.ModelPick != nil || len(got.Queued) != 0 || got.Undelivered != nil {
		t.Fatalf("metadata leaked across machines: %+v", got)
	}
}

type webPublishTestHub struct {
	*fakeHub
	cfg assistantwire.ArtifactBusConfig
}

func (h *webPublishTestHub) ArtifactsConfig(context.Context) (assistantwire.ArtifactBusConfig, error) {
	return h.cfg, nil
}
func (h *webPublishTestHub) ArtifactsBlobsHas(context.Context, assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error) {
	return assistantwire.ArtifactBlobsHasResult{}, nil
}
func (h *webPublishTestHub) ArtifactsBlobPut(context.Context, assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error) {
	return assistantwire.ArtifactBlobPutResult{Complete: true}, nil
}
func (h *webPublishTestHub) ArtifactsDraftSubmit(context.Context, assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
	return assistantwire.ArtifactDraftSubmitResult{Status: assistantwire.ArtifactSubmitPendingConfirmation, DraftID: "drf_1", Revision: 1}, nil
}
func (h *webPublishTestHub) ArtifactsDraftBindCard(context.Context, assistantwire.ArtifactDraftBindCardParams) error {
	return nil
}
func (h *webPublishTestHub) ArtifactsDraftWithdraw(context.Context, assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error) {
	return assistantwire.ArtifactDraftWithdrawResult{}, nil
}
func (h *webPublishTestHub) ArtifactsUnpublish(context.Context, assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error) {
	return assistantwire.ArtifactUnpublishResult{}, nil
}
func (h *webPublishTestHub) ArtifactsConversationList(context.Context, assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error) {
	return assistantwire.ArtifactConversationListResult{}, nil
}

type testWebPublishModule struct{}

func (testWebPublishModule) Info() modapi.Info {
	return modapi.Info{ID: "web-publishing", API: modapi.API, Origin: "builtin", Title: "Web publishing", MCPTools: []string{modapi.WebPublishToolName}}
}
func (testWebPublishModule) Register(h modapi.Host) error {
	port := h.WebPublish()
	return h.AddMCPTool(modapi.MCPTool{
		Name: modapi.WebPublishToolName, Description: "test", InputSchema: modapi.ToolSchema(`{"type":"object"}`),
		Available: func(ctx context.Context) bool { return port != nil && port.Available(ctx) },
		Run: func(ctx context.Context, call modapi.ToolCall) (modapi.ToolResult, error) {
			var args struct{ Action modapi.WebPublishAction }
			_ = json.Unmarshal(call.Args, &args)
			res, err := port.Execute(ctx, modapi.WebPublishCaller{MachineID: call.Machine, SessionID: call.Session}, modapi.WebPublishRequest{Action: args.Action})
			if err != nil {
				return modapi.ToolResult{}, err
			}
			raw, _ := json.Marshal(res)
			return modapi.ToolResult{Text: string(raw)}, nil
		},
	})
}

func TestAgentWebPublishDiscoveryAndExternalOriginRefusal(t *testing.T) {
	ctx := context.Background()
	st, fh := &memStore{}, newFakeHub().withMachine()
	hub := &webPublishTestHub{fakeHub: fh, cfg: assistantwire.ArtifactBusConfig{Enabled: true, PublicOrigin: "https://pages.example.com"}}
	s := New(Options{Hub: hub, Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{testWebPublishModule{}}})
	fh.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "ag-owner", Title: "Build page"},
		proto.Session{MachineID: "server", SessionID: "ag-ext", Title: "Ext worker"},
		proto.Session{MachineID: "server", SessionID: "ag-inbox", Title: "Inbox worker"},
		proto.Session{MachineID: "server", SessionID: "ag-lark", Title: "Lark worker"},
	)
	if err := s.recordExternalAgentOrigin(ctx, assistantwire.AgentExternalOriginParams{MachineID: "server", SessionID: "ag-ext", Role: assistantwire.AgentExternalRoleExtension, Extension: "ext_a"}); err != nil {
		t.Fatal(err)
	}
	s.inbox.init()
	s.inbox.mu.Lock()
	s.inbox.items["lark:c1:1"] = &InboxItem{ID: "lark:c1:1", Source: "lark", Chain: []InboxChainEntry{{Kind: ChainAgent, Link: &InboxChainLink{Type: LinkSession, MachineID: "server", SessionID: "ag-inbox"}}}}
	s.inbox.loaded.Store(true)
	s.inbox.mu.Unlock()
	s.originSet(ctx, "server", "conv-lark", OriginLarkAgent, "chat1", "")
	s.todos.mu.Lock()
	s.todos.loaded, s.todos.todos = true, map[string]*Todo{"todo_lark": {ID: "todo_lark", Origin: "conv-lark", Agents: []TodoAgent{{MachineID: "server", SessionID: "ag-lark"}}}}
	s.todos.mu.Unlock()

	listHas := func(sid string) bool {
		return toolListed(s.sessionMCPTools(ctx, "server", sid, false, false), modapi.WebPublishToolName)
	}
	call := func(sid, orig string) proto.ToolResult {
		return s.mcpCallWithOrigin(ctx, "server", sid, modapi.WebPublishToolName, json.RawMessage(`{"action":"list"}`), false, orig)
	}
	if !listHas("ag-owner") || call("ag-owner", "").IsError {
		t.Fatal("owner Agent must discover and call web_publish")
	}
	if !listHas("") || !call("", "").IsError {
		t.Fatal("shared discovery must list web_publish while unattributed empty-session call fails closed")
	}
	for _, sid := range []string{"ag-ext", "ag-inbox", "ag-lark", "ag-unknown"} {
		if listHas(sid) || !call(sid, "").IsError {
			t.Errorf("%s must neither discover nor call web_publish", sid)
		}
	}
	if !call("ag-owner", OriginInbox).IsError {
		t.Fatal("node-attested origin=inbox must be refused")
	}
}
