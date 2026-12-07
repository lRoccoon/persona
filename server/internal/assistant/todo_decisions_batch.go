package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	maxBatchDecisionItems = 50
	maxBatchDecisionBody  = 512 << 10
)

// batchDecisionItem is one item in POST /api/v1/todos/decisions/batch (#15698).
// Each item must explicitly specify either an option or a custom reply; the server never auto-picks a default option.
type batchDecisionItem struct {
	TodoID          string `json:"todo_id"`
	Option          string `json:"option,omitempty"`
	Reply           string `json:"reply,omitempty"`
	ExpectedAskID   string `json:"expected_ask_id,omitempty"`
	ExpectedAskedAt string `json:"expected_asked_at,omitempty"`
}

// batchDecisionRequest is the body of POST /api/v1/todos/decisions/batch (#15698).
type batchDecisionRequest struct {
	Items []batchDecisionItem `json:"items"`
}

// batchDecisionResult is the per-item outcome of POST /api/v1/todos/decisions/batch (#15698).
type batchDecisionResult struct {
	TodoID string `json:"todo_id"`
	OK     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// batchDecisionResponse is the answer of POST /api/v1/todos/decisions/batch (#15698).
type batchDecisionResponse struct {
	Results   []batchDecisionResult `json:"results"`
	Succeeded int                   `json:"succeeded"`
	Failed    int                   `json:"failed"`
}

// todoDecisionsBatchRoute registers POST /api/v1/todos/decisions/batch (#15698)
// and GET /api/v1/todos/decisions/groups (#16433).
func (s *Service) todoDecisionsBatchRoute() {
	s.handle("GET /api/v1/todos/decisions/groups", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !s.settings(ctx).todosV2On() {
			apierr.WriteCode(w, http.StatusConflict, "todos_v2_disabled", errors.New("todos_v2 must be enabled to group pending decisions"))
			return
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		res := s.pendingDecisionGroups(ctx, r.Header.Get(RoleHeader) == roleExtension)
		apierr.WriteJSON(w, res)
	})
	s.handle("POST /api/v1/todos/decisions/batch", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		ctx := r.Context()
		if ownerFindingDropRequest(r) {
			ctx = withOwnerFindingDrop(ctx)
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		var in batchDecisionRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBatchDecisionBody)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		items, err := validateBatchDecisionItems(in.Items)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		res := s.resolveBatchDecisions(ctx, items)
		apierr.WriteJSON(w, res)
	})
}

func validateBatchDecisionItems(raw []batchDecisionItem) ([]batchDecisionItem, error) {
	if len(raw) == 0 || len(raw) > maxBatchDecisionItems {
		return nil, fmt.Errorf("items must contain between 1 and %d decision items", maxBatchDecisionItems)
	}
	seen := make(map[string]bool, len(raw))
	out := make([]batchDecisionItem, 0, len(raw))
	for i, it := range raw {
		it = cleanBatchDecisionItem(it)
		todoID := it.TodoID
		if todoID == "" {
			return nil, fmt.Errorf("items[%d]: todo_id cannot be empty", i)
		}
		if seen[todoID] {
			return nil, fmt.Errorf("items[%d]: duplicate todo_id %q", i, todoID)
		}
		seen[todoID] = true
		if err := validateBatchDecisionReply(it); err != nil {
			return nil, fmt.Errorf("items[%d]: %w", i, err)
		}
		out = append(out, it)
	}
	return out, nil
}

func cleanBatchDecisionItem(it batchDecisionItem) batchDecisionItem {
	it.TodoID = strings.TrimSpace(it.TodoID)
	it.Option = strings.TrimSpace(it.Option)
	it.Reply = strings.TrimSpace(it.Reply)
	it.ExpectedAskID = strings.TrimSpace(it.ExpectedAskID)
	it.ExpectedAskedAt = strings.TrimSpace(it.ExpectedAskedAt)
	return it
}

func validateBatchDecisionReply(it batchDecisionItem) error {
	switch {
	case it.Option == "" && it.Reply == "":
		return errors.New("option or reply must be specified")
	case it.Option != "" && it.Reply != "":
		return errors.New("specify either option or reply, not both")
	case utf8.RuneCountInString(it.Reply) > decisionTextMax:
		return fmt.Errorf("reply is longer than %d characters", decisionTextMax)
	}
	return nil
}

// errBatchDecisionIneligible is returned by a batchDecisionGuard when an item is not allowed
// to be confirmed in a grouped batch action (for example P0, irreversible, visible_to_others,
// only_owner_knows, non-reversible, or non-recommended decisions on a Feishu batch card).
var errBatchDecisionIneligible = i18n.ErrEnglish("assistant-reports.batch_item_ineligible")

