//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRemovingFalsePRDropsQueuedConflict(t *testing.T) {
	for _, replacement := range []string{"", "https://github.com/example/app/pull/13"} {
		t.Run(replacement, func(t *testing.T) {
			s, f, task := newPRConflictTask(t, nil)
			ctx := context.Background()
			status := TodoPRStatus{URL: task.PRURL, State: "open", HeadOID: "false-pr-head", Conflicts: true, CheckedAt: time.Now()}
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			signal, ok := pendingPRConflict(s, task.ID)
			if !ok {
				t.Fatal("no conflict queued before the false PR was removed")
			}
			if err := s.forgetTaskPR(ctx, task.ID, task.PRURL, replacement); err != nil {
				t.Fatal(err)
			}
			if _, holds := s.digestEntry(ctx, signal, ""); holds {
				t.Fatal("a confirmed issue still produced an actionable PR conflict")
			}
			if s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{signal}, "", time.Now(), time.Time{}) ||
				len(f.notices()) != 0 {
				t.Fatal("a conflict for the removed issue reached the supervisor")
			}
		})
	}
}

// updateOwnerWork writes only the private owner-work evidence. It must not hold todos.writing while waiting for the
// ledger: independent to-do writes should remain available while owner-work evidence waits.
func TestUpdateOwnerWorkWaitsForTheLedgerWithoutTheTodoWriter(t *testing.T) {
	s, _, todo, _ := ownerInstructionTask(t)
	s.supervise.writeMu.Lock()
	unlock := sync.OnceFunc(s.supervise.writeMu.Unlock)
	defer unlock()
	done := make(chan error, 1)
	go func() {
		done <- s.updateOwnerWork(context.Background(), todo.ID, func(v *Supervision) bool { return false })
	}()
	waitFor(t, "owner work at the ledger lock", func() bool {
		for _, stack := range goroutineStacks() {
			if strings.Contains(stack, "[sync.Mutex.Lock]") && strings.Contains(stack, "(*Service).updateOwnerWork") {
				return true
			}
		}
		return false
	})
	if !s.todos.writing.TryLock() {
		t.Fatal("updateOwnerWork holds todos.writing while waiting for supervise.writeMu")
	}
	s.todos.writing.Unlock()
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("updateOwnerWork did not finish after releasing the ledger lock")
	}
}

// The background breaker's fallback note is a fact of the supervision message, so it is in the digest's language
// like the rest of the entry (#13058): each kind's note per language is pinned by a golden, and digestEntry puts the
// note for the owner's locale above the entry.
func TestBackgroundBreakerNoteFollowsTheDigestLanguage(t *testing.T) {
	s, f, _, _, nextSignal := setupAllStoppedBackground(t)
	ctx := t.Context()
	stopped := nextSignal(1)
	for _, kind := range []struct {
		name    string
		breaker breakerFallback
		facts   []string
	}{
		{"auth", breakerFallback{Kind: prompts.BreakerAuth, Tool: "task_review"}, []string{"assistant_denied: task_review"}},
		{"all_stopped", breakerFallback{Kind: prompts.BreakerAllStopped, Rounds: 2, Reason: "repeated_noop"}, []string{"all_stopped", " 2 ", "repeated_noop"}},
	} {
		for _, tc := range []struct{ locale, want string }{
			{"en", "The background supervisor"},
			{"zh-Hans", "后台督办"},
			{"ja", "バックグラウンドの監督"},
		} {
			t.Run(kind.name+"/"+tc.locale, func(t *testing.T) {
				f.setLocale(tc.locale)
				b := kind.breaker
				g := stopped
				g.Breaker = &b
				note := breakerNote(g, answerLanguage(string(s.botLang(ctx))))
				if !strings.HasPrefix(note, tc.want) || strings.HasSuffix(note, "\n") {
					t.Fatalf("%s note in %s = %q", kind.name, tc.locale, note)
				}
				for _, fact := range kind.facts {
					if !strings.Contains(note, fact) {
						t.Fatalf("%s note in %s lost %q: %q", kind.name, tc.locale, fact, note)
					}
				}
				golden(t, "breaker_note."+kind.name+"."+tc.locale, note)
				e, ok := s.digestEntry(ctx, g, "")
				if !ok {
					t.Fatal("the all_stopped entry did not render")
				}
				if !strings.HasPrefix(e.Detail, note+"\n") {
					t.Fatalf("entry detail does not start with the %s note: %q", tc.locale, e.Detail)
				}
			})
		}
	}
}

