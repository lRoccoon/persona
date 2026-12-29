package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// scopeOther is the second agent of the stop world's task. The first, stopAgent, is the one whose turn the ledger
// keeps: the task's stop (its key is that turn's stretch of work) is its.
const scopeOther = "helper"

// scopeWorld is the stop world with two agents on its task. What a task's supervisor sends one of them deals with
// what that one said before, and with nothing the other said (#48903).
type scopeWorld struct {
	*stopWorld
	said []scopeReport // every report made in this world, in the order they were made
	born time.Time     // when the world was made: what waits in it was said just before
}

// scopeReport is one report of an agent to the supervisor; its words are its own, so a message that tells it is known.
type scopeReport struct {
	agent, kind, words string
	at                 time.Time
}

func newScopeWorld(t *testing.T) *scopeWorld {
	w := &scopeWorld{stopWorld: newStopWorld(t), born: time.Now().UTC()}
	w.agent(stopTask, scopeOther, "")
	return w
}

// bareScopeWorld is a supervised task with two agents and nothing else: no turn on the ledger, no stop that waits.
func bareScopeWorld(t *testing.T) *scopeWorld {
	w := &scopeWorld{stopWorld: &stopWorld{rewoundWorld: newRewoundWorld(t, map[string]string{stopTask: ""})}, born: time.Now().UTC()}
	w.fails = map[string]bool{}
	w.agent(stopTask, stopAgent, "")
	w.agent(stopTask, scopeOther, "")
	return w
}

func scopeTest(t *testing.T, fn func(t *testing.T, w *scopeWorld)) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		fn(t, newScopeWorld(t))
	})
}

// words are what the nth report of this world says: no other message has them.
func (w *scopeWorld) words(agent, kind string) string {
	return fmt.Sprintf("%s of %s number %d waits for an answer", kind, agent, len(w.said)+1)
}

// copy is r as a manager keeps it while it waits to be told: what the next manager reads from the store.
func (r scopeReport) copy() map[string]any {
	return map[string]any{"Todo": stopTask, "Kind": "report", "Report": r.kind, "Key": r.at.Format(time.RFC3339Nano), "At": r.at,
		"Machine": "server", "Session": r.agent, "Detail": r.words}
}

// kept is a report that agent made at at. A report reaches a manager through its agent's own tool, which needs the
// computers this world does not have, so each one here is what that leaves behind: the copy a manager keeps of it
// while it waits to be told (copy), which the next manager reads from the store.
func (w *scopeWorld) kept(agent, kind string, at time.Time) scopeReport {
	r := scopeReport{agent: agent, kind: kind, words: w.words(agent, kind), at: at.UTC()}
	w.said = append(w.said, r)
	return r
}

// waiting is the task's stop and reports as they wait to be told when a manager starts: each report made by its
// agent (who, kind) a moment before the world was, so that it gathers for as long as one just made.
func (w *scopeWorld) waiting(stop bool, reports ...[2]string) (copies []map[string]any) {
	for i, r := range reports {
		copies = append(copies, w.kept(r[0], r[1], w.born.Add(time.Duration(i-len(reports))*time.Millisecond)).copy())
	}
	all := copies
	if stop {
		all = append(slices.Clone(copies), map[string]any{"Todo": stopTask, "Kind": "idle", "Key": w.work.Format(time.RFC3339Nano), "At": w.born, "Detail": stopReason, "Unfinished": true})
	}
	w.raise(all...)
	return copies
}

// more adds signals to what waits in the store while no manager runs, beside what waits there already.
func (w *scopeWorld) more(signals ...map[string]any) {
	relay := map[string]json.RawMessage{}
	_ = json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay)
	pending := map[string]any{}
	_ = json.Unmarshal(relay["supervise_pending"], &pending)
	for _, g := range signals {
		id := stopTask + "|" + g["Kind"].(string)
		if g["Kind"] == "report" {
			id += ":" + g["Report"].(string)
		}
		pending[id] = g
	}
	relay["supervise_pending"], _ = json.Marshal(pending)
	w.st.seedSetting(relaySettingKey, relay)
}

// first is a manager that does what then says before its first look at anything: what waits is in the store alone.
func (w *scopeWorld) first(then func(svc *assistant.Service)) {
	svc := w.manager()
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	synctest.Wait()
	then(svc)
	cancel()
	<-done
	svc.Close()
}

// writes is the supervisor sending agent a message.
func (w *scopeWorld) writes(svc *assistant.Service, agent string) {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"machine": "server", "session_id": agent, "text": "Go on with the next step."})
	if res := svc.Tool(w.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: rewoundChat, Name: "agent_send", Arguments: raw}); res.IsError {
		w.t.Fatal(toolResultText(res))
	}
	synctest.Wait()
}

