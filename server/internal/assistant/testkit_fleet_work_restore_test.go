package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/codexq/codexqtest"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// workMemStore is a store with session_work and its events in memory, as Postgres keeps them.
type workMemStore struct {
	memStore
	wmu    sync.Mutex
	rows   map[[2]string]db.SessionWork
	events []db.WorkEvent
	// eventLag makes each event insert take this long, as a database round trip does (the service writes them
	// in the background, #4179).
	eventLag time.Duration
	// putSetting runs first in each PutSetting, failing it with its error (nil: none); failBatch fails each PutSettings.
	putSetting func(ctx context.Context, key string) error
	failBatch  atomic.Bool
}

func (m *workMemStore) PutSetting(ctx context.Context, key string, value any) error {
	if m.putSetting != nil {
		if err := m.putSetting(ctx, key); err != nil {
			return err
		}
	}
	return m.memStore.PutSetting(ctx, key, value)
}

func (m *workMemStore) PutSettings(ctx context.Context, values map[string]any) error {
	if m.failBatch.Load() {
		return errors.New("atomic settings write failed")
	}
	return m.memStore.PutSettings(ctx, values)
}

func (m *workMemStore) PutSessionWork(_ context.Context, w db.SessionWork) error {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	if m.rows == nil {
		m.rows = map[[2]string]db.SessionWork{}
	}
	m.rows[[2]string{w.MachineID, w.SessionID}] = w
	return nil
}

func (m *workMemStore) SessionWorks(_ context.Context, since time.Time) ([]db.SessionWork, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	var out []db.SessionWork
	for _, w := range m.rows {
		if w.TurnAt.After(since) || w.WakeAt != nil || !w.Work.RetiredAt.IsZero() && w.UpdatedAt.After(since) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (m *workMemStore) PruneSessionWork(context.Context, time.Time) error { return nil }

func (m *workMemStore) AddWorkEvent(_ context.Context, e db.WorkEvent) error {
	time.Sleep(m.eventLag) // sleep-ok: the fake store's configured write lag; moved unchanged from agents_work_test.go (#22546)
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.events = append(m.events, e)
	return nil
}

func (m *workMemStore) WorkEvents(context.Context, time.Time) ([]db.WorkEvent, error) {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	return append([]db.WorkEvent(nil), m.events...), nil
}

// transientService is a manager whose user never turned the triage on: only transient_retry's default is in force.
func transientService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := workService(t)
	s.work.switches = &TriageSwitches{}
	// Any model call would settle the turn as the model read it: none may happen with the triage off.
	f.triage = `{"phase":"blocked","on":"user","line":"选哪个"}`
	return s, f
}

func modelRetryService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	st := &memStore{}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	return s, f
}

// failAgain: s1 went on (the manager's "Continue", or the user) and its next turn, the i-th, ended on errText.
func failAgain(t *testing.T, s *Service, f *fakeHub, i int, errText string) {
	t.Helper()
	s.workStarted(context.Background(), "box", "s1", time.Now())
	c := apiErrorTurn("s1", errText)
	c.UpdatedAt = turnEnd.Add(time.Duration(i) * time.Minute)
	f.setSessions("box", c)
	triage(t, s, "s1")
}

func setGatewayHealth(s *Service, machine, launcher string) {
	s.models().HealthState().Mu.Lock()
	defer s.models().HealthState().Mu.Unlock()
	s.models().HealthLoadLocked(context.Background())
	s.models().HealthState().Recs[models.HealthKey(machine, launcher)] = &models.LauncherHealth{Machine: machine, Launcher: launcher,
		State: models.HealthFailing, Kind: models.ErrKindTimeout, CheckedAt: time.Now()}
}

const limitText = "You've hit your session limit · resets 4:20pm (UTC)"

// limitTurn is stopped on a subscription's usage limit, as the lists have it once decorated: its reset known, and
// whether the CLI said it goes on by itself.
func limitTurn(id string, reset time.Time, resumes bool) proto.Session {
	c := apiErrorTurn(id, limitText)
	c.TurnErrorKind, c.TurnErrorResetsAt, c.TurnErrorResumes = proto.TurnErrorUsageLimit, &reset, resumes
	return c
}

func workEvents(s *Service, kind string) int {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	n := 0
	for _, e := range s.work.testEvents {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func testEvents(s *Service) []db.WorkEvent {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	return append([]db.WorkEvent(nil), s.work.testEvents...)
}

func saturated(provider string, recovery time.Time, stale bool) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{
		Provider: provider, Accounts: 2, Available: 0, EarliestRecovery: &recovery, Stale: stale,
	}}}
}

// fakeDevices is the manager's own device layer for tests that only need an inert node; its implementation lives in
// platformtest so other packages can reuse it.
type fakeDevices = platformtest.FakeDevices

// These fixtures exercise the owner's standing authorization and revocation.
func alwaysIx(id, session string, keys ...string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash",
		ExpiresAt: time.Now().Add(time.Hour), Resumable: true, AlwaysKeys: keys}
}

