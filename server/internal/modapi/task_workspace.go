package modapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TaskWorkspacePath is the module's manager-local route prefix.
const TaskWorkspacePath = assistantwire.TaskWorkspacePath

type WorkspaceDirectionID = wireids.ConversationID
type WorkspaceRepositoryID = assistantwire.TodoRepositoryID

// WorkspaceBoardQuery selects the matching tasks and the board's child presentation.
// The repository filter matches the union of Repository and Repositories.
type WorkspaceBoardQuery struct {
	Direction           WorkspaceDirectionID
	Repository          WorkspaceRepositoryID
	Repositories        []WorkspaceRepositoryID
	StaleAfter          time.Duration
	IncludeOpenChildren bool
}

// WorkspaceBoard uses the same wire contract as the board in the legacy to-do list.
type WorkspaceBoard = assistantwire.TodoBoardProjection

type WorkspaceManagerID = assistantwire.ManagerID
type WorkspaceSessionID = wireids.SessionID

type WorkspaceTaskID = assistantwire.TaskID
type WorkspaceHierarchyLink = assistantwire.WorkspaceHierarchyLink
type WorkspaceHierarchy = assistantwire.WorkspaceHierarchy
type WorkspaceSplitRequest = assistantwire.WorkspaceSplitRequest
type WorkspaceSplitResult = assistantwire.WorkspaceSplitResult
type WorkspaceMergeRequest = assistantwire.WorkspaceMergeRequest
type WorkspaceMergeResult = assistantwire.WorkspaceMergeResult
type WorkspaceWriteConflicts = assistantwire.WorkspaceWriteConflicts
type WorkspaceMergeTrain = assistantwire.MergeTrainSnapshot

type WorkspaceDecisionGroups = assistantwire.WorkspaceDecisionGroups
type WorkspaceDecisionAnswer = assistantwire.WorkspaceDecisionAnswer
type WorkspaceDecisionBatch = assistantwire.WorkspaceDecisionBatch
type WorkspaceDecisionResult = assistantwire.WorkspaceDecisionResult
type WorkspaceDecisionReceipt = assistantwire.WorkspaceDecisionReceipt
type WorkspaceReorganizeRequest = assistantwire.WorkspaceReorganizeRequest
type WorkspaceReorganizeResult = assistantwire.WorkspaceReorganizeResult
type WorkspaceRetitleResult = assistantwire.WorkspaceRetitleResult
type WorkspaceTaskTimeline = assistantwire.TaskTimeline
type WorkspaceTaskEvent = assistantwire.TaskLifecycleEvent
type WorkspaceTaskCauseRef = assistantwire.TaskCauseRef
type WorkspaceTaskCauseID = assistantwire.TaskCauseID
type WorkspaceTaskTrace = assistantwire.WorkspaceTaskTrace
type WorkspaceTraceNode = assistantwire.WorkspaceTraceNode
type WorkspaceTraceEdge = assistantwire.WorkspaceTraceEdge

const WorkspaceDecisionBatchLimit = 50
const WorkspaceTaskCauseTask = assistantwire.TaskCauseTask

var ErrWorkspaceDecisionBatchSize = errors.New("invalid decision batch size")
var ErrWorkspaceTraceTaskNotFound = errors.New("task not found")

// WorkspaceGovernancePort serves individual decisions and maintenance commands over the shared task ledger.
type WorkspaceGovernancePort interface {
	CheckTarget(http.ResponseWriter, *http.Request) bool
	WriteError(http.ResponseWriter, error)

	DecisionGroups(context.Context) (WorkspaceDecisionGroups, error)
	AnswerDecision(context.Context, WorkspaceDecisionAnswer) WorkspaceDecisionResult
	Reorganize(context.Context, WorkspaceReorganizeRequest) (WorkspaceReorganizeResult, error)
	Retitle(ctx context.Context, dryRun bool) (WorkspaceRetitleResult, error)
	// TaskTimeline reads an owner's Core lifecycle events. Found is false for an unknown task.
	TaskTimeline(context.Context, WorkspaceTaskID) (timeline WorkspaceTaskTimeline, found bool, err error)
	// ConfirmWrite shows the tool's exact typed request through the manager's owner confirmation flow.
	ConfirmWrite(ctx context.Context, call ToolCall, tool string) error
}

// WorkspaceOrchestrationPort exposes commands over the shared task ledger and projections over saved task facts.
type WorkspaceOrchestrationPort interface {
	CheckTarget(http.ResponseWriter, *http.Request) bool
	WriteError(http.ResponseWriter, error)

	Hierarchy(context.Context, WorkspaceTaskID) (WorkspaceHierarchy, error)
	// SetParent moves a task in the hierarchy. An empty parent detaches it.
	SetParent(context.Context, WorkspaceTaskID, WorkspaceTaskID) (WorkspaceHierarchyLink, error)
	// SplitTask and MergeTasks each commit one topology transaction.
	SplitTask(context.Context, WorkspaceTaskID, WorkspaceSplitRequest) (WorkspaceSplitResult, error)
	MergeTasks(context.Context, WorkspaceTaskID, WorkspaceMergeRequest) (WorkspaceMergeResult, error)
	// WriteConflicts uses current plan assignments. An empty task ID returns all conflicts.
	WriteConflicts(context.Context, WorkspaceTaskID) (WorkspaceWriteConflicts, error)
	MergeTrain(context.Context) (WorkspaceMergeTrain, error)
}