// A signal queued by an older hub carries the note as finished text: it is shown as it is, never dropped.
func TestBackgroundBreakerNoteFromAnOlderHubIsShownAsItIs(t *testing.T) {
	s, f, _, _, nextSignal := setupAllStoppedBackground(t)
	f.setLocale("en")
	g := nextSignal(1)
	g.BreakerNote = "note queued before the language change"
	e, ok := s.digestEntry(t.Context(), g, "")
	if !ok || !strings.HasPrefix(e.Detail, g.BreakerNote+"\n") {
		t.Fatalf("an older hub's note was not kept: ok=%v detail=%q", ok, e.Detail)
	}
}

// agent_start names work like it on the same computer from another conversation, with the ids agent_send needs and
// who supervises it, and still starts; another computer's work, or a to-do it says it is distinct from, is no
// duplicate (#30249).

func TestOwnerResultOrdinaryTurnDelivery(t *testing.T) {
	for _, name := range []string{"visible", "conversation source", "input before result", "reason", "note",
		"no reply", "empty reply", "stale reply", "narration", "queued input", "other conversation", "Agent resumed", "owner check"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo, at := ownerDeliveryTask(t, nil)
			input := ownerDeliveryInput(at.Add(time.Second), false)
			items := ownerDeliveryReply(input, input.TS.Add(time.Second))
			fields := map[string]any{"verdict": reviewAccepted}
			accepted, notice := false, false
			switch name {
			case "visible":
				accepted = true
			case "conversation source":
				items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: todo.Origin}
				accepted = true
			case "input before result":
				items[0].TS = at.Add(-time.Second)
				accepted = true
			case "reason", "note":
				items = items[:1] // Delivery is the notice committed with acceptance in this open ordinary turn.
				fields[name] = investigationAnswer
				accepted, notice = true, true
			case "no reply":
				items = items[:1]
			case "empty reply":
				items[1].Text = "  "
			case "stale reply":
				items = ownerDeliveryReply(ownerDeliveryInput(at.Add(-2*time.Second), false), at.Add(-time.Second))
			case "narration":
				items[1].Narration = true
			case "queued input":
				items[0].Queued = true
			case "other conversation":
				items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other"}
				fields["reason"] = investigationAnswer
			case "Agent resumed":
				s.taskWorking(t.Context(), "box", "s1", startRow{})
			case "owner check":
				if _, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "user_check": true, "note": investigationAnswer,
				})); err != nil {
					t.Fatal(err)
				}
			}
			ownerDeliveryHistory(f, todo.Origin, items...)
			_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, fields))
			if name == "owner check" {
				if !errors.Is(err, errOwnerResultNeedsReview) || todoNow(s, todo.ID).DoneAt != nil {
					t.Fatalf("visible ordinary reply bypassed the pending owner check: %v", err)
				}
				return
			}
			if !accepted {
				assertOwnerResultRefused(t, s, todo.ID, err)
				return
			}
			if err != nil {
				t.Fatalf("ordinary turn must deliver the result: %v", err)
			}
			assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			if notice {
				assertOwnerResultNotice(t, s, todo, at)
			}
		})
	}
}

