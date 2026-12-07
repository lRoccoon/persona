package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProgressThenShortDeploymentCloseoutParks(t *testing.T) {
	for _, sibling := range []string{"none", "settled", "working", "missing", "late recovery", "already serving", "read idle", "artifact head", "long wait", "new native turn"} {
		t.Run(sibling, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			stopped := now.Add(-time.Minute)
			if sibling == "late recovery" {
				stopped = now.Add(-2 * time.Hour)
				s.todos.mu.Lock()
				s.todos.todos[task.ID].Agents[0].LinkedAt = stopped.Add(-time.Hour)
				s.todos.mu.Unlock()
			}
			report, _ := json.Marshal(map[string]any{"kind": "progress", "phase": "working", "text": "The PR is ready; local deployment is pending."})
			if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, report, stopped.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			pr := "https://github.com/nwverse/persona/pull/42"
			commit := "aabbccdd11" + strings.Repeat("a", 30)
			if _, err := s.updateTaskRuntime(t.Context(), task.ID, func(_ Todo, st *todoStage) (bool, error) {
				st.bindPR(pr)
				if sibling == "already serving" {
					st.Phase = assistantwire.TaskPhaseReviewing
				}
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}
			s.todos.mu.Lock()
			row := s.todos.todos[task.ID]
			row.PRStatus = &TodoPRStatus{URL: pr, State: "open", HeadOID: commit, CheckedAt: now}
			if sibling != "none" && sibling != "late recovery" && sibling != "already serving" && sibling != "read idle" && sibling != "artifact head" && sibling != "long wait" && sibling != "new native turn" {
				row.Agents = append(row.Agents, TodoAgent{MachineID: c.MachineID, SessionID: "settled-helper", Source: "spawned", Via: c.MachineID + "/" + c.SessionID, LinkedAt: stopped.Add(-time.Hour)})
			}
			s.todos.mu.Unlock()
			reply := automaticCloseout("Wait for deployment batch 20300101T120000-123456, PR head "+commit[:10], "", nil)
			if sibling == "artifact head" {
				reply = automaticCloseout("Wait for deployment batch 20300101T120000-123456", "pr "+pr+" PR head "+commit[:10], nil)
			}
			if sibling == "long wait" {
				reply = automaticCloseout("Wait for deployment batch 20300101T120000-123456, PR head "+commit[:10]+strings.Repeat("; read the running slot before any native test", 6), "", nil)
			}
			c.Status, c.State, c.UpdatedAt, c.LastText = proto.StatusDone, proto.StateIdle, stopped, reply
			if sibling == "read idle" {
				c.Status = proto.StatusIdle
			}
			sessions := []proto.Session{c}
			if sibling == "settled" || sibling == "working" {
				helper := proto.Session{MachineID: c.MachineID, SessionID: "settled-helper", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: stopped.Add(-time.Minute)}
				if sibling == "working" {
					helper.Status, helper.State = proto.StatusWorking, proto.StateWorking
				}
				sessions = append(sessions, helper)
			}
			f.setSessions(c.MachineID, sessions...)
			f.setItems(turnPage("deployment-closeout", reply, true)...)
			cur, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{c.MachineID: {list: sessions}}, now)
			if sibling == "working" || sibling == "missing" {
				if cur.Supervision.parking() != nil || cur.WaitState != nil {
					t.Fatal("an active or missing sibling was hidden by task parking")
				}
				return
			}
			// Scoped CLI transcripts can lack prompt timestamps; the explicit current closeout still binds the wait.
			items := turnPage("current-deployment-wait", reply, true)
			for i := range items {
				items[i].TS = time.Time{}
			}
			if !s.taskStartMissed(t.Context(), task.ID, false, items, c) {
				t.Fatal("failed same-stop start repair")
			}
			cur = todoNow(s, task.ID)
			p := cur.Supervision.parking()
			d, ok := parkedDeployment(p)
			if !ok || d.Commit != commit || cur.Phase != assistantwire.TaskPhaseWaiting || cur.WaitState == nil {
				t.Fatalf("short head closeout never became a deployment wait: park=%+v wait=%+v", p, cur.WaitState)
			}
			if sibling == "new native turn" {
				c.UpdatedAt = c.UpdatedAt.Add(time.Minute)
				if !s.taskStartMissed(t.Context(), task.ID, false, items, c) {
					t.Fatal("failed to repair a new native turn")
				}
				fresh := todoNow(s, task.ID)
				if fresh.WaitState != nil || fresh.Supervision.parking() != nil {
					t.Fatal("a new native stop retained the old closeout wait")
				}
				return
			}
			if !p.Until.Equal(stopped.Add(reportedBlockRecheck)) {
				t.Fatal("recovery moved the original stop deadline")
			}
			if sibling == "late recovery" {
				if _, ok := parkedDueSignal(cur, now); !ok {
					t.Fatal("expired recovered deployment wait did not immediately become due")
				}
			}
			hub := &runningHub{commit: strings.Repeat("b", 40)}
			s.deploy.hubBuild = hub.build
			s.deploy.forge = &fakeForge{sha: commit, contains: map[string]bool{strings.Repeat("b", 40): false, strings.Repeat("c", 40): true}}
			if sibling == "already serving" {
				hub.deploy(strings.Repeat("c", 40))
				s.sweepParkDeployments(now, strings.Repeat("c", 40))
				if !pendingReviewSignal(s, task.ID) {
					t.Fatal("a deployment already in service was not reconciled")
				}
				return
			}
			s.sweepParkDeployments(now, strings.Repeat("b", 40))
			if pendingReviewSignal(s, task.ID) {
				t.Fatal("a candidate without the serving commit woke the task")
			}
			hub.deploy(strings.Repeat("c", 40))
			s.sweepParkDeployments(now, strings.Repeat("c", 40))
			if !pendingReviewSignal(s, task.ID) || todoNow(s, task.ID).Supervision.State != reviewPending {
				t.Fatal("serving build containment did not wake supervisor review")
			}
		})
	}
}

