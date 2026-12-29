package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	stopTask   = "todo_stop"
	stopAgent  = "worker"
	stopReason = "the tests are not written yet"
	// How long a supervision message gathers in these tests. Everything else here happens on a whole second, so that
	// what gathers never goes out at the moment something else is heard.
	stopGather = 4500 * time.Millisecond
	stopStep   = time.Second     // what the manager is given to follow one list of the agent's computer
	stopPass   = 6 * time.Second // long enough for what gathers to go out and be heard of
	// A manager's own upkeep first reaches outside the test a minute after it starts: no manager here lives that long.
	stopLife  = 50 * time.Second
	stopTurns = "assistant.task_turns"
)

// stopWorld is a supervised task whose agent's turn ended before the task was done: the ledger has the turn, its
// judgment and the stop that judgment raised, and nobody was told of it yet.
type stopWorld struct {
	*rewoundWorld
	work time.Time // when the judged stretch of work began: the stop's key
	born time.Time // when the manager now running started
	end  func()    // ends the manager now running
	// held, while set, keeps a message for the supervisor from arriving: its send is under way until held is closed.
	held chan struct{}
	// with, while set, changes what a manager of this world is started with (directive_scope_test.go).
	with func(assistant.Options) assistant.Options
}

// keptStore keeps what a manager writes of a task's supervision, so that the next manager finds it: the mark that a
// start was heard is what lets a manager started since put the judgment back.
type keptStore struct{ failingStore }

func (s keptStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.supervision {
		if s.supervision[i].TodoID == row.TodoID {
			s.supervision[i] = row
			return nil
		}
	}
	s.supervision = append(s.supervision, row)
	return nil
}

func newStopWorld(t *testing.T) *stopWorld {
	w := &stopWorld{rewoundWorld: newRewoundWorld(t, map[string]string{stopTask: ""})}
	w.fails = map[string]bool{}
	at := time.Now().UTC()
	linked, ended := at.Add(-time.Hour), at.Add(-time.Minute)
	w.work = at.Add(-10 * time.Minute)
	w.links = append(w.links, db.TodoAgentRow{TodoID: stopTask, MachineID: "server", SessionID: stopAgent, LinkedAt: linked, Agent: "codex"})
	w.hub.sessions = append(w.hub.sessions, proto.Session{SessionID: stopAgent, MachineID: "server", Agent: "codex", Cwd: "/code/app",
		Status: proto.StatusIdle, State: proto.StateIdle, Rev: 3, LastText: "The crash is fixed, " + stopReason, UpdatedAt: ended})
	w.hub.transcript[stopAgent] = stopTurn("turn-1", "The crash is fixed, "+stopReason, w.work, ended)
	key := w.work.Format(time.RFC3339Nano)
	w.st.seedSetting(stopTurns, map[string]any{"since": linked, "turns": map[string]any{stopTask: map[string]any{
		"machine": "server", "session": stopAgent, "key": "turn-1", "rev": 3, "seen": ended, "state": "done", "work": w.work, "at": ended, "receipt": true,
		"judged": map[string]any{"check": map[string]any{"verdict": "not_done", "reason": stopReason}, "at": ended, "work": w.work},
		"signal": map[string]any{"kind": "idle", "key": key, "detail": stopReason, "unfinished": true, "judged": true},
	}}})
	w.raise(map[string]any{"Todo": stopTask, "Kind": "idle", "Key": key, "At": at, "Detail": stopReason, "Unfinished": true})
	return w
}

// stopTurn is an agent's turn as its computer pages it: closed with reply, or still at work on a tool when reply is "".
func stopTurn(turn, reply string, asked, at time.Time) []proto.Item {
	items := []proto.Item{{ID: turn + "-ask#0", Kind: proto.KindText, Role: "user", Text: "Fix the crash and write its tests", TS: asked}}
	if reply == "" {
		return append(items, proto.Item{ID: turn + "-tool#0", Kind: proto.KindToolUse, Role: "assistant", ToolName: "shell", ToolUseID: turn + "-call", TS: at})
	}
	return append(items, proto.Item{ID: turn + "-reply#0", Kind: proto.KindText, Role: "assistant", Text: reply, TS: at},
		proto.Item{ID: turn + "-end#0", Kind: "turn_duration", Role: "system", TS: at,
			TurnDuration: &proto.TurnDuration{DurationMS: 1200, Source: "codex_task_complete", TurnID: turn}})
}

