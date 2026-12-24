package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// fallbackHost is the transient harness's host with the launcher fallback's capability (LauncherFallbackHost) and
// what a run on a new conversation of its own needs: each start on a launcher fails with that launcher's error in
// starts, or starts conversation fb-<launcher>.
type fallbackHost struct {
	*transientTestHost
	on        bool
	relay     bool // assistant.schedule_conclusion_relay in effect as well (#30415)
	launchers []assistantwire.ModelBinding

	fmu         sync.Mutex
	starts      map[string]error
	started     []string // the launchers a conversation was started on, in order
	asked       []string // tier@machine FallbackLaunchers was asked for
	kept        []keptFallback
	inboxed     []keptFallback
	workEntries map[[2]string]db.SessionWork
}

func (h *fallbackHost) WorkEntry(k [2]string) (db.SessionWork, bool) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	if e, ok := h.workEntries[k]; ok {
		return e, true
	}
	return h.transientTestHost.WorkEntry(k)
}

type keptFallback struct{ to, src, title, text string }

func (h *fallbackHost) ScheduleLauncherFallback(context.Context) (string, *bool) {
	if h.on {
		return "", new(true)
	}
	return "", nil
}

func (h *fallbackHost) ScheduleConclusionRelay(context.Context) (string, *bool) {
	if h.relay {
		return "", new(true)
	}
	return "", nil
}

func (h *fallbackHost) ConversationLink(_ context.Context, machine, sid string) (string, string) {
	return machine + "/" + sid, ""
}

func (h *fallbackHost) FallbackLaunchers(_ context.Context, tier, machine string) []assistantwire.ModelBinding {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.asked = append(h.asked, tier+"@"+machine)
	return h.launchers
}

func (h *fallbackHost) EscalateScheduleFailure(_ context.Context, machine, session, title, text string) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.inboxed = append(h.inboxed, keptFallback{to: machine + "/" + session, title: title, text: text})
}

func (h *fallbackHost) KeepNoticeLater(to, src, title, text string) (int, bool) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.kept = append(h.kept, keptFallback{to: to, src: src, title: title, text: text})
	return len(h.kept), true
}

func (h *fallbackHost) KeepConclusionLater(to, src, title, text, _ string) (int, bool) {
	return h.KeepNoticeLater(to, src, title, text)
}

func (h *fallbackHost) PrepareSpace(context.Context, string, string) (string, error) { return "", nil }
func (h *fallbackHost) MachineFallbackScheduleMachine(_ context.Context, def string, _ time.Time) string {
	return def
}
func (h *fallbackHost) MissingAssistantMachine(context.Context) error {
	return errors.New("no machine")
}
func (h *fallbackHost) TaskOwnOrigin(context.Context, Task) bool     { return true }
func (h *fallbackHost) TitleFixed(string, string, time.Time, string) {}

func (h *fallbackHost) StartTaskConversation(_ context.Context, _ Task, _ string, ex TaskExecution, _ string) (proto.Session, error) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	h.started = append(h.started, ex.Launcher)
	if err := h.starts[ex.Launcher]; err != nil {
		return proto.Session{}, err
	}
	return proto.Session{MachineID: ex.MachineID, SessionID: "fb-" + ex.Launcher, Launcher: ex.Launcher}, nil
}

func (h *fallbackHost) snapshot() (started, asked []string, kept, inboxed []keptFallback) {
	h.fmu.Lock()
	defer h.fmu.Unlock()
	return append([]string(nil), h.started...), append([]string(nil), h.asked...),
		append([]keptFallback(nil), h.kept...), append([]keptFallback(nil), h.inboxed...)
}

// fallbackModelsHost is busyModelsHost on the test platform base whose nodes never answer: a launcher catalog that
// cannot be read, which a run on a new conversation goes past (CheckTaskLauncher: unknown).
type fallbackModelsHost struct {
	*busyModelsHost
	*platformtest.FakeBase
}

func (h fallbackModelsHost) Store() platform.Store                                      { return h.busyModelsHost.Store() }
func (h fallbackModelsHost) Lang(ctx context.Context) i18n.Lang                         { return h.busyModelsHost.Lang(ctx) }
func (fallbackModelsHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context { return ctx }
func (fallbackModelsHost) Canonical(machine string) string                              { return machine }
func (fallbackModelsHost) DeviceLayer() models.DeviceLayer                              { return nil }
func (fallbackModelsHost) Call(context.Context, string, string, any, any) error {
	return errors.New("the node does not answer in this test")
}

func newFallbackHarness(t *testing.T, on bool, runCtx context.Context) (*Component, *fallbackHost) {
	t.Helper()
	_, th, base := newTransientHarness(t, "job", runCtx)
	th.models = models.New(fallbackModelsHost{&busyModelsHost{store: base.MemStore(), taskID: "job"}, base})
	h := &fallbackHost{transientTestHost: th, on: on, starts: map[string]error{},
		launchers: []assistantwire.ModelBinding{{Provider: "launcher.claude"}, {Provider: "launcher.codex"}}}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	c.setTransientRandForTest(func(int64) int64 { return 0 })
	c.SetTransientRetryPolicy(0, 0, time.Second, time.Second, time.Second, time.Second)
	return c, h
}

func fallbackTask(now time.Time) Task {
	return Task{ID: "job", Title: "Life digest", Prompt: "Summarize", Repeat: RepeatInterval, EveryMinutes: 60,
		Enabled: true, MachineID: "mac", LastRun: now, RunMachineID: "mac", RunSessionID: "own-1", RunLauncher: "claude"}
}

func limitErr() error { return rpc.NotSent(errors.New("usage limit reached")) }

func TestLauncherFallbackOffChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, h := newFallbackHarness(t, false, runCtx)
		h.starts["claude"] = limitErr()
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}
		if _, err := c.RunTask(task, now, now, false, false); err == nil {
			t.Fatal("the run should fail")
		}
		started, asked, kept, inboxed := h.snapshot()
		if len(started) != 1 || len(asked) != 0 || len(kept) != 0 || len(inboxed) != 0 {
			t.Fatalf("switch off: started %v, asked %v, kept %v, inboxed %v; want one start and nothing else", started, asked, kept, inboxed)
		}
		cancel()
		synctest.Wait()
	})
}

