package taskapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ResumeTodoCandidate is one non-dismissed historical or active Agent binding on a to-do,
// held with unexported fields to satisfy the application-layer record guard.
type ResumeTodoCandidate struct {
	machineID string
	sessionID string
	title     string
	cwd       string
	agent     string
	linkedAt  time.Time
	active    bool
}

// NewResumeTodoCandidate builds a ResumeTodoCandidate from a non-dismissed todo_agents link.
func NewResumeTodoCandidate(machineID, sessionID, title, cwd, agent string, linkedAt time.Time, active bool) ResumeTodoCandidate {
	return ResumeTodoCandidate{
		machineID: machineID,
		sessionID: sessionID,
		title:     title,
		cwd:       cwd,
		agent:     agent,
		linkedAt:  linkedAt,
		active:    active,
	}
}

func (c ResumeTodoCandidate) MachineID() string   { return c.machineID }
func (c ResumeTodoCandidate) SessionID() string   { return c.sessionID }
func (c ResumeTodoCandidate) Title() string       { return c.title }
func (c ResumeTodoCandidate) Cwd() string         { return c.cwd }
func (c ResumeTodoCandidate) Agent() string       { return c.agent }
func (c ResumeTodoCandidate) LinkedAt() time.Time { return c.linkedAt }
func (c ResumeTodoCandidate) Active() bool        { return c.active }

// PickResumeTodoAgent selects the latest resumable non-dismissed Agent for a to-do.
// On an open to-do, any active agent blocks same-session re-linking and only released links qualify.
// On a closed (done) to-do, the latest non-dismissed agent qualifies whether its link was released
// or left attached at close; otherActive reports whether a different agent is still active on the to-do.
func PickResumeTodoAgent(done bool, agents []ResumeTodoCandidate) (picked ResumeTodoCandidate, found bool, otherActive bool) {
	if !done {
		for _, a := range agents {
			if a.active {
				return ResumeTodoCandidate{}, false, true
			}
		}
		for _, a := range agents {
			if !found || a.linkedAt.After(picked.linkedAt) {
				picked, found = a, true
			}
		}
		return picked, found, false
	}
	for _, a := range agents {
		if !found || a.linkedAt.After(picked.linkedAt) || (a.linkedAt.Equal(picked.linkedAt) && a.active && !picked.active) {
			picked, found = a, true
		}
	}
	if !found {
		return ResumeTodoCandidate{}, false, false
	}
	for _, a := range agents {
		if a.active && (a.machineID != picked.machineID || a.sessionID != picked.sessionID) {
			return ResumeTodoCandidate{}, false, true
		}
	}
	return picked, true, false
}

// CheckResumeTodoAgent validates whether caller self may resume stopped Agent (targetMachine, targetSession)
// onto todoID (open or closed). It returns the matched binding and whether todoID must be reopened first.
// archived is the target session's archive flag; archive is its provenance (nil when unknown).
func CheckResumeTodoAgent(
	todoID, self, origin, supervisor string,
	done, archived bool,
	archive *proto.ArchiveSource,
	agentLabel, targetMachine, targetSession string,
	waitingForUser bool,
	otherOpenTodoID string,
	agents []ResumeTodoCandidate,
) (picked ResumeTodoCandidate, needsReopen bool, err error) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return ResumeTodoCandidate{}, false, errors.New("todo_id is empty")
	}
	if waitingForUser {
		return ResumeTodoCandidate{}, false, fmt.Errorf("%s is waiting for the user (a question, plan, permission or dialog): it is theirs to answer first", agentLabel)
	}
	if origin != self && supervisor != self {
		return ResumeTodoCandidate{}, false, fmt.Errorf("todo_id %s: it was not opened from this conversation, nor is it supervised by it", todoID)
	}
	picked, found, otherActive := PickResumeTodoAgent(done, agents)
	if otherActive {
		return ResumeTodoCandidate{}, false, fmt.Errorf("todo_id %s: an agent is already working on it; send that Agent instead of resuming another", todoID)
	}
	if otherOpenTodoID != "" && otherOpenTodoID != todoID {
		return ResumeTodoCandidate{}, false, fmt.Errorf("todo_id %s: this Agent is still on to-do %s; resume it there, or hand that to-do over first", todoID, otherOpenTodoID)
	}
	if !found || picked.machineID != targetMachine || picked.sessionID != targetSession {
		if done {
			return ResumeTodoCandidate{}, false, fmt.Errorf("todo_id %s: this Agent is not the to-do's latest released Agent; resume onto a to-do only with the Agent that last worked on it, or use task_plan with continues %q to start a successor Agent", todoID, todoID)
		}
		return ResumeTodoCandidate{}, false, fmt.Errorf("todo_id %s: this Agent is not the to-do's latest released Agent; resume onto a to-do only with the Agent that last worked on it", todoID)
	}
	if done && archived {
		return ResumeTodoCandidate{}, false, ArchivedClosedTodoResumeRefusal(agentLabel, todoID, archive)
	}
	return picked, done, nil
}

