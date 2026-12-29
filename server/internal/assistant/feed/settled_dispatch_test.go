package feed

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/timelinewire"
	"pgregory.net/rapid"
)

type dispatchTestTask struct {
	TodoID                 string          `json:"todo_id,omitempty"`
	Skipped                bool            `json:"skipped,omitempty"`
	PermissionDeferred     bool            `json:"permission_deferred,omitempty"`
	Error                  string          `json:"error,omitempty"`
	ErrorCode              string          `json:"error_code,omitempty"`
	Queue                  json.RawMessage `json:"queue,omitempty"`
	Start                  json.RawMessage `json:"start,omitempty"`
	Placement              json.RawMessage `json:"placement,omitempty"`
	UserRequested          bool            `json:"user_requested,omitempty"`
	OwnerRequestedVerified bool            `json:"owner_requested_verified,omitempty"`
	OwnerDelivery          bool            `json:"owner_delivery,omitempty"`
	OwnerStarted           bool            `json:"owner_started,omitempty"`
	OwnerStep              string          `json:"owner_step,omitempty"`
	Audience               string          `json:"audience,omitempty"`
	OwnerReferenced        bool            `json:"owner_referenced,omitempty"`
}

type dispatchTestPlan struct {
	State           string             `json:"state"`
	Tasks           []dispatchTestTask `json:"tasks"`
	OwnerReferenced bool               `json:"owner_referenced,omitempty"`
}

func dispatchPlanCard(id, planID string, index int, state string) assistantwire.TaskCard {
	return assistantwire.TaskCard{ID: fmt.Sprintf("plan:%s:%d", planID, index), TodoID: fmt.Sprintf("todo-%d", index),
		PlanID: planID, Index: &index, State: state}
}

func dispatchCasePlan(plan dispatchTestPlan) map[string]dispatchTestPlan {
	return map[string]dispatchTestPlan{"plan-1": plan}
}

type dispatchProjectionCase struct {
	name      string
	item      assistantwire.FeedItem
	plans     map[string]dispatchTestPlan
	cards     []assistantwire.TaskCard
	wantClass timelinewire.TimelineEntryClass
	wantElig  timelinewire.TimelineEligibility
	wantLock  timelinewire.TimelineLockReason
}

