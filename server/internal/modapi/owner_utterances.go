package modapi

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// OwnerWordsTriageEnabledKey is the module setting for sorting the owner's messages into tasks automatically.
const OwnerWordsTriageEnabledKey = "assistant.owner_words_triage_enabled"

// OwnerUtterancePort reads the queue of the owner's own words the core keeps (owner_utterances,
// docs/assistant/owner-utterances.md), records how a triage sorted them, and runs the triage that sorts them into the
// Task Workspace. The words stay in the manager's database: only built-in modules the host hands this port to read
// them (Host.OwnerUtterances), never an extension. The Task Workspace runs the triage; the weekly review is to read the
// queue (docs/design/proposals/owner-utterances.md, section 6.4).
type OwnerUtterancePort interface {
	// OwnerUtterances is one page of the lines that arrived in [Since, Until), oldest first.
	OwnerUtterances(ctx context.Context, q OwnerUtteranceQuery) (OwnerUtterancePage, error)
	// SortOwnerUtterance records a triage's result for one line, over any triage before it. A line the owner corrected
	// keeps their correction: that is ErrOwnerUtteranceCorrected's error, and an unknown id ErrOwnerUtteranceMissing's.
	SortOwnerUtterance(ctx context.Context, s OwnerUtteranceSort) error

	// RunOwnerUtteranceTriage runs the module's loop until ctx ends. When the owner has enabled triage and the Task
	// Kernel is on, it sorts pending lines every 5 minutes or as soon as 20 are waiting. A second run at the same
	// time answers ErrOwnerUtteranceTriageRunning at once.
	RunOwnerUtteranceTriage(ctx context.Context) error
	// TriageOwnerUtterances runs one round now for the progress conversation. With triage or the Task Kernel off,
	// it leaves the lines pending and returns an empty report. Without the loop it answers ErrOwnerUtteranceTriageUnavailable.
	TriageOwnerUtterances(ctx context.Context) (OwnerUtteranceTriageReport, error)
	// TriageOwnerUtteranceWindow starts a window run (owner_words_window.go) in the background, while the loop runs,
	// and answers it as it starts. ErrOwnerUtteranceTriageUnavailable without the loop or with the Task Kernel off,
	// ErrOwnerUtteranceWindowRunning (with the run) while this manager's last one still runs, ErrOwnerUtteranceTriageBusy
	// while a round holds the triage's lease, ErrOwnerUtteranceInvalid for a window that is not one. It does not need
	// the automatic triage's opt-in: the owner asks for this one run.
	TriageOwnerUtteranceWindow(ctx context.Context, w OwnerUtteranceWindow) (OwnerUtteranceWindowRun, error)
	// LatestOwnerUtteranceWindow is this manager's latest window run since it started, with its rows when rows is
	// true, and whether there is one.
	LatestOwnerUtteranceWindow(ctx context.Context, rows bool) (OwnerUtteranceWindowRun, bool)
	// CorrectOwnerUtterance records the owner's own sorting of a line and attaches it to the task it names (or takes it
	// off any task for not a task); later triages read the latest corrections as examples and never overwrite one.
	// ErrOwnerUtteranceMissing for an unknown id, ErrOwnerUtteranceInvalid for a correction the core refuses.
	CorrectOwnerUtterance(ctx context.Context, c OwnerUtteranceCorrection) error
	// TaskOwnerUtterances are the lines attached to a task, oldest first.
	TaskOwnerUtterances(ctx context.Context, task assistantwire.TaskID) ([]OwnerUtterance, error)
	// SeeOwnerWordsTask records that the owner has seen a task the triage opened: it is no longer new. A task the triage
	// did not open, or one seen already, is left as it is.
	SeeOwnerWordsTask(ctx context.Context, task assistantwire.TaskID) error
	// OwnerWordsProgress is the progress conversation over this queue (owner_words_progress.go).
	OwnerWordsProgress() OwnerWordsProgressPort
}