// ArchivedClosedTodoResumeRefusal is the fast, non-card answer for resuming an archived Agent onto its already closed
// to-do (the task_retired dead end: the to-do was accepted and the Agent automatically archived). It must not reach the
// owner reopen card, which a supervisor's synchronous tool call would block on until its client times out.
func ArchivedClosedTodoResumeRefusal(agentLabel, todoID string, archive *proto.ArchiveSource) error {
	kind := "archived"
	if archive != nil && archive.Kind != "" {
		kind = string(archive.Kind)
	}
	retired := ""
	if archive != nil && archive.Kind == proto.ArchiveSourceTaskRetired {
		retired = " It was retired automatically after that task was accepted and closed."
	}
	return fmt.Errorf("%s is archived (%s)%s and its to-do %s is already done: a supervisor resume cannot wake an archived Agent onto a closed, accepted task. "+
		"Nothing was started or sent. Send the rework as new work instead: start a replacement with task_plan using \"continues\": %q and \"continues_why\", "+
		"or call agent_send again with \"resume\": true and a new \"task\" (it adopts this same session onto a new supervised task). "+
		"If this exact session is required, the owner must first reopen %s with a plain todo_reopen (id %q, no resume), after which agent_send can resume it onto the open to-do",
		agentLabel, kind, retired, todoID, todoID, todoID, todoID)
}

// ReopenRequest holds parsed todo_reopen / task_reopen arguments with optional atomic same-session resume intent.
type ReopenRequest struct {
	id            string
	resume        bool
	resumeWhy     string
	resumeSession string
	text          string
}

func (r ReopenRequest) ID() string            { return r.id }
func (r ReopenRequest) Resume() bool          { return r.resume }
func (r ReopenRequest) ResumeWhy() string     { return r.resumeWhy }
func (r ReopenRequest) ResumeSession() string { return r.resumeSession }
func (r ReopenRequest) Text() string          { return r.text }

