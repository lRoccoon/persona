package projection

import (
	"slices"
	"strings"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	blockerKindTodoDone = "todo_done"
	blockerKindPRMerged = "pr_merged"
	blockerStateActive  = "active"
	blockerStateDone    = "satisfied"
	blockerStateCancel  = "cancelled"
)

// BlockerTodoID extracts a referenced to-do ID from a blocker edge kind and target ref.
func BlockerTodoID(kind, ref string) wireids.TodoID {
	ref = strings.TrimSpace(ref)
	if kind == blockerKindTodoDone ||
		strings.HasPrefix(ref, "todo_") && len(ref) > len("todo_") && !strings.ContainsAny(ref, " \t\r\n/:\\?#") {
		return wireids.TodoID(ref)
	}
	return ""
}

// CollectPrerequisiteTodoIDs gathers unique prerequisite to-do IDs across lists in first-seen order,
// omitting empty strings, selfID, and non-todo references such as pull request URLs.
func CollectPrerequisiteTodoIDs(selfID string, lists ...[]string) []wireids.TodoID {
	selfID = strings.TrimSpace(selfID)
	var seen map[string]bool
	var out []wireids.TodoID
	for _, list := range lists {
		for _, raw := range list {
			id := strings.TrimSpace(raw)
			if id == "" || id == selfID || strings.ContainsAny(id, " \t\r\n/:\\?#") {
				continue
			}
			if seen[id] {
				continue
			}
			if seen == nil {
				seen = make(map[string]bool, len(list))
			}
			seen[id] = true
			out = append(out, wireids.TodoID(id))
		}
	}
	return out
}

// BuildPrerequisites converts ordered prerequisite to-do IDs into wire entries via resolve.
// Returns nil when ids is empty so tasks without prerequisites omit the field on the wire.
func BuildPrerequisites(ids []wireids.TodoID, resolve func(wireids.TodoID) (title string, done bool)) []assistantwire.PlanTaskPrerequisite {
	if len(ids) == 0 {
		return nil
	}
	out := make([]assistantwire.PlanTaskPrerequisite, 0, len(ids))
	for _, id := range ids {
		rawTitle, done := resolve(id)
		title := strings.TrimSpace(rawTitle)
		if title == id.String() {
			title = ""
		}
		out = append(out, assistantwire.PlanTaskPrerequisite{
			TodoID: id,
			Title:  title,
			Done:   done,
		})
	}
	return out
}

// CollectTodoDoneEdgeStates indexes todo_done readiness edges by owner to-do ID.
// Active edges win over satisfied edges for the same target; cancelled edges with no live/satisfied
// counterpart are returned in cancelled so stale legacy after refs can be excluded.
func CollectTodoDoneEdgeStates(
	n int,
	at func(int) (todoID, kind, targetRef, state string),
) (map[string]map[wireids.TodoID]string, map[string][]string, map[string]map[wireids.TodoID]bool) {
	var states map[string]map[wireids.TodoID]string
	var refs map[string][]string
	var cancelled map[string]map[wireids.TodoID]bool
	for i := range n {
		todoID, kind, targetRef, state := at(i)
		if kind != blockerKindTodoDone {
			continue
		}
		id := BlockerTodoID(kind, targetRef)
		if id == "" {
			continue
		}
		switch state {
		case blockerStateActive, blockerStateDone:
			if states == nil {
				states = make(map[string]map[wireids.TodoID]string)
				refs = make(map[string][]string)
			}
			byTarget := states[todoID]
			if byTarget == nil {
				byTarget = make(map[wireids.TodoID]string)
				states[todoID] = byTarget
			}
			if _, exists := byTarget[id]; !exists {
				refs[todoID] = append(refs[todoID], id.String())
			}
			if byTarget[id] != blockerStateActive {
				byTarget[id] = state
			}
		case blockerStateCancel:
			if cancelled == nil {
				cancelled = make(map[string]map[wireids.TodoID]bool)
			}
			byTarget := cancelled[todoID]
			if byTarget == nil {
				byTarget = make(map[wireids.TodoID]bool)
				cancelled[todoID] = byTarget
			}
			byTarget[id] = true
		}
	}
	for todoID, byTarget := range cancelled {
		for id := range states[todoID] {
			delete(byTarget, id)
		}
	}
	return states, refs, cancelled
}

