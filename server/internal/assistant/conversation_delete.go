package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	deletedConversationsKey = db.ConversationDeletionsKey
	deletedConversationsTTL = 2 * time.Second
)

type durableConversationDeletions interface {
	PutConversationDeletion(context.Context, string, string, json.RawMessage) error
	ConversationDeletion(context.Context, string, string) (json.RawMessage, bool, error)
	ConversationDeletedID(context.Context, string) (bool, error)
}

// A tombstone keeps reference identity, never the deleted conversation's words.
// The computer's transcript, task origins and previously derived records remain.
type deletedConversation struct {
	Hidden  bool      `json:"hidden_segment,omitempty"`
	Machine string    `json:"machine_id"`
	ID      string    `json:"session_id"`
	Space   string    `json:"space,omitempty"`
	At      time.Time `json:"at"`
}

type conversationDeleteBook struct {
	mu       sync.Mutex
	loaded   bool
	loadedAt time.Time
	now      func() time.Time
	rows     map[string]deletedConversation
}

func (b *conversationDeleteBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (s *Service) loadDeletedConversations(ctx context.Context) error {
	b := &s.deletedConversations
	st := s.store()
	_, durable := st.(durableConversationDeletions)
	if b.loaded && !durable {
		return nil
	}
	rows := map[string]deletedConversation{}
	if st != nil {
		if _, err := st.Setting(bgDeletionReadCtx(ctx), deletedConversationsKey, &rows); err != nil {
			return err
		}
	}
	if rows == nil {
		rows = map[string]deletedConversation{}
	}
	b.rows, b.loaded, b.loadedAt = rows, true, b.clock()
	return nil
}

func (s *Service) loadDeletedConversationsCached(ctx context.Context) error {
	b := &s.deletedConversations
	st := s.store()
	_, durable := st.(durableConversationDeletions)
	if b.loaded {
		if !durable {
			return nil
		}
		if !b.loadedAt.IsZero() {
			if age := b.clock().Sub(b.loadedAt); age >= 0 && age < bgDeletionCacheTTL(ctx, deletedConversationsTTL) {
				return nil
			}
		}
	}
	return s.loadDeletedConversations(ctx)
}

// deletedConversationRows returns a copy of the deletion ledger rows, loading or refreshing the cached ledger under
// its lock. Callers outside this file use it instead of touching the book's lock or map directly.
func (s *Service) deletedConversationRows(ctx context.Context) ([]deletedConversation, error) {
	b := &s.deletedConversations
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadDeletedConversations(ctx); err != nil {
		return nil, err
	}
	return slices.Collect(maps.Values(b.rows)), nil
}

// deletedConversationsSnapshot returns the cached deletion ledger, loading or
// refreshing it when empty or past its durable TTL. Callers must treat the
// returned map as read-only.
func (s *Service) deletedConversationsSnapshot(ctx context.Context) (map[string]deletedConversation, error) {
	b := &s.deletedConversations
	b.mu.Lock()
	err := s.loadDeletedConversationsCached(ctx)
	rows := b.rows
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *Service) refreshDurableConversationDeletion(ctx context.Context, machine, id string, row deletedConversation) {
	b := &s.deletedConversations
	b.mu.Lock()
	defer b.mu.Unlock()
	if st := s.store(); st != nil {
		rows := map[string]deletedConversation{}
		if _, err := st.Setting(ctx, deletedConversationsKey, &rows); err == nil {
			if rows == nil {
				rows = map[string]deletedConversation{}
			}
			key := runtimeListID(machine, id)
			if _, ok := rows[key]; !ok {
				rows[key] = row
			}
			b.rows, b.loaded, b.loadedAt = rows, true, b.clock()
			return
		}
	}
	next := make(map[string]deletedConversation, len(b.rows)+1)
	for k, v := range b.rows {
		next[k] = v
	}
	next[runtimeListID(machine, id)] = row
	b.rows, b.loaded, b.loadedAt = next, false, time.Time{}
}

func (s *Service) deletedConversation(ctx context.Context, machine, id string) (deletedConversation, bool, error) {
	if st, ok := s.store().(durableConversationDeletions); ok {
		for _, alias := range s.physicalAliases(machine) {
			raw, found, err := st.ConversationDeletion(ctx, alias, id)
			if err != nil {
				return deletedConversation{}, false, err
			}
			if !found {
				continue
			}
			var row deletedConversation
			if err := json.Unmarshal(raw, &row); err != nil {
				return row, false, err
			}
			return row, true, nil
		}
		return deletedConversation{}, false, nil
	}
	b := &s.deletedConversations
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadDeletedConversations(ctx); err != nil {
		return deletedConversation{}, false, err
	}
	if len(b.rows) == 0 {
		return deletedConversation{}, false, nil
	}
	for _, alias := range s.physicalAliases(machine) {
		if row, ok := lookupRuntimeListID(b.rows, alias, id); ok {
			return row, true, nil
		}
	}
	return deletedConversation{}, false, nil
}

func (s *Service) conversationDeletedError(ctx context.Context) error {
	return &rpc.Error{Code: "conversation_deleted", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.deleted")}
}

func (s *Service) conversationAvailable(ctx context.Context, machine, id string) error {
	if err := logicalhistory.CheckReservedWebBundleSessions(id); err != nil || id == "" {
		return err
	}
	_, deleted, err := s.deletedConversation(ctx, machine, id)
	if err != nil {
		return err
	}
	if deleted {
		return s.conversationDeletedError(ctx)
	}
	return nil
}

// deletedRow is also sent through fleet.sessions so the hub can enforce the
// manager's decision on old links and subscriptions, even while it reconnects.
func (s *Service) deletedRow(ctx context.Context, row deletedConversation) proto.Session {
	session := proto.Session{MachineID: row.Machine, SessionID: row.ID, Assistant: true,
		Space: row.Space, Title: i18n.T(s.lang(ctx), "assistant-conversation_delete.deleted"), Status: proto.StatusOffline}
	session.SetDeleted(true)
	return session
}

func (s *Service) deletionRows(ctx context.Context, machine string, list []proto.Session, complete bool) []proto.Session {
	rows, err := s.deletedConversationsSnapshot(ctx)
	if err != nil {
		rejectTodoListCache(ctx)
		// Do not expose assistant history while its deletion ledger is unreadable.
		kept := list[:0]
		for _, row := range list {
			if !row.Assistant {
				kept = append(kept, row)
			}
		}
		return kept
	}
	if len(rows) == 0 {
		return list
	}
	aliases := s.physicalAliases(machine)
	var seen map[string]bool
	w := 0
	for i := range list {
		sid := list[i].SessionID
		var (
			row     deletedConversation
			deleted bool
		)
		for _, alias := range aliases {
			if r, ok := lookupRuntimeListID(rows, alias, sid); ok {
				r.Machine = machine
				row, deleted = r, true
				break
			}
		}
		if deleted {
			if row.Hidden {
				continue
			}
			list[w] = s.deletedRow(ctx, row)
			if complete {
				if seen == nil {
					seen = map[string]bool{}
				}
				seen[row.ID] = true
			}
			w++
			continue
		}
		if w != i {
			list[w] = list[i]
		}
		w++
	}
	list = list[:w]
	if complete {
		var missing []deletedConversation
		d := s.logicalHistory().PhysicalDevices()
		var canonical string
		if d != nil && machine != "" {
			canonical = d.Canonical(machine)
		}
		for _, row := range rows {
			if seen[row.ID] || row.Hidden || row.Machine == "" || machine == "" {
				continue
			}
			same := row.Machine == machine
			if !same && d != nil {
				same = d.Canonical(row.Machine) == canonical
			}
			if same {
				row.Machine = machine
				if seen == nil {
					seen = map[string]bool{}
				}
				seen[row.ID] = true
				missing = append(missing, row)
			}
		}
		if len(missing) > 0 {
			sort.Slice(missing, func(i, j int) bool { return missing[i].ID < missing[j].ID })
			list = slices.Grow(list, len(missing))
			for _, row := range missing {
				list = append(list, s.deletedRow(ctx, row))
			}
		}
	}
	return list
}

func (s *Service) deleteConversation(ctx context.Context, machine, id string) error {
	_, err := s.deleteConversationWithOptions(ctx, machine, id, false)
	return err
}

func (s *Service) deleteConversationWithOptions(ctx context.Context, machine, id string, endDirection bool) (bool, error) {
	if s.isLeader(ctx, id) {
		if err := s.repairDirectionLeaders(ctx); errors.Is(err, settings.ErrProfileConflict) {
			return false, &rpc.Error{Code: "cleanup_conflict", Message: i18n.T(s.lang(ctx), "extension-status.settings_moved")}
		} else if err != nil {
			return false, err
		}
	}
	// Writes still out on a node for it come back first, with no lock held (conversation_inflight.go).
	s.conversationGuard.drain(ctx, id, conversationDeleteDrain)
	// Main replacement and sending cannot race the eligibility check and commit.
	defer s.mainConversation().Hold().Release()
	defer s.conversationGuard.HoldExclusive()()
	if !validSessionID(id) || machine == "" {
		return false, &rpc.Error{Code: "bad_request", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.invalid")}
	}
	if s.devs != nil && !s.devs.Has(machine) {
		return false, &rpc.Error{Code: "not_found", Message: i18n.T(s.lang(ctx), "devices-api.unknown_machine")}
	}
	machine, err := s.deletionMachine(machine, id)
	if err != nil {
		return false, err // a marker under the wrong id would leave the root and its content behind
	}
	if row, ok, err := s.deletedConversation(ctx, machine, id); err != nil {
		return false, err
	} else if ok {
		if _, durable := s.store().(durableConversationDeletions); durable {
			s.refreshDurableConversationDeletion(ctx, machine, id, row)
		}
		return false, s.finishDeletedConversation(ctx, machine, id)
	}
	if s.conversationGuard.busy(id) { // a write is still out on a node for it
		return false, &rpc.Error{Code: "conversation_busy", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.busy")}
	}
	cfg := s.settings(ctx)
	seat, _ := s.activeSupervisor(ctx, id)
	isLead := seat.IsDirection() || s.isLeader(ctx, id)
	isGrouped, err := s.tags.GroupedForDelete(ctx, s, cfg.ConversationGroups, cfg.ConversationTagFilters, id, s.archive().Has(id))
	if err != nil {
		return false, err
	}
	if key := convpins.DeleteProtectionKeyForWithGroup(cfg.Main == id || s.isBackground(ctx, id), isLead, convpins.HasPin(cfg.PinnedConversations, id), isGrouped, endDirection); key != "" {
		return false, &rpc.Error{Code: "conversation_protected", Message: i18n.T(s.lang(ctx), key)}
	}
	var d directionowner.Direction
	var loaded bool
	if endDirection {
		d, _, loaded = s.directions().Snapshot(ctx, id)
	}
	endingDirection, canHandBack, err := convpins.PrepareDeleteDirection(endDirection, isLead, loaded, d.Outside != nil, d.EndedAt != nil, s.lang(ctx), errDirectionUnavailable)
	if err != nil {
		return false, err
	}
	c, found := s.session(ctx, machine, id)
	if !found || !c.Assistant {
		return false, &rpc.Error{Code: "not_found", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.unknown")}
	}
	if s.fleetOn() {
		if row, ok := s.decoratedSession(machine, id); ok {
			c = row
		}
	}
	waiting, readable := s.relayWaitingFor(id)
	if !readable {
		return false, i18n.Err("assistant-conversation_delete.queue_unavailable")
	}
	if c.Starting || c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.PendingInteractions > 0 || backgroundRunning(c) ||
		(c.Compaction != nil && c.Compaction.State == proto.CompactionRunning) || len(c.Queued) > 0 || waiting {
		return false, &rpc.Error{Code: "conversation_busy", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.busy")}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	visitOpenTodos := func(yield func(origin, supervisor string) bool) {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		for _, task := range s.todos.todos {
			if task.DoneAt == nil && !task.Cancelled() && !yield(task.Origin, supervisorOf(*task)) {
				return
			}
		}
	}
	mainReady := canHandBack && cfg.Main != "" && cfg.Main != id && s.transferTarget(ctx, cfg, cfg.Main) == nil
	blocked, needsHandBack := convpins.DeleteEndTasksPlan(id, cfg.Main, canHandBack, mainReady, visitOpenTodos)
	if blocked {
		return false, &rpc.Error{Code: "conversation_busy", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.tasks_active")}
	}
	directionEnded, err := convpins.RunDeleteDirectionEnd(id, endingDirection, needsHandBack, s.lang(ctx),
		func() (bool, error) { r, e := s.editPin(ctx, convpins.EndDirectionForDelete(id)); return r.Ended, e },
		func() bool { seat, _ := s.activeSupervisor(ctx, id); return seat.IsDirection() },
		func() { s.handBackDirectionTasks(context.WithoutCancel(ctx), id) },
		visitOpenTodos)
	if err != nil {
		return directionEnded, err
	}
	row := deletedConversation{Machine: machine, ID: id, Space: spaceOf(c), At: time.Now().UTC()}
	if err := s.commitConversationDeletion(ctx, row); err != nil {
		return directionEnded, err
	}
	s.directionTreeSoon()
	return directionEnded, s.finishDeletedConversation(ctx, machine, id)
}

// searchIndex gets the chat search index on first use, including for a Service a test builds as a literal.
func (s *Service) searchIndex() *searchindex.Component {
	if c := s.search.Load(); c != nil {
		return c
	}
	s.search.CompareAndSwap(nil, assembly.NewSearchIndex(s, s, assembly.SearchIndexPorts{
		ConversationAvailable: s.conversationAvailable,
		ConversationDeleted: func(ctx context.Context, machine, id string) (bool, error) {
			_, deleted, err := s.deletedConversation(ctx, machine, id)
			return deleted, err
		},
		Conversations: func(ctx context.Context) ([]proto.Session, string) {
			return s.conversations(ctx, true, "")
		},
		DeletionFence:      func() sync.Locker { return s.conversationGuard.ReadLocker() },
		DeletionLedger:     s.searchDeletionLedger,
		LogicalIndexCached: s.logicalHistory().LogicalIndexCached,
		MachineID: func(ctx context.Context) string {
			return s.settings(ctx).MachineID
		},
		OwnerLines:      s.searchOwnerLines,
		PhysicalAliases: s.physicalAliases,
		StoreDurable:    func() bool { return s.todoDB() != nil },
	}))
	return s.search.Load()
}

// searchDeletionLedger reads the cached deleted-conversation rows and each computer's names once. A nil ledger means
// there are no rows or the snapshot could not be read.
func (s *Service) searchDeletionLedger(ctx context.Context) func(machine, session string) bool {
	rows, err := s.deletedConversationsSnapshot(ctx)
	if err != nil || len(rows) == 0 {
		return nil
	}
	aliasesByMachine := map[string][]string{}
	return func(machine, session string) bool {
		aliases, ok := aliasesByMachine[machine]
		if !ok {
			aliases = s.physicalAliases(machine)
			aliasesByMachine[machine] = aliases
		}
		for _, alias := range aliases {
			if _, found := lookupRuntimeListID(rows, alias, session); found {
				return true
			}
		}
		return false
	}
}

// finishDeletedConversation is what a deletion takes along once its tombstone is committed: the conversation's chat
// search index entries, the owner's queued lines, its tags and direction filing. A retry finishes it too.
func (s *Service) finishDeletedConversation(ctx context.Context, machine, id string) error {
	if err := s.supervisors(ctx).EndSpaceConversation(ctx, id, "deleted"); err != nil {
		return err
	}
	if pins, placed := slices.Clone(s.settings(ctx).PinnedConversations), slices.Clone(s.settings(ctx).AgentConversations); convpins.DropPin(&pins, id) || convpins.DropPlacement(&placed, id) { // no pin/placement: profile and cache stay as they are
		if _, err := s.editPin(ctx, convpins.Cleanup(id)); errors.Is(err, settings.ErrProfileConflict) {
			return &rpc.Error{Code: "cleanup_conflict", Message: i18n.T(s.lang(ctx), "extension-status.settings_moved")}
		} else if err != nil {
			return err
		}
	}
	s.invalidateSpaceCatalog()
	s.clearConversationOriginDevice(id)
	s.logicalHistory().ConversationDeleted(machine, id)
	s.historyWake()
	if err := errors.Join(s.searchIndex().Drop(ctx, machine, id), s.ownerWords().DropConversation(ctx, machine, id), s.startingAssistants.Profiles().ForgetSession(ctx, s.store(), id, s.canonical(machine))); err != nil {
		return err
	}
	// A deleted conversation takes its user-defined tags and direction filing with it; a missing record is fine.
	if err := s.tagEditor().Drop(ctx, id); errors.Is(err, convtags.ErrGroupsChanged) {
		return &rpc.Error{Code: "cleanup_conflict", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.tags_changed")}
	} else if err != nil {
		return err
	}
	if err := s.dropDirectionSession(ctx, machine, id); err != nil {
		return err
	}
	s.sessionsChanged(machine)
	s.publish(ctx)
	return nil
}

// A pin or sidebar group racing with deletion must either protect this chat or see its tombstone.
func (s *Service) commitConversationDeletion(ctx context.Context, row deletedConversation) error {
	s.prefs.change.Lock()
	defer s.prefs.change.Unlock()
	machine, id := row.Machine, row.ID
	cfg := s.settings(ctx)
	isLead := s.isLeader(ctx, id)
	isGrouped, err := s.tags.GroupedForDelete(ctx, s, cfg.ConversationGroups, cfg.ConversationTagFilters, id, s.archive().Has(id))
	if err != nil {
		return err
	}
	if key := convpins.DeleteProtectionKeyWithGroup(false, isLead, convpins.HasPin(cfg.PinnedConversations, id), isGrouped); key != "" {
		return &rpc.Error{Code: "conversation_protected", Message: i18n.T(s.lang(ctx), key)}
	}
	st := s.store()
	if st == nil {
		return errors.New("no database")
	}
	if durable, ok := st.(durableConversationDeletions); ok {
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		kept, err := s.viewsComp().DeleteConversationPages(ctx, durable, machine, id, raw)
		if err != nil {
			return err
		}
		s.refreshDurableConversationDeletion(ctx, machine, id, row)
		for i, page := range kept {
			if i == 0 {
				s.viewsComp().PagesListChanged(ctx)
			}
			s.viewsComp().PageConversationRemoved(ctx, page)
		}
		return nil
	}
	b := &s.deletedConversations
	b.mu.Lock()
	if err := s.loadDeletedConversations(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	next := make(map[string]deletedConversation, len(b.rows)+1)
	for key, row := range b.rows {
		next[key] = row
	}
	next[runtimeListID(machine, id)] = row
	if err := st.PutSetting(ctx, deletedConversationsKey, next); err != nil {
		b.mu.Unlock()
		return err
	}
	b.rows, b.loaded, b.loadedAt = next, true, b.clock()
	b.mu.Unlock()
	return nil
}

// deletionMachine is the id conversation id is deleted under: its root's, else the computer's current one.
func (s *Service) deletionMachine(machine, id string) (string, error) {
	root, err := s.readRootMachine(s.canonical(machine), id)
	if err != nil {
		s.logf("delete conversation %s/%s: read its root: %v", machine, short(id), err)
		return "", i18n.Err("assistant-conversation_delete.err_unreadable")
	}
	return root, nil
}

func (s *Service) conversationDeleteRoutes() {
	convpins.ConversationDeleteRoutes(s.handle, validSessionID, func(ctx context.Context, machine, id string) (int, error) {
		st, ok := s.store().(interface {
			CountConversationAssistantPages(context.Context, string, string) (int, error)
		})
		if !ok {
			return 0, convpins.ErrUnavailable
		}
		machine, err := s.deletionMachine(machine, id) // as deleteConversation counts them
		if err != nil {
			return 0, err
		}
		return st.CountConversationAssistantPages(ctx, machine, id)
	}, s.deleteConversationWithOptions)
}

// Guard every conversation route, including feeds and view actions. A delete
// itself remains idempotent. The public route identifies the owning manager;
// within it conversation ids are the same ids used by archive and task origins.
func (s *Service) deletedConversationRequest(r *http.Request) error {
	path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/conversations/")
	if !ok {
		return nil
	}
	id, rest, _ := strings.Cut(path, "/")
	if r.Method == "GET" && rest == "delete-preview" {
		return s.conversationAvailable(r.Context(), r.URL.Query().Get("machine_id"), id)
	}
	if r.Method == "DELETE" && rest == "" {
		return nil
	}
	return s.conversationIDAvailable(r.Context(), id)
}

func conversationContentEvent(kind string) bool { return reconcile.ConversationContentEvent(kind) }

func (s *Service) conversationIDAvailable(ctx context.Context, id string) error {
	b := &s.deletedConversations
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.conversationIDAvailableLocked(ctx, id)
}

func (s *Service) conversationIDAvailableLocked(ctx context.Context, id string) error {
	if st, ok := s.store().(durableConversationDeletions); ok {
		deleted, err := st.ConversationDeletedID(ctx, id)
		if err != nil {
			return err
		}
		if deleted {
			return &rpc.Error{Code: "conversation_deleted", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.deleted")}
		}
		return nil
	}
	if err := s.loadDeletedConversations(ctx); err != nil {
		return err
	}
	for _, row := range s.deletedConversations.rows {
		if row.ID == id {
			return &rpc.Error{Code: "conversation_deleted", Message: i18n.T(s.lang(ctx), "assistant-conversation_delete.deleted")}
		}
	}
	return nil
}

// A feed can finish its database reads after deletion. Serialize its final
// check and response write with the tombstone commit, not just the route entry.
func (s *Service) writeConversationJSON(ctx context.Context, w http.ResponseWriter, id string, value any) {
	s.deletedConversations.mu.Lock()
	defer s.deletedConversations.mu.Unlock()
	if err := s.conversationIDAvailableLocked(ctx, id); err != nil {
		apierr.Call(w, err)
		return
	}
	apierr.WriteJSON(w, value)
}

func conversationWrite(method string) bool {
	if a2aDeliveryMethod(method) {
		return true
	}
	switch method {
	case "assistant.send", "session.send", DeviceSessionSendOnce, "session.start", devicewire.MethodResumeSessionOnce, proto.MethodSessionSendUnseen, "session.resume", "session.fork", "session.rewind", assistantwire.DeviceAssistantAnswerAgain, assistantwire.DeviceAssistantResumeTurn, DeviceAssistantCompact:
		return true
	}
	return false
}

// Check every referenced identity: a resume may name both a new session id and
// the old transcript it would copy, and neither may bypass a tombstone.
func (s *Service) conversationParamsAvailable(ctx context.Context, machine string, params any) error {
	ids := assistantwire.ConversationParamIDs(params)
	if ids == [3]string{} {
		return nil
	}
	if err := logicalhistory.CheckReservedWebBundleSessions(ids[:]...); err != nil {
		return err
	}
	var err error
	if _, durable := s.store().(durableConversationDeletions); !durable {
		b := &s.deletedConversations
		b.mu.Lock()
		err = s.loadDeletedConversations(ctx)
		marked := len(b.rows) > 0
		b.mu.Unlock()
		if err == nil && !marked {
			return nil
		}
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if err != nil {
			return err
		}
		if err := s.conversationAvailable(ctx, machine, id); err != nil {
			return err
		}
	}
	return nil
}