// answerFleet is a manager with one agent session whose question waits for an answer; done is what its hook hears.
func answerFleet(t *testing.T) (*fleetTest, proto.Interaction, <-chan proto.Resolution) {
	t.Helper()
	ft := newFleetTest(t)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "abcdef12-agent", Title: "修登录", Cwd: "/code/app", Status: proto.StatusWorking,
		UpdatedAt: time.Now().UTC()}})
	ix := proto.Interaction{
		ID: "ix_ask1", MachineID: "mac", SessionID: "abcdef12-agent", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "发吗？", Options: []proto.QuestionOption{{Label: "发"}, {Label: "不发"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
	done := cardbooktest.AnswersTo(t, &ft.s.fleet.cards, pendCard(ft.s, cardbooktest.Card{Ix: ix}))
	if err := ft.st.InsertInteraction(context.Background(), ix); err != nil {
		t.Fatal(err)
	}
	return ft, ix, done
}

// startAttention runs s's live loop until the test ends: its devices keep every summary it hands over.
func startAttention(t *testing.T, s *Service) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.fleetLive().Loop(ctx)
}

// Screens with a dialog the manager can read (screen.ParseDialog). Raw node UI
// questions run before Assistant setup; permission fixtures explicitly require the owner.
const (
	pickModel    = "  Pick a model\n\n› 1. gpt-6\n  2. gpt-6-mini\n\n  Press enter to confirm or esc to go back\n"
	pickEffort   = "  Pick a reasoning level\n\n› 1. low\n  2. high\n\n  Press enter to confirm or esc to go back\n"
	dialogScreen = "────────────────────\n Do you want to proceed?\n ❯ 1. Yes\n   2. Type something.\n   3. No\n"
)

// cardNode is a node that shows a screen (session.screen) and takes Codex answers (codex.answer). Like a current
// node it says the revision of the dialog on a card's read ("dialog": dialog_rev), unless dialogRev says otherwise: ""
// is a node from before #5538 that says none, anything else the revision a node of another build parses.
type cardNode struct {
	mu        sync.Mutex
	answers   []map[string]any
	err       error
	screen    string
	dialogRev *string
	owned     bool           // the node says the captured Codex approval belongs to its app-server
	keysErr   error          // what session.keys answers
	held      map[string]any // what session.screen says of a message the session holds (#25941)
}

func (c *cardNode) setScreen(s string) {
	c.mu.Lock()
	c.screen = s
	c.mu.Unlock()
}

// newCardFleet is a manager whose machine "mac" has a cardNode.
func newCardFleet(t *testing.T, store bool) (*fleetTest, *cardNode) {
	t.Helper()
	ft := newFleetTestNoStore(t)
	if store {
		ft = newFleetTest(t)
	}
	setSettings(t, ft.s, func(v *Settings) { v.Main = "" }) // raw node UI protocol, before Assistant setup
	c := &cardNode{}
	ft.d.mu.Lock()
	ft.d.machines["mac"].call = func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		c.mu.Lock()
		defer c.mu.Unlock()
		switch method {
		case "session.screen":
			if c.screen == "node-error" {
				return nil, errNode
			}
			res := map[string]any{"text": c.screen, "codex_approval_owned": c.owned, "held": c.held}
			if c.dialogRev != nil {
				if *c.dialogRev != "" {
					res["dialog_rev"] = *c.dialogRev
				}
			} else if d := screen.ParseDialog(c.screen); d != nil && p["lines"] == float64(screen.DialogLines) && p["dialog"] == true {
				res["dialog_rev"] = d.Rev
			}
			return res, nil
		case "session.keys":
			if c.keysErr != nil {
				return nil, c.keysErr
			}
		case "codex.answer":
			c.answers = append(c.answers, p)
			if c.err != nil {
				return nil, c.err
			}
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{}, nil
	}
	ft.d.mu.Unlock()
	return ft, c
}

func pendingIDs(s *Service) map[string]string {
	out := map[string]string{}
	for _, ix := range s.pendingInteractions() {
		out[ix.ID] = ix.Kind
	}
	return out
}

// waitCards waits up to d for n interactions and says how long it took.
func waitCards(s *Service, n int, d time.Duration) (map[string]string, time.Duration) {
	start := time.Now()
	for len(pendingIDs(s)) < n && time.Since(start) < d {
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from fleet_cards_test.go (#22546)
	}
	return pendingIDs(s), time.Since(start)
}

func blockSession(ft *fleetTest, sess proto.Session) {
	sess.Status = proto.StatusBlocked
	ft.d.setSessions("mac", []proto.Session{sess})
	ft.s.syncScreenInteractions("mac", []proto.Session{sess})
}

func listCodex(s *Service, ixs ...proto.Interaction) {
	b, _ := json.Marshal(map[string]any{"interactions": ixs})
	s.syncCodexInteractions("mac", b)
}

// planFleet is a manager whose machine's node reads its transcript pages with read.
func planFleet(t *testing.T, store bool, read func(int) ([]proto.Item, bool, error)) *fleetTest {
	t.Helper()
	ft := newFleetTestNoStore(t)
	if store {
		ft = newFleetTest(t)
	}
	ft.d.mu.Lock()
	ft.d.machines["mac"].call = func(method string, params json.RawMessage) (any, error) {
		if method != "session.items" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		var p struct {
			Before int `json:"before_seq"`
		}
		_ = json.Unmarshal(params, &p)
		items, more, err := read(p.Before)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "has_more": more}, nil
	}
	ft.d.mu.Unlock()
	return ft
}

// shortScreenUpgrade has s's screen cards made without a dialog look again every 50 ms for a second
// (upgradeScreenCard). Call it before s gets a session list: each loop reads it as it starts.
func shortScreenUpgrade(s *Service) {
	s.fleet.upgradeEvery, s.fleet.upgradeFor = 50*time.Millisecond, time.Second
}

// InteractionRecord is fleetMem's interaction with its outcome (the "Change answer" route reads it).
func (m *fleetMem) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	for _, r := range m.recs {
		if r.Interaction.ID == id {
			r.Status, r.Resolution = m.status[id], m.res[id]
			return &r, nil
		}
	}
	return nil, nil
}

