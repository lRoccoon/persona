//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type fastSettleFixture struct {
	s    *Service
	f    *fakeHub
	todo Todo
	sid  string
}

// newFastSettleFixture builds a storeless supervised task fixture inside a synctest bubble with
// DoneDelayMS configured to delay and clean teardown of all in-bubble timers and workers.
func newFastSettleFixture(t *testing.T, delay time.Duration) *fastSettleFixture {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.ownModels = true
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	f.judge = `{"verdict":"done","reason":"verified"}`
	f.mu.Lock()
	f.hello.DoneDelayMS = delay.Milliseconds()
	f.hello.Notify = assistantwire.NotifyTimings{DoneDelayMS: delay.Milliseconds(), LongTurnMS: 60_000}
	f.hello.Assistant.MachineID = "server"
	f.known["conv1"] = true
	f.mu.Unlock()

	s := newStorelessService(t, f)
	t.Cleanup(func() {
		s.stopQuietTimers()
		s.supervise.mu.Lock()
		if s.supervise.timer != nil {
			s.supervise.timer.Stop()
			s.supervise.timer = nil
		}
		s.supervise.mu.Unlock()
		s.supervise.lines.Wait()
		s.fleet.mu.Lock()
		s.fleet.completionStopped = true
		for tm := range s.fleet.completionTimers {
			if tm.Stop() {
				delete(s.fleet.completionTimers, tm)
				s.fleet.completionRuns.Done()
			}
		}
		s.fleet.mu.Unlock()
		s.fleet.completionRuns.Wait()
		if q := s.fleet.q.ch; q != nil {
			close(q)
		}
	})
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	superviseTimed(t, s, superviseTimings{gather: 50 * time.Millisecond, every: time.Hour, urgent: 50 * time.Millisecond})
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title":          "Fix login crash",
		"prompt":         "Fix the crash and report done",
		"machine":        "box",
		"cwd":            "/code/app",
		"readonly":       true,
		"why":            "repo lives on box",
		"done_when":      []string{"PR merged"},
		"expect_minutes": 30,
	}}})
	if _, err := s.toolTaskPlan(context.Background(), "conv1", raw); err != nil {
		t.Fatalf("toolTaskPlan: %v", err)
	}
	synctest.Wait()
	todo := onlyTodo(s)
	if len(todo.Agents) != 1 || todo.Supervision == nil {
		t.Fatalf("unexpected supervised todo: %+v supervision=%+v", todo, todo.Supervision)
	}
	return &fastSettleFixture{s: s, f: f, todo: todo, sid: todo.Agents[0].SessionID}
}

func (fx *fastSettleFixture) receipts() int {
	return strings.Count(feedKinds(fx.s, "conv1"), "receipt")
}

func (fx *fastSettleFixture) startWorking(t *testing.T, rev int64) {
	t.Helper()
	ctx := context.Background()
	working := proto.Session{
		SessionID: fx.sid, MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusWorking, State: proto.StateWorking, Rev: rev, UpdatedAt: time.Now(),
	}
	fx.f.setSessions("box", working)
	fx.s.taskWorking(ctx, "box", fx.sid, startRow{Rev: rev, At: working.UpdatedAt})
	synctest.Wait()
}

func (fx *fastSettleFixture) reportDone(t *testing.T, text string) {
	t.Helper()
	args, _ := json.Marshal(map[string]any{
		"kind":     "done",
		"text":     text,
		"evidence": []string{"PR merged: https://github.com/o/r/pull/42"},
	})
	if res := fx.s.agentTool(context.Background(), "box", fx.sid, "report_to_supervisor", args); res.IsError {
		t.Fatalf("report_to_supervisor(done): %+v", res)
	}
}

func (fx *fastSettleFixture) finishRow(rev int64, reply string) proto.Session {
	fx.f.setItems(turnPage("turn-1", reply, true)...)
	return proto.Session{
		SessionID: fx.sid, MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusDone, State: proto.StateUnread, Rev: rev, LastText: reply, UpdatedAt: time.Now(),
	}
}