func TestUnresolvedBlockedCloseoutKeepsOriginalRecheck(t *testing.T) {
	s, f, task, c, now := runtimeWaitFixture(t)
	stopped := now.Add(-2 * time.Hour)
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Agents[0].LinkedAt = stopped.Add(-time.Hour)
	s.todos.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"kind": "progress", "phase": "working", "text": "Preparing deployment verification"})
	if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, stopped.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	reply := automaticCloseout("Wait for the deployment batch; the target head is not recorded"+strings.Repeat("; read the current external result before proceeding", 6), "", nil)
	c.Status, c.State, c.UpdatedAt, c.LastText = proto.StatusDone, proto.StateIdle, stopped, reply
	f.setSessions(c.MachineID, c)
	f.setItems(turnPage("unresolved-wait", reply, true)...)
	lists := machineSessions{c.MachineID: {list: []proto.Session{c}}}
	cur, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), lists, now)
	b := cur.currentRuntimeBlock()
	if b == nil || !b.Due.Equal(stopped.Add(reportedBlockRecheck)) {
		t.Fatalf("missing original durable recheck: %+v", b)
	}
	if cur.Supervision.parking() != nil {
		t.Fatal("unresolved text invented a deployment subscription")
	}
	items := turnPage("current-blocked-closeout", reply, true)
	for i := range items {
		items[i].TS = time.Time{}
	}
	if !s.taskStartMissed(t.Context(), task.ID, false, items, c) {
		t.Fatal("failed to exercise the retrospective start repair")
	}
	cur = todoNow(s, task.ID)
	if got := cur.currentRuntimeBlock(); got == nil || !got.Due.Equal(b.Due) {
		t.Fatal("same-turn start recovery erased the stopped closeout's recheck")
	}
	s.supervise.mu.Lock()
	warned := false
	for _, g := range s.supervise.pending {
		if g.Todo == task.ID && g.Kind == sigReport && g.Report == upReportBlocked && strings.Contains(g.Detail, "task_review parked") {
			warned = true
		}
	}
	s.supervise.mu.Unlock()
	if !warned {
		t.Fatal("unresolved stopped wait did not ask supervisor to schedule it")
	}
	due := watchSignals(cur, []proto.Session{c}, now)
	if len(due) != 1 || !due[0].reportedBlock() {
		t.Fatalf("expired blocked closeout stayed silent: %+v", due)
	}
	if to := s.routeTo(t.Context(), s.settings(t.Context()), due[0], func(string) bool { return true }); to != task.Supervision.Supervisor {
		t.Fatalf("wrong supervisor %q", to)
	}
	s.backfillCloseout(t.Context(), cur, lists, now.Add(time.Hour))
	if got := todoNow(s, task.ID).currentRuntimeBlock(); got == nil || !got.Due.Equal(b.Due) {
		t.Fatal("a repeated recovery postponed its deadline")
	}
}

