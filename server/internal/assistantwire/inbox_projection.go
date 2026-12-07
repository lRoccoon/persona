package assistantwire

import (
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/wireids"
)

// InboxItemProjection carries live associations and binding options on Inbox reads.
type InboxItemProjection struct {
	LinkedTasks         []InboxLinkedTask         `json:"linked_tasks,omitempty"`
	LinkedPersonalTodos []InboxLinkedPersonalTodo `json:"linked_personal_todos,omitempty"`
	ExternalEntities    []InboxExternalEntity     `json:"external_entities,omitempty"`
}

// InboxTaskVia identifies the association that is displayed for a linked task.
type InboxTaskVia string

const (
	InboxTaskViaLink    InboxTaskVia = "link"
	InboxTaskViaEntity  InboxTaskVia = "entity"
	InboxTaskViaForward InboxTaskVia = "forward"
	InboxTaskViaAgent   InboxTaskVia = "agent"
)

// TaskLinkState is the active lifecycle state projected on an Inbox-to-Task association.
type TaskLinkState string

const (
	TaskLinkStateSuggested TaskLinkState = "suggested"
	TaskLinkStateConfirmed TaskLinkState = "confirmed"
)

// Valid reports whether s is a supported active TaskLinkState wire value.
func (s TaskLinkState) Valid() bool {
	switch s {
	case TaskLinkStateSuggested, TaskLinkStateConfirmed:
		return true
	default:
		return false
	}
}

// TaskLinkSourceKind identifies how an Inbox-to-Task association was created or discovered.
type TaskLinkSourceKind string

const (
	TaskLinkSourceManual  TaskLinkSourceKind = "manual"
	TaskLinkSourceURL     TaskLinkSourceKind = "url"
	TaskLinkSourceJudge   TaskLinkSourceKind = "judge"
	TaskLinkSourceForward TaskLinkSourceKind = "forward"
	TaskLinkSourceHandoff TaskLinkSourceKind = "handoff"
	TaskLinkSourcePlan    TaskLinkSourceKind = "plan"
	TaskLinkSourceBinding TaskLinkSourceKind = "binding"
)

// Valid reports whether k is a supported TaskLinkSourceKind wire value.
func (k TaskLinkSourceKind) Valid() bool {
	switch k {
	case TaskLinkSourceManual, TaskLinkSourceURL, TaskLinkSourceJudge,
		TaskLinkSourceForward, TaskLinkSourceHandoff, TaskLinkSourcePlan, TaskLinkSourceBinding:
		return true
	default:
		return false
	}
}

// TaskLinkConfidence is the optional classifier confidence tier for a projected task link.
type TaskLinkConfidence string

const (
	TaskLinkConfidenceHigh   TaskLinkConfidence = "high"
	TaskLinkConfidenceMedium TaskLinkConfidence = "medium"
	TaskLinkConfidenceLow    TaskLinkConfidence = "low"
)

// Valid reports whether c is a supported non-empty TaskLinkConfidence wire value.
func (c TaskLinkConfidence) Valid() bool {
	switch c {
	case TaskLinkConfidenceHigh, TaskLinkConfidenceMedium, TaskLinkConfidenceLow:
		return true
	default:
		return false
	}
}

// TaskProgressState is the latest rolling progress state projected from Task Workspace.
type TaskProgressState string

const (
	TaskProgressWorking       TaskProgressState = "working"
	TaskProgressWaitingOnYou  TaskProgressState = "waiting_on_you"
	TaskProgressDoneForReview TaskProgressState = "done_for_review"
	TaskProgressStuck         TaskProgressState = "stuck"
)

// Valid reports whether s is a supported non-empty TaskProgressState wire value.
func (s TaskProgressState) Valid() bool {
	switch s {
	case TaskProgressWorking, TaskProgressWaitingOnYou, TaskProgressDoneForReview, TaskProgressStuck:
		return true
	default:
		return false
	}
}

// ExternalEntityState is an objective lifecycle state observed for an external entity.
type ExternalEntityState string

const (
	ExternalEntityOpen      ExternalEntityState = "open"
	ExternalEntityMerged    ExternalEntityState = "merged"
	ExternalEntityClosed    ExternalEntityState = "closed"
	ExternalEntityResolved  ExternalEntityState = "resolved"
	ExternalEntityApproved  ExternalEntityState = "approved"
	ExternalEntityCompleted ExternalEntityState = "completed"
)

