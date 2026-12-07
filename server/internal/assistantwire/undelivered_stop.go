package assistantwire

import (
	"github.com/nwverse/persona/server/internal/wireids"
)

// RouteUndeliveredStopAndSend stops a conversation's running background tasks/monitors (when no turn, compaction, or
// held input is active) and delivers the kept message immediately on explicit owner action.
const RouteUndeliveredStopAndSend = "POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/stop-background-and-send"

// DeviceAssistantStopBackgroundTasks is the node RPC method invoked on explicit owner action to stop running
// background tasks/monitors of an otherwise idle assistant conversation so a blocked message can be delivered.
const DeviceAssistantStopBackgroundTasks = "assistant.stop_background_tasks"

func init() {
	Routes = append(Routes, RouteUndeliveredStopAndSend)
}

// BusyReason distinguishes why a CodeConversationBusy refusal held back a message.
type BusyReason string

const (
	// BusyReasonBackgroundTasks: the conversation's turn ended and only running background tasks or monitors remain.
	BusyReasonBackgroundTasks BusyReason = "background_tasks"
	// BusyReasonTurn: a foreground turn, pending ask, or held/queued input is active.
	BusyReasonTurn BusyReason = "turn"
	// BusyReasonCompacting: a context compaction is running.
	BusyReasonCompacting BusyReason = "compacting"
)

func (r BusyReason) Valid() bool {
	switch r {
	case BusyReasonBackgroundTasks, BusyReasonTurn, BusyReasonCompacting:
		return true
	}
	return false
}

// SupervisionRole names the supervision role whose policy was rendered for a conversation. Carrying the role identity
// beside the rendered instructions lets the node distinguish a same-role policy text revision (e.g. after a hub
// upgrade) from a real role promotion, demotion, or switch.
type SupervisionRole string

const (
	SupervisionRoleNone       SupervisionRole = ""
	SupervisionRoleMain       SupervisionRole = "main"
	SupervisionRoleLeader     SupervisionRole = "leader"
	SupervisionRoleBackground SupervisionRole = "background"
	SupervisionRoleSide       SupervisionRole = "side"
)

func (r SupervisionRole) Valid() bool {
	switch r {
	case SupervisionRoleNone, SupervisionRoleMain, SupervisionRoleLeader, SupervisionRoleBackground, SupervisionRoleSide:
		return true
	}
	return false
}

// StopBackgroundTasksParams is assistant.stop_background_tasks's node RPC params.
type StopBackgroundTasksParams struct {
	Session wireids.SessionID `json:"session_id"`
	Lang    string            `json:"lang,omitempty"`
}

// StopBackgroundTasksResult is assistant.stop_background_tasks's node RPC reply.
type StopBackgroundTasksResult struct {
	StoppedTasks []string `json:"stopped_tasks,omitempty"`
}

// UndeliveredStopResult is the HTTP reply to RouteUndeliveredStopAndSend.
type UndeliveredStopResult struct {
	OK           bool `json:"ok"`
	StoppedTasks int  `json:"stopped_tasks,omitempty"`
}