type batchDecisionGuard func(ctx context.Context, t Todo, ask *acceptAsk, item batchDecisionItem) error

func (s *Service) resolveBatchDecisions(ctx context.Context, items []batchDecisionItem) batchDecisionResponse {
	return s.resolveBatchDecisionsGuarded(ctx, items, nil)
}

func (s *Service) resolveBatchDecisionsGuarded(ctx context.Context, items []batchDecisionItem, guard batchDecisionGuard) batchDecisionResponse {
	results := make([]batchDecisionResult, 0, len(items))
	succeeded, failed := 0, 0
	for _, item := range items {
		res := s.resolveBatchDecisionItem(ctx, item, guard)
		results = append(results, res)
		if res.OK {
			succeeded++
		} else {
			failed++
		}
	}
	if succeeded > 0 {
		s.todosChanged(ctx)
	}
	return batchDecisionResponse{
		Results:   results,
		Succeeded: succeeded,
		Failed:    failed,
	}
}

func (s *Service) resolveBatchDecisionItem(ctx context.Context, item batchDecisionItem, guard batchDecisionGuard) batchDecisionResult {
	err := s.answerBatchDecision(ctx, item, guard)
	if err != nil {
		return batchDecisionResult{
			TodoID: item.TodoID,
			Status: batchDecisionErrStatus(err),
			Error:  s.batchDecisionErrText(ctx, err),
		}
	}
	return batchDecisionResult{TodoID: item.TodoID, OK: true}
}

func (s *Service) answerBatchDecision(ctx context.Context, item batchDecisionItem, guard batchDecisionGuard) error {
	// Every item in an owner-facing batch confirmation is an explicit answer, whether it chooses an option or writes
	// a reply. Mark both branches here; the text path also marks itself for non-batch callers (#24559).
	ctx = withOwnerDecisionAnswer(ctx)
	id := item.TodoID
	s.reviewDismissals.actions.acquire(id)
	defer s.reviewDismissals.actions.release(id)
	t, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	if t.DoneAt != nil {
		return db.ErrTodoCompleted
	}
	round, err := s.expectedDecisionRound(ctx, id, item.ExpectedAskID, item.ExpectedAskedAt)
	if err != nil {
		return err
	}
	if guard != nil {
		ask, err := s.askRound(ctx, id, round)
		if err != nil {
			return err
		}
		if ask == nil {
			return errAskStale
		}
		if err := guard(ctx, t, ask, item); err != nil {
			return err
		}
	}
	var result acceptResult
	if item.Option != "" {
		// Batch approval does not individually inspect each follow-up message preview; fail closed.
		result, err = s.chooseOptionLocked(withoutCompositeOneShot(ctx), id, round, item.Option)
	} else {
		result, err = s.answerDecisionTextFromAppLocked(ctx, id, round, item.Reply)
	}
	if errors.Is(err, db.ErrTodoCompleted) && writeDelivered(err) == "none" {
		return errAskStale
	}
	if err == nil && !result.taken {
		return errAskStale
	}
	return err
}

func batchDecisionErrStatus(err error) int {
	if writeDelivered(err) != "none" {
		return http.StatusBadGateway
	}
	switch {
	case errors.Is(err, errBatchDecisionIneligible):
		return http.StatusForbidden
	case errors.Is(err, errAskStale), errors.Is(err, db.ErrTodoCompleted):
		return http.StatusConflict
	case errors.Is(err, errDecisionOption):
		return http.StatusBadRequest
	case errors.Is(err, errAcceptStore):
		return http.StatusServiceUnavailable
	case errors.Is(err, db.ErrTodoNotFound):
		return http.StatusNotFound
	case nodeRefusal(err):
		return http.StatusLocked
	default:
		return http.StatusBadGateway
	}
}

func (s *Service) batchDecisionErrText(ctx context.Context, err error) string {
	return i18n.Localize(err, s.models().RequestCtxLang(ctx))
}

type pendingDecisionEntry struct {
	todo     Todo
	ask      todoAsk
	blockers []db.TodoBlockerRow
}

func batchDecisionCandidate(todo Todo, ask *todoAsk) bool {
	return todo.DoneAt == nil && ask != nil && ask.Outcome == outcomeDecide && len(ask.Questions) == 0 &&
		slices.ContainsFunc(ask.Options, func(o DecisionOption) bool { return strings.TrimSpace(o.Label) != "" })
}

