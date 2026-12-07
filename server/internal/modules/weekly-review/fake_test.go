package weeklyreview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakePort is the core as the module sees it, in memory.
type fakePort struct {
	mu          sync.Mutex
	loc         *time.Location
	lang        string
	setting     json.RawMessage
	rows        map[string]json.RawMessage
	todos       []modapi.WeeklyReviewTodo
	todosErr    error
	messages    []time.Time
	messagesErr error
	loadErr     error
	// The digests' reading: what each source holds (each call gives the window's), the calls, and the model's
	// answers by system prompt kind ("digest", "narrative").
	words      []modapi.WeeklyReviewWords
	agentWords []modapi.WeeklyReviewAgentWords
	agents     []modapi.WeeklyReviewAgentLine
	chats      []modapi.WeeklyReviewChatDay
	lines      []modapi.WeeklyReviewLogLine
	meetings   []modapi.WeeklyReviewMeetingDigest
	readErr    error
	reads      int
	answers    map[string]string
	answerErr  error
	summarized []asked
	// The meeting: the quiet hours (minutes after midnight) and how many to-dos BookMeeting made.
	quiet    [2]int
	quietOn  bool
	bookings int
	// pushes are the pushes sent: "title|body|link"; sent is each whole.
	pushes []string
	sent   []modapi.WeeklyReviewPush
	// The meeting's call: what CallMeeting was asked, what it answers (an error, quiet, or no iPhone took it), each
	// call's state, and the to-dos FinishMeeting finished.
	callAsks  []modapi.WeeklyReviewCall
	callErr   error
	callQuiet bool
	callNone  bool
	calls     map[assistantwire.UrgentCallID]assistantwire.WeeklyReviewMeetingCall
	finished  []wireids.TodoID
}

// asked is one call of the model.
type asked struct{ kind, system, user string }

func newFakePort(t *testing.T) *fakePort {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return &fakePort{loc: loc, lang: "en", rows: map[string]json.RawMessage{}}
}

func (p *fakePort) Location(context.Context) *time.Location { return p.loc }
func (p *fakePort) Lang(context.Context) string             { return p.lang }

func (p *fakePort) Setting(context.Context) json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.setting
}

func (p *fakePort) PutSetting(_ context.Context, raw json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setting = raw
	return nil
}

func (p *fakePort) Load(_ context.Context, key string) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loadErr != nil {
		return nil, p.loadErr
	}
	return p.rows[key], nil
}

func (p *fakePort) Save(_ context.Context, key string, raw json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows[key] = append(json.RawMessage(nil), raw...)
	return nil
}

func (p *fakePort) Todos(context.Context) ([]modapi.WeeklyReviewTodo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.todos), p.todosErr
}

func (p *fakePort) QuietHours(context.Context) (int, int, bool) {
	return p.quiet[0], p.quiet[1], p.quietOn
}

// BookMeeting moves the open to-do id, or adds one, as the core does.
func (p *fakePort) BookMeeting(_ context.Context, id wireids.TodoID, title, notes string, at time.Time) (wireids.TodoID, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := slices.IndexFunc(p.todos, func(t modapi.WeeklyReviewTodo) bool { return t.ID == id }); id != "" && i >= 0 &&
		p.todos[i].State == modapi.WeeklyReviewTodoOpen {
		p.todos[i].Due = at
		return id, nil
	}
	p.bookings++
	todo := wireids.TodoID(fmt.Sprintf("todo_meeting_%d", p.bookings))
	p.todos = append(p.todos, modapi.WeeklyReviewTodo{ID: todo, Title: title, State: modapi.WeeklyReviewTodoOpen, Due: at})
	return todo, nil
}

func (p *fakePort) CancelMeeting(_ context.Context, id wireids.TodoID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.todos = slices.DeleteFunc(p.todos, func(t modapi.WeeklyReviewTodo) bool { return t.ID == id })
	return nil
}

// todo is the to-do id as the fake holds it now.
func (p *fakePort) todo(id wireids.TodoID) (modapi.WeeklyReviewTodo, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.IndexFunc(p.todos, func(t modapi.WeeklyReviewTodo) bool { return t.ID == id })
	if i < 0 {
		return modapi.WeeklyReviewTodo{}, false
	}
	return p.todos[i], true
}

func (p *fakePort) OwnerMessages(_ context.Context, from, to time.Time) ([]time.Time, error) {
	var out []time.Time
	for _, m := range p.messages {
		if !m.Before(from) && m.Before(to) {
			out = append(out, m)
		}
	}
	return out, p.messagesErr
}

// fakeHost takes what the module registers.
type fakeHost struct {
	info     modapi.Info
	port     modapi.WeeklyReviewPort
	settings []modapi.Setting
	routes   map[string]http.HandlerFunc
	jobs     []string
}