func (m *fleetMem) SkippedCodexQuestion(ctx context.Context, ix proto.Interaction) (bool, error) {
	rows, err := m.Interactions(ctx, ix.MachineID, ix.SessionID, 0)
	return codexqtest.SkippedCall(ix, rows), err
}

// delegateFleet is a manager with agents.delegate on and one agent session on "mac", whose assistant.delegate decides
// with decide; calls counts how often it was asked.
type delegateFleet struct {
	*fleetTest
	mu    sync.Mutex
	calls int
}

func newDelegateFleet(t *testing.T, decide func(DelegateParams) (DelegateResult, error)) *delegateFleet {
	t.Helper()
	ft := newFleetTest(t)
	setSettings(t, ft.s, func(v *Settings) { v.Main = "" }) // exercise the manual node-question fallback
	on := true
	ft.f.setHello(func(h *Hello) { h.Agents.Delegate.Enabled = &on }) // off by default
	list := []proto.Session{{SessionID: "s1", Title: "修登录", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()}}
	ft.d.setSessions("mac", list)
	ft.f.setSessions("mac", list...) // where messages to agents go (session.send through the hub)
	df := &delegateFleet{fleetTest: ft}
	ft.s.delegateHook = func(_ context.Context, p DelegateParams) (DelegateResult, error) {
		df.mu.Lock()
		df.calls++
		df.mu.Unlock()
		return decide(p)
	}
	return df
}

func (df *delegateFleet) delegateCalls() int {
	df.mu.Lock()
	defer df.mu.Unlock()
	return df.calls
}

func delegateQuestion(id string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "用哪个分支？", Options: []proto.QuestionOption{{Label: "main"}, {Label: "feat/x"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

// ask raises ix as a hook would; the channel has its answer once it has one.
func (df *delegateFleet) ask(ix proto.Interaction) <-chan proto.Resolution {
	out := make(chan proto.Resolution, 1)
	go func() {
		res, _ := df.s.waitInteraction(context.Background(), ix)
		out <- res
	}()
	return out
}

// askWorkCard raises ix, one of the manager's own cards about an agent's turn, as ask does, with the card in the
// manager's card table where openCard puts every such card: since #18157 an answer to it that sends the agent text is
// delivered from there, inside the resolve.
func (df *delegateFleet) askWorkCard(ix proto.Interaction) <-chan proto.Resolution {
	df.s.work.mu.Lock()
	df.s.work.init()
	df.s.work.cards[ix.ID] = ix
	df.s.work.mu.Unlock()
	return df.ask(ix)
}

func answerOf(t *testing.T, ch <-chan proto.Resolution) proto.Resolution {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("the hook got no answer")
	}
	return proto.Resolution{}
}

// pushedFor is the push for interaction id; nil when there was none.
func (df *delegateFleet) pushedFor(id string) *proto.Interaction {
	for _, n := range df.f.pushed() {
		if n.Interaction != nil && n.Interaction.ID == id {
			return n.Interaction
		}
	}
	return nil
}

// shownAs is each time the hub was told of interaction id (fleet.interaction), in order.
func (df *delegateFleet) shownAs(id string) []proto.Interaction {
	var out []proto.Interaction
	for _, raw := range df.toldOf(assistantwire.EventFleetInteraction) {
		var p assistantwire.FleetInteraction
		if json.Unmarshal(raw, &p) == nil && p.Interaction.ID == id {
			out = append(out, p.Interaction)
		}
	}
	return out
}

func (df *delegateFleet) resolvedAs(id string) *assistantwire.FleetResolved {
	for _, raw := range df.toldOf(assistantwire.EventFleetResolved) {
		var p assistantwire.FleetResolved
		if json.Unmarshal(raw, &p) == nil && p.ID == assistantwire.FleetResolvedID(id) {
			return &p
		}
	}
	return nil
}

func resumable(id string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, OutwardWrite: true,
		ExpiresAt: time.Now().Add(time.Hour), Resumable: true}
}

// restoreMem is the interactions table as the next manager reads it: the resumable ones still pending, the others
// cancelled (db ExpireStaleInteractions).
type restoreMem struct{ *fleetMem }

func (r *restoreMem) ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	r.fmu.Lock()
	defer r.fmu.Unlock()
	var out []proto.Interaction
	var cancelled []proto.Interaction
	for _, rec := range r.recs {
		switch id := rec.Interaction.ID; {
		case r.status[id] != "pending":
		case rec.Interaction.Resumable, rec.Interaction.IsNativeCodexQuestion(): // as the startup query keeps them
			out = append(out, rec.Interaction)
		default:
			r.status[id] = "cancelled"
			cancelled = append(cancelled, rec.Interaction)
		}
	}
	return out, cancelled, nil
}

// ResumableInteractions is the read-only startup retry: unlike
// ExpireStaleInteractions it never cancels cards created by the current process.
func (r *restoreMem) ResumableInteractions(context.Context) ([]proto.Interaction, error) {
	r.fmu.Lock()
	defer r.fmu.Unlock()
	var out []proto.Interaction
	for _, rec := range r.recs {
		if r.status[rec.Interaction.ID] == "pending" && rec.Interaction.Resumable && rec.Interaction.ExpiresAt.After(time.Now()) {
			out = append(out, rec.Interaction)
		}
	}
	return out, nil
}

