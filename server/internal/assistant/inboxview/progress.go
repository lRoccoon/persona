package inboxview

import (
	"cmp"
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TaskWorkspaceProgressStore batch-reads rolling task progress rows from task_workspace_tasks.
type TaskWorkspaceProgressStore interface {
	ListTaskWorkspaceProgress(context.Context, []string) (map[string]db.TaskWorkspaceProgressRow, error)
}

// DirectionRef snapshots one direction entry for read-time owning-leader resolution.
type DirectionRef struct {
	id        string
	name      string
	machineID wireids.MachineID
	sessionID wireids.SessionID
	outside   bool
	ended     bool
}

// NewDirectionRef constructs a DirectionRef for OwnerDirectory.
func NewDirectionRef(id, name string, machineID wireids.MachineID, sessionID wireids.SessionID, outside, ended bool) DirectionRef {
	return DirectionRef{
		id:        strings.TrimSpace(id),
		name:      strings.TrimSpace(name),
		machineID: machineID,
		sessionID: sessionID,
		outside:   outside,
		ended:     ended,
	}
}

// TaskOwnerHints carries the Core Task ownership pointers used to resolve the owning leader or lane.
type TaskOwnerHints struct {
	directionID    string
	supervisorID   string
	originID       string
	agentMachineID wireids.MachineID
	agentSessionID wireids.SessionID
}

// NewTaskOwnerHints constructs TaskOwnerHints from a Core Task's ownership fields and primary active agent.
func NewTaskOwnerHints(directionID, supervisorID, originID string, agentMachineID wireids.MachineID, agentSessionID wireids.SessionID) TaskOwnerHints {
	return TaskOwnerHints{
		directionID:    strings.TrimSpace(directionID),
		supervisorID:   strings.TrimSpace(supervisorID),
		originID:       strings.TrimSpace(originID),
		agentMachineID: agentMachineID,
		agentSessionID: agentSessionID,
	}
}

// OwnerDirectory resolves a task's owning leader name and target session in memory without extra I/O.
type OwnerDirectory struct {
	directions       map[string]DirectionRef
	inactive         map[string]bool
	inactivePairs    map[string]bool
	defaultMachineID wireids.MachineID
	mainName         string
	mainMachineID    wireids.MachineID
	mainSessionID    wireids.SessionID
}

// NewOwnerDirectory builds an OwnerDirectory from active direction records and main conversation defaults.
// Outside and ended directions are recorded as inactive so fallback paths never point to them.
func NewOwnerDirectory(refs []DirectionRef, mainName string, mainMachineID wireids.MachineID, mainSessionID wireids.SessionID) OwnerDirectory {
	dirs := make(map[string]DirectionRef, len(refs))
	inactive := make(map[string]bool)
	for _, ref := range refs {
		if ref.id == "" {
			continue
		}
		if ref.outside || ref.ended {
			inactive[ref.id] = true
			continue
		}
		dirs[ref.id] = ref
	}
	return OwnerDirectory{
		directions:    dirs,
		inactive:      inactive,
		mainName:      strings.TrimSpace(mainName),
		mainMachineID: mainMachineID,
		mainSessionID: mainSessionID,
	}
}

// WithDefaultMachine sets the fallback machine ID for non-main leader conversations whose record omits one.
func (d OwnerDirectory) WithDefaultMachine(machineID wireids.MachineID) OwnerDirectory {
	d.defaultMachineID = machineID
	return d
}

// WithInactive marks additional conversation IDs (e.g. archived or machine-less deletions) as ineligible for routing.
func (d OwnerDirectory) WithInactive(ids ...string) OwnerDirectory {
	if len(ids) == 0 {
		return d
	}
	nextInactive := make(map[string]bool, len(d.inactive)+len(ids))
	for id := range d.inactive {
		nextInactive[id] = true
	}
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			nextInactive[id] = true
		}
	}
	nextDirs := make(map[string]DirectionRef, len(d.directions))
	for id, ref := range d.directions {
		if !nextInactive[id] {
			nextDirs[id] = ref
		}
	}
	d.directions = nextDirs
	d.inactive = nextInactive
	return d
}

