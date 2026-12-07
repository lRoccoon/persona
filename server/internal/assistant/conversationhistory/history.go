// Package conversationhistory extends the assistant.conversations read with the node's full session-history
// window (runtime coverage audit B4, wave 1). The root assistant package's live inventory is bounded by the
// node's 7-day / 100-quiet-conversation offline caps (and Codex's archived_sessions were hard-skipped), so an
// extension scanning an older period or asking for archived conversations could not see them — and, before
// Find, assistant.messages could not read them either. This package asks each assistant machine's node for
// sessions.history with assistant:true (the node's uncapped Claude/Codex assistant scans and the
// assistant-classified rows of history-capable runtimes), merges those rows with the decorated live inventory
// by canonical machine + session id (live rows win, they carry the manager's titles and archive/origin marks),
// applies the manager's archive/deletion ledgers and the include_archived contract, and provides Find for the
// assistant.messages lookup.
//
// The package is pure orchestration over injected callbacks so the root package's line ratchet stays closed: no
// new state or Service field lives here.
//
//persona:layer application
package conversationhistory

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// LiveWindow mirrors the node's offlineWindow (server/internal/node/sessions_offline.go): the live assistant
// list guarantees only the last seven days of quiet conversations (plus the newest maxAssistantOffline=100 and
// the kept sessions). A since older than that, or any request for archived records, needs the history scan.
const LiveWindow = 7 * 24 * time.Hour

// maxHistoryPages bounds how many cursor pages one machine's assistant history is read for one RPC/Find.
const maxHistoryPages = 20

// DefaultOrigin is what the wire reports when neither the session nor the manager's origin book knows the
// origin (the root RPC used the same OriginUser constant, "user").
const DefaultOrigin = "user"

// ErrNotFound is returned by Find when neither the live list nor the node history window contains the id.
var ErrNotFound = errors.New("conversationhistory: conversation not found")

// CallFunc is the assistant Service's node call (Service.call), injected to keep this package independent of
// the root package.
type CallFunc func(ctx context.Context, machine, method string, params, out any) error

// LogicalLookup resolves one physical session through the manager's logical conversation index. A nil
// conversation means the session is ordinary and not folded into a logical chat. An error fails closed for
// that row. Implementations read one cached index snapshot, so a history page does not query once per row.
type LogicalLookup func(machine, session string) (*db.LogicalConversation, error)

// Options are one read's request window and paging, the machines to scan and the root's evidence callbacks. NewOptions
// starts them; Ledgers, Book and Read return a copy with more set. The zero Options scans nothing (no call).
type Options struct {
	since, until    time.Time
	includeArchived bool
	limit, offset   int
	main            string
	// machines are the assistant's own machine and its assistant machines, as ownConversations iterates them.
	machines []string
	// canonical maps a machine id to its canonical form for dedup keys (Service.canonical).
	canonical func(machine string) string
	call      CallFunc
	now       func() time.Time

	// isGuest reports a guest conversation on the machine (Service.isGuest).
	isGuest func(ctx context.Context, machine, sessionID string) bool
	// hidden reports a conversation the reading extension may not see (Service.extensionHidesConversation).
	hidden func(ctx context.Context, c proto.Session) bool
	// isArchived reports the manager's archive ledger (Service.isArchived), which can mark a conversation the
	// node row does not carry as archived.
	isArchived func(sessionID string) bool
	// isDeleted reports the manager's logical-deletion ledger (Service.deletedConversation).
	isDeleted func(ctx context.Context, machine, sessionID string) bool
	// origins overlays the manager's rich origin book (Service.conversationOrigins).
	origins func(sessionID string) (origin string, ok bool)
	// startedAt returns when the manager knows the conversation began (Service.titleOf's started time).
	startedAt func(sessionID string) (time.Time, bool)
	// logical resolves physical segments to their logical conversation; sameMachine recognizes an alias of
	// the logical root's machine. A nil lookup means logical conversations are not configured.
	logical     LogicalLookup
	sameMachine func(a, b string) bool
}