// FilterUncancelledAfter drops any legacy after ID whose blocker edge was explicitly cancelled.
func FilterUncancelledAfter(after []string, cancelled map[wireids.TodoID]bool) []string {
	if len(after) == 0 || len(cancelled) == 0 {
		return after
	}
	out := make([]string, 0, len(after))
	for _, id := range after {
		if !cancelled[wireids.TodoID(strings.TrimSpace(id))] {
			out = append(out, id)
		}
	}
	return out
}

// CollectRowPrerequisiteIDs gathers ordered prerequisite IDs for every open row and records any
// targets missing from resolved into missingTargets (or targets directly when resolved is nil).
func CollectRowPrerequisiteIDs(
	n int,
	row func(int) (id string, open bool, after, blocked []string),
	edgeRefs map[string][]string,
	cancelled map[string]map[wireids.TodoID]bool,
	targets map[wireids.TodoID]todoview.BlockerTodo,
) ([][]wireids.TodoID, map[wireids.TodoID]todoview.BlockerTodo) {
	var prereqIDs [][]wireids.TodoID
	var missing map[wireids.TodoID]todoview.BlockerTodo
	for i := range n {
		id, open, after, blocked := row(i)
		if !open {
			continue
		}
		rowIDs := CollectPrerequisiteTodoIDs(id, FilterUncancelledAfter(after, cancelled[id]), blocked, edgeRefs[id])
		if len(rowIDs) == 0 {
			continue
		}
		if prereqIDs == nil {
			prereqIDs = make([][]wireids.TodoID, n)
		}
		prereqIDs[i] = rowIDs
		for _, depID := range rowIDs {
			if _, ok := targets[depID]; !ok {
				if missing == nil {
					missing = make(map[wireids.TodoID]todoview.BlockerTodo)
				}
				missing[depID] = todoview.BlockerTodo{}
			}
		}
	}
	return prereqIDs, missing
}

// CollectPlanPrerequisiteIDs extracts prerequisite to-do IDs across a plan's tasks, filtering out
// non-todo queue blockers (such as PR URLs) and recording sibling task titles for pre-start plans.
func CollectPlanPrerequisiteIDs(
	n int,
	task func(int) (selfID, todoID, title, reservedID string, after, todoAfter []string, allowAllQueueBlockers bool, queueBlockers []string),
	isKnownTodo func(string) bool,
) ([][]wireids.TodoID, []string, map[wireids.TodoID]todoview.BlockerTodo, map[wireids.TodoID]string) {
	var idsByTask [][]wireids.TodoID
	var todoIDs []string
	var targets map[wireids.TodoID]todoview.BlockerTodo
	var siblings map[wireids.TodoID]string
	for i := range n {
		selfID, todoID, _, _, after, todoAfter, allowAll, rawQueue := task(i)
		var qBlockers []string
		for _, ref := range rawQueue {
			trimmed := strings.TrimSpace(ref)
			if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n/:\\?#") {
				continue
			}
			if allowAll || strings.HasPrefix(trimmed, "todo_") || (isKnownTodo != nil && isKnownTodo(trimmed)) {
				qBlockers = append(qBlockers, trimmed)
			}
		}
		ids := CollectPrerequisiteTodoIDs(selfID, after, todoAfter, qBlockers)
		if len(ids) == 0 {
			continue
		}
		if idsByTask == nil {
			idsByTask = make([][]wireids.TodoID, n)
			targets = make(map[wireids.TodoID]todoview.BlockerTodo, len(ids))
			siblings = make(map[wireids.TodoID]string, n)
			for j := range n {
				_, otherTodoID, otherTitle, otherReserved, _, _, _, _ := task(j)
				if clean := strings.TrimSpace(otherTitle); clean != "" {
					if otherTodoID != "" {
						siblings[wireids.TodoID(otherTodoID)] = clean
					}
					if otherReserved != "" {
						siblings[wireids.TodoID(otherReserved)] = clean
					}
				}
			}
		}
		idsByTask[i] = ids
		if todoID != "" {
			todoIDs = append(todoIDs, todoID)
		}
		for _, id := range ids {
			targets[id] = todoview.BlockerTodo{}
		}
	}
	return idsByTask, todoIDs, targets, siblings
}

