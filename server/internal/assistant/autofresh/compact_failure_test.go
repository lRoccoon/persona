package autofresh

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const invalidArgument = "INVALID_ARGUMENT (code 400): Request contains an invalid argument."

func failedSession(at time.Time, message string) proto.Session {
	return proto.Session{SessionID: "chat", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle,
		Launcher: "claude", Model: "current", UpdatedAt: at,
		Compaction: &proto.Compaction{State: proto.CompactionFailed, StartedAt: at, Error: message}}
}

func TestFailedCompactionRefusal(t *testing.T) {
	for _, text := range []string{invalidArgument, "INVALID_ARGUMENT (code 400)", "Prompt is too long",
		"context_length_exceeded", "prompt length 1202961 exceeds max length 1040384",
		"API Error: 413 payload too large", "413 Request Entity Too Large", "request_too_large",
		"INVALID_ARGUMENT (code 400): Request payload size exceeds the limit"} {
		if !segmentRefused(failedSession(time.Now(), text).Compaction) {
			t.Errorf("missed refusal %q", text)
		}
	}
	for _, text := range []string{"", "400 Bad Request", "INVALID_ARGUMENT (code 400): model not found",
		"permission denied", "connection reset by peer", "429 rate limited", "503 Service Unavailable",
		"context canceled", "cancelled by user", "timeout", "compaction failed", "not enough messages to compact",
		"'max_tokens' is too large: 8192. This model's maximum context length is 4096"} {
		if segmentRefused(failedSession(time.Now(), text).Compaction) {
			t.Errorf("unexpected recovery for %q", text)
		}
	}
}

type recoveryStore struct {
	*platformtest.MemStore
	ports.LogicalSwitchStore
	durablehistory.PageStore
	pending      bool
	unresolved   *db.ConversationInput
	conversation *db.LogicalConversation
	history      *db.ConversationHistory
	items        []logwire.Item
	// beforeSubmit runs at the last read a rotation makes before it submits its intent.
	beforeSubmit func()
}

func (s *recoveryStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return s.history, nil
}
func (s *recoveryStore) ConversationItems(_ context.Context, _, _, _ string, _, _, _ int, _ bool) ([]logwire.Item, error) {
	return s.items, nil
}

func (s *recoveryStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return s.conversation, nil
}
func (s *recoveryStore) ConversationInputPending(context.Context, string, string) (bool, error) {
	return s.pending, nil
}
func (s *recoveryStore) ConversationUnresolvedInput(context.Context, string, string) (*db.ConversationInput, error) {
	if s.beforeSubmit != nil {
		s.beforeSubmit()
	}
	return s.unresolved, nil
}
func (*recoveryStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

type recoveryModels struct {
	models.Host
	store *recoveryStore
}

func (recoveryModels) Canonical(machine string) string { return machine }
func (m recoveryModels) Store() platform.Store         { return m.store }
func (recoveryModels) HistoryTimeout() time.Duration   { return time.Second }
func (recoveryModels) NodeSessionsWhere(string, func(*proto.Session) bool) ([]proto.Session, int) {
	return nil, 0
}
func (recoveryModels) AdmissionLauncherGroups(context.Context) ([]models.LauncherGroup, bool) {
	return nil, true
}
func (recoveryModels) SavedLauncher(context.Context) (string, bool)      { return "", false }
func (recoveryModels) DeviceList(context.Context) []assistantwire.Device { return nil }
func (recoveryModels) Lang(context.Context) i18n.Lang                    { return i18n.Lang("en") }
func (recoveryModels) Settings(context.Context) models.SettingsView      { return models.SettingsView{} }
func (recoveryModels) Logf(string, ...any)                               {}
func (recoveryModels) SameConversationMachine(_, a, b string) bool       { return a == b }
func (m recoveryModels) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return m.store.conversation, nil
}