// Explicit report_to_supervisor(done) shortens only task turn settlement to fastDoneSettleDelay,
// merges the held done report with the turn stop into one supervision wake, leaves fleet_push
// user notifications at the full DoneDelayMS, and leaves ordinary turns waiting the full DoneDelayMS.
func TestFastDoneReportSettlesBeforeDoneDelay(t *testing.T) {
	const delay = time.Minute

	t.Run("explicit done report mid-turn settles at fastDoneSettleDelay without duplicate wakes or early user push", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			fx.s.noReportHold = false

			// Start turn through fleet so notifyFinished tracks the long turn too.
			working := proto.Session{
				SessionID: fx.sid, MachineID: "box", Cwd: "/code/app", Agent: "claude",
				Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: time.Now(),
			}
			fx.f.setSessions("box", working)
			fx.s.setSessions("box", []proto.Session{working})
			synctest.Wait()

			// Exceed LongTurnMS so notifyFinished will emit a user push once DoneDelayMS elapses.
			elapse(65 * time.Second)
			fx.reportDone(t, "Fixed and merged")
			synctest.Wait()

			// Report is held mid-turn until the turn settles.
			if got := len(assistantSendsTo(fx.f, "conv1")); got != 0 {
				t.Fatalf("done report woke supervisor before turn end: %d sends", got)
			}

			doneRow := fx.finishRow(2, "Fixed and PR merged")
			fx.f.setSessions("box", doneRow)
			fx.s.setSessions("box", []proto.Session{doneRow})
			synctest.Wait()

			elapse(fastDoneSettleDelay - time.Millisecond)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("settled before fastDoneSettleDelay: %d receipts", n)
			}

			elapse(time.Millisecond)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("receipts at fastDoneSettleDelay = %d, want 1", n)
			}
			// Allow the short supervise gather timer to flush once.
			elapse(100 * time.Millisecond)
			sends := assistantSendsTo(fx.f, "conv1")
			if len(sends) != 1 {
				t.Fatalf("supervisor wakes after fast settle = %d, want 1 (merged report + turn stop)", len(sends))
			}
			if msg, _ := lastSendTo(fx.f, "conv1")["text"].(string); !strings.Contains(msg, fx.todo.ID) || !strings.Contains(msg, "Fixed and merged") || !strings.Contains(msg, "+report") {
				t.Fatalf("merged supervision message missing task/report details:\n%s", msg)
			}

			// Passing the full 60s DoneDelayMS produces zero duplicate receipts or supervisor wakes.
			elapse(delay)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("receipts after full DoneDelayMS = %d, want 1", n)
			}
			if sends := len(assistantSendsTo(fx.f, "conv1")); sends != 1 {
				t.Fatalf("supervisor wakes after full DoneDelayMS = %d, want 1", sends)
			}
		})
	})

	t.Run("fleet_push user done notification keeps full DoneDelayMS after explicit done report", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			t.Cleanup(func() {
				ft.s.stopReceiptRechecks()
				ft.s.supervise.mu.Lock()
				if ft.s.supervise.timer != nil {
					ft.s.supervise.timer.Stop()
					ft.s.supervise.timer = nil
				}
				ft.s.supervise.mu.Unlock()
				ft.s.supervise.lines.Wait()
				if q := ft.s.fleet.q.ch; q != nil {
					close(q)
				}
			})
			ft.f.mu.Lock()
			ft.f.hello.DoneDelayMS = delay.Milliseconds()
			ft.f.hello.Notify = assistantwire.NotifyTimings{DoneDelayMS: delay.Milliseconds(), LongTurnMS: 60_000}
			ft.f.mu.Unlock()
			ctx := context.Background()
			todo, err := ft.s.newTodo(ctx, "Fix crash", "fix it", "conv1", "", false)
			if err != nil {
				t.Fatalf("newTodo: %v", err)
			}
			ft.s.superviseTodo(ctx, todo.ID, "conv1", []string{"PR merged"}, 30)
			if err := ft.s.linkTodoAgent(ctx, todo.ID, "mac", "s1", "Fix crash", "/code/app", "claude"); err != nil {
				t.Fatalf("linkTodoAgent: %v", err)
			}
			// Run a supervised task agent (s1) and an ordinary agent session (s2) side by side:
			// s1 fast-settles its task at fastDoneSettleDelay while fleet_push keeps full DoneDelayMS
			// for both completion timers (s2 emits NotifyDone only at 60s; s1 timer also stays armed until 60s).
			work1 := proto.Session{SessionID: "s1", MachineID: "mac", Title: "Fix crash", Agent: "claude", Status: proto.StatusWorking, UpdatedAt: time.Now()}
			work2 := proto.Session{SessionID: "s2", MachineID: "mac", Title: "Ad-hoc work", Agent: "claude", Status: proto.StatusWorking, UpdatedAt: time.Now()}
			ft.sessions("mac", work1, work2)
			synctest.Wait()

			elapse(65 * time.Second)
			args, _ := json.Marshal(map[string]any{"kind": "done", "text": "Fixed and merged"})
			if res := ft.s.agentTool(ctx, "mac", "s1", "report_to_supervisor", args); res.IsError {
				t.Fatalf("report_to_supervisor(done): %+v", res)
			}
			synctest.Wait()

			done1, done2 := work1, work2
			done1.Status, done1.LastText, done1.UpdatedAt = proto.StatusDone, "Fixed and merged", time.Now()
			done2.Status, done2.LastText, done2.UpdatedAt = proto.StatusDone, "Ad-hoc done", time.Now()
			ft.sessions("mac", done1, done2)
			synctest.Wait()

			donePushes := func(sid string) int {
				ft.f.mu.Lock()
				defer ft.f.mu.Unlock()
				n := 0
				for _, p := range ft.f.pushes {
					if p.Kind == assistantwire.NotifyDone && p.SessionID == sid {
						n++
					}
				}
				return n
			}
			pendingCompletionTimers := func() int {
				ft.s.fleet.mu.Lock()
				defer ft.s.fleet.mu.Unlock()
				return len(ft.s.fleet.completionTimers)
			}

			armedCompletionTimers := pendingCompletionTimers()
			if armedCompletionTimers < 2 {
				t.Fatalf("expected fleet_push completion timers for both sessions, got %d", armedCompletionTimers)
			}

			elapse(fastDoneSettleDelay)
			if n := strings.Count(feedKinds(ft.s, "conv1"), "receipt"); n != 1 {
				t.Fatalf("task did not fast-settle at %s: receipts = %d, want 1", fastDoneSettleDelay, n)
			}
			if n := pendingCompletionTimers(); n != armedCompletionTimers {
				t.Fatalf("fleet_push completion timers changed early at %s: got %d, want %d", fastDoneSettleDelay, n, armedCompletionTimers)
			}
			if n := donePushes("s2"); n != 0 {
				t.Fatalf("fleet_push NotifyDone fired early at %s: %d", fastDoneSettleDelay, n)
			}
			elapse(delay - fastDoneSettleDelay - time.Millisecond)
			if n := donePushes("s2"); n != 0 {
				t.Fatalf("fleet_push NotifyDone fired before DoneDelayMS: %d", n)
			}
			elapse(time.Millisecond)
			if n := donePushes("s2"); n != 1 {
				t.Fatalf("fleet_push NotifyDone at DoneDelayMS = %d, want 1", n)
			}
		})
	})

	t.Run("ordinary turn without done report still waits full settleDelay", func(t *testing.T) {
		for _, kind := range []string{"", "progress"} {
			name := "no report"
			if kind != "" {
				name = "progress report"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					fx := newFastSettleFixture(t, delay)
					ctx := context.Background()
					fx.startWorking(t, 1)
					if kind != "" {
						args, _ := json.Marshal(map[string]any{"kind": kind, "text": "halfway through"})
						if res := fx.s.agentTool(ctx, "box", fx.sid, "report_to_supervisor", args); res.IsError {
							t.Fatalf("report(%s): %+v", kind, res)
						}
					}
					doneRow := fx.finishRow(2, "All done")
					fx.f.setSessions("box", doneRow)
					fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
					synctest.Wait()

					elapse(fastDoneSettleDelay)
					if n := fx.receipts(); n != 0 {
						t.Fatalf("ordinary turn (%s) settled early at %s: %d receipts", name, fastDoneSettleDelay, n)
					}
					elapse(delay - fastDoneSettleDelay - time.Millisecond)
					if n := fx.receipts(); n != 0 {
						t.Fatalf("ordinary turn (%s) settled before DoneDelayMS: %d receipts", name, n)
					}
					elapse(time.Millisecond)
					if n := fx.receipts(); n != 1 {
						t.Fatalf("ordinary turn (%s) receipts at DoneDelayMS = %d, want 1", name, n)
					}
				})
			})
		}
	})
}

