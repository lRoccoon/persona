package inboxview

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Item snapshots the source and historical pointers carried by an Inbox row.
type Item struct {
	path    []assistantwire.ExternalRef
	forward string
	agent   string
	entity  EntityContext
}

func NewItem(path []assistantwire.ExternalRef, forward, agent string) Item {
	return Item{path: slices.Clone(path), forward: forward, agent: agent}
}

func (item Item) WithEntityContext(entity EntityContext) Item {
	item.entity = entity
	return item
}

// Hints holds only rows that carry a source path or a historical task pointer.
type Hints map[string]Item

func (h *Hints) Capture(id string, item Item) {
	if len(item.path) == 0 && item.forward == "" && item.agent == "" {
		return
	}
	if *h == nil {
		*h = make(Hints)
	}
	(*h)[id] = item
}

type TodoLinkStore interface {
	InboxTodoLinks(context.Context, []string) ([]db.InboxTodoLink, error)
}

// TodoBindingStore batch-reads live external bindings for Inbox item projection.
type TodoBindingStore interface {
	InboxTodoBindings(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error)
}

// BindingsReader extracts a batched external-binding reader when store implements TodoBindingStore.
func BindingsReader(store any) func(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error) {
	if s, ok := store.(TodoBindingStore); ok {
		return s.InboxTodoBindings
	}
	return nil
}