func (h *fakeHost) Convswitch() *convswitch.Component                         { return h.switches }
func (h *fakeHost) Models() *models.Component                                 { return h.models }
func (h *fakeHost) SegmentsEnabled(context.Context) bool                      { return !h.disabled }
func (h *fakeHost) IsStopping() bool                                          { return h.stopping }
func (h *fakeHost) IsGuest(context.Context, string, string) bool              { return h.guest }
func (h *fakeHost) MeetingTurnNow(string, string) bool                        { return h.meeting }
func (h *fakeHost) HasPendingMainInteraction(string, string) bool             { return h.question }
func (h *fakeHost) ConversationSwitchBusy(string, string, proto.Session) bool { return h.busy }
func (h *fakeHost) IsZeroTurnPreparedSegment(context.Context, *db.LogicalConversation, logwire.Segment) bool {
	return h.prepared
}
func (h *fakeHost) ExecutionNow(machine string, row proto.Session, _ *db.LogicalConversation) models.ConversationExecution {
	return models.ConversationExecution{Machine: machine, Launcher: row.Launcher, Model: row.Model}
}

// Exercise the real switch book through settlement. The node refuses at the last step.
type unusedSwitchPorts struct{ convswitch.Host }
type refusalHost struct {
	unusedSwitchPorts
	platform.Base
	h *fakeHost
}

func (s refusalHost) AutoFresh() convswitch.RotationPolicy { return New(s.h) }
func (s refusalHost) Models() convswitch.SwitchModels      { return s.h.Models() }
func (s refusalHost) ConversationSwitch() convswitch.ConversationSwitch {
	return refusedSwitch{h: s.h}
}

type refusedSwitch struct {
	convswitch.ConversationSwitch
	h *fakeHost
}

func (s refusedSwitch) Inspect(_ context.Context, k convswitch.OperationKey, row proto.Session) (convswitch.SwitchSnapshot, error) {
	machine, _, _, _ := k.Address()
	if s.h.beforeDispatch != nil {
		s.h.beforeDispatch()
	}
	return convswitch.NewSnapshot(k.Conversation(), row, s.h.store.conversation, s.h.ExecutionNow(machine, row, s.h.store.conversation), time.Time{})
}
func (refusedSwitch) Observe(context.Context, convswitch.OperationKey) (convswitch.Receipt, error) {
	return convswitch.Receipt{}, nil
}
func (s refusedSwitch) Apply(_ context.Context, q convswitch.ConditionalSwitch) (convswitch.Receipt, error) {
	if q.Level(models.ExecDecl{}) != models.SwitchHandoff {
		panic("rotation did not force a handoff")
	}
	s.h.attempts = append(s.h.attempts, q.Handoff())
	return convswitch.Receipt{}, errors.New("handoff refused")
}

func recoveryFixture(t *testing.T) *fakeHost {
	base := platformtest.NewBase(t)
	store := &recoveryStore{MemStore: base.MemStore()}
	base.SetStore(store)
	h := &fakeHost{FakeBase: base, store: store, models: models.New(recoveryModels{store: store})}
	h.switches = convswitch.New(refusalHost{Base: h.FakeBase, h: h}, New(h).Settle)
	return h
}

func TestCompactionRecoverySingleShot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := recoveryFixture(t)
		now := time.Now()
		row := failedSession(now, "context_length_exceeded")
		send := func(row proto.Session) {
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
		}
		h.SetSessions("box", row)
		for range 20 {
			go New(h).ObserveCompactions("box", []proto.Session{row})
		}
		synctest.Wait()
		if len(h.attempts) != 1 || !h.attempts[0].AutoFreshSegment || h.attempts[0].Launcher != row.Launcher || h.attempts[0].Model != row.Model {
			t.Fatalf("handoff attempts: %+v", h.attempts)
		}
		if !strings.Contains(strings.Join(h.Logs(), "\n"), "handoff refused") {
			t.Fatal("missing refusal reason")
		}
		ref := segmentrotate.NewRef("box", row.SessionID)
		book := h.switches.Rotations()
		if !book.CoolingDown(ref, now) {
			t.Fatal("refusal did not arm cooldown")
		}
		send(failedSession(now.Add(time.Second), invalidArgument))
		synctest.Wait()
		later := now.Add(time.Hour)
		book.SetNow(func() time.Time { return later })
		row.Rev++
		send(row)
		synctest.Wait()
		if len(h.attempts) != 1 {
			t.Fatal("cooldown or delayed snapshot repeated the handoff")
		}
		h.switches = convswitch.New(refusalHost{Base: h.FakeBase, h: h}, New(h).Settle)
		h.switches.Rotations().SetNow(func() time.Time { return later })
		send(row)
		synctest.Wait()
		if len(h.attempts) != 1 {
			t.Fatal("a restarted switch book repeated the failed attempt")
		}
		send(failedSession(later, invalidArgument))
		synctest.Wait()
		if len(h.attempts) != 2 {
			t.Fatal("a new compaction after cooldown should be eligible")
		}
	})
}