// What the port answers when it cannot do it (errors.Is tells them apart).
var (
	ErrOwnerUtteranceMissing   = errors.New("no such owner utterance")
	ErrOwnerUtteranceCorrected = errors.New("the owner corrected how this utterance is sorted")
	ErrOwnerUtteranceInvalid   = errors.New("invalid owner utterance query or triage")
	// ErrOwnerUtteranceTriageUnavailable: no loaded module runs the triage (the Task Workspace is off), so nothing is
	// sorted and the lines stay pending.
	ErrOwnerUtteranceTriageUnavailable = errors.New("the triage of the owner's words is not available")
	// ErrOwnerUtteranceTriageRunning: the triage's loop runs already.
	ErrOwnerUtteranceTriageRunning = errors.New("the triage of the owner's words runs already")
)

// OwnerUtteranceTriageReport is what one triage round did: how many lines it attached to an open task, how many opened
// a new task, how many it found not to be a task and how many it was not sure of (Invalid of those because the model's
// answer for them did not hold), and how many it left pending (Left: the model call failed, or more were waiting than
// one round takes).
type OwnerUtteranceTriageReport struct {
	Attached, Opened, NotTask, Unsure, Invalid, Left int
}

// OwnerUtteranceCorrection is the owner's own sorting of the line ID: Verdict is task (Task names the task the line
// belongs to), new_task (Task names the task it opened) or not_task.
type OwnerUtteranceCorrection struct {
	ID      OwnerUtteranceID
	Verdict OwnerUtteranceVerdict
	Task    assistantwire.TaskID
}

// OwnerUtteranceID names one line in the queue.
type OwnerUtteranceID string

// OwnerUtteranceItem is where a line is in its session: the transcript's item id, or the client message id of the
// app's send it came from (the transcript line does not exist yet when the hub reports the send).
type OwnerUtteranceItem string

// OwnerUtteranceCursor is where a page ends: hand it back as OwnerUtteranceQuery.After for the next one. "" is the
// start, and a page's Next is "" after the last line.
type OwnerUtteranceCursor string

// OwnerUtteranceChannel is where the owner wrote a line.
type OwnerUtteranceChannel string

const (
	// OwnerUtteranceChannelPersona: a Persona conversation, or a message the owner's app sent an Agent.
	OwnerUtteranceChannelPersona OwnerUtteranceChannel = "persona"
	// OwnerUtteranceChannelTerminal: typed into an Agent's session at a computer.
	OwnerUtteranceChannelTerminal OwnerUtteranceChannel = "terminal"
)

// OwnerUtteranceSource is what says a line is the owner's: the owner's categories of #22324's source rule.
type OwnerUtteranceSource string

const (
	// OwnerUtteranceSourceOwnerApp: the owner's own app sent it.
	OwnerUtteranceSourceOwnerApp OwnerUtteranceSource = "owner_app"
	// OwnerUtteranceSourceOwnerTyped: typed at a computer, with no evidence of another sender.
	OwnerUtteranceSourceOwnerTyped OwnerUtteranceSource = "owner_typed"
)

// OwnerUtteranceState is where a line stands in the queue.
type OwnerUtteranceState string

const (
	OwnerUtteranceStatePending  OwnerUtteranceState = "pending"   // no triage yet
	OwnerUtteranceStateSorted   OwnerUtteranceState = "sorted"    // a triage gave it a verdict
	OwnerUtteranceStateNotOwner OwnerUtteranceState = "not_owner" // a triage found it is not the owner's words
)

// OwnerUtteranceVerdict is what a triage made of a line.
type OwnerUtteranceVerdict string

const (
	OwnerUtteranceVerdictTask     OwnerUtteranceVerdict = "task"      // it belongs to the task named
	OwnerUtteranceVerdictNewTask  OwnerUtteranceVerdict = "new_task"  // it opened the task named
	OwnerUtteranceVerdictNotTask  OwnerUtteranceVerdict = "not_task"  // it asks for no work
	OwnerUtteranceVerdictUnsure   OwnerUtteranceVerdict = "unsure"    // the triage could not tell
	OwnerUtteranceVerdictNotOwner OwnerUtteranceVerdict = "not_owner" // another sender's words after all
)

