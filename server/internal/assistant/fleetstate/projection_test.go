package fleetstate_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentState(t *testing.T) {
	now := time.Now()
	cases := []struct {
		s    proto.Session
		seen time.Time
		want string
	}{
		{proto.Session{Status: proto.StatusBlocked}, time.Time{}, proto.StateNeedsYou},
		{proto.Session{Status: proto.StatusWorking, PendingInteractions: 1}, time.Time{}, proto.StateNeedsYou},
		{proto.Session{Status: proto.StatusWorking}, time.Time{}, proto.StateWorking},
		{proto.Session{Status: proto.StatusDone, UpdatedAt: now}, time.Time{}, proto.StateUnread},
		{proto.Session{Status: proto.StatusDone, UpdatedAt: now}, now.Add(-time.Minute), proto.StateUnread},
		{proto.Session{Status: proto.StatusDone, UpdatedAt: now}, now.Add(time.Second), proto.StateIdle},
		{proto.Session{Status: proto.StatusDone, Archived: true, UpdatedAt: now}, time.Time{}, proto.StateIdle},
		{proto.Session{Status: proto.StatusIdle, UpdatedAt: now}, time.Time{}, proto.StateIdle},
		{proto.Session{Status: proto.StatusOffline}, time.Time{}, proto.StateOffline},
		{proto.Session{Status: proto.StatusUnknown}, time.Time{}, proto.StateUnknown},
	}
	for i, c := range cases {
		if got := fleetstate.AgentState(c.s, c.seen); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

// A turn that ended with background commands or subagents still running is working (#2228), including for assistant
// conversations so they do not appear plainly idle while background work runs; needs-you and offline keep their state,
// and a subagent that finished is no background work.
func TestBackgroundState(t *testing.T) {
	shell := []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}
	running := []proto.Subagent{{ID: "a1", Running: true}}
	cases := []struct {
		name  string
		state string
		s     proto.Session
		want  string
	}{
		{"unread with a background command", proto.StateUnread, proto.Session{Background: shell}, proto.StateWorking},
		{"seen with a background command", proto.StateIdle, proto.Session{Background: shell}, proto.StateWorking},
		{"unknown with a subagent running", proto.StateUnknown, proto.Session{Subagents: running}, proto.StateWorking},
		{"a finished subagent", proto.StateIdle, proto.Session{Subagents: []proto.Subagent{{ID: "a1"}}}, proto.StateIdle},
		{"nothing in the background", proto.StateUnread, proto.Session{}, proto.StateUnread},
		{"needs you first", proto.StateNeedsYou, proto.Session{Background: shell}, proto.StateNeedsYou},
		{"offline", proto.StateOffline, proto.Session{Background: shell}, proto.StateOffline},
		{"the assistant's own tasks", proto.StateIdle, proto.Session{Assistant: true, Background: shell, Subagents: running}, proto.StateWorking},
		// #2935: a turn that ended to wait for its workflow's notification is not done.
		{"unread with a workflow running", proto.StateUnread, proto.Session{Workflows: []proto.Workflow{{TaskID: "w1",
			Status: proto.WorkflowRunning, Running: true}}}, proto.StateWorking},
		{"a workflow that ended", proto.StateUnread, proto.Session{Workflows: []proto.Workflow{{TaskID: "w1",
			Status: proto.WorkflowCompleted}}}, proto.StateUnread},
		{"a stalled workflow", proto.StateIdle, proto.Session{Workflows: []proto.Workflow{{TaskID: "w1",
			Status: proto.WorkflowStalled}}}, proto.StateIdle},
		{"a Monitor watching", proto.StateUnread, proto.Session{Background: []proto.BackgroundTask{{ID: "b2", Kind: "monitor"}}},
			proto.StateWorking},
	}
	for _, c := range cases {
		if got := fleetstate.BackgroundState(c.state, c.s); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		// background_working: working only because of the background
		if got, bg := fleetstate.StateWithBackground(c.state, c.s); bg != (got == proto.StateWorking && c.state != proto.StateWorking) {
			t.Errorf("%s: background_working %v", c.name, bg)
		}
	}
	if _, bg := fleetstate.StateWithBackground(proto.StateWorking, proto.Session{Background: shell}); bg {
		t.Error("a turn still running with background work is plain working")
	}
	if st, bg := fleetstate.StateWithBackground(proto.StateUnread, proto.Session{Workflows: []proto.Workflow{{TaskID: "w", Running: true}}}); st != proto.StateWorking || !bg {
		t.Errorf("a turn waiting for its workflow: %s %v", st, bg)
	}
}

// Waiting in the background (#6045): working only because of background commands that the node found only waiting;
// a running subagent or workflow, or a turn that goes on, is work.
func TestBackgroundWaiting(t *testing.T) {
	shell := []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}
	for _, c := range []struct {
		name  string
		state string // the agent's own state, before the background
		s     proto.Session
		want  bool
	}{
		{"its background commands only wait", proto.StateIdle, proto.Session{Background: shell, BackgroundWaiting: true}, true},
		{"they work", proto.StateIdle, proto.Session{Background: shell}, false},
		{"its turn goes on", proto.StateWorking, proto.Session{Background: shell, BackgroundWaiting: true}, false},
		{"a subagent runs too", proto.StateUnread, proto.Session{Background: shell, BackgroundWaiting: true,
			Subagents: []proto.Subagent{{ID: "a1", Running: true}}}, false},
		{"a workflow runs too", proto.StateUnread, proto.Session{Background: shell, BackgroundWaiting: true,
			Workflows: []proto.Workflow{{TaskID: "w", Running: true}}}, false},
		{"needs you comes first", proto.StateNeedsYou, proto.Session{Background: shell, BackgroundWaiting: true}, false},
	} {
		s := c.s
		s.State, s.BackgroundWorking = fleetstate.StateWithBackground(c.state, s)
		if got := fleetstate.BackgroundWaiting(s); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if got := fleetstate.BackgroundWaiting(s); got && s.State != proto.StateWorking {
			t.Errorf("%s: waiting in the background is a working state for older apps, got %s", c.name, s.State)
		}
	}
}