// WithInactivePair marks one machine-scoped conversation (e.g. a deleted workspace lane) as ineligible for routing.
func (d OwnerDirectory) WithInactivePair(machineID wireids.MachineID, sessionID wireids.SessionID) OwnerDirectory {
	sid := strings.TrimSpace(string(sessionID))
	if sid == "" {
		return d
	}
	mid := strings.TrimSpace(string(machineID))
	if mid == "" {
		return d.WithInactive(sid)
	}
	next := make(map[string]bool, len(d.inactivePairs)+1)
	for k := range d.inactivePairs {
		next[k] = true
	}
	next[mid+"\x00"+sid] = true
	d.inactivePairs = next
	return d
}

func (d OwnerDirectory) isInactive(mid wireids.MachineID, sid wireids.SessionID) bool {
	s := strings.TrimSpace(string(sid))
	if s == "" {
		return false
	}
	if d.inactive[s] {
		return true
	}
	if m := strings.TrimSpace(string(mid)); m != "" && d.inactivePairs[m+"\x00"+s] {
		return true
	}
	return false
}

// Resolve picks the owning leader display name and (machine_id, session_id) in strict priority order:
//  1. direction_id, supervision.supervisor, or origin matching an active non-outside direction;
//  2. task_workspace_tasks.(lane_machine_id, lane_session_id) when both are non-empty and active;
//  3. active non-failed task agent when both IDs are non-empty and active;
//  4. configured main conversation when both IDs are non-empty and active.
//
// Resolve always enforces (machineID == "") == (sessionID == "") so clients never receive a half-pair link.
func (d OwnerDirectory) Resolve(hints TaskOwnerHints, ws db.TaskWorkspaceProgressRow) (string, wireids.MachineID, wireids.SessionID) {
	finish := func(name string, mid wireids.MachineID, sid wireids.SessionID) (string, wireids.MachineID, wireids.SessionID) {
		if mid == "" || sid == "" {
			return name, "", ""
		}
		return name, mid, sid
	}
	nameFor := func(sid wireids.SessionID) string {
		if dir, ok := d.directions[string(sid)]; ok {
			return dir.name
		}
		if d.mainSessionID != "" && sid == d.mainSessionID {
			return d.mainName
		}
		return ""
	}
	for _, cand := range [...]string{hints.directionID, hints.supervisorID, hints.originID} {
		if cand == "" || d.inactive[cand] {
			continue
		}
		if dir, ok := d.directions[cand]; ok {
			machineID := cmp.Or(dir.machineID, d.defaultMachineID, d.mainMachineID)
			sessionID := cmp.Or(dir.sessionID, wireids.SessionID(dir.id))
			if d.isInactive(machineID, sessionID) {
				continue
			}
			return finish(dir.name, machineID, sessionID)
		}
	}
	laneMachine := wireids.MachineID(strings.TrimSpace(ws.LaneMachineID))
	laneSession := wireids.SessionID(strings.TrimSpace(ws.LaneSessionID))
	if laneMachine != "" && laneSession != "" && !d.isInactive(laneMachine, laneSession) {
		return finish(nameFor(laneSession), laneMachine, laneSession)
	}
	if hints.agentMachineID != "" && hints.agentSessionID != "" && !d.isInactive(hints.agentMachineID, hints.agentSessionID) {
		return finish(nameFor(hints.agentSessionID), hints.agentMachineID, hints.agentSessionID)
	}
	if d.mainMachineID != "" && d.mainSessionID != "" && !d.isInactive(d.mainMachineID, d.mainSessionID) {
		return finish(d.mainName, d.mainMachineID, d.mainSessionID)
	}
	return "", "", ""
}

// TaskBatch holds one batched read of Core Task summaries, optional Task Workspace progress rows,
// and owning-leader context for Inbox read-time projection.
type TaskBatch struct {
	tasks    map[string]assistantwire.TaskSummary
	personal map[string]assistantwire.InboxLinkedPersonalTodo
	progress map[string]db.TaskWorkspaceProgressRow
	hints    map[string]TaskOwnerHints
	owners   OwnerDirectory
}

// NewTaskBatch constructs a Core-only TaskBatch with no Task Workspace progress rows.
func NewTaskBatch(
	tasks map[string]assistantwire.TaskSummary,
	personal map[string]assistantwire.InboxLinkedPersonalTodo,
) TaskBatch {
	return TaskBatch{tasks: tasks, personal: personal}
}

// WithProgress attaches batched Task Workspace progress rows and leader resolution data to the batch.
func (b TaskBatch) WithProgress(
	progress map[string]db.TaskWorkspaceProgressRow,
	hints map[string]TaskOwnerHints,
	owners OwnerDirectory,
) TaskBatch {
	b.progress = progress
	b.hints = hints
	b.owners = owners
	return b
}