// With assistant.schedule_conclusion_relay on too, the main conversation still gets the escalation alone: neither the
// rerun run nor the failed rerun is relayed as well (#30415).
func TestLauncherFallbackRerunsOnceOnTheNextLauncherThenEscalates(t *testing.T) {
	for _, relay := range []bool{false, true} {
		t.Run(fmt.Sprintf("relay=%v", relay), func(t *testing.T) { fallbackRerunsOnceThenEscalates(t, relay) })
	}
}

func fallbackRerunsOnceThenEscalates(t *testing.T, relay bool) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, h := newFallbackHarness(t, true, runCtx)
		h.relay = relay
		h.starts["claude"], h.starts["codex"] = limitErr(), errors.New("codex: not signed in")
		h.sendUnknown = func(error) bool { return false }
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}
		if _, err := c.RunTask(task, now, now, false, false); err == nil {
			t.Fatal("the run should fail")
		}
		started, asked, kept, inboxed := h.snapshot()
		if strings.Join(started, ",") != "claude,codex" {
			t.Fatalf("started %v, want claude then codex once (rerun once, on the role's next launcher)", started)
		}
		if strings.Join(asked, ",") != "@mac" {
			t.Fatalf("asked %v, want the default role on mac once", asked)
		}
		if len(kept) != 1 || kept[0].to != "main-chat" || kept[0].src != cardScheduleFailed {
			t.Fatalf("kept %+v, want one quiet escalation for the main conversation", kept)
		}
		for _, want := range []string{"Life digest", "task=job", "claude", "codex: not signed in"} {
			if !strings.Contains(kept[0].text, want) {
				t.Fatalf("escalation %q lacks %q", kept[0].text, want)
			}
		}
		if len(inboxed) != 1 || inboxed[0].text != kept[0].text {
			t.Fatalf("inboxed %+v, want the same escalation once", inboxed)
		}
		runs := c.sched.Runs
		if len(runs) != 2 || runs[0].Retried || !runs[1].Retried || runs[1].fallbackFrom != "claude" ||
			runs[1].Execution == nil || runs[1].Execution.Launcher != "codex" {
			t.Fatalf("runs %+v, want the failed run and one retried fallback run on codex", runs)
		}
		cancel()
		synctest.Wait()
	})
}

// A failure the fallback neither reruns nor escalates (the role has no other launcher, first failure) is relayed once.
func TestLauncherFallbackLeavesAFailureItDoesNotHandleToTheRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c, h := newFallbackHarness(t, true, runCtx)
		h.relay, h.launchers = true, []assistantwire.ModelBinding{{Provider: "launcher.claude"}}
		h.starts["claude"] = limitErr()
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}
		if _, err := c.RunTask(task, now, now, false, false); err == nil {
			t.Fatal("the run should fail")
		}
		started, _, kept, inboxed := h.snapshot()
		lang := h.Lang(context.Background())
		relayed := i18n.T(lang, "assistant-schedule.conclusion_failed", i18n.Args{"name": task.LabelIn(lang)})
		if len(started) != 1 || len(inboxed) != 0 || len(kept) != 1 || kept[0].to != "main-chat" ||
			kept[0].title != relayed || !strings.Contains(kept[0].text, "task=job") {
			t.Fatalf("started %v, kept %+v, inboxed %+v; want one start and the failure relayed once", started, kept, inboxed)
		}
		cancel()
		synctest.Wait()
	})
}

func TestLauncherFallbackRoundGoesIntoANewConversationAndTheTaskKeepsItsOwn(t *testing.T) {
	c, h := newFallbackHarness(t, true, context.Background())
	h.starts["codex"] = rpc.NotSent(errors.New("codex refused"))
	now := time.Now().UTC()
	task := fallbackTask(now)
	task.SessionID = "chat-1" // bound to a conversation on the launcher that failed
	c.sched.Tasks = []Task{task}
	// The run on the bound conversation failed on its usage limit: the watcher hands it here.
	run := ScheduleRun{ID: "run_a", RefID: "job", MachineID: "mac", SessionID: "chat-1", Status: RunFailed,
		Execution: &TaskExecution{MachineID: "mac", Launcher: "claude"}}
	c.sched.Runs = []ScheduleRun{run}
	if reran, _ := c.fallBackOrEscalate(context.Background(), task, run, "mac", "usage limit", true); !reran {
		t.Fatal("a usage-limited run should fall back")
	}
	started, _, _, _ := h.snapshot()
	if strings.Join(started, ",") != "codex" {
		t.Fatalf("started %v, want a new conversation on codex", started)
	}
	if times, _ := h.sendRecords(); len(times) != 0 {
		t.Fatalf("the fallback round was sent into the bound conversation %d times", len(times))
	}
	got := c.sched.Tasks[0]
	if got.SessionID != "chat-1" || got.RunSessionID != "own-1" || got.RunLauncher != "claude" {
		t.Fatalf("task %+v: its own conversation and launcher must stay for the next runs", got)
	}
}

