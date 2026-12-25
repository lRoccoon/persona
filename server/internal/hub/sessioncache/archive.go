package sessioncache

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// ResolveArchivedExact resolves an exact machine_id + session_id lookup against an archived session row,
// enforcing IncludeArchived, manager-ownership, told-filtering, and MatchesExact visibility checks.
func ResolveArchivedExact(opts sessionlist.Options, mid, owner, sid string, row proto.Session, found bool) (any, bool) {
	if !opts.IncludeArchived || opts.Machine == "" || sid == "" || mid == "" || !found || (opts.Manager != "" && owner != opts.Manager) {
		return nil, false
	}
	item, ok := ArchivedListItem(mid, owner, row)
	if !ok || !opts.MatchesExact(item, owner) {
		return nil, false
	}
	if opts.Summary {
		return item.Summary, true
	}
	return item.Full, true
}

// ArchivedSearchItems collects visible archived Agent rows and encodes each as a sessionlist.ArchivedItem.
func ArchivedSearchItems(sources []ArchiveSource, manager string, allowedMachines []string, filter func(mid string, row proto.Session) proto.Session) []sessionlist.ArchivedItem {
	rows := CollectArchiveRows(sources, manager, allowedMachines)
	out := make([]sessionlist.ArchivedItem, 0, len(rows))
	for _, row := range rows {
		if filter != nil {
			row = filter(row.MachineID, row)
		}
		item, ok := ArchivedListItem(row.MachineID, row.Manager, row)
		if !ok {
			continue
		}
		out = append(out, sessionlist.NewArchivedItem(item, row.Manager))
	}
	return out
}

// ArchivedListItem builds a sessionlist.Item for an archived Agent row using the same wire encoding as active
// rows. The caller has already applied the manager/owner and deletion/assistant/archived filters.
func ArchivedListItem(mid, owner string, row proto.Session) (sessionlist.Item, bool) {
	row.MachineID = mid
	row.Manager = owner
	raw, err := json.Marshal(&row)
	if err != nil {
		return sessionlist.Item{}, false
	}
	item := sessionlist.IndexedRow(mid, sessionlist.ListID(mid, row.SessionID), &row, true, owner, "", "", proto.SessionChildren{}, raw, sessionlist.Item{})
	item.Archived = true
	return item, true
}

// ArchivedRowVisible applies the archived-search/read eligibility predicate: a real archived Agent session that is
// neither an Assistant conversation nor deleted, and not hidden by the hub's deletion ledger.
func ArchivedRowVisible(row proto.Session, hidden func(proto.Session) bool) bool {
	if row.SessionID == "" || row.Assistant || !row.Archived || row.IsDeleted() {
		return false
	}
	return !hidden(row)
}

// ArchiveSource is one machine's archived and kept rows as the hub reads them.
type archiveSource struct {
	MachineID string
	Owner     string
	// Rows reads the machine's archived and kept rows and its deletion ledger's filter (hidden reports whether the
	// ledger hides a row). CollectArchiveRows calls it only for a machine in the caller's scope.
	Rows func() (archived, kept []proto.Session, hidden func(proto.Session) bool)
}

// ArchiveSource is the exported alias the hub root builds.
type ArchiveSource = archiveSource

// archiveKey is the hub identity of one session: the composite (machine_id, session_id). Session ids are only unique
// within a machine, so de-duplication must not collapse the same id on different machines.
type archiveKey struct {
	machine string
	session string
}

