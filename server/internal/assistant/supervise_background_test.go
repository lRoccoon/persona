//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func independentFixture(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f := newQuietServiceOn(t, st)
	s.noBackground = false
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "builtin"}, {Name: "agy", Agent: "agy", Source: proto.HostAgy, Assistant: true, SupervisionPolicy: true}}
	f.mu.Unlock()
	w, v := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main_supervises_own_tasks":false,"auto_supervision_mode":"outcomes"}`)
	failSupervisionIf(t, w.Code != 200 || v.MainSupervisesOwnTasks || v.IndependentSupervisionSince == nil || v.BackgroundSupervisor != "", "independent supervision: %d, start=%v, main=%v", w.Code, v.IndependentSupervisionSince, v.MainSupervisesOwnTasks)
	setModel(t, s, models.PurposeSupervise, ModelBinding{Provider: "launcher.agy", Model: "review-high", Effort: "high"})
	setModel(t, s, models.PurposeMain, ModelBinding{Provider: "launcher.claude", Model: "main-model", Effort: "medium"})
	f.mu.Lock()
	f.assistantAnswer = func(a map[string]any) map[string]any {
		if id, _ := a["session_id"].(string); id == "" {
			f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: fmt.Sprintf("s%d", f.made), MachineID: "server", Assistant: true, Agent: "agy", Launcher: "agy", SourceKind: proto.SourceRuntime, Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true}})
		}
		return nil
	}
	f.mu.Unlock()
	return s, f
}

func independentDelivery(t *testing.T, s *Service, f *fakeHub, task Todo, kind string) Settings {
	t.Helper()
	ctx := t.Context()
	waitFor(t, "independent delivery", func() bool { return len(supervisionTo(f, s.settings(ctx).BackgroundSupervisor, kind)) == 1 })
	cfg := s.settings(ctx)
	bg := cfg.BackgroundSupervisor
	sends := append(conversationStarts(f), assistantSendsTo(f, bg)...)
	failSupervisionIf(t, len(sends) != 2 || bg == cfg.Main || len(f.noticesTo(cfg.Main)) != 0, "unexpected sends: %d to background, %d to Main", len(sends), len(f.noticesTo(cfg.Main)))
	for _, a := range sends {
		failSupervisionIf(t, a["launcher"] != "agy" || a["model"] != "review-high" || a["effort"] != "high", "review launch = %v/%v/%v", a["launcher"], a["model"], a["effort"])
	}
	failSupervisionIf(t, !strings.Contains(f.noticesTo(bg)[0], task.ID) || !s.legacyBackgroundNotice(ctx, bg, task.ID), "missing task or delivery grant")
	return cfg
}

func TestIndependentSupervisorFailedStartAndRetry(t *testing.T) {
	s, f := independentFixture(t)
	task, _ := remedyingTask(t, s, f, &rpc.Error{Code: proto.CodeAgyCompanionOffline, Message: "service unavailable", Data: json.RawMessage(`{"delivered":"none"}`)})
	cfg := independentDelivery(t, s, f, task, sigFailed)
	bg := cfg.BackgroundSupervisor
	failSupervisionIf(t, !s.independentRetry(t.Context(), bg, task), "no authority after direct delivery")
	args := map[string]any{"todo_id": task.ID, "reason": "service recovered"}
	for _, field := range []string{"launcher", "model"} {
		args[field] = "other"
		_, err := runJSON(t, s, bg, "task_retry", args)
		failSupervisionIf(t, err == nil, "the reviewer changed a %s", field)
		delete(args, field)
	}
	// Recheck the same failure after a queue move. A route alone, or an older delivery, cannot authorize a retry.
	b := &s.supervise
	b.mu.Lock()
	msg := relayMsg{OnceID: b.holds[bg].RelayID}
	b.retryReceipts = supervisequeue.RetryReceipts{}
	b.mu.Unlock()
	moved := []superviseSignal{{Kind: sigFailed, Todo: task.ID, To: bg, Recipient: cfg.Main, At: task.DoneAt.Add(-time.Second)}}
	s.noteToldSignals(t.Context(), bg, msg, moved)
	failSupervisionIf(t, s.independentRetry(t.Context(), bg, task), "stale delivery authorized a new failure")
	moved[0].At = *task.DoneAt
	s.noteToldSignals(t.Context(), bg, msg, moved)
	f.setFailStart(nil)
	_, err := runJSON(t, s, bg, "task_retry", args)
	requireSupervisionOK(t, err)
	waitFor(t, "retried worker", func() bool { return len(todoNow(s, task.ID).Agents) == 1 && !s.tasks.starts.TaskStartOnWay(task.ID) })
	_, err = runJSON(t, s, bg, "task_retry", args)
	failSupervisionIf(t, err == nil || len(f.noticesTo(cfg.Main)) != 0 || len(f.noticesTo(bg)) != 1, "duplicate retry or Main wake")
}

func TestIndependentKeptTerminalWaitsForOwner(t *testing.T) {
	for _, code := range []string{proto.CodeShellWaiting, proto.CodeAgentStartStalled} {
		t.Run(code, func(t *testing.T) {
			ctx := t.Context()
			s, f := independentFixture(t)
			task, p := remedyingTask(t, s, f, keptRefusal(code))
			bg := independentDelivery(t, s, f, task, sigFailed).BackgroundSupervisor
			s.remedyTurnEnded(ctx, bg)
			failSupervisionIf(t, todoNow(s, task.ID).DoneAt != nil || remedyState(t, s, p.ID).State != remedying || len(f.noticesTo("conv1")) != 0, "the reviewer ended the start or woke Main")
			failSupervisionIf(t, !slices.Contains(remedyHistory(t, s, task.ID), feedNotice), "missing terminal instructions")
			for _, tool := range []string{"task_retry", "task_start_keys", "task_start_screen"} {
				_, err := runJSON(t, s, bg, tool, map[string]any{"todo_id": task.ID, "reason": "retry", "keys": []string{"enter"}})
				failSupervisionIf(t, err == nil, "reviewer used %s", tool)
			}
			retry := func(want int, code string, duplicate bool) {
				t.Helper()
				before, history := *remedyState(t, s, p.ID), remedyHistory(t, s, task.ID)
				status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+task.ID+"/retry", "en", "")
				current, _ := body["todo"].(map[string]any)
				failSupervisionIf(t, status != want || code != "" && body["code"] != code || want == 200 && current["id"] != task.ID, "retry returned %d %v", status, body)
				if want == 409 || duplicate {
					failSupervisionIf(t, *remedyState(t, s, p.ID) != before || !slices.Equal(history, remedyHistory(t, s, task.ID)) || len(f.started()) != 1 || todoNow(s, task.ID).DoneAt != nil, "a refused or duplicate retry changed the task")
					failSupervisionIf(t, s.tasks.starts.TaskStartOnWay(task.ID) != duplicate, "retry changed the active claim")
				}
			}
			f.mu.Lock()
			saved := f.devices
			f.devices = []Device{{ID: "box", Name: "box"}, {ID: "server", Name: "server", Online: true, Reachable: true}}
			f.mu.Unlock()
			retry(409, "", false)
			f.mu.Lock()
			f.devices, f.failStart = saved, nil
			f.mu.Unlock()
			original := *remedyState(t, s, p.ID)
			requireSupervisionOK(t, s.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) { pt.Start.Until = time.Now().Add(-time.Second) }))
			retry(409, "start_tab_gone", false)
			requireSupervisionOK(t, s.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) { pt.Start.Until, pt.Start.Pane = original.Until, "other" }))
			retry(409, "start_tab_gone", false)
			requireSupervisionOK(t, s.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) { pt.Start = &original }))
			entered, gate := make(chan struct{}, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			f.beforeNodeCall(DeviceSessionStart, func(context.Context, DeviceCall) error { entered <- struct{}{}; <-gate; return nil })
			retry(200, "", false)
			waitSignal(t, entered, "owner retry at the node")
			retry(200, "", true)
			release()
			waitFor(t, "owner resumed the same task", func() bool { return len(todoNow(s, task.ID).Agents) == 1 && !s.tasks.starts.TaskStartOnWay(task.ID) })
			failSupervisionIf(t, len(f.started()) != 2 || f.started()[1]["in_pane"] != "w1:p2" || remedyState(t, s, p.ID).By != "user" || remedyState(t, s, p.ID).Attempt != 1, "owner did not resume exactly once in the same terminal")
		})
	}
}