// ReconcilePlanTaskPrerequisiteIDs merges DB todo_done edges into a task's collected prerequisite IDs,
// omitting any ID whose edge was explicitly cancelled.
func ReconcilePlanTaskPrerequisiteIDs(todoID string, ids []wireids.TodoID, edgeRefs []string, cancelled map[wireids.TodoID]bool) []wireids.TodoID {
	if todoID == "" || (len(cancelled) == 0 && len(edgeRefs) == 0) {
		return ids
	}
	raw := make([]string, 0, len(ids))
	for _, id := range ids {
		if !cancelled[id] {
			raw = append(raw, id.String())
		}
	}
	return CollectPrerequisiteTodoIDs(todoID, raw, edgeRefs)
}

// ResolvePrerequisites resolves prerequisite wire entries from resolved blocker targets, DB edge states,
// explicit blocked IDs, and an optional custom acceptance check (for request-gated or RequireAcceptedAfter tasks).
func ResolvePrerequisites(
	ids []wireids.TodoID,
	targets map[wireids.TodoID]todoview.BlockerTodo,
	edgeStates map[wireids.TodoID]string,
	blockedIDs []string,
	siblingTitles map[wireids.TodoID]string,
	extension bool,
	accepted func(wireids.TodoID) (checked, done bool),
) []assistantwire.PlanTaskPrerequisite {
	return BuildPrerequisites(ids, func(id wireids.TodoID) (string, bool) {
		target := targets[id]
		title := target.Title
		if target.Status == "" {
			if !extension {
				if sibling := strings.TrimSpace(siblingTitles[id]); sibling != "" {
					title = sibling
				}
			}
			return title, false
		}
		if slices.Contains(blockedIDs, id.String()) {
			return title, false
		}
		if state, hasEdge := edgeStates[id]; hasEdge {
			return title, state == blockerStateDone
		}
		if accepted != nil {
			if checked, done := accepted(id); checked {
				return title, done
			}
		}
		return title, target.Status == assistantwire.TodoBlockerTargetStatusDone
	})
}

// MergeBlockerTargets combines base and extra blocker target maps without mutating base.
func MergeBlockerTargets(base, extra map[wireids.TodoID]todoview.BlockerTodo) map[wireids.TodoID]todoview.BlockerTodo {
	if len(extra) == 0 {
		return base
	}
	if len(base) == 0 {
		return extra
	}
	merged := make(map[wireids.TodoID]todoview.BlockerTodo, len(base)+len(extra))
	for id, t := range base {
		merged[id] = t
	}
	for id, t := range extra {
		merged[id] = t
	}
	return merged
}

// ResolveBlockerTargets fills targets in place using lookup (returning ok, title, cancelled, done).
func ResolveBlockerTargets(
	targets map[wireids.TodoID]todoview.BlockerTodo,
	fallback string,
	lookup func(id string) (ok bool, title string, cancelled, done bool),
) {
	for id := range targets {
		target := todoview.BlockerTodo{ID: id, Title: fallback}
		if ok, title, cancelled, done := lookup(id.String()); ok {
			if clean := strings.TrimSpace(title); clean != "" && clean != id.String() {
				target.Title = clean
			}
			switch {
			case cancelled:
				target.Status = assistantwire.TodoBlockerTargetStatusCancelled
			case done:
				target.Status = assistantwire.TodoBlockerTargetStatusDone
			default:
				target.Status = assistantwire.TodoBlockerTargetStatusOpen
			}
		}
		targets[id] = target
	}
}