// starts is agent's turn starting, heard by the manager.
func (w *scopeWorld) starts(svc *assistant.Service, agent string) {
	w.hub.mu.Lock()
	for i := range w.hub.sessions {
		if s := &w.hub.sessions[i]; s.SessionID == agent {
			s.Status, s.State, s.UpdatedAt = proto.StatusWorking, proto.StateWorking, time.Now().UTC()
		}
	}
	w.hub.mu.Unlock()
	svc.TurnStarted(w.t.Context(), assistant.SessionRef{MachineID: "server", SessionID: agent})
	w.lists(svc, 1)
}

// told is how many of the supervisor's messages have words.
func (w *scopeWorld) told(words string) (count int) {
	for _, s := range w.hub.snapshotSends() {
		if s.SessionID == rewoundChat && strings.Contains(s.Text, words) {
			count++
		}
	}
	return count
}

// wantTold checks every report of the world against who the supervisor wrote to: one of that agent, made before the
// message, was dealt with and is never told; any other is told once. stop says whether the task's stop is told.
func (w *scopeWorld) wantTold(when, wroteTo string, stop int) {
	w.t.Helper()
	for _, r := range w.said {
		want := 1
		if r.agent == wroteTo {
			want = 0
		}
		if got := w.told(r.words); got != want {
			w.t.Errorf("%s: the %s of %s was told %d times, want %d", when, r.kind, r.agent, got, want)
		}
	}
	if got := w.told(stopReason); got != stop {
		w.t.Errorf("%s: the task's stop was told %d times, want %d", when, got, stop)
	}
	if w.t.Failed() {
		w.t.Fatalf("the supervisor got %q", w.sentSince(0))
	}
}

// The supervisor writes to one of a task's two agents while what both said still waits to be told: in this manager's
// hands while it gathers, in the queue of a supervisor that is in a turn, or in the store alone, kept by the manager
// before. What the agent it wrote to said before is dealt with. The other agent's question, its blocked report and
// its stop are told, once, also by the manager that starts afterwards and also when a copy from before is found again.
func TestADirectiveToOneAgentLeavesWhatTheOtherSaid(t *testing.T) {
	for _, c := range []struct {
		name    string
		reports [][2]string // each: who made it, and its kind
		to      string
	}{
		{"the other agent's question and stop", [][2]string{{stopAgent, "question"}}, scopeOther},
		{"the other agent's blocked report and stop", [][2]string{{stopAgent, "blocked"}}, scopeOther},
		{"the agent's own question, blocked report and stop", [][2]string{{stopAgent, "question"}, {stopAgent, "blocked"}}, stopAgent},
		{"the other's question beside its own blocked report and stop", [][2]string{{scopeOther, "question"}, {stopAgent, "blocked"}}, stopAgent},
		{"the other's blocked report and stop beside its own question", [][2]string{{scopeOther, "question"}, {stopAgent, "blocked"}}, scopeOther},
	} {
		for _, place := range []string{"while they gather", "in the queue of the supervisor", "in the store alone"} {
			t.Run(c.name+"/"+place, func(t *testing.T) {
				scopeTest(t, func(t *testing.T, w *scopeWorld) {
					stop := 1 // the stop is stopAgent's: the turn on the ledger is its
					if c.to == stopAgent {
						stop = 0
					}
					copies := w.waiting(true, c.reports...)
					switch place {
					case "while they gather":
						w.life(func(svc *assistant.Service) { w.writes(svc, c.to) })
					case "in the queue of the supervisor":
						w.busy(true)
						w.life(func(svc *assistant.Service) {
							w.passes(svc)
							if queueLenFor(w.st, rewoundChat) == 0 {
								t.Fatalf("nothing waits in the supervisor's queue: %s", w.st.rawSetting(relaySettingKey))
							}
							w.writes(svc, c.to)
						})
						w.busy(false)
					default:
						w.first(func(svc *assistant.Service) { w.writes(svc, c.to) })
					}
					for _, r := range w.said {
						if got := w.told(r.words); got != 0 {
							t.Fatalf("the %s of %s went out before the message did: %q", r.kind, r.agent, w.sentSince(0))
						}
					}
					w.life(func(svc *assistant.Service) { w.passes(svc) })
					w.wantTold("told by the manager started after the message", c.to, stop)
					// A copy from before the message is found again, as a restart or a late write leaves one.
					w.raise(copies...)
					w.life(func(svc *assistant.Service) { w.passes(svc) })
					w.wantTold("a copy from before the message came again", c.to, stop)
				})
			})
		}
	}
}

