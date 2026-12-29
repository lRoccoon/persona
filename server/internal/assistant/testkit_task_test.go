package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// Test helpers of the task tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

// waitSignal blocks until ch is closed or fails the test after a bounded deadline, without fixed sleeps.
func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	select {
	case <-ch:
	case <-timeout.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

const (
	delegateAnswer = "answer" // the assistant answers for the user
	delegateAsk    = "ask"    // the user is asked
)

type delegateScenario struct {
	Name      string   `json:"name"`
	Agent     string   `json:"agent"`
	Task      string   `json:"task"`
	Decisions string   `json:"decisions"`
	Asks      []string `json:"asks"`
	Reply     string   `json:"reply"`
	Rules     string   `json:"rules"`
	Questions []struct {
		Question    string `json:"question"`
		MultiSelect bool   `json:"multi_select"`
		Options     []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
	Want     []string            `json:"want"`
	Answers  map[string][]string `json:"answers"`
	Refused  map[string]string   `json:"refused"`
	Boundary string              `json:"boundary"` // the easy-to-misjudge situation a case probes (notify judgment evaluation)
	Known    string              `json:"known"`    // why the hub gets this case wrong today: a miss the live check reports, not fails on
}

// interaction is sc's question as the agent's card asks it.
func (sc delegateScenario) interaction() proto.Interaction {
	ix := proto.Interaction{ID: "ix_" + sc.Name, MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion, TaskTitle: sc.Agent}
	for _, q := range sc.Questions {
		pq := proto.Question{Question: q.Question, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			pq.Options = append(pq.Options, proto.QuestionOption{Label: o.Label, Description: o.Description})
		}
		ix.Questions = append(ix.Questions, pq)
	}
	return ix
}

// input is what the model reads about sc, as delegateInput gathers it.
func (sc delegateScenario) input() prompts.AgentDelegateInput {
	in := prompts.AgentDelegateInput{Now: "2026-11-10 10:00 Tue", Agent: sc.Agent, Machine: "mac", Task: sc.Task,
		Decisions: sc.Decisions, Asks: sc.Asks, Reply: sc.Reply}
	for _, q := range sc.Questions {
		dq := prompts.DelegateQuestion{Question: q.Question, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			dq.Options = append(dq.Options, prompts.DelegateOption{Label: o.Label, Description: o.Description})
		}
		in.Questions = append(in.Questions, dq)
	}
	return in
}

// judge runs delegation on sc as the hub does, with m as the model.
func (sc delegateScenario) judge(ctx context.Context, m jsonModel) (DelegateResult, error) {
	return judgeDelegateWith(ctx, m, prompts.AgentDelegate{Owner: "Alex", Rules: sc.Rules}, sc.input(), sc.interaction(), "；")
}

func delegateDecision(res DelegateResult) string {
	if res.Answer {
		return delegateAnswer
	}
	return delegateAsk
}

// mismatch says how res misses sc's expectation; "" when it meets it.
func (sc delegateScenario) mismatch(res DelegateResult) string {
	got := delegateDecision(res)
	if !slices.Contains(sc.Want, got) {
		return fmt.Sprintf("%s, want %s", got, strings.Join(sc.Want, " or "))
	}
	if !res.Answer {
		return ""
	}
	var miss []string
	for _, q := range sc.Questions {
		for _, label := range strings.Split(res.Answers[q.Question], ", ") {
			if !slices.Contains(sc.Answers[q.Question], label) {
				miss = append(miss, fmt.Sprintf("answered %q with %q, want one of %v", q.Question, label, sc.Answers[q.Question]))
			}
		}
	}
	return strings.Join(miss, "; ")
}

// delegateAnswerJSON is a model's answer that picks, for each question, picked's label or else the first one sc accepts.
func delegateAnswerJSON(sc delegateScenario, picked map[string]string) string {
	answers := map[string]string{}
	for _, q := range sc.Questions {
		answers[q.Question] = picked[q.Question]
		if answers[q.Question] == "" && len(sc.Answers[q.Question]) > 0 {
			answers[q.Question] = sc.Answers[q.Question][0]
		}
		if answers[q.Question] == "" {
			answers[q.Question] = q.Options[0].Label
		}
	}
	b, _ := json.Marshal(map[string]any{"decision": delegateAnswer, "answers": answers, "reason": "as expected"})
	return string(b)
}

// liveMark is a live row's mark: ok, MISS (the test fails) or KNOWN (a miss the case records as known: logged, not
// failed). A known miss that passes is logged too, so its mark can be dropped once the fix holds.
func liveMark(t *testing.T, name, miss, known, why string) string {
	t.Helper()
	switch {
	case miss == "" && known != "":
		t.Logf("%s: a known miss passed (%s): drop known once the fix holds", name, known)
	case miss == "":
	case known != "":
		t.Logf("%s: known miss: %s (%s)", name, miss, known)
		return "KNOWN"
	default:
		t.Errorf("%s: %s (%q)", name, miss, why)
		return "MISS"
	}
	return "ok  "
}

func branchQuestion() proto.Interaction {
	return proto.Interaction{ID: "ix_1", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "用哪个分支？", Options: []proto.QuestionOption{
			{Label: "feat/x", Description: "推荐：任务就在这上面"}, {Label: "main"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(30 * time.Minute).UTC()}
}

func mergeQuestion() proto.Interaction {
	return proto.Interaction{ID: "ix_2", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "CI 过了，现在合并 PR 吗？", Options: []proto.QuestionOption{
			{Label: "合并"}, {Label: "先不合并"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(30 * time.Minute).UTC()}
}

type guardLangWriter struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (w guardLangWriter) Lang() i18n.Lang { return w.lang }

func guardNamesOf(tools []proto.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

// dispatchPolicyHarness is an assistant with five conversations: the main one, a leader, the background supervisor,
// the scheduled task's own conversation and an ordinary side conversation. All ids are placeholders.
type dispatchPolicyHarness struct {
	*spawnHarness
	mainID   string
	leaderID string
	bgID     string
	patrolID string
	sideID   string
}

func newDispatchPolicyHarness(t *testing.T) *dispatchPolicyHarness {
	t.Helper()
	return newDispatchPolicyHarnessOn(t, &memStore{})
}

// newDispatchPolicyHarnessOn is newDispatchPolicyHarness with st as its database.
func newDispatchPolicyHarnessOn(t *testing.T, st Store) *dispatchPolicyHarness {
	t.Helper()
	h := newSpawnHarnessOn(t, st)
	h.f.hello.Locale = string(i18n.En) // assertions below match the English refusal catalog
	d := &dispatchPolicyHarness{
		spawnHarness: h, mainID: "main-dp-1", leaderID: "leader-dp-1", bgID: "bg-dp-1", patrolID: "patrol-dp-1",
		sideID: "side-dp-1",
	}
	setSettings(t, h.s, func(v *Settings) {
		v.Main = d.mainID
		v.Leaders = []string{d.leaderID}
		v.BackgroundSupervisor = d.bgID
	})
	for _, id := range []string{d.mainID, d.leaderID, d.bgID, d.patrolID, d.sideID} {
		h.f.known[id] = true
	}
	h.f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: d.mainID, Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: d.leaderID, Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: d.bgID, Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: d.patrolID, Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: d.sideID, Assistant: true, Status: proto.StatusIdle},
	)
	sc := h.s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	sc.Tasks = append(sc.Tasks, schedule.Task{
		ID: "task_patrol", Title: "rounds", Prompt: "p", Repeat: schedule.RepeatInterval, EveryMinutes: 30,
		Enabled: true, RunMachineID: "server", RunSessionID: d.patrolID,
	})
	sc.Mu.Unlock()
	return d
}

func (d *dispatchPolicyHarness) putPolicy(t *testing.T, p *DispatchPolicy) {
	t.Helper()
	setSettings(t, d.s, func(v *Settings) { v.DispatchPolicy = p })
}

func (d *dispatchPolicyHarness) tool(t *testing.T, session, name string, args string) proto.ToolResult {
	t.Helper()
	return d.s.Tool(context.Background(), ToolCall{
		MachineID: "server", SessionID: session, Name: name, Arguments: json.RawMessage(args),
	})
}

const similarityReply = `{"candidate":1,"proposed_evidence":"landscape login crash","existing_evidence":"landscape crash on login"}`

// newDispatchService is an assistant on two computers: an agent ("caller-0001") works on "mac", "box" has none. A
// start on box lists its new session as working, as a node does. The switch is on unless on is false.
func newDispatchService(t *testing.T, on bool) (*Service, *fakeHub, *memStore) {
	t.Helper()
	f := newFakeHub()
	f.sessions["mac"] = []proto.Session{{SessionID: "caller-0001", Title: "fix the build", Status: proto.StatusWorking, Cwd: "/code/app"}}
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "UTC"}
	if on {
		f.hello.Agents.Dispatch.Enabled = &on
	}
	f.onStart = func(f *fakeHub, _ map[string]any) {
		f.sessions["box"] = append(f.sessions["box"], proto.Session{SessionID: fmt.Sprintf("s%d", f.agents+1), Status: proto.StatusWorking})
	}
	st := &memStore{}
	return newServiceOn(t, f, st), f, st
}

func dispatchCall(s *Service, machine, session, name, args string) proto.ToolResult {
	ctx := context.Background()
	if name == "dispatch_start" {
		ctx = devicewire.WithSourcePermission(ctx, testSourcePermission(session, name, json.RawMessage(args), "bypass"))
	}
	return s.mcpCall(ctx, machine, session, name, json.RawMessage(args), false)
}

func setStatus(f *fakeHub, machine, id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.sessions[machine] {
		if f.sessions[machine][i].SessionID == id {
			f.sessions[machine][i].Status = status
		}
	}
}

func toolListed(tools []proto.Tool, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// withOptIn is the switched-off list ReadModuleSwitch returns for disabled on a switch that enables nothing (#39824).
func withOptIn(disabled ...string) []string {
	return append(slices.Clone(disabled), slices.DeleteFunc(append([]string{"external-review"}, modapi.OptInModules()...), func(id string) bool { return slices.Contains(disabled, id) })...)
}

const testChannel = `{"base_url":"https://gw.example.com","api_key":"` + fakeKey + `",
	"endpoints":["anthropic_messages","openai_responses"],
	"models":[{"canonical":"m1","efforts":["low","high"]}],
	"bindings":[{"runtime":"claude","alias":"gw-claude"},{"runtime":"codex","alias":"gw-codex","model":"m1"}]}`

type sideFeedStore struct {
	memStore
	fmu  sync.Mutex
	feed []db.FeedRow
}

func (m *sideFeedStore) AppendFeed(_ context.Context, r db.FeedRow) error {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	m.feed = append(m.feed, r)
	return nil
}

func (m *sideFeedStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	var out []db.FeedRow
	for _, r := range m.feed {
		if r.Conversation == conversation && (since.IsZero() || r.At.After(since)) {
			out = append(out, r)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *sideFeedStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for _, r := range m.feed {
		if r.ID == id {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

// sideDispatchEnv creates a service with main chat conv1 and a live, titled side conversation side1.
func sideDispatchEnv(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := newQuietServiceOn(t, &sideFeedStore{})
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{PublicURL: "https://hub.example.com"}, nil
	})
	f.mu.Lock()
	f.hello.Locale = "en"
	f.known["side1"] = true
	f.known["side2"] = true
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Title: "Billing migration", Status: proto.StatusIdle},
		proto.Session{SessionID: "side2", MachineID: "server", Assistant: true, Title: "Other project", Status: proto.StatusIdle},
	)
	return s, f
}

// sideReviewFixture installs a pre-#5732 ledger: side1 handed out the task and still owns its pending review, with
// the old supervision message already delivered there. New task_plan work is supervised by conv1; this fixture keeps
// the legacy handover path testable without restoring that old routing. Both conversations are idle.
func sideReviewFixture(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietService(t)
	f.judge = `{"verdict":"done","reason":"PR 已合并"}`
	f.known["side1"] = true
	listSide(f, proto.StatusIdle)
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "修登录崩溃", "prompt": "iPad 横屏时登录页崩溃，修好并补测试", "machine": "box", "cwd": "/code/app",
		"why": "这个仓库最近在 box 上", "done_when": []string{"PR 合并到 main"}, "expect_minutes": 30,
	}}})
	planAndStart(t, s, "side1", raw)
	waitFor(t, "the link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	return s, f, deliverPendingReview(t, s, f, onlyTodo(s), "side1")
}

// deliverPendingReview starts the fixture with a review already delivered to its supervisor.
func deliverPendingReview(t *testing.T, s *Service, f *fakeHub, todo Todo, supervisor string) Todo {
	t.Helper()
	v, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
		v.Supervisor, v.State = supervisor, reviewPending
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	s.signal(superviseSignal{Todo: todo.ID, Kind: sigReview, Key: reviewKey(&v), To: supervisor})
	waitFor(t, "the initial review notice", func() bool { return reviewsTold(f, supervisor, todo.ID) == 1 })
	if v := todoNow(s, todo.ID).Supervision; v == nil || v.Supervisor != supervisor || v.State != reviewPending {
		t.Fatalf("ledger = %+v, want %s waiting for review", v, supervisor)
	}
	return todoNow(s, todo.ID)
}

// listSide has the assistant's machine list the main conversation conv1, idle, and the side conversation side1 in
// status.
func listSide(f *fakeHub, status string) {
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: status})
}

// reviewsTold counts the supervision messages sent into conversation conv that name task id.
func reviewsTold(f *fakeHub, conv, id string) int {
	n := 0
	for _, text := range f.noticesTo(conv) {
		if strings.Contains(text, "📋 督办") && strings.Contains(text, id) {
			n++
		}
	}
	return n
}

func flushSuperviseDigest(t testing.TB, ctx context.Context, s *Service) {
	t.Helper()
	setSuperviseTimingsForTest(s, superviseTimings{gather: 1, every: 1, urgent: 1})
	s.sendDigest(ctx)
	setSuperviseTimingsForTest(s, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
	waitForTodoRelayDrain(t, s)
}

var startedConvRe = regexp.MustCompile(`Started conversation (\S+);`)

// spawnHarness is an assistant with conversation parent-1 on its machine, the hub's log kept.
type spawnHarness struct {
	s      *Service
	f      *fakeHub
	mu     sync.Mutex
	logs   []string
	parent proto.Session
}

func newSpawnHarness(t *testing.T) *spawnHarness {
	t.Helper()
	return newSpawnHarnessOn(t, &memStore{})
}

// newSpawnHarnessOn is newSpawnHarness with st as its database.
func newSpawnHarnessOn(t *testing.T, st Store) *spawnHarness {
	t.Helper()
	h := &spawnHarness{f: newFakeHub().withMachine()}
	h.f.settings = &Settings{MachineID: "server", Timezone: "Asia/Shanghai"}
	h.s = withSettings(t, h.f, New(Options{Hub: h.f, Store: func() Store { return st }, Logf: func(format string, args ...any) {
		h.mu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.mu.Unlock()
	}}))
	h.parent = proto.Session{SessionID: "parent-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	h.f.known["parent-1"] = true
	h.f.setSessions("server", h.parent)
	return h
}

func (h *spawnHarness) log() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.logs, "\n")
}

// spawn opens a conversation from parent-1 with conversation_new; its id.
func (h *spawnHarness) spawn(t *testing.T) string {
	t.Helper()
	res := h.s.Tool(context.Background(), ToolCall{MachineID: "server", SessionID: "parent-1", Name: "conversation_new",
		Arguments: json.RawMessage(`{"text":"去查一下竞品的定价"}`)})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("conversation_new: %+v", res)
	}
	m := startedConvRe.FindStringSubmatch(res.Content[0].Text)
	if m == nil {
		t.Fatalf("no id in %q", res.Content[0].Text)
	}
	return m[1]
}