// NewOptions are a read of machines (canonical gives their dedup ids) through call, with archived conversations or
// without; now is the clock (nil: time.Now).
func NewOptions(includeArchived bool, machines []string, canonical func(string) string, call CallFunc, now func() time.Time) Options {
	return Options{includeArchived: includeArchived, machines: machines, canonical: canonical, call: call, now: now}
}

// Ledgers are o with the manager's guest, visibility, archive and deletion checks.
func (o Options) Ledgers(isGuest func(ctx context.Context, machine, sessionID string) bool, hidden func(ctx context.Context, c proto.Session) bool,
	isArchived func(sessionID string) bool, isDeleted func(ctx context.Context, machine, sessionID string) bool) Options {
	o.isGuest, o.hidden, o.isArchived, o.isDeleted = isGuest, hidden, isArchived, isDeleted
	return o
}

// Book is o with the manager's origin book and started times.
func (o Options) Book(origins func(sessionID string) (string, bool), startedAt func(sessionID string) (time.Time, bool)) Options {
	o.origins, o.startedAt = origins, startedAt
	return o
}

// Logical is o with the manager's logical conversation index. Non-root physical segments are never listed
// or resolved as independent conversations; their newer activity is folded onto the existing logical root.
// Lookup errors and ambiguous aliases hide the affected row instead of exposing a private segment.
func (o Options) Logical(lookup LogicalLookup, sameMachine func(a, b string) bool) Options {
	o.logical, o.sameMachine = lookup, sameMachine
	return o
}

// Read is o for one request: its window, page and the main conversation's id.
func (o Options) Read(since, until time.Time, limit, offset int, main string) Options {
	o.since, o.until, o.limit, o.offset, o.main = since, until, limit, offset, main
	return o
}

// NeedsScan reports whether the request can reach beyond the live inventory's guarantees.
func NeedsScan(since time.Time, includeArchived bool, now time.Time) bool {
	if includeArchived {
		return true // the live Codex assistant scan hard-skips archived_sessions
	}
	if now.IsZero() {
		now = time.Now()
	}
	return since.Before(now.Add(-LiveWindow))
}

// canonicalKey is the dedup key within one read.
func canonicalKey(canon func(string) string, machine, id string) string {
	if canon == nil {
		canon = func(m string) string { return m }
	}
	return canon(machine) + "\x00" + id
}

// overlayManagerState applies the manager's archive ledger to a node/live row. A node row already carrying
// archived wins; the ledger only adds the mark.
func overlayManagerState(o Options, c proto.Session) proto.Session {
	if !c.Archived && o.isArchived != nil && o.isArchived(c.SessionID) {
		c.Archived = true
	}
	return c
}

// historyRowAllowed applies the visibility, deletion and archive contract to a row fetched from node history.
// It returns the (possibly archive-overlaid) row and whether it may enter the merged list.
func historyRowAllowed(ctx context.Context, o Options, machine string, c proto.Session) (proto.Session, bool) {
	if c.IsDeleted() {
		return c, false
	}
	if o.isDeleted != nil && o.isDeleted(ctx, machine, c.SessionID) {
		return c, false
	}
	if o.isGuest != nil && o.isGuest(ctx, machine, c.SessionID) {
		return c, false
	}
	if o.hidden != nil && o.hidden(ctx, c) {
		return c, false
	}
	c = overlayManagerState(o, c)
	if c.Archived && !o.includeArchived {
		return c, false
	}
	return c, true
}

const (
	logicalOrdinary    = iota // not part of a logical conversation
	logicalRoot               // the public logical root on an equivalent machine
	logicalPrivate            // a non-root segment: never an independent conversation
	logicalUnavailable        // deleted or unresolved index state: fail closed
)

func (o Options) classifyLogical(machine, session string) (*db.LogicalConversation, int) {
	if o.logical == nil {
		return nil, logicalOrdinary
	}
	c, err := o.logical(machine, session)
	if err != nil {
		return nil, logicalUnavailable
	}
	if c == nil {
		return nil, logicalOrdinary
	}
	if c.Deleted {
		return c, logicalUnavailable
	}
	if session != c.SessionID {
		return c, logicalPrivate
	}
	sameRootMachine := machine == c.MachineID
	if o.sameMachine != nil {
		sameRootMachine = o.sameMachine(machine, c.MachineID)
	}
	if !sameRootMachine {
		return c, logicalPrivate
	}
	return c, logicalRoot
}