func TestIndependentSupervisorDispatchAndReview(t *testing.T) {
	ctx := t.Context()
	s, f := independentFixture(t)
	task := dispatchReviewTask(t, s, f)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "Completed the repair and verified the tests.", 0)
	cfg := independentDelivery(t, s, f, task, sigReview)
	bg := cfg.BackgroundSupervisor
	for _, kind := range []string{sigFailed, sigEscalated, sigAsk, sigDecisionReply, sigStuckEscalated} {
		failSupervisionIf(t, s.digestTarget(ctx, cfg, superviseSignal{Todo: task.ID, Kind: kind}) != cfg.Main, "stole %s", kind)
	}
	for _, kind := range []string{sigStarted, sigInterrupted, sigStalled, sigTimedOut, sigStuck, sigOrphaned, sigNoProgress, sigRecovered, sigReport, sigReviewNudge, sigOutageRecovery} {
		failSupervisionIf(t, s.digestTarget(ctx, cfg, superviseSignal{Todo: task.ID, Kind: kind}) != bg, "Main took %s", kind)
	}
	g := superviseSignal{Todo: task.ID, Kind: sigReview}
	failSupervisionIf(t, s.recheckDigestTarget(ctx, cfg, g) != bg, "queue recheck moved review to Main")
	now := time.Now()
	s.background.Denied(func() time.Time { return now }, "task_review", "", nil)
	to, held := s.applyBackgroundBreaker(ctx, cfg, bg, g, now)
	failSupervisionIf(t, to != "" || !held.NotBefore.After(now) || held.Breaker != nil, "a blocked review fell back or was lost")
	cur := todoNow(s, task.ID)
	failSupervisionIf(t, cur.Origin != cfg.Main || supervisorOf(cur) != cfg.Main, "task changed ownership")
	cur.Supervision.Supervisor, cur.Supervision.SupervisorSource = "lead", "explicit"
	failSupervisionIf(t, s.backgroundSupervises(ctx, bg, cur), "a delivery grant survived transfer")
	res, err := runJSON(t, s, bg, "task_review", map[string]any{"todo_id": task.ID, "verdict": "accepted", "note": "verified repair", "checks": completeReviewChecks(todoNow(s, task.ID))})
	failSupervisionIf(t, err != nil || !strings.Contains(res, "accepted and closed"), "review: %s %v", res, err)
	settleService(t, s)
	failSupervisionIf(t, len(f.noticesTo(cfg.Main)) != 0 || len(f.noticesTo(bg)) != 1, "duplicate follow-up")
	failSupervisionIf(t, modelRecordOf(t, s, models.PurposeMain).Binding.Model != "main-model", "main binding changed")
	t.Log("independent review accepted the task, Main received zero supervision sends")
}

func TestIndependentSupervisorUnavailableKeepsReview(t *testing.T) {
	s, f := newQuietService(t)
	s.noBackground = false
	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main_supervises_own_tasks":false}`)
	failSupervisionIf(t, w.Code != 200, "selection failed: %d", w.Code)
	task := dispatchReviewTask(t, s, f)
	failed := make(chan struct{}, 1)
	f.mu.Lock()
	f.onAssistantSend = func(f *fakeHub, a map[string]any) {
		if id, _ := a["session_id"].(string); id == "" {
			f.failAssistant = errors.New("unavailable")
			select {
			case failed <- struct{}{}:
			default:
			}
		}
	}
	f.mu.Unlock()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "Completed the repair.", 0)
	waitSignal(t, failed, "independent reviewer launch")
	s.supervise.digestMu.Lock()
	s.supervise.digestMu.Unlock()
	failSupervisionIf(t, len(f.noticesTo("conv1")) != 0, "Main ran the review on a failed start")
	f.mu.Lock()
	f.failAssistant, f.onAssistantSend = nil, nil
	f.mu.Unlock()
	bg := withBackgroundBG1(t, s, f)
	waitFor(t, "recovered review", func() bool { return len(f.noticesTo(bg)) > 0 })
	failSupervisionIf(t, !s.legacyBackgroundNotice(t.Context(), bg, task.ID) || len(f.noticesTo(bg)) != 1 || len(f.noticesTo("conv1")) != 0, "missing or duplicate review")
}

