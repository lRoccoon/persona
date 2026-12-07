package assistant

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Server-owned board projection tree for todos_v2 (#15774): computes status groups (with top-level
// goal folding and blocked/needs-you child surfacing), direction groups (preferring explicit
// direction_id), the By-to-do sidebar folded tree, and unified summary counts in one deterministic
// pass so clients stay thin renderers.

const (
	boardSectionNeedsYou      = assistantwire.TodoBoardSectionKeyNeedsYou
	boardSectionCanWait       = assistantwire.TodoBoardSectionKeyCanWait
	boardSectionInProgress    = assistantwire.TodoBoardSectionKeyInProgress
	boardSectionPendingReview = assistantwire.TodoBoardSectionKeyPendingReview
	boardSectionWaiting       = assistantwire.TodoBoardSectionKeyWaiting
	boardSectionTodo          = assistantwire.TodoBoardSectionKeyTodo
	boardSectionSomeday       = assistantwire.TodoBoardSectionKeySomeday
	boardSectionDone          = assistantwire.TodoBoardSectionKeyDone
	boardSectionCancelled     = assistantwire.TodoBoardSectionKeyCancelled
)

type todoBoardItemMeta struct {
	item        listedTodo
	section     assistantwire.TodoBoardSectionKey
	subOrder    int
	viewRank    int
	rootGoalID  string
	surfaced    bool
	needsYou    bool
	carried     bool
	directionID string
	itemType    string
}

type todoBoardOptions struct {
	foldChildren        bool
	includeOpenChildren bool
	listCounts          *assistantwire.TodoCounts // Legacy rollup. When nil, count all tasks in their own buckets.
}

// buildTodoBoardProjectionWithOptions deterministically computes the complete server-owned board projection tree
// for GET /api/v1/todos under todos_v2=true from the projected rows and their list counts.
func buildTodoBoardProjectionWithOptions(items []listedTodo, directions map[string]string, foldChildren bool, listCounts assistantwire.TodoCounts) *assistantwire.TodoBoardProjection {
	return projectTodoBoard(items, directions, todoBoardOptions{foldChildren: foldChildren, listCounts: &listCounts})
}

func projectTodoBoard(items []listedTodo, directions map[string]string, options todoBoardOptions) *assistantwire.TodoBoardProjection {
	metaByID := make(map[string]*todoBoardItemMeta, len(items))
	orderedIDs := make([]string, 0, len(items))
	legacy := options.listCounts != nil

	for _, item := range items {
		if item.ID == "" {
			continue
		}
		if _, dup := metaByID[item.ID]; dup {
			continue
		}
		sec, sub := classifyBoardSection(item)
		rank := math.MaxInt
		needsYou := sec == boardSectionNeedsYou
		if item.View != nil {
			rank = item.View.Rank
		}
		if legacy {
			needsYou = needsYou && !item.Quiet
			if item.View != nil {
				needsYou = projectionViewNeedsYou(*item.View, item.Quiet)
			}
		}
		itemType := strings.TrimSpace(item.ItemType)
		if itemType == "" {
			itemType = effectiveTodoItemType(item.Todo, false)
		}
		metaByID[item.ID] = &todoBoardItemMeta{
			item:        item,
			section:     sec,
			subOrder:    sub,
			viewRank:    rank,
			directionID: item.EffectiveDirectionID,
			itemType:    itemType,
			needsYou:    needsYou,
		}
		orderedIDs = append(orderedIDs, item.ID)
	}

	// The legacy board summary follows the list's direct-parent rollup even when folding is disabled.
	countedBySection := make(map[assistantwire.TodoBoardSectionKey]int, len(assistantwire.TodoBoardSectionKeys))
	for _, id := range orderedIDs {
		m := metaByID[id]
		parent := metaByID[m.item.PartOf]
		if !legacy {
			if parent != nil && parent != m {
				addBoardChildSummary(parent, m)
			}
			continue
		}
		if parent != nil {
			m.carried = todoBoardCarried(m.item, parent.item, parent.section)
		}
		if !m.carried {
			countedBySection[m.section]++
		}
	}

	// Sort all items deterministically before resolving folding so output never depends on input order.
	slices.SortFunc(orderedIDs, func(a, b string) int {
		return compareBoardMeta(metaByID[a], metaByID[b])
	})

	// Resolve the ancestor that carries hidden descendants and the children that surface as blockers.
	foldedChildren := make(map[string][]wireids.TodoID)
	surfacedChildren := make(map[string][]wireids.TodoID)
	if options.foldChildren {
		for _, id := range orderedIDs {
			m := metaByID[id]
			if options.includeOpenChildren && !isBoardClosedSection(m.section) {
				continue
			}
			rootID := resolveBoardFoldTarget(id, metaByID, options.includeOpenChildren)
			if rootID == "" {
				continue
			}
			// Never fold an open child under a closed parent; open work must stay visible.
			if isBoardClosedSection(metaByID[rootID].section) && !isBoardClosedSection(m.section) {
				continue
			}
			m.rootGoalID = rootID
			if m.section == boardSectionNeedsYou {
				m.surfaced = true
				surfacedChildren[rootID] = append(surfacedChildren[rootID], wireids.TodoID(id))
			} else {
				foldedChildren[rootID] = append(foldedChildren[rootID], wireids.TodoID(id))
			}
		}
	}

	// 1. Build status_groups.
	rawBySection := make(map[assistantwire.TodoBoardSectionKey]int, len(assistantwire.TodoBoardSectionKeys))
	entriesBySection := make(map[assistantwire.TodoBoardSectionKey][]assistantwire.TodoBoardEntry, len(assistantwire.TodoBoardSectionKeys))
	for _, key := range assistantwire.TodoBoardSectionKeys {
		entriesBySection[key] = []assistantwire.TodoBoardEntry{}
	}

	for _, id := range orderedIDs {
		m := metaByID[id]
		rawBySection[m.section]++
		// Folded non-surfaced children live inside their ancestor's entry.
		if m.rootGoalID != "" && !m.surfaced {
			continue
		}
		entry := assistantwire.TodoBoardEntry{
			TodoID:       wireids.TodoID(id),
			ChildSummary: m.item.ChildSummary,
			ParentTitle:  m.item.ParentTitle,
		}
		if options.includeOpenChildren && isBoardOpenSection(m.section) {
			parent := metaByID[m.item.PartOf]
			if parent != nil && parent != m && parent.directionID == m.directionID && isBoardOpenSection(parent.section) {
				entry.PartOf = wireids.TodoID(parent.item.ID)
			}
		}
		if fc := foldedChildren[id]; len(fc) > 0 {
			entry.FoldedChildIds = fc
			entry.FoldedCount = len(fc)
		}
		if sc := surfacedChildren[id]; len(sc) > 0 {
			entry.SurfacedChildIds = sc
		}
		entriesBySection[m.section] = append(entriesBySection[m.section], entry)
	}

	statusGroups := make([]assistantwire.TodoBoardStatusGroup, 0, len(assistantwire.TodoBoardSectionKeys))
	for _, key := range assistantwire.TodoBoardSectionKeys {
		entries := entriesBySection[key]
		statusGroups = append(statusGroups, assistantwire.TodoBoardStatusGroup{
			Key:          key,
			TotalCount:   rawBySection[key],
			VisibleCount: len(entries),
			Entries:      entries,
		})
	}

	var counts assistantwire.TodoBoardCounts
	if legacy {
		counts = boardCountsFromSections(countedBySection, *options.listCounts)
	} else {
		listCounts := assistantwire.TodoCounts{NeedsYou: rawBySection[boardSectionNeedsYou]}
		for _, group := range statusGroups {
			if isBoardOpenSection(group.Key) {
				listCounts.Open += group.TotalCount
			}
		}
		counts = boardCountsFromSections(rawBySection, listCounts)
	}

	// 2. Build direction_groups.
	dirBuckets := make(map[string][]*todoBoardItemMeta)
	for _, id := range orderedIDs {
		m := metaByID[id]
		dirBuckets[m.directionID] = append(dirBuckets[m.directionID], m)
	}

	directionGroups := make([]assistantwire.TodoBoardDirectionGroup, 0, len(dirBuckets))
	for dirID, bucket := range dirBuckets {
		slices.SortFunc(bucket, compareBoardDirectionMember)
		var dc assistantwire.TodoBoardDirectionCounts
		todoIDs := make([]wireids.TodoID, 0, len(bucket))
		for _, m := range bucket {
			todoIDs = append(todoIDs, wireids.TodoID(m.item.ID))
			dc.Total++
			if m.needsYou && !m.carried {
				dc.NeedsYou++
			}
			switch m.section {
			case boardSectionInProgress:
				dc.InProgress++
			case boardSectionPendingReview:
				dc.PendingReview++
			case boardSectionWaiting:
				dc.Waiting++
			case boardSectionDone:
				dc.Done++
			}
		}
		label := ""
		if dirID != "" && directions != nil {
			label = strings.TrimSpace(directions[dirID])
		}
		directionGroups = append(directionGroups, assistantwire.TodoBoardDirectionGroup{
			DirectionID: wireids.ConversationID(dirID),
			Label:       label,
			Counts:      dc,
			TodoIds:     todoIDs,
		})
	}

	slices.SortFunc(directionGroups, compareBoardDirectionGroup)

	// 3. Build sidebar_tree (open top-level items + surfaced blockers, ordered by urgency).
	sidebarTree := make([]assistantwire.TodoBoardSidebarNode, 0)
	for _, id := range orderedIDs {
		m := metaByID[id]
		if !isBoardOpenSection(m.section) {
			continue
		}
		if m.rootGoalID != "" && !m.surfaced {
			continue
		}
		fc := foldedChildren[id]
		sc := surfacedChildren[id]
		needsYouCount := 0
		activeCount := 0
		if m.needsYou {
			needsYouCount++
		}
		if m.section == boardSectionInProgress || m.section == boardSectionPendingReview {
			activeCount++
		}
		for _, cid := range fc {
			cm := metaByID[string(cid)]
			if cm.needsYou && !(cm.carried && m.needsYou) {
				needsYouCount++
			}
			if cm.section == boardSectionInProgress || cm.section == boardSectionPendingReview {
				activeCount++
			}
		}
		for _, cid := range sc {
			cm := metaByID[string(cid)]
			if cm.needsYou && !(cm.carried && m.needsYou) {
				needsYouCount++
			}
			if cm.section == boardSectionInProgress || cm.section == boardSectionPendingReview {
				activeCount++
			}
		}
		node := assistantwire.TodoBoardSidebarNode{
			TodoID:        wireids.TodoID(id),
			Section:       m.section,
			ItemType:      assistantwire.TodoBoardItemType(m.itemType),
			DirectionID:   wireids.ConversationID(m.directionID),
			FoldedCount:   len(fc),
			NeedsYouCount: needsYouCount,
			ActiveCount:   activeCount,
			ChildSummary:  m.item.ChildSummary,
			ParentTitle:   m.item.ParentTitle,
		}
		if len(fc) > 0 {
			node.ChildIds = fc
		}
		if len(sc) > 0 {
			node.SurfacedChildIds = sc
		}
		sidebarTree = append(sidebarTree, node)
	}

	return &assistantwire.TodoBoardProjection{
		StatusGroups:    statusGroups,
		DirectionGroups: directionGroups,
		SidebarTree:     sidebarTree,
		Counts:          counts,
	}
}

func boardCountsFromSections(sections map[assistantwire.TodoBoardSectionKey]int, list assistantwire.TodoCounts) assistantwire.TodoBoardCounts {
	return assistantwire.TodoBoardCounts{
		NeedsYou:      list.NeedsYou,
		CanWait:       sections[boardSectionCanWait],
		InProgress:    sections[boardSectionInProgress],
		PendingReview: sections[boardSectionPendingReview],
		Waiting:       sections[boardSectionWaiting],
		Todo:          sections[boardSectionTodo],
		Someday:       sections[boardSectionSomeday],
		Done:          sections[boardSectionDone],
		Cancelled:     sections[boardSectionCancelled],
		OpenTotal:     list.Open,
	}
}

func addBoardChildSummary(parent, child *todoBoardItemMeta) {
	if parent.item.ChildSummary == nil {
		parent.item.ChildSummary = &assistantwire.TodoChildSummary{}
	}
	sum := parent.item.ChildSummary
	sum.Total++
	if isBoardClosedSection(child.section) {
		sum.Done++
	}
	if isBoardOpenSection(child.section) {
		sum.Open++
	}
	switch child.section {
	case boardSectionNeedsYou:
		sum.NeedsYou++
	case boardSectionInProgress, boardSectionPendingReview:
		sum.Working++
	}
}

func todoBoardCarried(row, parent listedTodo, parentSection assistantwire.TodoBoardSectionKey) bool {
	// A canonical parent does not carry its step's own action.
	return todoCarriedByParent(row.Todo, !isBoardClosedSection(parentSection)) &&
		(parent.stateSection == "" || row.View.Section != assistantwire.TodoListSectionNeedsYou)
}

func boardSectionPriority(section assistantwire.TodoBoardSectionKey) int {
	if i := slices.Index(assistantwire.TodoBoardSectionKeys[:], section); i >= 0 {
		return i
	}
	return len(assistantwire.TodoBoardSectionKeys)
}

func isBoardClosedSection(section assistantwire.TodoBoardSectionKey) bool {
	return section == boardSectionDone || section == boardSectionCancelled
}

func isBoardOpenSection(section assistantwire.TodoBoardSectionKey) bool {
	switch section {
	case boardSectionNeedsYou, boardSectionCanWait, boardSectionInProgress, boardSectionPendingReview, boardSectionWaiting, boardSectionTodo:
		return true
	default:
		return false
	}
}

// classifyBoardSection maps a listedTodo to a board section and a deterministic
// sub-section priority, respecting the server-computed todo_view when present.
func classifyBoardSection(t listedTodo) (section assistantwire.TodoBoardSectionKey, subOrder int) {
	if t.stateSection != "" {
		if t.stateSection == "can_wait" && t.View != nil && t.View.Section == assistantwire.TodoListSectionNeedsYou && t.View.CanWait {
			return boardSectionNeedsYou, 0
		}
		if t.stateSection == string(assistantwire.TodoListSectionWorking) {
			return boardSectionInProgress, 0
		}
		return assistantwire.TodoBoardSectionKey(t.stateSection), 0
	}
	if v := t.View; v != nil {
		switch {
		case v.Reason == assistantwire.TodoReasonCanceled || projectionViewIsClosed(*v) && t.Cancelled():
			return boardSectionCancelled, 0
		case v.Section == assistantwire.TodoListSectionCanWait:
			return boardSectionCanWait, 0
		case v.Section == assistantwire.TodoListSectionNeedsYou || v.Phase == assistantwire.TodoPhaseNeedsYou:
			return boardSectionNeedsYou, 0
		case projectionViewIsClosed(*v):
			if v.Section == assistantwire.TodoListSectionJustFinished {
				return boardSectionDone, 0
			}
			return boardSectionDone, 1
		case v.Section == assistantwire.TodoListSectionSomeday || v.Phase == assistantwire.TodoPhaseSomeday:
			return boardSectionSomeday, 0
		case t.Supervision != nil && t.Supervision.State == reviewPending:
			return boardSectionPendingReview, 0
		case v.Section == assistantwire.TodoListSectionJustFinished:
			return boardSectionPendingReview, 1
		case v.Section == assistantwire.TodoListSectionWorking || v.Phase == assistantwire.TodoPhaseWorking:
			return boardSectionInProgress, 0
		case v.Section == assistantwire.TodoListSectionWaiting || v.Phase == assistantwire.TodoPhaseWaiting:
			return boardSectionWaiting, 0
		default:
			return boardSectionTodo, 0
		}
	}

	// Fallback for direct unit-test inputs without precomputed View.
	switch {
	case t.Cancelled():
		return boardSectionCancelled, 0
	case t.closedForGood():
		return boardSectionDone, 1
	case t.SomedayUntil != nil:
		return boardSectionSomeday, 0
	case t.StartError != "" || t.Ask != nil || (t.Supervision != nil && t.Supervision.State == reviewNeedsUser):
		return boardSectionNeedsYou, 0
	case t.Supervision != nil && t.Supervision.State == reviewPending:
		return boardSectionPendingReview, 0
	case t.Supervision != nil && t.Supervision.State == reviewParked,
		t.Wait != nil,
		repoGateOpenNonDraftPR(t.RepoGate):
		return boardSectionWaiting, 0
	default:
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				return boardSectionInProgress, 0
			}
		}
		return boardSectionTodo, 0
	}
}