// restoreOver is restoreMem with some methods replaced, as fleetOver is fleetMem: a func field set runs instead of the
// method of its name, a nil one runs restoreMem's own.
type restoreOver struct {
	*restoreMem
	expireStale       func(ctx context.Context) ([]proto.Interaction, []proto.Interaction, error)
	setting           func(ctx context.Context, key string, out any) (bool, error)
	finishInteraction func(ctx context.Context, id, status string, res *proto.Resolution) error
	finishOccurrence  func(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error)
	interactionRecord func(ctx context.Context, id string) (*db.InteractionRecord, error)
}

func (o *restoreOver) ExpireStaleInteractions(ctx context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	if o.expireStale != nil {
		return o.expireStale(ctx)
	}
	return o.restoreMem.ExpireStaleInteractions(ctx)
}
func (o *restoreOver) Setting(ctx context.Context, key string, out any) (bool, error) {
	if o.setting != nil {
		return o.setting(ctx, key, out)
	}
	return o.restoreMem.Setting(ctx, key, out)
}
func (o *restoreOver) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error {
	if o.finishInteraction != nil {
		return o.finishInteraction(ctx, id, status, res)
	}
	return o.restoreMem.FinishInteraction(ctx, id, status, res)
}
func (o *restoreOver) FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	if o.finishOccurrence != nil {
		return o.finishOccurrence(ctx, ix, status, res)
	}
	return o.restoreMem.FinishInteractionOccurrence(ctx, ix, status, res)
}
func (o *restoreOver) InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	if o.interactionRecord != nil {
		return o.interactionRecord(ctx, id)
	}
	return o.restoreMem.InteractionRecord(ctx, id)
}

// slowEndMem holds the first interaction outcome write until release is closed, so a test can act inside it.
type slowEndMem struct {
	*fleetMem
	entered, release chan struct{}
	once             sync.Once
	mu               sync.Mutex
	ends             []string // the statuses written, in order
}

func (m *slowEndMem) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error {
	m.mu.Lock()
	m.ends = append(m.ends, status)
	m.mu.Unlock()
	m.once.Do(func() {
		close(m.entered)
		<-m.release
	})
	return m.fleetMem.FinishInteraction(ctx, id, status, res)
}

func (m *slowEndMem) written() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.ends)
}

// hold registers card ix as pending, not told yet (as a card the assistant or a supervisor holds).
func (ft *fleetTest) hold(ix proto.Interaction) {
	pendCard(ft.s, cardbooktest.Card{Ix: ix})
}

// summaryIn is the entry of list with the id canon: how a fake's Summary answers from its List.
func summaryIn(list []devices.Summary, canon string) (devices.Summary, bool) {
	for _, s := range list {
		if s.ID == canon {
			return s, true
		}
	}
	return devices.Summary{}, false
}

// aliasDevs are devices where an id another machine absorbed names that machine, as the real ones have it.
type aliasDevs struct {
	*fleetDevs
	alias map[string]string
}

func (d *aliasDevs) Canonical(id string) string {
	if to, ok := d.alias[id]; ok {
		return to
	}
	return id
}

func (d *aliasDevs) Summary(id string) (devices.Summary, bool) {
	return summaryIn(d.List(), d.Canonical(id))
}

// runSupervisedBubble is runFleetBubble on newSupervisedEnv(t, background). finishNow's wait for a push or card the
// decision started passes on the bubble's clock, and ends only once every such push and card has landed.
func runSupervisedBubble(t *testing.T, name string, background bool, fn func(t *testing.T, e *supervisedEnv)) {
	runBubble(t, name, func(t *testing.T) {
		e := newSupervisedEnv(t, background)
		endFleetQueue(t, e.s)
		fn(t, e)
	})
}

// finishOnce drives one finished turn of sess (supAgent on mac) and decides it at once.
func (e *supervisedEnv) finishOnce(sess proto.Session) {
	e.t.Helper()
	e.holdDone()
	driveAgentDone(e.fleetTest, sess)
	e.finishNow()
}

// supAgent is the Agent the tests drive: its id is long enough for agent_supervise to name it.
const supAgent = "s1agent0"

// supAgentSession is agentSession (feishu_agent_done_test.go) as supAgent.
func supAgentSession() proto.Session {
	sess := agentSession()
	sess.SessionID = supAgent
	return sess
}

// supervisedEnv is a manager whose assistant runs on "server" with the main conversation conv1, the leader conversation
// lead1, the side conversation side1 and the background supervisor bg1 (on unless background is false: then the main
// conversation follows its own tasks up). Tasks are not quiet (main_tasks_quiet off), so nothing but supervision keeps
// a finished turn from the pushes. The Lark bot is paired with its pushes switch on, and the Agent supAgent is listed on mac.
// logs keeps what the assistant logged.
type supervisedEnv struct {
	*fleetTest
	mu   sync.Mutex
	logs []string
}

func newSupervisedEnv(t *testing.T, background bool) *supervisedEnv {
	t.Helper()
	return newSupervisedEnvWith(t, background, nil)
}