var ErrWorkspaceParentRequired = errors.New("part_of must name a parent task")

// WorkspaceConfigPort edits the selected manager's workspace configuration through its existing owners.
type WorkspaceConfigPort interface {
	Manager() WorkspaceManagerID
	CheckTarget(http.ResponseWriter, *http.Request) bool
	WriteError(http.ResponseWriter, error)

	Directions(context.Context) ([]WorkspaceDirection, error)
	Direction(context.Context, WorkspaceDirectionID) (WorkspaceDirection, error)
	CreateDirection(context.Context, WorkspaceDirectionCreate) (WorkspaceDirection, error)
	RenameDirection(context.Context, WorkspaceDirectionID, string) (string, error)
	EditDirectionNotes(context.Context, WorkspaceDirectionID, WorkspaceDirectionNotes) (WorkspaceDirectionNotes, error)
	EndDirection(context.Context, WorkspaceDirectionID) (bool, error)

	Profile(context.Context) (WorkspaceProfile, error)
	EditProfile(context.Context, WorkspaceProfileEdit) (WorkspaceProfile, error)
	AttentionPrefs(context.Context) (WorkspaceAttentionPrefs, error)
	SaveAttentionPrefs(context.Context, int) (WorkspaceAttentionPrefs, error)

	// Tool writes use the Manager's owner confirmation flow.
	ProposeDirectionNotes(context.Context, ToolCall, string, WorkspaceDirectionID, string) (string, error)
	ProposeProfile(context.Context, ToolCall, string, WorkspaceProfileEdit) (string, error)
	ProposeAttentionPrefs(context.Context, ToolCall, string, int) (string, error)
}

var ErrWorkspaceConfigInvalid = errors.New("invalid workspace configuration")

type WorkspaceDirectionCreate struct {
	Name      string             `json:"name"`
	Project   string             `json:"project"`
	MachineID wireids.MachineID  `json:"machine_id,omitempty"`
	SessionID WorkspaceSessionID `json:"session_id,omitempty"`
}

// WorkspaceNotesRevision is the last save time supplied with a notes edit, or null before any notes are set.
type WorkspaceNotesRevision struct{ time.Time }

type WorkspaceDirectionNotes struct {
	Notes   string                  `json:"notes"`
	NotesAt *WorkspaceNotesRevision `json:"notes_at"`
}

type WorkspaceDirection struct {
	WorkspaceDirectionNotes
	ID        WorkspaceDirectionID `json:"id"`
	Name      string               `json:"name"`
	Title     string               `json:"title"`
	Project   string               `json:"project"`
	At        time.Time            `json:"at"`
	EndedAt   time.Time            `json:"ended_at,omitzero"`
	External  bool                 `json:"external,omitempty"`
	MachineID wireids.MachineID    `json:"machine_id,omitempty"`
	SessionID WorkspaceSessionID   `json:"session_id,omitempty"`
}

type WorkspaceRules = repositorywire.WorkspaceRules
type WorkspacePreference string

// WorkspaceRulesPatch carries the existing naming patch, with null clearing a rule and omission keeping it.
// workspacenaming.Patch validates the JSON and applies it to the current rules under the settings lock.
type WorkspaceRulesPatch []byte

func (p *WorkspaceRulesPatch) UnmarshalJSON(raw []byte) error {
	*p = bytes.Clone(raw)
	return nil
}

func (p WorkspaceRulesPatch) MarshalJSON() ([]byte, error) {
	return json.RawMessage(p).MarshalJSON()
}

type WorkspaceProfileEdit struct {
	Rules      WorkspaceRulesPatch  `json:"workspace_rules,omitzero"`
	Preference *WorkspacePreference `json:"task_workspace_preference,omitempty"`
}

type WorkspaceProfile struct {
	Manager        WorkspaceManagerID  `json:"manager"`
	Rules          WorkspaceRules      `json:"workspace_rules"`
	EffectiveRules WorkspaceRules      `json:"effective_workspace_rules"`
	SystemDefaults WorkspaceRules      `json:"system_defaults"`
	NamingVersion  string              `json:"workspace_naming_version"`
	Preference     WorkspacePreference `json:"task_workspace_preference"`
}

type WorkspaceAttentionPrefs struct {
	Manager             WorkspaceManagerID `json:"manager"`
	DigestWindowMinutes int                `json:"digest_window_minutes"`
}