func TestSupervisePendingReviewNudgeTodosV2(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	holdDigest(s)
	ctx := context.Background()

	waitsForReview(t, s, f, todo.ID, "Finished implementation and tests.")
	cur := todoNow(s, todo.ID)
	if cur.Supervision == nil || cur.Supervision.State != reviewPending || cur.Supervision.PendingSince == nil {
		t.Fatalf("expected pending_review with PendingSince, got %+v", cur.Supervision)
	}
	since := *cur.Supervision.PendingSince

	projectAt := func(at time.Time) (assistantwire.TodoSummary, assistantwire.TodoCounts) {
		t.Helper()
		list, err := s.listedTodos(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		p := s.todoProjectionOf(ctx, list, at)
		return p.byID()[todo.ID], p.counts()
	}

	// < 2h: stays in working, no nudge yet.
	v1h, c1h := projectAt(since.Add(90 * time.Minute))
	if v1h.Section != assistantwire.TodoListSectionWorking || c1h.NeedsYou != 0 {
		t.Fatalf("todos_v2 <2h: view=%+v counts=%+v", v1h, c1h)
	}
	if !v1h.NextChangeAt.Equal(since.Add(pendingReviewEscalateAfter).UTC()) {
		t.Fatalf("todos_v2 <2h: next_change_at=%v, want %v", v1h.NextChangeAt, since.Add(pendingReviewEscalateAfter).UTC())
	}
	s.superviseWatch(ctx, since.Add(pendingReviewNudgeAfter-time.Minute))
	if slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("todos_v2 <2h emitted %s early: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}

	// 2h..24h: emits one lightweight supervisor nudge (deduplicated per round) while staying in working.
	beforeNotices := len(f.notices())
	s.superviseWatch(ctx, since.Add(pendingReviewNudgeAfter+time.Minute))
	if !slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("todos_v2 >2h did not queue %s: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}
	setSuperviseTimings(s, shortSuperviseTimings)
	releaseDigest(s)
	waitFor(t, "review_nudge supervisor digest", func() bool { return len(f.notices()) > beforeNotices })
	notice := f.notices()[beforeNotices]
	if !strings.Contains(notice, "signal=review_nudge") {
		t.Fatalf("expected signal=review_nudge in supervisor notice:\n%s", notice)
	}

	// Repeated ticks in 2h..24h must not re-nudge for the same pending_review round.
	holdDigest(s)
	s.superviseWatch(ctx, since.Add(4*time.Hour))
	s.superviseWatch(ctx, since.Add(12*time.Hour))
	if slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("duplicate %s queued in same round: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}

	// > 24h: forced escalation into needs_you, and no further review_nudge.
	v25h, c25h := projectAt(since.Add(25 * time.Hour))
	if v25h.Section != assistantwire.TodoListSectionNeedsYou || c25h.Sections.Of(assistantwire.TodoListSectionNeedsYou) != 1 {
		t.Fatalf("todos_v2 >24h: view=%+v counts=%+v, want needs_you", v25h, c25h)
	}
	s.superviseWatch(ctx, since.Add(25*time.Hour))
	if slices.Contains(pendingKinds(s, todo.ID), sigReviewNudge) {
		t.Fatalf("todos_v2 >24h should not queue %s after escalation: %v", sigReviewNudge, pendingKinds(s, todo.ID))
	}

}

type recordingInboxReminders struct {
	enabled bool
	pending bool
	queries []string
}

func (r *recordingInboxReminders) remindersEnabled(context.Context) bool {
	r.queries = append(r.queries, "enabled")
	return r.enabled
}

func (r *recordingInboxReminders) taskReceivesReminder(task Todo, in *prompts.SuperviseInbox) bool {
	r.queries = append(r.queries, task.ID+"/"+in.Item)
	return true
}

func (r *recordingInboxReminders) eventUnhandled(_ context.Context, key string) bool {
	r.queries = append(r.queries, key)
	return r.pending
}

func TestQueuedSupervisionReadsInboxReminders(t *testing.T) {
	for _, tc := range []struct {
		name, kind       string
		enabled, pending bool
		notices          int
	}{
		{"pending", sigInbox, true, true, 1},
		{"handled before delivery", sigInbox, true, false, 0},
		{"disabled before delivery", sigInbox, false, true, 0},
		{"ordinary event", sigStarted, true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := newQuietService(t)
			s.stopSuperviseTimers()
			task := supervisedTodo(t, s, "Queued reminder")
			reader := &recordingInboxReminders{enabled: true, pending: true}
			s.supervise.inboxReminders = reader
			g := superviseSignal{Todo: task.ID, Kind: tc.kind, Key: "event-1", To: "conv1"}
			if tc.kind == sigInbox {
				g.Inbox = &prompts.SuperviseInbox{Item: "item-1", ToAgent: "unhandled", Count: 1}
			}
			hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
			s.queueSignal(g)
			s.sendDigest(t.Context())
			if tc.kind == sigInbox {
				waiting := pendingFor(s, task.ID)
				if len(waiting) != 1 || waiting[0].id() != g.id() || s.queuedFor("conv1") != 0 {
					t.Fatal("unhandled event did not wait for revalidation")
				}
			} else if s.queuedFor("conv1") != 1 || len(reader.queries) != 0 {
				t.Fatal("ordinary event should queue without consulting the Inbox")
			}

			reader.queries = nil
			reader.enabled, reader.pending = tc.enabled, tc.pending
			drainQueuedDigest(t, s, hub)
			s.sendDigest(t.Context())
			got := hub.notices()
			if pending := pendingFor(s, task.ID); len(pending) != 0 || len(got) != tc.notices || s.queuedFor("conv1") != 0 {
				t.Fatalf("notices=%q pending=%v queue=%d", got, pending, s.queuedFor("conv1"))
			}
			if len(got) == 1 && !strings.Contains(got[0], "signal="+tc.kind) {
				t.Fatalf("missing %s signal in %q", tc.kind, got[0])
			}
			var want []string
			if tc.kind == sigInbox {
				want = append(want, "enabled")
				if tc.enabled {
					want = append(want, task.ID+"/item-1", g.Key)
				}
			}
			if !slices.Equal(reader.queries, want) {
				t.Fatalf("Inbox queries=%q want=%q", reader.queries, want)
			}
		})
	}
}

// A to-do parked until an explicit future time waits on a known external event, person or hand-off, and carries its
// own wake-up: parkedDueSignal raises parked_due when Until comes due. Before that time the wait is the recorded plan,
// not stalled work, so the shared stuck rule (taskStuck, read by leader reports and the direction tree) must not raise
// leader_stuck over it. The exemption is windowed on purpose: a legacy park with no Until and a park whose time came
// are not exempt, because after the deadline parked_due may go unanswered (and hand-off parks have no parked_due), so
// taskStuck stays the backstop that keeps an external wait from being forgotten. This mirrors the reviewUserCheck
// exemption (#17962/#17975), bounded by the park's own clock.

// parkedStuckTask builds an aged, already-worked parked to-do whose triage places it in the PR/other bucket the park
// rule uses. The 48 h-old last activity is well past leaderTaskStuckAfter's two-hour floor, so without the window
// exemption every case below is stuck.
func parkedStuckTask(now, until time.Time) Todo {
	return Todo{
		Agents: []TodoAgent{{SessionID: "worked"}},
		Supervision: &Supervision{
			State: reviewParked,
			Reviews: []TaskReview{{
				At:      now.Add(-48 * time.Hour),
				Verdict: reviewParked,
				Until:   until,
			}},
		},
	}
}

func TestTaskStuckSkipsParkedInsideWaitWindow(t *testing.T) {
	now := time.Now().UTC()
	agedParkTriage := todoTriage{Section: triagePR, Last: now.Add(-48 * time.Hour)}

	for _, tc := range []struct {
		name  string
		until time.Time
		want  bool
	}{
		{"inside the explicit wait window", now.Add(72 * time.Hour), false},
		{"deadline reached stays a backstop", now.Add(-time.Minute), true},
		{"a legacy park with no until stays a backstop", time.Time{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskStuck(parkedStuckTask(now, tc.until), agedParkTriage, true, now); got != tc.want {
				t.Fatalf("taskStuck = %v, want %v", got, tc.want)
			}
		})
	}

	// Control: the exact same aged, worked fixture under another waiting review state is still stuck, so the
	// in-window assertion is the parked exemption doing work, not a fixture that can never be stuck.
	control := parkedStuckTask(now, now.Add(72*time.Hour))
	control.Supervision.State = reviewNeedsUser
	control.Supervision.Reviews[0].Verdict = reviewNeedsUser
	if !taskStuck(control, agedParkTriage, true, now) {
		t.Fatal("control: an aged non-parked wait is still stuck")
	}
	// The reached-machine gate is unchanged: a machine that did not answer is never reported stuck.
	if taskStuck(parkedStuckTask(now, now.Add(-time.Minute)), agedParkTriage, false, now) {
		t.Fatal("an unreached task is not reported stuck")
	}
}

// TestLeaderReportsParkedInsideWindowIsNotStuck drives the real leader report sync: a worked to-do parked until after
// the report time produces neither a stuck leader report nor a told.Stuck mark (which is what raises sigLeaderStuck).
// Once its Until is in the past the same aged task may be told as stuck again, pinning the backstop end of the rule.
func TestLeaderReportsParkedInsideWindowIsNotStuck(t *testing.T) {
	ctx := context.Background()
	e := directionEnv(t, &memStore{})
	e.leaders("conv_lead_a")
	e.s.leaderReportsSync(ctx, time.Now(), false) // start the report ledger, as the existing stuck tests do

	id := e.leaderTask("Wait for the external approval queue", "conv_lead_a")
	e.worked(id)
	at := time.Now().Add(25 * time.Hour) // past the daily stuck repeat, mirroring TestLeaderReportsStuckWaitingAndEndedLeader
	e.seedParkUntil(id, at.Add(48*time.Hour))

	for _, r := range e.reports(at, true) {
		if r.Kind == assistantwire.LeaderStuck {
			t.Fatalf("an in-window parked to-do produced a leader stuck report: %+v", r)
		}
	}
	stuck, _ := e.s.directions().Reported(t.Context())
	_, told := stuck[id]
	if told {
		t.Fatal("an in-window parked to-do recorded a stuck tell, which also raises sigLeaderStuck")
	}
}

func nativeLoopTestPage(t *testing.T, i int, fire, end time.Time, reply string) []proto.Item {
	t.Helper()
	page := turnPage(fmt.Sprintf("loop-%d", i), reply, true)
	start := transcript.ParseLine(i+1, fmt.Appendf(nil, `{"type":"system","subtype":"scheduled_task_fire","uuid":"fire-%d","taskId":"job-1","timestamp":%q}`, i, fire.Format(time.RFC3339Nano)), &transcript.Meta{})
	if len(start) != 1 || start[0].NativeLoopID != "job-1" {
		t.Fatalf("native wake missing: %+v", start)
	}
	page[0] = start[0]
	page[1].TS, page[2].TS = end, end
	return page
}

func TestNativeLoopNoopSignalRequiresBothThresholds(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	ctx := t.Context()
	row := turnRow(proto.StatusIdle, 0, "noop")
	at := todo.CreatedAt.Add(time.Minute)
	for i, offset := range []time.Duration{0, 30, 60, 90, 179, 179, 180, 210} {
		fire := at.Add(offset*time.Minute + time.Duration(i)*2*time.Millisecond)
		end := fire.Add(time.Millisecond)
		items := nativeLoopTestPage(t, i, fire, end, "noop")
		closed, named := turnEndOf(items)
		row.Rev++
		turn, again := s.takeTurnAs(ctx, todo, row, items, closed, named, fire, turnLoopNoop, "", "same evidence")
		if again || turn.LoopNoop == nil || turn.LoopNoop.Count != i+1 {
			t.Fatalf("round %d was miscounted: %+v", i+1, turn.LoopNoop)
		}
		if replay, again := s.takeTurnAs(ctx, todo, row, items, closed, named, fire, turnLoopNoop, "", "same evidence"); !again || replay.LoopNoop.Count != i+1 {
			t.Fatalf("round %d replay was counted: %+v", i+1, replay.LoopNoop)
		}
		if signal, ok := s.nativeLoopNoopSignal(ctx, todo); ok != (i >= 6) || ok && signal.Kind != sigLoopNoop {
			t.Fatalf("wrong threshold at round %d and %v: %+v, %v", i+1, end.Sub(at), signal, ok)
		}
	}
	fire := at.Add(4 * time.Hour)
	items := nativeLoopTestPage(t, 8, fire, fire.Add(time.Second), "The deployment completed.")
	closed, named := turnEndOf(items)
	row.Rev++
	s.takeTurn(ctx, todo, row, items, closed, named, fire, turnDone)
	if signal, ok := s.nativeLoopNoopSignal(ctx, todo); ok {
		t.Fatalf("progress did not retire the streak: %+v", signal)
	}
}

func TestNativeLoopNoopKeepsParkingAndDeadline(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Minute)
	until := at.Add(2 * time.Hour)
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: at, Until: until, Verdict: reviewParked, Parks: maxReparks + 1})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	working := turnRow(proto.StatusWorking, 1, "")
	working.Loop = &proto.LoopInfo{Kind: "cron"}
	f.setSessions("box", working)
	s.taskWorking(ctx, "box", "s1", startRow{Rev: working.Rev, At: working.UpdatedAt, NativeLoop: true})
	checkPark := func() {
		t.Helper()
		current := todoNow(s, todo.ID)
		park := current.Supervision.parking()
		if park == nil || !park.ParkEndedAt.IsZero() || park.Parks != maxReparks+1 || !park.Until.Equal(until) {
			t.Fatalf("native wake changed the park: %+v", current.Supervision)
		}
		if g, ok := parkedDueSignal(current, until); !ok || g.Kind != sigParkedDue {
			t.Fatalf("original deadline is no longer actionable: %+v", g)
		}
	}
	checkPark()
	fire := time.Now().UTC()
	f.setItems(nativeLoopTestPage(t, 0, fire, fire.Add(time.Second), "**noop — the build is still pending.**\n\n### Persona 工作报告\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Waiting: The pending build\n- Artifact: file /tmp/checks.txt\n\n---")...)
	done := turnRow(proto.StatusIdle, 2, "noop")
	done.Loop = working.Loop
	f.setSessions("box", done)
	if got := s.settleTurn(ctx, "box", "s1", ""); got != settleTaken {
		t.Fatalf("native turn not handled: %v", got)
	}
	if turn, ok := s.turnOf(ctx, todo.ID); !ok || turn.State != turnLoopNoop {
		t.Fatalf("native turn not recorded as no-change: %+v", turn)
	}
	checkPark()
}