// task is a to-do opened from conversation origin with the Agent supAgent on it, its ledger naming supervisor ("": none), as
// the start of a planned task writes it (tasks_start.go: superviseTodo, then the Agent linked).
func (e *supervisedEnv) task(origin, supervisor string) Todo {
	e.t.Helper()
	ctx := context.Background()
	todo, err := e.s.createTodo(ctx, "修登录崩溃", "iPad 横屏时登录页崩溃", origin, "")
	if err != nil {
		e.t.Fatal(err)
	}
	if supervisor != "" {
		e.s.superviseTodo(ctx, todo.ID, supervisor, []string{"PR 合并到 main"}, 30)
	}
	if err := e.s.linkTodoAgent(ctx, todo.ID, "mac", supAgent, "修登录", "/code/app", "claude"); err != nil {
		e.t.Fatal(err)
	}
	return todoNow(e.s, todo.ID)
}

// agentDoneCards are the Lark cards posted for an Agent's finished turn (they carry the reply hint, #5438).
func (e *supervisedEnv) agentDoneCards() []map[string]any {
	hint := i18n.T("", "assistant-feishu_cards.agent_done_reply_hint")
	var out []map[string]any
	for _, p := range e.f.appParams(AppFeishu, FeishuPost) {
		if card, _ := p["card"].(string); strings.Contains(card, hint) {
			out = append(out, p)
		}
	}
	return out
}

// holdDone puts the finished turn's delay out of the test's reach (an hour), so finishNow decides it instead.
func (e *supervisedEnv) holdDone() {
	e.f.mu.Lock()
	e.f.hello.Notify.DoneDelayMS = 3_600_000
	e.f.mu.Unlock()
}

// finishNow runs the delayed decision on supAgent's latest turn end now (notifyFinishedNow), as its timer would, so the
// check that follows does not depend on the delay's timer firing in time.
func (e *supervisedEnv) finishNow() {
	e.t.Helper()
	gen := 0
	waitFor(e.t, "the turn's end tracked", func() bool {
		var ok bool
		gen, ok = donealert.TurnGen(&e.s.fleet.done, "mac/"+supAgent)
		return ok
	})
	e.s.notifyFinishedNow("mac", supAgent, gen, e.s.notifyTimings(), supervisionEnd{})
	// A push and a Feishu card the decision made go out on goroutines of their own (deliver, feishuAgentDone), and
	// nothing marks one that was never started: give them a moment to land before a check that none did.
	time.Sleep(100 * time.Millisecond) // sleep-ok: a negative check, no event marks a push or card that was not sent
}

// donePushes are the phone's "finished" pushes for the Agent supAgent.
func (e *supervisedEnv) donePushes() []Notification {
	var out []Notification
	for _, p := range e.pushesOf(assistantwire.NotifyDone, 0, 0) {
		if p.SessionID == supAgent {
			out = append(out, p)
		}
	}
	return out
}

// oneDonePush checks that supAgent's finished turn was pushed to the phone once. deliver sends the push on a goroutine
// of its own, apart from the Lark card's (feishuAgentDone), so a card that has landed says nothing of the push: wait
// for the push as for the card, then count (#8684).
func (e *supervisedEnv) oneDonePush(t *testing.T) {
	t.Helper()
	waitFor(t, "the finished push", func() bool { return len(e.donePushes()) >= 1 })
	if got := e.donePushes(); len(got) != 1 {
		t.Fatalf("pushed %d finished pushes, want 1: %+v", len(got), got)
	}
}

// logged are the lines logged so far that contain all of want.
func (e *supervisedEnv) logged(want ...string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
next:
	for _, l := range e.logs {
		for _, w := range want {
			if !strings.Contains(l, w) {
				continue next
			}
		}
		out = append(out, l)
	}
	return out
}

// fastDone shortens the finished push's delay for a test.
func fastDone(ft *fleetTest) { doneDelay(ft, 50) }

// doneDelay sets the finished push's delay to ms, with a minute for a long turn.
func doneDelay(ft *fleetTest, ms int64) {
	ft.f.mu.Lock()
	ft.f.hello.Notify = assistantwire.NotifyTimings{DoneDelayMS: ms, LongTurnMS: 60_000}
	ft.f.mu.Unlock()
}

// fleetOf300 is a manager whose one machine lists 300 finished sessions.
func fleetOf300(logf func(string, ...any)) *Service {
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	s := New(Options{Hub: f, Logf: logf, Devices: d})
	list := make([]proto.Session, 300)
	for i := range list {
		list[i] = proto.Session{SessionID: fmt.Sprintf("s%03d", i), Cwd: "/code/app", Agent: "claude",
			Status: proto.StatusDone, PaneID: fmt.Sprintf("p%d", i), SpaceName: "app", Title: "a session", LastText: "done"}
	}
	d.setSessions("mac", list)
	return s
}

// clearReadStateTimes lets two independent reads be compared when an unpublished row gets each read's own time.
func clearReadStateTimes(rows []proto.Session) {
	for i := range rows {
		rows[i].StateSince = time.Time{}
	}
}

func listed(t *testing.T, s *Service, machine, sid string) proto.Session {
	t.Helper()
	sess, ok := s.decoratedSession(machine, sid)
	if !ok {
		t.Fatalf("no session %s", sid)
	}
	return sess
}

// setMutes is the user's mutes as the hub told them (GET /api/v1/mutes).
func setMutes(s *Service, p Pins) {
	s.fleet.mutesMu.Lock()
	s.fleet.mutes = &p
	s.fleet.mutesMu.Unlock()
}

// memAgentDirs keeps hidden Agent folders like the devices do (internal/devices agentdirs.go): per machine, one edit at
// a time, the assistant told after each change.
type memAgentDirs struct {
	mu      sync.Mutex
	rules   map[string][]proto.HiddenAgentDir
	err     error
	changed func(machine string)
}