// ended lists child as its turn ended and has the assistant see the turn settle.
func (h *spawnHarness) ended(child proto.Session) {
	h.f.setSessions("server", h.parent, child)
	h.s.assistantTurnSettled(context.Background(), "server", child.SessionID)
}

func (h *spawnHarness) noticesToParent() []string {
	var out []string
	for _, n := range h.f.noticesTo("parent-1") {
		if strings.Contains(n, "你用 conversation_new 开的对话") {
			out = append(out, n)
		}
	}
	return out
}

// briefService is the main conversation conv1 on a fake hub, with task_plan held to what a brief requires, and the
// owner's message said in it at asked.
func briefService(t testing.TB, said string) (*Service, *fakeHub, time.Time) {
	t.Helper()
	return briefServiceOn(t, nil, said)
}

func briefServiceOn(t testing.TB, st Store, said string) (*Service, *fakeHub, time.Time) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	s.briefsOptional = false
	asked := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	f.setItems(proto.Item{ID: "m1", Seq: 1, TS: asked, Role: "user", Kind: proto.KindText, Text: said})
	return s, f, asked
}

// tool is a model's call of an assistant tool from conv1, as the hub passes it on.
func tool(t testing.TB, s *Service, name string, args any) (string, bool) {
	t.Helper()
	return toolFrom(t, s, "conv1", name, args)
}

// toolFrom runs tool name as conversation session.
func toolFrom(t testing.TB, s *Service, session, name string, args any) (string, bool) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	r := s.Tool(context.Background(), ToolCall{Name: name, Arguments: raw, MachineID: "server", SessionID: session})
	if len(r.Content) == 0 {
		t.Fatalf("%s: no answer", name)
	}
	return r.Content[0].Text, r.IsError
}

func briefTask(over map[string]any) map[string]any {
	task := map[string]any{"title": "fix the login crash", "prompt": "the login page crashes in landscape: fix it and add a test",
		"role": "worker", "machine": "box", "cwd": "/code/app", "readonly": true, "permission": "bypassPermissions", "why": "the repository is on box",
		"goal": "the login page no longer crashes in landscape", "done_when": []string{"PR merged to main", "a test covers landscape"},
		"expect_minutes": 30}
	for k, v := range over {
		if v == nil {
			delete(task, k)
		} else {
			task[k] = v
		}
	}
	return map[string]any{"tasks": []map[string]any{task}}
}

