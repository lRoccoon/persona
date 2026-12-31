package schedule

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const continuedLastError = "API Error: 529 overloaded"

// continuedHost relays conclusions to the main conversation. With retries it has transient_retry on: while pending, the
// hub is about to go on with the turn that failed. With detached, finished background work goes to notifications too.
type continuedHost struct {
	*fallbackHost
	retries, detached bool
	pending           atomic.Bool
}

func newContinuedHost(h *transientTestHost) *continuedHost {
	return &continuedHost{fallbackHost: &fallbackHost{transientTestHost: h, relay: true}}
}

func (h *continuedHost) TransientTriageOn(context.Context) bool             { return h.retries }
func (h *continuedHost) MainBackgroundToNotifications(context.Context) bool { return h.detached }

func (h *continuedHost) WorkEntry([2]string) (db.SessionWork, bool) {
	work := db.SessionWork{Work: proto.WorkState{On: proto.WaitTransient}}
	if h.pending.Load() {
		at := time.Now().Add(time.Minute)
		work.WakeAt = &at
	}
	return work, h.retries
}

// checkRelay wants the run's answer in the main conversation once, and nothing of an error before it.
func (h *continuedHost) checkRelay(t *testing.T) {
	t.Helper()
	_, _, kept, _ := h.snapshot()
	if len(kept) != 1 || kept[0].to != "main-chat" || !strings.Contains(kept[0].text, overtakenAnswer) || strings.Contains(kept[0].text, "API Error") {
		t.Errorf("relayed %+v, want this run's answer once", kept)
	}
}

// continuedAttempt is the turn the hub's own "Continue" starts, as the session's computer echoes it.
func continuedAttempt(seq int, start time.Time, reply string) []proto.Item {
	items := overtakenTurnItems(seq, &proto.MessageSource{Kind: proto.SourceAutoContinue}, "Continue", reply, start, start.Add(20*time.Second))
	items[0].ClientMsgID = "model-retry:chat-once:1:1"
	return items
}

func continuedFailed(text string) func(*proto.Session) {
	return func(s *proto.Session) {
		overtakenIdle(s)
		s.TurnError, s.TurnErrorKind = text, proto.TurnErrorTransient
	}
}

func continuedWorking(s *proto.Session) {
	s.Status, s.State, s.TurnError, s.TurnErrorKind = proto.StatusWorking, proto.StateWorking, "", ""
}

// continuedPlay is a one-off whose own turn ends on a model error, which the hub then goes on with by itself.
type continuedPlay struct {
	replies []string      // of the run's own turn and each continuation; "" for one that a later input cuts short
	last    time.Duration // how long the last attempt takes; 0: 20 s
	next    bool          // a supervision message starts as the last attempt ends, before two idle polls see the gap
	due     bool          // the last attempt failed too, and the hub's next Continue is still due when the watch ends
	settled func(*overtakenStage, *continuedHost, *Component)
}

func (r continuedPlay) follow(t *testing.T, whole bool) (res overtakenResult, host *continuedHost) {
	t.Helper()
	var stage *overtakenStage
	res = overtakenWatch{whole: whole,
		wrap: func(h *transientTestHost) Host {
			host = newContinuedHost(h)
			host.retries = true
			return host
		},
		settled: func(c *Component, _ ScheduleRun, _ Task) {
			if r.settled != nil {
				r.settled(stage, host, c)
			}
		},
		play: func(s *overtakenStage) {
			stage = s
			now, seq := s.start, 1
			for i, reply := range r.replies {
				turn := continuedAttempt(seq, now, reply)
				if i == 0 {
					turn = overtakenOwnTurn(now, reply)
				}
				last := i == len(r.replies)-1
				length := 20 * time.Second
				if last && r.last > 0 {
					length = r.last
				}
				s.show(continuedWorking, turn[0])
				advance(length)
				now, seq = now.Add(length), seq+2
				for j := range turn[1:] {
					turn[j+1].TS = now
				}
				if reply == "" {
					turn = turn[:1]
				}
				after := overtakenIdle
				if turnAPIError(turn) != "" {
					after = continuedFailed(reply)
				}
				host.pending.Store(!last || r.due)
				if last && r.next {
					after = continuedWorking
				}
				s.show(after, turn[1:]...)
				if !last {
					// The hub waits out its backoff, then sends its Continue.
					advance(10 * time.Second)
					now = now.Add(10 * time.Second)
					host.pending.Store(false)
				}
			}
			if r.next {
				later := overtakenSupervision(seq, now, "Noted.")
				s.show(continuedWorking, later[0])
				advance(5 * time.Second)
				s.show(overtakenIdle, later[1:]...)
			}
		}}.follow(t)
	return res, host
}