// The agent the supervisor wrote to starts its turn: that retires what the agent itself said in the turn before, and
// the other agent's question is still told. So it is when the agent starts without a message from the supervisor.
func TestAStartOfOneAgentLeavesTheOthersReport(t *testing.T) {
	for name, wrote := range map[string]bool{"after the supervisor wrote to it": true, "on its own": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()
				w := bareScopeWorld(t)
				w.waiting(false, [2]string{scopeOther, "question"}, [2]string{stopAgent, "blocked"})
				w.life(func(svc *assistant.Service) {
					if wrote {
						w.writes(svc, stopAgent)
					}
					w.starts(svc, stopAgent)
					w.passes(svc)
				})
				w.wantTold("the agent started", stopAgent, 0)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.wantTold("a manager started since", stopAgent, 0)
			})
		})
	}
}

// What a task's only agent said is dealt with by a message to it, as before cutoffs were kept by agent: its report,
// and the task's stop, which carries no session.
func TestADirectiveToATasksOnlyAgentDealsWithTheWholeTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		w := &scopeWorld{stopWorld: newStopWorld(t), born: time.Now().UTC()}
		w.waiting(true, [2]string{stopAgent, "question"})
		w.life(func(svc *assistant.Service) {
			w.writes(svc, stopAgent)
			w.passes(svc)
		})
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.wantTold("the only agent was written to", stopAgent, 0)
		var doc struct {
			Whole   map[string]time.Time `json:"directives"`
			ByAgent map[string]any       `json:"agent_directives"`
		}
		if err := json.Unmarshal(w.st.rawSetting(stopTurns), &doc); err != nil || doc.Whole[stopTask].IsZero() || len(doc.ByAgent) != 0 {
			t.Fatalf("the ledger keeps %+v (%v), want the whole task's cutoff as it was kept before", doc, err)
		}
	})
}

// A ledger written before cutoffs were kept by agent has one cutoff for the whole task, the stop it retired marked as
// told and as handled, without an agent. It is read as that: what is newer than the cutoff and still waits is told, so
// nothing is lost by the upgrade; a copy of what is older stays dealt with, whichever agent said it, so nothing is
// told a second time. A message to one agent afterwards is kept beside the whole task's cutoff.
func TestALedgerFromBeforeCutoffsWereKeptByAgent(t *testing.T) {
	scopeTest(t, func(t *testing.T, w *scopeWorld) {
		cutoff := w.born.Add(-5 * time.Minute)
		var ledger map[string]any
		if err := json.Unmarshal(w.st.rawSetting(stopTurns), &ledger); err != nil {
			t.Fatal(err)
		}
		// As #45537 stored a directive: no agent anywhere.
		key := w.work.Format(time.RFC3339Nano)
		ledger["directives"] = map[string]any{stopTask: cutoff}
		ledger["turn_handled"] = map[string]any{stopTask: map[string]any{"idle_key": key, "idle_at": w.work, "handled_at": cutoff}}
		ledger["turns"].(map[string]any)[stopTask].(map[string]any)["signal"].(map[string]any)["told"] = cutoff
		w.st.seedSetting(stopTurns, ledger)
		older, newer := w.kept(scopeOther, "question", cutoff.Add(-time.Minute)), w.kept(stopAgent, "blocked", cutoff.Add(time.Minute))
		w.raise(newer.copy())
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(newer.words); got != 1 {
			t.Fatalf("a report from after the stored cutoff was told %d times, want once: %q", got, w.sentSince(0))
		}
		w.raise(older.copy(), map[string]any{"Todo": stopTask, "Kind": "idle", "Key": key, "At": cutoff.Add(-time.Minute), "Detail": stopReason, "Unfinished": true})
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(older.words); got != 0 {
			t.Errorf("a report from before the stored cutoff was told %d times by the upgrade", got)
		}
		if got := w.told(stopReason); got != 0 {
			t.Errorf("a stop from before the stored cutoff was told %d times by the upgrade", got)
		}
		if got := w.told(newer.words); got != 1 {
			t.Errorf("the report from after the stored cutoff was told %d times, want once", got)
		}
		w.life(func(svc *assistant.Service) { w.writes(svc, scopeOther) })
		var doc struct {
			Whole   map[string]time.Time `json:"directives"`
			ByAgent map[string][]struct {
				Machine, Session string
				At               time.Time
			} `json:"agent_directives"`
		}
		if err := json.Unmarshal(w.st.rawSetting(stopTurns), &doc); err != nil {
			t.Fatal(err)
		}
		if !doc.Whole[stopTask].Equal(cutoff) {
			t.Errorf("the stored whole-task cutoff is %v, want it as it was (%v)", doc.Whole[stopTask], cutoff)
		}
		if got := doc.ByAgent[stopTask]; len(got) != 1 || got[0].Machine != "server" || got[0].Session != scopeOther || !got[0].At.After(cutoff) {
			t.Errorf("the message to %s is kept as %+v", scopeOther, got)
		}
		if t.Failed() {
			t.Fatalf("the supervisor got %q", w.sentSince(0))
		}
	})
}