// A task judged finished carries when its review began, on the ledger and on the wire. Handing the review to another
// supervisor does not restart the clock; its agent working again ends the wait, the next finish starts a new one, and
// the review ends it.
func TestSupervisedTaskCarriesWhenItsReviewBegan(t *testing.T) {
	s, f, todo := sideReviewFixture(t)
	ctx := context.Background()
	began := todo.Supervision.PendingSince
	if began == nil || time.Since(*began) > time.Minute || began.After(time.Now()) {
		t.Fatalf("pending_since = %v, want the moment the task was judged finished", began)
	}
	var wire struct {
		Supervision struct {
			State        string     `json:"state"`
			PendingSince *time.Time `json:"pending_since"`
		} `json:"supervision"`
	}
	raw, _ := json.Marshal(todo)
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Supervision.State != reviewPending ||
		wire.Supervision.PendingSince == nil || !wire.Supervision.PendingSince.Equal(*began) {
		t.Fatalf("the apps' todo: %s (%v)", raw, err)
	}
	// stored and loaded as it is
	if back := supervisionFromRow(todo.Supervision.row(todo.ID)); back.PendingSince == nil || !back.PendingSince.Equal(*began) {
		t.Fatalf("after a reload: %v, want %v", back.PendingSince, began)
	}

	// handed to the main conversation's follow-up: a ledger write that leaves the review waiting since the same moment
	s.superviseWatch(ctx, time.Now().Add(time.Hour))
	handed := todoNow(s, todo.ID).Supervision
	if handed.Supervisor != "conv1" || handed.State != reviewPending || handed.PendingSince == nil || !handed.PendingSince.Equal(*began) {
		t.Fatalf("after the handover: %+v, want conv1's review waiting since %v", handed, began)
	}
	if !handed.UpdatedAt.After(*began) {
		t.Fatalf("the handover did not write the ledger: updated %v, pending since %v", handed.UpdatedAt, began)
	}

	agentTurn(s, f, proto.StatusWorking, "", 0)
	if v := todoNow(s, todo.ID).Supervision; v.State == reviewPending || v.PendingSince != nil {
		t.Fatalf("its agent works again: state %q, pending_since %v", v.State, v.PendingSince)
	}
	if raw, _ := json.Marshal(todoNow(s, todo.ID).Supervision); json.Valid(raw) && jsonHas(raw, "pending_since") {
		t.Fatalf("pending_since on the wire outside pending_review: %s", raw)
	}

	agentTurn(s, f, proto.StatusDone, "补了测试，PR https://github.com/o/r/pull/7 已合并", 0)
	waitFor(t, "the second wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	again := todoNow(s, todo.ID).Supervision.PendingSince
	if again == nil || !again.After(*began) {
		t.Fatalf("the second review waits since %v, want later than the first (%v)", again, began)
	}

	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "PR 已合并",
		"checks": []map[string]any{{"criterion": "PR 合并到 main", "met": true, "evidence": "pull/7"}}}); err != nil {
		t.Fatal(err)
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewAccepted || v.PendingSince != nil {
		t.Fatalf("reviewed: state %q, pending_since %v", v.State, v.PendingSince)
	}
}

