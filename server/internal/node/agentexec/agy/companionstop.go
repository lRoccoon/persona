package agy

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// CompanionStopDeps supplies the node-local attribution state, ownership gates
// and presence-lock probe the companion stop decision needs. The node adapter
// binds every field to its registry, agents maps and root helpers; the moved
// decision is a pure sequence of those reads and has no node import.
type companionStopDeps struct {
	Now func() time.Time

	// ReportGrace is how recently a hook report must name the conversation to
	// veto a "gone" answer.
	ReportGrace time.Duration

	// Look is every placed agent row, every host-only agent row and the raw agy hook reports, as they are at one moment,
	// with the reports and the pane binding resolved and the conversations left behind in a pane suppressed.
	Look func(conversation string) ([]CompanionAgentRow, []CompanionHookReport)

	RootFor               func(conversation string) string
	ProbeConversation     func(dir, id string) panebind.TranscriptKind
	ResolveSubagentParent func(dir, id string) string
	ConversationID        func(id string) (string, bool)
	PresenceProbe         func(path string) panebind.LockState

	IsAssistantSession func(id string) bool
	RuntimeAssistant   func(id string) bool
	ExternalCodex      func(id string) bool
	RuntimeBelongs     func(id string) bool
	RuntimeRow         func(id string) (proto.Session, bool)
	Restarting         func(id string) bool
	// StartEnded reports the end timestamp of the background start record for
	// id and whether a record exists. A zero timestamp means the start is still
	// in flight; the root owns the record and its mutex.
	StartEnded func(id string) (ended time.Time, present bool)

	CodeAgyInTerminal string
	CodeNotFound      string
	NoTerminal        string
	NotRetirable      string
}

// CompanionStopDeps is the exported alias for the node-bound dependency port.
type CompanionStopDeps = companionStopDeps

// CompanionAgentRow is one row or host-only agent the attribution scan sees.
type companionAgentRow struct {
	RowID         string
	PaneID        string
	Herdr         string
	Hook          string
	Bound         string
	BoundVerified bool
	Cleared       bool
}

// CompanionAgentRow is the exported alias for the row snapshot record.
type CompanionAgentRow = companionAgentRow

// CompanionHookReport is one raw agy hook report.
type companionHookReport struct {
	Pane         string
	Conversation string
	At           time.Time
}

// CompanionHookReport is the exported alias for the hook-report snapshot.
type CompanionHookReport = companionHookReport

// CompanionAttribution summarizes which local panes raw-report one conversation.
type companionAttribution struct {
	Ambiguous bool // more than one pane attributes it, an attributing raw pane has no stoppable row, or a transcript could not be read
	FreshHook bool // a hook report within the grace window names it for a pane no row attributes now
}

// CompanionAttribution is the exported alias for the attribution summary.
type CompanionAttribution = companionAttribution

// CompanionStopDecision is the library's stop verdict. Refuse carries the root
// error code and message the node adapter turns into its refusal error; an
// allowed verdict carries the row id to stop.
type companionStopDecision struct {
	StopID  string
	Refuse  bool
	Code    string
	Message string
}

// CompanionStopDecision is the exported alias for the stop verdict.
type CompanionStopDecision = companionStopDecision

// CompanionPaneClaim is what the node's raw local sources say about one pane.
type companionPaneClaim struct {
	rowID   string
	raw     []string
	bound   string
	cleared bool
}

func (c *companionPaneClaim) hasRaw(id string) bool {
	for _, r := range c.raw {
		if r == id {
			return true
		}
	}
	return false
}