func TestMainSupervisesWithoutStartingBackground(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	ctx := context.Background()
	if got := s.settings(ctx).BackgroundSupervisor; got != "" {
		t.Fatalf("the background supervisor %q was made before anything was for it", got)
	}
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了，PR https://github.com/o/r/pull/7 已合并", 0)
	waitFor(t, "main's supervision message", func() bool { return len(f.noticesTo("conv1")) == 1 })
	n := f.noticesTo("conv1")[0]
	for _, want := range []string{"📋 督办", "待逐项复核，不代表完成", "pull/7"} {
		if !strings.Contains(n, want) {
			t.Errorf("main's message lacks %q:\n%s", want, n)
		}
	}
	if got := s.settings(ctx).BackgroundSupervisor; got != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("a background supervisor %q was started for a new task", got)
	}
	if cur := todoNow(s, todo.ID); cur.Origin != "conv1" || cur.Supervision.Supervisor != "conv1" {
		t.Fatalf("the task moved: origin %q, supervisor %q", cur.Origin, cur.Supervision.Supervisor)
	}
	review := func(self, verdict, note string) (string, error) {
		args := map[string]any{"todo_id": todo.ID, "verdict": verdict, "note": note}
		if verdict == reviewAccepted {
			args["checks"] = completeReviewChecks(todoNow(s, todo.ID))
		}
		return runJSON(t, s, self, "task_review", args)
	}
	if _, err := review("conv2", "rework", "x"); err == nil {
		t.Fatal("another side conversation reviewed the task")
	}
	if res, err := review("conv1", "rework", "补测试"); err != nil || !strings.Contains(res, "Rework round 1") {
		t.Fatalf("main's first rework: %s %v", res, err)
	}
	if sent := sentToAgent(f); len(sent) != 1 || !strings.Contains(sent[0], "补测试") {
		t.Fatalf("sent to the agent: %q", sent)
	}
	if res, err := review("conv1", "rework", "再补深色截图"); err != nil || !strings.Contains(res, "Rework round 2") {
		t.Fatalf("the main conversation's rework: %s %v", res, err)
	}
	res, err := review("conv1", "accepted", "已合并，测试补了")
	failSupervisionIf(t, err != nil || !strings.Contains(res, "accepted and closed"), "main's accept: %s %v", res, err)
	done := todoNow(s, todo.ID)
	if done.DoneAt == nil || done.Supervision.State != reviewAccepted || done.Supervision.Supervisor != "conv1" || done.Origin != "conv1" {
		t.Fatalf("accepted: %+v %+v", done, done.Supervision)
	}
	items, _, err := s.feed(ctx, "conv1", time.Time{})
	requireSupervisionOK(t, err)
	var accepted bool
	by := map[string]string{} // each review's author, by its note
	for _, it := range items {
		var body reviewFeedBody
		if it.Kind != feedReview || it.Ref != todo.ID || json.Unmarshal(it.Body, &body) != nil {
			continue
		}
		by[body.Note] = body.By
		accepted = accepted || body.Verdict == reviewAccepted
	}
	failSupervisionIf(t, !accepted, "the main conversation's feed has no accepted review: %+v", items)
	failSupervisionIf(t, by["补测试"] != "" || by["已合并，测试补了"] != "" || by["再补深色截图"] != "", "main wrote each review: %+v", by)
	if tasks := s.snapshotTasks(ctx, ""); len(tasks) != 1 || tasks[0].ID != todo.ID || !strings.Contains(tasks[0].Health, "已验收") {
		t.Fatalf("the snapshot's tasks: %+v", tasks)
	}
	settleService(t, s)
	if got := f.noticesTo("conv1"); len(got) != 1 {
		t.Fatalf("the acceptance took another turn of main: %q", got)
	}
}
func TestBackgroundReviewIsLimitedToLegacyNotices(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	withBackgroundBG1(t, s, f)
	review := func() (string, error) {
		return runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "legacy closeout", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	}
	if _, err := review(); err == nil {
		t.Fatal("the legacy background supervisor accepted a new task it was never notified about")
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil {
		t.Fatalf("the unauthorized review closed the new task: %+v", got)
	}
	tellLegacyBackground(t, s, f, todo.ID, "bg1")
	failSupervisionIf(t, len(conversationStarts(f)) != 0, "delivering an old notice started a replacement background supervisor")
	if res, err := review(); err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("the old background supervisor could not finish its notified task: %s %v", res, err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt == nil || got.Supervision.State != reviewAccepted {
		t.Fatalf("the legacy task did not close: %+v", got)
	}
	settleService(t, s)
}
func TestNoMainBackgroundOriginNoticeDoesNotGrantCloseout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		queued      bool
		restoreMain bool
	}{
		{name: "direct"},
		{name: "queued", queued: true},
		{name: "queued_restore_main", queued: true, restoreMain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
			s, f := newQuietServiceOn(t, st)
			secretary(f)
			f.known["bg1"] = true
			status := proto.StatusIdle
			if tc.queued {
				status = proto.StatusWorking
			}
			f.setSessions("server", proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: status})
			setSettings(t, s, func(v *Settings) {
				v.Main = ""
				v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server"
			})
			if _, err := runJSON(t, s, "bg1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001", "text": "把周报数据拉一下",
				"task": map[string]any{"title": "拉周报数据", "done_when": []string{"表格链接贴回来"}}}); err != nil {
				t.Fatal(err)
			}
			todo := onlyTodo(s)
			if todo.Origin != "bg1" || todo.Supervision == nil || todo.Supervision.Supervisor != "" {
				t.Fatalf("the no-main dispatch changed provenance: %+v %+v", todo, todo.Supervision)
			}
			if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
				v.State = reviewPending
				return true
			}); err != nil {
				t.Fatal(err)
			}
			s.signal(superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "no-main-origin-review", At: time.Now()})
			if tc.queued {
				waitFor(t, "the no-main Origin queue", func() bool { return s.queuedFor("bg1") == 1 })
			} else {
				waitFor(t, "the no-main Origin notification", func() bool {
					return strings.Contains(strings.Join(f.noticesTo("bg1"), "\n"), todo.ID)
				})
			}
			if tc.queued {
				s.relays.mu.Lock()
				raw := s.relays.st.Queue["bg1"][0].Signals
				s.relays.mu.Unlock()
				queued, structured := decodeDigestSignals(raw)
				failSupervisionIf(t, !structured || len(queued) != 1 || !queued[0].OriginOnly, "the no-main route was not persisted with its queued signal: %+v", queued)
			}
			if tc.restoreMain {
				setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
				if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
					v.Supervisor = "conv1"
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.queued {
				simulateSupervisionRestart(t, s)
			}
			current := todoNow(s, todo.ID)
			if s.backgroundSupervises(context.Background(), "bg1", current) {
				t.Error("the no-main Origin fallback became background acceptance authority")
			}
			res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "origin is not acceptance", "checks": completeReviewChecks(current)})
			if err == nil {
				t.Errorf("the Origin fallback accepted its own task: %s", res)
			}
			if got := todoNow(s, todo.ID); got.DoneAt != nil {
				t.Errorf("the unauthorized Origin review closed the task: %+v", got)
			}
			settleService(t, s)
		})
	}
}
func TestNoMainPendingReviewAfterRehomeDoesNotGrantCloseout(t *testing.T) {
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f := newQuietServiceOn(t, st)
	secretary(f)
	f.known["bg1"] = true
	f.setSessions("server", proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) {
		v.Main = ""
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server"
	})
	if _, err := runJSON(t, s, "bg1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001", "text": "把周报数据拉一下",
		"task": map[string]any{"title": "拉周报数据", "done_when": []string{"表格链接贴回来"}}}); err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	ctx := context.Background()
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewPending; return true }); err != nil {
		t.Fatal(err)
	}
	setSuperviseTimingsForTest(s, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
	s.signal(superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "pending-through-rehome", At: time.Now()})
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Supervisor = "conv1"; return true }); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	setSuperviseTimingsForTest(s, superviseTimings{gather: 1, every: 1, urgent: time.Hour})
	s.sendDigest(ctx)
	current := todoNow(s, todo.ID)
	if s.backgroundSupervises(ctx, "bg1", current) {
		t.Error("a pending no-main signal acquired acceptance authority through rehome")
	}
	res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "origin is not acceptance", "checks": completeReviewChecks(current)})
	if err == nil {
		t.Errorf("the rehomed pending Origin review accepted its own task: %s", res)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil {
		t.Errorf("the unauthorized rehomed Origin review closed the task: %+v", got)
	}
	settleService(t, s)
}
func TestPreUpgradeNoMainQueueDoesNotGainGrantAfterRehome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		handover bool
	}{
		{name: "supervisor_rehome"},
		{name: "origin_handover", handover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
			s, f := newQuietServiceOn(t, st)
			secretary(f)
			f.known["bg1"] = true
			f.setSessions("server", proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
			setSettings(t, s, func(v *Settings) {
				v.Main = ""
				v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server"
			})
			if _, err := runJSON(t, s, "bg1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001", "text": "把周报数据拉一下",
				"task": map[string]any{"title": "拉周报数据", "done_when": []string{"表格链接贴回来"}}}); err != nil {
				t.Fatal(err)
			}
			todo := onlyTodo(s)
			ctx := context.Background()
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewPending; return true }); err != nil {
				t.Fatal(err)
			}
			g := superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "pre-origin-only-queue", At: time.Now()}
			if n := s.queueRelay("bg1", relayMsg{From: superviseTool, Tool: superviseTool, Text: "old no-main Origin review", Signals: encodeDigestSignals([]superviseSignal{g}), At: g.At}); n != 1 {
				t.Fatalf("queue the pre-upgrade Origin notice: %d", n)
			}
			setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
			if tc.handover {
				setSettings(t, s, func(v *Settings) { v.Main = "bg1" })
				if moved := s.handOverMainTasks(ctx, "bg1", "conv1"); moved != 1 {
					t.Fatalf("the production main handover moved %d tasks", moved)
				}
				setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
			} else if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Supervisor = "conv1"; return true }); err != nil {
				t.Fatal(err)
			}
			simulateSupervisionRestart(t, s)
			current := todoNow(s, todo.ID)
			failSupervisionIf(t, tc.handover && (current.Origin != "conv1" || current.Supervision.Supervisor != "conv1"), "the production handover did not move Origin and Supervisor: %+v", current)
			if s.backgroundSupervises(ctx, "bg1", current) {
				t.Error("a pre-upgrade no-main queue became acceptance authority after rehome")
			}
			res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "origin is not acceptance", "checks": completeReviewChecks(current)})
			if err == nil {
				t.Errorf("the pre-upgrade Origin queue accepted its own task: %s", res)
			}
			if got := todoNow(s, todo.ID); got.DoneAt != nil {
				t.Errorf("the unauthorized pre-upgrade Origin review closed the task: %+v", got)
			}
			settleService(t, s)
		})
	}
}
func TestNoMainAskFallbackDoesNotGrantCloseout(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	s := e.s
	ctx := context.Background()
	setSuperviseTimingsForTest(s, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
	e.f.known["bg1"] = true
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.listed("server", convs...)
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	todo := e.todo
	todo.Origin = "bg1"
	putTodo(s, todo)
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Supervisor = ""; return true }); err != nil {
		t.Fatal(err)
	}
	e.raise(askQuestion("ix_no_main_origin", "worker-1"))
	waitFor(t, "the ask routed to main", func() bool {
		ix, ok := e.shown("ix_no_main_origin")
		return ok && ix.Delegating
	})
	var routed superviseSignal
	waitFor(t, "the routed ask signal", func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		for _, g := range s.supervise.pending {
			if g.Kind == sigAsk {
				routed = g
				return true
			}
		}
		return false
	})
	failSupervisionIf(t, routed.To != "conv1", "the ask did not retain its original main rung: %+v", routed)
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	convs = []proto.Session{{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}}
	e.listed("server", convs...)
	setSuperviseTimingsForTest(s, superviseTimings{gather: 1, every: 1, urgent: time.Hour})
	s.sendDigest(ctx) // conv1 is gone: the actual delivery falls back to Origin=bg1 while To stays conv1
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewPending; return true }); err != nil {
		t.Fatal(err)
	}
	current := todoNow(s, todo.ID)
	if s.backgroundSupervises(ctx, "bg1", current) {
		t.Error("the no-main ask fallback became background acceptance authority")
	}
	res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "origin is not acceptance", "checks": completeReviewChecks(current)})
	if err == nil {
		t.Errorf("the ask Origin fallback accepted its own task: %s", res)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil {
		t.Errorf("the unauthorized ask-fallback review closed the task: %+v", got)
	}
	e.settle()
}
func TestNoMainFailedStartNoticeDoesNotGrantCloseout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		queued  bool
		restart bool
	}{
		{name: "direct"},
		{name: "queued_restore_main", queued: true, restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
			s, f := newQuietServiceOn(t, st)
			secretary(f)
			f.known["bg1"] = true
			status := proto.StatusIdle
			if tc.queued {
				status = proto.StatusWorking
			}
			f.setSessions("server", proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: status})
			setSettings(t, s, func(v *Settings) {
				v.Main = ""
				v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server"
			})
			setSuperviseTimingsForTest(s, superviseTimings{gather: 1, every: 1, urgent: time.Hour})
			todo := Todo{ID: "todo_no_main_failed", Title: "A start that failed", Origin: "bg1"}
			putTodo(s, todo)
			ctx := context.Background()
			s.taskStartFailed(ctx, todo, "box", nil, "runtime unavailable")
			s.sendDigest(ctx)
			if tc.queued {
				if got := s.queuedFor("bg1"); got != 1 {
					t.Fatalf("the failed-start notice did not queue: %d", got)
				}
				s.relays.mu.Lock()
				raw := s.relays.st.Queue["bg1"][0].Signals
				s.relays.mu.Unlock()
				queued, structured := decodeDigestSignals(raw)
				if !structured || len(queued) != 1 || !queued[0].OriginOnly {
					t.Errorf("the no-main failed-start route was not persisted: %+v", queued)
				}
			}
			setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
				v.Supervisor, v.State = "conv1", reviewPending
				v.DoneWhen = []string{"the start is recovered"}
				return true
			}); err != nil {
				t.Fatal(err)
			}
			if tc.restart {
				simulateSupervisionRestart(t, s)
			}
			current := todoNow(s, todo.ID)
			if s.backgroundSupervises(ctx, "bg1", current) {
				t.Error("the no-main failed-start notice became background acceptance authority")
			}
			res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "origin is not acceptance", "checks": completeReviewChecks(current)})
			if err == nil {
				t.Errorf("the failed-start Origin fallback accepted its own task: %s", res)
			}
			if got := todoNow(s, todo.ID); got.DoneAt != nil {
				t.Errorf("the unauthorized failed-start review closed the task: %+v", got)
			}
			settleService(t, s)
		})
	}
}