// resolveBoardFoldTarget walks part_of to the root of the folded group. In the direction tree the group ends
// at the first nonterminal ancestor or direction boundary.
func resolveBoardFoldTarget(id string, metaByID map[string]*todoBoardItemMeta, directionTree bool) string {
	start := metaByID[id]
	if start == nil {
		return ""
	}
	parent := strings.TrimSpace(start.item.PartOf)
	if parent == "" || parent == id || metaByID[parent] == nil {
		return ""
	}
	visited := map[string]bool{id: true}
	cur := parent
	for cur != "" {
		if visited[cur] {
			return ""
		}
		visited[cur] = true
		node := metaByID[cur]
		if node == nil {
			return ""
		}
		if directionTree && node.directionID != start.directionID {
			return ""
		}
		next := strings.TrimSpace(node.item.PartOf)
		ancestor := metaByID[next]
		if next == "" || next == cur || ancestor == nil {
			return cur
		}
		if directionTree && (!isBoardClosedSection(node.section) || ancestor.directionID != node.directionID) {
			return cur
		}
		cur = next
	}
	return ""
}

// resolveDirectDirectionID resolves a to-do's own direction without traversing part_of links:
//  1. Explicit direction_id (trimmed; never overridden).
//  2. The supervisor's direction, including the owner of a task-leader Agent, when present in directions.
//  3. origin when present in directions.
func (tb *treeBuild) resolveDirectDirectionID(t listedTodo, directions map[string]string) string {
	if dirID := strings.TrimSpace(t.DirectionID); dirID != "" {
		return dirID
	}
	if t.directionStored || len(directions) == 0 {
		return ""
	}
	if sup := strings.TrimSpace(tb.taskOwner(t.Todo)); sup != "" {
		if _, ok := directions[sup]; ok {
			return sup
		}
	}
	if origin := strings.TrimSpace(t.Origin); origin != "" {
		if _, ok := directions[origin]; ok {
			return origin
		}
	}
	return ""
}