func jsonHas(raw []byte, key string) bool {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	_, ok := m[key]
	return ok
}

// The one passing check covers the shipped fix. The review's outcome decision
// leaves another part of the original request for a separate owner decision.
func TestAcceptedReviewDeferredScope(t *testing.T) {
	const deferred = "Decide whether to repair existing affected work and adjust the paging rules."
	for _, route := range []string{"bare", "unlinked", "closed", "follow-up", "after-only", "user_check", "existing_decide"} {
		t.Run(route, func(t *testing.T) {
			ctx := context.Background()
			s, f := newQuietServiceOn(t, nil)
			f.judge = `{"verdict":"done","reason":"The code fix shipped"}`
			const criterion = "Investigate and ship the code fix"
			plan := []byte(`{"tasks":[{"title":"Resolve recurring paging alerts","prompt":"Find the cause, fix new work, repair affected work, and stop recurring pages.","machine":"box","cwd":"/code/app","readonly":true,"why":"The repository is on this machine","done_when":["` + criterion + `"]}]}`)
			if _, err := s.toolTaskPlan(ctx, "conv1", plan); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the agent link", func() bool { return len(onlyTodo(s).Agents) == 1 })
			todo := onlyTodo(s)
			agentTurn(s, f, proto.StatusWorking, "", 0)
			agentTurn(s, f, proto.StatusDone, "The fix shipped. New work succeeded.", 0)
			waitFor(t, "wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
			fields := map[string]any{
				"verdict":        "accepted",
				"reason":         "存量这次没动，要处理再单独批",
				"checks":         []ReviewCheck{{Criterion: criterion, Met: true, Evidence: "New work completed successfully with the deployed fix."}},
				"deferred_scope": deferred,
			}
			switch route {
			case "unlinked", "closed", "follow-up", "after-only":
				parent := todo.ID
				var after []string
				if route == "unlinked" {
					parent = ""
				}
				if route == "after-only" {
					root := createRequestAndPiece(t, s, "conv1", "Resolve the alert incident", "", "", nil)
					parent, after = root.ID, []string{todo.ID}
					if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{PartOf: &parent}); err != nil {
						t.Fatal(err)
					}
				}
				follow := createRequestAndPiece(t, s, "conv1", deferred, "", parent, after)
				if route == "closed" {
					if closed, err := s.reviewDoneTodo(ctx, follow.ID, "No longer needed", false); err != nil || !closed {
						t.Fatalf("close follow-up: %v, %v", closed, err)
					}
				}
				fields["follow_up_todo_id"] = follow.ID
			case "user_check":
				fields["user_check"] = true
			case "existing_decide":
				decision := reviewRaw(t, todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
					"verdict": "needs_user", "why_owner": "irreversible",
					"reason": deferred, "recommend": "Approve",
					"options": []map[string]string{
						{"label": "Approve", "leads_to": "Start the repair and update the rules"},
						{"label": "Decline", "leads_to": "Leave the existing work and rules as they are"},
					},
					"cost_of_waiting": "Existing alerts may recur",
				})
				if _, err := s.runTool(ctx, "server", "conv1", "task_review", decision); err != nil {
					t.Fatal(err)
				}
			}
			reportCleanFindings(t, s, todo)
			before := todoNow(s, todo.ID)
			result, err := s.runTool(ctx, "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
			cur := todoNow(s, todo.ID)
			ask, hasAsk := s.accept.Ask(todo.ID)
			switch route {
			case "bare", "unlinked", "closed", "user_check":
				if err == nil {
					t.Fatalf("accepted with deferred scope and no owner action: %s", result)
				}
				for _, want := range []string{"deferred scope", "needs_user", "linked follow-up to-do"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("refusal omits %q: %v", want, err)
					}
				}
				if cur.DoneAt != nil || cur.Supervision.State != reviewPending || len(cur.Supervision.Reviews) != 0 || hasAsk {
					t.Fatalf("refusal changed the to-do or created an ask: %+v, %+v", cur.Supervision, ask)
				}
			case "follow-up", "after-only":
				if err != nil || cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
					t.Fatalf("linked follow-up did not allow acceptance: %s, %v", result, err)
				}
				review := triageLatestReview(cur.Supervision)
				if review.DeferredScope != deferred || review.FollowUpTodoID != fields["follow_up_todo_id"] {
					t.Fatalf("acceptance did not record the hand-off: %+v", review)
				}
			case "existing_decide":
				if err != nil || cur.Supervision.State != reviewNeedsUser || len(cur.Supervision.Reviews) != len(before.Supervision.Reviews) ||
					!hasAsk || !ask.Open(taskFacts(cur)) {
					t.Fatalf("acceptance displaced the existing decision: %s, %v, %+v", result, err, ask)
				}
			}
		})
	}
}