// When TurnEnded fires first (arming the full 60s timer) and report_to_supervisor(done) arrives inside
// the window, the pending timer is atomically shortened to endedAt + fastDoneSettleDelay (or immediate
// once fastDoneSettleDelay has already elapsed), with zero duplicate settlement at 60s. Without a
// pending TurnEnded timer, report_to_supervisor(done) never triggers settlement on its own.
func TestFastDoneReportAcceleratesPendingTurnEndedTimer(t *testing.T) {
	const delay = time.Minute

	t.Run("done report arrives before fastDoneSettleDelay elapses", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			fx.startWorking(t, 1)

			doneRow := fx.finishRow(2, "Finished")
			fx.f.setSessions("box", doneRow)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			const beforeReport = 500 * time.Millisecond
			elapse(beforeReport)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("unexpected early receipt before report: %d", n)
			}

			fx.reportDone(t, "Completed right after TurnEnded")
			synctest.Wait()

			remaining := fastDoneSettleDelay - beforeReport
			elapse(remaining - time.Millisecond)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("settled before endedAt + fastDoneSettleDelay: %d", n)
			}
			elapse(time.Millisecond)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("receipts at endedAt + fastDoneSettleDelay = %d, want 1", n)
			}
			// Original 60s timer must not fire a second time.
			elapse(delay)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("receipts after full DoneDelayMS = %d, want 1", n)
			}
		})
	})

	t.Run("done report arrives after fastDoneSettleDelay already elapsed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			fx.startWorking(t, 1)

			doneRow := fx.finishRow(2, "Finished")
			fx.f.setSessions("box", doneRow)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			elapse(5 * time.Second)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("settled before done report arrived: %d", n)
			}

			fx.reportDone(t, "Late done report")
			synctest.Wait()
			if n := fx.receipts(); n != 1 {
				t.Fatalf("late done report did not settle immediately: receipts = %d, want 1", n)
			}
			elapse(delay)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("duplicate receipt after full DoneDelayMS: %d", n)
			}
		})
	})

	t.Run("done report without pending TurnEnded timer does not start settlement", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			fx.startWorking(t, 1)
			doneRow := fx.finishRow(2, "Finished")
			fx.f.setSessions("box", doneRow)

			fx.reportDone(t, "Report with no TurnEnded")
			elapse(delay + time.Second)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("done report without pending TurnEnded produced %d receipts, want 0", n)
			}
		})
	})
}