func TestCompactionRecoveryGuards(t *testing.T) {
	for name, change := range map[string]func(*proto.Session){
		"coding agent":        func(r *proto.Session) { r.Assistant = false },
		"pane":                func(r *proto.Session) { r.PaneID = "pane" },
		"starting":            func(r *proto.Session) { r.Starting = true },
		"deleted":             func(r *proto.Session) { r.SetDeleted(true) },
		"placeholder":         func(r *proto.Session) { r.LogicalPlaceholder = true },
		"archived":            func(r *proto.Session) { r.Archived = true },
		"working":             func(r *proto.Session) { r.Status = proto.StatusWorking },
		"working state":       func(r *proto.Session) { r.State = proto.StateWorking },
		"needs you":           func(r *proto.Session) { r.State = proto.StateNeedsYou },
		"offline":             func(r *proto.Session) { r.State = proto.StateOffline },
		"unknown":             func(r *proto.Session) { r.State = proto.StateUnknown },
		"pending interaction": func(r *proto.Session) { r.PendingInteractions = 1 },
		"background":          func(r *proto.Session) { r.BackgroundWorking = true },
		"waiting":             func(r *proto.Session) { r.BackgroundWaiting = true },
		"subagent":            func(r *proto.Session) { r.Subagents = []proto.Subagent{{Running: true}} },
		"queue":               func(r *proto.Session) { r.Queued = []string{"next"} },
		"undelivered":         func(r *proto.Session) { r.Undelivered = &[]proto.UndeliveredMessage{{State: proto.UndeliveredWaiting}} },
		"compacting":          func(r *proto.Session) { r.Compaction.State = proto.CompactionRunning },
		"succeeded":           func(r *proto.Session) { r.Compaction.State = proto.CompactionDone },
		"transient":           func(r *proto.Session) { r.Compaction.Error = "rate limited" },
		"cancelled":           func(r *proto.Session) { r.Compaction.Error = "context canceled" },
		"generic":             func(r *proto.Session) { r.Compaction.Error = "compaction failed" },
		"no launcher":         func(r *proto.Session) { r.Launcher = "" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := recoveryFixture(t)
				row := failedSession(time.Now(), invalidArgument)
				change(&row)
				h.SetSessions("box", row)
				New(h).ObserveCompactions("box", []proto.Session{row})
				synctest.Wait()
				if len(h.attempts) != 0 {
					t.Fatalf("unexpected switch: %+v", h.attempts)
				}
			})
		})
	}
}