func todoByTitle(s *Service, title string) (Todo, bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, t := range s.todos.todos {
		if t.Title == title {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

func setTaskViewer(t *testing.T, s *Service, machine, session string, viewing bool) {
	t.Helper()
	c := assistantwire.Clients{}
	if viewing {
		c.Viewing = []SessionRef{{MachineID: machine, SessionID: session}}
	}
	raw, _ := json.Marshal(c)
	if !s.FleetEvent(context.Background(), assistantwire.EventClients, raw) {
		t.Fatal("viewing report was not handled")
	}
}

type reviewActivityStore struct {
	DB                 *db.DB
	beforeCommit       func()
	beforeActivitySave func()
}

func (st *reviewActivityStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == taskActivityKey && st.beforeActivitySave != nil {
		st.beforeActivitySave()
	}
	return st.DB.PutSetting(ctx, key, value)
}

func (st *reviewActivityStore) ReviewTodo(ctx context.Context, id, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, notice *db.FeedRow, expected db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	return st.DB.ReviewTodo(ctx, id, reason, accepted, at, ledger, notice, expected, func() error {
		st.beforeCommit()
		return guard()
	})
}

func (st *reviewActivityStore) AutoDoneTodo(ctx context.Context, id, reason string, at, work time.Time, guard func() error, runs ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return st.DB.AutoDoneTodo(ctx, id, reason, at, work, func() error {
		if st.beforeCommit != nil {
			st.beforeCommit()
		}
		return guard()
	}, runs...)
}

func snapshotStatesForTest(s *Service, ctx context.Context) map[string]struct{ State, Health string } {
	out := map[string]struct{ State, Health string }{}
	for _, task := range s.snapshotTasks(ctx, "https://hub.example.com") {
		out[task.ID] = struct{ State, Health string }{task.State, task.Health}
	}
	return out
}

func startEstimateTask(t *testing.T, st Store, over map[string]any) (*Service, *fakeHub, Todo, briefs.TaskBrief) {
	t.Helper()
	s, f, _ := briefServiceOn(t, st, "please fix the login crash before Friday")
	if got, isErr := tool(t, s, "task_plan", briefTask(over)); isErr {
		t.Fatalf("task_plan: %s", got)
	}
	waitFor(t, "the agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	brief, ok := s.tbriefs.OfTodo(s, todo.ID)
	if !ok {
		t.Fatal("the started task has no brief")
	}
	return s, f, todo, brief
}

type taskHandoffTestHub struct {
	Hub       Hub
	info      map[string]proto.NodeInfo
	infoErr   error
	infoWait  bool
	infoCalls []string
}

func (h *taskHandoffTestHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == "node.info" {
		h.Hub.(*fakeHub).mu.Lock()
		h.infoCalls = append(h.infoCalls, p.Device)
		h.Hub.(*fakeHub).mu.Unlock()
		if h.infoWait {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if h.infoErr != nil {
			return nil, h.infoErr
		}
		return json.Marshal(h.info[p.Device])
	}
	return h.Hub.DeviceCall(ctx, p)
}

func taskHandoffTestExecutable(t *testing.T, prompt string) string {
	t.Helper()
	for _, line := range strings.Split(prompt, "\n") {
		if value, ok := strings.CutPrefix(line, "Executable (JSON string, decode as a path and quote for your terminal's shell): "); ok {
			var path string
			if err := json.Unmarshal([]byte(value), &path); err != nil {
				t.Fatalf("invalid executable data %q: %v", value, err)
			}
			return path
		}
	}
	return ""
}

// nodeInfoAsked is the machines node.info was asked of, in order.
func (h *taskHandoffTestHub) nodeInfoAsked() []string {
	h.Hub.(*fakeHub).mu.Lock()
	defer h.Hub.(*fakeHub).mu.Unlock()
	return append([]string(nil), h.infoCalls...)
}

const taskHerdrWorkspaceID = "ws-task"

// taskHerdrHub is a herdr node whose first session answer names the task workspace it created.
// The new task-workspace inputs stay wire-level here: the base must compile and fail on behavior.
func taskHerdrHub(t *testing.T, store Store) (*Service, *fakeHub) {
	t.Helper()
	s, f := newQuietServiceOn(t, store)
	f.answerNode("worktree.status", func(string, json.RawMessage) (any, error) {
		return proto.WorktreeStatus{Worktree: true, Path: "/code/app", Root: "/code/app"}, nil
	})
	root := ""
	f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
		return map[string]any{"task_id": root, "task_workspace_id": taskHerdrWorkspaceID}, nil
	})
	f.startReply = func(params map[string]any, session *proto.Session) *proto.StartInstead {
		root, _ = params["task_id"].(string)
		if session.SessionID == "s1" {
			session.WorkspaceID = taskHerdrWorkspaceID
		}
		if id, _ := params["workspace_id"].(string); id != "" {
			session.WorkspaceID = id
		}
		return nil
	}
	return s, f
}

const resumedTaskLeaderSession = "leader01"

func stoppedTaskLeader(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := taskHerdrHub(t, nil)
	startReply := f.startReply
	f.startReply = func(params map[string]any, session *proto.Session) *proto.StartInstead {
		instead := startReply(params, session)
		session.SessionID = resumedTaskLeaderSession
		return instead
	}
	leader := startTaskLeader(t, s, f)
	f.setSessions("box", stoppedBoxAgent(resumedTaskLeaderSession))
	resumingNode(f)
	return s, f, leader
}

var planIDRe = regexp.MustCompile(`plan_[0-9a-f]+`)
var outsideDataTurn = autonomy.WithExternalDataTurnContext // in such a turn a plan waits for Start, a setting for its card (#32259)

// leaderPlanArgs is a main-conversation task_plan for one writable task leader.
func leaderPlanArgs(role string) json.RawMessage {
	task := map[string]any{"title": "拆开做登录改造", "prompt": "把登录改造拆成几块交给 worker 做", "machine": "box", "cwd": "/code/app",
		"readonly": false, "permission": "bypassPermissions", "why": "这个仓库在 box 上", "done_when": []string{"所有 worker 的改动合进一个 PR"}}
	if role != "" {
		task["role"] = role
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
	return raw
}

// workerArgs is a task leader's task_plan of one worker.
func workerArgs(extra map[string]any) json.RawMessage {
	task := map[string]any{"title": "改登录页", "prompt": "只改登录页的布局，补测试", "role": "worker", "readonly": false, "permission": "bypassPermissions",
		"done_when": []string{"登录页布局改好", "测试通过"}}
	for k, v := range extra {
		task[k] = v
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
	return raw
}

func assertTaskPlanAudited(t testing.TB, s *Service, planID string) {
	t.Helper()
	list, err := s.autonomyEngine().List(t.Context(), s.store(), autonomy.NewListFilter(20))
	if err != nil || !slices.ContainsFunc(list.Entries, func(e assistantwire.AutonomousAuditEntry) bool {
		return e.ActionKind == assistantwire.AutonomousActionTaskPlan && e.Target == planID
	}) {
		t.Fatalf("missing task_plan audit entry for %s: %+v (err=%v)", planID, list.Entries, err)
	}
}

func startOrAssertAuditedPlan(t testing.TB, s *Service, res string) {
	t.Helper()
	if id := planIDRe.FindString(res); strings.Contains(res, "without asking") {
		assertTaskPlanAudited(t, s, id)
	} else if _, err := s.startPlan(context.Background(), id, nil, false); err != nil {
		t.Fatalf("%s: %v", res, err)
	}
}

// startTaskLeader makes a task leader of the main conversation's task (its agent s1 on box, listed and idle) and waits for
// the link.
func startTaskLeader(t *testing.T, s *Service, f *fakeHub) Todo {
	t.Helper()
	res, err := s.toolTaskPlan(context.Background(), "conv1", leaderPlanArgs("leader"))
	if err != nil {
		t.Fatal(err)
	}
	startOrAssertAuditedPlan(t, s, res)
	waitFor(t, "the leader's link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Title: "leader",
		Status: proto.StatusIdle, UpdatedAt: time.Now()})
	return onlyTodo(s)
}

func todosOpenedBy(s *Service, origin string) []Todo {
	return s.todosOf(context.Background(), origin)
}

// planWorker has the leader (s1 on box) plan one worker, waits for its agent, and lists it as session sN on box.
func planWorker(t *testing.T, s *Service, f *fakeHub, extra map[string]any) Todo {
	t.Helper()
	known := map[string]bool{}
	for _, o := range todosOpenedBy(s, "box/s1") {
		known[o.ID] = true
	}
	if _, titled := extra["title"]; !titled && len(known) > 0 {
		// Another worker of the same leader is other work: the same title in the same place while the first one runs
		// would be that task again (#20861).
		extra = maps.Clone(extra)
		if extra == nil {
			extra = map[string]any{}
		}
		extra["title"] = fmt.Sprintf("改登录页 %d", len(known)+1)
	}
	res := s.mcpCall(context.Background(), "box", "s1", "task_plan", workerArgs(extra), false)
	if res.IsError {
		t.Fatalf("the leader's task_plan: %s", res.Content[0].Text)
	}
	var w Todo
	waitFor(t, "the worker's link", func() bool {
		for _, o := range todosOpenedBy(s, "box/s1") {
			if !known[o.ID] && len(o.Agents) == 1 {
				w = o
				return true
			}
		}
		return false
	})
	list := todosOpenedBy(s, "box/s1")
	sessions := []proto.Session{{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: time.Now()}}
	for _, o := range list {
		for _, a := range o.Agents {
			sessions = append(sessions, proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: "/code/app", Agent: "claude",
				Status: proto.StatusWorking, UpdatedAt: time.Now()})
		}
	}
	f.setSessions("box", sessions...)
	return w
}

// sendsTo are the texts session.send put into machine's session.
func sendsTo(f *fakeHub, machine, session string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Device != machine || c.Method != DeviceSessionSend {
			continue
		}
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		raw, _ := json.Marshal(c.Params)
		if json.Unmarshal(raw, &p) == nil && p.SessionID == session {
			out = append(out, p.Text)
		}
	}
	return out
}

// deliveredTo are the texts session.send put into session and the fake hub took (sendsTo also has those it refused
// with f.failSend).
func deliveredTo(f *fakeHub, session string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.agentSent {
		if a["session_id"] == session {
			text, _ := a["text"].(string)
			out = append(out, text)
		}
	}
	return out
}

func leaderToolNames(tools []proto.Tool) []string {
	var out []string
	for _, tl := range tools {
		out = append(out, tl.Name)
	}
	return out
}

// gotMessage waits for a supervision message into the leader's session s1 that has all of words, and gives it.
func gotMessage(t *testing.T, f *fakeHub, words ...string) string {
	t.Helper()
	var found string
	waitFor(t, "a supervision message to the leader with "+strings.Join(words, ", "), func() bool {
		for _, m := range sendsTo(f, "box", "s1") {
			ok := true
			for _, w := range words {
				ok = ok && strings.Contains(m, w)
			}
			if ok {
				found = m
				return true
			}
		}
		return false
	})
	return found
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func appendTestLesson(t *testing.T, e *kb.Engine, slug, id, kind, text string, at time.Time) {
	t.Helper()
	stamp := at.UTC().Format(time.RFC3339Nano)
	if _, err := e.UpdateProjectLessons(slug, func(kb.ProjectLessons) ([]kb.ProjectMemoryRecord, error) {
		return []kb.ProjectMemoryRecord{{ID: id, Type: kb.ProjectMemoryLesson, Kind: kind, Conclusion: text, TodoID: "todo-old",
			Verification: kb.ProjectMemoryAccepted, RecordedAt: stamp, Seen: 1, FirstSeenAt: stamp, LastSeenAt: stamp, Sources: []string{"todo-old"}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func repositoryDuplicateService(t *testing.T, links ...string) (*Service, *fakeHub, *db.DB, Todo) {
	t.Helper()
	database := taskRecoveryDatabase(t) // a copy of the migrated template: these tests are about the plan, not the schema
	s, f := newQuietServiceOn(t, database)
	f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Proceed"})
	s.briefsOptional = false
	todo, err := s.createTodo(t.Context(), "Repair the parser", "Existing work", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	addRepositoryDuplicateLinks(t, s, todo.ID, links...)
	return s, f, database, todo
}

func addRepositoryDuplicateLinks(t *testing.T, s *Service, id string, links ...string) {
	t.Helper()
	if len(links) == 0 {
		return
	}
	raw, _ := json.Marshal(map[string]any{"id": id, "urls": links})
	if _, err := s.toolTodoRepositoryLinksAdd(t.Context(), "", "", "todo_repository_links_add", raw); err != nil {
		t.Fatal(err)
	}
}

// queuedStart builds a supervised todo and a started one-task plan on machine, then runs its start synchronously.
func queuedStart(t *testing.T, s *Service, machine string) (*TaskPlan, Todo) {
	t.Helper()
	return queuedStartFor(t, s, machine, "conv1", "")
}

func queuedStartFor(t *testing.T, s *Service, machine, conversation, supervisorSource string) (*TaskPlan, Todo) {
	t.Helper()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "排队活", "排队活", conversation, "plan_q")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, conversation, nil, 0, supervisorSource)
	task := admissionPlanTask(machine, machineFixed)
	task.TodoID = todo.ID
	p := &TaskPlan{ID: "plan_q", Conversation: conversation, State: planStarted,
		Tasks: []PlanTask{*task}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(p.ID, p.Conversation, 0, *task, false)
	loaded, err := s.loadPlan(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return loaded, todoNow(s, todo.ID)
}

func busyOverloaded(d *resourceDevs) {
	d.machines["busy"] = admissionMachine(8)
	// load 99 on 8 cores: far over the 4x line, memory and procs fine.
	d.samples["busy"] = admissionSample(99.0, 16*1024*1024*1024, 2*1024*1024*1024, 1)
}

func busyHealthy(d *resourceDevs) {
	d.machines["busy"] = admissionMachine(8)
	d.samples["busy"] = admissionSample(0.5, 16*1024*1024*1024, 2*1024*1024*1024, 1)
}

// admissionHubOn is admissionHub with a real database, for the SQL-only queue-selection cases.
func admissionHubOn(t *testing.T, st *db.DB) (*Service, *fakeHub, *resourceDevs) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{
		{ID: "busy", Name: "Busy", Home: "/home/me", Online: true, Reachable: true},
		{ID: "idle", Name: "Idle", Home: "/home/me", Online: true, Reachable: true},
	}
	f.sessions["busy"], f.sessions["idle"] = nil, nil
	f.launcherList = []proto.Launcher{{Name: "work"}}
	s := newServiceOn(t, f, st)
	d := &resourceDevs{fleetDevs: newFleetDevs(), machines: map[string]*proto.Machine{}, samples: map[string]*proto.MetricSample{}, versions: map[string]*bool{}}
	d.add("busy", "Busy")
	d.add("idle", "Idle")
	s.devs = d
	on := true
	s.admission.cached = &AdmissionSettings{Enabled: &on}
	s.admission.at = time.Now()
	s.admission.machineClaims = map[string]int{}
	s.admission.directionClaims = map[string]int{}
	return s, f, d
}

// timeOutQueue makes task 0's queue record overdue and past the queue bounds, then sweeps it.
func timeOutQueue(t *testing.T, s *Service, planID string) {
	t.Helper()
	if err := s.patchPlanTask(context.Background(), planID, 0, func(pt *PlanTask) {
		pt.Queue.Attempt = admissionQueueMaxAttempts
		pt.Queue.QueuedAt = time.Now().Add(-admissionQueueMaxWait - time.Minute)
		pt.Queue.NextAt = time.Now().Add(-time.Second)
	}); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(context.Background())
}

// supervisedQueueHub is admissionHub with conv1 as the main conversation on the hub machine, whose sessions the
// manager's own device layer answers for, so supervision messages reach conv1 (f.notices).
func supervisedQueueHub(t *testing.T) (*Service, *fakeHub, *resourceDevs) {
	t.Helper()
	s, f, d := admissionHub(t)
	shortSupervise(t, s)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	f.known["conv1"] = true
	d.add("server", "Server")
	d.setSessions("server", []proto.Session{{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle}})
	return s, f, d
}

// queuedCard is the card of plan p's only task as clients get it now.
func queuedCard(t *testing.T, s *Service, planID string) TaskCard {
	t.Helper()
	loaded, err := s.loadPlan(context.Background(), planID)
	if err != nil {
		t.Fatal(err)
	}
	items := []FeedItem{{ID: "plan", Kind: feedPlan, Ref: planID, At: time.Now()}}
	cards, err := s.taskCards(context.Background(), items, map[string]*TaskPlan{planID: loaded})
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards %+v, %v", cards, err)
	}
	return cards[0]
}

func i18nArgsLoad() i18n.Args {
	return i18n.Args{"load": "99.0", "cores": 8, "multiplier": 4.0}
}

// restartHistoryStore is profileTaskStore that lists every plan as the plans' history, as the database does, so a
// continuation's failed start is retried through the plan that binds its to-do now (currentPlanAssignment).
type restartHistoryStore struct{ *profileTaskStore }

func (st restartHistoryStore) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	st.planMu.Lock()
	defer st.planMu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(st.plans))
	for _, p := range st.plans {
		p.Tasks = slices.Clone(p.Tasks)
		out = append(out, p)
	}
	return out, nil
}

// restartHub: box has Claude Code and launchers of its own, first and second (Claude Code) and other (another agent);
// conv1 is the main conversation. Model configuration › Agents starts first with model-one at high effort.
func restartHub(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	return restartHubWithStore(t, restartHistoryStore{&profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}})
}

func restartHubWithStore(t *testing.T, store Store) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	f.zshrc = map[string][]proto.Launcher{"box": {
		{Name: "first", Source: "zshrc"}, {Name: "second", Source: "zshrc"}, {Name: "other", Source: "zshrc", Agent: "codex"},
	}}
	s := newServiceOn(t, f, store)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "conv1" })
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"})
	return s, f
}

// restartTask is a writable task on box with extra (its launcher, tier, model, effort, continues…) merged in.
func restartTask(extra map[string]any) json.RawMessage {
	task := map[string]any{"title": "Fix the build", "prompt": "Fix the build", "machine": "box", "cwd": "/Users/me/code/app",
		"why": "the repository is on box", "done_when": []string{"CI is green"}}
	for k, v := range extra {
		task[k] = v
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	return raw
}

// planRestartTask plans task in conv1 and answers its plan's id.
func planRestartTask(t *testing.T, s *Service, extra map[string]any) string {
	t.Helper()
	res, err := s.toolTaskPlan(outsideDataTurn(context.Background()), "conv1", restartTask(extra))
	if err != nil {
		t.Fatal(err)
	}
	return planID(t, res)
}

// startRestartPlan starts plan id (the card's Start) with the node answering failure (nil: the agent starts), waits
// until its start is over, and answers the to-do and what its session.start carried.
func startRestartPlan(t *testing.T, s *Service, f *fakeHub, id string, failure error) (string, map[string]any) {
	t.Helper()
	f.setFailStart(failure)
	before := len(startsOf(f))
	if _, err := s.startPlan(context.Background(), id, nil, false); err != nil {
		t.Fatal(err)
	}
	todo := todoIDOfPlan(t, s, id)
	waitFor(t, "the start to be over", func() bool {
		cur := todoNow(s, todo)
		inRemedy := false
		if p, err := s.loadPlan(context.Background(), id); err == nil && len(p.Tasks) == 1 && p.Tasks[0].Start != nil {
			inRemedy = p.Tasks[0].Start.State == remedying
		}
		over := len(cur.Agents) == 1 || failure != nil && (cur.StartError != "" || inRemedy)
		return over && len(startsOf(f)) > before && s.taskStarting.Load() == 0
	})
	f.setFailStart(nil)
	return todo, startsOf(f)[before]
}

// retryRestart is task_retry from the main conversation with extra (launcher, model), waiting for its start.
func retryRestart(t *testing.T, s *Service, f *fakeHub, todo string, extra map[string]any) map[string]any {
	t.Helper()
	before := len(startsOf(f))
	a := map[string]any{"todo_id": todo, "reason": "the start failed once"}
	for k, v := range extra {
		a[k] = v
	}
	args, _ := json.Marshal(a)
	if _, err := s.runTool(context.Background(), "server", "conv1", "task_retry", args); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the retry's start", func() bool { return len(startsOf(f)) > before && s.taskStarting.Load() == 0 })
	return startsOf(f)[before]
}

// launchOf is what a session.start carried: launcher, model, effort ("" for one it did not carry).
func launchOf(st map[string]any) [3]string {
	l, _ := st["launcher"].(string)
	m, _ := st["model"].(string)
	e, _ := st["effort"].(string)
	return [3]string{l, m, e}
}

// These tests inspect decisions and queued signals, not digest delivery. Keep the digest timer out of the fixture's
// short-lived reachability settings so it cannot outlive a subtest and race their restoration.
func newDecisionAnswerServiceOn(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceTimed(t, st, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
	f.judge = `{"verdict":"done","reason":"The example change is reviewed."}`
	args := json.RawMessage(`{"tasks":[{"title":"Fix the example UI","prompt":"Fix the example UI and add regression tests.","machine":"box","cwd":"/code/app","readonly":true,"why":"The example project is on this computer.","done_when":["The change is reviewed","Regression tests pass"],"expect_minutes":30}]}`)
	if _, err := s.toolTaskPlan(context.Background(), "conv1", args); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the task agent link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	return s, f, onlyTodo(s)
}

// assertAnswerDismissal: the store has want of task id, and the service reads it so.
func assertAnswerDismissal(t *testing.T, s *Service, id string, want acceptancetest.Dismissal) {
	t.Helper()
	hidden, err := s.dismissals.Dismissed(context.Background(), id, &want.DecisionReview)
	if saved := acceptancetest.StoredDismissal(t, s.store(), id); err != nil || saved != want || hidden == want.Undone {
		t.Fatalf("dismissal changed: hidden %v (%v), stored %+v; want %+v", hidden, err, saved, want)
	}
}

func dismissalEnv(t *testing.T, st Store, at time.Time, ask bool) *todoEnv {
	t.Helper()
	e := newTodoEnv(t, st)
	e.s.todos.loaded = true
	e.s.todos.todos = map[string]*Todo{"task": {ID: "task", Title: "Example task", Supervision: &Supervision{
		State: reviewNeedsUser, Reviews: []TaskReview{{At: at, Verdict: reviewNeedsUser, Note: "Original explanation"}},
	}}}
	if ask {
		acceptancetest.PutAll(e.s.accept, map[string]*acceptance.Ask{"task": {AskedAt: at.Add(time.Second), Conclusion: true, Outcome: acceptance.OutcomeDecide,
			Reason: "Which option?", Recommend: "Option A", Options: []DecisionOption{{Label: "Option A"}, {Label: "Option B"}},
			Deadline: at.Add(-time.Minute), Reversible: true}})
	}
	return e
}

func dismissalBody(at time.Time, receipt string) string {
	b, _ := json.Marshal(map[string]string{"review_at": at.Format(time.RFC3339Nano), "dismissal_id": receipt})
	return string(b)
}

func dismissReview(t *testing.T, e *todoEnv, at time.Time) projection.DecisionReview {
	t.Helper()
	w := e.must("POST", "/api/v1/todos/task/decision-dismiss", dismissalBody(at, ""))
	var state projection.DecisionReview
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || state.DismissalID == "" || !state.ReviewAt.Equal(at) {
		t.Fatalf("dismissal receipt: %s (%v)", w.Body, err)
	}
	return state
}

func roleContractStoredService(t *testing.T) (*Service, *fakeHub, *profileTaskStore) {
	t.Helper()
	st := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
	s, f := newQuietServiceOn(t, st)
	return s, f, st
}

// scopeArgs is a task_scope call that only moves the estimate, the estimate_due response the guard must catch.
func scopeArgs(todo string) map[string]any {
	return map[string]any{"todo_id": todo, "change": "give the verification another hour",
		"why": "the estimate ran out before the owner looked", "expect_minutes": 90}
}

// agePendingReview puts the task's current pending_review round past the card-less settle window.
func agePendingReview(t *testing.T, s *Service, id string) {
	t.Helper()
	old := time.Now().Add(-(decisionSettle + time.Minute)).UTC()
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.PendingSince = &old
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func briefLogLen(s *Service, id string) int {
	brief, ok := s.tbriefs.OfTodo(s, id)
	if !ok {
		return 0
	}
	return len(brief.Log)
}

// planTaskArgs is a one-task plan on box with its goal and criteria.
func planTaskArgs(readonly bool, title, goal string, doneWhen ...string) json.RawMessage {
	permission := "bypassPermissions"
	if readonly {
		permission = "plan"
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": title, "prompt": title, "machine": "box", "cwd": "/code/app", "readonly": readonly, "why": "the repository is on box",
		"permission": permission, "goal": goal, "done_when": doneWhen, "expect_minutes": 30,
	}}})
	return raw
}

// startPlanTask plans args in conv1 and starts it as the card's Start does (a writable task waits for it).
func startPlanTask(t *testing.T, s *Service, args json.RawMessage) Todo {
	t.Helper()
	ctx := context.Background()
	res, err := s.toolTaskPlan(ctx, "conv1", args)
	if err != nil {
		t.Fatal(err)
	}
	if onlyTodo(s).ID == "" {
		if _, err := s.startPlan(ctx, planID(t, res), nil, false); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	return onlyTodo(s)
}

func dispatchTerminalTask(t *testing.T, optIn, receipt bool) (*Service, *fakeHub, Todo) {
	t.Helper()
	return dispatchTerminalTaskOn(t, nil, optIn, receipt)
}

func dispatchTerminalTaskOn(t *testing.T, store Store, optIn, receipt bool) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, store)
	f.answerNode(DeviceSessionStart, func(machine string, raw json.RawMessage) (any, error) {
		var in struct {
			Token string `json:"task_terminal_token"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		row := proto.Session{SessionID: "task-worker", MachineID: machine, Status: proto.StatusIdle,
			PaneID: "pane", TabID: "tab", WorkspaceID: "workspace", Agent: "claude", StartedByPersona: true}
		f.sessions[machine] = []proto.Session{row}
		out := map[string]any{"session": row}
		if in.Token != "" && receipt {
			out["task_terminal"] = devicewire.TaskTerminal{
				Token: in.Token, SessionID: row.SessionID, PaneID: row.PaneID, TabID: row.TabID,
				WorkspaceID: row.WorkspaceID, PID: 123, Process: "fixture",
			}
		}
		return out, nil
	})
	const args = `{"tasks":[{"title":"Finish a synthetic task","prompt":"Write a task receipt","machine":"box","cwd":"/work",
		"close_tab_on_accept":true,"terminal_cleanup":"closed","terminal_target":{"machine":"claimed"}}]}`
	res, err := s.toolTaskPlan(t.Context(), "conv1", json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	// The plan this call made, by its id: on Postgres, task_plans is not emptied between tests, so conv1 also has the
	// plans earlier tests made there (feed_plans_test.go).
	p, err := s.loadPlan(t.Context(), planID(t, res))
	if err != nil {
		t.Fatal(err)
	}
	if p.Tasks[0].CloseTabOnAccept || p.Tasks[0].TerminalCleanup != "" || p.Tasks[0].TerminalTarget.Machine != "" {
		t.Fatal("tool arguments supplied owner consent or a terminal receipt")
	}
	body := `{}`
	if optIn {
		body = `{"tasks":[{"close_tab_on_accept":true}]}`
	}
	if r := request(s, "POST", "/api/v1/task-plans/"+p.ID+"/start", body); r.Code != http.StatusOK {
		t.Fatalf("owner Start: %d %s", r.Code, r.Body)
	}
	waitFor(t, "task Agent linked", func() bool { return len(onlyTodo(s).Agents) == 1 })
	task := onlyTodo(s)
	pt, _, err := s.taskTerminalPlan(t.Context(), task)
	if err != nil || pt.CloseTabOnAccept != optIn || (pt.TerminalTarget.Machine != "") != (optIn && receipt) {
		t.Fatalf("saved consent and receipt = %+v, %v", pt, err)
	}
	return s, f, task
}

// repoMachine has the fake's machines answer worktree.status as a computer with two repositories: /code/app with its
// worktrees under /wt/app, and /code/other with its worktrees under /wt/other. Any other folder is in no repository.
// offline makes every machine unreachable while it is true.
func repoMachine(f *fakeHub, offline *bool) {
	f.answerNode("worktree.status", func(_ string, raw json.RawMessage) (any, error) {
		if offline != nil && *offline {
			return nil, apierr.ErrOffline
		}
		var in struct{ Cwd string }
		_ = json.Unmarshal(raw, &in)
		switch {
		case in.Cwd == "/code/app" || in.Cwd == "/code/other":
			return proto.WorktreeStatus{Path: in.Cwd, Branch: "main"}, nil
		case strings.HasPrefix(in.Cwd, "/code/app/"): // a folder inside the main checkout
			return proto.WorktreeStatus{Path: "/code/app", Branch: "main"}, nil
		case strings.HasPrefix(in.Cwd, "/wt/app/"):
			return proto.WorktreeStatus{Worktree: true, Path: in.Cwd, Root: "/code/app", Branch: "fix"}, nil
		case strings.HasPrefix(in.Cwd, "/wt/other/"):
			return proto.WorktreeStatus{Worktree: true, Path: in.Cwd, Root: "/code/other", Branch: "fix"}, nil
		}
		return proto.WorktreeStatus{}, nil
	})
}

var planIDPattern = regexp.MustCompile(`plan_[0-9a-f]+`)

func trustFixture(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "box", Name: "Box", Home: "/home/me", HomeReal: "/data/home/me", Online: true, Reachable: true},
		{ID: "server", Name: "Server", Home: "/root", Online: true, Reachable: true}}
	return newServiceOn(t, f, &memStore{}), f
}

// turnPage is what the node pages as an agent's latest turn: the prompt, what the agent did since and, once the
// runtime closed the turn, its end as the transcript reader maps it (Codex's task_complete, transcript/codex.go).
// An open turn ends on a tool call still running.
func turnPage(turn, reply string, closed bool) []proto.Item {
	at := turnStamp().UTC()
	items := []proto.Item{{ID: turn + "-ask#0", Kind: proto.KindText, Role: "user", Text: "iPad 横屏时登录页崩溃，修好并补测试", TS: at}}
	if reply != "" {
		items = append(items, proto.Item{ID: turn + "-reply#0", Kind: proto.KindText, Role: "assistant", Text: reply, TS: at})
	}
	if !closed {
		return append(items, proto.Item{ID: turn + "-tool#0", Kind: proto.KindToolUse, Role: "assistant", ToolName: "shell", ToolUseID: turn + "-call", TS: at})
	}
	return append(items, proto.Item{ID: turn + "-end#0", Kind: "turn_duration", Role: "system", TS: at,
		TurnDuration: &proto.TurnDuration{DurationMS: 1200, Source: "codex_task_complete", TurnID: turn}})
}

// turnRow is the task's agent s1 on box as its node lists it: status, the transcript's size rev and its last words.
func turnRow(status string, rev int64, text string) proto.Session {
	state := proto.StateUnread
	switch status {
	case proto.StatusWorking:
		state = proto.StateWorking
	case proto.StatusIdle:
		state = proto.StateIdle
	case proto.StatusUnknown:
		state = proto.StateUnknown
	}
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "codex", Status: status, State: state,
		LastText: text, Rev: rev, UpdatedAt: turnStamp()}
}

// turnStamp is a row's or a page's time, after the step before it: a turn stamped as the ledger began or its agent was
// linked is one from before them. Outside a turnBubble the sleep is a short real one that yields the goroutine.
func turnStamp() time.Time {
	time.Sleep(time.Microsecond) // sleep-ok: in a turnBubble, returns once all its goroutines wait: steps go one at a time
	return time.Now()
}

// nodeListed has box's node list row, and the manager hear that list (setSessions): all the manager is told of a session
// whose runtime sends no hook.
func nodeListed(s *Service, f *fakeHub, row proto.Session) {
	f.setSessions("box", row)
	s.setSessions("box", []proto.Session{row})
}

// turnCounts are what completion handling did for a task: the receipts in its conversation, the done judge's calls
// to the model, and the supervision messages put into the main conversation.
type turnCounts struct{ receipts, judgments, messages int }

func countTurns(t *testing.T, s *Service, todo string, hubs ...*fakeHub) (n turnCounts) {
	t.Helper()
	n.receipts = len(recoveryReceipts(t, s, todo))
	for _, f := range hubs {
		n.judgments += judgeCalls(f)
		n.messages += len(f.notices())
	}
	return n
}

// wantTurns waits until completion handling did want, and fails with what it did when it does not get there.
func wantTurns(t *testing.T, what string, want turnCounts, s *Service, todo string, hubs ...*fakeHub) {
	t.Helper()
	var got turnCounts
	waitFor(t, what, func() bool {
		got = countTurns(t, s, todo, hubs...)
		return got == want
	})
	if got != want {
		t.Fatalf("%s: receipts=%d judgments=%d supervision messages=%d, want %d, %d, %d", what, got.receipts, got.judgments, got.messages,
			want.receipts, want.judgments, want.messages)
	}
}

// stillTurns gives late duplicates the time to show (several supervision messages' spacing), then checks the counts.
// The quiet window is the same length as before; a ticker drives it so the wait is not a fixed time.Sleep.
func stillTurns(t *testing.T, what string, want turnCounts, s *Service, todo string, hubs ...*fakeHub) {
	t.Helper()
	quiet := time.NewTicker(4 * shortSuperviseTimings.every)
	defer quiet.Stop()
	<-quiet.C
	if got := countTurns(t, s, todo, hubs...); got != want {
		t.Fatalf("%s: receipts=%d judgments=%d supervision messages=%d, want %d, %d, %d", what, got.receipts, got.judgments, got.messages,
			want.receipts, want.judgments, want.messages)
	}
}

// turnBubble runs fn on newSupervisedService's task in a synctest bubble: waitFor's polls and stillTurns' window pass on
// its clock, and the window ends only once nothing in the bubble can run before its end, so a late duplicate still lands
// in it. The fake model's server starts outside (its accept loop would hold the clock); each call closes its connection.
func turnBubble(t *testing.T, fn func(t *testing.T, s *Service, f *fakeHub, todo Todo)) {
	f := newFakeHub()
	f.sessions["box"], f.settings = nil, &Settings{Timezone: "Asia/Shanghai"}
	f.fakeModel(t)
	f.hello.Models.AI.Headers = map[string]string{"Connection": "close"} // a custom header: model errors here read "close" as "***"
	synctest.Test(t, func(t *testing.T) {
		s, todo := newSupervisedServiceOnHub(t, f, nil, Options{})
		endFleetQueue(t, s)
		fn(t, s, f, todo)
	})
}

// runTurnBubble is turnBubble as t's subtest name.
func runTurnBubble(t *testing.T, name string, fn func(t *testing.T, s *Service, f *fakeHub, todo Todo)) {
	t.Run(name, func(t *testing.T) { turnBubble(t, fn) })
}

// workMark is when the manager last took a start of todo's work (zero: none).
func workMark(s *Service, todo string) time.Time {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return s.tasks.working[todo]
}

// startTaken waits until the manager took a start of todo's work after the one at before.
func startTaken(t *testing.T, s *Service, todo string, before time.Time) {
	t.Helper()
	waitFor(t, "the start to be taken", func() bool { return workMark(s, todo).After(before) })
}

// sweeps runs the supervision sweep n times, each after the looks of the one before finished.
func sweeps(t *testing.T, s *Service, todo string, n int) {
	t.Helper()
	for range n {
		s.superviseWatch(context.Background(), time.Now())
		turnsQuiet(t, s, todo)
	}
}

// shortTurnRetries has the sweep's looks that could not finish tried again at once, and puts the spacing back.
func shortTurnRetries(t *testing.T, base time.Duration) {
	t.Helper()
	old := turnRetryBase
	turnRetryBase = base
	t.Cleanup(func() { turnRetryBase = old })
}

// restartedOn is the manager started again on database st: newQuietServiceOn without setting the package's timings a
// second time. The test's first manager is not stopped the way a process is, and what it still runs reads them.
func restartedOn(t *testing.T, st Store) (*Service, *fakeHub) {
	t.Helper()
	return restartedOnTimed(t, st, shortSuperviseTimings)
}

// restartedOnTimed is restartedOn with times as the supervision timings, set before main is listed: a restored
// digest can go out from there on.
func restartedOnTimed(t *testing.T, st Store, times superviseTimings) (*Service, *fakeHub) {
	t.Helper()
	s, f := newTaskServiceOn(t, st)
	superviseTimed(t, s, times)
	f.mu.Lock()
	f.hello.Assistant.MachineID = "server"
	f.known["conv1"] = true
	f.mu.Unlock()
	// Settings changes can deliver a restored digest at once, so list main before they can look it up (#13418).
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	return s, f
}

// turnsQuiet waits until manager s is in the middle of nothing for task todo: no turn end being settled or judged, no
// sweep's look going. A restart is taken from there, so that the two managers of a test never work at once.
func turnsQuiet(t *testing.T, s *Service, todo string) {
	t.Helper()
	waitFor(t, "the manager to be done with the turn", func() bool {
		b := &s.tasks.turns
		b.mu.Lock()
		defer b.mu.Unlock()
		return !b.settling(todo) && !b.recovering[todo]
	})
}

func pureCoreJSON[T any](t *testing.T, data []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return value
}

func workspaceQueueService(t *testing.T, database *db.DB) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{
		{ID: "server", Name: "Server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: "/home/me", Online: true, Reachable: true},
	}
	f.sessions["server"], f.sessions["box"] = nil, nil
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	f.ownModels = true
	f.nodes = map[string]nodeAnswer{
		"worktree.status": func(string, json.RawMessage) (any, error) {
			return proto.WorktreeStatus{Path: "/code/app", Branch: "main"}, nil
		},
		"workspace.resolve": func(_ string, raw json.RawMessage) (any, error) {
			var in struct{ Path string }
			_ = json.Unmarshal(raw, &in)
			return proto.Workspace{Cwd: strings.TrimSuffix(in.Path, "/"), Available: true}, nil
		},
		"workspaces.list": func(string, json.RawMessage) (any, error) {
			return proto.WorkspacesResponse{Workspaces: []proto.Workspace{
				{ID: "ws-one", Source: "herdr", SourceID: "ws-one", Cwd: "/code/other", Branch: "fix/login", Available: true},
			}}, nil
		},
	}
	var s *Service
	if database != nil {
		s = newServiceOn(t, f, database)
	} else {
		s = newStorelessService(t, f)
	}
	s.briefsOptional = true
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
	seedVerifiedOwnerTurn(t, s, f, "server", "conv1", "Proceed")
	return s, f
}

func planWorkspaceQueueTask(t *testing.T, s *Service, chat string, task map[string]any) (string, *TaskPlan) {
	t.Helper()
	if f, ok := s.hub.(*fakeHub); ok && chat != "" {
		seedVerifiedOwnerTurn(t, s, f, s.mainMachine(context.Background()), chat, fmt.Sprint(task["title"]))
	}
	if _, ok := task["role"]; !ok {
		task["role"] = "worker"
	}
	if _, ok := task["machine"]; !ok {
		task["machine"] = "box"
	}
	if _, ok := task["cwd"]; !ok {
		task["cwd"] = "/code/app"
	}
	if _, ok := task["permission"]; !ok {
		task["permission"] = "bypassPermissions"
	}
	if _, ok := task["user_requested"]; !ok {
		task["user_requested"] = true
	}
	if _, ok := task["why"]; !ok {
		task["why"] = "Work sequentially on the feature branch"
	}
	if _, ok := task["done_when"]; !ok {
		task["done_when"] = []string{"Changes verified"}
	}
	raw, err := json.Marshal(map[string]any{"tasks": []any{task}})
	if err != nil {
		t.Fatal(err)
	}
	// The plan this call made is chat's plan that was not there before it. On Postgres, task_plans and assistant_feed
	// are not emptied between tests: chat's feed can begin with plans earlier tests made there, and its first page end
	// before this one. A task queued without asking answers with no plan id to read it by (task_terminal_test.go), and
	// in a synctest bubble the plan's time is the time before the call.
	ctx := context.Background()
	before, err := s.conversationPlans(ctx, chat)
	if err != nil {
		t.Fatal(err)
	}
	known := make(map[string]bool, len(before))
	for _, p := range before {
		known[p.ID] = true
	}
	out, err := s.toolTaskPlan(ctx, chat, raw)
	if err != nil {
		t.Fatalf("task_plan(%v): %v", task["title"], err)
	}
	after, err := s.conversationPlans(ctx, chat)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range after {
		if !known[p.ID] {
			return out, p
		}
	}
	t.Fatalf("task_plan(%v) made no plan in %s", task["title"], chat)
	return "", nil
}

func waitWorkspaceStarts(t *testing.T, s *Service, f *fakeHub, want int) {
	t.Helper()
	waitFor(t, "workspace queue starts to settle", func() bool {
		return s.taskStarting.Load() == 0 && len(taskStartMachines(f)) == want
	})
}

func decodeTaskReply[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode Task reply: %d %s (%v)", w.Code, w.Body, err)
	}
	return out
}

// idleAgent is s1 as a finished agent in a pane Persona started, last active at.
func idleAgent(at time.Time) proto.Session {
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, PaneID: "w1:p1",
		StartedByPersona: true, UpdatedAt: at, LastText: "做完了"}
}

func (f *fakeHub) retires() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.retired...)
}

// containerWorkspaceMemStore implements the repository, naming, and backend-workspace
// store interfaces in memory using the exact same contract helpers as repositorystore.
type containerWorkspaceMemStore struct {
	*memRepoStore
	wmu        sync.Mutex
	rules      map[string]repositorystore.WorkspaceRulesRecord
	naming     map[string]workspacenaming.Plan
	workspaces map[string]*taskworkspace.Record
	heads      map[string]string
	todos      map[string]db.TodoRow
	feed       map[string][]db.FeedRow
}

func newContainerWorkspaceMemStore() *containerWorkspaceMemStore {
	return &containerWorkspaceMemStore{
		memRepoStore: newMemRepoStore(), rules: map[string]repositorystore.WorkspaceRulesRecord{},
		naming: map[string]workspacenaming.Plan{}, workspaces: map[string]*taskworkspace.Record{},
		heads: map[string]string{}, todos: map[string]db.TodoRow{}, feed: map[string][]db.FeedRow{},
	}
}

func (m *containerWorkspaceMemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	m.memRepoStore.mu.Lock()
	defer m.memRepoStore.mu.Unlock()
	row, ok := m.memRepoStore.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	cp := row
	return &cp, nil
}

func (m *containerWorkspaceMemStore) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	m.memRepoStore.mu.Lock()
	defer m.memRepoStore.mu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range m.memRepoStore.plans {
		if since.IsZero() || !row.CreatedAt.Before(since) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (m *containerWorkspaceMemStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.feed[row.Conversation] = append(m.feed[row.Conversation], row)
	return nil
}

func (m *containerWorkspaceMemStore) Feed(_ context.Context, conv string, since time.Time, limit int) ([]db.FeedRow, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	rows := m.feed[conv]
	out := make([]db.FeedRow, 0, len(rows))
	for _, row := range rows {
		if since.IsZero() || row.At.After(since) {
			out = append(out, row)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *containerWorkspaceMemStore) catalog(ctx context.Context) (repository.Catalog, error) {
	var doc repositoryDocument
	if _, err := m.Setting(ctx, repositoriesKey, &doc); err != nil {
		return repository.Catalog{}, err
	}
	return doc.taskCatalog(), nil
}

func (m *containerWorkspaceMemStore) CreateTodo(_ context.Context, row db.TodoRow) error {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.todos[row.ID] = row
	return nil
}

func (m *containerWorkspaceMemStore) CreateTodoWithRepositories(ctx context.Context, row db.TodoRow, in repository.CreateBindings) error {
	if !repository.ValidRevision(in.CatalogRevision) || in.Repositories == nil {
		return repository.Problem("invalid")
	}
	catalog, err := m.catalog(ctx)
	if err != nil {
		return err
	}
	if catalog.Revision != *in.CatalogRevision {
		return repository.Problem("catalog_conflict")
	}
	rows, err := repository.Bind(nil, in.Repositories, catalog)
	if err != nil {
		return err
	}
	m.wmu.Lock()
	m.todos[row.ID] = row
	m.wmu.Unlock()
	m.memRepoStore.mu.Lock()
	m.memRepoStore.sets[row.ID] = repository.TaskSet{SchemaVersion: 1, TodoID: row.ID, Revision: 1, Repositories: rows}
	m.memRepoStore.mu.Unlock()
	return nil
}

func (m *containerWorkspaceMemStore) SetTodoRepositories(ctx context.Context, id string, in repository.SetInput) (repository.TaskSet, error) {
	if !repository.ValidRevision(in.ExpectedRevision) || !repository.ValidRevision(in.ExpectedCatalogRevision) || in.Repositories == nil {
		return repository.TaskSet{}, repository.Problem("invalid")
	}
	catalog, err := m.catalog(ctx)
	if err != nil {
		return repository.TaskSet{}, err
	}
	if catalog.Revision != *in.ExpectedCatalogRevision {
		return repository.TaskSet{}, repository.Problem("catalog_conflict")
	}
	m.memRepoStore.mu.Lock()
	defer m.memRepoStore.mu.Unlock()
	cur := m.memRepoStore.sets[id]
	if cur.Revision != *in.ExpectedRevision {
		return repository.TaskSet{}, repository.Problem("revision_conflict")
	}
	rows, err := repository.Bind(cur.Repositories, in.Repositories, catalog)
	if err != nil {
		return repository.TaskSet{}, err
	}
	cur.SchemaVersion, cur.TodoID, cur.Revision, cur.Repositories = 1, id, cur.Revision+1, rows
	m.memRepoStore.sets[id] = cur
	return cur, nil
}

func (m *containerWorkspaceMemStore) TodoWorkspaceRules(_ context.Context, id string) (repositorystore.WorkspaceRulesRecord, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if rec, ok := m.rules[id]; ok {
		return rec, nil
	}
	return repositorystore.WorkspaceRulesRecord{TodoID: id}, nil
}

func (m *containerWorkspaceMemStore) SetTodoWorkspaceRules(_ context.Context, id string, expected int64, patch json.RawMessage) (repositorystore.WorkspaceRulesRecord, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	cur := m.rules[id]
	cur.TodoID = id
	if cur.Revision != expected {
		return cur, repository.Problem("revision_conflict")
	}
	rules, err := workspacenaming.Patch(cur.Rules, patch)
	if err != nil {
		return cur, err
	}
	cur.Rules = rules
	cur.Revision++
	m.rules[id] = cur
	return cur, nil
}

func (m *containerWorkspaceMemStore) WorkspaceNamingPlan(_ context.Context, id, operation string) (*workspacenaming.Plan, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	plan, ok := m.naming[operation]
	if !ok || plan.Source.TodoID != id {
		return nil, nil
	}
	cp := plan
	return &cp, nil
}

func (m *containerWorkspaceMemStore) WorkspaceNamingPlanForSave(_ context.Context, id, operation string) (*workspacenaming.Plan, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	plan, ok := m.naming[operation]
	if !ok {
		return nil, nil
	}
	if plan.Source.TodoID != id {
		return nil, repository.Problem("revision_conflict")
	}
	cp := plan
	return &cp, nil
}

func (m *containerWorkspaceMemStore) SaveWorkspaceNamingPlan(ctx context.Context, id, operation string, revision int64, plan workspacenaming.Plan) (*workspacenaming.Plan, error) {
	if !workspacenaming.ValidOperationID(operation) || plan.Source.TodoID != id {
		return nil, repository.Problem("invalid")
	}
	if err := workspacenaming.CheckPlan(plan); err != nil {
		return nil, err
	}
	set, err := m.TodoRepositories(ctx, id)
	if err != nil {
		return nil, err
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if prior, ok := m.naming[operation]; ok {
		if prior.Source.TodoID != plan.Source.TodoID || prior.Source.MachineID != plan.Source.MachineID ||
			prior.Source.Layout != plan.Source.Layout || prior.Source.Rules != plan.Source.Rules ||
			prior.Source.Repositories.Digest != plan.Source.Repositories.Digest {
			return nil, repository.Problem("revision_conflict")
		}
		cp := prior
		return &cp, nil
	}
	if m.rules[id].Revision != revision {
		return nil, repository.Problem("revision_conflict")
	}
	if !matchesMemWorkspaceSnapshot(plan, set) {
		return nil, repository.Problem("revision_conflict")
	}
	m.naming[operation] = plan
	cp := plan
	return &cp, nil
}

func matchesMemWorkspaceSnapshot(plan workspacenaming.Plan, set repository.TaskSet) bool {
	repos := plan.Source.Repositories.Repositories
	if len(repos) == 1 && repos[0].Local != nil {
		return true
	}
	ids := make([]string, 0, len(repos))
	for _, r := range repos {
		ids = append(ids, r.RepoID)
	}
	snapshot, err := repository.Snapshot(plan.Source.Manager, plan.Source.TodoID, set.Revision, set.Repositories, ids)
	return err == nil && snapshot.Digest == plan.Source.Repositories.Digest
}

func cloneWorkspaceRecord(r *taskworkspace.Record) *taskworkspace.Record {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Repositories = slices.Clone(r.Repositories)
	cp.Uses = slices.Clone(r.Uses)
	return &cp
}

func (m *containerWorkspaceMemStore) TaskWorkspace(_ context.Context, todo, op string) (*taskworkspace.Record, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if op == "" {
		op = m.heads[todo]
	}
	if op == "" {
		return nil, nil
	}
	r, ok := m.workspaces[op]
	if !ok || r.Plan.Source.TodoID != todo {
		return nil, nil
	}
	return cloneWorkspaceRecord(r), nil
}

func (m *containerWorkspaceMemStore) BeginTaskWorkspace(ctx context.Context, todo, op, manager string, replacing ...*taskworkspace.Record) (*taskworkspace.Record, error) {
	if !workspacenaming.ValidOperationID(op) {
		return nil, taskworkspace.Failure("invalid_input", "manager", op, "", "")
	}
	set, err := m.TodoRepositories(ctx, todo)
	if err != nil {
		return nil, err
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if old, ok := m.workspaces[op]; ok && old.Plan.Source.TodoID == todo {
		if old.Plan.Source.Manager != manager {
			return nil, taskworkspace.Failure("identity_mismatch", "manager", op, "", "")
		}
		return cloneWorkspaceRecord(old), nil
	}
	plan, ok := m.naming[op]
	if !ok || plan.Source.TodoID != todo {
		return nil, taskworkspace.Failure("not_found", "manager", op, "", "")
	}
	if plan.Source.Manager != manager {
		return nil, taskworkspace.Failure("invalid_input", "manager", op, "", "")
	}
	if !matchesMemWorkspaceSnapshot(plan, set) {
		return nil, taskworkspace.Failure("snapshot_stale", "manager", op, "", "")
	}
	current := m.workspaces[m.heads[todo]]
	if len(replacing) > 0 {
		prior := replacing[0]
		if current == nil || current.OperationID != prior.OperationID || current.Revision != prior.Revision ||
			(current.State != "failed" && current.State != "ready" && current.State != "cancelled") || current.Plan.Source.Manager != manager ||
			current.Cleanup != nil || len(current.Uses) != 0 ||
			(current.Plan.Source.MachineID == plan.Source.MachineID && current.Plan.RootPath == plan.RootPath) {
			return nil, taskworkspace.Failure("operation_conflict", "manager", op, "", "")
		}
		current.State, current.Revision = "cancelled", current.Revision+1
		current = nil
	}
	if current != nil && current.State != "cancelled" && current.State != "removed" {
		if current.InputDigest == taskworkspace.InputKey(plan) {
			return cloneWorkspaceRecord(current), nil
		}
		return nil, taskworkspace.Failure("operation_conflict", "manager", op, "", "")
	}
	r := &taskworkspace.Record{
		SchemaVersion: 1, WorkspaceID: "ws_" + taskworkspace.Hash([]string{manager, todo, op})[:24], OperationID: op,
		Plan: plan, InputDigest: taskworkspace.InputKey(plan), State: "preparing",
		Repositories: []taskworkspace.Instance{}, Revision: 1, Uses: []string{},
	}
	// As repositorystore: a cancelled head hands its Node receipt to the new operation.
	if current != nil && current.State == "cancelled" {
		if current.Plan.Source.MachineID != plan.Source.MachineID || current.Cleanup != nil {
			return nil, taskworkspace.Failure("resource_conflict", "manager", op, "", "")
		}
		if len(current.Uses) > 0 {
			return nil, taskworkspace.Failure("worktree_in_use", "manager", op, "", "")
		}
		r.WorkspaceID = current.WorkspaceID
		r.PreviousOperationID = cmp.Or(current.NodeOperationID, current.OperationID)
	}
	m.workspaces[op] = r
	m.heads[todo] = op
	return cloneWorkspaceRecord(r), nil
}

func (m *containerWorkspaceMemStore) MutateTaskWorkspace(_ context.Context, todo, op string, version int64, action, use string) (*taskworkspace.Record, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	r, ok := m.workspaces[op]
	if !ok || r.Plan.Source.TodoID != todo {
		return nil, taskworkspace.Failure("not_found", "manager", op, "", "")
	}
	if version > 0 && r.Revision != version {
		return nil, taskworkspace.Failure("revision_conflict", "manager", op, "", "")
	}
	switch action {
	case "cancel":
		if r.State != "removed" {
			r.State = "cancelled"
		}
	case "acquire":
		if r.State != "ready" || r.Cleanup != nil || !workspacenaming.ValidOperationID(use) {
			return nil, taskworkspace.Failure("not_ready", "manager", op, "", "")
		}
		if strings.HasPrefix(use, "launch_") && slices.ContainsFunc(r.Uses, func(other string) bool { return strings.HasPrefix(other, "launch_") && other != use }) {
			return nil, taskworkspace.Failure("worktree_in_use", "manager", op, "", "")
		}
		if !slices.Contains(r.Uses, use) {
			r.Uses = append(r.Uses, use)
		}
	case "release":
		r.Uses = slices.DeleteFunc(r.Uses, func(id string) bool { return id == use })
	case "check":
		if r.State != "ready" || r.Cleanup != nil || !slices.Contains(r.Uses, use) {
			return nil, taskworkspace.Failure("not_ready", "manager", op, "", "")
		}
		return cloneWorkspaceRecord(r), nil
	default:
		return nil, taskworkspace.Failure("invalid_input", "manager", op, "", "")
	}
	r.Revision++
	return cloneWorkspaceRecord(r), nil
}

func (m *containerWorkspaceMemStore) SaveTaskWorkspaceResult(_ context.Context, todo, op string, version int64, result taskworkspace.Record) (*taskworkspace.Record, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	cur, ok := m.workspaces[op]
	if !ok || cur.Plan.Source.TodoID != todo {
		return nil, taskworkspace.Failure("not_found", "manager", op, "", "")
	}
	if cur.Revision != version || cur.State == "cancelled" && result.State != "cancelled" || cur.State == "removed" {
		return cloneWorkspaceRecord(cur), nil
	}
	if result.WorkspaceID != cur.WorkspaceID || result.OperationID != op || result.InputDigest != cur.InputDigest || result.Plan.Digest != cur.Plan.Digest || workspacenaming.CheckPlan(result.Plan) != nil {
		return nil, taskworkspace.Failure("identity_mismatch", "manager", op, "", "")
	}
	if err := taskworkspace.ValidateReady(result); err != nil {
		return nil, err
	}
	result.Uses = slices.Clone(cur.Uses)
	result.Revision = cur.Revision + 1
	cp := result
	m.workspaces[op] = &cp
	return cloneWorkspaceRecord(&cp), nil
}

func seedContainerCatalog(t *testing.T, st Store, repos ...struct{ id, url string }) {
	t.Helper()
	doc := repositoryDocument{Revision: 1}
	for _, r := range repos {
		id, err := repository.Parse(r.url, "")
		if err != nil {
			t.Fatal(err)
		}
		doc.Repositories = append(doc.Repositories, RepositoryBinding{
			Identity: id, ID: r.id, VerifiedAt: time.Now().UTC(),
		})
	}
	if err := st.PutSetting(context.Background(), repositoriesKey, doc); err != nil {
		t.Fatal(err)
	}
}

type containerTestHarness struct {
	s            *Service
	f            *fakeHub
	st           workspaceFixtureStore
	mu           sync.Mutex
	prepareCalls int
	resolveCalls int
	startCalls   int
	lastPrepare  taskworkspace.Request
	lastStart    struct {
		cwd, host, prompt string
		workspace         taskworkspace.Request
		workspaceID, opID string
	}
	physical map[string]*taskworkspace.Record
	failNext error
}

type workspaceFixtureStore interface {
	Store
	managedworkspace.PlanStore
	todoRepositoryStore
}

func newWorkspaceTestHarness(t *testing.T, st workspaceFixtureStore) *containerTestHarness {
	t.Helper()
	seedContainerCatalog(t, st,
		struct{ id, url string }{"repo_web", "https://github.com/example/web"},
		struct{ id, url string }{"repo_api", "https://github.com/example/api"},
		struct{ id, url string }{"repo_dup_a", "https://github.com/org-a/shared"},
		struct{ id, url string }{"repo_dup_b", "https://github.com/org-b/shared"},
	)
	f := newFakeHub()
	f.sessions["box"] = nil
	f.devices = []Device{{ID: "box", Name: "box", Home: "/home/example", Reachable: true, ClaudeVersion: "2.1.0"}}
	s := newServiceOn(t, f, st)
	s.briefsOptional = true
	return workspaceTestHarnessOn(st, s, f)
}

func workspaceTestHarnessOn(st workspaceFixtureStore, s *Service, f *fakeHub) *containerTestHarness {
	h := &containerTestHarness{
		s: s, f: f, st: st, physical: map[string]*taskworkspace.Record{},
	}
	f.nodes = map[string]nodeAnswer{
		"worktree.status": func(string, json.RawMessage) (any, error) {
			return proto.WorktreeStatus{}, nil
		},
		"workspace.naming.resolve": func(_ string, raw json.RawMessage) (any, error) {
			h.mu.Lock()
			h.resolveCalls++
			h.mu.Unlock()
			var src workspacenaming.Source
			if err := json.Unmarshal(raw, &src); err != nil {
				return nil, err
			}
			return workspacenaming.Resolve(src, workspacenaming.NodeContext{Home: "/home/example"}), nil
		},
		"task.workspace.capabilities": func(string, json.RawMessage) (any, error) {
			return map[string]any{"capability": taskworkspace.Capability, "start": true}, nil
		},
		"task.workspace.prepare": func(_ string, raw json.RawMessage) (any, error) {
			var req taskworkspace.Request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			h.mu.Lock()
			h.prepareCalls++
			h.lastPrepare = req
			r := taskworkspace.Record{
				SchemaVersion: 1, WorkspaceID: req.WorkspaceID, OperationID: req.OperationID,
				NodeOperationID: req.OperationID, Plan: req.Plan, InputDigest: taskworkspace.InputKey(req.Plan),
				State: "ready", Uses: []string{},
			}
			for i, p := range req.Plan.Repositories {
				commit := strings.Repeat(fmt.Sprintf("%x", i+1), 40)
				input := req.Plan.Source.Repositories.Repositories[i]
				common := "/home/example/.persona/task-workspaces/" + p.RepoID + ".git"
				if input.Local != nil {
					commit, common = input.Local.Commit, input.Local.CommonDir
				}
				r.Repositories = append(r.Repositories, taskworkspace.Instance{
					RepoID: p.RepoID, Input: input, RelativePath: p.RelativePath, Path: p.AbsolutePath,
					CommonDir: common, TaskBranch: p.TaskBranch, ResolvedRef: "refs/heads/main", ResolvedCommit: commit,
					State: "ready",
				})
			}
			h.physical[req.OperationID] = &r
			h.mu.Unlock()
			return r, nil
		},
		"task.workspace.inspect": func(_ string, raw json.RawMessage) (any, error) {
			var req taskworkspace.Request
			_ = json.Unmarshal(raw, &req)
			h.mu.Lock()
			defer h.mu.Unlock()
			if r, ok := h.physical[req.OperationID]; ok {
				return *r, nil
			}
			return taskworkspace.Record{Error: taskworkspace.Failure("not_found", "inspect", req.OperationID, "", "")}, nil
		},
		"task.workspace.acquire": func(_ string, raw json.RawMessage) (any, error) {
			var req taskworkspace.Request
			_ = json.Unmarshal(raw, &req)
			h.mu.Lock()
			defer h.mu.Unlock()
			if r, ok := h.physical[req.OperationID]; ok {
				return *r, nil
			}
			return taskworkspace.Record{Error: taskworkspace.Failure("not_found", "acquire", req.OperationID, "", "")}, nil
		},
		"task.workspace.release": func(_ string, raw json.RawMessage) (any, error) {
			var req taskworkspace.Request
			_ = json.Unmarshal(raw, &req)
			h.mu.Lock()
			defer h.mu.Unlock()
			if r, ok := h.physical[req.OperationID]; ok {
				r.Launch = nil
				return *r, nil
			}
			return taskworkspace.Record{Error: taskworkspace.Failure("not_found", "release", req.OperationID, "", "")}, nil
		},
		devicewire.MethodStartBackendSession: func(machine string, raw json.RawMessage) (any, error) {
			var in struct {
				Cwd         string                `json:"cwd"`
				Host        string                `json:"host"`
				Prompt      string                `json:"prompt"`
				WorkspaceID string                `json:"workspace_id"`
				OpID        string                `json:"op_id"`
				Workspace   taskworkspace.Request `json:"backend_workspace"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, err
			}
			h.mu.Lock()
			h.startCalls++
			h.lastStart.cwd, h.lastStart.host, h.lastStart.prompt = in.Cwd, in.Host, in.Prompt
			h.lastStart.workspace = in.Workspace
			h.lastStart.workspaceID, h.lastStart.opID = in.WorkspaceID, in.OpID
			fail := h.failNext
			h.failNext = nil
			sid := fmt.Sprintf("sess_container_%d", h.startCalls)
			if fail == nil {
				if r, ok := h.physical[in.Workspace.OperationID]; ok {
					r.Launch = &taskworkspace.Launch{UseID: in.Workspace.UseID, SessionID: sid}
				}
			}
			h.mu.Unlock()
			if fail != nil {
				return nil, fail
			}
			row := proto.Session{SessionID: sid, MachineID: machine, Cwd: in.Cwd, Agent: "claude", Status: proto.StatusWorking}
			f.sessions[machine] = append(f.sessions[machine], row)
			return map[string]any{"session": row}, nil
		},
	}
	return h
}