func resetTurnLedgerForIdleReplayTest(s *Service) {
	b := &s.tasks.turns
	b.mu.Lock()
	b.loaded, b.doc = false, taskTurnsDoc{}
	b.mu.Unlock()
}

func idlePendingForReplayTest(s *Service, g superviseSignal) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.pending[g.id()]
	return ok && cur.Key == g.Key
}

// A ledger-only idle is the remaining durable form after a manager stopped between judgment and gathering. Resuming
// work acknowledges exactly that old turn; a genuinely newer stopped turn still replays after its own restart.
func TestWorkingRetractsLedgerIdleAcrossRestart(t *testing.T) {
	oldRecoverMost := turnRecoverMost
	turnRecoverMost = 0 // exercise the ledger replay itself, without a transcript-recovery goroutine
	t.Cleanup(func() { turnRecoverMost = oldRecoverMost })
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, _, todo := newSupervisedServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	agent := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()}
	old := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "ledger-old-stop", Machine: "box", Detail: "old ledger idle", At: time.Now()}
	markLeaderTurnSignalled(t, s, old)
	if idlePendingForReplayTest(s, old) {
		t.Fatal("the ledger-only fixture was gathered before the restart")
	}

	s.supervisedWorking(ctx, todoNow(s, todo.ID))
	simulateSupervisionRestart(t, s)
	resetTurnLedgerForIdleReplayTest(s)
	s.watchTurn(ctx, todoNow(s, todo.ID), []proto.Session{agent})
	if idlePendingForReplayTest(s, old) {
		t.Error("the previous stretch's ledger-only idle replayed after work resumed and the manager restarted")
	}
	if got := storedSupervisePending(t, s)[old.id()]; got.Key == old.Key {
		t.Errorf("the replayed old idle became durable again: %+v", got)
	}

	newer := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "ledger-new-stop", Machine: "box", Detail: "new ledger idle", At: time.Now()}
	markLeaderTurnSignalled(t, s, newer)
	simulateSupervisionRestart(t, s)
	resetTurnLedgerForIdleReplayTest(s)
	s.watchTurn(ctx, todoNow(s, todo.ID), []proto.Session{agent})
	if !idlePendingForReplayTest(s, newer) {
		t.Error("the genuinely newer post-resume ledger idle did not replay")
	}
	if idlePendingForReplayTest(s, old) {
		t.Error("the newer ledger replay also revived the previous stretch's idle")
	}
}

