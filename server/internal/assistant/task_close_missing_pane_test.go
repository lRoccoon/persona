//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func missingPaneTaskFixture(t *testing.T, row proto.Session) (*Service, *fakeHub, time.Time) {
	t.Helper()
	f := newFakeHub()
	f.setSessions(row.MachineID, row)
	st := newFleetMem()
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	done := time.Now().Add(-taskCloseIdle - time.Hour)
	putTodo(s, Todo{ID: "done-task", Origin: "conv1", DoneAt: &done, Agents: []TodoAgent{{MachineID: row.MachineID, SessionID: row.SessionID}}})
	return s, f, done
}

func TestMissingPaneFinishesCompletedTaskRetirement(t *testing.T) {
	for _, tc := range []struct {
		name          string
		closeTerminal bool
		stopErr       *rpc.Error
	}{
		{"legacy RPC error", false, &rpc.Error{Message: "pane_not_found: pane w1:p1 not found"}},
		{"coded RPC error", true, &rpc.Error{Code: "pane_not_found", Message: "pane is gone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := idleAgent(time.Now().Add(-taskCloseIdle - time.Hour))
			row.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, StopCause: proto.StopRestart}
			s, f, done := missingPaneTaskFixture(t, row)
			closeOnEnd(t, s, tc.closeTerminal)
			f.answerNode(nodeproto.StopIfIdle, func(string, json.RawMessage) (any, error) { return nil, tc.stopErr })
			f.answerNode("session.info", func(string, json.RawMessage) (any, error) { return nil, tc.stopErr })
			key := [2]string{row.MachineID, row.SessionID}
			refused, seen := taskCloseRefused{}, doneSeen{key: {done: done, running: done}}
			s.closeDoneTaskAgents(t.Context(), refused, seen)
			if refusal, ok := refused[key]; ok {
				refusal.at = time.Now().Add(-taskCloseRetry - time.Minute)
				refused[key] = refusal
			}
			// The list still shows the old pane after the refusal window would have elapsed.
			s.closeDoneTaskAgents(t.Context(), refused, seen)
			s.closeIdleAgents(t.Context(), refused, seen, idleSeen{})
			calls := retireCalls(f)
			if len(calls) != 1 || strings.Contains(calls[0], "close_terminal=true") != tc.closeTerminal {
				t.Fatalf("retirement calls = %v, want one guarded stop with close_terminal=%t", calls, tc.closeTerminal)
			}
			if !seen[key].stopped || len(refused) != 0 {
				t.Fatalf("missing pane still unresolved: seen=%+v refusals=%+v", seen[key], refused)
			}
			rec := (*s.agentArchives.snapshot.Load())[runtimeListID(row.MachineID, row.SessionID)]
			if !rec.Archived || rec.ClosedAt.IsZero() || rec.Session.Capabilities.StopCause != proto.StopUnknown {
				t.Fatalf("missing pane was not archived with unknown stop provenance: %+v", rec)
			}
		})
	}
}

func TestMissingPaneFinishesStartupRetirement(t *testing.T) {
	row := startupBlockedAgent()
	row.PendingInteractions = 1
	s, f, done := missingPaneTaskFixture(t, row)
	ix := proto.Interaction{ID: "startup-card", Kind: proto.IxScreen, MachineID: row.MachineID, SessionID: row.SessionID}
	pendCard(s, cardbooktest.Card{Ix: ix})
	f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Message: "pane_not_found: pane w1:p1 not found"}
	})
	key := [2]string{row.MachineID, row.SessionID}
	refused, seen := taskCloseRefused{}, doneSeen{key: {done: done, running: done}}
	s.closeDoneTaskAgents(t.Context(), refused, seen)
	if refusal, ok := refused[key]; ok {
		refusal.at = time.Now().Add(-taskCloseRetry - time.Minute)
		refused[key] = refusal
	}
	s.closeDoneTaskAgents(t.Context(), refused, seen)
	if calls := taskCloseCalls(f); len(calls) != 1 || calls[0].Method != deviceSessionStop {
		t.Fatalf("startup stop calls = %v, want one session.stop", calls)
	}
	if !seen[key].stopped || len(s.pendingInteractions()) != 0 || len(refused) != 0 {
		t.Fatal("missing startup pane left a pending screen or stop refusal")
	}
}