// CompanionAttributedPanes is the raw per-pane scan: it maps every pane
// attributing conversation to its node.agents row id ("" when only a raw
// snapshot names the pane). Unlike conversation resolution it does not
// suppress a report because a second pane gives the same conversation: that
// duplication is exactly the alias-omission case the stop decision stays hard
// on. A raw id can also be a built-in subagent, so the sender parent chain is
// resolved here without cross-pane suppression.
func CompanionAttributedPanes(d CompanionStopDeps, conversation string) (map[string]string, CompanionAttribution) {
	panes := map[string]*companionPaneClaim{}
	claim := func(pane string) *companionPaneClaim {
		c := panes[pane]
		if c == nil {
			c = &companionPaneClaim{}
			panes[pane] = c
		}
		return c
	}
	addRaw := func(c *companionPaneClaim, id string) {
		if id != "" && !c.hasRaw(id) {
			c.raw = append(c.raw, id)
		}
	}
	rows, reports := d.Look(conversation)
	for _, row := range rows {
		if row.PaneID == "" {
			continue
		}
		c := claim(row.PaneID)
		// Only placed agent rows carry a stoppable row id; host-only snapshot rows
		// report the same pane and must not erase the id the agents scan set.
		if row.RowID != "" {
			c.rowID = row.RowID
		}
		c.cleared = row.Cleared
		addRaw(c, row.Herdr)
		addRaw(c, row.Hook)
		if row.BoundVerified && row.Bound != "" {
			c.bound = row.Bound
		}
	}
	// A hook report for a pane no row or raw snapshot lists cannot place a stop; fresh it only vetoes
	// "gone" (the next snapshot can lag the hook), stale it says nothing.
	got := CompanionAttribution{}
	for _, rep := range reports {
		if rep.Conversation != conversation {
			continue
		}
		if _, known := panes[rep.Pane]; known {
			continue
		}
		if d.Now().Sub(rep.At) < d.ReportGrace {
			got.FreshHook = true
		}
	}

	attributed := map[string]string{} // pane -> its node.agents row id ("" when unplaced)
	for pane, c := range panes {
		yes := c.bound == conversation
		if !yes && !c.cleared {
			for _, r := range c.raw {
				if r == conversation {
					yes = true
					break
				}
			}
		}
		if !yes && !c.cleared {
			for _, r := range c.raw {
				if r == "" || r == conversation {
					continue
				}
				dir := d.RootFor(r)
				switch d.ProbeConversation(dir, r) {
				case panebind.TranscriptSubagent:
					if d.ResolveSubagentParent(dir, r) == conversation {
						yes = true
					}
				case panebind.TranscriptUnreadable:
					// Could be a subagent of conversation and the transcript that would clear it is
					// unreadable: fail closed rather than certify the conversation gone.
					got.Ambiguous = true
				}
				if yes {
					break
				}
			}
		}
		if yes {
			attributed[pane] = c.rowID
		}
	}
	return attributed, got
}

// CompanionStopAttribution returns the single stoppable row id when exactly one
// placed pane attributes conversation; see CompanionAttributedPanes.
func CompanionStopAttribution(d CompanionStopDeps, conversation string) (rowID string, got CompanionAttribution) {
	attributed, got := CompanionAttributedPanes(d, conversation)
	if len(attributed) > 1 {
		got.Ambiguous = true
		return "", got
	}
	for _, id := range attributed {
		if id == "" {
			got.Ambiguous = true // raw snapshot attributes it, placement has no row to stop
			return "", got
		}
		rowID = id
	}
	return rowID, got
}

// CompanionStopInTerminalDecision builds the hard refusal shared by every
// uncertain/live attribution case.
func CompanionStopInTerminalDecision(d CompanionStopDeps) CompanionStopDecision {
	return CompanionStopDecision{
		Refuse:  true,
		Code:    d.CodeAgyInTerminal,
		Message: i18n.T(i18n.Default, "rpc-errors.agy_in_terminal"),
	}
}

// CompanionRuntimeRowActive reports whether a runtime's own row is still doing
// Agent work. An explicit at-rest status is not active; an empty/unknown status
// stays conservative (active) so ownership is not dropped.
func CompanionRuntimeRowActive(row proto.Session) bool {
	switch row.Status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted:
		return false
	default:
		return true
	}
}

// CompanionStartActive reports whether a background start is still in flight:
// a record exists and it has not ended. The root reads the record under its own
// lock; the zero end timestamp is the active state.
func CompanionStartActive(ended time.Time, present bool) bool {
	return present && ended.IsZero()
}

// CompanionPresenceVeto refuses a gone/success verdict when the conversation's
// presence lock is held or its state cannot be read. Missing/free are the only
// clear states.
func CompanionPresenceVeto(d CompanionStopDeps, conversation string) CompanionStopDecision {
	switch d.PresenceProbe(filepath.Join(d.RootFor(conversation), "presence", conversation+".lock")) {
	case panebind.LockHeld, panebind.LockUnknown:
		return CompanionStopInTerminalDecision(d)
	}
	return CompanionStopDecision{}
}

// CompanionAttributedDecision summarizes the post-attribution veto: ambiguity,
// a fresh hook or any remaining pane attribution refuse hard.
func CompanionAttributedDecision(d CompanionStopDeps, conversation string) (panes map[string]string, decision CompanionStopDecision) {
	panes, got := CompanionAttributedPanes(d, conversation)
	if got.Ambiguous || got.FreshHook || len(panes) > 0 {
		return panes, CompanionStopInTerminalDecision(d)
	}
	return panes, CompanionPresenceVeto(d, conversation)
}