// resolveEffectiveDirections uses persisted ownership. The older attribution rules below apply
// only to rows created before direction was explicitly stored:
//  1. Explicit direction_id (trimmed; never overridden).
//  2. The supervisor's direction (when present in directions).
//  3. origin (when present in directions).
//  4. part_of ancestor chain inheritance (nearest ancestor with a resolved direction).
//  5. Unanimous subtree child fallback for undirected umbrella parents: if all directed descendants
//     agree on one single direction in directions, inherit it for the parent and propagate to any
//     undirected siblings under that parent.
func (tb *treeBuild) resolveEffectiveDirections(items []listedTodo, directions map[string]string) map[string]string {
	if !slices.ContainsFunc(items, func(t listedTodo) bool { return !t.directionStored && t.DirectionID == "" }) {
		resolved := make(map[string]string, len(items))
		for _, t := range items {
			resolved[t.ID] = t.DirectionID
		}
		return resolved
	}
	byID := make(map[string]listedTodo, len(items))
	direct := make(map[string]string, len(items))
	orderedIDs := make([]string, 0, len(items))

	for _, item := range items {
		if item.ID == "" {
			continue
		}
		if _, dup := byID[item.ID]; dup {
			continue
		}
		byID[item.ID] = item
		direct[item.ID] = tb.resolveDirectDirectionID(item, directions)
		orderedIDs = append(orderedIDs, item.ID)
	}

	children := make(map[string][]string)
	for _, id := range orderedIDs {
		parentID := strings.TrimSpace(byID[id].PartOf)
		if parentID == "" || parentID == id {
			continue
		}
		if _, ok := byID[parentID]; !ok {
			continue
		}
		children[parentID] = append(children[parentID], id)
	}

	// Pass 2: cycle-safe ancestor chain inheritance from direct directions.
	resolved := make(map[string]string, len(orderedIDs))
	for _, id := range orderedIDs {
		if d := direct[id]; d != "" || byID[id].directionStored {
			resolved[id] = d
			continue
		}
		visited := map[string]bool{id: true}
		cur := strings.TrimSpace(byID[id].PartOf)
		for cur != "" && !visited[cur] {
			visited[cur] = true
			parent, ok := byID[cur]
			if !ok {
				break
			}
			if d := direct[cur]; d != "" {
				resolved[id] = d
				break
			}
			cur = strings.TrimSpace(parent.PartOf)
		}
	}

	// Pass 3: unanimous subtree child fallback for undirected umbrella parents.
	if len(directions) > 0 {
		umbrella := make(map[string]string)
		for _, id := range orderedIDs {
			if resolved[id] != "" || byID[id].directionStored || len(children[id]) == 0 {
				continue
			}
			visited := map[string]bool{id: true}
			queue := append([]string(nil), children[id]...)
			sole := ""
			conflict := false
			for len(queue) > 0 && !conflict {
				descID := queue[0]
				queue = queue[1:]
				if visited[descID] {
					continue
				}
				visited[descID] = true
				if d := resolved[descID]; d != "" {
					if sole == "" {
						sole = d
					} else if sole != d {
						conflict = true
						break
					}
				}
				if kids := children[descID]; len(kids) > 0 {
					queue = append(queue, kids...)
				}
			}
			if !conflict && sole != "" {
				if _, known := directions[sole]; known {
					umbrella[id] = sole
				}
			}
		}
		if len(umbrella) > 0 {
			for id, dirID := range umbrella {
				resolved[id] = dirID
			}
			// Pass 4: propagate newly resolved umbrella parent directions to undirected descendants.
			for _, id := range orderedIDs {
				if resolved[id] != "" || byID[id].directionStored {
					continue
				}
				visited := map[string]bool{id: true}
				cur := strings.TrimSpace(byID[id].PartOf)
				for cur != "" && !visited[cur] {
					visited[cur] = true
					parent, ok := byID[cur]
					if !ok {
						break
					}
					if d := resolved[cur]; d != "" {
						resolved[id] = d
						break
					}
					cur = strings.TrimSpace(parent.PartOf)
				}
			}
		}
	}

	return resolved
}