func (s *Service) pendingDecisionGroups(ctx context.Context, isExtension bool) assistantwire.TodoDecisionGroupsResponse {
	pending, titlesByID := s.pendingDecisionEntries(ctx, isExtension)
	return s.groupPendingDecisions(ctx, pending, titlesByID, s.settings(ctx).todosV2On())
}

func (s *Service) pendingDecisionEntries(ctx context.Context, isExtension bool) ([]pendingDecisionEntry, map[string]string) {
	s.todos.mu.RLock()
	openTodos := make([]Todo, 0, len(s.todos.todos))
	titlesByID := make(map[string]string, len(s.todos.todos))
	for _, t := range s.todos.todos {
		titlesByID[t.ID] = strings.TrimSpace(t.Title)
		if t.DoneAt == nil {
			openTodos = append(openTodos, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()

	asks := s.todoAsks(ctx)
	pending := make([]pendingDecisionEntry, 0, len(asks))
	for _, t := range openTodos {
		ask := asks[t.ID]
		if !batchDecisionCandidate(t, &ask) {
			continue
		}
		if dismissed, err := s.decisionDismissed(ctx, t); dismissed || err != nil {
			continue
		}
		if round, err := s.askRound(ctx, t.ID, ask.AskedAt.Format(timeKeyLayout)); err != nil || round == nil {
			continue
		}
		pending = append(pending, pendingDecisionEntry{todo: t, ask: ask})
	}

	if isExtension && len(pending) > 0 {
		ids := make([]string, len(pending))
		for i := range pending {
			ids[i] = pending[i].todo.ID
		}
		hidden := s.todosHidden(ctx, ids, nil)
		filtered := pending[:0]
		for _, p := range pending {
			if !hidden[p.todo.ID] {
				filtered = append(filtered, p)
			}
		}
		pending = filtered
	}
	return pending, titlesByID
}

func (s *Service) groupPendingDecisions(ctx context.Context, pending []pendingDecisionEntry, titlesByID map[string]string, includeBlockers bool) assistantwire.TodoDecisionGroupsResponse {
	if len(pending) == 0 {
		return assistantwire.TodoDecisionGroupsResponse{Groups: []assistantwire.TodoDecisionGroup{}, TotalPending: 0}
	}

	// Deterministic order before counting/grouping.
	slices.SortFunc(pending, func(a, b pendingDecisionEntry) int {
		return strings.Compare(a.todo.ID, b.todo.ID)
	})

	blockersByTodo := map[string][]db.TodoBlockerRow{}
	if includeBlockers {
		if bst := s.todoBlockerDB(); bst != nil {
			if rows, err := bst.ListActiveTodoBlockers(ctx); err == nil {
				for _, row := range rows {
					if strings.TrimSpace(row.TargetRef) == "" {
						continue
					}
					blockersByTodo[row.TodoID] = append(blockersByTodo[row.TodoID], row)
				}
			}
		}
	}
	for i := range pending {
		rows := blockersByTodo[pending[i].todo.ID]
		slices.SortFunc(rows, func(a, b db.TodoBlockerRow) int {
			return cmp.Or(
				strings.Compare(normalizeDecisionCauseRef(a.TargetRef), normalizeDecisionCauseRef(b.TargetRef)),
				strings.Compare(a.ID, b.ID),
			)
		})
		pending[i].blockers = rows
	}

	blockerCounts := map[string]int{}
	blockerKind := map[string]string{}
	prCounts := map[string]int{}
	parentCounts := map[string]int{}
	fallbackCounts := map[string]int{}

	for _, p := range pending {
		seenRef := map[string]bool{}
		for _, b := range p.blockers {
			ref := normalizeDecisionCauseRef(b.TargetRef)
			if ref == "" || seenRef[ref] {
				continue
			}
			seenRef[ref] = true
			blockerCounts[ref]++
			if _, ok := blockerKind[ref]; !ok {
				blockerKind[ref] = strings.TrimSpace(b.Kind)
			}
		}
		if pr := normalizeDecisionCauseRef(p.todo.PRURL); pr != "" {
			prCounts[pr]++
		}
		if parent := strings.TrimSpace(p.todo.PartOf); parent != "" {
			parentCounts[parent]++
		}
		if fk, _ := decisionFallbackKey(p); fk != "" {
			fallbackCounts[fk]++
		}
	}

	byKey := map[string]*assistantwire.TodoDecisionGroup{}
	addToGroup := func(key string, causeKind assistantwire.TodoDecisionCauseKind, label, url, todoID string) {
		g, ok := byKey[key]
		if !ok {
			g = &assistantwire.TodoDecisionGroup{
				Key:       key,
				CauseKind: causeKind,
				Label:     label,
				URL:       url,
			}
			byKey[key] = g
		}
		g.TodoIds = append(g.TodoIds, wireids.TodoID(todoID))
	}

	for _, p := range pending {
		// 1. Shared active persistent blocker target_ref (2+ pending decisions sharing same ref).
		bestRef, bestCount := "", 0
		for _, b := range p.blockers {
			ref := normalizeDecisionCauseRef(b.TargetRef)
			if c := blockerCounts[ref]; c >= 2 {
				if c > bestCount || (c == bestCount && (bestRef == "" || ref < bestRef)) {
					bestRef, bestCount = ref, c
				}
			}
		}
		if bestRef != "" {
			label := bestRef
			if k := blockerKind[bestRef]; k != "" {
				label = k + ": " + bestRef
			}
			url := ""
			if isHTTPURL(bestRef) {
				url = bestRef
			}
			addToGroup("blocker:"+bestRef, assistantwire.TodoDecisionCauseKindSharedBlocker, label, url, p.todo.ID)
			continue
		}

		// 2. Shared PRURL.
		if pr := normalizeDecisionCauseRef(p.todo.PRURL); pr != "" && prCounts[pr] >= 2 {
			url := ""
			if isHTTPURL(pr) {
				url = pr
			}
			addToGroup("pr:"+pr, assistantwire.TodoDecisionCauseKindSharedPr, pr, url, p.todo.ID)
			continue
		}

		// 3. Shared PartOf parent goal.
		if parent := strings.TrimSpace(p.todo.PartOf); parent != "" && parentCounts[parent] >= 2 {
			label := titlesByID[parent]
			if label == "" {
				label = parent
			}
			addToGroup("parent:"+parent, assistantwire.TodoDecisionCauseKindSharedParent, label, "", p.todo.ID)
			continue
		}

		// 4. Fallback: same direction_id (or project) + normalized ask reason, else singleton.
		if fk, reasonLabel := decisionFallbackKey(p); fk != "" && fallbackCounts[fk] >= 2 {
			addToGroup("cause:"+fk, assistantwire.TodoDecisionCauseKindSharedCause, reasonLabel, "", p.todo.ID)
			continue
		}

		label := strings.TrimSpace(p.todo.Title)
		if label == "" {
			label = p.todo.ID
		}
		url := normalizeDecisionCauseRef(p.todo.PRURL)
		if url == "" {
			url = normalizeDecisionCauseRef(p.ask.Link)
		}
		if !isHTTPURL(url) {
			url = ""
		}
		addToGroup("todo:"+p.todo.ID, assistantwire.TodoDecisionCauseKindSingleton, label, url, p.todo.ID)
	}

	groups := make([]assistantwire.TodoDecisionGroup, 0, len(byKey))
	for _, g := range byKey {
		slices.Sort(g.TodoIds)
		g.Count = len(g.TodoIds)
		groups = append(groups, *g)
	}
	slices.SortFunc(groups, func(a, b assistantwire.TodoDecisionGroup) int {
		return cmp.Or(
			cmp.Compare(b.Count, a.Count),
			strings.Compare(a.Key, b.Key),
		)
	})
	return assistantwire.TodoDecisionGroupsResponse{
		Groups:       groups,
		TotalPending: len(pending),
	}
}

func normalizeDecisionCauseRef(raw string) string {
	s := strings.TrimSpace(raw)
	if isHTTPURL(s) {
		s = strings.TrimRight(s, "/")
	}
	return s
}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func decisionFallbackKey(p pendingDecisionEntry) (string, string) {
	scope := strings.TrimSpace(p.todo.DirectionID)
	if scope == "" {
		scope = strings.TrimSpace(p.todo.Project)
	}
	if scope == "" {
		return "", ""
	}
	reason := cmp.Or(strings.TrimSpace(p.ask.Question), strings.TrimSpace(p.ask.Verdict))
	if reason == "" && p.todo.Supervision != nil {
		for i := len(p.todo.Supervision.Reviews) - 1; i >= 0; i-- {
			if r := strings.TrimSpace(p.todo.Supervision.Reviews[i].Reason); r != "" {
				reason = r
				break
			}
		}
	}
	norm := strings.ToLower(strings.Join(strings.Fields(reason), " "))
	if norm == "" {
		return "", ""
	}
	return scope + "|" + norm, reason
}