// The whole sequence: the run's own turn ends on a model error, the hub goes on with it, once or more, and a later input
// can follow at once. An error the hub is still recovering from is not the run's outcome; its last attempt's end is.
func TestOneOffRunContinuedAfterAModelError(t *testing.T) {
	unknown := i18n.T(i18n.Default, "assistant-schedule.watch_unknown")
	for _, tc := range []struct {
		name string
		run  continuedPlay
		want assistantwire.ScheduleRunPhase
		err  string
	}{
		{"recovers", continuedPlay{replies: []string{overtakenError, overtakenAnswer}}, assistantwire.ScheduleSucceeded, ""},
		{"recovers, then supervision", continuedPlay{replies: []string{overtakenError, overtakenAnswer}, next: true}, assistantwire.ScheduleSucceeded, ""},
		{"recovers the second time, then supervision",
			continuedPlay{replies: []string{overtakenError, continuedLastError, overtakenAnswer}, next: true}, assistantwire.ScheduleSucceeded, ""},
		{"recovers after the first deadline",
			continuedPlay{replies: []string{overtakenError, overtakenAnswer}, last: 40 * time.Minute}, assistantwire.ScheduleSucceeded, ""},
		{"gives up", continuedPlay{replies: []string{overtakenError, continuedLastError}}, assistantwire.ScheduleFailed, continuedLastError},
		{"gives up, then supervision", continuedPlay{replies: []string{overtakenError, continuedLastError}, next: true}, assistantwire.ScheduleFailed, continuedLastError},
		{"cut short by supervision", continuedPlay{replies: []string{overtakenError, ""}, next: true}, assistantwire.ScheduleUnconfirmed, unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachTimestampPrecision(t, func(t *testing.T, whole bool) {
				res, host := tc.run.follow(t, whole)
				if tc.want == assistantwire.ScheduleSucceeded {
					res.check(t, tc.want, RunOK, 0)
					host.checkRelay(t)
				} else {
					res.check(t, tc.want, RunFailed, 1)
				}
				if res.run.Error != tc.err {
					t.Errorf("error %q, want %q", res.run.Error, tc.err)
				}
			})
		})
	}
}

// The hub's backoff can outlast the watch. The error it is still recovering from does not fail the run then either: the
// run is unknown until the next Continue finishes it, and that corrects the record without telling the owner again.
func TestOneOffRunContinuedPastItsWatch(t *testing.T) {
	eachTimestampPrecision(t, func(t *testing.T, whole bool) {
		var late ScheduleRun
		var told int
		res, _ := continuedPlay{replies: []string{overtakenError, continuedLastError}, due: true,
			settled: func(s *overtakenStage, host *continuedHost, c *Component) {
				turn := continuedAttempt(5, time.Now().Truncate(time.Second), overtakenAnswer)
				host.pending.Store(false)
				s.show(continuedWorking, turn[0])
				s.show(overtakenIdle, turn[1:]...)
				c.ReconcileRun(context.Background(), "mac", "chat-once")
				late, told = c.sched.Runs[0], len(host.pushList())
			}}.follow(t, whole)
		res.check(t, assistantwire.ScheduleUnconfirmed, RunFailed, 1)
		if late.Phase != assistantwire.ScheduleSucceeded || late.Status != RunOK || told != 1 {
			t.Errorf("after the last Continue: %s/%s %q, %d pushes", late.Phase, late.Status, late.Error, told)
		}
	})
}