// populateTodoEffectiveDirections attaches read-only effective_direction_id and
// effective_direction_name onto each listedTodo in items. Callers must invoke this only when
// todos_v2 is enabled.
func (s *Service) populateTodoEffectiveDirections(items []listedTodo, directions map[string]string) {
	if len(items) == 0 {
		return
	}
	resolved := s.directionOwners(items).resolveEffectiveDirections(items, directions)
	for i := range items {
		dirID := resolved[items[i].ID]
		items[i].EffectiveDirectionID = dirID
		items[i].EffectiveDirectionName = strings.TrimSpace(directions[dirID])
	}
}

func compareBoardMeta(a, b *todoBoardItemMeta) int {
	return cmp.Or(
		cmp.Compare(boardSectionPriority(a.section), boardSectionPriority(b.section)),
		cmp.Compare(a.subOrder, b.subOrder),
		cmp.Compare(a.viewRank, b.viewRank),
		b.item.CreatedAt.Compare(a.item.CreatedAt),
		strings.Compare(a.item.ID, b.item.ID),
	)
}

func compareBoardDirectionMember(a, b *todoBoardItemMeta) int {
	aIsChild := a.rootGoalID != ""
	bIsChild := b.rootGoalID != ""
	childOrder := 0
	if !aIsChild && bIsChild {
		childOrder = -1
	} else if aIsChild && !bIsChild {
		childOrder = 1
	}
	return cmp.Or(
		cmp.Compare(boardSectionPriority(a.section), boardSectionPriority(b.section)),
		childOrder,
		cmp.Compare(a.subOrder, b.subOrder),
		cmp.Compare(a.viewRank, b.viewRank),
		b.item.CreatedAt.Compare(a.item.CreatedAt),
		strings.Compare(a.item.ID, b.item.ID),
	)
}