// CollectArchiveRows gathers the visible archived Agent rows across machines in visit order, de-duplicated by the
// composite (machine id, session id) key: an archived-then-kept duplicate on one machine collapses, while the same
// session id on different machines is retained. It covers the manager-told archived list first and then the kept
// list (older managers without ArchivedApart keep archived rows inside their sessions). manager/allowedMachines
// scope the machines exactly as the hub's archived search does; a nil allowedMachines means every machine.
func CollectArchiveRows(sources []ArchiveSource, manager string, allowedMachines []string) []proto.Session {
	var out []proto.Session
	seen := map[archiveKey]bool{}
	appendRows := func(mid, owner string, rows []proto.Session, hidden func(proto.Session) bool) {
		for i := range rows {
			row := rows[i]
			key := archiveKey{machine: mid, session: row.SessionID}
			if !ArchivedRowVisible(row, hidden) || seen[key] {
				continue
			}
			seen[key] = true
			row.MachineID = mid
			row.Manager = owner
			out = append(out, row)
		}
	}
	for _, s := range sources {
		if allowedMachines != nil && !containsString(allowedMachines, s.MachineID) {
			continue
		}
		if manager != "" && s.Owner != manager {
			continue
		}
		archived, kept, hidden := s.Rows()
		appendRows(s.MachineID, s.Owner, archived, hidden)
		appendRows(s.MachineID, s.Owner, kept, hidden)
	}
	return out
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// FilterHistoryRows applies the history relay's per-row visibility rules and stamps the manager before the merged
// page is returned. Deleted sessions and deletion-ledger-hidden rows are absent; space conversations are dropped for
// extension/scoped callers (noSpaces); titles are cut by the caller-supplied Title function.
func FilterHistoryRows(rows []historywire.Row, deleted func(proto.Session) bool, noSpaces bool,
	manager string, spaceHidden func(*proto.Session) bool, cutTitle func(string) string) []historywire.Row {
	visible := rows[:0]
	for _, r := range rows {
		if r.Session.IsDeleted() || deleted(r.Session) || noSpaces && spaceHidden(&r.Session) {
			continue
		}
		r.Session.Manager = manager
		if cutTitle != nil {
			r.Session.Title = cutTitle(r.Session.Title)
		}
		visible = append(visible, r)
	}
	return visible
}

// MachineDisplayName builds the qualified machine label used by runtime search when the fleet has more than one
// hub: "<hub label> · <machine name>". A single hub (or a machine without a hub) uses the machine's own name,
// falling back to its id.
func MachineDisplayName(name, id, hubName, hubID string, multipleHubs bool) string {
	if name == "" {
		name = id
	}
	if multipleHubs {
		label := hubName
		if label == "" {
			label = hubID
		}
		if label != "" {
			name = label + " · " + name
		}
	}
	return name
}

// ArchivedInfo is info, a session's as its computer says it, with what the hub has of its archived row (OverlayArchivedInfo); nil
// when info is no object.
func ArchivedInfo(info json.RawMessage, row proto.Session, machineID, sessionID string) map[string]any {
	var obj map[string]any
	if json.Unmarshal(info, &obj) != nil || obj == nil {
		return nil
	}
	OverlayArchivedInfo(obj, row, machineID, sessionID)
	return obj
}

// OverlayArchivedInfo merges the hub's authoritative archive snapshot into a node session.info object. "archived" is
// always true and archive_source always comes from the hub; identity/title/read-only fields and archive_changed_at
// only fill an absent or empty node value, so a newer node answer wins. The caller has already established that the
// session is an archived, visible Agent row and that the node answer is a JSON object.
func OverlayArchivedInfo(obj map[string]any, row proto.Session, machineID, sessionID string) {
	setIfEmpty := func(k, v string) {
		if v != "" && (obj[k] == nil || obj[k] == "") {
			obj[k] = v
		}
	}
	obj["archived"] = true
	setIfEmpty("machine_id", machineID)
	setIfEmpty("session_id", sessionID)
	setIfEmpty("title", row.Title)
	if row.ArchiveChangedAt != nil && !row.ArchiveChangedAt.IsZero() {
		obj["archive_changed_at"] = row.ArchiveChangedAt
	}
	if src := row.ArchiveSource(); src != nil {
		obj["archive_source"] = src
	}
	setIfEmpty("read_only_reason", row.ReadOnlyReason)
}

// ErrSessionDeleted is a permanent deletion (assistant tombstone or Claude Desktop deletion).
// ErrSessionHidden is a recoverable Agent list hide from sessions.deleted: it blocks archive fallback and
// short-prefix matching without permanently deleting the conversation or clearing client outboxes.
// ErrInfoIdentityMismatch rejects a node session.info reply whose machine_id or session_id conflicts with the
// requested session before any deletion marker or overlay is applied.
var (
	ErrSessionDeleted       = errors.New("session deleted")
	ErrSessionHidden        = errors.New("session hidden")
	ErrInfoIdentityMismatch = errors.New("session info identity mismatch")
)

func InfoHTTPError(err error) (status int, code, msgKey string, ok bool) {
	switch {
	case errors.Is(err, ErrSessionDeleted):
		return http.StatusGone, "conversation_deleted", "assistant-conversation_delete.deleted", true
	case errors.Is(err, ErrSessionHidden):
		return http.StatusNotFound, "session_hidden", "http-status.not_found", true
	case errors.Is(err, ErrInfoIdentityMismatch):
		return http.StatusBadGateway, "invalid_session_info", "http-status.bad_gateway", true
	default:
		return 0, "", "", false
	}
}

func infoIdentityConflict(obj map[string]any, mid, sid string) bool {
	if rawSID, ok := obj["session_id"]; ok && rawSID != nil {
		s, isStr := rawSID.(string)
		if !isStr || s != sid {
			return true
		}
	}
	if rawMID, ok := obj["machine_id"]; ok && rawMID != nil {
		m, isStr := rawMID.(string)
		if !isStr || (m != "" && m != mid) {
			return true
		}
	}
	return false
}

// ResolveInfo combines the exact node reply with the latest list and deletion records.
// Only an archived Agent can answer from a snapshot when the node is unavailable.
func ResolveInfo(raw json.RawMessage, callErr error, row proto.Session, listed bool, mid, sid, owner string, deleted map[string]time.Time) (json.RawMessage, error) {
	var remote *rpc.Error
	if row.IsDeleted() || errors.As(callErr, &remote) && remote.Code == "conversation_deleted" {
		return nil, ErrSessionDeleted
	}
	var obj map[string]any
	if callErr == nil && json.Unmarshal(raw, &obj) == nil && obj != nil {
		if infoIdentityConflict(obj, mid, sid) {
			return nil, ErrInfoIdentityMismatch
		}
		if obj["deleted"] == true || obj["status"] == "deleted" {
			return nil, ErrSessionDeleted
		}
	}
	if listed && proto.SessionHiddenByDeletion(row, deleted) {
		return nil, ErrSessionHidden
	}
	archived := listed && row.Archived && !row.Assistant
	if callErr != nil {
		if archived {
			row.Manager = owner
			return json.Marshal(row)
		}
		if _, hidden := deleted[sid]; !listed && hidden && remote != nil && remote.Code == proto.CodeNotFound {
			return nil, ErrSessionHidden
		}
		return nil, callErr
	}
	if listed && !archived {
		return raw, nil
	}
	if obj == nil {
		return raw, nil
	}
	if archived {
		OverlayArchivedInfo(obj, row, mid, sid)
		return json.Marshal(obj)
	}
	last, _ := obj["last_activity"].(string)
	at, _ := time.Parse(time.RFC3339Nano, last)
	history := proto.Session{SessionID: sid, Status: proto.StatusOffline, UpdatedAt: at}
	if proto.SessionHiddenByDeletion(history, deleted) {
		return nil, ErrSessionHidden
	}
	// Old nodes may return a stale path or just configuration. Require a verified read.
	path, _ := obj["transcript_path"].(string)
	if path == "" || obj["history_unavailable"] != false || obj["session_id"] != sid || obj["archived"] == true {
		return raw, nil
	}
	obj["machine_id"], obj["manager"], obj["archived"] = mid, owner, false
	if obj["title"] == nil || obj["title"] == "" {
		obj["title"] = sid
	}
	obj["status"], obj["state"] = proto.StatusOffline, proto.StateOffline
	obj["can_fork"] = false
	// Omitted optional permissions would enable legacy controls for offline terminals.
	obj["capabilities"] = proto.SessionCapabilities{
		Read: true, Modes: proto.Bool(false), Model: proto.Bool(false),
		Close: proto.Bool(false), Rename: proto.Bool(false),
		QueueEdit: proto.Bool(false), QueueSendNow: proto.Bool(false),
		Rewind: proto.Bool(false), RewindCode: proto.Bool(false),
	}
	return json.Marshal(obj)
}