// Whether the relay may quote the answer depends on the run's own turn, which history holds and nothing can change any
// more, not on the session row, which by now is the later turn's.
func TestOneOffRunOvertakenRelaysItsAnswerWhateverTheLaterTurnDoes(t *testing.T) {
	for name, after := range map[string]func(*proto.Session){
		"idle":       overtakenIdle,
		"still busy": nil,
		"failed":     continuedFailed(continuedLastError),
		"stopped":    func(s *proto.Session) { s.Status, s.State = proto.StatusInterrupted, proto.StateIdle },
		"asks":       func(s *proto.Session) { overtakenIdle(s); s.AwaitsReply = true },
	} {
		t.Run(name, func(t *testing.T) {
			var host *continuedHost
			res := overtakenWatch{whole: true, after: after,
				wrap: func(h *transientTestHost) Host {
					host = newContinuedHost(h)
					host.detached = true
					return host
				},
				own:   func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) },
				later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") },
			}.follow(t)
			res.check(t, assistantwire.ScheduleSucceeded, RunOK, 0)
			host.checkRelay(t)
		})
	}
}

// stoppingHost is a manager that shuts down while the watch reads the conversation's history.
type stoppingHost struct {
	*transientTestHost
	ctx  context.Context
	stop context.CancelFunc
}

func (h stoppingHost) RunCtx() context.Context { return h.ctx }

func (h stoppingHost) Call(ctx context.Context, machine, method string, params, out any) error {
	if args, _ := params.(map[string]any); method == assistantwire.DeviceSessionItems && args["turns"] == TaskStateTurns {
		h.stop()
		return h.ctx.Err()
	}
	return h.transientTestHost.Call(ctx, machine, method, params, out)
}

// A read the shutdown cut short says nothing about the run. The next manager goes on with the watch.
func TestOneOffRunOvertakenDuringShutdownStaysWatched(t *testing.T) {
	for name, after := range map[string]func(*proto.Session){"idle": overtakenIdle, "at the deadline": nil} {
		t.Run(name, func(t *testing.T) {
			res := overtakenWatch{after: after,
				wrap: func(h *transientTestHost) Host {
					ctx, stop := context.WithCancel(h.RunCtx())
					return stoppingHost{h, ctx, stop}
				},
				own:   func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) },
				later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") },
			}.follow(t)
			if !res.run.Phase.Unresolved() || res.run.Phase == assistantwire.ScheduleUnconfirmed || len(res.pushes) != 0 {
				t.Errorf("recorded %s %q with %d pushes, want the run still watched", res.run.Phase, res.run.Error, len(res.pushes))
			}
		})
	}
}

// An overtaken run owes the same source reports as one that is still the latest turn.
func TestOneOffRunOvertakenStillOwesItsQuestionChecks(t *testing.T) {
	for _, tc := range []struct {
		name            string
		complete, known bool
		want            assistantwire.ScheduleRunPhase
		status          string
		pushes          int
	}{
		{"reported", true, true, assistantwire.ScheduleSucceeded, RunOK, 0},
		{"missing", false, true, assistantwire.ScheduleFailed, RunFailed, 1},
		{"unreadable", false, false, assistantwire.ScheduleUnconfirmed, RunOK, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := overtakenWatch{after: overtakenIdle,
				prepare: func(c *Component, run *ScheduleRun) {
					run.QuestionChecks = checkBatch{"todo_ask_pending"}
					c.sourceChecks.confirmed = func(context.Context, ScheduleRun) (bool, bool) { return tc.complete, tc.known }
				},
				own:   func(start time.Time) []proto.Item { return overtakenOwnTurn(start, overtakenAnswer) },
				later: func(start time.Time) []proto.Item { return overtakenSupervision(3, start, "Noted.") },
			}.follow(t)
			res.check(t, tc.want, tc.status, tc.pushes)
			if missing := tc.want == assistantwire.ScheduleFailed; res.run.ToolRecovery.ChecksMissing != missing {
				t.Errorf("ChecksMissing = %v, want %v", res.run.ToolRecovery.ChecksMissing, missing)
			}
		})
	}
}