// CompanionStopResolve authorizes session.stop's handling of the Antigravity
// companion row id agy-<conversation-uuid>, which is not a terminal row id
// itself. A to-do keeps the id an Agent was quoted or addressed by, so after a
// companion restart a continues takeover asks session.stop for that exact id.
// The decision is made from the node's own raw per-pane attribution and keeps
// two panes reporting one conversation as two attributions instead of
// suppressing the alias.
func CompanionStopResolve(d CompanionStopDeps, id string, retire bool) CompanionStopDecision {
	conversation, ok := d.ConversationID(id)
	if !ok {
		return CompanionStopDecision{StopID: id}
	}
	rowID, attributions := CompanionStopAttribution(d, conversation)
	switch {
	case attributions.Ambiguous:
		// Two (or more) panes, or a raw pane placement did not surface as a stoppable row: stopping on a
		// guess could quit the wrong Agent, so this is a hard refusal, never a gone answer.
		return CompanionStopInTerminalDecision(d)
	case attributions.FreshHook:
		// The agy hook named the conversation moments ago for a pane no row attributes now (the next
		// snapshot can lag the hook by the report grace): a second pane may be undiscovered, so fail closed.
		return CompanionStopInTerminalDecision(d)
	case rowID != "":
		return CompanionStopDecision{StopID: rowID}
	}
	// No pane attributes the conversation. Keep every ownership gate the ordinary stoppable path has
	// before certifying it as gone, with the same retire code mapping as its no() helper.
	no := func(code, why string) CompanionStopDecision {
		if retire {
			code = d.NotRetirable // what hubs before #4754 know
		}
		return CompanionStopDecision{Refuse: true, Code: code, Message: why}
	}
	switch {
	case d.IsAssistantSession(id) || d.RuntimeAssistant(id):
		return no(d.NotRetirable, "assistant conversations are not stopped")
	case d.ExternalCodex(id):
		return no(d.NoTerminal, "this session belongs to another tool")
	}
	if d.RuntimeBelongs(id) {
		// "Absent from the runtime's ACTIVE list" is the veto that matters. A companion that still lists
		// the conversation at an at-rest status (done/idle/offline) is not running an Agent: the hub list
		// shows that stopped row and expects the authoritative gone answer, so let it fall through. An
		// owner/current row whose status cannot be read as at-rest stays fail-closed no_terminal.
		if row, ok := d.RuntimeRow(id); !ok || CompanionRuntimeRowActive(row) {
			return no(d.NoTerminal, "this session belongs to another tool")
		}
	}
	if d.Restarting(id) {
		return no(d.NotRetirable, "still starting")
	}
	ended, present := d.StartEnded(id)
	if CompanionStartActive(ended, present) {
		return no(d.NotRetirable, "still starting")
	}
	// Probe the presence lock state directly rather than a send-path fallback: for an authoritative
	// "gone" answer an unreadable/unknown lock table cannot be read as free, so Held and Unknown both veto
	// not_found (Unknown's transcript-window fallback belongs to the send guard).
	switch d.PresenceProbe(filepath.Join(d.RootFor(conversation), "presence", conversation+".lock")) {
	case panebind.LockHeld, panebind.LockUnknown:
		// An agy outside any pane the node knows may hold the conversation open: "not found" would be
		// unsafe (agyOpenIn, #13603).
		return CompanionStopInTerminalDecision(d)
	}
	return CompanionStopDecision{
		Refuse:  true,
		Code:    d.CodeNotFound,
		Message: fmt.Sprintf("session %q is not on this computer", id),
	}
}

// CompanionStopRecheck closes the window between attribution and actually
// quitting the routed row. The routed row must still be the unique attribution;
// only rowID == routedRow is allowed.
func CompanionStopRecheck(d CompanionStopDeps, conversation, routedRow string) CompanionStopDecision {
	rowID, got := CompanionStopAttribution(d, conversation)
	if got.Ambiguous || got.FreshHook || rowID != routedRow {
		return CompanionStopInTerminalDecision(d)
	}
	return CompanionStopDecision{}
}

// CompanionStopPostQuit verifies after a successful Ctrl+C quit that NOTHING
// still attributes the conversation, and that no presence lock is held.
func CompanionStopPostQuit(d CompanionStopDeps, conversation string) CompanionStopDecision {
	_, decision := CompanionAttributedDecision(d, conversation)
	return decision
}

// CompanionStopIfAnyLive covers the stoppable !ok path: the routed row is
// already absent, so ANY remaining pane attribution or held/unknown presence
// lock means the conversation may still be live.
func CompanionStopIfAnyLive(d CompanionStopDeps, conversation string) CompanionStopDecision {
	_, decision := CompanionAttributedDecision(d, conversation)
	return decision
}

// CompanionStopAbsentVerdict is the stopWithCause decision when stoppable
// reports the resolved row not running. For a companion uuid that resolved to a
// pane row, a refresh may have moved the conversation elsewhere, so re-check
// raw attribution; every other id keeps the old idempotent (false,nil) answer.
func CompanionStopAbsentVerdict(d CompanionStopDeps, origID, resolvedID string) CompanionStopDecision {
	if conversation, isCompanion := d.ConversationID(origID); isCompanion && resolvedID != origID {
		return CompanionStopIfAnyLive(d, conversation)
	}
	return CompanionStopDecision{}
}