// taskTurnEndedOutcome also honors taskSettleDelay: short wait with a valid done report, full wait otherwise.
func TestFastDoneReportTaskTurnEndedOutcome(t *testing.T) {
	const delay = time.Minute

	for _, withDone := range []bool{true, false} {
		name := "without done report"
		if withDone {
			name = "with valid done report"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := newFastSettleFixture(t, delay)
				ctx := context.Background()
				fx.startWorking(t, 1)
				if withDone {
					fx.reportDone(t, "Done via outcome path")
				}
				doneRow := fx.finishRow(2, "Done")
				fx.f.setSessions("box", doneRow)

				resCh := make(chan turnSettle, 1)
				go func() {
					res, _ := fx.s.taskTurnEndedOutcome(ctx, "box", fx.sid)
					resCh <- res
				}()
				synctest.Wait()

				elapse(fastDoneSettleDelay - time.Millisecond)
				select {
				case got := <-resCh:
					t.Fatalf("returned early before fastDoneSettleDelay: %v", got)
				default:
				}

				elapse(time.Millisecond)
				if withDone {
					select {
					case got := <-resCh:
						if got != settleTaken {
							t.Fatalf("outcome = %v, want settleTaken", got)
						}
					default:
						t.Fatal("with valid done report: taskTurnEndedOutcome did not complete at fastDoneSettleDelay")
					}
					return
				}
				select {
				case got := <-resCh:
					t.Fatalf("without done report: completed early at fastDoneSettleDelay: %v", got)
				default:
				}
				elapse(delay - fastDoneSettleDelay - time.Millisecond)
				select {
				case got := <-resCh:
					t.Fatalf("without done report: completed before DoneDelayMS: %v", got)
				default:
				}
				elapse(time.Millisecond)
				select {
				case got := <-resCh:
					if got != settleTaken {
						t.Fatalf("outcome = %v, want settleTaken", got)
					}
				default:
					t.Fatal("without done report: taskTurnEndedOutcome did not complete at DoneDelayMS")
				}
			})
		})
	}
}

