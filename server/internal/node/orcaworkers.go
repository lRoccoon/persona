package node

import (
	"maps"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's workers are their coordinator's subagents (docs/integrations/orca.md "Mapping", #25242). A worker an Orca
// coordinator dispatched reports to that coordinator: nobody reads its turns in Persona. So it is listed as a child of
// the coordinator's session (is_subagent, parent_session_id), and the hierarchy rules do the rest: while it runs it
// folds into the coordinator's chat, the coordinator's row shows it working; its unseen result is not the
// coordinator's Unread and is never pushed; once its coordinator is not listed (closed, another computer's) it is an
// orphan subagent, which the Agents list leaves out. One waiting for the user stays a row (#4494).
//
// The node tells a worker by either sign:
//   - Orca names the coordinator's pane on the worker's worktree.ps row (parentPaneKey, host.Agent.ParentPaneID) while
//     it presents the dispatch: a terminal's pane, or an Orca chat's ("structured-agent-session-<id>:…");
//   - the worker's first prompt is Orca's dispatch preamble, which names the coordinator's Orca session id. It outlives
//     the dispatch: Orca stops naming the parent 30 minutes after a dispatch completed, and a closed worker is listed
//     from its transcript or runtime. The Antigravity runtime reads the preamble itself and lists such a conversation
//     is_subagent (integrations/antigravity).

const (
	// orcaWorkerPreamble opens the first prompt of every worker Orca's orchestration dispatches (Orca 1.4.x).
	orcaWorkerPreamble = "You are working inside Orca, a multi-agent IDE. You are a dispatched worker."
	// orcaCoordinatorLine names the coordinator's Orca session in the preamble.
	orcaCoordinatorLine = "Your coordinator's Orca session ID is: orca_session_id:"
	// orcaPreambleHead bounds where the preamble names the coordinator: its second line.
	orcaPreambleHead = 1024
	// orcaUserRequestTag wraps a prompt as Antigravity stores it ("<USER_REQUEST>\n<the prompt>…", #25337); the
	// preamble may follow it.
	orcaUserRequestTag = "<USER_REQUEST>"
)

// orcaDispatchOf reads Orca's dispatch preamble off a session's first prompt: whether Orca dispatched the session as a
// worker, and the Orca session id of the coordinator it names ("" when it names none Orca would take).
func orcaDispatchOf(first string) (coordinator string, ok bool) {
	first = strings.TrimLeft(first, " \t\r\n")
	if tagged, ok := strings.CutPrefix(first, orcaUserRequestTag); ok {
		first = strings.TrimLeft(tagged, " \t\r\n")
	}
	rest, ok := strings.CutPrefix(first, orcaWorkerPreamble)
	if !ok {
		return "", false
	}
	if len(rest) > orcaPreambleHead {
		rest = rest[:orcaPreambleHead]
	}
	if _, after, found := strings.Cut(rest, orcaCoordinatorLine); found {
		id, _, _ := strings.Cut(after, "\n")
		if id = strings.TrimSpace(id); orcaSessionIDRe.MatchString(id) {
			coordinator = id
		}
	}
	return coordinator, true
}

// orcaWorkerHeads remembers the sessions whose transcript opens with Orca's dispatch preamble, by session id. A first
// prompt never changes, so an entry stays; the map is cleared past maxOrcaWorkerHeads, and the next list notes the
// workers it lists again.
type orcaWorkerHeads struct {
	mu  sync.Mutex
	ids map[string]orcaWorkerHead
}

// orcaWorkerHead is what a worker's transcript says: the coordinator's Orca session id ("" when the preamble names
// none), and whether it is a copy of a worker's history (a fork the user branched off a worker, which is the user's
// own conversation and no worker).
type orcaWorkerHead struct {
	coordinator string
	fork        bool
}

// maxOrcaWorkerHeads bounds orcaWorkerHeads.
const maxOrcaWorkerHeads = 4096

// note records session id's first prompt, its transcript at path, when it is a worker's.
func (h *orcaWorkerHeads) note(id, first, path string) {
	coordinator, ok := orcaDispatchOf(first)
	if !ok || id == "" {
		return
	}
	h.mu.Lock()
	_, known := h.ids[id]
	h.mu.Unlock()
	if known {
		return
	}
	head := orcaWorkerHead{coordinator: coordinator}
	if path != "" {
		parent, whole := forkedFrom(path)
		if !whole {
			return // its first record is still being written: the next list notes it
		}
		head.fork = parent != ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil || len(h.ids) >= maxOrcaWorkerHeads {
		h.ids = map[string]orcaWorkerHead{}
	}
	h.ids[id] = head
}

// of is the coordinator's Orca session id of session id, when note found it a worker.
func (h *orcaWorkerHeads) of(id string) (coordinator string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head, ok := h.ids[id]
	return head.coordinator, ok && !head.fork
}

// orcaWorkerSigns is what tells linkOrcaWorkers which rows are Orca's workers, and whose.
type orcaWorkerSigns struct {
	// agents are the hosts' panes: an Orca worker's names its coordinator's pane (host.Agent.ParentPaneID).
	agents map[string]host.Agent
	// chats maps an Orca chat's session id to its Persona session id (the bridge's, Node.orcaChatSessions).
	chats map[string]string
	// dispatched reports a row whose first prompt is Orca's dispatch preamble, and the coordinator's Orca session id it
	// names; nil: none is.
	dispatched func(s *proto.Session) (coordinator string, ok bool)
}

// linkOrcaWorkers lists every Orca worker as its coordinator's child: is_subagent, and parent_session_id the session of
// the nearest listed pane above it, or of the Orca chat that dispatched it, when that is listed here. A worker whose
// coordinator is not listed is an orphan subagent. A worker that waits for the user (blocked) stays a row of its own
// while it does and names its coordinator in asking_parent_session_id instead (#4494). A row another link already
// placed (a parent session, a side's parent, a blocked child's asking parent) and an assistant conversation are left
// alone.
func linkOrcaWorkers(list []proto.Session, signs orcaWorkerSigns) {
	if len(list) == 0 {
		return
	}
	var parent map[string]string // pane → the Orca pane that dispatched it
	for _, a := range signs.agents {
		if a.PaneID != "" && a.ParentPaneID != "" && host.ParsePane(a.ParentPaneID).Kind == host.Orca {
			if parent == nil {
				parent = map[string]string{}
			}
			parent[a.PaneID] = a.ParentPaneID
		}
	}
	if len(parent) == 0 && signs.dispatched == nil {
		return
	}
	// The rows by id and by pane, made at the first worker: most lists have none, and the list is read every second.
	var listed map[string]bool
	var byPane map[string]int
	index := func() {
		if listed != nil {
			return
		}
		listed = make(map[string]bool, len(list))
		byPane = make(map[string]int, len(list))
		for i := range list {
			listed[list[i].SessionID] = true
			if p := list[i].PaneID; p != "" {
				if _, ok := byPane[p]; !ok {
					byPane[p] = i
				}
			}
		}
	}
	chat := func(orca string) string {
		if id := signs.chats[orca]; id != "" && listed[id] {
			return id
		}
		return ""
	}
	for i := range list {
		s := &list[i]
		if s.Assistant || s.ParentSessionID != "" || s.ParentAgentID() != "" || s.AskingParentSessionID() != "" {
			continue
		}
		_, byOrca := parent[s.PaneID]
		byOrca = byOrca && s.PaneID != "" && !loopsBack(s.PaneID, parent)
		orca, dispatched := "", false
		if signs.dispatched != nil {
			orca, dispatched = signs.dispatched(s)
		}
		if !byOrca && !dispatched {
			continue
		}
		index()
		coordinator := ""
		if byOrca {
			seen := map[string]bool{s.PaneID: true}
			for p := parent[s.PaneID]; p != "" && !seen[p]; p = parent[p] {
				seen[p] = true
				if j, ok := byPane[p]; ok && j != i {
					coordinator = list[j].SessionID
					break
				}
				if chatID, ok := orcart.SessionOf(host.ParsePane(p).ID); ok {
					coordinator = chat(chatID) // an Orca chat dispatched it: no pane above it
					break
				}
			}
		}
		if coordinator == "" && orca != "" {
			coordinator = chat(orca)
		}
		if coordinator == s.SessionID {
			continue
		}
		s.SetAgentIntroduced(true)
		if s.Status == proto.StatusBlocked || s.PendingInteractions > 0 {
			s.IsSubagent = false
			if coordinator != "" {
				s.SetAskingParentSessionID(coordinator)
			}
			continue
		}
		s.IsSubagent = true
		s.ParentSessionID = coordinator
	}
}

// setOrcaChats keeps the Orca chats the bridge lists (Orca session id → Persona session id) for the session list, and
// has the list pushed again when they changed: a worker an Orca chat dispatched folds under that chat's row.
func (rh *RuntimeHost) setOrcaChats(chats map[string]string) {
	if len(chats) == 0 {
		chats = nil
	}
	var next *map[string]string
	if chats != nil {
		next = &chats
	}
	if old := rh.orcaChats.Swap(next); old == next || old != nil && next != nil && maps.Equal(*old, *next) {
		return
	}
	if n := rh.current(); n != nil {
		n.notifySessionsSoon()
	}
}

// orcaChatSessions are the Orca chats the bridge lists now, Orca session id → Persona session id; nil without an Orca
// bridge. The map is never changed once published.
func (n *Node) orcaChatSessions() map[string]string {
	if n.runtimeHost == nil {
		return nil
	}
	if m := n.runtimeHost.orcaChats.Load(); m != nil {
		return *m
	}
	return nil
}

// orcaDispatchedRow reports a row whose agent was dispatched by Orca by its first prompt: a Claude or Codex transcript
// the node read (orcaWorkerHeads), or an Antigravity conversation its runtime lists is_subagent (the runtime reads the
// preamble; agyRuntime maps an agy pane's session to its runtime row's id).
func (n *Node) orcaDispatchedRow(s *proto.Session, agyRuntime map[string]string) (string, bool) {
	if coordinator, ok := n.orcaHeads.of(s.SessionID); ok {
		return coordinator, true
	}
	if s.Agent != agyAgent {
		return "", false
	}
	if s.IsSubagent && s.SourceInstanceID == agyRuntimeID {
		return "", true
	}
	if id := agyRuntime[s.SessionID]; id != "" {
		if row, _, ok := n.runtimes.agyPaneRuntimeRow(id); ok && row.IsSubagent {
			return "", true
		}
	}
	return "", false
}