func TestShortDeploymentHeadRequiresFreshUniqueTaskBinding(t *testing.T) {
	for _, scenario := range []string{"short", "stale", "different repository", "different head", "ambiguous heads", "remote scope", "owner approval", "newer work", "before link", "unreported owner instruction", "foreign artifact", "mixed full commits", "native permission", "overlong declaration"} {
		t.Run(scenario, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			stopped := now.Add(-time.Minute)
			pr := "https://github.com/nwverse/persona/pull/42"
			commit := "aabbccdd11" + strings.Repeat("a", 30)
			text := "Wait for deployment batch 20300101T120000-123456, PR head " + commit[:10]
			fact := TodoPRStatus{URL: pr, State: "open", HeadOID: commit, CheckedAt: now}
			switch scenario {
			case "short":
				text = strings.ReplaceAll(text, commit[:10], commit[:7])
			case "stale":
				fact.CheckedAt = now.Add(-triagePRStatusFreshFor - time.Minute)
			case "different repository":
				pr = "https://github.com/example/project/pull/42"
				fact.URL = pr
			case "different head":
				fact.HeadOID = strings.Repeat("b", 40)
			case "remote scope":
				text = "Wait for remote " + text
			case "owner approval":
				text = "Wait for user approval before " + text
			case "mixed full commits":
				text += " (running build " + strings.Repeat("b", 40) + ")"
			case "native permission":
				text += " and native permission"
			case "overlong declaration":
				text += strings.Repeat("; pending evidence", 50)
			}
			_, err := s.updateTaskRuntime(t.Context(), task.ID, func(_ Todo, st *todoStage) (bool, error) {
				st.Phase = assistantwire.TaskPhaseWorking
				st.RuntimeAt = stopped.Add(-time.Minute)
				st.bindPR(pr)
				if scenario == "newer work" {
					st.RuntimeAt = stopped.Add(time.Minute)
				}
				return true, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			s.todos.mu.Lock()
			row := s.todos.todos[task.ID]
			row.PRStatus = &fact
			if scenario == "before link" {
				row.Agents[0].LinkedAt = now
			}
			if scenario == "unreported owner instruction" {
				if !row.Supervision.recordOwnerInstruction(c.MachineID, c.SessionID, assistantwire.OwnerInputApp, "new-instruction", "Continue with the updated scope", now) {
					s.todos.mu.Unlock()
					t.Fatal("fixture did not register the verified owner instruction")
				}
			}
			if scenario == "foreign artifact" {
				row.PRs = append(row.PRs, "https://github.com/example/project/pull/9")
			}
			if scenario == "ambiguous heads" {
				other := fact
				other.URL = "https://github.com/nwverse/persona/pull/43"
				other.HeadOID = commit[:10] + strings.Repeat("c", 30)
				row.PRs = append(row.PRs, other.URL)
				row.OtherPRs = []TodoPRStatus{other}
			}
			s.todos.mu.Unlock()
			artifact := ""
			if scenario == "foreign artifact" {
				text = "Wait for deployment batch 20300101T120000-123456"
				artifact = "pr https://github.com/example/project/pull/9 PR head " + commit[:10]
			}
			reply := automaticCloseout(text, artifact, nil)
			c.Status, c.State, c.UpdatedAt, c.LastText = proto.StatusDone, proto.StateIdle, stopped, reply
			f.setSessions(c.MachineID, c)
			f.setItems(turnPage("invalid-deploy-binding", reply, true)...)
			cur, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{c.MachineID: {list: []proto.Session{c}}}, now)
			if _, ok := parkedDeployment(cur.Supervision.parking()); ok {
				t.Fatalf("%s invented an observable deployment binding: wait=%+v park=%+v", scenario, cur.WaitState, cur.Supervision.parking())
			}
			if (scenario == "newer work" || scenario == "before link" || scenario == "unreported owner instruction") && cur.currentRuntimeBlock() != nil {
				t.Fatal("an old closeout overwrote new work")
			}
		})
	}
}