// Valid reports whether s is a supported ExternalEntityState wire value.
func (s ExternalEntityState) Valid() bool {
	switch s {
	case ExternalEntityOpen, ExternalEntityMerged, ExternalEntityClosed,
		ExternalEntityResolved, ExternalEntityApproved, ExternalEntityCompleted:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether s represents a terminal external entity state.
func (s ExternalEntityState) IsTerminal() bool {
	switch s {
	case ExternalEntityMerged, ExternalEntityClosed, ExternalEntityResolved,
		ExternalEntityApproved, ExternalEntityCompleted:
		return true
	default:
		return false
	}
}

type InboxLinkedTask struct {
	ID              TaskID             `json:"id"`
	Title           TaskTitle          `json:"title"`
	Phase           CoreTaskPhase      `json:"phase"`
	Via             InboxTaskVia       `json:"via"`
	BindingID       ExternalBindingID  `json:"binding_id,omitempty"`
	Following       bool               `json:"following,omitempty"`
	LinkID          TaskLinkID         `json:"link_id,omitempty"`
	LinkState       TaskLinkState      `json:"link_state,omitempty"`
	SourceKind      TaskLinkSourceKind `json:"source_kind,omitempty"`
	Confidence      TaskLinkConfidence `json:"confidence,omitempty"`
	ProgressState   TaskProgressState  `json:"progress_state,omitempty"`
	ProgressSummary string             `json:"progress_summary,omitempty"`
	ProgressOn      string             `json:"progress_on,omitempty"`
	ProgressAt      time.Time          `json:"progress_at,omitzero"`
	LeaderName      string             `json:"leader_name,omitempty"`
	LeaderMachineID wireids.MachineID  `json:"leader_machine_id,omitempty"`
	LeaderSessionID wireids.SessionID  `json:"leader_session_id,omitempty"`
	StatusLine      string             `json:"status_line,omitempty"`
}

// TwinTaskLinkAction is a link-governance verb submitted by the Inbox AI twin via inbox_suggest.
type TwinTaskLinkAction string

const (
	TwinTaskLinkConfirm TwinTaskLinkAction = "confirm"
	TwinTaskLinkReject  TwinTaskLinkAction = "reject"
	TwinTaskLinkRebind  TwinTaskLinkAction = "rebind"
)

// Valid reports whether a is a canonical TwinTaskLinkAction wire value.
func (a TwinTaskLinkAction) Valid() bool {
	switch a {
	case TwinTaskLinkConfirm, TwinTaskLinkReject, TwinTaskLinkRebind:
		return true
	default:
		return false
	}
}

// TwinTaskLinkInput is the optional task_link governance command inside inbox_suggest.
type TwinTaskLinkInput struct {
	Action   TwinTaskLinkAction `json:"action"`
	TaskID   TaskID             `json:"task_id,omitempty"`
	ToTaskID TaskID             `json:"to_task_id,omitempty"`
}

// TwinTaskLinkResult reports the persisted confirmation and/or tombstone effect back to the AI twin.
type TwinTaskLinkResult struct {
	Action           TwinTaskLinkAction  `json:"action"`
	InboxItemID      ExternalInboxItemID `json:"inbox_item_id"`
	LinkID           TaskLinkID          `json:"link_id,omitempty"`
	LinkState        TaskLinkState       `json:"link_state,omitempty"`
	ConfirmedTaskID  TaskID              `json:"confirmed_task_id,omitempty"`
	Tombstone        bool                `json:"tombstone,omitempty"`
	TombstonedTaskID TaskID              `json:"tombstoned_task_id,omitempty"`
}

// InboxFollowTargetKind identifies what an InboxFollow wait subscribes to.
// Empty values in historical persisted items normalize to FollowTargetCounterparty.
type InboxFollowTargetKind string

const (
	FollowTargetCounterparty   InboxFollowTargetKind = "counterparty"
	FollowTargetTask           InboxFollowTargetKind = "task"
	FollowTargetExternalEntity InboxFollowTargetKind = "external_entity"
)

// Valid reports whether k is a supported non-empty InboxFollowTargetKind wire value.
func (k InboxFollowTargetKind) Valid() bool {
	switch k {
	case FollowTargetCounterparty, FollowTargetTask, FollowTargetExternalEntity:
		return true
	default:
		return false
	}
}

// InboxFollowExternalRef identifies an external entity reference awaited by an external_entity follow.
type InboxFollowExternalRef string

// Valid reports whether r is a bounded single-line non-empty external entity reference without control characters.
func (r InboxFollowExternalRef) Valid() bool {
	s := string(r)
	if s == "" || len(s) > 256 || strings.TrimSpace(s) != s {
		return false
	}
	return !strings.ContainsFunc(s, func(ch rune) bool {
		return unicode.IsControl(ch) || ch == '\u2028' || ch == '\u2029'
	})
}

// TwinFollowInput is the optional follow wait specification inside inbox_suggest.
type TwinFollowInput struct {
	Who         string                 `json:"who,omitempty"`
	Next        string                 `json:"next,omitempty"`
	CheckAt     string                 `json:"check_at,omitempty"`
	CheckIn     string                 `json:"check_in,omitempty"`
	TargetKind  InboxFollowTargetKind  `json:"target_kind,omitempty"`
	TaskID      TaskID                 `json:"task_id,omitempty"`
	ExternalRef InboxFollowExternalRef `json:"external_ref,omitempty"`
}

type InboxLinkedPersonalTodo struct {
	ID    wireids.TodoID `json:"id"`
	Title string         `json:"title"`
	Done  bool           `json:"done"`
}

// InboxEntityDeliveryRoute previews where follow-up for a bindable entity will go.
type InboxEntityDeliveryRoute string

const (
	InboxEntityAgentIfLive     InboxEntityDeliveryRoute = "agent_if_live"
	InboxEntitySupervisorFirst InboxEntityDeliveryRoute = "supervisor_first"
)

type InboxExternalEntity struct {
	Ref           ExternalRef              `json:"ref"`
	Kind          ExternalRefKind          `json:"kind"`
	Label         string                   `json:"label"`
	Name          string                   `json:"name,omitempty"`
	Detail        string                   `json:"detail,omitempty"`
	DefaultBind   bool                     `json:"default_bind"`
	DeliveryRoute InboxEntityDeliveryRoute `json:"delivery_route"`
}