func (f *memAgentDirs) HiddenAgentDirs(_ context.Context, id string) ([]proto.HiddenAgentDir, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, "", f.err
	}
	return slices.Clone(f.rules[id]), "", nil
}

func (f *memAgentDirs) EditHiddenAgentDirs(_ context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	f.mu.Lock()
	next, err := edit(slices.Clone(f.rules[id]))
	if err != nil {
		f.mu.Unlock()
		return nil, err
	}
	for i := range next { // as the devices store them: a rule without an action hides
		if next[i].Action == "" {
			next[i].Action = proto.AgentDirHide
		}
	}
	f.rules[id] = slices.Clone(next)
	changed := f.changed
	f.mu.Unlock()
	if changed != nil {
		changed(id)
	}
	return next, nil
}

func newMemAgentDirs() *memAgentDirs {
	return &memAgentDirs{rules: map[string][]proto.HiddenAgentDir{}}
}

func (f *memAgentDirs) bind(s *Service) {
	f.mu.Lock()
	f.changed = s.HiddenAgentDirsChanged
	f.mu.Unlock()
}

// set replaces machine's rules, as a PUT from the settings page does.
func (f *memAgentDirs) set(t *testing.T, machine string, rules ...proto.HiddenAgentDir) {
	t.Helper()
	if _, err := f.EditHiddenAgentDirs(context.Background(), machine, func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return rules, nil }); err != nil {
		t.Fatal(err)
	}
}

func useAgentDirs(s *Service) *memAgentDirs {
	f := newMemAgentDirs()
	f.changed = s.HiddenAgentDirsChanged
	s.agentDirs = f
	return f
}

func settingsTool(s *Service, args string) proto.ToolResult {
	return s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1", Arguments: json.RawMessage(args)})
}

type historyRow struct {
	Interaction  proto.Interaction `json:"interaction"`
	Status       string            `json:"status"`
	Resolution   *proto.Resolution `json:"resolution"`
	Reanswerable bool              `json:"reanswerable"`
}

type historyAnswer struct {
	Interactions []historyRow `json:"interactions"`
	NextBefore   string       `json:"next_before"`
	NextBeforeID string       `json:"next_before_id"`
}

func (a historyAnswer) ids() string {
	var out []string
	for _, r := range a.Interactions {
		out = append(out, r.Interaction.ID)
	}
	return strings.Join(out, ",")
}

// changeTodo changes todo id in memory, as cancelling, closing or linking it does, and tells the apps.
func changeTodo(s *Service, id string, change func(*Todo)) {
	s.todos.mu.Lock()
	change(s.todos.todos[id])
	s.todos.mu.Unlock()
	s.todosChanged(context.Background())
}

type memClearSwitchStore struct {
	*memLogicalStore
	switches map[string]*db.ConversationSwitch
	begun    int
}

func (m *memClearSwitchStore) BeginConversationSwitch(_ context.Context, _, _ string, op db.ConversationSwitch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.begun++
	if m.switches == nil {
		m.switches = map[string]*db.ConversationSwitch{}
	}
	accepted := op
	accepted.Phase = "accepted"
	m.switches[op.OperationID] = &accepted
	return nil
}

func (m *memClearSwitchStore) ConversationSwitch(_ context.Context, _, _, opID string) (*db.ConversationSwitch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.switches[opID]
	if op == nil {
		return nil, nil
	}
	cp := *op
	return &cp, nil
}

func (m *memClearSwitchStore) ResolveConversationDelivery(context.Context, string, string, string, int64, string, string) error {
	return nil
}

func (m *memClearSwitchStore) RequeueConversationInput(context.Context, string, string, string, int64, string) error {
	return nil
}

func (m *memClearSwitchStore) RecordConversationPreparedCandidate(context.Context, db.ConversationPreparedCandidate) error {
	return nil
}

