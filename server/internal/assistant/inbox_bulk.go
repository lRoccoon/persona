package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/bulkretry"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Filing many items (or bringing them back) in one request: Clean up all over what the list shows, Mark all as seen / Clear all on
// a section, and their Undo (docs/assistant/inbox.md"Clean up all"). Done stays in Persona, as for one item: Feishu, the mail
// servers and the connectors are not told.

// inboxBulkMax caps Add to to-dos (an item makes a to-do); filing is bounded by its body's size (inboxreconcile, #31188).
const inboxBulkMax = 1000

// Why an item of a bulk request was left as it was.
const (
	bulkSkipMissing = "missing" // no such item (forgotten, or never there)
	bulkSkipChanged = "changed" // new messages came into it after the list the user acted on
)

type inboxBulkTarget struct {
	ID string `json:"id"`
	// Version is the item's `version` as listed; empty skips the check (the item as it is now).
	Version string `json:"version,omitempty"`
}

type inboxBulkSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type inboxBulkResult struct {
	// Changed are the items this request moved (done or back), as listed now: "Undo" sends these back.
	Changed []InboxItem `json:"changed"`
	// Unchanged were already in the state asked for (a retried request, another device): nothing written.
	Unchanged []string        `json:"unchanged"`
	Skipped   []inboxBulkSkip `json:"skipped"`
	// Failed are the ids whose requested state could not be written or confirmed while another filing is pending.
	// The client keeps them in the list and can retry. Additive: older clients see no changed entry for those ids.
	Failed []string `json:"failed"`
}

// Bulk actions (POST /api/v1/inbox/bulk).
const (
	bulkDone    = "done"
	bulkDismiss = "dismiss"
	bulkReopen  = "reopen" // Move back / Undo
	bulkTodo    = "todo"
	bulkTask    = "task"
)

func doneByAction(action string) string { return inboxreconcile.DoneByAction(action) }

type inboxBulkFilter = inboxreconcile.BulkFilter

// setInboxDoneBulk files (done) or brings back (!done) the targets in one go: setInboxBulk without a filter.
func (s *Service) setInboxDoneBulk(ctx context.Context, targets []inboxBulkTarget, done bool, now time.Time) inboxBulkResult {
	action := bulkReopen
	if done {
		action = bulkDone
	}
	return s.setInboxBulk(ctx, action, targets, nil, time.Time{}, now)
}

// setInboxBulk files (done / dismiss) or brings back (reopen) the targets, or with a filter the open items it picks
// that arrived by asOf, in one go, written and announced once: what one item's "Done" does (setInboxDone), many times.
// Filing is idempotent (an item already done keeps when and why it was done) and leaves what changed since the list
// the user acted on (a target's version, or under a filter what arrived after asOf), so what came in meanwhile is
// not filed unseen. Bringing back does not check it (an item done meanwhile by a reply elsewhere comes back too, as
// with "Move back" on one item).
func (s *Service) setInboxBulk(ctx context.Context, action string, targets []inboxBulkTarget, filter *inboxBulkFilter,
	asOf, now time.Time) inboxBulkResult {
	return s.setInboxBulkTodos(ctx, action, targets, filter, asOf, now, nil)
}

// setInboxBulkTodos is setInboxBulk; for bulkTodo, todoOf maps each item to the to-do made from it (the chain links it).
func (s *Service) setInboxBulkTodos(ctx context.Context, action string, targets []inboxBulkTarget, filter *inboxBulkFilter,
	asOf, now time.Time, todoOf map[string]string, undoArchive ...map[string]string) inboxBulkResult {
	done := action != bulkReopen
	if !done { // the done past ledger.ForgetAfter come back from their rows to be reopened (inbox_history.go)
		ids := make([]string, 0, len(targets))
		for _, t := range targets {
			ids = append(ids, t.ID)
		}
		s.restoreInbox(ctx, ids)
	}
	lt := make([]ledger.BulkTarget, len(targets))
	for i, t := range targets {
		lt[i] = ledger.NewBulkTarget(t.ID, t.Version)
	}
	params := ledger.NewBulkParams(action, lt, now).WithTodoOf(todoOf)
	if filter != nil {
		visCfg, allowed, extVis := inboxcontext.BulkVisibility(ctx)
		params = params.WithFilter(filter, asOf).WithVisibility(visCfg, allowed, extVis)
	}
	if len(undoArchive) > 0 {
		params = params.WithArchive(undoArchive[0])
	}
	res := s.inbox.BulkApply(ctx, params)
	out := inboxBulkResult{Changed: []InboxItem{}, Unchanged: []string{}, Skipped: []inboxBulkSkip{}, Failed: []string{}}
	for _, it := range res.Changed() {
		out.Changed = append(out.Changed, it)
	}
	out.Unchanged = append(out.Unchanged, res.Unchanged()...)
	for _, sk := range res.Skipped() {
		out.Skipped = append(out.Skipped, inboxBulkSkip{ID: sk.ID(), Reason: sk.Reason()})
	}
	out.Failed = append(out.Failed, res.Failed()...)
	for _, id := range res.SettledIDs() {
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerArchived)
	}
	return out
}