// stalledBooks lets the bookkeeping of one answered send take time: the store's first write of the task's supervision
// after the agent's computer took the send runs then, once.
type stalledBooks struct {
	armed atomic.Bool
	then  func()
}

// tookHub is the hub that says when the agent's computer took a message for it.
type tookHub struct {
	assistant.Hub
	agent string
	books *stalledBooks
}

func (h tookHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	raw, err := h.Hub.DeviceCall(ctx, call)
	var to struct {
		SessionID string `json:"session_id"`
	}
	if _ = json.Unmarshal(call.Params, &to); err == nil && call.Method == assistant.DeviceSessionSend && to.SessionID == h.agent {
		h.books.armed.Store(true)
	}
	return raw, err
}

// stalledStore is the store whose write of a task's supervision is where the bookkeeping stalls.
type stalledStore struct {
	keptStore
	books *stalledBooks
}

func (s stalledStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	if s.books.armed.CompareAndSwap(true, false) {
		s.books.then()
	}
	return s.keptStore.PutTodoSupervision(ctx, row)
}

// The agent's computer took the supervisor's message, and the bookkeeping of that send (it waits for locks and writes
// the task's supervision) is still under way when the agent's new turn reports. That report is from after the message:
// it is told, and not taken for something the message dealt with, nor for a late sibling of the stop the message
// retired. The cutoff is the moment the computer took the message, not the moment the bookkeeping was done. The
// store's write is where the bookkeeping is held here, for a millisecond of the test's clock; the report made in that
// millisecond is told by the manager that starts next.
func TestAReportMadeWhileASendIsBookedIsToldAfterTheMessage(t *testing.T) {
	for name, stopped := range map[string]bool{"the agent's stop waits too": true, "only its report waits": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()
				w := bareScopeWorld(t)
				if stopped {
					w = newScopeWorld(t)
				}
				books := &stalledBooks{}
				w.with = func(o assistant.Options) assistant.Options {
					o.Hub = tookHub{o.Hub, stopAgent, books}
					store := o.Store
					o.Store = func() assistant.Store { return stalledStore{store().(keptStore), books} }
					return o
				}
				w.waiting(stopped, [2]string{stopAgent, "blocked"})
				before := w.said[0]
				var during scopeReport
				books.then = func() {
					time.Sleep(time.Millisecond) // sleep-ok: the bookkeeping takes a millisecond of the synctest virtual clock
					during = w.kept(stopAgent, "question", time.Now())
				}
				w.life(func(svc *assistant.Service) { w.writes(svc, stopAgent) })
				if during.words == "" {
					t.Fatal("the bookkeeping of the send never wrote the task's supervision: nothing was held")
				}
				w.more(during.copy())
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				if got := w.told(before.words); got != 0 {
					t.Errorf("the report from before the message was told %d times, want it dealt with", got)
				}
				if got := w.told(stopReason); got != 0 {
					t.Errorf("the stop from before the message was told %d times, want it dealt with", got)
				}
				if got := w.told(during.words); got != 1 {
					t.Errorf("the report made while the send was booked was told %d times, want once", got)
				}
				if t.Failed() {
					t.Fatalf("the supervisor got %q", w.sentSince(0))
				}
			})
		})
	}
}

// A message that told a task's report and its stop together is rewound: both are told once more, in short. Each is
// the other's sibling in what was last accepted for the task's turn, and neither is dropped as a late one for that.
func TestARewoundReportAndStopAreBothToldOnceMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_task": ""})
		w.agent("todo_task", "agent-a", "")
		turn := time.Now().UTC().Add(-time.Minute)
		report := signalOf("todo_task", "report", "blocked")
		report["Machine"], report["Session"], report["Key"], report["At"] = "server", "agent-a", turn.Add(time.Second).Format(time.RFC3339Nano), turn.Add(time.Second)
		stop := signalOf("todo_task", "idle", "")
		stop["Key"], stop["At"] = turn.Format(time.RFC3339Nano), turn.Add(2*time.Second)
		w.raise(report, stop)
		w.live()
		first := len(w.sentSince(0))
		if w.about("todo_task", 0) != 1 {
			t.Fatalf("the report and the stop were not told in one message at first: %q", w.sentSince(0))
		}
		w.rewind(rewoundChat)
		w.live()
		if n := w.about("todo_task", first); n != 1 {
			t.Fatalf("after the rewind the task was told of %d times, want once more: %q", n, w.sentSince(first))
		}
		w.live()
		if n := w.about("todo_task", first); n != 1 {
			t.Fatalf("the task came %d times after the rewind, want once: %q", n, w.sentSince(first))
		}
	})
}