func (m *memClearSwitchStore) ConversationPreparedCandidates(context.Context) ([]db.ConversationPreparedCandidate, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ConversationPreparedCandidateDone(context.Context, string, string) error {
	return nil
}

func (m *memClearSwitchStore) PutConversationHandoff(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func (m *memClearSwitchStore) ConversationPreparation(context.Context, string, string, string) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (m *memClearSwitchStore) ConversationPendingHandoff(context.Context, string, string, string) (json.RawMessage, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ClearConversationPreparedSupervision(context.Context, string, string, string) error {
	return nil
}

func (m *memClearSwitchStore) ClaimConversationPreparation(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}

func (m *memClearSwitchStore) ConversationPreparedSession(context.Context, string, string, string, string, int64) (string, error) {
	return "", nil
}

func (m *memClearSwitchStore) ResolveConversationPreparation(context.Context, string, string, string, string, string) error {
	return nil
}

func (m *memClearSwitchStore) ConversationUnresolvedInput(context.Context, string, string) (*db.ConversationInput, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ConversationInputPending(context.Context, string, string) (bool, error) {
	return false, nil
}

func (m *memClearSwitchStore) ConversationsWithPendingInput(context.Context) (map[[2]string]bool, error) {
	return nil, nil
}

func (m *memClearSwitchStore) AcceptIdleConversationSwitch(context.Context, string, string, string, int64) (bool, error) {
	return true, nil
}

func (m *memClearSwitchStore) CancelConversationSwitch(context.Context, string, string, string, int64, string) (bool, error) {
	return true, nil
}

func (m *memClearSwitchStore) NoteConversationSwitchError(context.Context, string, string, string, string) error {
	return nil
}

func (m *memClearSwitchStore) ConversationClosures(context.Context) ([][2]string, error) {
	return nil, nil
}

func (m *memClearSwitchStore) ConversationClosureDone(context.Context, string, string) error {
	return nil
}

var _ logicalSwitchStore = (*memClearSwitchStore)(nil)

type trackingLogicalStore struct {
	*memLogicalStore
	mu       sync.Mutex
	observed []string
}

func (m *trackingLogicalStore) ObserveConversationSource(_ context.Context, _, _, history string) error {
	m.mu.Lock()
	m.observed = append(m.observed, history)
	m.mu.Unlock()
	return nil
}

type logicalRouteRecord struct {
	route   db.ConversationInteractionRoute
	pending bool
}

type logicalRouteMemStore struct {
	*fleetMem
	logical *logicalHistoryMemStore

	rmu        sync.Mutex
	routes     map[string]*logicalRouteRecord
	staleKept  []proto.Interaction
	staleEnded []proto.Interaction
}

var (
	_ logicalConversationStore = (*logicalRouteMemStore)(nil)
	_ logicalInteractionStore  = (*logicalRouteMemStore)(nil)
	_ staleInteractionStore    = (*logicalRouteMemStore)(nil)
)

func (s *logicalRouteMemStore) LogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.logical.LogicalConversation(ctx, machine, session)
}

func (s *logicalRouteMemStore) LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error) {
	return s.logical.LogicalConversations(ctx)
}

func (s *logicalRouteMemStore) AdoptConversationAliases(ctx context.Context, m, id, seg, eng, hist string, aliases []string) error {
	return s.logical.AdoptConversationAliases(ctx, m, id, seg, eng, hist, aliases)
}

func (s *logicalRouteMemStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return s.logical.AcquireConversationLease(ctx, req)
}

func (s *logicalRouteMemStore) RenewConversationLease(ctx context.Context, l *db.ConversationLease, ttl time.Duration) (time.Time, error) {
	return s.logical.RenewConversationLease(ctx, l, ttl)
}

func (s *logicalRouteMemStore) ReleaseConversationLease(ctx context.Context, l *db.ConversationLease) error {
	return s.logical.ReleaseConversationLease(ctx, l)
}

func (s *logicalRouteMemStore) CheckConversationEpoch(ctx context.Context, machine, session string, epoch int64) (*db.LogicalConversation, error) {
	return s.logical.CheckConversationEpoch(ctx, machine, session, epoch)
}

func (s *logicalRouteMemStore) BeginConversationSwitch(ctx context.Context, m, id string, sw db.ConversationSwitch) error {
	return s.logical.BeginConversationSwitch(ctx, m, id, sw)
}

func (s *logicalRouteMemStore) PrepareConversationSegment(ctx context.Context, m, id, op string, seg logwire.Segment, route db.SegmentRoute, frozen int) error {
	return s.logical.PrepareConversationSegment(ctx, m, id, op, seg, route, frozen)
}

func (s *logicalRouteMemStore) ActivateConversationSegment(ctx context.Context, m, id, op string, expected int64) error {
	return s.logical.ActivateConversationSegment(ctx, m, id, op, expected)
}

func (s *logicalRouteMemStore) ConversationSwitch(ctx context.Context, m, id, op string) (*db.ConversationSwitch, error) {
	return s.logical.ConversationSwitch(ctx, m, id, op)
}

func (s *logicalRouteMemStore) ObserveConversationSource(ctx context.Context, m, id, hist string) error {
	return s.logical.ObserveConversationSource(ctx, m, id, hist)
}

func (s *logicalRouteMemStore) ObserveConversationRevision(ctx context.Context, m, id string, rev int64) error {
	return s.logical.ObserveConversationRevision(ctx, m, id, rev)
}

func (s *logicalRouteMemStore) ConversationSegmentClosed(ctx context.Context, id string) error {
	return s.logical.ConversationSegmentClosed(ctx, id)
}

func (s *logicalRouteMemStore) EnqueueConversationInput(ctx context.Context, m, id, msgID string, epoch int64, raw json.RawMessage) error {
	return s.logical.EnqueueConversationInput(ctx, m, id, msgID, epoch, raw)
}

func (s *logicalRouteMemStore) ConversationInputReceipt(ctx context.Context, m, id, msgID string, raw json.RawMessage) (string, error) {
	return s.logical.ConversationInputReceipt(ctx, m, id, msgID, raw)
}

func (s *logicalRouteMemStore) ClaimConversationInput(ctx context.Context, m, id string, epoch int64) (*db.ConversationInput, error) {
	return s.logical.ClaimConversationInput(ctx, m, id, epoch)
}

func (s *logicalRouteMemStore) ResolveConversationInput(ctx context.Context, m, id, msgID, state string) error {
	return s.logical.ResolveConversationInput(ctx, m, id, msgID, state)
}

func (s *logicalRouteMemStore) InsertInteractionOccurrence(ctx context.Context, ix proto.Interaction) error {
	return s.fleetMem.InsertInteraction(ctx, ix)
}

func (s *logicalRouteMemStore) ReserveConversationInteraction(_ context.Context, ix proto.Interaction, machine, session, physicalMachine, physicalSession string, epoch int64) error {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if old, ok := s.routes[ix.ID]; ok {
		if old.route.MachineID != machine || old.route.SessionID != session ||
			old.route.PhysicalMachine != physicalMachine || old.route.PhysicalSession != physicalSession ||
			old.route.Epoch != epoch {
			return db.ErrConversationEpoch
		}
		old.pending = true
		return nil
	}
	s.routes[ix.ID] = &logicalRouteRecord{
		route: db.ConversationInteractionRoute{
			MachineID: machine, SessionID: session, PhysicalMachine: physicalMachine, PhysicalSession: physicalSession,
			Epoch: epoch,
		},
		pending: true,
	}
	return nil
}

func (s *logicalRouteMemStore) ConversationInteraction(_ context.Context, id string) (*db.ConversationInteractionRoute, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	rec, ok := s.routes[id]
	if !ok {
		return nil, nil
	}
	cp := rec.route
	return &cp, nil
}

func (s *logicalRouteMemStore) FinishConversationInteraction(_ context.Context, id string) error {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if rec, ok := s.routes[id]; ok {
		rec.pending = false
	}
	return nil
}

func (s *logicalRouteMemStore) ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	return append([]proto.Interaction(nil), s.staleKept...), append([]proto.Interaction(nil), s.staleEnded...), nil
}

func (s *logicalRouteMemStore) routePending(id string) (bool, bool) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	rec, ok := s.routes[id]
	if !ok {
		return false, false
	}
	return rec.pending, true
}

