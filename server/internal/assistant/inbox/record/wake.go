package record

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// QueueWake records a capped source notification immediately. An item already occupying a processing slot reuses it;
// otherwise the note is held at the item's original first-deferred time until AdmitWakes.
func (it *InboxItem) QueueWake(n InboxNote, reuseSlot bool, now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	n.Deferred = true
	a.QueueNote(n)
	if reuseSlot || it.ConversationRunning() {
		it.AdmitWakes(now)
		return
	}
	if a.DeferredAt == nil {
		t := now.UTC()
		a.DeferredAt = &t
	}
}

// AdmitWakes releases every held note on the item in its original order and applies the same handling and restoration
// transitions as the former immediate paths. The caller has already reserved a slot, or the item is reusing its own
// active slot.
func (it *InboxItem) AdmitWakes(now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	a.ClearTurnRetry(false)
	inboxreconcile.ReplayDeferredNotes(a.Pending,
		func(n *InboxNote) bool { return n.Deferred },
		func(n *InboxNote) { n.Deferred = false },
		func(n InboxNote, _ *bool) {
			state := ""
			if it.Handling != nil {
				state = it.Handling.State
			}
			follows := it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && it.Follow.TaskID == n.TaskID
			inboxreconcile.AdmitDeferredNoteTransition(n.Name, state, a.Back, HandlingLooking, HandlingWaiting, HandlingAgent, HandlingDone,
				it.Handling != nil, it.Suggestion != nil, it.CurrentAgentStop(n), follows, ProgressToken(n.Text),
				func() { it.WakeConversation(now) },
				func(st string) { it.SetHandling(st, "", now) },
				func(bk string) { a.Back = bk },
				func(fn func()) { started := a.StartedAt; fn(); a.StartedAt = started },
				func() { it.StampTaskWake(n.TaskID, now) },
				func() { it.Follow.CheckAt, it.Follow.Due = nil, false })
		})
	a.DeferredAt = nil
	a.WakeSlot = a.Wake && !it.OrdinaryRunning()
}

// FlushWakes is the uncapped user/new-counterpart-message path: replay every held source transition in order, then let
// the caller's own waking note establish the combined turn's restoration point. No programmatic reservation survives
// this uncapped path.
func (it *InboxItem) FlushWakes(now time.Time) {
	if a := it.Agent; a != nil {
		it.AdmitWakes(now)
		a.DeferredAt, a.WakeSlot = nil, false
	}
}

// CurrentAgentStop reports whether a stop belongs to the latest Agent link, rather than an older Agent whose result is
// informational only.
func (it *InboxItem) CurrentAgentStop(n InboxNote) bool {
	latest := it.LatestAgentLink()
	return latest != nil && latest.MachineID == n.Machine && latest.SessionID == n.Session
}

// DeferredAgentStop reports a settled current-Agent result whose notification is still held for capacity. Only current
// stops enter the deferred queue; an older Agent's stop is informational and is queued by Tell instead.
func (it *InboxItem) DeferredAgentStop() bool {
	return it.Agent != nil && slices.ContainsFunc(it.Agent.Pending, func(n InboxNote) bool {
		return n.Deferred && n.Name == prompts.NoteAgentStopped && it.CurrentAgentStop(n)
	})
}

// ProgressToken reports whether token names a non-terminal progress signal of a to-do ("blocked" or "needs_owner").
func ProgressToken(token string) bool {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "blocked", "needs_owner":
		return true
	}
	return false
}

const taskEventMarksMax = 32

// TaskEventMark is what the item keeps of the last event of a to-do it told about; the zero mark when it told none.
func (it *InboxItem) TaskEventMark(task assistantwire.TaskID) InboxTaskEventMark {
	i := slices.IndexFunc(it.TaskEventMarks, func(m InboxTaskEventMark) bool { return m.TaskID == task })
	if i < 0 {
		return InboxTaskEventMark{}
	}
	return it.TaskEventMarks[i]
}

// MarkTaskEvent remembers the key of a to-do's event, so the same event is told once.
func (it *InboxItem) MarkTaskEvent(task assistantwire.TaskID, key string) {
	it.markTask(task, key, nil)
}

// StampTaskWake remembers when the conversation was woken for the to-do.
func (it *InboxItem) StampTaskWake(task assistantwire.TaskID, now time.Time) {
	t := now.UTC()
	it.markTask(task, "", &t)
}

func (it *InboxItem) markTask(task assistantwire.TaskID, key string, wakeAt *time.Time) {
	prev := it.TaskEventMark(task)
	it.TaskEventMarks = slices.DeleteFunc(slices.Clone(it.TaskEventMarks), func(m InboxTaskEventMark) bool { return m.TaskID == task })
	if key == "" && wakeAt != nil {
		key = prev.Key
	}
	if wakeAt == nil && prev.WakeAt != nil {
		t := *prev.WakeAt
		wakeAt = &t
	}
	it.TaskEventMarks = append(it.TaskEventMarks, InboxTaskEventMark{TaskID: task, Key: key, WakeAt: wakeAt})
	if n := len(it.TaskEventMarks) - taskEventMarksMax; n > 0 {
		it.TaskEventMarks = slices.Clone(it.TaskEventMarks[n:])
	}
}

// ForgetTaskEvent lets the same event of the to-do be told again.
func (it *InboxItem) ForgetTaskEvent(task assistantwire.TaskID) {
	it.TaskEventMarks = slices.DeleteFunc(it.TaskEventMarks, func(m InboxTaskEventMark) bool { return m.TaskID == task })
	if len(it.TaskEventMarks) == 0 {
		it.TaskEventMarks = nil
	}
}

// RejectedEntry says the user rejected a suggestion.
func RejectedEntry(l i18n.Lang, text string, now time.Time) InboxChainEntry {
	return InboxChainEntry{Kind: ChainRejected, At: now.UTC(), Text: i18n.T(l, "assistant-inbox_chain.rejected"), Detail: textfmt.Clip(text, 600)}
}

// InstructedEntry says what the user asked for instead.
func InstructedEntry(l i18n.Lang, words string, now time.Time) InboxChainEntry {
	return InboxChainEntry{Kind: ChainInstructed, At: now.UTC(), Text: i18n.T(l, "assistant-inbox_chain.instructed", i18n.Args{"text": textfmt.Clip(textfmt.OneLine(words), 40)}), Detail: words}
}

// The notes that tell a conversation what the user answered to its suggestion.

func RejectedNote(text string) InboxNote { return InboxNote{Name: prompts.NoteRejected, Text: text} }
func InstructedNote(words string) InboxNote {
	return InboxNote{Name: prompts.NoteInstructed, Text: words}
}
func HandbackNote(text string, edited bool) InboxNote {
	return InboxNote{Name: prompts.NoteHandback, Text: text, Edited: edited}
}

// Reject takes the suggestion the user turned down off the item, and remembers a draft's text.
func (it *InboxItem) Reject(g *InboxSuggestion) {
	it.ReplyInstruction = nil
	if g.OnDemand {
		it.RejectedReplyDraft = g.Text // legacy single-value field; keep it for stored-row compatibility
		it.RejectedReplyDrafts = append(it.RejectedReplyDrafts, g.Text)
	}
}