func TestLauncherFallbackLeavesOutWhatItMustNot(t *testing.T) {
	now := time.Now().UTC()
	ex := &TaskExecution{MachineID: "mac", Launcher: "claude"}
	cases := []struct {
		name    string
		on      bool
		task    func(*Task)
		run     ScheduleRun
		limited bool
		list    []assistantwire.ModelBinding
	}{
		{name: "switch off", run: ScheduleRun{ID: "r", Execution: ex}, limited: true},
		{name: "not a limit", on: true, run: ScheduleRun{ID: "r", Execution: ex}},
		{name: "already a retry", on: true, run: ScheduleRun{ID: "r", Execution: ex, Retried: true}, limited: true},
		{name: "run now", on: true, run: ScheduleRun{ID: "r", Execution: ex, Manual: true}, limited: true},
		{name: "dashboard routine", on: true, task: func(t *Task) { t.PageID = "page" }, run: ScheduleRun{ID: "r", Execution: ex}, limited: true},
		{name: "unconfirmed", on: true, run: ScheduleRun{ID: "r", Execution: ex, DeliveryUnknown: true}, limited: true},
		{name: "no other launcher", on: true, run: ScheduleRun{ID: "r", Execution: ex}, limited: true,
			list: []assistantwire.ModelBinding{{Provider: "launcher.claude"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newFallbackHarness(t, tc.on, context.Background())
			if tc.list != nil {
				h.launchers = tc.list
			}
			task := fallbackTask(now)
			if tc.task != nil {
				tc.task(&task)
			}
			c.sched.Tasks = []Task{task}
			if reran, escalated := c.fallBackOrEscalate(context.Background(), task, tc.run, "mac", "usage limit", tc.limited); reran || escalated {
				t.Fatal("fell back")
			}
			started, _, kept, inboxed := h.snapshot()
			if len(started) != 0 || len(kept) != 0 || len(inboxed) != 0 {
				t.Fatalf("started %v, kept %v, inboxed %v; want nothing", started, kept, inboxed)
			}
		})
	}
}

func TestLauncherFallbackEscalatesTheSecondFailureInARowOnce(t *testing.T) {
	for _, on := range []bool{false, true} {
		c, h := newFallbackHarness(t, on, context.Background())
		now := time.Now().UTC()
		task := fallbackTask(now)
		c.sched.Tasks = []Task{task}
		first := ScheduleRun{ID: "run_1", RefID: "job", Status: RunFailed, Error: "boom"}
		second := ScheduleRun{ID: "run_2", RefID: "job", Status: RunFailed, Error: "boom again"}
		c.sched.Runs = []ScheduleRun{first}
		c.fallBackOrEscalate(context.Background(), task, first, "mac", "boom", false)
		if _, _, kept, _ := h.snapshot(); len(kept) != 0 {
			t.Fatalf("on=%t: one failure escalated: %+v", on, kept)
		}
		c.sched.Runs = append(c.sched.Runs, second)
		c.fallBackOrEscalate(context.Background(), task, second, "mac", "boom again", false)
		c.fallBackOrEscalate(context.Background(), task, second, "mac", "boom again", false)
		_, _, kept, inboxed := h.snapshot()
		want := 0
		if on {
			want = 1
		}
		if len(kept) != want || len(inboxed) != want {
			t.Fatalf("on=%t: kept %+v, inboxed %+v; want %d each", on, kept, inboxed, want)
		}
		if on && !strings.Contains(kept[0].text, i18n.T(h.Lang(context.Background()), "assistant-schedule.fallback_twice")) {
			t.Fatalf("escalation %q should say it failed twice in a row", kept[0].text)
		}
	}
}

func TestLauncherFallbackNeedsItsHost(t *testing.T) {
	c := New(serviceHostStub{})
	run := ScheduleRun{ID: "r", Execution: &TaskExecution{Launcher: "claude"}}
	if reran, escalated := c.fallBackOrEscalate(context.Background(), Task{ID: "job"}, run, "mac", "usage limit", true); reran || escalated {
		t.Fatal("a host without LauncherFallbackHost fell back")
	}
}

func TestIsLauncherFallbackTurnFailure(t *testing.T) {
	cases := []struct {
		name        string
		sess        proto.Session
		sessionCode string
		textCode    string
		text        string
		want        bool
	}{
		{
			name: "gateway 502 could not authenticate text",
			sess: proto.Session{Status: proto.StatusDone},
			text: "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			want: true,
		},
		{
			name:        "TurnErrorAuthFailed via sessionCode",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser},
			sessionCode: proto.TurnErrorAuthFailed,
			text:        "API Error: 401 Unauthorized",
			want:        true,
		},
		{
			name: "TurnErrorAuthFailed directly on session TurnErrorCode",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorAuthFailed},
			text: "upstream gateway rejected account",
			want: true,
		},
		{
			name:        "TurnErrorNotLoggedIn",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser},
			sessionCode: proto.TurnErrorNotLoggedIn,
			text:        "Not logged in · Please run /login",
			want:        true,
		},
		{
			name:     "TurnErrorModelRoute via textCode",
			sess:     proto.Session{Status: proto.StatusDone},
			textCode: proto.TurnErrorModelRoute,
			text:     "API Error: 404 model_not_found",
			want:     true,
		},
		{
			name: "TurnErrorModelFallbackUnavailable blocked as safety refusal",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorCode: proto.TurnErrorModelFallbackUnavailable},
			text: "fallback model unavailable",
			want: false,
		},
		{
			name: "account suspended",
			sess: proto.Session{Status: proto.StatusDone},
			text: "account suspended",
			want: true,
		},
		{
			name: "account disabled",
			sess: proto.Session{Status: proto.StatusDone},
			text: "account disabled",
			want: true,
		},
		{
			name: "token revoked",
			sess: proto.Session{Status: proto.StatusDone},
			text: "token revoked",
			want: true,
		},
		{
			name: "key revoked",
			sess: proto.Session{Status: proto.StatusDone},
			text: "key revoked",
			want: true,
		},
		{
			name: "model does not exist",
			sess: proto.Session{Status: proto.StatusDone},
			text: "The requested model does not exist",
			want: true,
		},
		{
			name: "context length excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorContextTooLong},
			text: "prompt is too long: context_length_exceeded",
			want: false,
		},
		{
			name: "inline media budget excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorMediaBudgetExceeded},
			text: "mediaresolve: inline media budget exceeded",
			want: false,
		},
		{
			name: "image limit excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorImagesTooLarge},
			text: "Request too large: image limit exceeded",
			want: false,
		},
		{
			name: "aborted by user excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser},
			text: "request was aborted by user",
			want: false,
		},
		{
			name: "tool loop field excluded even with auth code",
			sess: proto.Session{Status: proto.StatusDone, ToolLoop: &proto.ToolLoop{Tool: "Bash", Count: 5}, TurnErrorCode: proto.TurnErrorAuthFailed},
			text: "API Error: 401 invalid api key",
			want: false,
		},
		{
			name: "tool loop text excluded",
			sess: proto.Session{Status: proto.StatusDone},
			text: "stopped: tool loop detected",
			want: false,
		},
		{
			name: "safeguards excluded",
			sess: proto.Session{Status: proto.StatusDone},
			text: "API Error: 500 The model's safeguards flagged this request",
			want: false,
		},
		{
			name:        "TurnErrorStopped excluded even with auth code",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorStopped},
			sessionCode: proto.TurnErrorAuthFailed,
			text:        "API Error: 401 invalid api key",
			want:        false,
		},
		{
			name:        "StatusInterrupted excluded even with auth code",
			sess:        proto.Session{Status: proto.StatusInterrupted},
			sessionCode: proto.TurnErrorAuthFailed,
			text:        "API Error: 401 invalid api key",
			want:        false,
		},
		{
			name:        "TurnErrorUnrecoverable excluded",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUnrecoverable},
			sessionCode: proto.TurnErrorAuthFailed,
			text:        "API Error: 401 invalid api key",
			want:        false,
		},
		{
			name: "plain 400 excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser},
			text: "API Error: 400 invalid_request_error",
			want: false,
		},
		{
			name: "plain 413 excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser},
			text: "API Error: 413 payload too large",
			want: false,
		},
		{
			name: "plain 422 excluded",
			sess: proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorUser},
			text: "API Error: 422 unprocessable entity",
			want: false,
		},
		{
			name:        "transient 503 excluded",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorTransient},
			sessionCode: proto.TurnErrorUpstreamUnavailable,
			text:        "API Error: 503 Service Unavailable",
			want:        false,
		},
		{
			name:        "authoritative upstream_unavailable 503 overrides model_route text",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorTransient, TurnErrorCode: proto.TurnErrorUpstreamUnavailable},
			sessionCode: proto.TurnErrorUpstreamUnavailable,
			textCode:    proto.TurnErrorModelRoute,
			text:        "API Error: 503 Service Unavailable: model_not_found",
			want:        false,
		},
		{
			name:        "authoritative capacity_unavailable 503 overrides model_route text",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorTransient, TurnErrorCode: proto.TurnErrorCapacityUnavailable},
			sessionCode: proto.TurnErrorCapacityUnavailable,
			textCode:    proto.TurnErrorModelRoute,
			text:        "API Error: 503 model_not_found due to temporary capacity shortage",
			want:        false,
		},
		{
			name:        "authoritative rate_limited overrides model_route text",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorTransient, TurnErrorCode: proto.TurnErrorRateLimited},
			sessionCode: proto.TurnErrorRateLimited,
			textCode:    proto.TurnErrorModelRoute,
			text:        "API Error: 429 rate_limit_exceeded for model_not_found",
			want:        false,
		},
		{
			name:        "TurnErrorModelFallbackUnavailable in textCode vetoes auth_failed sessionCode",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorCode: proto.TurnErrorAuthFailed},
			sessionCode: proto.TurnErrorAuthFailed,
			textCode:    proto.TurnErrorModelFallbackUnavailable,
			text:        "API Error: 401 invalid api key",
			want:        false,
		},
		{
			name:        "TurnErrorModelFallbackUnavailable in raw session code vetoes model_route",
			sess:        proto.Session{Status: proto.StatusDone, TurnErrorCode: proto.TurnErrorModelFallbackUnavailable},
			sessionCode: proto.TurnErrorModelRoute,
			textCode:    proto.TurnErrorModelRoute,
			text:        "API Error: 404 model_not_found",
			want:        false,
		},
		{
			name:        "denied session code vetoes allowed text code",
			sess:        proto.Session{Status: proto.StatusDone},
			sessionCode: proto.TurnErrorContextTooLong,
			textCode:    proto.TurnErrorAuthFailed,
			text:        "sign in again",
			want:        false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isLauncherFallbackTurnFailure(tc.sess, tc.sessionCode, tc.textCode, tc.text); got != tc.want {
				t.Fatalf("isLauncherFallbackTurnFailure() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsLauncherFallbackTurnFailureSafetyProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		allowedCode := rapid.SampledFrom([]string{
			"", proto.TurnErrorAuthFailed, proto.TurnErrorNotLoggedIn,
			proto.TurnErrorModelRoute,
		}).Draw(t, "allowedCode")
		text := rapid.SampledFrom([]string{
			"API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			"API Error: 401 invalid api key",
			"API Error: 404 model_not_found",
		}).Draw(t, "text")

		blockReason := rapid.IntRange(0, 5).Draw(t, "blockReason")
		sess := proto.Session{Status: proto.StatusDone, TurnErrorCode: allowedCode}
		sessionCode := allowedCode
		textCode := allowedCode
		switch blockReason {
		case 0:
			sess.Status = proto.StatusInterrupted
		case 1:
			sess.ToolLoop = &proto.ToolLoop{Tool: "Bash", Count: 3}
		case 2:
			sess.TurnErrorKind = rapid.SampledFrom([]string{
				proto.TurnErrorStopped, proto.TurnErrorNoOutput, proto.TurnErrorUnrecoverable,
			}).Draw(t, "blockedKind")
		case 3:
			blockedCode := rapid.SampledFrom([]string{
				proto.TurnErrorImagesTooLarge, proto.TurnErrorMediaBudgetExceeded,
				proto.TurnErrorContextTooLong, proto.TurnErrorContextStalled,
				proto.TurnErrorToolSearchUnsupported, proto.TurnErrorCompactionSealed,
				proto.TurnErrorRuntimeStepDesync, proto.TurnErrorUpstreamInvalidArgument,
				proto.TurnErrorModelFallbackUnavailable,
			}).Draw(t, "blockedCode")
			slot := rapid.IntRange(0, 2).Draw(t, "blockedSlot")
			switch slot {
			case 0:
				sessionCode = blockedCode
			case 1:
				textCode = blockedCode
			case 2:
				sess.TurnErrorCode = blockedCode
			}
		case 4:
			deniedPhrase := rapid.SampledFrom([]string{
				"context_length", "prompt is too long", "inline media budget",
				"image limit", "aborted by user", "tool loop", "safeguards", "413", "422",
			}).Draw(t, "deniedPhrase")
			text = text + " (" + deniedPhrase + ")"
		case 5:
			sessionCode = rapid.SampledFrom([]string{
				proto.TurnErrorUpstreamUnavailable,
				proto.TurnErrorCapacityUnavailable,
				proto.TurnErrorRateLimited,
			}).Draw(t, "transientSessionCode")
			textCode = proto.TurnErrorModelRoute
		}
		if isLauncherFallbackTurnFailure(sess, sessionCode, textCode, text) {
			t.Fatalf("safety exclusion %d failed to block fallback for sess=%+v sessionCode=%q textCode=%q text=%q",
				blockReason, sess, sessionCode, textCode, text)
		}
	})
}