// foldLogicalActivity advances the public root row's timestamp with activity the logical index or any of
// its physical segments knows about. Live rows keep winning on title, archive and origin.
func foldLogicalActivity(root *proto.Session, c *db.LogicalConversation, candidate proto.Session) {
	if c != nil && c.UpdatedAt.After(root.UpdatedAt) {
		root.UpdatedAt = c.UpdatedAt
	}
	if candidate.UpdatedAt.After(root.UpdatedAt) {
		root.UpdatedAt = candidate.UpdatedAt
	}
}

// Run merges the live list with the node history window when needed and returns the paged wire result. The live
// slice is never modified; live rows already passed ownConversations' deletion/guest/hidden/archive filters.
// Logical roots keep one public identity, private segments only contribute newer activity to that root, and an
// unavailable logical index hides history rows instead of degrading to physical-session disclosure.
func Run(ctx context.Context, o Options, live []proto.Session) assistantwire.AssistantConversationsResult {
	merged := make([]proto.Session, 0, len(live))
	at := make(map[string]int, len(live))
	for _, row := range live {
		c, kind := o.classifyLogical(row.MachineID, row.SessionID)
		if kind == logicalPrivate || kind == logicalUnavailable {
			continue
		}
		if kind == logicalRoot {
			row.MachineID, row.SessionID = c.MachineID, c.SessionID
			foldLogicalActivity(&row, c, row)
		}
		key := canonicalKey(o.canonical, row.MachineID, row.SessionID)
		if _, exists := at[key]; !exists {
			at[key] = len(merged)
		}
		merged = append(merged, row)
	}
	seen := make(map[string]bool, len(at))
	for key := range at {
		seen[key] = true
	}
	if o.call != nil && NeedsScan(o.since, o.includeArchived, nowOr(o.now)) {
		for _, machine := range o.machines {
			rows, err := FetchMachine(ctx, o.call, machine, o.since, o.until)
			if err != nil {
				// A machine's history failure must not fail the whole conversations read: the decorated live
				// list still answers, and the node marks its sources incomplete for callers that query history
				// directly. The extension retries on its daily/backfill cadence.
				continue
			}
			for _, r := range rows {
				c := r.Session
				c.MachineID = machine
				logical, kind := o.classifyLogical(machine, c.SessionID)
				if kind == logicalUnavailable {
					continue
				}
				allowed, ok := historyRowAllowed(ctx, o, machine, c)
				if !ok {
					continue
				}
				if logical != nil {
					rootKey := canonicalKey(o.canonical, logical.MachineID, logical.SessionID)
					if i, exists := at[rootKey]; exists {
						foldLogicalActivity(&merged[i], logical, allowed)
					}
					if kind == logicalPrivate {
						continue // activity only; never emit the private physical id
					}
					allowed.MachineID, allowed.SessionID = logical.MachineID, logical.SessionID
				}
				key := canonicalKey(o.canonical, allowed.MachineID, allowed.SessionID)
				if seen[key] {
					continue // the decorated live row wins (titles, archive and origin marks)
				}
				seen[key] = true
				at[key] = len(merged)
				merged = append(merged, allowed)
			}
		}
	}
	return Page(o, merged)
}

