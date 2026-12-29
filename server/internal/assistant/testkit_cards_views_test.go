package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Test helpers of the cards_views tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

func todayLedgerTally(t *testing.T, s *Service) cardTally {
	t.Helper()
	ctx := context.Background()
	return tallyCards(s.cardsOn(ctx, time.Now().In(s.location(ctx)).Format(time.DateOnly)))
}

// cardsToday is the counts of the day it is now in s's zone, by source.
func cardsToday(t *testing.T, s *Service) map[string]cardCount {
	t.Helper()
	ctx := context.Background()
	got := map[string]cardCount{}
	for _, r := range s.cardsOn(ctx, time.Now().In(s.location(ctx)).Format(time.DateOnly)) {
		c := got[r.Source]
		c.Source, c.Category, c.N, c.Held = r.Source, r.Category, c.N+r.N, c.Held+r.Held
		got[r.Source] = c
	}
	return got
}

func hasRelayFrom(s *Service, to, from, needle string) bool {
	for _, m := range append(laterFor(s, to), queuedRelays(s, to)...) {
		if m.From == from && (needle == "" || strings.Contains(m.Text, needle)) {
			return true
		}
	}
	for _, ix := range s.fleet.cards.OnTheirWay() {
		held, _, waits := s.fleet.cards.RungOf(ix.ID, to)
		if !waits || needle != "" && !strings.Contains("interaction_id="+ix.ID, needle) || s.inputCardSource(ix, false) != from {
			continue
		}
		// Only an internal reviewer's hold still carries the message that is bound to when its way began.
		if _, _, carried := s.fleet.cards.LiveRung(cardbook.NewWake(ix.ID, "", ix.CreatedAt, held, false), time.Now()); carried {
			return true
		}
	}
	return false
}

// relayRouteDelivered reports whether an interaction's ask route has actually delivered its first rung, `to`: a card
// that waits there and still takes no fresh signal has reached it.
// That flag stays set after the relay queue head is retired, so it catches a fast delivery that has already left
// the queue/Later/interaction scans hasRelayFrom reads (#27846).
func relayRouteDelivered(s *Service, id, to string) bool {
	v, _ := s.fleet.cards.View(id)
	_, _, waits := s.fleet.cards.RungOf(id, to)
	_, signal, gone := s.fleet.cards.SignalFor(id, v.RouteTodo())
	return v.Routed() && !v.Claimed() && !v.Told() && waits && !signal && !gone
}

func withTurn(t *testing.T, e *routeEnv, input proto.Item) {
	t.Helper()
	e.f.mu.Lock()
	e.f.items = []proto.Item{input}
	e.f.mu.Unlock()
}

func ownerTurnAsk(id, session, toolUse, question string) proto.Interaction {
	ix := askQuestion(id, session)
	ix.ToolName = "AskUserQuestion"
	ix.ToolUseID = toolUse
	ix.Questions = []proto.Question{{
		Question: question, Header: "Ask",
		Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
	}}
	return ix
}

func ownerInput() proto.Item {
	return proto.Item{ID: "owner-input", Role: "user", Kind: proto.KindText, Text: "Which Go does this machine use?", ClientMsgID: "client-1"}
}

func supervisionInput() proto.Item {
	return proto.Item{ID: "supervision-input", Role: "user", Kind: proto.KindText, Text: "Supervision round",
		Source: &proto.MessageSource{Kind: proto.SourceSupervision}}
}

func selfPermission(id, session string) proto.Interaction {
	ix := askPermission(id, session)
	ix.MachineID = "server"
	ix.ToolInput = json.RawMessage(`{"command":"command -v go && go version"}`)
	return ix
}

// Match the reported command's executable expansion without private paths or run IDs.
const unattendedCommand = `timeout 30 journalctl --list-boots; timeout 30 journalctl --user -b -1; O=/opt/tools/orca; [ -x "$O" ] && timeout 30 "$O" automations runs --id example --json | grep status`

// settleOriginsBackfill waits for what the session lists so far started: their SessionsChanged on the fleet's queue,
// the conversation origins backfill that runs in the background from there, and every publication's follow-up, which
// runs in the background too (#25290). A follow-up drops any screen card whose session the list shows as not blocked
// (syncScreenInteractions); the backfill's, after a card raised on one busy CPU, dropped it before it was routed.
func settleOriginsBackfill(t *testing.T, s *Service) {
	t.Helper()
	waitFleetOrder(t, s)
	waitFor(t, "the conversation origins backfill", func() bool {
		s.origins.mu.Lock()
		defer s.origins.mu.Unlock()
		return !s.origins.running
	})
	waitFor(t, "the publications' follow-ups", func() bool { return s.fleet.followUps.Load() == 0 })
}