// Fail-closed guards: active background shells, subagents, workflows, unexpired monitors, queued or
// undelivered input, pending interactions, starting/working state, structured waiting phase, and
// multi-agent active siblings must all prevent fast settlement.
func TestFastDoneReportGuardsBlockPrematureSettle(t *testing.T) {
	const delay = time.Minute

	cases := []struct {
		name           string
		mutateRow      func(now time.Time, row *proto.Session)
		expectAtFull   int // expected receipts once full DoneDelayMS elapses
		structuredWait bool
		addBusySibling bool
	}{
		{
			name: "running background shell",
			mutateRow: func(now time.Time, row *proto.Session) {
				row.State = proto.StateWorking
				row.BackgroundWorking = true
				row.Background = []proto.BackgroundTask{{ID: "b1", Kind: proto.BackgroundTaskKindShell, Command: "go test ./...", StartedAt: now.Add(-time.Second)}}
			},
			expectAtFull: 0,
		},
		{
			name: "running subagent",
			mutateRow: func(now time.Time, row *proto.Session) {
				row.State = proto.StateWorking
				row.BackgroundWorking = true
				row.Subagents = []proto.Subagent{{ID: "sub-1", Running: true, StartedAt: now.Add(-time.Second)}}
			},
			expectAtFull: 0,
		},
		{
			name: "running background agent task",
			mutateRow: func(now time.Time, row *proto.Session) {
				row.State = proto.StateWorking
				row.BackgroundWorking = true
				row.Background = []proto.BackgroundTask{{ID: "a1", Kind: proto.BackgroundTaskKindAgent, StartedAt: now.Add(-time.Second)}}
			},
			expectAtFull: 0,
		},
		{
			name: "running workflow",
			mutateRow: func(now time.Time, row *proto.Session) {
				row.State = proto.StateWorking
				row.BackgroundWorking = true
				row.Workflows = []proto.Workflow{{TaskID: "w1", Running: true, Status: proto.WorkflowRunning, StartedAt: now.Add(-time.Second)}}
			},
			expectAtFull: 0,
		},
		{
			name: "unexpired monitor",
			mutateRow: func(now time.Time, row *proto.Session) {
				exp := now.Add(5 * time.Minute)
				row.State = proto.StateWorking
				row.BackgroundWorking = true
				row.Background = []proto.BackgroundTask{{ID: "m1", Kind: "monitor", StartedAt: now.Add(-time.Second), ExpiresAt: &exp}}
			},
			expectAtFull: 0,
		},
		{
			name: "queued user input",
			mutateRow: func(_ time.Time, row *proto.Session) {
				row.Queued = []string{"please also check edge case"}
			},
			expectAtFull: 1,
		},
		{
			name: "queued relayed input",
			mutateRow: func(_ time.Time, row *proto.Session) {
				row.QueuedRelayed = 1
			},
			expectAtFull: 1,
		},
		{
			name: "undelivered input",
			mutateRow: func(_ time.Time, row *proto.Session) {
				u := []proto.UndeliveredMessage{{ID: "u1", Text: "pending input"}}
				row.Undelivered = &u
			},
			expectAtFull: 1,
		},
		{
			name: "pending interaction",
			mutateRow: func(_ time.Time, row *proto.Session) {
				row.State = proto.StateNeedsYou
				row.PendingInteractions = 1
			},
			expectAtFull: 0,
		},
		{
			name: "session still starting",
			mutateRow: func(_ time.Time, row *proto.Session) {
				row.Starting = true
			},
			expectAtFull: 1,
		},
		{
			name: "session still working",
			mutateRow: func(_ time.Time, row *proto.Session) {
				row.Status = proto.StatusWorking
				row.State = proto.StateWorking
			},
			expectAtFull: 0,
		},
		{
			name:           "structured waiting phase with wait_state",
			structuredWait: true,
			expectAtFull:   1,
		},
		{
			name:           "multi-agent sibling still working",
			addBusySibling: true,
			expectAtFull:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := newFastSettleFixture(t, delay)
				ctx := context.Background()
				if tc.addBusySibling {
					if err := fx.s.linkTodoAgent(ctx, fx.todo.ID, "box", "s2", "sibling", "/code/app", "claude"); err != nil {
						t.Fatalf("link sibling: %v", err)
					}
				}
				fx.startWorking(t, 1)
				if tc.structuredWait {
					// The to-do's bound delivery PR is an observed wait; an unobserved one is reviewed at once (#24963).
					fx.s.setTaskStage(ctx, fx.todo.ID, "develop", "https://github.com/o/r/pull/42")
					args, _ := json.Marshal(map[string]any{
						"kind":  "done",
						"text":  "Waiting for external CI",
						"phase": "waiting",
						"wait_state": map[string]any{
							"waiting_on":  "external",
							"wait_target": map[string]any{"kind": "pr", "ref": "https://github.com/o/r/pull/42"},
							"reason":      "waiting for remote review",
							"until":       time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
						},
					})
					if res := fx.s.agentTool(ctx, "box", fx.sid, "report_to_supervisor", args); res.IsError {
						t.Fatalf("report waiting: %+v", res)
					}
				} else {
					fx.reportDone(t, "Finished my part")
				}

				doneRow := fx.finishRow(2, "Finished")
				if tc.mutateRow != nil {
					tc.mutateRow(time.Now(), &doneRow)
				}
				sessions := []proto.Session{doneRow}
				if tc.addBusySibling {
					sessions = append(sessions, proto.Session{
						SessionID: "s2", MachineID: "box", Cwd: "/code/app", Agent: "claude",
						Status: proto.StatusWorking, State: proto.StateWorking, Rev: 1, UpdatedAt: time.Now(),
					})
				}
				fx.f.setSessions("box", sessions...)
				fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
				synctest.Wait()

				elapse(fastDoneSettleDelay)
				if n := fx.receipts(); n != 0 {
					t.Fatalf("%s: fast-settled prematurely at %s (%d receipts)", tc.name, fastDoneSettleDelay, n)
				}
				elapse(delay - fastDoneSettleDelay - time.Millisecond)
				if n := fx.receipts(); n != 0 {
					t.Fatalf("%s: settled before full DoneDelayMS (%d receipts)", tc.name, n)
				}
				elapse(time.Millisecond)
				if n := fx.receipts(); n != tc.expectAtFull {
					t.Fatalf("%s: receipts at DoneDelayMS = %d, want %d", tc.name, n, tc.expectAtFull)
				}
			})
		})
	}
}