func dispatchCases(at time.Time) []dispatchProjectionCase {
	planItem := func(body any) assistantwire.FeedItem {
		return card("plan-item", feedPlan, "plan-1", at, body)
	}
	taskItem := card("task-item", feedTask, "todo-0", at, nil)
	settled := func(state string) dispatchTestTask { return dispatchTestTask{Audience: state} }
	planStarted := func(tasks ...dispatchTestTask) map[string]dispatchTestPlan {
		return dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: tasks})
	}
	cardDone := assistantwire.TaskCard{ID: "todo:todo-0", TodoID: "todo-0", State: "done"}
	planDone := []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")}
	active := timelinewire.TimelineEntryClassActiveTaskCard
	settledClass := timelinewire.TimelineEntryClassSettledDispatch
	movable := timelinewire.TimelineEligibilityMovable
	locked := timelinewire.TimelineEligibilityLockedOutside
	pending := timelinewire.TimelineLockReasonPending
	failure := timelinewire.TimelineLockReasonFailureOrAlert
	owner := timelinewire.TimelineLockReasonOwnerContent
	unknown := timelinewire.TimelineLockReasonUnknown

	return []dispatchProjectionCase{
		{
			name: "settled started plan", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}, dispatchTestTask{TodoID: "todo-1", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done"), dispatchPlanCard("", "plan-1", 1, "accepted")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "settled dismissed plan with skipped task", item: planItem(nil),
			plans:     dispatchCasePlan(dispatchTestPlan{State: "dismissed", Tasks: []dispatchTestTask{{Skipped: true}, {TodoID: "todo-1"}}}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 1, "cancelled")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "autonomous audience alone stays movable", item: planItem(nil),
			plans:     planStarted(settled("autonomous")),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "auto_done")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "empty audience stays movable", item: planItem(nil),
			plans:     planStarted(settled("")),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "open plan awaits start", item: planItem(nil),
			plans: dispatchCasePlan(dispatchTestPlan{State: "open", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "running plan task", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "working")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "permission deferred task", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", PermissionDeferred: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "queued admission task", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Queue: json.RawMessage(`{"key":"workspace"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "start remedy pending", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Start: json.RawMessage(`{"state":"open"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "placement pending", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Placement: json.RawMessage(`{"status":"pending"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "placement failed", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Placement: json.RawMessage(`{"status":"failed","error":"no machine"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "start failed error", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Error: "start refused"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "start failed error code", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", ErrorCode: "launcher_missing"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "failed card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "failed")},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "interrupted card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "interrupted")},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "awaiting review card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "awaiting_review")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "needs owner card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "needs_you")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "unknown card state", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "future_state")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "missing card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "all tasks skipped", item: planItem(nil),
			plans:     dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{Skipped: true}}}),
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "missing plan", item: planItem(nil),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "future plan state", item: planItem(nil),
			plans: dispatchCasePlan(dispatchTestPlan{State: "future", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "owner requested task", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", UserRequested: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner requested verified", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerRequestedVerified: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner delivery", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerDelivery: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner started", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStarted: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner step money", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStep: "money"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner step outward", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStep: "outward"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner step irreversible", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStep: "irreversible"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "human audience", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "human"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner referenced in plan body", item: planItem(map[string]any{"plan": dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}, "owner_referenced": true}),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner referenced nested in plan", item: planItem(nil),
			plans: dispatchCasePlan(dispatchTestPlan{State: "started", OwnerReferenced: true, Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner quoted in body", item: planItem(map[string]any{"plan": dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}, "owner_quoted": true}),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner reference object in body", item: planItem(map[string]any{"plan": dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}, "owner_reference": map[string]any{"id": "ref-1"}}),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "settled task card", item: taskItem, cards: []assistantwire.TaskCard{cardDone},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "settled task accepted card", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "accepted"}},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "running task card", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "working"}},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "failed task card", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "failed"}},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "handover task body", item: card("task-item", feedTask, "todo-0", at, map[string]any{"reason": "handover"}),
			cards:     []assistantwire.TaskCard{cardDone},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "malformed task body", item: assistantwire.FeedItem{ID: "task-item", Conversation: "conv", At: at, Kind: feedTask, Ref: "todo-0", Body: []byte("{")},
			cards:     []assistantwire.TaskCard{cardDone},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "task without card", item: taskItem,
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "task with owner referenced body", item: card("task-item", feedTask, "todo-0", at, map[string]any{"owner_referenced": true}),
			cards:     []assistantwire.TaskCard{cardDone},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked settled task", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "plan linked task inherits owner requested", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", UserRequested: true}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked task inherits permission deferred", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", PermissionDeferred: true}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked task inherits error", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Error: "refused"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "plan linked task open plan", item: taskItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "open", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked task missing plan", item: taskItem,
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task index out of range", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 3, "done")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task skipped", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Skipped: true}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task plan owner referenced", item: taskItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "started", OwnerReferenced: true, Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
	}
}

func TestSettledDispatchProjectionHistoryAndLive(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	for _, tc := range dispatchCases(at) {
		t.Run(tc.name, func(t *testing.T) {
			history := TimelineEntries([]assistantwire.FeedItem{tc.item}, tc.plans, tc.cards)
			if len(history) != 1 {
				t.Fatalf("history returned %d entries, want one", len(history))
			}
			live := LiveTimelineEntries(tc.item, tc.plans, tc.cards)
			if len(live) != 1 {
				t.Fatalf("live returned %d entries, want one", len(live))
			}
			for path, got := range map[string]timelinewire.TimelineEntryMeta{"history": history[0], "live": live[0]} {
				if got.ClassID != tc.wantClass || got.Eligibility != tc.wantElig || got.LockReason != tc.wantLock {
					t.Fatalf("%s class/eligibility/reason = %q/%q/%q, want %q/%q/%q",
						path, got.ClassID, got.Eligibility, got.LockReason, tc.wantClass, tc.wantElig, tc.wantLock)
				}
				if got.ClassID == timelinewire.TimelineEntryClassSettledDispatch && got.Eligibility != timelinewire.TimelineEligibilityMovable {
					t.Fatalf("%s settled dispatch is not movable: %+v", path, got)
				}
			}
			if history[0] != live[0] {
				t.Fatalf("history and live projections differ: history %+v, live %+v", history[0], live[0])
			}
		})
	}
}