func TestCompactionRecoveryRechecksCurrentState(t *testing.T) {
	active := segment(2, "active")
	active.MachineID, active.SessionID = "box", "second"
	for name, block := range map[string]func(*fakeHost){
		"segments disabled": func(h *fakeHost) { h.disabled = true },
		"stopping":          func(h *fakeHost) { h.stopping = true },
		"standby": func(h *fakeHost) {
			h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: true}})
		},
		"guest":                    func(h *fakeHost) { h.guest = true },
		"meeting":                  func(h *fakeHost) { h.meeting = true },
		"pending main interaction": func(h *fakeHost) { h.question = true },
		"busy":                     func(h *fakeHost) { h.busy = true },
		"pending input":            func(h *fakeHost) { h.store.pending = true },
		"unresolved input":         func(h *fakeHost) { h.store.unresolved = &db.ConversationInput{} },
		"switch running":           func(h *fakeHost) { h.store.conversation.Switch = &db.ConversationSwitch{} },
		"zero-turn segment":        func(h *fakeHost) { h.prepared = true },
		"unusable launcher": func(h *fakeHost) {
			health := models.HealthStore{Records: []models.LauncherHealth{{
				Machine: "box", Launcher: "claude", State: models.HealthFailing, CheckedAt: time.Now(),
			}}}
			if err := h.store.PutSetting(h.RunCtx(), models.LaunchersHealthKey, health); err != nil {
				t.Errorf("seed launcher health: %v", err)
			}
			h.models = models.New(recoveryModels{store: h.store})
		},
		"active segment changed": func(h *fakeHost) { h.store.conversation.Segments[0].SessionID = "third" },
		"new activity": func(h *fakeHost) {
			row := failedSession(time.Now(), invalidArgument)
			row.Rev++
			h.SetSessions("box", row)
		},
		"cooldown": func(h *fakeHost) {
			h.switches.Rotations().NoteSuccess(segmentrotate.NewRef("box", "chat"), time.Now(), time.Hour)
		},
		"failure replaced": func(h *fakeHost) {
			row := failedSession(time.Now(), invalidArgument)
			row.Compaction.StartedAt = row.Compaction.StartedAt.Add(time.Second)
			h.SetSessions("box", row)
		},
		"failure cleared": func(h *fakeHost) {
			h.SetSessions("box", failedSession(time.Now(), "cancelled"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := recoveryFixture(t)
				row := failedSession(time.Now(), invalidArgument)
				h.SetSessions("box", row)
				h.store.conversation = &db.LogicalConversation{MachineID: "box", SessionID: "chat", Epoch: 2,
					Segments: []logwire.Segment{active}}
				h.beforeDispatch = func() { h.beforeDispatch = nil; block(h) }
				New(h).recoverCompaction(segmentrotate.NewRef("box", "chat"), row.Compaction.StartedAt)
				if h.beforeDispatch != nil || len(h.attempts) != 0 {
					t.Fatalf("unexpected switch: %+v", h.attempts)
				}
			})
		})
	}
}

func TestRecoveryFailureDoesNotFallThroughToIdleRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := recoveryFixture(t)
		row := failedSession(time.Now(), invalidArgument)
		h.SetSessions("box", row)
		ref := segmentrotate.NewRef("box", row.SessionID)
		h.store.FailPuts(errors.New("batch write failed"))
		New(h).ObserveCompactions("box", []proto.Session{row})
		synctest.Wait()
		if len(h.attempts) != 0 || !h.switches.Rotations().CoolingDown(ref, time.Now()) {
			t.Fatal("a failed batch write must stop before dispatch and arm cooldown")
		}
		h.store.FailPuts(nil)
		later := time.Now().Add(2 * time.Hour)
		h.switches.Rotations().SetNow(func() time.Time { return later })
		New(h).ObserveCompactions("box", []proto.Session{row})
		synctest.Wait()
		h.policy = segmentrotate.NewPolicy(true, 1, 0, 0, 1, 1, true, true).WithTaskBoundary(0, 10)
		h.roles, h.machines = NewRoles("chat", "box", nil), map[string]string{"chat": "box"}
		sweep := func() int { return h.switches.Rotations().Sweep(t.Context(), New(h), later) }
		row.ContextTokens = 100
		h.SetSessions("box", row)
		if len(h.attempts) != 0 || sweep() != 0 {
			t.Fatal("the same failed snapshot retried after the cooldown")
		}
		row.Compaction = nil
		h.SetSessions("box", row)
		// Concurrent sweeps share the durable admission check.
		starts := make(chan int, 8)
		for range cap(starts) {
			go func() { starts <- sweep() }()
		}
		synctest.Wait()
		close(starts)
		admitted := 0
		for n := range starts {
			admitted += n
		}
		if admitted != 1 || len(h.attempts) != 1 {
			t.Fatalf("concurrent rotations after recovery cleared: %d admitted, %d attempts", admitted, len(h.attempts))
		}
	})
}