type visibleBackgroundSend struct {
	Hub
	started, release chan struct{}
	once             sync.Once
}

func (h *visibleBackgroundSend) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	res, err := h.Hub.DeviceCall(ctx, p)
	if err != nil || p.Method != DeviceAssistantSend {
		return res, err
	}
	var v struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(p.Params, &v); err != nil {
		return nil, err
	}
	if v.SessionID == "bg1" {
		h.once.Do(func() { close(h.started) })
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return res, nil
}
func TestLegacyBackgroundReviewWaitsForVisibleNoticeGrant(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	withBackgroundBG1(t, s, f)
	h := &visibleBackgroundSend{Hub: f, started: make(chan struct{}), release: make(chan struct{})}
	setHub(s, h)
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(h.release) }) }
	defer unblock()
	s.signal(superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "legacy-notice", To: "bg1", Minutes: 50, At: time.Now()})
	select {
	case <-h.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the legacy notice did not become visible")
	}
	args := map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "legacy closeout", "checks": completeReviewChecks(todoNow(s, todo.ID))}
	result := make(chan error, 1)
	go func() {
		_, err := runJSON(t, s, "bg1", "task_review", args)
		result <- err
	}()
	var err error
	completed := false
	select {
	case err = <-result:
		completed = true
	case <-time.After(50 * time.Millisecond):
	}
	failSupervisionIf(t, completed, "the visible notice's review completed before its send returned: %v", err)
	unblock()
	select {
	case err = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("the legacy review did not finish after the notice send returned")
	}
	failSupervisionIf(t, err != nil, "the visible legacy notice could not be accepted: %v", err)
	if got := todoNow(s, todo.ID); got.DoneAt == nil || got.Supervision.State != reviewAccepted {
		t.Fatalf("the legacy task did not close: %+v", got)
	}
	settleService(t, s)
}
func TestRehomeKeepsLegacyBackgroundCloseout(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	withBackgroundBG1(t, s, f)
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
		v.Supervisor = "bg1"
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.backfillPlanSupervisors(context.Background())
	if got := todoNow(s, todo.ID).Supervision.Supervisor; got != "bg1" {
		t.Fatalf("rehome took the legacy background task to %q", got)
	}
	res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "legacy closeout", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	failSupervisionIf(t, err != nil || !strings.Contains(res, "accepted and closed"), "the rehomed legacy background task cannot close: %s %v", res, err)
}
func TestLegacyBackgroundGrantReadsFormerNULKey(t *testing.T) {
	grants := map[string]bool{"bg1\x00todo_legacy": true}
	failSupervisionIf(t, !legacyBackgroundGrant(grants, "bg1", "todo_legacy"), "the former in-memory NUL key no longer authorizes its legacy closeout")
	if legacyBackgroundGrant(grants, "bg1", "todo_other") || legacyBackgroundGrant(grants, "other", "todo_legacy") {
		t.Fatal("legacy key compatibility leaked a grant to another task or conversation")
	}
}
func TestLegacyBackgroundNoticeSurvivesRestart(t *testing.T) {
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newBackgroundServiceOn(t, st)
	withBackgroundBG1(t, s, f)
	tellLegacyBackground(t, s, f, todo.ID, "bg1")
	s.relays.mu.Lock()
	persisted := legacyBackgroundGrant(s.relays.st.LegacyBackground, "bg1", todo.ID)
	s.relays.mu.Unlock()
	failSupervisionIf(t, !persisted, "the delivered legacy notice was not persisted")
	var stored relayState
	if ok, err := s.store().Setting(context.Background(), relayKey, &stored); err != nil || !ok || !legacyBackgroundGrant(stored.LegacyBackground, "bg1", todo.ID) {
		t.Fatalf("the legacy grant was not stored: ok=%v err=%v grants=%+v", ok, err, stored.LegacyBackground)
	}
	s.supervise.mu.Lock()
	s.supervise.legacyBackground = map[string]bool{}
	s.supervise.mu.Unlock()
	s.relays.mu.Lock()
	s.relays.loaded = false
	s.relays.mu.Unlock()
	res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "after restart", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	failSupervisionIf(t, err != nil || !strings.Contains(res, "accepted and closed"), "a persisted legacy notice did not authorize closeout after restart: %s %v", res, err)
}
func TestLegacyBackgroundQueuedNoticeSurvivesRestart(t *testing.T) {
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newBackgroundServiceOn(t, st)
	withBackgroundBG1(t, s, f)
	legacyText := "1. 任务「整理材料」（" + todo.ID + "）：待逐项复核，不代表完成；证据」（todo_unrelated）：说明"
	if n := s.queueRelay("bg1", relayMsg{Tool: superviseTool, Text: legacyText, At: time.Now()}); n != 1 {
		t.Fatalf("queue the legacy notice: %d", n)
	}
	structured := []superviseSignal{{Todo: "todo_structured", To: "bg1"}}
	if n := s.queueRelay("bg1", relayMsg{Tool: superviseTool, Text: "structured notice", Signals: encodeDigestSignals(structured), At: time.Now()}); n != 2 {
		t.Fatalf("queue the structured notice: %d", n)
	}
	s.supervise.mu.Lock()
	s.supervise.legacyBackground = map[string]bool{}
	s.supervise.mu.Unlock()
	s.relays.mu.Lock()
	s.relays.loaded = false
	s.relays.mu.Unlock()
	res, err := runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "queued before upgrade", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	failSupervisionIf(t, err != nil || !strings.Contains(res, "accepted and closed"), "a queued pre-upgrade notice did not authorize closeout: %s %v", res, err)
	for _, id := range []string{todo.ID, "todo_structured"} {
		if !s.legacyBackgroundNotice(context.Background(), "bg1", id) {
			t.Errorf("the actual notice subject %s lost its grant after restart", id)
		}
	}
	failSupervisionIf(t, s.legacyBackgroundNotice(context.Background(), "bg1", "todo_unrelated"), "an unrelated todo ID in the evidence became a closeout grant")
}
func TestBackgroundCannotReviewLeaderWorkerWithoutLegacyNotice(t *testing.T) {
	s, f := newQuietService(t)
	startTaskLeader(t, s, f)
	w := planWorker(t, s, f, nil)
	withBackgroundBG1(t, s, f)
	review := func() (string, error) {
		return runJSON(t, s, "bg1", "task_review", map[string]any{"todo_id": w.ID, "verdict": "accepted", "note": "legacy leader closeout", "checks": completeReviewChecks(todoNow(s, w.ID))})
	}
	if _, err := review(); err == nil {
		t.Fatal("the background leader fallback bypassed the legacy notice grant")
	}
	if got := todoNow(s, w.ID); got.DoneAt != nil {
		t.Fatalf("the unauthorized leader review closed the worker: %+v", got)
	}
	s.rememberLegacyBackground("bg1", []superviseSignal{{Todo: w.ID}})
	if res, err := review(); err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("the notified leader worker could not be closed out: %s %v", res, err)
	}
}
func TestExistingBackgroundStaysBuiltIn(t *testing.T) {
	s, _, _ := newBackgroundService(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	cfg := s.settings(ctx)
	failSupervisionIf(t, slices.Contains(cfg.Leaders, "bg1") || s.isLeader(ctx, "bg1") || s.supervises(ctx, "bg1"), "the background supervisor is a leader")
	failSupervisionIf(t, !slices.Contains(keptSessions(cfg, nil, nil, nil, nil, nil), SessionRef{MachineID: "server", SessionID: "bg1"}), "the background supervisor is not kept listed")
	if changed, err := s.archive().Set(ctx, "server", "bg1", true, titleByUser); !errors.Is(err, archive.ErrBackground) || changed || s.archive().Has("bg1") {
		t.Fatalf("archiving the background supervisor: changed=%t err=%v", changed, err)
	}
	if changed, err := s.archive().Set(ctx, "box", "s1", true, titleByUser); err == nil || changed || s.archive().Has("s1") {
		t.Fatalf("archiving without a store: changed=%t err=%v", changed, err)
	}
	raw, _ := json.Marshal([]string{"bg1"})
	if _, err := s.setLeaders(ctx, raw); err == nil || !strings.Contains(err.Error(), "background supervisor") {
		t.Fatalf("the background supervisor as a leader: %v", err)
	}
	if _, err := s.makeDirection(ctx, "bg1", "", "", ""); err == nil || !strings.Contains(err.Error(), "background supervisor") {
		t.Fatalf("the background supervisor as a direction: %v", err)
	}
}
func TestNoBackgroundSupervisorIsAnnounced(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	const said = "由后台督办对话"
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了", 0)
	waitFor(t, "main's supervision", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if got := s.settings(ctx).BackgroundSupervisor; got != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("background supervisor %q was created", got)
	}
	first := s.Context(ctx, ContextParams{SessionID: "conv1"})
	if strings.Contains(first.Text, said) || len(first.Receipts) != 0 {
		t.Fatalf("a background supervisor was announced:\n%s", first.Text)
	}
}

func TestBackgroundJobRouteAndCallerShareActiveSeatEligibility(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	off, old := false, time.Now().Add(-time.Hour)
	setSettings(t, s, func(v *Settings) {
		v.MainSupervisesOwnTasks = &off
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "bg1", "server", &old
	})
	f.setSessions("server", proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	main, _, private, allowed := s.JobRoute(ctx, "bg1")
	failSupervisionIf(t, main != "conv1" || private || !allowed, "background route: main=%q private=%v allowed=%v", main, private, allowed)
	cctx := context.WithValue(ctx, toolCallerKey{}, toolCaller{machine: "server", conversation: "bg1"})
	c := s.JobCaller(cctx)
	failSupervisionIf(t, !c.Background || c.Session == "", "background caller rejected: %+v", c)
	s.background.MarkRetired("bg1")
	_, _, private, _ = s.JobRoute(ctx, "bg1")
	failSupervisionIf(t, !private, "retired background remained routable")
	failSupervisionIf(t, s.JobCaller(cctx).Session != "", "retired background caller accepted")
}

func TestMainSupervisesOwnTasksDescriptionAndLegacyRoute(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	cfg := s.settings(context.Background())
	off := false
	cfg.MainSupervisesOwnTasks = &off
	cfg.BackgroundSupervisor = "legacy-background"
	if got := s.ownSupervisor(cfg); got != cfg.Main {
		t.Fatalf("ownSupervisor() = %q, want main %q", got, cfg.Main)
	}
	about := ""
	for _, setting := range s.ownSettings(t.Context()) {
		if setting.Key == "assistant.main_supervises_own_tasks" {
			about = setting.About
		}
	}
	for _, stale := range []string{"one built-in Persona conversation made on first use", "follows up every supervised task"} {
		failSupervisionIf(t, strings.Contains(about, stale), "setting still promises a route that does not exist: %q", about)
	}
	for _, want := range []string{"independent background conversation", "new tasks", "Existing assignments"} {
		failSupervisionIf(t, !strings.Contains(about, want), "setting description lacks %q: %q", want, about)
	}
	f.known["legacy-background"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "legacy-background", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) {
		v.MainSupervisesOwnTasks = &off
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "legacy-background", "server"
	})
	tellLegacyBackground(t, s, f, todo.ID, "legacy-background")
	res, err := runJSON(t, s, "legacy-background", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "finish the old notice", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	failSupervisionIf(t, err != nil || !strings.Contains(res, "accepted and closed"), "legacy background drain: %s %v", res, err)
	failSupervisionIf(t, len(conversationStarts(f)) != 0, "draining an old notice created a new background conversation")
}
func TestMainSupervisesOwnTasksSettingLeavesRouteWithMain(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	ctx := context.Background()
	if v := s.view(ctx, false); !v.MainSupervisesOwnTasks {
		t.Fatal("an untouched profile must report Main as the default supervisor")
	}
	w, v := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main_supervises_own_tasks":true,"background_supervisor":"conv2"}`)
	if w.Code != 200 || !v.MainSupervisesOwnTasks || v.BackgroundSupervisor != "" {
		t.Fatalf("PUT /api/v1/assistant: %d %s", w.Code, w.Body.String())
	}
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了", 0)
	waitFor(t, "the main conversation's message", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if n := f.noticesTo("conv1")[0]; strings.Contains(n, "后台督办") || !strings.Contains(n, "待逐项复核，不代表完成") {
		t.Fatalf("the main conversation's message:\n%s", n)
	}
	if got := s.settings(ctx).BackgroundSupervisor; got != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("a background supervisor %q was made with the setting on", got)
	}
	off := false
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &off })
	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "补测试"}); err != nil {
		t.Fatal(err)
	}
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "补了测试", 0)
	waitFor(t, "main's second message", func() bool { return len(f.noticesTo("conv1")) == 2 })
	if got := s.settings(ctx).BackgroundSupervisor; got != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("a background supervisor %q was made with the setting off", got)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt != nil || cur.Supervision.Supervisor != "conv1" {
		t.Fatalf("the task changed with the setting: %+v %+v", cur, cur.Supervision)
	}
}
func TestBackgroundSupervisorThatCannotStartFallsBackToMain(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	f.mu.Lock()
	f.onAssistantSend = func(f *fakeHub, a map[string]any) {
		f.failAssistant = nil
		if id, _ := a["session_id"].(string); id == "" {
			f.failAssistant = errors.New("claude is not signed in")
		}
	}
	f.mu.Unlock()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了", 0)
	waitFor(t, "the main conversation's message", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if n := f.noticesTo("conv1")[0]; !strings.Contains(n, "待逐项复核，不代表完成") || strings.Contains(n, "你是后台督办对话") {
		t.Fatalf("the main conversation's message:\n%s", n)
	}
	if got := s.settings(ctx).BackgroundSupervisor; got != "" {
		t.Fatalf("a background supervisor %q is kept though it did not start", got)
	}
	if id, _ := s.ensureBackground(ctx); id != "" {
		t.Fatalf("the start was tried again at once: %q", id)
	}
}
func TestBackgroundSupervisorGoneMovesItsQueueToMain(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC()
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "gone1", "server", &old
	})
	g := superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "k1", Minutes: 50, At: time.Now()}
	b := &s.supervise
	b.mu.Lock()
	b.init()
	b.setQueuedLocked("gone1", []superviseSignal{g})
	b.sent[g.id()] = g.Key
	b.mu.Unlock()
	if s.queueRelay("gone1", relayMsg{From: superviseTool, Tool: superviseTool, Text: "📋 督办", At: time.Now().UTC()}) == 0 {
		t.Fatal("could not queue for the old background supervisor")
	}
	s.backgroundStranded(ctx)
	failSupervisionIf(t, s.queuedFor("gone1") != 0, "the old background supervisor's queue was kept")
	waitFor(t, "the signal told again to main", func() bool {
		for _, n := range f.noticesTo("conv1") {
			if strings.Contains(n, "50 分钟没有进展") {
				return true
			}
		}
		return false
	})
	failSupervisionIf(t, len(conversationStarts(f)) != 0, "a replacement background supervisor was started")
	if got := f.noticesTo("gone1"); len(got) != 0 {
		t.Fatalf("something was sent to the conversation that is gone: %q", got)
	}
}
func TestDigestToWithBackgroundSupervisor(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	ctx := context.Background()
	f.known["lead1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server"
	})
	led, err := s.createTodo(ctx, "主管的任务", "", "lead1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, led.ID, "lead1", []string{"做完"}, 30)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	sided, err := s.createTodo(ctx, "别的对话的任务", "", "side1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, sided.ID, "side1", []string{"做完"}, 30)
	waits, err := s.createTodo(ctx, "别的对话等用户的任务", "", "side1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, waits.ID, "side1", []string{"做完"}, 30)
	if _, _, err := s.updateSupervision(ctx, waits.ID, func(v *Supervision) bool { v.State = reviewNeedsUser; return true }); err != nil {
		t.Fatal(err)
	}
	for conv, want := range map[string]string{"side1": "side1", "bg1": "conv1", "gone": "conv1"} {
		if got, ok := s.defaultPlanSupervisor(ctx, conv, ""); !ok || got != want {
			t.Errorf("a task %s plans is supervised by %q %v, want %q", conv, got, ok, want)
		}
	}
	cfg := s.settings(ctx)
	for _, kind := range []string{sigReview, sigReport, sigStalled, sigIdle, sigUnjudged, sigNeedsYou, sigInterrupted, sigOrphaned, sigOverdue, sigParkedDue, sigInbox, sigRecheck, sigUndecidable, sigOwnerCannot, sigFailed, sigStarted, sigEscalated} {
		failSupervisionIf(t, s.digestTo(ctx, cfg, superviseSignal{Todo: todo.ID, Kind: kind}) != "conv1", "default %s bypassed Main", kind)
	}
	for _, c := range []struct {
		name string
		g    superviseSignal
		want string
	}{
		{"a leader stuck", superviseSignal{Todo: led.ID, Kind: sigLeaderStuck}, "conv1"},
		{"a leader's review", superviseSignal{Todo: led.ID, Kind: sigReview}, "lead1"},
		{"a side conversation's review", superviseSignal{Todo: sided.ID, Kind: sigReview}, "conv1"},
		{"a side conversation's task waiting for the user", superviseSignal{Todo: waits.ID, Kind: sigIdle}, "conv1"},
		{"a card's rung", superviseSignal{Todo: led.ID, Kind: sigAsk, To: "lead1"}, "lead1"},
		{"a card raised to the main conversation", superviseSignal{Todo: led.ID, Kind: sigAsk, To: "conv1"}, "conv1"},
		{"a task leader's decision for the main conversation", superviseSignal{Todo: todo.ID, Kind: sigDecide, To: "conv1"}, "conv1"},
		{"a task leader's decision for a leader", superviseSignal{Todo: led.ID, Kind: sigDecide, To: "lead1"}, "lead1"},
		{"a task that is gone", superviseSignal{Todo: "none", Kind: sigReview}, "conv1"},
	} {
		if got := s.digestTo(ctx, cfg, c.g); got != c.want {
			t.Errorf("%s goes to %q, want %q", c.name, got, c.want)
		}
	}
	on := true
	off := cfg
	off.MainSupervisesOwnTasks = &on
	moved := cfg
	moved.BackgroundSupervisorMachineID = "laptop"
	for name, c := range map[string]Settings{"off": off, "moved": moved} {
		if got := s.digestTo(ctx, c, superviseSignal{Todo: todo.ID, Kind: sigReview}); got != "conv1" {
			t.Errorf("%s: a review goes to %q", name, got)
		}
		if got := s.digestTo(ctx, c, superviseSignal{Todo: todo.ID, Kind: sigAsk, To: "bg1"}); got != "conv1" {
			t.Errorf("%s: a card held by the background supervisor goes to %q", name, got)
		}
	}
}
func TestAsksOfMainSupervisedTasksUseMainLadder(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	e.s.noBackground = false
	e.f.known["bg1"] = true
	convs := []proto.Session{{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}}
	e.listed("server", convs...)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	if _, _, err := e.s.updateSupervision(ctx, e.todo.ID, func(v *Supervision) bool { v.Supervisor = "conv1"; return true }); err != nil {
		t.Fatal(err)
	}
	if ladder, _, _, ok := e.s.askLadder(ctx, proto.Interaction{MachineID: "mac", SessionID: "worker-1", Kind: proto.IxQuestion}); !ok || !slices.Equal(ladder, []string{"conv1"}) {
		t.Fatalf("ladder = %v %v", ladder, ok)
	}
	if _, _, _, ok := e.s.askLadder(ctx, proto.Interaction{MachineID: "server", SessionID: "bg1", Kind: proto.IxQuestion}); ok {
		t.Fatal("the background supervisor's own cards are routed")
	}
	e.raise(askPermission("ix1", "worker-1"))
	n := e.noticeWith("conv1", "interaction_id=ix1")
	failSupervisionIf(t, !strings.Contains(n, "先交给你处理"), "main's card message:\n%s", n)
	e.settle()
	if got := e.pushesOf("ix1"); got != 0 {
		t.Fatalf("the user was pushed %d times", got)
	}
	if _, ok := e.s.fleet.cards.AnswersFrom("ix1", "conv1", true); !ok {
		t.Fatal("main may not answer its card")
	}
	if _, ok := e.s.fleet.cards.AnswersFrom("ix1", "lead1", false); ok {
		t.Fatal("a leader may answer a card of a task that is not its own")
	}
	res, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": e.todo.ID, "reason": "要推到远端分支，需要你同意", "recommend": "允许"})
	failSupervisionIf(t, err != nil || !strings.Contains(res, "1 card(s)"), "escalate: %s %v", res, err)
	waitFor(t, "the push", func() bool { return e.pushesOf("ix1") == 1 })
	e.raise(askPermission("ix2", "worker-2"))
	e.noticeWith("conv1", "interaction_id=ix2")
	e.s.askTick(time.Now().Add(2 * askHoldFor))
	e.noticeWith("conv1", "再交给你处理")
	e.settle()
	if got := e.pushesOf("ix2"); got != 0 {
		t.Fatalf("the unhandled card was pushed %d times", got)
	}
	on := true
	setSettings(t, e.s, func(v *Settings) { v.MainSupervisesOwnTasks = &on })
	if ladder, _, _, ok := e.s.askLadder(ctx, proto.Interaction{MachineID: "mac", SessionID: "worker-1", Kind: proto.IxQuestion}); !ok || !slices.Equal(ladder, []string{"conv1"}) {
		t.Fatalf("with the setting on the ladder = %v %v", ladder, ok)
	}
}
func TestBackgroundSupervisorAloneDoesNotRouteAsks(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	e.s.noBackground = false
	e.f.known["bg1"] = true
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "bg1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
	}
	e.listed("server", convs...)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	if ladder, _, _, ok := e.s.askLadder(ctx, proto.Interaction{MachineID: "mac", SessionID: "worker-1", Kind: proto.IxQuestion}); !ok || !slices.Equal(ladder, []string{"conv1"}) {
		t.Fatalf("ladder = %v %v, want [conv1]", ladder, ok)
	}
	if _, _, _, ok := e.s.askLadder(ctx, proto.Interaction{MachineID: "server", SessionID: "bg1", Kind: proto.IxQuestion}); ok {
		t.Fatal("the background supervisor's own cards are routed")
	}
	e.raise(askPermission("ix1", "worker-1"))
	n := e.noticeWith("conv1", "interaction_id=ix1")
	failSupervisionIf(t, !strings.Contains(n, "signal=ask"), "main's notice lacks signal=ask:\n%s", n)
	e.settle()
	failSupervisionIf(t, !e.lastShown("ix1").Delegating || e.pushesOf("ix1") != 0, "non-owner permission pushed to the owner instead of routing")
	if len(e.f.noticesTo("bg1")) != 0 {
		t.Fatalf("background supervisor was handed asks: %q", e.f.noticesTo("bg1"))
	}
	for _, to := range []string{"conv1", "bg1"} {
		for _, m := range laterFor(e.s, to) {
			failSupervisionIf(t, m.From == cardAgentPermission && strings.Contains(m.Text, "interaction_id=ix1"), "supervised permission fell into %s keepRelayLater queue", to)
		}
	}
}
func TestGoldenBackgroundSupervisor(t *testing.T) {
	golden(t, "context.background", prompts.RenderAssistantContext(prompts.AssistantContext{Background: true, Owner: "Example user", Snapshot: "（快照）"}))
	golden(t, "context.main_background_started", prompts.RenderAssistantContext(prompts.AssistantContext{Main: true, Owner: "Example user",
		BackgroundStarted: "a1b2c3d4-0000-4000-8000-000000000009", Snapshot: "（快照）"}))
	bare := claudeMDHub(Device{ID: "server", Name: "服务器", Kind: "local"})
	s := newTestService(t, bare)
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: t.TempDir()})
	setSettings(t, s, func(v *Settings) { v.PromptRuntimeSlim = ptr(false) })
	off := s.claudeMD(context.Background(), "server", false)
	s.noBackground = false
	on := s.claudeMD(context.Background(), "server", false)
	golden(t, "assistant_claude_md.background", strings.ReplaceAll(on, s.knowledge.Dir(), "<hub>/data"))
	for _, common := range []string{off, on} {
		failSupervisionIf(t, !strings.Contains(common, "主管派的任务归该主管"), "shared CLAUDE.md lost the direction ownership rule")
		failSupervisionIf(t, strings.Contains(common, "cost_of_waiting") || strings.Contains(common, "visibility: \"silent\""), "shared CLAUDE.md still contains detailed supervision handling")
	}
	failSupervisionIf(t, on != off, "the legacy background supervisor setting changed the main supervision instructions")
	yes := true
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	if got := s.claudeMD(context.Background(), "server", false); got != off {
		t.Fatal("with the setting on the CLAUDE.md is not what it was before the background supervisor")
	}
}
func TestBackgroundSupervisorPresenceIsReadFromItsMachine(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC()
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "bg1", "server", &old
	})
	f.setSessions("server")
	failSupervisionIf(t, !s.backgroundThere(ctx, s.settings(ctx), "bg1"), "gone by a list its machine has not sent yet")
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	failSupervisionIf(t, s.backgroundThere(ctx, s.settings(ctx), "bg1"), "still there though its machine lists without it")
	f.mu.Lock()
	f.devices = []Device{{ID: "server", Name: "server"}, {ID: "box", Name: "box", Online: true, Reachable: true}}
	f.mu.Unlock()
	failSupervisionIf(t, !s.backgroundThere(ctx, s.settings(ctx), "bg1"), "gone by the list of a machine that is not connected")
	failSupervisionIf(t, len(conversationStarts(f)) != 0, "a replacement background supervisor was started")
}
func TestBackgroundSupervisorGoneAfterRestartKeepsItsQueuedMessage(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC()
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "gone1", "server", &old
	})
	msg := relayMsg{From: superviseTool, Tool: superviseTool, Text: "📋 督办：重启前排队的", At: old,
		TriedAt: old, DoubtedAt: old, ScanFrom: 3, ScanThrough: 12, ConfirmPending: true, ConfirmFails: supervisionConfirmRetryLimit - 1}
	failSupervisionIf(t, s.queueRelay("gone1", msg) == 0, "could not queue for the old background supervisor")
	s.backgroundStranded(ctx)
	waitFor(t, "the message in the main conversation", func() bool {
		return slices.ContainsFunc(f.noticesTo("conv1"), func(n string) bool { return strings.Contains(n, "重启前排队的") })
	})
	failSupervisionIf(t, s.queuedFor("gone1") != 0, "the old background supervisor's queue was kept")
	if got := f.noticesTo("gone1"); len(got) != 0 {
		t.Fatalf("something was sent to the conversation that is gone: %q", got)
	}
}
func TestBackgroundSupervisorGoneWithoutMainKeepsQueueUntilDestinationReturns(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UTC()
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "gone1", "server", &old
		v.Main = ""
	})
	if s.queueRelay("gone1", relayMsg{From: "conv2", Tool: "conversation_send", Text: "keep until main returns", At: time.Now().UTC()}) == 0 {
		t.Fatal("could not queue for the old background supervisor")
	}
	s.backgroundStranded(ctx)
	if got := s.queuedFor("gone1"); got != 1 {
		t.Fatalf("a missing main destination deleted the durable queue: %d", got)
	}
	if got := s.queuedFor("conv1"); got != 0 {
		t.Fatalf("an empty destination invented a main queue: %d", got)
	}
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	s.backgroundStranded(ctx)
	waitFor(t, "the retained message after main returns", func() bool {
		return slices.ContainsFunc(f.noticesTo("conv1"), func(n string) bool { return strings.Contains(n, "keep until main returns") })
	})
	failSupervisionIf(t, s.queuedFor("gone1") != 0, "the retained queue did not move once main returned")
}
func TestOwnerPresenceAndMainSupervisionQueue(t *testing.T) {
	presenceTimes(t, 400*time.Millisecond, time.Hour)
	ownerTurnTimes(t, 400*time.Millisecond, time.Hour)
	s, f, _ := newBackgroundService(t)
	stopHolds(t, s)
	ctx := context.Background()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了", 0)
	waitFor(t, "main's supervision message", func() bool { return len(f.noticesTo("conv1")) == 1 })
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	other := relayMsg{From: "c2", FromTitle: "Research", Tool: "conversation_send", Text: "hello", At: time.Now().UTC()}
	urgent := relayMsg{From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "Synthetic supervision.", Urgent: true, At: time.Now().UTC()}
	s.relayOrQueue(ctx, "conv1", other)
	s.relayOrQueue(ctx, "conv1", urgent)
	if n := s.queuedFor("conv1"); n != 2 || f.sentTo("conv1") != 1 {
		t.Fatalf("while the owner writes there: %d queued, %d sent", n, f.sentTo("conv1"))
	}
	waitFor(t, "the first held message once the owner is quiet", func() bool { return f.sentTo("conv1") == 2 && s.queuedFor("conv1") == 1 })
	b := &s.relays
	b.mu.Lock()
	left := slices.Clone(b.st.Queue["conv1"])
	b.mu.Unlock()
	failSupervisionIf(t, len(left) != 1 || left[0].Tool != "conversation_send", "the message that waits on a decision did not go first; still queued: %+v", left)
}
func TestMainSupervisionRoundsAreSupervisionRounds(t *testing.T) {
	s, f, _ := newBackgroundService(t)
	ctx := context.Background()
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了", 0)
	waitFor(t, "main's supervision message", func() bool { return len(f.noticesTo("conv1")) == 1 })
	ref := SessionRef{MachineID: "server", SessionID: "conv1"}
	s.TurnStarted(ctx, ref)
	s.TurnEnded(ctx, ref)
	var rounds []map[string]any
	waitFor(t, "main's supervision round", func() bool {
		rounds = nil
		for _, e := range testEvents(s) {
			if e.Kind == roundEvent && e.SessionID == "conv1" {
				rounds = append(rounds, e.Detail)
			}
		}
		return len(rounds) == 1
	})
	if rounds[0]["source"] != proto.SourceSupervision || rounds[0]["main"] != true {
		t.Fatalf("main's round: %+v", rounds[0])
	}
	s.avail.mu.Lock()
	s.avail.rounds[[2]string{"server", "bg-late"}] = availRound{source: roundOther, started: time.Now()}
	s.avail.mu.Unlock()
	s.availStartedBy("server", "bg-late", proto.SourceSupervision, time.Now())
	s.avail.mu.Lock()
	got := s.avail.rounds[[2]string{"server", "bg-late"}].source
	s.avail.mu.Unlock()
	failSupervisionIf(t, got != proto.SourceSupervision, "the round already under way is %q", got)
}