func TestWatchScheduledRunAuthAndRouteFailuresFallbackAndRespectSafetyBoundaries(t *testing.T) {
	cases := []struct {
		name           string
		on             bool
		errText        string
		errKind        string
		errCode        string
		status         string
		afterWork      bool
		resumes        bool
		resetsIn       time.Duration
		pendingWake    bool
		items          []proto.Item
		wantStartOrder string
		wantEscalated  bool
		fallbackFail   error
	}{
		{
			name:           "gateway 502 auth failure falls back to next launcher",
			on:             true,
			errText:        "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			status:         proto.StatusDone,
			wantStartOrder: "codex",
		},
		{
			name:           "gateway 502 auth failure does nothing when switch off",
			on:             false,
			errText:        "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "TurnErrorAuthFailed falls back to next launcher",
			on:             true,
			errText:        "API Error: 401 invalid api key",
			errKind:        proto.TurnErrorUser,
			errCode:        proto.TurnErrorAuthFailed,
			status:         proto.StatusDone,
			wantStartOrder: "codex",
		},
		{
			name:           "model_not_found falls back to next launcher",
			on:             true,
			errText:        "API Error: 404 model_not_found: model does not exist",
			errKind:        proto.TurnErrorUser,
			errCode:        proto.TurnErrorModelRoute,
			status:         proto.StatusDone,
			wantStartOrder: "codex",
		},
		{
			name:           "fallback rerun failure does not loop and escalates once",
			on:             true,
			errText:        "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			status:         proto.StatusDone,
			fallbackFail:   rpc.NotSent(errors.New("codex: not signed in")),
			wantStartOrder: "codex",
			wantEscalated:  true,
		},
		{
			name:           "already notified via notify_user never falls back",
			on:             true,
			errText:        "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			status:         proto.StatusDone,
			wantStartOrder: "",
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Summarize"},
				{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__persona_tool_call", ToolUseID: "c1",
					ToolInput: json.RawMessage(`{"name":"notify_user","arguments":{}}`)},
				{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "sent"},
				{ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again."},
			},
		},
		{
			name:           "already notified via TurnErrorAfterWork never falls back",
			on:             true,
			errText:        "API Error: 401 invalid api key",
			errKind:        proto.TurnErrorUser,
			errCode:        proto.TurnErrorAuthFailed,
			status:         proto.StatusDone,
			afterWork:      true,
			wantStartOrder: "",
		},
		{
			name:           "context length never falls back",
			on:             true,
			errText:        "prompt is too long: context_length_exceeded",
			errKind:        proto.TurnErrorUser,
			errCode:        proto.TurnErrorContextTooLong,
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "safeguards never falls back",
			on:             true,
			errText:        "API Error: 500 The model's safeguards flagged this request",
			errKind:        proto.TurnErrorUser,
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "aborted by user never falls back",
			on:             true,
			errText:        "request was aborted by user",
			errKind:        proto.TurnErrorStopped,
			status:         proto.StatusInterrupted,
			wantStartOrder: "",
		},
		{
			name:           "plain 400 never falls back",
			on:             true,
			errText:        "API Error: 400 invalid_request_error",
			errKind:        proto.TurnErrorUser,
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "plain 413 never falls back",
			on:             true,
			errText:        "API Error: 413 payload too large",
			errKind:        proto.TurnErrorUser,
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "plain 422 never falls back",
			on:             true,
			errText:        "API Error: 422 unprocessable entity",
			errKind:        proto.TurnErrorUser,
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "503 upstream_unavailable with model_not_found wording never falls back",
			on:             true,
			errText:        "API Error: 503 Service Unavailable: model_not_found",
			errKind:        proto.TurnErrorTransient,
			errCode:        proto.TurnErrorUpstreamUnavailable,
			status:         proto.StatusDone,
			wantStartOrder: "",
		},
		{
			name:           "pending transient wake suppresses fallback",
			on:             true,
			errText:        "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			status:         proto.StatusDone,
			pendingWake:    true,
			wantStartOrder: "",
		},
		{
			name:           "self-resuming usage limit suppresses fallback",
			on:             true,
			errText:        "You've hit your usage limit; resets soon",
			errKind:        proto.TurnErrorUsageLimit,
			status:         proto.StatusDone,
			resumes:        true,
			resetsIn:       30 * time.Minute,
			wantStartOrder: "",
		},
		{
			name:           "TurnErrorResumes on auth failure suppresses fallback",
			on:             true,
			errText:        "API Error: 401 invalid api key",
			errKind:        proto.TurnErrorUser,
			errCode:        proto.TurnErrorAuthFailed,
			status:         proto.StatusDone,
			resumes:        true,
			wantStartOrder: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				now := time.Now().UTC()
				c, h := newFallbackHarness(t, tc.on, runCtx)
				c.SetTurnPoll(time.Second)
				h.sendUnknown = func(error) bool { return false }
				if tc.fallbackFail != nil {
					h.starts["codex"] = tc.fallbackFail
				}
				if tc.pendingWake {
					wakeAt := now.Add(time.Minute)
					h.workEntries = map[[2]string]db.SessionWork{
						{"mac", "chat-1"}: {WakeAt: &wakeAt, Work: proto.WorkState{On: proto.WaitTransient}},
					}
				}
				h.base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true, Launcher: "claude",
					Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
				})
				task := fallbackTask(now)
				task.SessionID = "chat-1"
				c.sched.Tasks = []Task{task}
				run := ScheduleRun{
					ID: "run_1", Kind: "routine", RefID: task.ID, Title: task.Title,
					Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1",
					Execution: &TaskExecution{MachineID: "mac", Launcher: "claude"},
				}
				c.sched.Runs = []ScheduleRun{run}

				go c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
				synctest.Wait()
				<-time.After(2 * time.Second)
				synctest.Wait()

				if len(tc.items) > 0 {
					h.setItems(tc.items...)
				} else {
					h.setItems(proto.Item{ID: "err-1", Role: "assistant", Kind: proto.KindText, Text: tc.errText})
				}
				failedAt := time.Now().UTC()
				var resetsAt *time.Time
				if tc.resetsIn > 0 {
					at := failedAt.Add(tc.resetsIn)
					resetsAt = &at
				}
				h.base.SetSessions("mac", proto.Session{
					MachineID: "mac", SessionID: "chat-1", Assistant: true, Launcher: "claude",
					Status: tc.status, State: proto.StateIdle,
					TurnError: tc.errText, TurnErrorKind: tc.errKind, TurnErrorCode: tc.errCode,
					TurnErrorAfterWork: tc.afterWork, TurnErrorResumes: tc.resumes, TurnErrorResetsAt: resetsAt,
					UpdatedAt: failedAt,
				})
				<-time.After(5 * time.Second)
				synctest.Wait()

				started, _, kept, inboxed := h.snapshot()
				if got := strings.Join(started, ","); got != tc.wantStartOrder {
					t.Fatalf("started = %q, want %q", got, tc.wantStartOrder)
				}
				if tc.wantEscalated {
					if len(kept) != 1 || len(inboxed) != 1 {
						t.Fatalf("escalations kept=%+v inboxed=%+v, want 1 each", kept, inboxed)
					}
				} else if len(inboxed) != 0 {
					t.Fatalf("unexpected escalation inboxed=%+v", inboxed)
				}
				c.sched.Mu.Lock()
				gotTask := c.sched.Tasks[0]
				c.sched.Mu.Unlock()
				if gotTask.SessionID != "chat-1" {
					t.Fatalf("bound task SessionID changed to %q, want chat-1", gotTask.SessionID)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

type logicalFallbackStore struct {
	platform.Store
	convs map[[2]string]*db.LogicalConversation
}

func (s *logicalFallbackStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.convs[[2]string{machine, session}], nil
}

type sourceExecTestHost struct {
	*fallbackHost
	store     platform.Store
	decorated map[[2]string]proto.Session
	nodeSess  map[[2]string]proto.Session
}

func (h *sourceExecTestHost) Store() platform.Store {
	if h.store != nil {
		return h.store
	}
	return h.fallbackHost.Store()
}

func (h *sourceExecTestHost) DecoratedSession(machine, id string) (proto.Session, bool) {
	if s, ok := h.decorated[[2]string{machine, id}]; ok {
		return s, true
	}
	return h.fallbackHost.DecoratedSession(machine, id)
}

func (h *sourceExecTestHost) NodeSession(machine, id string) (proto.Session, bool) {
	if s, ok := h.nodeSess[[2]string{machine, id}]; ok {
		return s, true
	}
	return h.fallbackHost.NodeSession(machine, id)
}

func TestSourceTaskExecutionResolvesMissingLauncher(t *testing.T) {
	ctx := context.Background()
	task := Task{ID: "job", MachineID: "mac", SessionID: "chat-1"}

	t.Run("explicit params launcher wins", func(t *testing.T) {
		c, h := newFallbackHarness(t, true, ctx)
		h.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Launcher: "claude", Agent: "claude"})
		ex := c.sourceTaskExecution(ctx, task, map[string]any{"launcher": "codex"})
		if ex.Launcher != "codex" {
			t.Fatalf("Launcher = %q, want codex", ex.Launcher)
		}
	})

	t.Run("falls back to active session launcher when params omits it", func(t *testing.T) {
		c, h := newFallbackHarness(t, true, ctx)
		h.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Launcher: "claude", Agent: "claude", Cwd: "/work"})
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "claude" || ex.Agent != "claude" || ex.Cwd != "/work" {
			t.Fatalf("sourceTaskExecution = %+v, want launcher=claude agent=claude cwd=/work", ex)
		}
	})

	t.Run("falls back to session agent when launcher is empty", func(t *testing.T) {
		c, h := newFallbackHarness(t, true, ctx)
		h.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Agent: "codex"})
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "codex" || ex.Agent != "codex" {
			t.Fatalf("sourceTaskExecution = %+v, want launcher=codex agent=codex", ex)
		}
	})

	t.Run("legacy non-runtime session without launcher or agent resolves to claude", func(t *testing.T) {
		c, h := newFallbackHarness(t, true, ctx)
		h.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true})
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "claude" {
			t.Fatalf("Launcher = %q, want claude", ex.Launcher)
		}
	})

	t.Run("runtime session without launcher or agent does not guess claude", func(t *testing.T) {
		c, h := newFallbackHarness(t, true, ctx)
		h.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", SourceKind: proto.SourceRuntime})
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "" {
			t.Fatalf("Launcher = %q, want empty for runtime session without agent", ex.Launcher)
		}
	})

	t.Run("logical placeholder resolves active segment launcher and engine", func(t *testing.T) {
		_, fh := newFallbackHarness(t, true, ctx)
		fh.base.SetSessions("mac", proto.Session{
			MachineID: "mac", SessionID: "chat-1", Assistant: true, LogicalPlaceholder: true,
		})
		lstore := &logicalFallbackStore{
			Store: fh.Store(),
			convs: map[[2]string]*db.LogicalConversation{
				{"mac", "chat-1"}: {
					MachineID: "mac", SessionID: "chat-1", Epoch: 2,
					Segments: []logwire.Segment{
						{ID: "seg-1", Ordinal: 1, State: "retired", MachineID: "mac", SessionID: "chat-1", Engine: "claude", Launcher: "claude"},
						{ID: "seg-2", Ordinal: 2, State: "active", MachineID: "mac", SessionID: "seg-2", Engine: "agy", Launcher: "agy"},
					},
				},
			},
		}
		h := &sourceExecTestHost{fallbackHost: fh, store: lstore}
		c := NewWithFeatures(h, nil, nil, fh.PushRoutine)
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "agy" || ex.Agent != "agy" {
			t.Fatalf("logical placeholder sourceTaskExecution = %+v, want launcher=agy agent=agy", ex)
		}
	})

	t.Run("logical segment without launcher falls back to engine kind", func(t *testing.T) {
		_, fh := newFallbackHarness(t, true, ctx)
		fh.base.SetSessions("mac", proto.Session{
			MachineID: "mac", SessionID: "chat-1", Assistant: true, LogicalPlaceholder: true,
		})
		lstore := &logicalFallbackStore{
			Store: fh.Store(),
			convs: map[[2]string]*db.LogicalConversation{
				{"mac", "chat-1"}: {
					MachineID: "mac", SessionID: "chat-1", Epoch: 2,
					Segments: []logwire.Segment{
						{ID: "seg-2", Ordinal: 2, State: "active", MachineID: "mac", SessionID: "seg-2", Engine: "codex|runtime:abc"},
					},
				},
			},
		}
		h := &sourceExecTestHost{fallbackHost: fh, store: lstore}
		c := NewWithFeatures(h, nil, nil, fh.PushRoutine)
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "codex" || ex.Agent != "codex" {
			t.Fatalf("logical engine fallback = %+v, want launcher=codex agent=codex", ex)
		}
	})

	t.Run("missing session leaves launcher empty", func(t *testing.T) {
		c, _ := newFallbackHarness(t, true, ctx)
		ex := c.sourceTaskExecution(ctx, task, map[string]any{})
		if ex.Launcher != "" {
			t.Fatalf("missing session Launcher = %q, want empty", ex.Launcher)
		}
	})
}