// ParseReopenArgs decodes todo_reopen / task_reopen JSON arguments and enforces resume-intent consistency.
func ParseReopenArgs(raw json.RawMessage) (ReopenRequest, error) {
	var in struct {
		ID            string `json:"id"`
		Resume        bool   `json:"resume"`
		ResumeWhy     string `json:"resume_why"`
		ResumeSession string `json:"resume_session"`
		Text          string `json:"text"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ReopenRequest{}, err
	}
	req := ReopenRequest{
		id:            strings.TrimSpace(in.ID),
		resume:        in.Resume,
		resumeWhy:     CleanResumeWhy(in.ResumeWhy),
		resumeSession: strings.TrimSpace(in.ResumeSession),
		text:          strings.TrimSpace(in.Text),
	}
	if req.id == "" {
		return ReopenRequest{}, errors.New("id is required")
	}
	if !req.resume && (req.resumeWhy != "" || req.resumeSession != "" || req.text != "") {
		return ReopenRequest{}, errors.New("resume_why, resume_session, and text on todo_reopen require resume: true")
	}
	if req.resume && req.text == "" {
		return ReopenRequest{}, errors.New("text is required when reopening a to-do with resume: true")
	}
	return req, nil
}

// BuildReopenResumeCardSummary formats the owner confirmation card summary showing both the to-do reopen
// and the same-session Agent resume intent in a single card.
func BuildReopenResumeCardSummary(reopenLine, resumeNote, text string) string {
	var parts []string
	if s := strings.TrimSpace(reopenLine); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(resumeNote); s != "" {
		parts = append(parts, s)
	}
	head := strings.Join(parts, "\n")
	body := strings.TrimSpace(text)
	if body == "" {
		return head
	}
	if head == "" {
		return body
	}
	return head + "\n\n" + body
}

// StoppedRefusal is agent_send's answer for a stopped agent without resume: nothing was sent, and how to choose.
func StoppedRefusal(agentLabel string) error {
	return fmt.Errorf("%s has stopped: its conversation and terminal stay, and a plain message does not start it again. "+
		"Nothing was sent. Choose how to go on: when the next work depends on what this agent already knows (it has just "+
		"investigated this and should now fix it, rework of its own work, the user asked for the agent with the context), "+
		"send again with resume true and resume_why, which resumes this same session with its context on its own "+
		"launcher and permission mode (also give task, unless it is on an open task of yours, or todo_id to re-link or "+
		"reopen-and-resume its own to-do). "+
		"A nearly full context is no reason to start over: the resume compacts it with the agent's own /compact before your "+
		"text goes in. For unrelated work, or when it went off track, start a replacement and give it what "+
		"it needs (read this one with agent_read): for its task, task_plan with continues (the task's todo id) and "+
		"continues_why, which keeps the task's todo and brief; for work on no task, agent_start in its directory. "+
		"When you cannot tell, ask the owner (ask_user, or task_review needs_user): reuse this agent, or start a new one", agentLabel)
}

// NoOpenTaskResumeRefusal builds the supervision refusal when a stopped Agent has no open task of self's. Each variant
// gives the agent_send call that works, as arguments to add to the same machine, session_id and text (#30252). A closed
// to-do of self's (closedTodoID) is checked first, whoever self is: reopening it and resuming the same session
// (todo_id) works from any conversation that owned it, as do adopting the Agent onto a new task (task) and starting a
// successor Agent (task_plan continues).
func NoOpenTaskResumeRefusal(agentLabel string, supervises bool, closedTodoID string) error {
	const again = "call agent_send again (agent_send_advanced where agent_send takes no todo_id or task) with the same " +
		"machine, session_id and text, adding "
	const adopt = `"resume": true, "resume_why": "…", "task": {"title": "…", "done_when": ["…"]}`
	if closedTodoID != "" {
		return fmt.Errorf("%s is on no open task of yours: a resumed agent must be supervised, and its previous to-do %s is done. "+
			"To reopen that to-do and resume this same session, "+again+`"resume": true, "resume_why": "…", "todo_id": %q`+
			" (or todo_reopen with id %q, resume true and text). To adopt it as new work instead, add "+adopt+
			`. For a fresh Agent, task_plan with a task that has "continues": %q and "continues_why": "…". Nothing was started or sent`,
			agentLabel, closedTodoID, closedTodoID, closedTodoID, closedTodoID)
	}
	if !supervises {
		return fmt.Errorf("%s is on no open task of yours: a resumed agent must be supervised. Give task to resume it as "+
			"new, supervised work: "+again+adopt+". Nothing was started or sent", agentLabel)
	}
	return fmt.Errorf("%s is on no open task of yours: a resumed agent must be supervised. Give task to make it your "+
		"task as you resume it: "+again+adopt+". Nothing was started or sent", agentLabel)
}

// EventMayResume checks whether an automated event (PR, Inbox) may resume stopped session c.
func EventMayResume(c proto.Session, agentLabel string) error {
	if c.Capabilities != nil && c.Capabilities.StopCause == proto.StopTimeout {
		return fmt.Errorf("%s stopped on supervision timeout: an event does not resume it; its supervisor may", agentLabel)
	}
	if c.Archived || c.Capabilities != nil && c.Capabilities.StopCause.AllowsSupervisorResume() {
		return nil
	}
	return fmt.Errorf("%s has no recorded non-user stop: an event does not resume it; its supervisor may", agentLabel)
}

// UserResumeOnly names the stops that need the user's Resume on the terminal page.
func UserResumeOnly(archived bool, cause proto.StopCause) string {
	switch {
	case cause.UserStopped():
		return "Stops by the user (Stop, Close, Archive and close, /exit)"
	case archived:
		return "Archived Agents without a recorded non-user stop"
	}
	return "Stop causes this hub does not know"
}

// ContextFull reports whether c's latest reply fills proto.ContextNearlyFullShare of its context window.
func ContextFull(c proto.Session) bool {
	return proto.ContextNearlyFull(int(c.ContextTokens), int(c.ContextWindow))
}

// IdleAgyCompact is a live send capability only. It never grants permission to resume.
func IdleAgyCompact(c proto.Session) bool {
	return c.Agent == "agy" && c.SourceKind == proto.SourceRuntime && c.PaneID == "" && !c.Assistant &&
		!c.Archived && !c.IsSubagent && !c.Starting && (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) &&
		c.Capabilities != nil && c.Capabilities.Send && c.Capabilities.IdleCompactIfFull
}

// Compactable reports whether c runs on a runtime whose own compaction the node can invoke before a message.
func Compactable(c proto.Session, codexAppSpace string, stopped bool) bool {
	switch c.Agent {
	case "", "claude":
		return c.SourceKind == ""
	case "codex":
		if c.SpaceKind == codexAppSpace {
			return stopped && c.Capabilities != nil && c.Capabilities.Takeover != nil && c.Capabilities.Takeover.CanResume
		}
		return c.SourceKind == "" || c.SourceKind == "codex_history" || c.SourceKind == "codex_app_server"
	}
	return false
}

// NotCompactable explains why Persona cannot run /compact on c.
func NotCompactable(c proto.Session, codexAppSpace string) string {
	switch {
	case c.Agent == "codex" && c.SpaceKind == codexAppSpace:
		return "it is a Codex App chat, which takes no /compact from Persona (the App compacts on its own)"
	case c.SourceKind == proto.SourceClaudeBg || c.SourceKind == proto.SourceClaudeDesktop || c.SourceKind == proto.SourceClaudeTerminal:
		return "it is a Claude outside Persona's terminals, whose inbox runs no /compact"
	case c.SourceKind != "" && (c.Agent == "" || c.Agent == "claude" || c.Agent == "codex"):
		return "it is a " + c.SourceKind + " session, which Persona cannot compact"
	case c.SourceKind != "":
		return "it runs in " + c.SourceKind + ", which has no compaction Persona can run"
	}
	return c.Agent + " has no compaction Persona can run"
}

// CompactFailed formats a compaction refusal when compacting a nearly full context fails.
func CompactFailed(agentLabel, machineName string, err error, resumed, quit bool) error {
	var state string
	switch {
	case resumed && quit:
		state = "It was resumed, but its process quit again (see what its terminal shows above); it is stopped as " +
			"compact_failed, so you may resume it again once that is dealt with"
	case resumed:
		state = "It was resumed and runs with its context as it was"
	case quit:
		state = "Its process quit (see what its terminal shows above); it is stopped as compact_failed, so you may " +
			"resume it once that is dealt with"
	default:
		state = "It keeps running with its context as it was"
	}
	return fmt.Errorf("could not compact %s on %s before your text: %w. %s; nothing was sent. Send again to try once "+
		"more, or, if it cannot be compacted, start a replacement (read this one with agent_read and give it what it "+
		"needs): for its task, task_plan with continues (the task's todo id) and continues_why; for work on no task, "+
		"agent_start in its directory", agentLabel, machineName, err, state)
}

// ResumeFailed formats a refusal when a stopped agent cannot be resumed.
func ResumeFailed(agentLabel, machineName string, err error) error {
	return fmt.Errorf("could not resume %s on %s: %w. Nothing was sent; start a replacement instead (read this one with "+
		"agent_read and give it what it needs): for its task, task_plan with continues (the task's todo id) and continues_why; "+
		"for work on no task, agent_start in its directory", agentLabel, machineName, err)
}

// CleanResumeWhy normalizes resume_why to a single line bounded to 300 runes.
func CleanResumeWhy(why string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(why)), " ")
	if utf8.RuneCountInString(s) <= 300 {
		return s
	}
	n := 0
	for i := range s {
		if n == 300 {
			return s[:i]
		}
		n++
	}
	return s
}

// CheckResumePrecheck evaluates pure stop-cause, reason, reachability, and compactability guards for resuming c.
func CheckResumePrecheck(c proto.Session, agentLabel, machineName string, cause proto.StopCause, why string, reachable bool, offlineErr error, codexAppSpace string, stopped bool) error {
	oldNode := c.Capabilities == nil && !c.Archived
	ownerOnlyStop := c.Archived && !cause.AllowsSupervisorResume() || !cause.SupervisorMayResume()
	if oldNode {
		return fmt.Errorf("%s cannot be resumed by the assistant: its computer's node reports no stop cause (too old). "+
			"The user's Resume on its terminal page can. Nothing was started or sent", agentLabel)
	}
	if ownerOnlyStop {
		return fmt.Errorf("%s cannot be resumed by the assistant: stop cause is %s. %s require "+
			"the user's Resume on its terminal page. Give that instruction separately from the choices on a decision card. Nothing was started or sent",
			agentLabel, cause, UserResumeOnly(c.Archived, cause))
	}
	if why == "" {
		return fmt.Errorf("resume_why is required: say why this agent's own context is needed (the user sees it). Nothing was started or sent")
	}
	if !reachable {
		return ResumeFailed(agentLabel, machineName, offlineErr)
	}
	if ContextFull(c) && !Compactable(c, codexAppSpace, stopped) {
		return ResumeFailed(agentLabel, machineName, fmt.Errorf("its context is nearly full (%d of %d tokens) and %s, so it cannot be compacted "+
			"before your text goes in", c.ContextTokens, c.ContextWindow, NotCompactable(c, codexAppSpace)))
	}
	return nil
}

// CheckReopenResumeTarget validates todo_reopen/task_reopen(resume=true) target eligibility and selects its Agent.
func CheckReopenResumeTarget(todoID, self, origin, supervisor string, done bool, req ReopenRequest, agents []ResumeTodoCandidate) (ResumeTodoCandidate, error) {
	if !done {
		return ResumeTodoCandidate{}, fmt.Errorf("todo_id %s is already open; resume its stopped Agent with agent_send(resume=true, todo_id=%q)", todoID, todoID)
	}
	if origin != self && supervisor != self {
		return ResumeTodoCandidate{}, fmt.Errorf("todo_id %s: it was not opened from this conversation, nor is it supervised by it", todoID)
	}
	picked, found, otherActive := PickResumeTodoAgent(true, agents)
	if otherActive {
		return ResumeTodoCandidate{}, fmt.Errorf("todo_id %s: an agent is already working on it; send that Agent instead of resuming another", todoID)
	}
	if !found {
		return ResumeTodoCandidate{}, fmt.Errorf("todo_id %s has no released Agent to resume; reopen it without resume and start a successor with task_plan(continues=%q) instead", todoID, todoID)
	}
	if req.resumeSession != "" && req.resumeSession != picked.sessionID {
		return ResumeTodoCandidate{}, fmt.Errorf("resume_session %s is not %s's latest released Agent (%s); resume only with the latest released Agent, or use task_plan with continues %q to start a successor Agent", req.resumeSession, todoID, picked.sessionID, todoID)
	}
	return picked, nil
}

// AgentQuit reports whether a node compact_failed RPC error carries agent_quit=true.
func AgentQuit(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return false
	}
	var d struct {
		AgentQuit bool `json:"agent_quit"`
	}
	return json.Unmarshal(re.Data, &d) == nil && d.AgentQuit
}

// ResumeParams builds the node session.start parameters for resuming sessionID with text as its first message.
func ResumeParams(sessionID, text string) map[string]any {
	return map[string]any{"resume_session_id": sessionID, "prompt": text, "resume_automatic": true}
}