// The hub's Continue is told by its source. An echo can lose the structured one and keep the block in the text, or, from
// an older computer, only the manager's delivery ID. Anything else after the error is a later input.
func TestReceiptTurnFollowsOnlyTheHubsContinue(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	run := ScheduleRun{ID: overtakenRunID, RefID: "fu_once", At: at, Of: at, MachineID: "mac", SessionID: "chat-once"}
	source := &proto.MessageSource{Kind: proto.SourceAutoContinue}
	block := prompts.MessageSourceText("Continue", source)
	for _, tc := range []struct {
		name   string
		change func(*proto.Item)
		want   string
	}{
		{"structured source", func(*proto.Item) {}, overtakenAnswer},
		{"source in the text", func(it *proto.Item) { it.Source, it.ClientMsgID, it.Text = nil, "", block }, overtakenAnswer},
		{"source in the text beside a retry ID", func(it *proto.Item) { it.Source, it.Text = nil, block }, overtakenAnswer},
		{"source in the text beside another ID", func(it *proto.Item) {
			it.Source, it.ClientMsgID, it.Text = nil, "limit-fallback:batch", block
		}, overtakenAnswer},
		{"retry ID only", func(it *proto.Item) { it.Source = nil }, overtakenAnswer},
		{"retry ID in a later segment", func(it *proto.Item) {
			it.Source, it.ClientMsgID = nil, proto.SegmentOnceIDPrefix+it.ClientMsgID
		}, overtakenAnswer},
		{"the owner's own Continue", func(it *proto.Item) { it.Source, it.ClientMsgID = nil, "manual" }, overtakenError},
		{"the owner quoting the block", func(it *proto.Item) {
			it.Source, it.ClientMsgID, it.Text = nil, "manual", prompts.ProtectUserMessage(block)
		}, overtakenError},
		{"supervision", func(it *proto.Item) { it.Source = &proto.MessageSource{Kind: proto.SourceSupervision} }, overtakenError},
		{"another scheduled run", func(it *proto.Item) {
			it.Source, it.ClientMsgID = &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: "run_other"}, ""
		}, overtakenError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := continuedAttempt(3, at.Add(time.Minute), overtakenAnswer)
			tc.change(&next[0])
			items := slices.Concat(overtakenOwnTurn(at, overtakenError), next, overtakenSupervision(5, at.Add(2*time.Minute), "Noted."))
			turn, current := receiptTurn(items, run)
			if len(turn) == 0 || current || turnReply(turn) != tc.want {
				t.Fatalf("the run ended on %q (current=%v), want %q", turnReply(turn), current, tc.want)
			}
			if runInput(turn) != run.ID {
				t.Error("the turn no longer opens with the run's own prompt alone")
			}
		})
	}
}

// turnReply is the last thing the agent said in turn.
func turnReply(turn []proto.Item) string {
	for _, it := range slices.Backward(turn) {
		if it.Role == "assistant" && it.Kind == proto.KindText {
			return it.Text
		}
	}
	return ""
}

