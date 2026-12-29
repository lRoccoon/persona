package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	AgentFailed       = "failed"
	HandlingFailed    = "failed"     // failed or timed out: back to "Needs you" without a suggestion
	SuggestConclusion = "conclusion" // done: just read it
	SuggestAgent      = "agent"      // an instruction for a new Agent
	SuggestHandoff    = "handoff"    // hand off to an existing conversation (main, leader, or linked task) (#13562)
	SuggestTodo       = "todo"       // a to-do to add: Text its title, Due when (#6480)
	LinkSession       = "session"

	ChainSent       = "sent"
	ChainAgent      = "agent"
	ChainConfirmed  = "confirmed"
	ChainRejected   = "rejected"
	ChainInstructed = "instructed"
	ChainMax        = 50 // entries kept, the newest

	// DoneByManager is done_by for an item the manager concluded needs nothing.
	DoneByManager     = "manager"
	NowDoneSuperseded = "done_superseded" // done: a newer item took its place
	NowDoneAgedOut    = "done_aged_out"   // done: folded noise aged out
)

// SetHandling moves the item's processing state, and mirrors it on Agent for the apps from before (an Agent's running,
// drafted with the reply, failed).
func (it *InboxItem) SetHandling(state, errText string, now time.Time) {
	h := it.Handling
	if h == nil {
		h = &assistantwire.InboxHandling{Owner: HandlingOwner}
		it.Handling = h
	}
	if h.State != state || h.Since == nil {
		t := now.UTC()
		h.Since = &t
	}
	h.State, h.Error = state, errText
	a := it.Agent
	if a == nil {
		return
	}
	a.InterruptedByDisable = false // a newer handling state supersedes the off-transition interruption
	if state != HandlingAgent {
		a.WakeSlot = false
	}
	h.MachineID, h.SessionID = a.MachineID, a.SessionID
	if g := it.Suggestion; g != nil && g.Kind == SuggestReply && !g.Handback && SuggestionAttempt(it, g.Version) == nil &&
		(state != HandlingLooking || a.State != AgentQueued) { // a pending reply must leave a start queued until it has a session
		at := g.At
		a.State, a.Draft, a.Note, a.Changes, a.Error, a.DraftedAt = AgentDrafted, g.Text, g.Note, g.Changes, "", &at
		return
	}
	a.Draft, a.Note, a.Changes = "", "", nil
	a.State, a.Error = inboxreconcile.MirrorAgentState(state, a.State, errText, HandlingLooking, HandlingAgent, HandlingFailed, AgentQueued, AgentRunning, AgentFailed, AgentSkipped)
}

// ConversationRunning says whether the item's conversation takes one of the places conversations run in: it looks at the
// item, or was let in for a wake. OrdinaryRunning leaves the wakes out. Both are false for no item.
func (it *InboxItem) ConversationRunning() bool { return it.takesPlace(false) }

func (it *InboxItem) OrdinaryRunning() bool { return it.takesPlace(true) }

func (it *InboxItem) takesPlace(ordinaryOnly bool) bool {
	if it == nil || it.Agent == nil {
		return false
	}
	a, h := it.Agent, it.Handling
	return inboxreconcile.OccupiesSlot(it.Open(), a.SessionID, a.DeferredAt != nil,
		h == nil && a.State == AgentRunning || h != nil && h.State == HandlingLooking, !ordinaryOnly && a.WakeSlot)
}

// LatestAgentLink is the sub-session HandlingAgent currently waits on; nil without one.
func (it *InboxItem) LatestAgentLink() *InboxChainLink {
	e, ok := inboxreconcile.LatestMatching(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == ChainAgent && e.Link != nil && e.Link.Type == LinkSession && e.Link.MachineID != "" && e.Link.SessionID != ""
	})
	if !ok {
		return nil
	}
	link := *e.Link
	return &link
}

// ReceivedSince counts the messages received since the item's count was last signaled, and returns the current count
// as the next watermark. since 0 (nothing counted yet in this run of the manager): an item linked just now counts every
// message its item count holds, any other only the newest received entry, the one surely new. A mail item's count is
// its unread count, which can fall below the watermark when mail is read elsewhere; its next batch then counts as one
// and still signals.
func (it *InboxItem) ReceivedSince(since int, linked bool) (n, seq int) {
	seq = it.Count
	if since > 0 {
		return max(it.Count-since, 1), seq
	}
	if linked {
		return max(it.Count, 1), seq
	}
	for i := len(it.Chain) - 1; i >= 0; i-- {
		if it.Chain[i].Kind == ChainReceived {
			return max(it.Chain[i].Count, 1), seq
		}
	}
	return 1, seq
}