func unattendedPermissionEnv(t *testing.T, origin string) (*routeEnv, proto.Interaction) {
	t.Helper()
	e := newRouteEnv(t, nil, true)
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "scheduled-run", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusWorking},
	}
	e.f.known["scheduled-run"] = true
	e.listed("server", convs...)
	e.f.mu.Lock()
	e.f.items = []proto.Item{{ID: "scheduled-input", Role: "user", Kind: proto.KindText, Text: "Inspect the daily report",
		Source: &proto.MessageSource{Kind: proto.SourcePatrol}}}
	e.f.mu.Unlock()
	if origin != "" {
		e.s.originSet(context.Background(), "server", "scheduled-run", origin, "task_example", "")
	}
	settleOriginsBackfill(t, e.s)
	ix := askPermission("ix_unattended", "scheduled-run")
	ix.MachineID, ix.SessionTitle = "server", "assistant"
	ix.ToolInput, _ = json.Marshal(map[string]string{"command": unattendedCommand})
	return e, ix
}

func cardWakeInput(text string) proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindText, Text: text}
}

// infoCategoryMemStore is a registry store that keeps information categories as assistant_info_categories does: a
// tagger only adds, and a category the user took away comes back only when the user adds it.
type infoCategoryMemStore struct {
	*trackRegistryStore
	mu      sync.Mutex
	rows    map[string]map[string]db.InfoCategory // ref → category → row
	readErr error
}

func (st *infoCategoryMemStore) AddInfoCategories(_ context.Context, kind, ref string, cats []string, by, model string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rows == nil {
		st.rows = map[string]map[string]db.InfoCategory{}
	}
	if st.rows[kind+"/"+ref] == nil {
		st.rows[kind+"/"+ref] = map[string]db.InfoCategory{}
	}
	for _, c := range cats {
		was, ok := st.rows[kind+"/"+ref][c]
		if ok && !(was.RemovedByUser && by == db.InfoCategoryByUser) {
			continue
		}
		st.rows[kind+"/"+ref][c] = db.InfoCategory{Ref: ref, Category: c, By: by, Model: model}
	}
	return nil
}

func (st *infoCategoryMemStore) RemoveInfoCategories(_ context.Context, kind, ref string, cats []string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rows == nil {
		st.rows = map[string]map[string]db.InfoCategory{}
	}
	if st.rows[kind+"/"+ref] == nil {
		st.rows[kind+"/"+ref] = map[string]db.InfoCategory{}
	}
	for _, c := range cats {
		st.rows[kind+"/"+ref][c] = db.InfoCategory{Ref: ref, Category: c, By: db.InfoCategoryByUser, RemovedByUser: true}
	}
	return nil
}

func (st *infoCategoryMemStore) InfoCategories(_ context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.readErr != nil {
		return nil, st.readErr
	}
	out := map[string][]db.InfoCategory{}
	for _, ref := range refs {
		for _, c := range st.rows[kind+"/"+ref] {
			out[ref] = append(out[ref], c)
		}
	}
	return out, nil
}

// The tagging's names (internal/assistant/infotag) as the root tests spell them, for files the move left as they were.
var infoTaggedByModel, infoNoneTagged, infoTagTurnText, infoTagTurnTimeout = infotag.ByModel, infotag.NoneTagged, infotag.TurnText, infotag.TurnTagTimeout

func (s *Service) tagConversation(ctx context.Context, sid string, cats []string, by, model string) error {
	return infoTagOf(s).TagConversation(ctx, sid, cats, by, model)
}

// infoTagModel answers a tagging call as told, keeping what it was asked.
type infoTagModel struct {
	answer string
	err    error
	system []string
	user   []string
}

func (m *infoTagModel) JSON(_ context.Context, system, user string, out any) error {
	m.system, m.user = append(m.system, system), append(m.user, user)
	if m.err != nil {
		return m.err
	}
	return json.Unmarshal([]byte(m.answer), out)
}

// infoUseService is a service with the registry tracks qa-plain (no default categories) and qa-finance (finance), a
// store that keeps information categories, and conversations noted in the main space, both tracks and the health space.
func infoUseService(t *testing.T) (*Service, *fakeHub, *infoCategoryMemStore) {
	t.Helper()
	ctx := context.Background()
	st := &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}, rows: []db.Track{
		{Slug: "qa-finance", Kind: trackKindSpace, Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}},
		{Slug: "qa-plain", Kind: trackKindSpace, Template: trackTemplateSpace},
	}}}
	f := newFakeHub()
	f.infoTagModel = true
	s := newServiceOn(t, f, st)
	s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "qa-machine", SessionID: "qa-main", Space: ""},
		{MachineID: "qa-machine", SessionID: "qa-plain-1", Space: "qa-plain"},
		{MachineID: "qa-machine", SessionID: "qa-finance-1", Space: "qa-finance"},
		{MachineID: "qa-machine", SessionID: "qa-health-1", Space: SpaceHealth}})
	return s, f, st
}

type memViewError struct {
	errors    []string
	reported  bool
	createdAt time.Time
}