func TestBoundSourceRunWithoutParamsLauncherFallsBackOnAuthError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		now := time.Now().UTC()
		c, h := newFallbackHarness(t, true, runCtx)
		c.SetTurnPoll(time.Second)
		h.launchers = []assistantwire.ModelBinding{{Provider: "launcher.claude"}, {Provider: "launcher.agy"}}
		h.starts["agy"] = rpc.NotSent(errors.New("agy start checked"))
		h.base.SetSessions("mac", proto.Session{
			MachineID: "mac", SessionID: "chat-old", Assistant: true, Launcher: "claude", Agent: "claude",
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
		})
		task := fallbackTask(now)
		task.SessionID = "chat-old"
		c.sched.Tasks = []Task{task}

		// Simulate bound dispatch where SendModel leaves params["launcher"] empty.
		ex := c.sourceTaskExecution(runCtx, task, map[string]any{})
		if ex.Launcher != "claude" {
			t.Fatalf("sourceTaskExecution Launcher = %q, want claude", ex.Launcher)
		}
		run := ScheduleRun{
			ID: "run_bound", Kind: "routine", RefID: task.ID, Title: task.Title,
			Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-old",
			Execution: ex,
		}
		c.sched.Runs = []ScheduleRun{run}

		// Verify fallbackRerun also works if run.Execution had empty Launcher (e.g. restored from older hub).
		runNoExec := run
		runNoExec.ID = "run_legacy"
		runNoExec.Execution = nil
		c.sched.Runs = append(c.sched.Runs, runNoExec)
		if reran, _ := c.fallBackOrEscalate(runCtx, task, runNoExec, "mac", "could not authenticate", true); !reran {
			t.Fatal("expected fallbackRerun to resolve bound session launcher when run.Execution is nil")
		}
		started, _, _, _ := h.snapshot()
		if strings.Join(started, ",") != "agy" {
			t.Fatalf("started = %v, want [agy] (excluding failed claude)", started)
		}
		cancel()
		synctest.Wait()
	})
}