// referenceDispatch is an independent model of the contract: only a fully settled ordinary dispatch is movable.
func referenceDispatch(c dispatchProjectionCase) (timelinewire.TimelineEntryClass, timelinewire.TimelineEligibility, timelinewire.TimelineLockReason) {
	active := timelinewire.TimelineEntryClassActiveTaskCard
	settledClass := timelinewire.TimelineEntryClassSettledDispatch
	locked := timelinewire.TimelineEligibilityLockedOutside
	movable := timelinewire.TimelineEligibilityMovable
	blocked := func(facts timelinewire.SafetyFacts) (timelinewire.TimelineEligibility, timelinewire.TimelineLockReason) {
		switch {
		case facts.OwnerContent:
			return locked, timelinewire.TimelineLockReasonOwnerContent
		case facts.Pending:
			return locked, timelinewire.TimelineLockReasonPending
		case facts.FailureOrAlert:
			return locked, timelinewire.TimelineLockReasonFailureOrAlert
		case facts.Incomplete || facts.Unknown:
			return locked, timelinewire.TimelineLockReasonUnknown
		default:
			return movable, ""
		}
	}
	bodyOwner := timelineOwnerSourceFacts(c.item.Body)
	planSettled := func(plan dispatchTestPlan) bool {
		return plan.State == "started" || plan.State == "dismissed"
	}
	planTaskBlocked := func(task dispatchTestTask, facts *timelinewire.SafetyFacts) bool {
		if task.Skipped {
			facts.Unknown = true
			return true
		}
		if task.PermissionDeferred {
			facts.Pending = true
		}
		if task.Error != "" || task.ErrorCode != "" {
			facts.FailureOrAlert = true
		}
		if len(task.Queue) > 0 && string(task.Queue) != "null" || len(task.Start) > 0 && string(task.Start) != "null" {
			facts.Pending = true
		}
		if len(task.Placement) > 0 && string(task.Placement) != "null" {
			var p struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			}
			if json.Unmarshal(task.Placement, &p) != nil {
				facts.Unknown = true
			} else if p.Status == "failed" || p.Error != "" {
				facts.FailureOrAlert = true
			} else if p.Status != "chosen" {
				facts.Pending = true
			}
		}
		if task.UserRequested || task.OwnerRequestedVerified || task.OwnerDelivery || task.OwnerStarted ||
			task.OwnerStep != "" || task.Audience == "human" || task.OwnerReferenced {
			facts.OwnerContent = true
		}
		return facts.Blocked()
	}
	switch c.item.Kind {
	case feedPlan:
		plan, ok := c.plans[c.item.Ref]
		if ok {
			if plan.OwnerReferenced {
				bodyOwner.OwnerContent = true
			}
			for _, task := range plan.Tasks {
				if task.OwnerReferenced {
					bodyOwner.OwnerContent = true
				}
			}
		}
		if !ok || !planSettled(plan) {
			if ok && plan.State == "open" {
				bodyOwner.Pending = true
				elig, reason := blocked(bodyOwner)
				return active, elig, reason
			}
			bodyOwner.Unknown = true
			elig, reason := blocked(bodyOwner)
			return active, elig, reason
		}
		settled, expected := true, 0
		cards := map[int]assistantwire.TaskCard{}
		for _, card := range c.cards {
			if card.PlanID == c.item.Ref && card.Index != nil {
				cards[*card.Index] = card
			}
		}
		for i, task := range plan.Tasks {
			if task.Skipped {
				continue
			}
			expected++
			if planTaskBlocked(task, &bodyOwner) {
				settled = false
			}
			card, present := cards[i]
			if !present {
				bodyOwner.Unknown = true
				settled = false
				continue
			}
			if !timelineApplyTaskState(&bodyOwner, card.State) {
				settled = false
			}
		}
		if expected == 0 {
			bodyOwner.Unknown = true
			settled = false
		}
		elig, reason := blocked(bodyOwner)
		if settled && elig == movable {
			return settledClass, movable, ""
		}
		return active, elig, reason
	case feedTask:
		var body struct {
			Reason string `json:"reason"`
		}
		if len(c.item.Body) > 0 && json.Unmarshal(c.item.Body, &body) != nil {
			bodyOwner.Unknown = true
		}
		if body.Reason == "handover" {
			bodyOwner.Unknown = true
		}
		cards := make([]assistantwire.TaskCard, 0, len(c.cards))
		for _, card := range c.cards {
			if card.TodoID == c.item.Ref {
				cards = append(cards, card)
			}
		}
		if c.item.Ref == "" || len(cards) == 0 {
			bodyOwner.Unknown = true
		}
		settled := len(cards) > 0
		for _, card := range cards {
			if !timelineApplyTaskState(&bodyOwner, card.State) {
				settled = false
			}
			if card.PlanID == "" || card.Index == nil {
				continue
			}
			plan, ok := c.plans[card.PlanID]
			if !ok {
				bodyOwner.Unknown = true
				settled = false
				continue
			}
			if plan.OwnerReferenced {
				bodyOwner.OwnerContent = true
			}
			for _, task := range plan.Tasks {
				if task.OwnerReferenced {
					bodyOwner.OwnerContent = true
				}
			}
			if plan.State == "open" {
				bodyOwner.Pending = true
				settled = false
				continue
			}
			if !planSettled(plan) || *card.Index < 0 || *card.Index >= len(plan.Tasks) {
				bodyOwner.Unknown = true
				settled = false
				continue
			}
			if planTaskBlocked(plan.Tasks[*card.Index], &bodyOwner) {
				settled = false
			}
		}
		elig, reason := blocked(bodyOwner)
		if settled && elig == movable {
			return settledClass, movable, ""
		}
		return active, elig, reason
	default:
		bodyOwner.Unknown = true
		elig, reason := blocked(bodyOwner)
		return active, elig, reason
	}
}