// A continuation proves the run only with a finished reply of its own, and never past the owner's stop.
func TestReceiptTurnNeedsTheContinuationToFinish(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	run := ScheduleRun{ID: overtakenRunID, RefID: "fu_once", At: at, Of: at, MachineID: "mac", SessionID: "chat-once"}
	for _, tc := range []struct {
		name string
		own  func([]proto.Item) []proto.Item
		next func([]proto.Item) []proto.Item
	}{
		{"no reply yet", nil, func(items []proto.Item) []proto.Item { return items[:1] }},
		{"reply without its end", nil, func(items []proto.Item) []proto.Item { return items[:2] }},
		{"an end that names the run's first input", nil, func(items []proto.Item) []proto.Item {
			items[2].TurnDuration.UserItemID = "1@a#0"
			return items
		}},
		{"stopped", nil, func(items []proto.Item) []proto.Item {
			return slices.Insert(items, 1, proto.Item{ID: "stop", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
		}},
		{"stopped before it", func(items []proto.Item) []proto.Item {
			return slices.Insert(items, 1, proto.Item{ID: "stop", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own, next := overtakenOwnTurn(at, overtakenError), continuedAttempt(3, at.Add(time.Minute), overtakenAnswer)
			if tc.own != nil {
				own = tc.own(own)
			}
			if tc.next != nil {
				next = tc.next(next)
			}
			later := overtakenSupervision(5, at.Add(2*time.Minute), "Noted.")
			for _, items := range [][]proto.Item{slices.Concat(own, next), slices.Concat(own, next, later)} {
				if turn, _ := receiptTurn(items, run); len(turn) != 0 {
					t.Errorf("proved by %+v", turn)
				}
			}
		})
	}
}

// The checks after the watch is gone read the same history: a turn end and a reconnect must not fail the run on an error
// the hub is recovering from, and pick up the attempt that finished it. None of it is told or sent again.
func TestUnconfirmedRunFollowsTheHubsContinue(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	own := overtakenOwnTurn(at, overtakenError)
	recovered := continuedAttempt(3, at.Add(time.Minute), overtakenAnswer)
	failed := continuedAttempt(3, at.Add(time.Minute), continuedLastError)
	later := overtakenSupervision(5, at.Add(2*time.Minute), "Noted.")
	for _, tc := range []struct {
		name    string
		items   []proto.Item
		row     func(*proto.Session)
		pending bool
		want    assistantwire.ScheduleRunPhase
	}{
		{"the first error, a Continue due", own, continuedFailed(overtakenError), true, assistantwire.ScheduleUnconfirmed},
		{"continuing", slices.Concat(own, recovered[:1]), continuedWorking, false, assistantwire.ScheduleUnconfirmed},
		{"another error, a Continue due", slices.Concat(own, failed), continuedFailed(continuedLastError), true, assistantwire.ScheduleUnconfirmed},
		{"recovered", slices.Concat(own, recovered), overtakenIdle, false, assistantwire.ScheduleSucceeded},
		{"recovered, then supervision", slices.Concat(own, recovered, later), overtakenIdle, false, assistantwire.ScheduleSucceeded},
		{"gave up", slices.Concat(own, failed), continuedFailed(continuedLastError), false, assistantwire.ScheduleFailed},
		{"gave up, then supervision", slices.Concat(own, failed, later), overtakenIdle, false, assistantwire.ScheduleFailed},
	} {
		for name, reconcile := range map[string]func(*Component, context.Context){
			"turn end":  func(c *Component, ctx context.Context) { c.ReconcileRun(ctx, "mac", "chat-once") },
			"reconnect": func(c *Component, ctx context.Context) { c.ReconcileMachineRuns(ctx, "mac") },
		} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				session := proto.Session{MachineID: "mac", SessionID: "chat-once", Assistant: true, Agent: "antigravity"}
				tc.row(&session)
				_, h, _ := newTransientHarness(t, "fu_once", t.Context(), session)
				host := newContinuedHost(h)
				host.retries = true
				host.pending.Store(tc.pending)
				c := NewWithFeatures(host, nil, nil, h.PushRoutine, fakeWaits{}.wired())
				c.sched.Loaded = true
				c.sched.Runs = []ScheduleRun{{ID: overtakenRunID, Kind: "followup", RefID: "fu_once", At: at, Of: at, MachineID: "mac",
					SessionID: "chat-once", Phase: assistantwire.ScheduleUnconfirmed, Status: RunFailed, Error: "unconfirmed"}}
				h.setItems(tc.items...)
				reconcile(c, t.Context())
				if got := c.sched.Runs[0]; got.Phase != tc.want {
					t.Errorf("recorded %s %q, want %s", got.Phase, got.Error, tc.want)
				}
				if sends, _ := h.sendRecords(); len(sends) != 0 || len(h.pushList()) != 0 {
					t.Error("reconciling sent or told something")
				}
			})
		}
	}
}