// RedactBlockerTargets collects resolved target IDs, passes them to visible, and replaces any
// non-visible target with fallback and empty status so extension reads cannot leak hidden state.
func RedactBlockerTargets(
	targets map[wireids.TodoID]todoview.BlockerTodo,
	fallback string,
	visible func(ids []string) map[string]bool,
) {
	ids := make([]string, 0, len(targets))
	for id, target := range targets {
		if target.Status != "" {
			ids = append(ids, id.String())
		}
	}
	if len(ids) == 0 {
		return
	}
	shown := visible(ids)
	for id := range targets {
		if !shown[id.String()] {
			targets[id] = todoview.BlockerTodo{ID: id, Title: fallback}
		}
	}
}

// AddEdgeRefTargets adds every todo_done target ref from edgeRefs into targets.
func AddEdgeRefTargets(targets map[wireids.TodoID]todoview.BlockerTodo, edgeRefs map[string][]string) {
	for _, refs := range edgeRefs {
		for _, ref := range refs {
			if id := BlockerTodoID(blockerKindTodoDone, ref); id != "" {
				targets[id] = todoview.BlockerTodo{}
			}
		}
	}
}

// ProjectReadiness projects active readiness blockers and legacy after IDs into wire active blockers,
// readiness waits, and (when replaceAfter is true) the deduplicated active todo_done after slice.
func ProjectReadiness(
	nActive int,
	activeAt func(int) (id, kind, targetRef, state string, attempts int),
	afterIDs []string,
	targets map[wireids.TodoID]todoview.BlockerTodo,
	v2, replaceAfter bool,
	legacyTitle func(depID string) string,
) (activeBlockers []assistantwire.TodoActiveBlocker, waits []assistantwire.TodoWait, projectedAfter []string) {
	type rawEdge struct {
		id, kind, targetRef, state string
		attempts                   int
	}
	edges := make([]rawEdge, nActive)
	for i := range nActive {
		id, kind, targetRef, state, attempts := activeAt(i)
		edges[i] = rawEdge{id: id, kind: kind, targetRef: targetRef, state: state, attempts: attempts}
	}
	slices.SortFunc(edges, func(a, b rawEdge) int { return strings.Compare(a.id, b.id) })
	if replaceAfter {
		for _, b := range edges {
			if b.kind == blockerKindTodoDone {
				if ref := strings.TrimSpace(b.targetRef); ref != "" && !slices.Contains(projectedAfter, ref) {
					projectedAfter = append(projectedAfter, ref)
				}
			}
		}
	}
	var waitedOn map[wireids.TodoID]bool
	for _, b := range edges {
		wireKind := assistantwire.TodoActiveBlockerKind(b.kind)
		if b.kind == blockerKindPRMerged {
			wireKind = assistantwire.TodoActiveBlockerKindExternalPr
		}
		view := assistantwire.TodoActiveBlocker{
			ID:        assistantwire.TodoBlockerID(b.id),
			Kind:      wireKind,
			TargetRef: b.targetRef,
			State:     assistantwire.TodoBlockerState(b.state),
			Attempts:  b.attempts,
		}
		ref := b.targetRef
		var target todoview.BlockerTodo
		if v2 {
			target = targets[BlockerTodoID(b.kind, ref)]
			if target.ID != "" {
				view.TargetTitle, view.TargetStatus = target.Title, target.Status
				ref = target.ID.String()
			}
			activeBlockers = append(activeBlockers, view)
		}
		if slices.Contains(afterIDs, ref) {
			continue
		}
		if target.ID != "" {
			if waitedOn[target.ID] {
				continue
			}
			if waitedOn == nil {
				waitedOn = make(map[wireids.TodoID]bool)
			}
			waitedOn[target.ID] = true
		}
		waits = append(waits, todoview.BlockerWait(view))
	}
	for _, depID := range afterIDs {
		if v2 {
			waits = append(waits, todoview.PrerequisiteWait(targets[wireids.TodoID(depID)]))
			continue
		}
		waits = append(waits, assistantwire.TodoWait{
			Kind:      assistantwire.TodoWaitKindExternalEvent,
			WaitingOn: legacyTitle(depID),
		})
	}
	return activeBlockers, waits, projectedAfter
}