// Stale, cleared, reopened, rescoped, and unauthorized spawned-subagent (#20686) done reports must
// never trigger fast settlement.
func TestFastDoneReportRejectsStaleClearedAndSpawnedSubagentReports(t *testing.T) {
	const delay = time.Minute

	t.Run("new turn cancels pending fast timer and clears done progress", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			fx.startWorking(t, 1)
			fx.reportDone(t, "Turn 1 done")

			done1 := fx.finishRow(2, "Turn 1 finished")
			fx.f.setSessions("box", done1)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			// Before fastDoneSettleDelay elapses, Turn 2 starts: must cancel Turn 1 timer and clear done progress.
			elapse(time.Second)
			fx.startWorking(t, 3)
			if p := todoNow(fx.s, fx.todo.ID).Supervision.Progress; p != nil {
				t.Fatalf("new turn did not clear done progress: %+v", p)
			}

			// Advancing past Turn 1 original fast timer must not settle while Turn 2 is running.
			elapse(fastDoneSettleDelay)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("cancelled Turn 1 timer still settled: %d receipts", n)
			}

			// Turn 2 ends without calling report_to_supervisor(done): must wait full DoneDelayMS.
			done2 := fx.finishRow(4, "Turn 2 finished")
			fx.f.setSessions("box", done2)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			elapse(fastDoneSettleDelay)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("Turn 2 fast-settled using cleared Turn 1 done report: %d receipts", n)
			}
			elapse(delay - fastDoneSettleDelay - time.Millisecond)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("Turn 2 settled before full DoneDelayMS: %d receipts", n)
			}
			elapse(time.Millisecond)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("Turn 2 receipts at DoneDelayMS = %d, want 1", n)
			}
		})
	})

	t.Run("stale done report predating current work stretch is rejected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			reportAt := time.Now().UTC()
			elapse(2 * time.Second)
			fx.startWorking(t, 1)

			// Simulate a late-arriving progress write carrying an older timestamp than the current stretch.
			fx.s.noteProgress(ctx, fx.todo.ID, TaskProgress{
				Kind: upReportDone, Text: "old turn done", At: reportAt, machine: "box", session: fx.sid,
			})
			doneRow := fx.finishRow(2, "New stretch finished")
			fx.f.setSessions("box", doneRow)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			elapse(fastDoneSettleDelay)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("stale pre-stretch done report triggered fast settle: %d receipts", n)
			}
			elapse(delay - fastDoneSettleDelay)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("receipts at full DoneDelayMS = %d, want 1", n)
			}
		})
	})

	t.Run("reopened task invalidates prior done report", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			fx.startWorking(t, 1)
			fx.reportDone(t, "Done before reopen")

			elapse(time.Second)
			reopened := time.Now().UTC()
			fx.s.todos.mu.Lock()
			fx.s.todos.todos[fx.todo.ID].ReopenedAt = &reopened
			fx.s.todos.mu.Unlock()

			doneRow := fx.finishRow(2, "Finished")
			fx.f.setSessions("box", doneRow)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			elapse(fastDoneSettleDelay)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("reopened task fast-settled on pre-reopen done report: %d receipts", n)
			}
		})
	})

	t.Run("supervision update after done report invalidates fast settle", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			fx.startWorking(t, 1)
			fx.reportDone(t, "Done before rework or scope change")

			elapse(time.Second)
			if _, _, err := fx.s.updateSupervision(ctx, fx.todo.ID, func(v *Supervision) bool {
				v.DoneWhen = append(v.DoneWhen, "Add regression test")
				return true
			}); err != nil {
				t.Fatalf("updateSupervision: %v", err)
			}

			doneRow := fx.finishRow(2, "Finished")
			fx.f.setSessions("box", doneRow)
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: fx.sid})
			synctest.Wait()

			elapse(fastDoneSettleDelay)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("supervision update did not invalidate fast settle: %d receipts", n)
			}
			elapse(delay - fastDoneSettleDelay)
			if n := fx.receipts(); n != 1 {
				t.Fatalf("receipts at full DoneDelayMS = %d, want 1", n)
			}
		})
	})

	t.Run("spawned subagent done report never triggers fast settle while primary is active (#20686)", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := newFastSettleFixture(t, delay)
			ctx := context.Background()
			if err := fx.s.linkTodoAgentWithSource(ctx, fx.todo.ID, "box", "sub-1", "subagent", "/code/app", "claude", "", sourceSpawned, "box/"+fx.sid); err != nil {
				t.Fatalf("link spawned subagent: %v", err)
			}
			fx.startWorking(t, 1)

			// Both primary and subagent are stopped so only the #20686 spawned-subagent guard decides.
			primaryDone := fx.finishRow(2, "Primary paused")
			subDone := proto.Session{
				SessionID: "sub-1", MachineID: "box", Cwd: "/code/app", Agent: "claude",
				Status: proto.StatusDone, State: proto.StateUnread, Rev: 2, LastText: "Sub-part finished", UpdatedAt: time.Now(),
			}
			fx.f.setSessions("box", primaryDone, subDone)

			// Subagent ends turn first, then calls report_to_supervisor(done): downgraded to progress, must not accelerate.
			fx.s.TurnEnded(ctx, SessionRef{MachineID: "box", SessionID: "sub-1"})
			synctest.Wait()

			args, _ := json.Marshal(map[string]any{"kind": "done", "text": "Sub-part finished"})
			if res := fx.s.agentTool(ctx, "box", "sub-1", "report_to_supervisor", args); res.IsError {
				t.Fatalf("expected spawned subagent done downgrade, got %+v", res)
			}
			synctest.Wait()

			elapse(fastDoneSettleDelay)
			if n := fx.receipts(); n != 0 {
				t.Fatalf("spawned subagent report fast-settled parent task: %d receipts", n)
			}

			// Defense in depth: even if Progress carried upReportDone from sub-1, canFastSettleDoneReport fails closed.
			fx.s.noteProgress(ctx, fx.todo.ID, TaskProgress{
				Kind: upReportDone, Text: "forced subagent done", At: time.Now().UTC(), machine: "box", session: "sub-1",
			})
			if fx.s.canFastSettleDoneReport(ctx, "box", "sub-1", time.Now()) {
				t.Fatal("canFastSettleDoneReport returned true for spawned subagent with active primary")
			}
		})
	})
}