// Find locates one conversation for assistant.messages: first in the decorated live list (which the messages
// path loads with includeArchived), then by paging each machine's assistant history over the full window. The
// returned session carries the authoritative logical root identity the items call must use. The same deletion,
// guest, hidden, archive and logical-segment checks as Run apply; the messages path always reads archived
// conversations (Options.IncludeArchived is set by the caller). A private segment or an unreadable logical
// index is ErrNotFound, never a physical id that the logical call later refuses.
func Find(ctx context.Context, o Options, live []proto.Session, id string) (*proto.Session, error) {
	for i := range live {
		if live[i].SessionID != id {
			continue
		}
		c, kind := o.classifyLogical(live[i].MachineID, id)
		if kind == logicalPrivate || kind == logicalUnavailable {
			return nil, ErrNotFound
		}
		found := overlayManagerState(o, live[i])
		if kind == logicalRoot {
			found.MachineID, found.SessionID = c.MachineID, c.SessionID
			foldLogicalActivity(&found, c, found)
		}
		return &found, nil
	}
	if o.call == nil {
		return nil, ErrNotFound
	}
	for _, machine := range o.machines {
		rows, err := FetchMachine(ctx, o.call, machine, time.Time{}, time.Time{})
		if err != nil {
			continue
		}
		for _, r := range rows {
			if r.Session.SessionID != id {
				continue
			}
			c := r.Session
			c.MachineID = machine
			logical, kind := o.classifyLogical(machine, id)
			if kind == logicalPrivate || kind == logicalUnavailable {
				return nil, ErrNotFound
			}
			allowed, ok := historyRowAllowed(ctx, o, machine, c)
			if !ok {
				return nil, ErrNotFound
			}
			if kind == logicalRoot {
				allowed.MachineID, allowed.SessionID = logical.MachineID, logical.SessionID
				foldLogicalActivity(&allowed, logical, allowed)
			}
			return &allowed, nil
		}
	}
	return nil, ErrNotFound
}

// FetchMachine pages one machine's assistant history (sessions.history with assistant:true) until the cursor is
// exhausted or maxHistoryPages is reached. A zero since means the node's year-zero start (the full catalog).
func FetchMachine(ctx context.Context, call CallFunc, machine string, since, until time.Time) ([]sessionhistory.Row, error) {
	var rows []sessionhistory.Row
	cursor := ""
	for range maxHistoryPages {
		params := map[string]any{
			"since":     since.UTC().Format(time.RFC3339Nano),
			"limit":     sessionhistory.MaxLimit,
			"assistant": true,
		}
		if !until.IsZero() {
			params["until"] = until.UTC().Format(time.RFC3339Nano)
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var ans sessionhistory.Answer
		if err := call(ctx, machine, "sessions.history", params, &ans); err != nil {
			return rows, err
		}
		rows = append(rows, ans.Rows...)
		if ans.NextCursor == "" || ans.NextCursor == cursor {
			break
		}
		cursor = ans.NextCursor
	}
	return rows, nil
}

// Page applies the conversation window filters, maps sessions to the extension wire shape, sorts newest first
// and applies offset/limit exactly as the root RPC did before the logic moved here.
func Page(o Options, list []proto.Session) assistantwire.AssistantConversationsResult {
	var hits []assistantwire.AssistantConversation
	for _, c := range list {
		if c.UpdatedAt.Before(o.since) {
			continue
		}
		var started time.Time
		hasStarted := false
		if o.startedAt != nil {
			started, hasStarted = o.startedAt(c.SessionID)
		}
		if !o.until.IsZero() && hasStarted && !started.IsZero() && !started.Before(o.until) {
			continue
		}
		e := assistantwire.AssistantConversation{
			ID:       c.SessionID,
			Title:    OwnTitle(c),
			Main:     c.SessionID == o.main,
			Archived: c.Archived,
			Origin:   c.Origin,
			Updated:  c.UpdatedAt,
		}
		if o.origins != nil {
			if origin, ok := o.origins(c.SessionID); ok && e.Origin == "" {
				e.Origin = origin
			}
		}
		if e.Origin == "" {
			e.Origin = DefaultOrigin // what the hub cannot tell is the user's (origins.go)
		}
		if hasStarted && !started.IsZero() {
			t := started
			e.Started = &t
		}
		hits = append(hits, e)
	}
	slices.SortStableFunc(hits, func(a, b assistantwire.AssistantConversation) int {
		return b.Updated.Compare(a.Updated)
	})
	res := assistantwire.AssistantConversationsResult{Items: []assistantwire.AssistantConversation{}, Total: len(hits)}
	if o.offset < len(hits) {
		end := min(o.offset+o.limit, len(hits))
		res.Items = hits[o.offset:end]
		if end < len(hits) {
			next := end
			res.NextOffset = &next
		}
	}
	return res
}

// OwnTitle is the conversation title an extension sees: the manager's own title unless it is empty, Claude
// Code's default or the directory name (the node then gives the directory's name or Claude Code's default).
func OwnTitle(c proto.Session) string {
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return ""
}

func nowOr(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}