var errBulkTooMany = i18n.ErrEnglish("inbox-errors.bulk_limit")

// inboxBulkReply is POST /api/v1/inbox/bulk's answer: the result, the changed ids, and the request that undoes it.
type inboxBulkReply struct {
	Action string `json:"action"`
	inboxBulkResult
	IDs  []string       `json:"ids"`
	Undo *inboxBulkUndo `json:"undo,omitempty"`
}

type inboxBulkUndo struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
}

func appendMissingSkips(dst *[]inboxBulkSkip, ids []string, order map[string]int) {
	for _, id := range ids {
		*dst = append(*dst, inboxBulkSkip{ID: id, Reason: bulkSkipMissing})
	}
	inboxcontext.OrderSkips(*dst, func(s inboxBulkSkip) string { return s.ID }, order)
}

func (s *Service) inboxBulkRoutes() {
	s.handle("POST /api/v1/inbox/done", inboxreconcile.DoneHandler(s.inboxUp, func(
		w http.ResponseWriter, r *http.Request, raw []inboxreconcile.BulkTarget, done bool, now time.Time,
	) {
		inboxcontext.ServeBulk(inboxVisGate(s), w, r, false, toBulkTargets(raw),
			func(t inboxBulkTarget) string { return t.ID },
			func(ctx context.Context, kept []inboxBulkTarget) (inboxBulkResult, error) {
				return s.setInboxDoneBulk(ctx, kept, done, now), nil
			}, func(out *inboxBulkResult, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	}))
	s.handle("POST /api/v1/inbox/bulk", inboxreconcile.BulkHandler(s.inboxUp, func(
		w http.ResponseWriter, r *http.Request, action string, raw []inboxreconcile.BulkTarget,
		rf *inboxreconcile.BulkFilter, asOf, now time.Time,
	) {
		if action == "retry" {
			ctx := r.Context()
			cfg, err := s.inboxConfigFresh(ctx)
			if err != nil {
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
				return
			}
			rules := ledger.NewRetryRules(cfg.ReplyPolicy, cfg.Visibility, s.inboxVisibilityProviders(cfg.Visibility), cfg.Agent.Enabled)
			bulkretry.Serve(w, ctx, s.inbox.Book, raw, rf, asOf, inboxBulkMax, rules,
				func(id string) bool { return s.ownerStyleInboxItemIDExcluded(ctx, id, cfg.Visibility, true) },
				func(ctx context.Context, machine, sid string) bool {
					return s.ownerStyleSessionBlocked(ctx, machine, sid, true)
				}, s.handInbox)
			return
		}
		inboxcontext.ServeBulk(inboxVisGate(s), w, r, rf != nil, toBulkTargets(raw),
			func(t inboxBulkTarget) string { return t.ID },
			func(ctx context.Context, kept []inboxBulkTarget) (inboxBulkReply, error) {
				res := s.setInboxBulk(ctx, action, kept, rf, asOf, now)
				ids, undoAction, undoIDs := inboxcontext.BuildBulkReply(action, bulkReopen, res.Changed, func(it InboxItem) string { return it.ID })
				out := inboxBulkReply{Action: action, inboxBulkResult: res, IDs: ids}
				if undoAction != "" {
					out.Undo = &inboxBulkUndo{Action: undoAction, IDs: undoIDs}
				}
				return out, nil
			}, func(out *inboxBulkReply, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	}))
}

func toBulkTargets(in []inboxreconcile.BulkTarget) []inboxBulkTarget {
	out := make([]inboxBulkTarget, len(in))
	for i, t := range in {
		out[i] = inboxBulkTarget{ID: t.ID(), Version: t.Version()}
	}
	return out
}

// InboxTaskSources is the Inbox book side of the Task Kernel's manual commands.
func (s *Service) InboxTaskSources(ctx context.Context, ids []assistantwire.ExternalInboxItemID) ([]taskapp.InboxSource, error) {
	if err := s.inboxReady(ctx); err != nil {
		return nil, taskapp.ErrInboxUnavailable
	}
	s.restoreInbox(ctx, inboxTaskIDs(ids))
	b := &s.inbox
	b.Hold()
	defer b.Release()
	items := make([]taskapp.InboxSource, 0, len(ids))
	for _, id := range ids {
		if it := b.Held().Items()[string(id)]; it != nil && !it.VisibilityExcluded {
			snap := *it
			b.backfillExternalPath(&snap)
			event := inboxExternalUpdate(&snap)
			event.Title = clipRunesTo(strings.TrimSpace(it.Title), 200)
			event.Summary = strings.TrimSpace(firstNonEmpty(it.Summary, it.Preview))
			event.Path = slices.Clone(event.Path)
			version := assistantwire.TaskInboxVersion(record.VersionOf(it))
			items = append(items, taskapp.NewInboxSource(event, version, it.Source, it.EntityContext()))
		}
	}
	return items, nil
}

func inboxTaskIDs(ids []assistantwire.ExternalInboxItemID) []string {
	return inboxreconcile.InboxTaskIDs(ids)
}

// FileTaskInbox uses Inbox's regular filing and rollback path, with an exact archive credential for Undo.
func (s *Service) FileTaskInbox(ctx context.Context, task assistantwire.TaskID, items []assistantwire.TaskInboxArchive, undo bool) assistantwire.TaskInboxFiling {
	rawTargets, related, archives := inboxreconcile.PrepareTaskFiling(task, items)
	targets := toBulkTargets(rawTargets)
	action, stamps := bulkTask, []map[string]string(nil)
	if undo {
		action, stamps = bulkReopen, []map[string]string{archives}
		if s.inboxReady(ctx) != nil {
			return inboxreconcile.FailedTaskFiling(items)
		}
	}
	res := s.setInboxBulkTodos(ctx, action, targets, nil, time.Time{}, time.Now(), related, stamps...)
	skipped, changed := make([]string, len(res.Skipped)), make([]string, len(res.Changed))
	for i, e := range res.Skipped {
		skipped[i] = e.ID
	}
	for i, it := range res.Changed {
		changed[i] = it.ID
	}
	out := inboxreconcile.MapTaskFiling(res.Failed, skipped, changed)
	if !undo {
		u := assistantwire.TaskInboxUndo{}
		for _, t := range targets {
			if slices.Contains(res.Failed, t.ID) {
				continue
			}
			if id := s.inbox.TaskArchiveID(t.ID, t.Version, string(task)); id != "" {
				u.Items = append(u.Items, assistantwire.TaskInboxArchive{
					TaskInboxSelection: assistantwire.TaskInboxSelection{ID: assistantwire.ExternalInboxItemID(t.ID), Version: assistantwire.TaskInboxVersion(t.Version)},
					ArchiveID:          assistantwire.TaskInboxArchiveID(id)})
			}
		}
		if len(u.Items) > 0 {
			out.Undo = &u
		}
	}
	return out
}

// SyncInboxTaskLink reconciles in-memory Inbox pointers and triggers a list delta refresh after a task link write.
func (s *Service) SyncInboxTaskLink(ctx context.Context, item assistantwire.ExternalInboxItemID, clearTask, setTask assistantwire.TaskID) {
	if s.inboxReady(ctx) != nil {
		return
	}
	b := &s.inbox
	var w *ledger.Write
	var notify []assistantwire.InboxChangedItem
	b.Hold()
	if it := b.Held().Items()[string(item)]; it != nil {
		b.Relist(it.ID)
		changed := false
		if clearTask != "" {
			if it.Agent != nil && it.Agent.TodoID == string(clearTask) {
				w = ledger.BeginWrite(it)
				it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = "", "", false
				changed = true
			}
			if it.TodoForward != nil && it.TodoForward.TodoID == string(clearTask) {
				if w == nil {
					w = ledger.BeginWrite(it)
				}
				it.TodoForward = nil
				changed = true
			}
			if it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && it.Follow.TaskID == clearTask {
				if w == nil {
					w = ledger.BeginWrite(it)
				}
				it.Follow = nil
				if it.Handling != nil && it.Handling.State == HandlingWaiting {
					it.SetHandling(HandlingDone, "", time.Now())
				}
				changed = true
			}
		}
		if setTask != "" && it.Agent != nil && (it.Agent.TodoID == "" || it.Agent.TodoID == string(setTask)) {
			if it.Agent.TodoID != string(setTask) || it.Agent.TaskMatchOf != "" || it.Agent.TaskMatchHigh {
				if w == nil {
					w = ledger.BeginWrite(it)
				}
				it.Agent.TodoID = string(setTask)
				it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = "", false
				changed = true
			}
		}
		if changed && w != nil {
			b.Settle(w)
		} else {
			notify = []assistantwire.InboxChangedItem{{ID: it.ID, Source: it.Source, Kind: it.Kind, Title: it.Title}}
		}
	}
	b.Release()
	if w != nil {
		s.saveWrites(ctx, []*ledger.Write{w}, "its task link update")
	} else if len(notify) > 0 {
		s.inboxChanged(ctx, notify)
	}
	// A manual binding can match an older unforwarded event whose PR/task link did
	// not exist when its collection round ran. Run the idempotent forward pass now
	// instead of waiting for the next inbox collection (#26188). The forward ledger
	// makes the extra pass safe; a clear only removes a binding and needs no forward.
	if setTask != "" && s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
}

func (s *Service) inboxReconcileTools(ctx context.Context, machine, session string) []proto.Tool {
	start, identified, pending := s.startingToolCatalog(ctx, machine, session)
	if machine == "" || session == "" || pending && (!identified || start.Origin() == OriginInbox) || s.isPageRoutineConversation(ctx, machine, session) || s.isGuest(ctx, machine, session) || s.isInboxModelCall(ctx, machine, session, "") {
		return nil
	}
	return localizedMCPTools(toolsNamed([]string{inboxreconcile.ToolName}), s.toolLanguage(ctx))
}

func (s *Service) inboxReadAllowed(ctx context.Context, machine, session string, assistant bool) bool {
	if machine == "" || s.isGuest(ctx, machine, session) || s.isPageRoutineConversation(ctx, machine, session) {
		return false
	}
	if assistant {
		return session != ""
	}
	return !slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) inboxReadTools(ctx context.Context, machine, session string, assistant bool) []proto.Tool {
	if !s.inboxReadAllowed(ctx, machine, session, assistant) {
		return nil
	}
	return localizedMCPTools(toolsNamed(inboxreconcile.ReadToolNames), s.toolLanguage(ctx))
}

func (s *Service) toolInboxList(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunList(args, func() ([]inboxreconcile.ReadItem, error) {
		cfg, err := s.inboxConfigFresh(ctx)
		if err == nil {
			err = s.inboxReady(ctx)
		}
		if err != nil {
			return nil, err
		}
		return s.inbox.VisibleReadItems(cfg.Visibility, true), nil
	})
}

func (s *Service) toolInboxGet(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunGet(args, func(id string) (inboxreconcile.ReadItem, bool, error) {
		cfg, err := s.inboxConfigFresh(ctx)
		if err == nil {
			err = s.inboxReady(ctx)
		}
		if err != nil {
			return inboxreconcile.ReadItem{}, false, err
		}
		if view, ok := s.inbox.ReadItemForID(id, cfg.Visibility); ok {
			return view, true, nil
		}
		stored, ok, err := s.storedInboxItem(ctx, id)
		if err != nil || !ok {
			return inboxreconcile.ReadItem{}, false, err
		}
		view, visible := s.inbox.ReadStoredItem(&stored, cfg.Visibility)
		return view, visible, nil
	})
}

func (s *Service) toolInboxReconcile(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.Run(ctx, inboxReconcileHost{s}, args)
}

type inboxReconcileHost struct{ s *Service }

func (h inboxReconcileHost) Prepare(ctx context.Context) error {
	c, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	if c.conversation == "" || isOutwardReader(ctx) || h.s.isPageRoutineConversation(ctx, c.machine, c.conversation) {
		return errors.New("inbox_reconcile is only available in the owner's own assistant conversations")
	}
	if _, guest, err := h.s.guestOf(ctx, c.machine, c.conversation); err != nil || guest {
		return errors.New("inbox_reconcile is only available in the owner's own assistant conversations")
	}
	return h.s.inboxReady(ctx)
}

func (h inboxReconcileHost) Apply(ctx context.Context, req inboxreconcile.ParsedRequest, detail string, now time.Time) (assistantwire.InboxReconcileResult, error) {
	fullCfg, err := h.s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxReconcileResult{}, err
	}
	b, id, undo := &h.s.inbox, string(req.ItemID()), req.Action() == assistantwire.InboxReconcileUndo
	if undo {
		h.s.restoreInbox(ctx, []string{id})
	}
	stage := b.ReconcileStage(req, fullCfg.Visibility, detail, now)
	if guardErr := stage.GuardErr(); guardErr != nil {
		var res assistantwire.InboxReconcileResult
		switch {
		case errors.Is(guardErr, inboxreconcile.ErrAlreadyDone):
			res = inboxreconcile.DoneResult(req, false, stage.DoneBy(), stage.Version(), "")
		case errors.Is(guardErr, inboxreconcile.ErrAlreadyOpen):
			res = inboxreconcile.UndoResult(req, false, stage.Version())
		default:
			return assistantwire.InboxReconcileResult{}, guardErr
		}
		return res, nil
	}
	w := stage.Write()
	if h.s.saveWrites(ctx, []*ledger.Write{w}, "its inbox reconciliation")[id] {
		return assistantwire.InboxReconcileResult{}, errInboxNotPersisted
	}
	if stage.Tell() {
		h.s.tellSoon(ctx, stage.Item())
	}
	if undo {
		return inboxreconcile.UndoResult(req, true, stage.Version()), nil
	}
	return inboxreconcile.DoneResult(req, true, stage.DoneBy(), stage.Version(), stage.RecID()), nil
}