// A pre-structured queue has no signal key, but its one-entry idle text is still unambiguous. Retire that old form on
// resume; leave a mixed legacy digest alone because its other members cannot be reconstructed exactly.
func TestWorkingRetractsLegacyQueuedIdleAcrossRestart(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mixed        bool
		startControl bool
		wantQueue    int
	}{
		{name: "single idle", wantQueue: 0},
		{name: "mixed digest control", mixed: true, wantQueue: 1},
		{name: "provisional start control", startControl: true, wantQueue: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
			s, _, todo := newSupervisedServiceOn(t, st)
			ctx := context.Background()
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
				v.State = reviewPending
				return true
			}); err != nil {
				t.Fatal(err)
			}
			text := "📋 督办：你派出去的任务有 1 个要你处理\n1. 任务「Legacy」（" + todo.ID + "）：Agent 停下了，但没做完" // i18n-ignore: legacy rendered prompt fixture
			if tc.mixed {
				text += "\n2. 任务「Other」（todo_other）：Agent 停下了，但没做完" // i18n-ignore: legacy rendered prompt fixture
			}
			if got := s.queueRelay("conv1", relayMsg{From: superviseTool, Tool: superviseTool, Text: text, At: time.Now()}); got != 1 {
				t.Fatal("the legacy supervision message was not admitted to the durable queue")
			}
			if tc.startControl {
				startText := "1. 任务「Legacy」（" + todo.ID + "）：Agent 停下了，hub 没判断出来是不是做完了（" + startUnknownDetail + "）" // i18n-ignore: legacy rendered prompt fixture
				if got := s.queueRelay("conv1", relayMsg{From: superviseTool, Tool: superviseTool, Text: startText, At: time.Now()}); got != 2 {
					t.Fatal("the legacy provisional-start control was not admitted")
				}
			}
			s.supervisedWorking(ctx, todoNow(s, todo.ID))
			simulateSupervisionRestart(t, s)
			if got := s.queuedFor("conv1"); got != tc.wantQueue {
				t.Fatalf("legacy queue length after resume and restart = %d, want %d", got, tc.wantQueue)
			}
			if tc.startControl {
				for _, msg := range queuedRelays(s, "conv1") {
					if msg.Text == text {
						t.Error("idle retraction kept the idle but withdrew the provisional-start control")
					}
				}
			}
		})
	}
}