// openObservedTestDB opens a copy of the migrated template (newMigratedDatabase) with opts, strict about re-entrant
// use, and an observer connection to it.
func openObservedTestDB(t *testing.T, opts ...db.OpenOption) (*db.DB, *pgx.Conn, string) {
	t.Helper()
	return pooltest.OpenObserved(t, newMigratedDatabase(t, db.ManagerSet), opts...)
}

func countIdleInTx(t *testing.T, ctx context.Context, obs *pgx.Conn, pids []int32) int {
	t.Helper()
	var n int
	err := obs.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database()
		  AND pid = ANY($1::int4[])
		  AND state IN ('idle in transaction', 'idle in transaction (aborted)')`, pids).Scan(&n)
	if err != nil {
		t.Fatalf("observer pg_stat_activity: %v", err)
	}
	return n
}

// logicalSpaceMemStore is an in-memory Store implementing logicalConversationStore,
// conversationSpaceStore, and track lookup so logicalDevices offline-placeholder space
// isolation tests always run (including under go test -race without Postgres).
type logicalSpaceMemStore struct {
	*fleetMem
	mu         sync.Mutex
	logical    []db.LogicalConversation
	spaces     map[string]string
	tracks     []db.Track
	trackKinds []db.TrackKind
	spaceErr   error
}

var (
	_ logicalConversationStore = (*logicalSpaceMemStore)(nil)
	_ conversationSpaceStore   = (*logicalSpaceMemStore)(nil)
	_ trackStore               = (*logicalSpaceMemStore)(nil)
	_ trackKindStore           = (*logicalSpaceMemStore)(nil)
)

func (st *logicalSpaceMemStore) Tracks(context.Context) ([]db.Track, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.tracks), nil
}

func (st *logicalSpaceMemStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.trackKinds), nil
}

func (st *logicalSpaceMemStore) NoteConversationSpaces(_ context.Context, rows []db.ConversationSpace) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spaces == nil {
		st.spaces = map[string]string{}
	}
	for _, r := range rows {
		if existing, ok := st.spaces[r.SessionID]; !ok || existing == "" {
			st.spaces[r.SessionID] = r.Space
		}
	}
	return nil
}

func (st *logicalSpaceMemStore) ConversationSpaces(_ context.Context, sessions []string) (map[string]string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spaceErr != nil {
		return nil, st.spaceErr
	}
	out := map[string]string{}
	for _, id := range sessions {
		if sp, ok := st.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

func (st *logicalSpaceMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]db.LogicalConversation, len(st.logical))
	for i, c := range st.logical {
		c.Segments = slices.Clone(c.Segments)
		out[i] = c
	}
	return out, nil
}

func (st *logicalSpaceMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.logical {
		c := st.logical[i]
		if c.MachineID == machine && c.SessionID == session {
			cp := c
			cp.Segments = slices.Clone(c.Segments)
			return &cp, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				cp := c
				cp.Segments = slices.Clone(c.Segments)
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func (st *logicalSpaceMemStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}

func (st *logicalSpaceMemStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return nil, db.ErrConversationEpoch
}

func (st *logicalSpaceMemStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, db.ErrConversationEpoch
}

func (st *logicalSpaceMemStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, db.ErrConversationLeaseLost
}

func (st *logicalSpaceMemStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}

func (st *logicalSpaceMemStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}

func (st *logicalSpaceMemStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}

func (st *logicalSpaceMemStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}

func (st *logicalSpaceMemStore) ResolveConversationSwitch(context.Context, string, string, string, string, string) error {
	return nil
}

func (st *logicalSpaceMemStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

func (st *logicalSpaceMemStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

func (st *logicalSpaceMemStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}

func (st *logicalSpaceMemStore) ConversationSegmentClosed(context.Context, string) error { return nil }

func (st *logicalSpaceMemStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}

func (st *logicalSpaceMemStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}

func (st *logicalSpaceMemStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}

func (st *logicalSpaceMemStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

// placeholderSegment is one segment of switchedLogical.
func placeholderSegment(id string, ordinal int, machine, session, engine, state string) logwire.Segment {
	return logwire.Segment{ID: id, Ordinal: ordinal, MachineID: machine, SessionID: session, Engine: engine, State: state}
}