func TestSettledDispatchLiveEventCarriesTimelineEntries(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	item := card("task-item", feedTask, "todo-0", at, nil)
	plans := map[string]dispatchTestPlan{"plan-1": {State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}}
	cards := []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")}
	entries := LiveTimelineEntries(item, plans, cards)
	raw, err := json.Marshal(assistantwire.FeedEvent{
		Conversation: "conv", Item: item, Type: assistantwire.FeedItemChanged, TimelineEntries: entries,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `"timeline_entries":[{"id":"feed:task-item","class_id":"settled_dispatch","eligibility":"movable","anchor":{"source_kind":"feed","at":"2026-12-22T09:30:00Z","item_id":"task-item","source_rank":20}}]`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("live event = %s, want %s", raw, want)
	}
	plain, err := json.Marshal(assistantwire.FeedEvent{Conversation: "conv", Item: item, Type: assistantwire.FeedItemChanged})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "timeline_entries") {
		t.Fatalf("event without projection emitted timeline_entries: %s", plain)
	}
}

func TestSettledDispatchRapidProperties(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	planStates := []string{"open", "started", "dismissed", "future", ""}
	cardStates := []string{"done", "accepted", "cancelled", "auto_done", "working", "not_started",
		"needs_you", "owner_wait", "awaiting_review", "pending_review", "failed", "interrupted",
		"timed_out", "stopped", "usage_limit", "refused", "error", "future_state", ""}
	audiences := []string{"", "human", "autonomous"}
	ownerSteps := []string{"", "money", "outward", "irreversible"}
	placements := []string{"", `{"status":"pending"}`, `{"status":"failed","error":"refused"}`, `{"status":"chosen"}`, `{"status":"future"}`}
	rapid.Check(t, func(rt *rapid.T) {
		planID := "plan-1"
		kind := rapid.SampledFrom([]string{feedPlan, feedTask}).Draw(rt, "kind")
		nTasks := rapid.IntRange(0, 3).Draw(rt, "nTasks")
		plan := dispatchTestPlan{State: rapid.SampledFrom(planStates).Draw(rt, "planState")}
		plan.OwnerReferenced = rapid.Bool().Draw(rt, "planOwnerReferenced")
		cards := make([]assistantwire.TaskCard, 0, nTasks)
		planLinked := kind == feedTask && rapid.Bool().Draw(rt, "planLinked")
		for i := 0; i < nTasks; i++ {
			task := dispatchTestTask{
				TodoID:                 fmt.Sprintf("todo-%d", i),
				Skipped:                rapid.Bool().Draw(rt, fmt.Sprintf("skipped_%d", i)),
				PermissionDeferred:     rapid.Bool().Draw(rt, fmt.Sprintf("deferred_%d", i)),
				Error:                  rapid.SampledFrom([]string{"", "", "start refused"}).Draw(rt, fmt.Sprintf("error_%d", i)),
				ErrorCode:              rapid.SampledFrom([]string{"", "", "launcher_missing"}).Draw(rt, fmt.Sprintf("errorCode_%d", i)),
				UserRequested:          rapid.Bool().Draw(rt, fmt.Sprintf("userRequested_%d", i)),
				OwnerRequestedVerified: rapid.Bool().Draw(rt, fmt.Sprintf("ownerVerified_%d", i)),
				OwnerDelivery:          rapid.Bool().Draw(rt, fmt.Sprintf("ownerDelivery_%d", i)),
				OwnerStarted:           rapid.Bool().Draw(rt, fmt.Sprintf("ownerStarted_%d", i)),
				OwnerStep:              rapid.SampledFrom(ownerSteps).Draw(rt, fmt.Sprintf("ownerStep_%d", i)),
				Audience:               rapid.SampledFrom(audiences).Draw(rt, fmt.Sprintf("audience_%d", i)),
				OwnerReferenced:        rapid.Bool().Draw(rt, fmt.Sprintf("taskOwnerReferenced_%d", i)),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("queued_%d", i)) {
				task.Queue = json.RawMessage(`{"key":"workspace"}`)
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("remedy_%d", i)) {
				task.Start = json.RawMessage(`{"state":"open"}`)
			}
			if placement := rapid.SampledFrom(placements).Draw(rt, fmt.Sprintf("placement_%d", i)); placement != "" {
				task.Placement = json.RawMessage(placement)
			}
			plan.Tasks = append(plan.Tasks, task)
			cardState := rapid.SampledFrom(cardStates).Draw(rt, fmt.Sprintf("cardState_%d", i))
			switch {
			case kind == feedPlan:
				if rapid.Bool().Draw(rt, fmt.Sprintf("planCard_%d", i)) {
					cards = append(cards, dispatchPlanCard("", planID, i, cardState))
				}
			case planLinked:
				cards = append(cards, dispatchPlanCard("", planID, i, cardState))
			case i == 0 && rapid.Bool().Draw(rt, "todoCard"):
				cards = append(cards, assistantwire.TaskCard{ID: "todo:todo-0", TodoID: "todo-0", State: cardState})
			}
		}
		if kind == feedTask && planLinked && rapid.Bool().Draw(rt, "strayPlanCard") && len(cards) > 0 {
			cards[len(cards)-1].PlanID = "plan-missing"
		}
		plans := map[string]dispatchTestPlan{}
		if rapid.Bool().Draw(rt, "hasPlan") {
			plans[planID] = plan
		}
		item := card("item-1", kind, "plan-1", at, nil)
		if kind == feedTask {
			item.Ref = "todo-0"
		}
		switch rapid.IntRange(0, 3).Draw(rt, "body") {
		case 1:
			item.Body = []byte(`{"owner_referenced":true}`)
		case 2:
			item.Body = []byte(`{"reason":"handover"}`)
		case 3:
			item.Body = []byte(`{`)
		}
		tc := dispatchProjectionCase{name: "rapid", item: item, plans: plans, cards: cards}
		wantClass, wantElig, wantLock := referenceDispatch(tc)
		history := TimelineEntries([]assistantwire.FeedItem{item}, plans, cards)
		live := LiveTimelineEntries(item, plans, cards)
		if len(history) != 1 || len(live) != 1 {
			rt.Fatalf("kind %s: history %d live %d entries, want one each", kind, len(history), len(live))
		}
		if history[0] != live[0] {
			rt.Fatalf("history %+v differs from live %+v", history[0], live[0])
		}
		got := history[0]
		if got.ClassID != wantClass || got.Eligibility != wantElig || got.LockReason != wantLock {
			rt.Fatalf("kind %s item %+v plans %+v cards %+v: got %q/%q/%q, want %q/%q/%q",
				kind, item, plans, cards, got.ClassID, got.Eligibility, got.LockReason, wantClass, wantElig, wantLock)
		}
		if got.Eligibility == timelinewire.TimelineEligibilityMovable && got.ClassID != timelinewire.TimelineEntryClassSettledDispatch {
			rt.Fatalf("movable entry has class %q, want settled_dispatch", got.ClassID)
		}
		if got.ClassID == timelinewire.TimelineEntryClassSettledDispatch && got.Eligibility != timelinewire.TimelineEligibilityMovable {
			rt.Fatalf("settled_dispatch entry is not movable: %+v", got)
		}
	})
}