type memInlineViewStore struct {
	*memStore
	vmu         sync.Mutex
	blocks      map[string]map[string]db.AssistantViewBlockRow
	viewErrs    map[[3]string]*memViewError
	passMarks   map[[2]string]time.Time
	errorWrites int
}

var (
	_ Store                 = (*memInlineViewStore)(nil)
	_ views.InlineViewStore = (*memInlineViewStore)(nil)
)

func (m *memInlineViewStore) RegisterAssistantViewBlock(_ context.Context, row db.AssistantViewBlockRow) (bool, error) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	conv := m.blocks[row.Conversation]
	if conv == nil {
		conv = map[string]db.AssistantViewBlockRow{}
		m.blocks[row.Conversation] = conv
	}
	if _, exists := conv[row.Key]; exists {
		return false, nil
	}
	conv[row.Key] = row
	return true, nil
}

func (m *memInlineViewStore) AssistantViewBlockKeys(_ context.Context, conversation string) ([]string, error) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	conv := m.blocks[conversation]
	out := make([]string, 0, len(conv))
	for k := range conv {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

func (m *memInlineViewStore) block(conversation, key string) (db.AssistantViewBlockRow, bool) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	row, ok := m.blocks[conversation][key]
	return row, ok
}

func (m *memInlineViewStore) RecordAssistantViewErrors(_ context.Context, conversation, machine, item string, problems []string, at time.Time) error {
	if conversation == "" || machine == "" || item == "" {
		return nil
	}
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.errorWrites++
	scope := [2]string{conversation, machine}
	if len(problems) == 0 {
		if at.IsZero() {
			if row := m.viewErrs[[3]string{conversation, machine, item}]; row != nil {
				row.reported = true
			}
			return nil
		}
		if cur := m.passMarks[scope]; at.After(cur) {
			m.passMarks[scope] = at
		}
		for k, row := range m.viewErrs {
			if k[0] == conversation && k[1] == machine && !row.reported && (k[2] == item || row.createdAt.Before(at)) {
				row.reported = true
			}
		}
		return nil
	}
	passed := m.passMarks[scope]
	if passed.IsZero() {
		passed = time.Unix(0, 0).UTC()
	}
	redone := !at.IsZero() && !at.After(passed)
	key := [3]string{conversation, machine, item}
	if existing := m.viewErrs[key]; existing != nil {
		if slices.Equal(existing.errors, problems) {
			return nil
		}
		existing.errors = slices.Clone(problems)
		existing.reported = redone
		return nil
	}
	m.viewErrs[key] = &memViewError{errors: slices.Clone(problems), reported: redone, createdAt: at}
	return nil
}

func (m *memInlineViewStore) pendingViewErrorItems(conversation, machine string) []string {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	var out []string
	for k, row := range m.viewErrs {
		if k[0] == conversation && k[1] == machine && !row.reported {
			out = append(out, k[2])
		}
	}
	slices.Sort(out)
	return out
}

func (m *memInlineViewStore) ackViewErrorItem(conversation, machine, item string) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	if row := m.viewErrs[[3]string{conversation, machine, item}]; row != nil {
		row.reported = true
	}
}

func (m *memInlineViewStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

type fakeViewsStore struct {
	memStore
	lock  sync.Mutex
	views map[string]db.AssistantViewRow
	feed  []db.FeedRow
}

func (f *fakeViewsStore) CreateAssistantView(_ context.Context, v db.AssistantViewRow, feed db.FeedRow) error {
	f.lock.Lock()
	defer f.lock.Unlock()
	if f.views == nil {
		f.views = map[string]db.AssistantViewRow{}
	}
	f.views[v.ID] = v
	f.feed = append(f.feed, feed)
	return nil
}

func (f *fakeViewsStore) AssistantView(_ context.Context, c, id string) (*db.AssistantViewRow, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	v, ok := f.views[id]
	if !ok || v.Conversation != c {
		return nil, db.ErrAssistantViewNotFound
	}
	return &v, nil
}

func (f *fakeViewsStore) AssistantViews(_ context.Context, c string) ([]db.AssistantViewRow, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	out := []db.AssistantViewRow{}
	for _, v := range f.views {
		if v.Conversation == c {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeViewsStore) UpdateAssistantView(_ context.Context, c, id string, expected int64, raw json.RawMessage, at time.Time) (*db.AssistantViewRow, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	v, ok := f.views[id]
	if !ok || v.Conversation != c {
		return nil, db.ErrAssistantViewNotFound
	}
	if v.Version != expected {
		return nil, db.ErrAssistantViewVersion
	}
	v.View = raw
	v.Version++
	v.UpdatedAt = at
	f.views[id] = v
	return &v, nil
}

func (f *fakeViewsStore) Feed(_ context.Context, c string, since time.Time, limit int) ([]db.FeedRow, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	var out []db.FeedRow
	for _, v := range f.feed {
		if v.Conversation == c && v.At.After(since) && len(out) < limit {
			out = append(out, v)
		}
	}
	return out, nil
}

var _ views.ViewStore = (*fakeViewsStore)(nil)