func TestProgressThenDatedCloseoutKeepsOriginalInstant(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "on time", true: "late recovery"}[late], func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			stopped := now.Add(-time.Minute)
			if late {
				stopped = now.Add(-2 * time.Hour)
				s.todos.mu.Lock()
				s.todos.todos[task.ID].Agents[0].LinkedAt = stopped.Add(-time.Hour)
				s.todos.mu.Unlock()
			}
			deadline := stopped.Add(10 * time.Minute)
			_, err := s.updateTaskRuntime(t.Context(), task.ID, func(_ Todo, st *todoStage) (bool, error) {
				st.Phase = assistantwire.TaskPhaseWorking
				st.RuntimeAt = stopped.Add(-time.Minute)
				return true, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			reply := automaticCloseout("Wait until "+deadline.Format(time.RFC3339)+" for the supervisor to verify", "", nil)
			c.Status, c.State, c.UpdatedAt, c.LastText = proto.StatusDone, proto.StateIdle, stopped, reply
			f.setSessions(c.MachineID, c)
			f.setItems(turnPage("dated-final-closeout", reply, true)...)
			cur, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{c.MachineID: {list: []proto.Session{c}}}, now)
			p := cur.Supervision.parking()
			if p == nil || p.WaitingOn != parkDate || !p.Until.Equal(deadline) {
				t.Fatalf("progress hid or moved the final date: %+v", p)
			}
			if late {
				if _, ok := parkedDueSignal(cur, now); !ok {
					t.Fatal("late recovered date stayed silent")
				}
			}
		})
	}
}

func TestRecoveredWaitReasonUsesByteLimitAndKeepsDeploymentSHA(t *testing.T) {
	for _, scenario := range []string{"date", "deployment", "late deployment intent"} {
		deployment := scenario != "date"
		t.Run(scenario, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			stopped := now.Add(-time.Minute)
			deadline := stopped.Add(10 * time.Minute)
			commit := "aabbccdd11" + strings.Repeat("a", 30)
			_, err := s.updateTaskRuntime(t.Context(), task.ID, func(_ Todo, st *todoStage) (bool, error) {
				st.Phase = assistantwire.TaskPhaseWorking
				st.RuntimeAt = stopped.Add(-time.Minute)
				if deployment {
					st.bindPR("https://github.com/nwverse/persona/pull/42")
				}
				return true, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			padding := strings.Repeat("観測", 180) // i18n-ignore: CJK closeout data exercises UTF-8 byte admission.
			// Supplementary CJK exceeds 600 bytes while fitting the evidence character limit.
			waiting := "Wait until " + deadline.Format(time.RFC3339) + " " + strings.Repeat("\U00020000", 160)
			if deployment {
				waiting = "Wait for deployment batch 20300101T120000-123456 " + padding + ", PR head " + commit[:10]
				if scenario == "late deployment intent" {
					waiting = padding + " Wait for deployment batch 20300101T120000-123456, PR head " + commit[:10]
				}
				s.todos.mu.Lock()
				s.todos.todos[task.ID].PRStatus = &TodoPRStatus{URL: "https://github.com/nwverse/persona/pull/42", State: "open", HeadOID: commit, CheckedAt: now}
				s.todos.mu.Unlock()
			}
			if len(waiting) <= 600 {
				t.Fatal("fixture must exceed 600 bytes")
			}
			reply := automaticCloseout(waiting, "", nil)
			c.Status, c.State, c.UpdatedAt, c.LastText = proto.StatusDone, proto.StateIdle, stopped, reply
			f.setSessions(c.MachineID, c)
			f.setItems(turnPage("cjk-recovered-wait", reply, true)...)
			current, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{c.MachineID: {list: []proto.Session{c}}}, now)
			w := current.WaitState
			if w == nil || current.Supervision.parking() == nil {
				t.Fatalf("wait not recovered: %+v", w)
			}
			if len(w.Reason) > 600 {
				t.Fatalf("recovered reason exceeds contract: %d bytes", len(w.Reason))
			}
			if _, err := taskapp.ReadTaskRuntimeReport(nil, w); err != nil {
				t.Fatalf("recovered wait violates admission: %v", err)
			}
			if deployment {
				suffix := commit + "]"
				if !strings.HasSuffix(w.Reason, suffix) || w.Target.Ref != commit || runtimeDeploymentWait(w) == nil {
					t.Fatalf("deployment SHA or observer lost: %+v", w)
				}
			} else if !w.Until.Equal(deadline) {
				t.Fatalf("date moved: %v", w.Until)
			}
		})
	}
}