// Repeated TurnEnded notifications and concurrent report acceleration must settle the stretch exactly once.
func TestFastDoneReportDuplicateTurnEndedIdempotent(t *testing.T) {
	const delay = time.Minute
	synctest.Test(t, func(t *testing.T) {
		fx := newFastSettleFixture(t, delay)
		ctx := context.Background()
		fx.startWorking(t, 1)

		doneRow := fx.finishRow(2, "All verified")
		fx.f.setSessions("box", doneRow)

		// First TurnEnded arms 60s timer; second TurnEnded supersedes it; done report accelerates it.
		ref := SessionRef{MachineID: "box", SessionID: fx.sid}
		fx.s.TurnEnded(ctx, ref)
		elapse(200 * time.Millisecond)
		fx.s.TurnEnded(ctx, ref)
		elapse(200 * time.Millisecond)
		fx.reportDone(t, "Verified and done")
		fx.s.TurnEnded(ctx, ref)
		synctest.Wait()

		elapse(fastDoneSettleDelay)
		if n := fx.receipts(); n != 1 {
			t.Fatalf("receipts after duplicate TurnEnded + done report = %d, want 1", n)
		}
		elapse(delay + time.Second)
		if n := fx.receipts(); n != 1 {
			t.Fatalf("receipts after full DoneDelayMS = %d, want 1", n)
		}
	})
}

