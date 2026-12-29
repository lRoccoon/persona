package integration_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// The durable turn, task, queue, and profile are shared across manager lifetimes.
// The node runs only in memory and reports the recipient of every send.
func TestIndependentFollowupAcrossRestart(t *testing.T) {
	const review = "reviewer"
	for _, tc := range []struct {
		name, source, want     string
		before, busy, disabled bool
	}{
		{name: "pending after restart", want: review},
		{name: "busy before restart", want: review, busy: true},
		{name: "before opt-in", want: rewoundChat, before: true},
		{name: "legacy false", want: rewoundChat, disabled: true},
		{name: "explicit assignment", source: "explicit", want: rewoundChat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopTest(t, func(t *testing.T, w *stopWorld) {
				at := time.Now().UTC()
				profile := map[string]any{"machine_id": "server", "main": rewoundChat, "auto_supervision_mode": "outcomes",
					"main_supervises_own_tasks": false, "background_supervisor": review, "background_supervisor_machine_id": "server", "background_supervisor_at": at}
				if !tc.disabled {
					profile["independent_supervision_since"] = at.Add(-time.Minute)
				}
				w.st.seedSetting("assistant", profile)
				w.st.supervision[0].SupervisorSource = tc.source
				if tc.before {
					w.st.todos[0].CreatedAt = at.Add(-time.Hour)
				}
				row := proto.Session{SessionID: review, MachineID: "server", Assistant: true, Launcher: "claude", Agent: "claude", Status: proto.StatusIdle}
				if tc.busy {
					row.Status = proto.StatusWorking
					row.State = proto.StateWorking
				}
				w.hub.sessions = append(w.hub.sessions, row)
				if tc.busy {
					w.life(func(svc *assistant.Service) {
						w.passes(svc)
						if n := queueLenFor(w.st, review); n != 1 || w.stops() != 0 {
							t.Fatalf("busy reviewer has %d queued, %d sent", n, w.stops())
						}
					})
					row.Status, row.State = proto.StatusIdle, proto.StateIdle
					w.hub.sessions[len(w.hub.sessions)-1] = row
				}
				w.life(func(svc *assistant.Service) { w.passes(svc); w.passes(svc) })
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.wantStops(1, "after the last restart")
				for _, send := range w.hub.snapshotSends() {
					if strings.Contains(send.Text, stopReason) && send.SessionID != tc.want {
						t.Fatalf("stop went to %s, want %s", send.SessionID, tc.want)
					}
				}
				if queueLenFor(w.st, review) != 0 || queueLenFor(w.st, rewoundChat) != 0 {
					t.Fatal("delivery left a second wake behind")
				}
			})
		})
	}
}

// A terminal failed start has a completion timestamp but no Agent to list.
// Its batch recipient survives the queue and must not reroute it to Main.
func TestIndependentFailureWaitsAcrossRestart(t *testing.T) {
	for name, queued := range map[string]string{"new failure": "", "unsent Main queue": rewoundChat, "moved before upgrade": "reviewer"} {
		t.Run(name, func(t *testing.T) {
			stopTest(t, func(t *testing.T, w *stopWorld) {
				const review = "reviewer"
				at := time.Now().UTC()
				w.st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": rewoundChat, "auto_supervision_mode": "outcomes",
					"main_supervises_own_tasks": false, "independent_supervision_since": at.Add(-time.Minute), "background_supervisor": review,
					"background_supervisor_machine_id": "server", "background_supervisor_at": at})
				w.st.seedSetting(stopTurns, map[string]any{})
				w.links = nil
				w.st.supervision[0].SupervisorSource = ""
				w.st.todos[0].StartError = "temporary launch error"
				w.st.todos[0].DoneAt = &at
				failure := map[string]any{"Todo": stopTask, "Kind": "failed", "Key": "temporary launch error", "Detail": "temporary launch error", "At": at, "Generation": at}
				if queued != "" {
					if queued == review {
						failure["To"] = review
					}
					failure["Recipient"] = rewoundChat
					w.st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{queued: {{"tool": "supervise", "from": "supervise", "at": at, "text": "Launch failed", "signals": mustMarshalSignals(t, []map[string]any{failure})}}}})
				} else {
					w.raise(failure)
				}
				row := proto.Session{SessionID: review, MachineID: "server", Assistant: true, Launcher: "claude", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}
				w.hub.sessions = append(w.hub.sessions, row)
				w.life(func(svc *assistant.Service) {
					w.passes(svc)
					if queueLenFor(w.st, review) != 1 || queueLenFor(w.st, rewoundChat) != 0 {
						t.Fatalf("reviewer queue %d, Main queue %d", queueLenFor(w.st, review), queueLenFor(w.st, rewoundChat))
					}
				})
				row.Status, row.State = proto.StatusIdle, proto.StateIdle
				w.hub.sessions[len(w.hub.sessions)-1] = row
				w.life(func(svc *assistant.Service) { w.passes(svc); w.passes(svc) })
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				count := 0
				for _, send := range w.hub.snapshotSends() {
					if strings.Contains(send.Text, "signal=failed") {
						count++
						if send.SessionID != review {
							t.Fatalf("failure sent to %s", send.SessionID)
						}
					}
				}
				if count != 1 || queueLenFor(w.st, review) != 0 || queueLenFor(w.st, rewoundChat) != 0 {
					t.Fatalf("failed notifications=%d, expected one and empty queues", count)
				}
			})
		})
	}
}