// A rotation refused in the pass that admitted it settles in that same write, so no second sweep is admitted for the
// segment whichever step it had reached. A hook holds the competing sweep at each step: its snapshot read but its
// intent not yet submitted, the first batch admitted but not yet dispatched, and the first batch settled (also as a
// restarted manager reads it, with no cooldown in memory).
func TestRefusedRotationAdmitsNoSecondSweep(t *testing.T) {
	for _, step := range []string{"before admission", "before dispatch", "after settlement", "after a restart"} {
		t.Run(step, func(t *testing.T) {
			h, now := recoveryFixture(t), time.Now()
			h.policy = segmentrotate.NewPolicy(true, 1, 0, 0, 1, 1, true, true).WithTaskBoundary(0, 10)
			h.roles, h.machines = NewRoles("chat", "box", nil), map[string]string{"chat": "box"}
			row := failedSession(now.Add(-time.Hour), invalidArgument)
			row.Compaction, row.ContextTokens = nil, 100
			h.SetSessions("box", row)
			h.switches.Rotations().SetNow(func() time.Time { return now })
			sweep := func() int { return h.switches.Rotations().Sweep(t.Context(), New(h), now) }
			admitted := 0
			switch step {
			case "before admission":
				ref, c := segmentrotate.NewRef("box", "chat"), New(h)
				seg, ok := c.Eligible(t.Context(), ref, now, h.policy)
				if !ok {
					t.Fatal("fixture not eligible")
				}
				h.store.beforeSubmit = func() { h.store.beforeSubmit = nil; admitted += sweep() }
				if c.StartRotation(t.Context(), ref, now, h.policy, segmentrotate.NewTrigger(seg, 0, 0)) {
					admitted++
				}
			case "before dispatch":
				h.beforeDispatch = func() { h.beforeDispatch = nil; admitted += sweep() }
				admitted += sweep()
			default:
				admitted += sweep()
				if step == "after a restart" {
					h.switches = convswitch.New(refusalHost{Base: h.FakeBase, h: h}, New(h).Settle)
					h.switches.Rotations().SetNow(func() time.Time { return now })
				}
				admitted += sweep()
			}
			if h.store.beforeSubmit != nil || h.beforeDispatch != nil {
				t.Fatal("the competing sweep never ran")
			}
			if admitted != 1 || len(h.attempts) != 1 {
				t.Fatalf("%d admitted, %d attempts", admitted, len(h.attempts))
			}
			state, _, err := h.switches.Load(t.Context())
			if err != nil || len(state.Batches) != 1 || !state.Batches[0].AutoFresh.Settled || state.Batches[0].Items[0].Outcome != convswitch.Refused {
				t.Fatalf("the refusal did not settle with its outcome: %+v %v", state, err)
			}
			if !strings.Contains(strings.Join(h.Logs(), "\n"), "handoff refused") {
				t.Fatal("missing refusal reason")
			}
		})
	}
}

func TestIdleIntentRechecksTheProbedSegment(t *testing.T) {
	for _, change := range []string{"disabled", "threshold", "route", "activity", "decision", "input", "replaced segment"} {
		t.Run(change, func(t *testing.T) {
			h, now := recoveryFixture(t), time.Now()
			h.policy = segmentrotate.NewPolicy(true, 10, 0, 100, 60, 30, true, false)
			h.roles, h.machines = NewRoles("chat", "box", nil), map[string]string{"chat": "box"}
			row := failedSession(now.Add(-time.Hour), invalidArgument)
			row.Compaction = nil
			h.SetSessions("box", row)
			ref, c := segmentrotate.NewRef("box", "chat"), New(h)
			seg, ok := c.Eligible(t.Context(), ref, now, h.policy)
			if !ok {
				t.Fatal("fixture not eligible")
			}
			h.beforeDispatch = func() {
				switch change {
				case "disabled":
					h.policy = segmentrotate.Policy{}
				case "threshold":
					h.policy = segmentrotate.NewPolicy(true, 10, 0, 101, 60, 30, true, false)
				case "route":
					h.machines["chat"] = "other"
				case "activity":
					row.UpdatedAt = now
					h.SetSessions("box", row)
				case "decision":
					h.question = true
				case "input":
					h.store.pending = true
				}
			}
			if change == "replaced segment" {
				seg = seg.WithEpoch(2)
			}
			admitted := c.StartRotation(t.Context(), ref, now, h.policy, segmentrotate.NewTrigger(seg, 0, 100))
			if want := change != "replaced segment"; admitted != want || len(h.attempts) > 0 {
				t.Fatalf("admitted=%v attempts=%v", admitted, h.attempts)
			}
		})
	}
}