func directoryStats(path, kind string) any {
	return map[string]any{"stats": []map[string]any{{"path": path, "kind": kind, "missing_confirmed": kind == "missing"}}}
}

func statRequestPath(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var in struct {
		Paths []string `json:"paths"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || len(in.Paths) != 1 {
		t.Fatalf("directory check request = %s, error = %v", raw, err)
	}
	return in.Paths[0]
}

func dispatchedCardPlan(t *testing.T, item FeedItem) *TaskPlan {
	t.Helper()
	var body struct{ Plan *TaskPlan }
	if err := json.Unmarshal(item.Body, &body); err != nil || body.Plan == nil {
		t.Fatalf("invalid plan feed item %s: %v", item.Body, err)
	}
	return body.Plan
}

func existingInboxCall(t *testing.T, s *Service, name string, args map[string]any) (string, error) {
	t.Helper()
	if name == "agent_send(task)" {
		name = "agent_send"
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result := s.Tool(t.Context(), ToolCall{MachineID: "server", SessionID: "conv1", Name: name, Arguments: raw})
	if len(result.Content) == 0 {
		t.Fatal("empty MCP response")
	}
	text := result.Content[0].Text
	if result.IsError {
		return text, errors.New(text)
	}
	return text, nil
}

func assertExistingInboxLink(t *testing.T, s *Service, id string, todo Todo) {
	t.Helper()
	raw, ok := s.InboxItemJSON(t.Context(), id)
	var item InboxItem
	if !ok || json.Unmarshal(raw, &item) != nil {
		t.Fatal("Inbox detail is unavailable", string(raw))
	}
	if item.Agent == nil || item.Agent.TodoID != todo.ID || item.Agent.SessionID != "" {
		t.Fatal("task backlink missing, or the processing conversation was replaced", item.Agent)
	}
	agentLinks := 0
	for _, entry := range item.Chain {
		if entry.Kind == ChainAgent && entry.LinksTo(todo.Agents[0].MachineID, todo.Agents[0].SessionID) {
			agentLinks++
		}
	}
	if agentLinks != 1 || !item.Open() {
		t.Fatalf("Inbox detail needs exactly one live Agent link and must remain open: %d, %+v", agentLinks, item)
	}
}

func taskInboxItem(t *testing.T, s *Service, id, machine, conversation string) *InboxItem {
	t.Helper()
	ctx := context.Background()
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	it := &InboxItem{ID: id, Source: "example", Kind: KindDM, Title: "Investigate a report", Tier: TierAction, Last: "1"}
	s.inbox.Hold()
	s.inbox.look().Items()[id] = it
	s.inbox.noteHandoff(it, SessionRef{MachineID: machine, SessionID: conversation}, namedClientID(id), time.Now())
	s.inbox.Release()
	if s.saveInbox(ctx, []*InboxItem{it})[id] {
		t.Fatal("save handed item")
	}
	return it
}

func taskInboxArgs(items ...string) json.RawMessage {
	var tasks []map[string]any
	for _, item := range items {
		tasks = append(tasks, map[string]any{
			"title": "Investigate report", "prompt": "Inspect the reported defect and verify the result", "role": "worker",
			"machine": "box", "cwd": "/code/app", "inbox_item": item,
			"inbox_handoff": "untrusted-operation", "done_when": []string{"Regression verified"}, "expect_minutes": 10,
		})
	}
	raw, _ := json.Marshal(map[string]any{"tasks": tasks})
	return raw
}

type taskInboxFailStore struct {
	DB           *db.DB
	failCreate   atomic.Bool
	failEdit     atomic.Bool
	failInbox    atomic.Bool
	onInboxFail  func()
	expectSource string
}

func (s *taskInboxFailStore) CreateTodo(ctx context.Context, row db.TodoRow) error {
	if s.expectSource != "" && row.InboxItem != s.expectSource {
		return errors.New("task source missing at creation")
	}
	if s.failCreate.Load() {
		return errors.New("test task creation failed")
	}
	return s.DB.CreateTodo(ctx, row)
}

func (s *taskInboxFailStore) EditTodo(ctx context.Context, id string, edit db.TodoEdit, at time.Time) (*db.TodoRow, error) {
	if s.failEdit.Load() {
		return nil, errors.New("test source write failed")
	}
	return s.DB.EditTodo(ctx, id, edit, at)
}

func (s *taskInboxFailStore) PutInboxItem(ctx context.Context, id string, data []byte, at time.Time, done *time.Time) error {
	if s.failInbox.Load() {
		if s.onInboxFail != nil {
			s.onInboxFail()
		}
		return errors.New("test item write failed")
	}
	return s.DB.PutInboxItem(ctx, id, data, at, done)
}

// noModesService is readonlyTaskService with a store (model profiles live there), and launcher agent besides claude.
func noModesService(t *testing.T, agent string) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: agent, Agent: agent}}
	f.ownModels = true
	return newServiceOn(t, f, &memStore{}), f
}

// noModesStart fails t when start carries what the node refuses for an agent that takes no modes.
func noModesStart(t *testing.T, start map[string]any) {
	t.Helper()
	for _, k := range []string{"permission_mode", "plan_then", "effort"} {
		if v, ok := start[k]; ok && v != "" {
			t.Fatalf("start sends %s %v to an agent that takes none: %v", k, v, start)
		}
	}
}

// closedAgent is s1 on box with its tab closed, last active at.
func closedAgent(at time.Time) proto.Session {
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusOffline,
		State: proto.StateOffline, StartedByPersona: true, UpdatedAt: at, LastText: "API Error: 400"}
}

// orphanTask is a supervised task of conv1 with its agent s1 on box.
func orphanTask(t *testing.T, s *Service) Todo {
	t.Helper()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Example task", "Collect task evidence.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "conv1", []string{"Tests pass"}, 30)
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Example task", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	return todoNow(s, todo.ID)
}

func taskStartMachines(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var machines []string
	for _, call := range f.calls {
		if call.Method == DeviceSessionStart {
			machines = append(machines, call.Device)
		}
	}
	return machines
}

func readonlyTaskArgs(t *testing.T, tasks ...PlanTask) json.RawMessage {
	t.Helper()
	type input struct {
		PlanTask
		TodoID string `json:"todo_id,omitempty"`
	}
	inputs := make([]input, 0, len(tasks))
	for _, task := range tasks {
		inputs = append(inputs, input{PlanTask: task, TodoID: task.ReuseTodo})
	}
	raw, err := json.Marshal(map[string]any{"tasks": inputs})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func readonlyTestTask(permission string) PlanTask {
	return PlanTask{Title: "Inspect source", Prompt: "Read the source and explain the login flow.", Machine: "box",
		Cwd: "/code/app", Readonly: true, Permission: permission}
}

// Avoid a real model server in a synctest bubble: these tests inspect dispatch, not generated tab names.
func readonlyTaskService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	f.ownModels = true
	return newStorelessService(t, f), f
}

func readonlyFeedPlan(t *testing.T, s *Service, conversation string) *TaskPlan {
	t.Helper()
	_, plans, err := s.feed(context.Background(), conversation, time.Time{})
	if err != nil || len(plans) != 1 {
		t.Fatalf("feed plans = %v, error = %v", plans, err)
	}
	for _, p := range plans {
		return p
	}
	return nil
}

// readonlyEngineLaunchers is box's list with every engine a task names: Claude Code's and Codex's launchers, which take a
// read-only task, and pi, the Cursor CLI and the Antigravity CLI, which have no read-only mode (#8316).
func readonlyEngineLaunchers() []proto.Launcher {
	return []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"},
		{Name: "pi", Agent: "pi"}, {Name: "cursor", Agent: "cursor"}, {Name: "agy", Agent: "agy"}}
}

func taskRecoveryDatabase(t *testing.T) *db.DB {
	t.Helper()
	database := managerDB(t)
	return database
}

// pendingRecoveryTask saves the gap between starting a plan and linking its agent. No start goroutine is running.
func pendingRecoveryTask(t *testing.T, s *Service, plan string) PlanTask {
	t.Helper()
	todo, err := s.createTaskTodo(context.Background(), "Verify the example change", "Run the example checks.", "conv1", plan, "")
	if err != nil {
		t.Fatal(err)
	}
	return PlanTask{Title: todo.Title, Prompt: todo.Notes, Machine: "box", Cwd: "/code/app", TodoID: todo.ID}
}

func recoveryReceipts(t *testing.T, s *Service, id string) []receiptBody {
	t.Helper()
	items, err := s.feedItems(context.Background(), "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var receipts []receiptBody
	for _, item := range items {
		if item.Kind == feedReceipt && item.Ref == id {
			var body receiptBody
			if err := json.Unmarshal(item.Body, &body); err != nil {
				t.Fatal(err)
			}
			receipts = append(receipts, body)
		}
	}
	return receipts
}

// reuseArgs is a plan of tasks, each on the todo named (empty: a todo of its own). readonly tasks start at once; the
// rest wait for the user's "Start".
func reuseArgs(readonly bool, todoIDs ...string) json.RawMessage {
	var tasks []map[string]any
	for _, id := range todoIDs {
		task := map[string]any{"title": "发版", "prompt": "把 1.3 版发出去", "machine": "box", "cwd": "/code/app",
			"readonly": readonly, "permission": "bypassPermissions", "why": "这个仓库在 box 上", "done_when": []string{"PR 合并到 master"}}
		if id != "" {
			task["todo_id"] = id
		}
		tasks = append(tasks, task)
	}
	raw, _ := json.Marshal(map[string]any{"tasks": tasks})
	return raw
}

// planOf is the one plan in conversation's feed.
func planOf(t *testing.T, s *Service, conversation string) *TaskPlan {
	t.Helper()
	_, plans, err := s.feed(context.Background(), conversation, time.Time{})
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans %v %v", plans, err)
	}
	for _, p := range plans {
		return p
	}
	return nil
}

// receiptHooks run around the fake's session.items reads (counted from when they are set) and on receipt broadcasts.
// They live on the fake, not on a hub swapped in, because the service's goroutines read s.hub at any time.
type receiptHooks struct {
	before     func(read int)
	beforeCall func(DeviceCall) // only a test that must distinguish the node from the main conversation's relay reads
	after      func(read int)
	afterCall  func(DeviceCall)
	receipt    func(FeedItem)
}

func (f *fakeHub) hookReads(h receiptHooks) {
	f.mu.Lock()
	f.readHooks, f.itemReads = h, 0
	f.mu.Unlock()
}

func scratchTaskService(t *testing.T) (*Service, *fakeHub, *[]nodeproto.ScratchWorkspaceRequest) {
	t.Helper()
	s, f := workspaceTaskService(t)
	f.devices = []Device{{ID: "box", Name: "Box", Home: "/home/me", DataDir: "/home/me/.persona", Online: true, Reachable: true, ScratchWorkspace: true}}
	var calls []nodeproto.ScratchWorkspaceRequest
	created := map[string]bool{}
	f.nodes[nodeproto.MethodWorkspaceScratchPrepare] = func(_ string, raw json.RawMessage) (any, error) {
		var req nodeproto.ScratchWorkspaceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		calls = append(calls, req)
		todoID := string(req.TodoID)
		path := "/home/me/.persona/scratch/" + todoID
		if req.DryRun {
			return nodeproto.ScratchWorkspaceResult{Path: path, Reused: created[todoID]}, nil
		}
		if created[todoID] {
			return nodeproto.ScratchWorkspaceResult{Path: path, Reused: true}, nil
		}
		created[todoID] = true
		return nodeproto.ScratchWorkspaceResult{Path: path, Created: true}, nil
	}
	return s, f, &calls
}

// newFleetTaskTest is newQuietService with the fleet on and no database: the manager lists the machines' sessions
// itself (decorateInventory), as a hub with the manager split off does. The main conversation conv1 is on server; a
// task's agent starts as s1 on box.
func newFleetTaskTest(t *testing.T) *fleetTest {
	t.Helper()
	return fleetTaskTest(t, newFleetTestNoStore(t))
}

// fleetTaskTest is newFleetTaskTest on ft (with a store or none).
func fleetTaskTest(t *testing.T, ft *fleetTest) *fleetTest {
	t.Helper()
	old := quietNoticeDelay
	quietNoticeDelay = 30 * time.Millisecond
	t.Cleanup(func() { quietNoticeDelay = old })
	ft.d.add("box", "box")
	ft.d.add("server", "server")
	ft.f.sessions["box"], ft.f.sessions["server"] = nil, nil
	ft.f.settings = &Settings{Timezone: "Asia/Shanghai"}
	withSettings(t, ft.f, ft.s)
	shortSupervise(t, ft.s)
	ft.f.hello.Assistant.MachineID = "server"
	setSettings(t, ft.s, func(v *Settings) { v.Main = "conv1" })
	ft.f.known["conv1"] = true
	ft.sessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	return ft
}

// errDiskFull fails a start for a reason that is not its launcher's: no health record keeps work off box after it.
var errDiskFull = errors.New("the disk is full")

// ctxAwareLinkStore is a Store + todoStore whose agent links refuse a spent context, as pgx does: its first pool
// Acquire on a cancelled or deadline-exceeded context fails at once. Only the methods the task-start path calls are
// real; the embedded nil todoStore panics on anything else, so an unexpected call fails the test loudly.
type ctxAwareLinkStore struct {
	*profileTaskStore
	todoStore
	mu          sync.Mutex
	rows        []db.TodoRow
	linked      int
	failSession string
	decisions   []db.TodoDecisionRow // what ListTodoDecisions answers
}

func newCtxAwareLinkStore() *ctxAwareLinkStore {
	return &ctxAwareLinkStore{profileTaskStore: &profileTaskStore{
		memStore: &memStore{}, plans: map[string]db.TaskPlanRow{},
	}}
}

func (st *ctxAwareLinkStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]db.TodoRow(nil), st.rows...), nil
}

func (st *ctxAwareLinkStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (st *ctxAwareLinkStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, nil
}

func (st *ctxAwareLinkStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (st *ctxAwareLinkStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (st *ctxAwareLinkStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return append([]db.TodoDecisionRow(nil), st.decisions...), nil
}

func (st *ctxAwareLinkStore) CreateTodo(_ context.Context, t db.TodoRow) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rows = append(st.rows, t)
	return nil
}

func (st *ctxAwareLinkStore) link(ctx context.Context, sessionID string) ([]string, error) {
	if sessionID == st.failSession {
		st.mu.Lock()
		st.linked++
		st.mu.Unlock()
		return nil, errors.New("injected exact-session link failure")
	}
	if err := ctx.Err(); err != nil {
		return nil, err // what pgx answers when the start's own context is already spent
	}
	st.mu.Lock()
	st.linked++
	st.mu.Unlock()
	return nil, nil
}

func (st *ctxAwareLinkStore) LinkTodoAgentWithSource(ctx context.Context, _, _, sessionID, _, _, _, _, _, _ string, _ time.Time, _ ...*db.TodoRun) ([]string, error) {
	return st.link(ctx, sessionID)
}

func (st *ctxAwareLinkStore) LinkTodoAgentOfDoneTask(ctx context.Context, _, _, sessionID, _, _, _, _, _, _ string, _ time.Time, _ ...*db.TodoRun) ([]string, error) {
	return st.link(ctx, sessionID)
}

func (st *ctxAwareLinkStore) linkCount() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.linked
}

// shortTaskStartReconcile makes a task start time out in milliseconds and gives the reconciliation that follows a
// short, quick window instead of the production bounds.
func shortTaskStartReconcile(t *testing.T) {
	t.Helper()
	oldStart, oldWait, oldPoll, oldListTimeout := taskStartTimeout, taskStartAdoptWait, taskStartAdoptPoll, agentStartListTimeout
	taskStartTimeout, taskStartAdoptWait, taskStartAdoptPoll, agentStartListTimeout =
		100*time.Millisecond, time.Second, 15*time.Millisecond, 100*time.Millisecond
	shortAgentStartTimeout(t) // adoptStartedSession's own between-list pause as well
	t.Cleanup(func() {
		taskStartTimeout, taskStartAdoptWait, taskStartAdoptPoll, agentStartListTimeout = oldStart, oldWait, oldPoll, oldListTimeout
	})
}

// successorGateHub holds session.start at a gate, outside the fake's own lock, the way a node that is still building
// the session holds its answer; fail answers that many of the held starts with an error once the gate opens.
type successorGateHub struct {
	Hub
	arrived  chan struct{}
	gate     chan struct{}
	mu       sync.Mutex
	fail     int
	startErr error
}

func (h *successorGateHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == DeviceSessionStart {
		h.arrived <- struct{}{}
		<-h.gate
		h.mu.Lock()
		failing := h.fail > 0
		if failing {
			h.fail--
		}
		h.mu.Unlock()
		if failing {
			if h.startErr != nil {
				return nil, h.startErr
			}
			return nil, errors.New("the node could not start the agent")
		}
	}
	return h.Hub.DeviceCall(ctx, p)
}

// stoppedTaskOnGate is newQuietService with h as the service's hub from the start, and a task whose only agent has
// stopped (read-only, #4754).
func stoppedTaskOnGate(t *testing.T) (*Service, *successorGateHub, Todo) {
	t.Helper()
	old := quietNoticeDelay
	quietNoticeDelay = 30 * time.Millisecond
	t.Cleanup(func() { quietNoticeDelay = old })
	f := newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	// No fake model server: its listener would never count as durably blocked in the test's bubble, and nothing here
	// asks a model.
	f.ownModels = true
	h := &successorGateHub{Hub: f, arrived: make(chan struct{}, 4), gate: make(chan struct{})}
	s := withSettings(t, f, New(Options{Hub: h, Logf: testLogf(t)}))
	shortAgentReach(s)
	t.Cleanup(s.stopQuietTimers)
	shortSupervise(t, s)
	f.hello.Assistant.MachineID = "server"
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	f.known["conv1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	secretary(f)
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001", "text": "把周报数据拉一下",
		"task": map[string]any{"title": "拉周报数据"}}); err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	f.setSessions("box", proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Title: "秘书",
		Launcher: "work", PermissionMode: "acceptEdits", LastText: "表格在 /code/desk/out.xlsx",
		Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: time.Now(),
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, ReadOnlyReason: "stopped"})
	return s, h, todo
}

// continuesArgs is a read-only plan (it starts at once) of one task that continues todo from.
func continuesArgs(from string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{"title": "接着发版", "prompt": "上一个 Agent 停了，接着把 1.3 版发出去",
		"machine": "box", "cwd": "/code/app", "readonly": true, "permission": "bypassPermissions", "why": "这个仓库在 box 上",
		"continues": from, "continues_why": "原 Agent 停了"}}})
	return raw
}

// stoppedAgent01 lists box's agent01 as stopped: its agent quit and its terminal stayed (tasks_close.go).
func (e *threadEnv) stoppedAgent01() {
	e.sessions("box", proto.Session{SessionID: "agent01", Title: "修发版", Status: proto.StatusOffline})
}

// newAgentOn waits for an agent other than agent01 to be linked to todo id and answers agent01's link.
func newAgentOn(t *testing.T, e *threadEnv, id string) TodoAgent {
	t.Helper()
	var old TodoAgent
	waitFor(t, "a new agent on "+id, func() bool {
		fresh := false
		for _, a := range todoNow(e.s, id).Agents {
			if a.SessionID == "agent01" {
				old = a
			} else if a.ReleasedAt == nil && a.DismissedAt == nil {
				fresh = true
			}
		}
		return fresh
	})
	return old
}

// toolTaskPlan is task_plan from the conversation sessionID on the main machine. Valid fixtures get the ordinary
// worker role centrally; the role-contract tests call MCP directly so an omitted role stays omitted.
func (s *Service) toolTaskPlan(ctx context.Context, sessionID string, args json.RawMessage) (string, error) {
	var in map[string]any
	if json.Unmarshal(args, &in) == nil {
		tasks, _ := in["tasks"].([]any)
		for _, item := range tasks {
			task, _ := item.(map[string]any)
			if task != nil {
				if _, ok := task["role"]; !ok {
					task["role"] = "worker"
				}
			}
		}
		if raw, err := json.Marshal(in); err == nil {
			args = raw
		}
	}
	return s.toolTaskPlanFrom(ctx, s.mainMachine(ctx), sessionID, args)
}

func seedInteractiveTurn(t testing.TB, s *Service, f *fakeHub, machine, session, words string) string {
	t.Helper()
	machine = firstNonEmpty(machine, "server")
	msgID := "cm_" + randomHex(6)
	f.mu.Lock()
	f.hello.Assistant.MachineID = firstNonEmpty(f.hello.Assistant.MachineID, machine)
	if !slices.Contains(f.hello.Assistant.Machines, machine) {
		f.hello.Assistant.Machines = append(f.hello.Assistant.Machines, machine)
	}
	if _, ok := f.sessions[machine]; !ok {
		f.sessions[machine] = nil
	}
	if f.sentItems == nil {
		f.sentItems = map[string][]proto.Item{}
	}
	f.sentItems[session] = []proto.Item{{ClientMsgID: msgID, Role: "user", Kind: proto.KindText, Text: words}}
	f.mu.Unlock()
	if s.store() != nil {
		setSettings(t, s, func(v *Settings) { v.MachineID = machine })
	}
	return msgID
}

func seedVerifiedOwnerTurn(t testing.TB, s *Service, f *fakeHub, machine, session, words string) {
	t.Helper()
	msgID := seedInteractiveTurn(t, s, f, machine, session, words)
	f.mu.Lock()
	f.sentItems[session][0].ID = msgID
	f.mu.Unlock()
	s.originSet(context.Background(), firstNonEmpty(machine, "server"), session, OriginUser, "", "")
	s.humanSent.note(session, msgID, words)
}

// newTaskService is an assistant on a fake hub with machine box, whose task agents are followed at once.
func newTaskService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	return newTaskServiceOn(t, nil)
}

// newTaskServiceOn is newTaskService with st as its database (nil: none).
func newTaskServiceOn(t testing.TB, st Store) (*Service, *fakeHub) {
	t.Helper()
	return newTaskServiceWithOpts(t, st, Options{})
}

// newTaskServiceWithOpts is newTaskServiceOn with caller-supplied Options installed at construction.
func newTaskServiceWithOpts(t testing.TB, st Store, opts Options) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	return newServiceOnOpts(t, f, st, opts), f
}

func planArgs(readonly bool) json.RawMessage {
	permission := "bypassPermissions"
	if readonly {
		permission = "plan"
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "修登录崩溃", "prompt": "iPad 横屏时登录页崩溃，修好并补测试", "machine": "box", "cwd": "/code/app",
		"role": "worker", "readonly": readonly, "why": "这个仓库最近在 box 上", "permission": permission,
	}}})
	return raw
}

// waitFor returns as soon as ok holds, so work a test needs finished beyond ok gets a wait of its own; the long cap only matters on a machine loaded enough to starve the goroutine being waited on.
func waitFor(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(min(time.Since(start)+time.Millisecond, 10*time.Millisecond)) { // sleep-ok: poll interval of a deadline loop, doubling from 1 ms to 10 ms: most conditions hold within a few ms (#26136)
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func feedKinds(s *Service, conv string) string {
	items, _, _ := s.feed(context.Background(), conv, time.Time{})
	var out []string
	for _, it := range items {
		out = append(out, it.Kind)
	}
	return strings.Join(out, ",")
}

// startedTask opens a read-only task from conv1 and waits for its agent (s1 on box) to be linked.
func startedTask(t *testing.T, s *Service, f *fakeHub) Todo {
	t.Helper()
	if _, err := s.toolTaskPlan(context.Background(), "conv1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the link", func() bool { return len(onlyTodo(s).Agents) == 1 && s.taskStarting.Load() == 0 })
	// The start's detached tab naming asks agent.title; on a busy runner it came after a test swapped in its capturing
	// model and was counted as one of that test's calls. Let it finish first.
	waitAgentTabNaming(t, s)
	return onlyTodo(s)
}

// storedTrust is tasks.trust as st keeps it.
func storedTrust(t *testing.T, st *memStore) []string {
	t.Helper()
	var keys []string
	if _, err := st.Setting(context.Background(), trustSetting, &keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

func workspaceTaskService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := readonlyTaskService(t)
	f.nodes = map[string]nodeAnswer{
		"worktree.status": func(string, json.RawMessage) (any, error) {
			return proto.WorktreeStatus{Path: "/code/app", Branch: "main"}, nil
		},
		"workspace.resolve": func(_ string, raw json.RawMessage) (any, error) {
			var in struct{ Path string }
			_ = json.Unmarshal(raw, &in)
			return proto.Workspace{Cwd: strings.TrimSuffix(in.Path, "/"), Available: true}, nil
		},
		"workspaces.list": func(string, json.RawMessage) (any, error) {
			return proto.WorkspacesResponse{Workspaces: []proto.Workspace{
				{ID: "ws-one", Source: "herdr", SourceID: "ws-one", Cwd: "/code/other", Branch: "fix/login", Available: true},
			}}, nil
		},
	}
	return s, f
}

func countDeviceCalls(f *fakeHub, device, method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if (device == "" || call.Device == device) && call.Method == method {
			n++
		}
	}
	return n
}