func compareBoardDirectionGroup(a, b assistantwire.TodoBoardDirectionGroup) int {
	// Ungrouped ("") is always sorted last.
	if a.DirectionID == "" && b.DirectionID != "" {
		return 1
	}
	if a.DirectionID != "" && b.DirectionID == "" {
		return -1
	}
	aHasNeeds := a.Counts.NeedsYou > 0
	bHasNeeds := b.Counts.NeedsYou > 0
	if aHasNeeds != bHasNeeds {
		if aHasNeeds {
			return -1
		}
		return 1
	}
	if aHasNeeds && a.Counts.NeedsYou != b.Counts.NeedsYou {
		return cmp.Compare(b.Counts.NeedsYou, a.Counts.NeedsYou)
	}
	aHasActive := a.Counts.InProgress > 0
	bHasActive := b.Counts.InProgress > 0
	if aHasActive != bHasActive {
		if aHasActive {
			return -1
		}
		return 1
	}
	if aHasActive && a.Counts.InProgress != b.Counts.InProgress {
		return cmp.Compare(b.Counts.InProgress, a.Counts.InProgress)
	}
	return cmp.Or(
		cmp.Compare(b.Counts.Total, a.Counts.Total),
		cmp.Compare(a.DirectionID, b.DirectionID),
	)
}