func TestRotationSettlementOnlyAfterCommit(t *testing.T) {
	for outcome, period := range map[string]time.Duration{convswitch.Refused: 30 * time.Minute, convswitch.Switched: time.Hour} {
		t.Run(outcome, func(t *testing.T) {
			h := recoveryFixture(t)
			sw, ctx, now := h.switches, t.Context(), time.Now()
			ref := segmentrotate.NewRef("box", "chat")
			book := sw.Rotations()
			book.SetNow(func() time.Time { return now })
			var stale convswitch.ConversationSwitchState
			batch := convswitch.ConversationSwitchBatch{ID: "one", CreatedAt: now, AutoFresh: &convswitch.ConversationSwitchAutoFresh{},
				Items: []convswitch.ConversationSwitchItem{{Machine: "box", ConversationID: "chat", OperationID: "op", Outcome: outcome}}}
			if err := sw.Submit(ctx, &stale, batch); err != nil {
				t.Fatal(err)
			}
			h.store.FailPuts(errors.New("lost progress"))
			if err := sw.Advance(ctx, &stale); err == nil || book.CoolingDown(ref, now) {
				t.Fatal("failed write armed cooldown", err)
			}
			h.store.FailPuts(nil)
			if _, err := sw.Refresh(ctx); err != nil || !book.CoolingDown(ref, now) {
				t.Fatal("missing committed cooldown", err)
			}
			until := now.Add(period)
			now = now.Add(5 * time.Minute)
			if err := sw.Advance(ctx, &stale); err != nil || !book.CoolingDown(ref, until.Add(-time.Second)) || book.CoolingDown(ref, until) {
				t.Fatal("duplicate result extended cooldown", err)
			}
		})
	}
}