// SortWorkbenchItems orders open workbench Inbox items with items needing the owner first and newest first within.
func SortWorkbenchItems(items []assistantwire.WorkbenchItem) {
	needsYou := func(it assistantwire.WorkbenchItem) bool { return it.Tier == "action" || it.Urgent }
	slices.SortStableFunc(items, func(a, b assistantwire.WorkbenchItem) int {
		if na, nb := needsYou(a), needsYou(b); na != nb {
			if na {
				return -1
			}
			return 1
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
}

// WorkbenchProjectLimit returns how many leading sorted workbench items should receive read-time
// task projection: 0 skips projection, >0 caps at min(total, projectLimit), and <0 projects all.
func WorkbenchProjectLimit(total, projectLimit int) int {
	if total <= 0 || projectLimit == 0 {
		return 0
	}
	if projectLimit > 0 && projectLimit < total {
		return projectLimit
	}
	return total
}

// ProjectWorkbenchStatusLines resolves one batched read-time projection for the eligible workbench item IDs
// and writes each item's PrimaryConfirmedTaskStatusLine onto items in place. Only IDs explicitly listed in ids
// are eligible for write-back, even if a reader or hint map returns extra entries.
func ProjectWorkbenchStatusLines(
	ctx context.Context,
	lang i18n.Lang,
	items []assistantwire.WorkbenchItem,
	ids []string,
	hints Hints,
	links func(context.Context, []string) ([]db.InboxTodoLink, error),
	bindings func(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error),
	summaries func(context.Context, map[string]bool, map[string]bool) (TaskBatch, error),
) error {
	if len(items) == 0 || len(ids) == 0 {
		return nil
	}
	projected, err := Project(ctx, lang, ids, hints, links, bindings, summaries)
	if err != nil || len(projected) == 0 {
		return err
	}
	allowed := make(map[string]bool, len(ids))
	for _, id := range ids {
		allowed[id] = true
	}
	for i := range items {
		if !allowed[items[i].ID] {
			continue
		}
		if proj, ok := projected[items[i].ID]; ok {
			items[i].TaskStatusLine = PrimaryConfirmedTaskStatusLine(proj.LinkedTasks)
		}
	}
	return nil
}

// Project resolves one batch of item links, one batch of external bindings, and one batch of task summaries.
func Project(ctx context.Context, lang i18n.Lang, ids []string, hints Hints,
	links func(context.Context, []string) ([]db.InboxTodoLink, error),
	bindings func(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error),
	summaries func(context.Context, map[string]bool, map[string]bool) (TaskBatch, error),
) (map[string]assistantwire.InboxItemProjection, error) {
	if len(ids) == 0 || len(hints) == 0 && links == nil {
		return nil, nil
	}
	var rows []db.InboxTodoLink
	var err error
	if links != nil {
		rows, err = links(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	if len(rows) == 0 && len(hints) == 0 {
		return nil, nil
	}
	refs := make(map[assistantwire.ExternalRef]struct{})
	todoIDs := make(map[string]bool)
	for _, item := range hints {
		for _, ref := range item.path {
			refs[ref] = struct{}{}
		}
		for _, id := range [...]string{item.forward, item.agent} {
			if id != "" {
				todoIDs[id] = true
			}
		}
	}
	byInbox := make(map[string][]db.InboxTodoLink)
	backlinks := make(map[string]bool)
	for _, row := range rows {
		byInbox[row.InboxItem] = append(byInbox[row.InboxItem], row)
		if !row.Backlink && (isRejectedLink(row) || taskLinkStateRank(row) == 0) {
			continue
		}
		todoIDs[row.Todo] = true
		if row.Backlink {
			backlinks[row.Todo] = row.Captured
		}
	}
	byRef := make(map[assistantwire.ExternalRef][]assistantwire.ExternalBindingMatch)
	if bindings != nil && len(refs) > 0 {
		matches, err := bindings(ctx, slices.Collect(maps.Keys(refs)))
		if err != nil {
			return nil, err
		}
		for _, match := range matches {
			todoIDs[string(match.TargetID)] = true
			byRef[match.ExternalRef] = append(byRef[match.ExternalRef], match)
		}
	}
	var batch TaskBatch
	if len(todoIDs) > 0 && summaries != nil {
		batch, err = summaries(ctx, todoIDs, backlinks)
		if err != nil {
			return nil, err
		}
	}
	result := make(map[string]assistantwire.InboxItemProjection)
	for id, item := range hints {
		projection := projectItem(lang, item, byInbox[id], byRef, batch)
		if !empty(projection) {
			result[id] = projection
		}
		delete(byInbox, id)
	}
	for id, links := range byInbox {
		projection := projectItem(lang, Item{}, links, byRef, batch)
		if !empty(projection) {
			result[id] = projection
		}
	}
	return result, nil
}

func isRejectedLink(row db.InboxTodoLink) bool {
	return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.IsRejected, func() bool { return false })
}

func isConfirmedLink(row db.InboxTodoLink) bool {
	return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.AllowsAutomation, func() bool { return false })
}

// ActiveLinkedInboxItems returns the set of inbox item IDs holding at least one confirmed task link
// or unsuppressed todos.inbox_item backlink. Rejected tombstones suppress backlinks for the same
// (inbox_item_id, todo_id) pair, and unconfirmed suggested links do not block noise age-out.
func ActiveLinkedInboxItems(rows []db.InboxTodoLink) map[string]bool {
	type pair struct{ inbox, todo string }
	var rejected map[pair]bool
	for _, row := range rows {
		if !row.Backlink && isRejectedLink(row) {
			if rejected == nil {
				rejected = make(map[pair]bool)
			}
			rejected[pair{row.InboxItem, row.Todo}] = true
		}
	}
	linked := make(map[string]bool)
	for _, row := range rows {
		if row.Backlink {
			if !rejected[pair{row.InboxItem, row.Todo}] {
				linked[row.InboxItem] = true
			}
			continue
		}
		if isConfirmedLink(row) && !rejected[pair{row.InboxItem, row.Todo}] {
			linked[row.InboxItem] = true
		}
	}
	return linked
}

type linkedTaskMeta struct {
	via        assistantwire.InboxTaskVia
	binding    assistantwire.ExternalBindingID
	linkID     assistantwire.TaskLinkID
	state      assistantwire.TaskLinkState
	sourceKind assistantwire.TaskLinkSourceKind
	confidence assistantwire.TaskLinkConfidence
}

func taskLinkStateRank(row db.InboxTodoLink) int {
	switch linksadapt.WireStateFromRaw(row.State) {
	case assistantwire.TaskLinkStateConfirmed:
		return 2
	case assistantwire.TaskLinkStateSuggested:
		return 1
	default:
		return 0
	}
}

func betterTaskLink(candidate, current db.InboxTodoLink) bool {
	if r1, r2 := taskLinkStateRank(candidate), taskLinkStateRank(current); r1 != r2 {
		return r1 > r2
	}
	c1, c2 := linksadapt.ConfidenceFromRaw(candidate.Confidence), linksadapt.ConfidenceFromRaw(current.Confidence)
	if c1 != c2 {
		return c1.StrongerThan(c2)
	}
	if (candidate.LinkID != "") != (current.LinkID != "") {
		return candidate.LinkID != ""
	}
	return candidate.LinkID < current.LinkID
}

func projectItem(lang i18n.Lang, item Item, links []db.InboxTodoLink,
	bindings map[assistantwire.ExternalRef][]assistantwire.ExternalBindingMatch,
	batch TaskBatch,
) assistantwire.InboxItemProjection {
	out := assistantwire.InboxItemProjection{ExternalEntities: entities(lang, item.path, item.entity)}
	var rejected map[string]bool
	var bestLinks map[string]db.InboxTodoLink
	for _, link := range links {
		if link.Backlink {
			continue
		}
		if isRejectedLink(link) {
			if rejected == nil {
				rejected = make(map[string]bool)
			}
			rejected[link.Todo] = true
			continue
		}
		if taskLinkStateRank(link) == 0 {
			continue
		}
		if bestLinks == nil {
			bestLinks = make(map[string]db.InboxTodoLink)
		}
		if prev, exists := bestLinks[link.Todo]; !exists || betterTaskLink(link, prev) {
			bestLinks[link.Todo] = link
		}
	}
	var seen map[string]bool
	add := func(id string, meta linkedTaskMeta) {
		// Item-level rejected tombstones suppress item-level links, backlinks, and historical pointers;
		// live external entity bindings are managed independently via /external-bindings and stay visible.
		if rejected[id] && meta.via != assistantwire.InboxTaskViaEntity {
			return
		}
		task, ok := batch.tasks[id]
		if !ok || seen[id] || meta.via == assistantwire.InboxTaskViaEntity &&
			(task.Phase == assistantwire.CoreTaskPhaseDone || task.Phase == assistantwire.CoreTaskPhaseCancelled) {
			return
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		seen[id] = true
		ws := batch.progress[id]
		leaderName, leaderMachineID, leaderSessionID := batch.owners.Resolve(batch.hints[id], ws)
		linked := assistantwire.InboxLinkedTask{
			ID:              task.ID,
			Title:           task.Title,
			Phase:           task.Phase,
			Via:             meta.via,
			BindingID:       meta.binding,
			Following:       meta.binding != "",
			LinkID:          meta.linkID,
			LinkState:       meta.state,
			SourceKind:      meta.sourceKind,
			Confidence:      meta.confidence,
			LeaderName:      leaderName,
			LeaderMachineID: leaderMachineID,
			LeaderSessionID: leaderSessionID,
			StatusLine:      FormatTaskStatusLine(lang, task, ws, leaderName),
		}
		if !isTerminalTaskPhase(task.Phase) {
			if state := assistantwire.TaskProgressState(strings.TrimSpace(ws.ProgressState)); state.Valid() {
				linked.ProgressState = state
				linked.ProgressSummary = strings.TrimSpace(ws.ProgressSummary)
				linked.ProgressOn = strings.TrimSpace(ws.ProgressOn)
				if !ws.ProgressAt.IsZero() {
					linked.ProgressAt = ws.ProgressAt.UTC()
				}
			}
		}
		out.LinkedTasks = append(out.LinkedTasks, linked)
	}
	// Emit in strict authority order so confirmed associations are never downgraded to suggested:
	// 1) live entity bindings, 2) confirmed task_links, 3) forward/agent pointers, 4) unsuppressed
	// todos.inbox_item backlinks, and finally 5) unconfirmed suggested task_links.
	for _, ref := range item.path {
		for _, match := range bindings[ref] {
			add(string(match.TargetID), linkedTaskMeta{
				via:        assistantwire.InboxTaskViaEntity,
				binding:    match.BindingID,
				state:      assistantwire.TaskLinkStateConfirmed,
				sourceKind: assistantwire.TaskLinkSourceBinding,
			})
		}
	}
	for _, link := range bestLinks {
		if taskLinkStateRank(link) != 2 {
			continue
		}
		add(link.Todo, linkedTaskMeta{
			via:        assistantwire.InboxTaskViaLink,
			linkID:     assistantwire.TaskLinkID(link.LinkID),
			state:      linksadapt.WireStateFromRaw(link.State),
			sourceKind: linksadapt.WireSourceKindFromRaw(link.SourceKind),
			confidence: linksadapt.WireConfidenceFromRaw(link.Confidence),
		})
	}
	add(item.forward, linkedTaskMeta{
		via:        assistantwire.InboxTaskViaForward,
		state:      assistantwire.TaskLinkStateConfirmed,
		sourceKind: assistantwire.TaskLinkSourceForward,
	})
	add(item.agent, linkedTaskMeta{
		via:        assistantwire.InboxTaskViaAgent,
		state:      assistantwire.TaskLinkStateConfirmed,
		sourceKind: assistantwire.TaskLinkSourceManual,
	})
	for _, link := range links {
		if link.Backlink {
			add(link.Todo, linkedTaskMeta{
				via:        assistantwire.InboxTaskViaLink,
				state:      assistantwire.TaskLinkStateConfirmed,
				sourceKind: assistantwire.TaskLinkSourcePlan,
			})
			if entry, ok := batch.personal[link.Todo]; ok {
				out.LinkedPersonalTodos = append(out.LinkedPersonalTodos, entry)
			}
		}
	}
	for _, link := range bestLinks {
		if taskLinkStateRank(link) != 1 {
			continue
		}
		add(link.Todo, linkedTaskMeta{
			via:        assistantwire.InboxTaskViaLink,
			linkID:     assistantwire.TaskLinkID(link.LinkID),
			state:      linksadapt.WireStateFromRaw(link.State),
			sourceKind: linksadapt.WireSourceKindFromRaw(link.SourceKind),
			confidence: linksadapt.WireConfidenceFromRaw(link.Confidence),
		})
	}
	slices.SortFunc(out.LinkedTasks, func(a, b assistantwire.InboxLinkedTask) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(out.LinkedPersonalTodos, func(a, b assistantwire.InboxLinkedPersonalTodo) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// AppendProjections attaches live projections to the listed JSON objects, leaving the memoized bytes alone.
func AppendProjections(raws [][]byte, ids []string, projections map[string]assistantwire.InboxItemProjection) {
	if len(projections) == 0 {
		return
	}
	for i, id := range ids {
		if projection, ok := projections[id]; ok && !empty(projection) {
			fields, _ := json.Marshal(projection) // Contains only strings, bools, and their records and slices.
			raw := raws[i]
			raws[i] = slices.Concat(raw[:len(raw)-1], []byte{','}, fields[1:])
		}
	}
}

func empty(projection assistantwire.InboxItemProjection) bool {
	return len(projection.LinkedTasks) == 0 && len(projection.LinkedPersonalTodos) == 0 && len(projection.ExternalEntities) == 0
}