// stopHub also lists the computer the agent runs on, which a supervisor's tool call looks its agent up in, and lets a
// message for the supervisor be on its way for as long as a test wants (stopWorld.held).
type stopHub struct {
	failingHub
	held chan struct{}
}

func (h stopHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Name: "server", Online: true}}, "complete": true})
	case assistant.DeviceSessionSend, assistantwire.DeviceAssistantSend:
		var to struct {
			SessionID string `json:"session_id"`
		}
		if _ = json.Unmarshal(call.Params, &to); h.held != nil && to.SessionID == rewoundChat {
			<-h.held
		}
	}
	return h.failingHub.DeviceCall(ctx, call)
}

func (w *stopWorld) manager() *assistant.Service {
	opts := assistant.Options{Hub: stopHub{failingHub{w.hub, w.off, w.left, w.part}, w.held},
		Store: func() assistant.Store { return keptStore{failingStore{w.st, w.fails, w.links}} }}
	if w.with != nil {
		opts = w.with(opts)
	}
	return assistant.New(opts)
}

// begin starts a manager on the world's store and gives it its first look at everything; w.end ends it.
func (w *stopWorld) begin() *assistant.Service {
	svc := w.manager()
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	w.born = time.Now()
	w.end = func() {
		cancel()
		<-done
		svc.Close()
	}
	go func() { defer close(done); svc.Run(ctx) }()
	w.lists(svc, 1)
	return svc
}

// life is one manager on the world's store: its first look at everything, then what then does with it.
func (w *stopWorld) life(then func(svc *assistant.Service)) {
	then(w.begin())
	w.end()
}

// spend lets d pass for the manager now running.
func (w *stopWorld) spend(d time.Duration) {
	w.t.Helper()
	if time.Since(w.born)+d > stopLife {
		w.t.Fatalf("a manager of this test would live %s, past %s", time.Since(w.born)+d, stopLife)
	}
	time.Sleep(d) // sleep-ok: advances only the synctest virtual clock
	synctest.Wait()
}

// lists has the manager hear the computer's list n times, and follow each.
func (w *stopWorld) lists(svc *assistant.Service, n int) {
	w.t.Helper()
	for range n {
		w.hub.mu.Lock()
		rows := slices.Clone(w.hub.sessions)
		w.hub.mu.Unlock()
		svc.SessionsChanged(w.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})
		w.spend(stopStep)
	}
}

// listed is how the agent's computer lists it from now on.
func (w *stopWorld) listed(status string, rev int64) {
	w.hub.mu.Lock()
	defer w.hub.mu.Unlock()
	for i := range w.hub.sessions {
		if s := &w.hub.sessions[i]; s.SessionID == stopAgent {
			s.Status, s.State, s.Rev, s.UpdatedAt = status, status, rev, time.Now().UTC()
		}
	}
}