func fallbackCandidatesFixture(t *testing.T) *Component {
	t.Helper()
	f := newFakeHubST().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Model: "claude-main"},
		{Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true, Assistant: true, Model: "gemini-pro"},
		{Name: "codex", Agent: "codex", Model: "gpt-5"},
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
			{ID: "claude-main"}, {ID: "gemini-pro"}, {ID: "gpt-5"},
		}}, nil
	})
	c := newTestServiceST(t, f)
	putLaunchers(t, c,
		models.StoredLauncher{Name: "claude", Agent: "claude", Model: "claude-main"},
		models.StoredLauncher{Name: "agy", Agent: "agy", Model: "gemini-pro"},
		models.StoredLauncher{Name: "codex", Agent: "codex", Model: "gpt-5"},
	)
	return c
}

func TestFallbackLaunchersPrefersAssistantDefaultForNonTierAndKeepsTierOrder(t *testing.T) {
	ctx := context.Background()

	t.Run("non-tier prefers healthy assistant default then deduplicated default role", func(t *testing.T) {
		c := fallbackCandidatesFixture(t)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro", Effort: "high"})
		putTierProfiles(t, c, "economy", map[string]models.ModelTier{
			"dev": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
				{Launcher: "claude", Model: "claude-main"},
				{Launcher: "agy", Model: "gemini-pro"},
				{Launcher: "codex", Model: "gpt-5"},
			}},
		}, nil)

		got := c.FallbackLaunchers(ctx, "", "server")
		wantProviders := []string{"launcher.agy", "launcher.claude", "launcher.codex"}
		gotProviders := make([]string, len(got))
		for i, b := range got {
			gotProviders[i] = b.Provider
		}
		if !slices.Equal(gotProviders, wantProviders) {
			t.Fatalf("FallbackLaunchers(tier=\"\") = %v, want %v", gotProviders, wantProviders)
		}
		if got[0].Model != "gemini-pro" || got[0].Effort != "high" {
			t.Fatalf("assistant default candidate = %+v, want model=gemini-pro effort=high", got[0])
		}
	})

	t.Run("non-tier skips unhealthy assistant default and uses healthy default role", func(t *testing.T) {
		c := fallbackCandidatesFixture(t)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro"})
		putTierProfiles(t, c, "economy", map[string]models.ModelTier{
			"dev": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
				{Launcher: "claude", Model: "claude-main"},
				{Launcher: "codex", Model: "gpt-5"},
			}},
		}, nil)
		c.host.Models().RecordHealth(ctx, "server", "agy", models.HealthResult{
			Err: "API Error: 401 invalid api key", Source: models.HealthSourceCheck, Kind: string(assistantwire.LauncherErrorAuth),
		})

		got := c.FallbackLaunchers(ctx, "", "server")
		wantProviders := []string{"launcher.claude", "launcher.codex"}
		gotProviders := make([]string, len(got))
		for i, b := range got {
			gotProviders[i] = b.Provider
		}
		if !slices.Equal(gotProviders, wantProviders) {
			t.Fatalf("FallbackLaunchers with unhealthy assistant default = %v, want %v", gotProviders, wantProviders)
		}
	})

	t.Run("explicit tier preserves strict tier order without prepending assistant default", func(t *testing.T) {
		c := fallbackCandidatesFixture(t)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro"})
		putTierProfiles(t, c, "economy", map[string]models.ModelTier{
			"dev": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
				{Launcher: "claude", Model: "claude-main"},
				{Launcher: "codex", Model: "gpt-5"},
			}},
		}, nil)

		got := c.FallbackLaunchers(ctx, "dev", "server")
		wantProviders := []string{"launcher.claude", "launcher.codex"}
		gotProviders := make([]string, len(got))
		for i, b := range got {
			gotProviders[i] = b.Provider
		}
		if !slices.Equal(gotProviders, wantProviders) {
			t.Fatalf("FallbackLaunchers(tier=\"dev\") = %v, want %v", gotProviders, wantProviders)
		}
	})

	t.Run("non-tier still returns healthy assistant default when no tier matches", func(t *testing.T) {
		c := fallbackCandidatesFixture(t)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro"})
		putTierProfiles(t, c, "economy", map[string]models.ModelTier{}, nil)

		got := c.FallbackLaunchers(ctx, "", "server")
		if len(got) != 1 || got[0].Provider != "launcher.agy" || got[0].Model != "gemini-pro" {
			t.Fatalf("FallbackLaunchers without default role = %+v, want [launcher.agy/gemini-pro]", got)
		}
	})

	t.Run("unlisted assistant default model does not block same launcher listed model in default role", func(t *testing.T) {
		f := newFakeHubST().withMachine()
		f.launcherList = []proto.Launcher{
			{Name: "primary", Agent: "claude", Model: "primary-old"},
			{Name: "backup", Agent: "claude", Model: "backup-current"},
		}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
				{ID: "primary-old"}, {ID: "primary-current"}, {ID: "backup-current"},
			}}, nil
		})
		c := newTestServiceST(t, f)
		raw := `[
			{"name":"primary","agent":"claude","model":"primary-old","models":[{"id":"primary-old"},{"id":"primary-current"}],
			 "gateway_catalog":{"models":[{"id":"primary-current"}]}},
			{"name":"backup","agent":"claude","model":"backup-current","models":[{"id":"backup-current"}],
			 "gateway_catalog":{"models":[{"id":"backup-current"}]}}
		]`
		var stored []models.StoredLauncher
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, c, stored...)
		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.primary"})
		putTierProfiles(t, c, "economy", map[string]models.ModelTier{
			"dev": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
				{Launcher: "primary", Model: "primary-current"},
				{Launcher: "backup", Model: "backup-current"},
			}},
		}, nil)

		got := c.FallbackLaunchers(ctx, "", "server")
		if len(got) != 2 || got[0].Provider != "launcher.primary" || got[0].Model != "primary-current" ||
			got[1].Provider != "launcher.backup" || got[1].Model != "backup-current" {
			t.Fatalf("FallbackLaunchers with unlisted assistant default = %+v, want [primary/primary-current backup/backup-current]", got)
		}
	})

	t.Run("cross-machine non-tier strips local alias model and effort but preserves cross-machine managed binding", func(t *testing.T) {
		f := newFakeHubST().withMachine()
		f.setSessions("remote")
		f.launcherList = []proto.Launcher{
			{Name: "localalias", Agent: "claude", Model: "remote-default"},
			{Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true, Assistant: true, Model: "gemini-pro"},
			{Name: "codex", Agent: "codex", Model: "gpt-5"},
		}
		f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
			return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
				{ID: "remote-default"}, {ID: "gemini-pro"}, {ID: "gpt-5"},
			}}, nil
		})
		c := newTestServiceST(t, f)
		putLaunchers(t, c,
			models.StoredLauncher{Name: "agy", Agent: "agy", Model: "gemini-pro"},
			models.StoredLauncher{Name: "codex", Agent: "codex", Model: "gpt-5"},
		)
		putTierProfiles(t, c, "economy", map[string]models.ModelTier{
			"dev": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
				{Launcher: "codex", Model: "gpt-5"},
			}},
		}, nil)

		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.localalias", Model: "server-only-model", Effort: "high"})
		gotLocal := c.FallbackLaunchers(ctx, "", "remote")
		if len(gotLocal) != 2 || gotLocal[0].Provider != "launcher.localalias" || gotLocal[0].Model != "" || gotLocal[0].Effort != "" ||
			gotLocal[1].Provider != "launcher.codex" {
			t.Fatalf("cross-machine local alias fallback = %+v, want localalias with empty model/effort then codex", gotLocal)
		}

		setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro", Effort: "high"})
		gotManaged := c.FallbackLaunchers(ctx, "", "remote")
		if len(gotManaged) != 2 || gotManaged[0].Provider != "launcher.agy" || gotManaged[0].Model != "gemini-pro" || gotManaged[0].Effort != "high" {
			t.Fatalf("cross-machine managed fallback = %+v, want agy/gemini-pro/high preserved", gotManaged)
		}
	})
}