func TestAutoFreshSkipsSupervisionModelFromHistoryAndDedicatedBinding(t *testing.T) {
	t.Run("durable history ending in supervision turn recovers owner model", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-helium-high"
			tail := 4
			h.store.history = &db.ConversationHistory{History: "h1", TailSeq: &tail}
			h.store.items = []logwire.Item{
				{Item: proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: "normal"}},
				{Item: proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Model: "gemini-4-neon-xhigh"}},
				{Item: proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, Text: "check", Source: &proto.MessageSource{Kind: proto.SourceSupervision}}},
				{Item: proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Model: "gemini-helium-high", SupervisionUser: true}},
			}
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-4-neon-xhigh" {
				t.Fatalf("autofresh inherited supervision model instead of owner model: %+v", h.attempts)
			}
		})
	})

	t.Run("dedicated supervision binding on unpicked leader falls back to assistant default with FollowsDefault", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			h.roles = Roles{leaders: []string{"chat"}}
			if err := h.models.SaveModel(t.Context(), "assistant", models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"}}); err != nil {
				t.Fatal(err)
			}
			if err := h.models.SaveModel(t.Context(), models.PurposeSupervise, models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-helium-high", Effort: "high"}}); err != nil {
				t.Fatal(err)
			}
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-helium-high"
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-4-neon-xhigh" || h.attempts[0].Effort != "xhigh" || !h.attempts[0].FollowsDefault {
				t.Fatalf("autofresh failed to fall back to default execution: %+v", h.attempts)
			}
		})
	})

	t.Run("default-following leader with older history and trailing supervision keeps FollowsDefault instead of pinning old model", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			h.roles = Roles{leaders: []string{"chat"}}
			if err := h.models.SaveModel(t.Context(), "assistant", models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"}}); err != nil {
				t.Fatal(err)
			}
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-helium-high"
			tail := 4
			h.store.history = &db.ConversationHistory{History: "h1", TailSeq: &tail}
			h.store.items = []logwire.Item{
				{Item: proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: "old turn"}},
				{Item: proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Model: "gemini-old-default"}},
				{Item: proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, Text: "check", Source: &proto.MessageSource{Kind: proto.SourceSupervision}}},
				{Item: proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Model: "gemini-helium-high", SupervisionUser: true}},
			}
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-4-neon-xhigh" || h.attempts[0].Effort != "xhigh" || !h.attempts[0].FollowsDefault {
				t.Fatalf("default-following leader pinned old model instead of FollowsDefault: %+v", h.attempts)
			}
		})
	})

	t.Run("dedicated supervision binding matches effort-suffix variant and fallback bindings", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			h.roles = Roles{leaders: []string{"chat"}}
			if err := h.models.SaveModel(t.Context(), "assistant", models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"}}); err != nil {
				t.Fatal(err)
			}
			// Configured without -high suffix; row.Model reports gemini-4-helium-high.
			if err := h.models.SaveModel(t.Context(), models.PurposeSupervise, models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-helium"}}); err != nil {
				t.Fatal(err)
			}
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-4-helium-high"
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-4-neon-xhigh" || !h.attempts[0].FollowsDefault {
				t.Fatalf("dedicated supervision variant match failed: %+v", h.attempts)
			}
		})
	})

	t.Run("default-following session with non-nil empty RequestedModel does not bypass supervision guard", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			h.roles = Roles{leaders: []string{"chat"}}
			if err := h.models.SaveModel(t.Context(), "assistant", models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"}}); err != nil {
				t.Fatal(err)
			}
			if err := h.models.SaveModel(t.Context(), models.PurposeSupervise, models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-helium-high", Effort: "high"}}); err != nil {
				t.Fatal(err)
			}
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-helium-high"
			row.RequestedModel = new("")
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-4-neon-xhigh" || h.attempts[0].Effort != "xhigh" || !h.attempts[0].FollowsDefault {
				t.Fatalf("empty non-nil RequestedModel bypassed supervision guard: %+v", h.attempts)
			}
		})
	})

	t.Run("explicit non-empty RequestedModel is preserved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			h.roles = Roles{leaders: []string{"chat"}}
			if err := h.models.SaveModel(t.Context(), "assistant", models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"}}); err != nil {
				t.Fatal(err)
			}
			if err := h.models.SaveModel(t.Context(), models.PurposeSupervise, models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-helium-high", Effort: "high"}}); err != nil {
				t.Fatal(err)
			}
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-helium-high"
			row.RequestedModel = new("gemini-helium-high")
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-helium-high" || h.attempts[0].FollowsDefault {
				t.Fatalf("explicit RequestedModel was unexpectedly overridden: %+v", h.attempts)
			}
		})
	})

	t.Run("empty durable history probes physical tail when dedicated supervision binding was already cleared", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := recoveryFixture(t)
			now := time.Now()
			h.roles = Roles{leaders: []string{"chat"}}
			if err := h.models.SaveModel(t.Context(), "assistant", models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"}}); err != nil {
				t.Fatal(err)
			}
			h.history = logicalhistory.New(autoFreshPhysicalHistoryHost{page: durablehistory.Page{Items: []proto.Item{
				{Seq: 1, Role: "user", Kind: proto.KindText, Text: "normal"},
				{Seq: 2, Role: "assistant", Kind: proto.KindText, Model: "gemini-4-neon-xhigh"},
				{Seq: 3, Role: "user", Kind: proto.KindText, Text: "check", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				{Seq: 4, Role: "assistant", Kind: proto.KindText, Model: "gemini-helium-high", SupervisionUser: true},
			}}}, nil)
			row := failedSession(now, "context_length_exceeded")
			row.Launcher, row.Model = "agy", "gemini-helium-high"
			row.RequestedModel = new("")
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
			synctest.Wait()
			if len(h.attempts) != 1 || h.attempts[0].Model != "gemini-4-neon-xhigh" || h.attempts[0].Effort != "xhigh" || !h.attempts[0].FollowsDefault {
				t.Fatalf("physical tail probe failed to recover default execution: %+v", h.attempts)
			}
		})
	})
}

type autoFreshPhysicalHistoryHost struct {
	logicalhistory.Host
	page durablehistory.Page
}

func (autoFreshPhysicalHistoryHost) HistoryAnswer(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (h autoFreshPhysicalHistoryHost) ReadPhysical(context.Context, string, string, any) (json.RawMessage, error) {
	return json.Marshal(h.page)
}