func TestMissingPaneSettlesIdleRetirementAcrossSweeps(t *testing.T) {
	f := newFakeHub()
	row := idleAgent(time.Now().Add(-24 * time.Hour))
	f.setSessions(row.MachineID, row)
	s := New(Options{Hub: f, Logf: testLogf(t)})
	if err := s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.answerNode(nodeproto.StopIfIdle, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Message: "pane_not_found: pane w1:p1 not found"}
	})
	key := [2]string{row.MachineID, row.SessionID}
	refused, seen := taskCloseRefused{}, idleSeen{}
	s.closeIdleAgents(t.Context(), refused, nil, seen)
	if refusal, ok := refused[key]; ok {
		refusal.at = time.Now().Add(-taskCloseRetry - time.Minute)
		refused[key] = refusal
	}
	s.closeIdleAgents(t.Context(), refused, nil, seen)
	if calls := retireCalls(f); len(calls) != 1 || !strings.HasSuffix(calls[0], "stop_cause=idle") || len(refused) != 0 {
		t.Fatalf("idle retirement calls = %v, refusals = %v", calls, refused)
	}
}

func TestTaskRetirementRetriesTransientErrorsAfterDelayOrActivityChange(t *testing.T) {
	for _, activityChanged := range []bool{false, true} {
		name := "retry interval elapsed"
		if activityChanged {
			name = "updated_at changed"
		}
		t.Run(name, func(t *testing.T) {
			row := idleAgent(time.Now().Add(-taskCloseIdle - time.Hour))
			s, f, done := missingPaneTaskFixture(t, row)
			f.answerNode(nodeproto.StopIfIdle, func(string, json.RawMessage) (any, error) {
				return nil, &rpc.Error{Code: "unavailable", Message: "pane_not_found: pane w1:p1 not found"}
			})
			key := [2]string{row.MachineID, row.SessionID}
			refused, seen := taskCloseRefused{}, doneSeen{key: {done: done, running: done}}
			s.closeDoneTaskAgents(t.Context(), refused, seen)
			s.closeDoneTaskAgents(t.Context(), refused, seen)
			if calls := retireCalls(f); len(calls) != 1 || seen[key].stopped || refused[key].at.IsZero() {
				t.Fatalf("transient error was not held for retry: calls=%v seen=%+v refusals=%+v", calls, seen[key], refused)
			}
			if activityChanged {
				row.UpdatedAt = row.UpdatedAt.Add(time.Minute)
				f.setSessions(row.MachineID, row)
			} else {
				refusal := refused[key]
				refusal.at = time.Now().Add(-taskCloseRetry - time.Minute)
				refused[key] = refusal
			}
			f.answerNode(nodeproto.StopIfIdle, func(string, json.RawMessage) (any, error) { return map[string]bool{"stopped": true}, nil })
			s.closeDoneTaskAgents(t.Context(), refused, seen)
			if calls := retireCalls(f); len(calls) != 2 || !seen[key].stopped || len(refused) != 0 {
				t.Fatalf("transient error was not retried: calls=%v seen=%+v refusals=%+v", calls, seen[key], refused)
			}
		})
	}
}

func TestCloseEndedTerminalDistinguishesMissingPane(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		gone bool
	}{
		{"legacy RPC error", &rpc.Error{Message: "pane_not_found: pane w1:p1 not found"}, true},
		{"coded RPC error", &rpc.Error{Code: "pane_not_found", Message: "pane is gone"}, true},
		{"busy", &rpc.Error{Code: "agent_busy", Message: "the terminal is in use"}, false},
		{"different not found", &rpc.Error{Message: "tab_not_found: tab w1:t1 not found"}, false},
		{"network failure", rpc.ErrClosed, false},
		{"diagnostic text", &rpc.Error{Message: "herdr unreachable after pane_not_found: pane w1:p1 not found"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			f.setSessions("box")
			f.answerNode(deviceSessionRetire, func(string, json.RawMessage) (any, error) { return nil, tc.err })
			s := New(Options{Hub: f, Logf: testLogf(t)})
			closed, err := s.closeEndedTerminal(t.Context(), "box", "s1", proto.StopUnknown)
			if tc.gone {
				if !closed || err != nil {
					t.Fatalf("close of missing pane = %t, %v", closed, err)
				}
			} else if closed || !errors.Is(err, tc.err) {
				t.Fatalf("close with error = %t, %v, want %v", closed, err, tc.err)
			}
		})
	}
}