func (h *fakeHost) Logf(string, ...any)                         {}
func (h *fakeHost) AddSetting(s modapi.Setting) error           { h.settings = append(h.settings, s); return nil }
func (h *fakeHost) AddScheduleFacts(modapi.ScheduleFacts) error { return nil }
func (h *fakeHost) AddHubRoute(pattern string, handler http.HandlerFunc) error {
	if h.routes == nil {
		h.routes = map[string]http.HandlerFunc{}
	}
	h.routes[pattern] = handler
	return nil
}
func (h *fakeHost) AddMCPTool(modapi.MCPTool) error { return nil }
func (h *fakeHost) AddBackgroundJob(name string, _ func(context.Context) error) error {
	h.jobs = append(h.jobs, name)
	return nil
}
func (h *fakeHost) Tasks() modapi.TaskPort                     { return nil }
func (h *fakeHost) Todos() modapi.TodoPort                     { return nil }
func (h *fakeHost) Inbox() modapi.InboxPort                    { return nil }
func (h *fakeHost) Later() modapi.LaterPort                    { return nil }
func (h *fakeHost) Schedule() modapi.SchedulePort              { return nil }
func (h *fakeHost) Feed() modapi.FeedPort                      { return nil }
func (h *fakeHost) Delivery() modapi.DeliveryPort              { return nil }
func (h *fakeHost) DayRecap() modapi.DayRecapPort              { return nil }
func (h *fakeHost) Prompts() modapi.PromptPort                 { return nil }
func (h *fakeHost) WeeklyReview() modapi.WeeklyReviewPort      { return h.port }
func (h *fakeHost) OwnerUtterances() modapi.OwnerUtterancePort { return nil }
func (h *fakeHost) SecondOpinion() modapi.SecondOpinionPort    { return nil }
func (h *fakeHost) WebPublish() modapi.WebPublishPort          { return nil }

func (p *fakePort) read() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return p.readErr
}

// within keeps the items whose moment falls in [from, to), as the core's reading does.
func within[T any](items []T, at func(T) time.Time, from, to time.Time) []T {
	var out []T
	for _, it := range items {
		if t := at(it); !t.Before(from) && t.Before(to) {
			out = append(out, it)
		}
	}
	return out
}

func (p *fakePort) OwnerWords(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewWords, error) {
	return within(p.words, func(w modapi.WeeklyReviewWords) time.Time { return w.At }, from, to), p.read()
}

func (p *fakePort) OwnerAgentWords(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewAgentWords, error) {
	return within(p.agentWords, func(w modapi.WeeklyReviewAgentWords) time.Time { return w.At }, from, to), p.read()
}

func (p *fakePort) AgentLines(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewAgentLine, error) {
	return within(p.agents, func(a modapi.WeeklyReviewAgentLine) time.Time { return a.At }, from, to), p.read()
}

func (p *fakePort) ChatDays(_ context.Context, from, _ time.Time, _ int) ([]modapi.WeeklyReviewChatDay, error) {
	return slices.DeleteFunc(slices.Clone(p.chats), func(c modapi.WeeklyReviewChatDay) bool {
		return c.Date != from.Format(time.DateOnly)
	}), p.read()
}

func (p *fakePort) ProjectLines(_ context.Context, from, _ time.Time, _ int) ([]modapi.WeeklyReviewLogLine, error) {
	return slices.DeleteFunc(slices.Clone(p.lines), func(l modapi.WeeklyReviewLogLine) bool {
		return !strings.HasPrefix(l.Line, "- "+from.Format(time.DateOnly))
	}), p.read()
}

func (p *fakePort) Meetings(_ context.Context, from, to time.Time, _ int) ([]modapi.WeeklyReviewMeetingDigest, error) {
	return within(p.meetings, func(m modapi.WeeklyReviewMeetingDigest) time.Time { return m.At }, from, to), p.read()
}

// asked are the model's calls of one kind.
func (p *fakePort) asked(kind string) []asked {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []asked
	for _, a := range p.summarized {
		if a.kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// Summarize answers by the prompt asked: the narrative's mentions "highlights", a digest's does not.
func (p *fakePort) Summarize(_ context.Context, system, user string, _ int) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kind := "digest"
	if strings.Contains(system, `"highlights"`) {
		kind = "narrative"
	}
	p.summarized = append(p.summarized, asked{kind: kind, system: system, user: user})
	if p.answerErr != nil {
		return "", p.answerErr
	}
	return p.answers[kind], nil
}

func (p *fakePort) Push(_ context.Context, n modapi.WeeklyReviewPush) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pushes = append(p.pushes, n.Title+"|"+n.Body+"|"+n.Link)
	p.sent = append(p.sent, n)
	return nil
}

// CallMeeting rings as asked: call_1, call_2… ringing, unless the fake is set to refuse.
func (p *fakePort) CallMeeting(_ context.Context, c modapi.WeeklyReviewCall) (modapi.WeeklyReviewCallResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.callAsks = append(p.callAsks, c)
	switch {
	case p.callErr != nil:
		return modapi.WeeklyReviewCallResult{}, p.callErr
	case p.callQuiet:
		return modapi.WeeklyReviewCallResult{Quiet: true}, nil
	case p.callNone:
		return modapi.WeeklyReviewCallResult{}, nil
	}
	id := assistantwire.UrgentCallID(fmt.Sprintf("call_%d", len(p.callAsks)))
	if p.calls == nil {
		p.calls = map[assistantwire.UrgentCallID]assistantwire.WeeklyReviewMeetingCall{}
	}
	p.calls[id] = assistantwire.WeeklyReviewMeetingCallRinging
	return modapi.WeeklyReviewCallResult{ID: id}, nil
}

func (p *fakePort) MeetingCall(_ context.Context, id assistantwire.UrgentCallID) (assistantwire.WeeklyReviewMeetingCall, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, ok := p.calls[id]
	return state, ok, nil
}

// setCall is what the phone reports about call id.
func (p *fakePort) setCall(id assistantwire.UrgentCallID, state assistantwire.WeeklyReviewMeetingCall) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls[id] = state
}

// FinishMeeting marks the to-do done, as the core does.
func (p *fakePort) FinishMeeting(_ context.Context, id wireids.TodoID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished = append(p.finished, id)
	for i := range p.todos {
		if p.todos[i].ID == id {
			p.todos[i].State = modapi.WeeklyReviewTodoDone
		}
	}
	return nil
}