// started is a start the manager hears: the agent is listed as working. A late one is a list from before the turn's
// end that arrives after it, so the transcript stays as it was.
func (w *stopWorld) started(svc *assistant.Service) {
	w.listed(proto.StatusWorking, 3)
	svc.TurnStarted(w.t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
	w.lists(svc, 1)
}

// rested is the agent listed at rest again, in the turn it was in.
func (w *stopWorld) rested(svc *assistant.Service) {
	w.listed(proto.StatusIdle, 3)
	svc.TurnEnded(w.t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
	w.lists(svc, 2)
}

// passes lets a message gather and go out, where its conversation takes it.
func (w *stopWorld) passes(svc *assistant.Service) {
	w.t.Helper()
	w.spend(stopPass - stopStep)
	w.lists(svc, 1)
}

type stopSignal struct {
	Kind      string     `json:"kind"`
	Key       string     `json:"key"`
	Told      *time.Time `json:"told"`
	TakenBack bool       `json:"taken_back"`
}

// noted is the signal of the task's turn as the store's ledger has it.
func (w *stopWorld) noted() (sig stopSignal) {
	var doc struct {
		Turns map[string]struct {
			Signal stopSignal `json:"signal"`
		} `json:"turns"`
	}
	_ = json.Unmarshal(w.st.rawSetting(stopTurns), &doc)
	return doc.Turns[stopTask].Signal
}

// stops is how many messages told the supervisor what the judge said of the turn that stopped.
func (w *stopWorld) stops() (count int) {
	for _, text := range w.sentSince(0) {
		if strings.Contains(text, "Title of "+stopTask) && strings.Contains(text, stopReason) {
			count++
		}
	}
	return count
}

func (w *stopWorld) wantStops(want int, when string) {
	w.t.Helper()
	if n := w.stops(); n != want {
		w.t.Fatalf("%s: the supervisor was told of the stop %d times, want %d (ledger %+v): %q", when, n, want, w.noted(), w.sentSince(0))
	}
}

func stopTest(t *testing.T, fn func(t *testing.T, w *stopWorld)) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		fn(t, newStopWorld(t))
	})
}

// A start heard late, for a turn that has ended, takes back the stop that still waits to be told: while it gathers, or
// in the queue of a supervisor that is in a turn. The agent is then seen at rest in the same turn and its judgment is
// put back: the supervisor hears of the stop, once, and no late start after that brings it again (#42491).
func TestAStopTakenBackByALateStartIsToldOnce(t *testing.T) {
	for name, queued := range map[string]bool{"while it gathers": false, "while it waits in the queue of its supervisor": true} {
		t.Run(name, func(t *testing.T) {
			stopTest(t, func(t *testing.T, w *stopWorld) {
				w.busy(queued)
				w.life(func(svc *assistant.Service) {
					if queued {
						w.passes(svc)
						if sig := w.noted(); sig.Told == nil || sig.TakenBack || queueLenFor(w.st, rewoundChat) != 1 {
							t.Fatalf("the stop does not wait in the queue: %+v, %d queued", sig, queueLenFor(w.st, rewoundChat))
						}
					}
					w.started(svc)
					if sig := w.noted(); sig.Told == nil || !sig.TakenBack || queueLenFor(w.st, rewoundChat) != 0 {
						t.Errorf("after the late start the ledger has %+v, %d queued, want the stop taken back", sig, queueLenFor(w.st, rewoundChat))
					}
					w.wantStops(0, "taken back")
					w.rested(svc)
					w.busy(false)
					w.passes(svc)
					w.wantStops(1, "the judgment put back")
					if sig := w.noted(); sig.Told == nil || sig.TakenBack {
						t.Fatalf("once told the ledger has %+v, want it told", sig)
					}
					w.started(svc)
					w.rested(svc)
					w.passes(svc)
					w.wantStops(1, "another late start")
				})
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.wantStops(1, "a manager started since")
			})
		})
	}
}

// A stop the supervisor got is not told a second time when a late start is heard after it, by this manager or the next.
func TestAStopTheSupervisorGotIsNotToldAgainAfterALateStart(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
			w.wantStops(1, "told")
			w.started(svc)
			if sig := w.noted(); sig.Told == nil || sig.TakenBack {
				t.Fatalf("a late start after the stop was told left %+v on the ledger, want it told", sig)
			}
			w.rested(svc)
			w.passes(svc)
			w.wantStops(1, "a late start after it was told")
		})
		w.life(func(svc *assistant.Service) {
			w.started(svc)
			w.rested(svc)
			w.passes(svc)
		})
		w.wantStops(1, "a late start heard by the next manager")
	})
}