// OwnerUtteranceRule is the source rule that kept a line as the owner's.
type OwnerUtteranceRule string

const (
	// OwnerUtteranceRuleChatSearch: a user line of a Persona conversation the chat search index keeps as the owner's
	// words (chatsearch.IndexText).
	OwnerUtteranceRuleChatSearch OwnerUtteranceRule = "chat_search_index"
	// OwnerUtteranceRuleOwnerInput: a message the owner's app sent an Agent, as the owner-input record keeps it.
	OwnerUtteranceRuleOwnerInput OwnerUtteranceRule = "owner_input"
	// OwnerUtteranceRuleNodeReport: a line typed into an Agent's session at a computer, as its node reported it
	// (assistantwire.MethodOwnerLines) and source.ReportedLine judged it typed by the owner.
	OwnerUtteranceRuleNodeReport OwnerUtteranceRule = "node_report"
)

// OwnerUtteranceEvidence is what the source rule had when it judged a line the owner's.
type OwnerUtteranceEvidence struct {
	Rule OwnerUtteranceRule
	// Route is the hub's route an app send came through ("app": the app's own message route); "" for a conversation
	// line.
	Route string
	// Principal is who the hub authenticated for an app send ("full_device": one of the owner's paired devices); "" when
	// the rule does not see it.
	Principal string
	// ClientMsgID is the app send's client message id, when the line carries one.
	ClientMsgID wireids.ClientMsgID
	// Backfill: the backfill command wrote it from what the manager had stored, not the writer at arrival.
	Backfill bool
}

// OwnerUtteranceQuery asks for one page. Since and Until are both required, so the same question reads the same lines
// again; Sources and States filter (every one when empty); After continues from a page's Next; Limit is 1 to 500 (0:
// 100).
type OwnerUtteranceQuery struct {
	Since, Until time.Time
	Sources      []OwnerUtteranceSource
	States       []OwnerUtteranceState
	After        OwnerUtteranceCursor
	Limit        int
}

// OwnerUtterancePage is one page of lines, oldest first, and where the next one starts ("" after the last line).
type OwnerUtterancePage struct {
	Utterances []OwnerUtterance
	Next       OwnerUtteranceCursor
}

// OwnerUtterance is one line of the owner's: where and when it arrived, the context a triage reads, their words with
// likely secrets masked, what says they are theirs, and how a triage (and the owner, correcting it) sorted it.
type OwnerUtterance struct {
	ID      OwnerUtteranceID
	At      time.Time
	Channel OwnerUtteranceChannel
	Machine wireids.MachineID
	Session wireids.SessionID
	Item    OwnerUtteranceItem
	// TabTitle is the Agent's tab in its terminal workspace; Directory its working directory; ConversationTitle the
	// conversation's or the Agent's title. Each "" when unknown.
	TabTitle, Directory, ConversationTitle string
	Text                                   string
	Source                                 OwnerUtteranceSource
	Evidence                               OwnerUtteranceEvidence
	State                                  OwnerUtteranceState
	// Verdict and Task (for task and new_task) are the latest triage's, with its Reason, Model, PromptVersion and
	// time; empty while pending. Verdict is not_owner for that state.
	Verdict       OwnerUtteranceVerdict
	Task          assistantwire.TaskID
	Reason, Model string
	PromptVersion int
	TriagedAt     time.Time
	// Correction and CorrectionTask are the owner's own correction, when they made one, and CorrectedAt when.
	Correction     OwnerUtteranceVerdict
	CorrectionTask assistantwire.TaskID
	CorrectedAt    time.Time
}

// OwnerUtteranceSort is a triage's result for the line ID: its verdict (Task names the task for task and new_task),
// why, and the model and prompt version that made it.
type OwnerUtteranceSort struct {
	ID            OwnerUtteranceID
	Verdict       OwnerUtteranceVerdict
	Task          assistantwire.TaskID
	Reason, Model string
	PromptVersion int
}