type blockingSessionsHub struct {
	*fakeHub
	armed   atomic.Bool
	once    sync.Once
	entered chan struct{}
	ctxErr  chan error
}

func (b *blockingSessionsHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if b.armed.Load() && p.Method == DeviceSessionsList && p.Device == "box" {
		b.once.Do(func() { close(b.entered) })
		<-ctx.Done()
		select {
		case b.ctxErr <- ctx.Err():
		default:
		}
		return nil, ctx.Err()
	}
	return b.fakeHub.DeviceCall(ctx, p)
}

// stopTaskSettleTimers must cancel the context passed to an in-flight taskTurnSettled callback
// before waiting on settleWG so teardown never hangs on a blocked device read (matching #21349).
func TestStopTaskSettleTimersCancelsBlockedCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub()
		f.sessions["box"] = nil
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		f.mu.Lock()
		f.hello.DoneDelayMS = 0
		f.mu.Unlock()

		bh := &blockingSessionsHub{
			fakeHub: f,
			entered: make(chan struct{}),
			ctxErr:  make(chan error, 1),
		}
		s := newServiceOnOpts(t, f, nil, Options{Hub: bh})
		t.Cleanup(func() {
			if q := s.fleet.q.ch; q != nil {
				close(q)
			}
		})
		ctx := context.Background()
		todo, err := s.newTodo(ctx, "Blocked settle", "test cancel", "conv1", "", false)
		if err != nil {
			t.Fatalf("newTodo: %v", err)
		}
		s.superviseTodo(ctx, todo.ID, "conv1", []string{"done"}, 30)
		if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Blocked settle", "/code/app", "claude"); err != nil {
			t.Fatalf("linkTodoAgent: %v", err)
		}

		// Drain linkTodoAgent's async token sync before arming the blocking mock.
		synctest.Wait()
		bh.armed.Store(true)
		s.scheduleTaskTurnSettle(context.Background(), "box", "s1")
		<-bh.entered
		bh.armed.Store(false)

		stopped := make(chan struct{})
		go func() {
			s.stopTaskSettleTimers()
			close(stopped)
		}()
		synctest.Wait()

		select {
		case <-stopped:
		default:
			t.Fatal("stopTaskSettleTimers hung waiting on blocked settle callback")
		}
		select {
		case err := <-bh.ctxErr:
			if err != context.Canceled {
				t.Fatalf("blocked callback ctx err = %v, want context.Canceled", err)
			}
		default:
			t.Fatal("blocked settle callback did not observe context cancellation")
		}
	})
}