// A late start is heard while the stop's message is on its way to the supervisor. The send keeps what the start would
// take back until it knows whether the message arrived, so that message is not taken back: it arrives, and the
// judgment put back afterwards does not tell the stop a second time.
func TestAStopOnItsWayIsNotTakenBackByALateStart(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		w.held = make(chan struct{})
		w.life(func(svc *assistant.Service) {
			w.spend(stopPass - stopStep) // the message goes out, and its send does not return
			w.wantStops(0, "on its way")
			calling, heard := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(heard)
				w.listed(proto.StatusWorking, 3)
				close(calling)
				svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
			}()
			<-calling
			close(w.held)
			<-heard
			w.lists(svc, 1)
			w.wantStops(1, "arrived")
			if sig := w.noted(); sig.Told == nil || sig.TakenBack {
				t.Errorf("the ledger has %+v for the stop that arrived, want it told", sig)
			}
			w.rested(svc)
			w.passes(svc)
			w.wantStops(1, "the judgment put back")
		})
		w.held = nil
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.wantStops(1, "a manager started since")
	})
}

// A stop taken back stays away once the agent really works again: while it works, when it stops in the middle of the
// new turn, over restarts, and when the new turn ends.
func TestAStopTakenBackStaysAwayOverNewWork(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		w.life(func(svc *assistant.Service) {
			w.started(svc)
			w.hub.mu.Lock()
			w.hub.transcript[stopAgent] = append(w.hub.transcript[stopAgent], stopTurn("turn-2", "", time.Now().UTC(), time.Now().UTC())...)
			w.hub.mu.Unlock()
			w.listed(proto.StatusWorking, 5)
			w.passes(svc)
			w.wantStops(0, "at work again")
		})
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
			w.wantStops(0, "at work, a manager started since")
			w.listed(proto.StatusIdle, 5) // it stops in the middle of the new turn
			svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
			w.lists(svc, 2)
			w.passes(svc)
			w.wantStops(0, "stopped in the middle of the new turn")
		})
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
			w.passes(svc)
			w.wantStops(0, "stopped in the new turn, a manager started since")
			w.hub.mu.Lock()
			w.hub.transcript[stopAgent] = stopTurn("turn-2", "Three tests cover the crash now", time.Now().UTC(), time.Now().UTC())
			w.hub.mu.Unlock()
			w.listed(proto.StatusIdle, 7)
			svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
			w.lists(svc, 2)
			w.passes(svc)
		})
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.wantStops(0, "the new turn ended")
	})
}

// The manager that heard the late start ends before the agent is seen at rest. The stop it took back is told by the
// next one, once: what was taken back is on the ledger, and so is the start.
func TestAStopTakenBackIsToldOnceByTheNextManager(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		w.life(func(svc *assistant.Service) { w.started(svc) })
		if sig := w.noted(); sig.Told == nil || !sig.TakenBack {
			t.Errorf("the ledger the first manager left has %+v, want the stop taken back", sig)
		}
		w.listed(proto.StatusIdle, 3)
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
			w.passes(svc)
		})
		w.wantStops(1, "the next manager")
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.wantStops(1, "the one after it")
	})
}

// The stop of a task for which it no longer holds is dropped: by the sweep that would tell it from the ledger, when the
// task is parked meanwhile; by the digest before it is routed, when its owner checks the result meanwhile; and when the
// digest writes its entry, for a task nobody supervises any more. Nobody got it, so when it holds again and the same
// turn's judgment is put back, the supervisor hears of the stop, once.
func TestAStopADigestDroppedAsOutdatedIsToldOnceItHoldsAgain(t *testing.T) {
	type world = *stopWorld
	parked := func(w world) {
		at := time.Now().UTC()
		w.supervise(stopTask, func(r *db.TodoSupervisionRow) { r.State = "parked" })
		w.reviews(stopTask, map[string]any{"verdict": "parked", "reason": "waits for the other team", "waiting_on": "external_event", "until": at.Add(96 * time.Hour), "at": at})
	}
	resumed := func(w world) {
		w.supervise(stopTask, func(r *db.TodoSupervisionRow) { r.State, r.Reviews = "", nil })
	}
	checked := func(w world) {
		w.supervise(stopTask, func(r *db.TodoSupervisionRow) { r.State = "user_check" })
	}
	var row []db.TodoSupervisionRow
	released := func(w world) { row, w.st.supervision = w.st.supervision, nil }
	supervised := func(w world) { w.st.supervision = row }
	for name, c := range map[string]struct{ drops, holds func(world) }{
		"parked meanwhile":              {parked, resumed},
		"its owner checks it meanwhile": {checked, resumed},
		"no longer supervised":          {released, supervised},
	} {
		t.Run(name, func(t *testing.T) {
			stopTest(t, func(t *testing.T, w *stopWorld) {
				c.drops(w)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.wantStops(0, "dropped")
				if sig := w.noted(); sig.Told == nil || !sig.TakenBack {
					t.Errorf("the ledger has %+v for the stop the digest dropped, want it taken back", sig)
				}
				c.holds(w)
				w.life(func(svc *assistant.Service) {
					w.passes(svc)
					w.wantStops(0, "it holds again, no start heard")
					w.started(svc)
					w.rested(svc)
					w.passes(svc)
					w.wantStops(1, "the judgment put back")
					w.started(svc)
					w.rested(svc)
					w.passes(svc)
				})
				w.wantStops(1, "another late start")
			})
		})
	}
}

// directs is the supervisor telling the agent what to do next, which deals with what the agent's turn left.
func (w *stopWorld) directs(svc *assistant.Service) {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"machine": "server", "session_id": stopAgent, "text": "Write the tests before anything else."})
	if res := svc.Tool(w.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: rewoundChat, Name: "agent_send", Arguments: raw}); res.IsError {
		w.t.Fatal(toolResultText(res))
	}
	synctest.Wait()
}

// What the supervisor dealt with by sending the agent a directive stays dealt with (#45537): the stop it retired is
// not told when a late start and a judgment put back follow, and neither is one a late start took back before the
// directive.
func TestAStopASupervisorRetiredIsNotToldWhenItsJudgmentIsPutBack(t *testing.T) {
	for name, late := range map[string]bool{"while it gathers": false, "after a late start took it back": true} {
		t.Run(name, func(t *testing.T) {
			stopTest(t, func(t *testing.T, w *stopWorld) {
				w.life(func(svc *assistant.Service) {
					if late {
						w.started(svc)
					}
					w.directs(svc)
					if sig := w.noted(); sig.Told == nil || sig.TakenBack {
						t.Errorf("after the directive the ledger has %+v, want the stop told", sig)
					}
					w.started(svc)
					w.rested(svc)
					w.passes(svc)
				})
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.wantStops(0, "retired by the supervisor's directive")
			})
		})
	}
}

// The ledger cannot be written while the late start is heard: the stop keeps every form it has, and is told once when
// the store answers again, whether or not the agent is seen at rest before that.
func TestAStopIsNotLostWhenTheLedgerCannotBeWritten(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		w.life(func(svc *assistant.Service) {
			w.fails[stopTurns] = true
			w.started(svc)
			if pending := string(w.st.rawSetting(relaySettingKey)); !strings.Contains(pending, stopTask+"|idle") {
				t.Fatalf("the stop left the outbox though the ledger could not note it: %s", pending)
			}
			w.rested(svc)
			w.fails[stopTurns] = false
			if sig := w.noted(); sig.Told != nil || sig.TakenBack {
				t.Fatalf("the store has %+v of a write that failed", sig)
			}
			w.started(svc)
			if sig := w.noted(); sig.Told == nil || !sig.TakenBack {
				t.Errorf("the store answers again and has %+v after the next late start, want the stop taken back", sig)
			}
			w.rested(svc)
			w.passes(svc)
			w.wantStops(1, "the store answers again")
			w.started(svc)
			w.rested(svc)
			w.passes(svc)
		})
		w.wantStops(1, "another late start")
	})
}
