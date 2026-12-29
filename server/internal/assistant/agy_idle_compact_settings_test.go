//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyIdleCompactSettingsToolAndNodeConfig(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "c1")
	for _, c := range []struct{ key, want string }{
		{"assistant.agy_idle_auto_compact", "true"},
		{"assistant.agy_idle_auto_compact_minutes", "10"},
		{"assistant.agy_idle_auto_compact_tokens", "200000"},
	} {
		if got, isErr := tool(fmt.Sprintf(`{"action":"get","key":%q}`, c.key)); isErr || got != c.want {
			t.Fatalf("%s default: got %q err=%v want %q", c.key, got, isErr, c.want)
		}
	}
	for _, c := range []struct{ key, value string }{
		{"assistant.agy_idle_auto_compact", "null"},
		{"assistant.agy_idle_auto_compact_minutes", "0"},
		{"assistant.agy_idle_auto_compact_tokens", "9999"},
	} {
		if out, isErr := tool(fmt.Sprintf(`{"action":"set","key":%q,"value":%s}`, c.key, c.value)); !isErr || strings.TrimSpace(out) == "" {
			t.Fatalf("invalid %s=%s: %q error=%v", c.key, c.value, out, isErr)
		}
	}

	// Verify a new connection gets node.configure with agy_idle_compaction and pending_interaction_sessions.
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix-agy-1", MachineID: "server", SessionID: "agy-11111111-2222-3333-4444-555555555555"}})

	connectedPolicy := func() assistantwire.AgyIdleCompaction {
		t.Helper()
		calls := s.models().NodeConnectCalls(ctx, "server")
		for _, call := range calls {
			if call.Method != "node.configure" || !strings.Contains(string(call.Params), `"agy_idle_compaction"`) {
				continue // Other node.configure calls carry settings such as the BotMux Owner Union ID.
			}
			var payload struct {
				Policy  *assistantwire.AgyIdleCompaction `json:"agy_idle_compaction"`
				Pending []string                         `json:"pending_interaction_sessions"`
			}
			if err := json.Unmarshal(call.Params, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Policy == nil {
				t.Fatal("node.configure did not include an Antigravity idle compaction policy")
			}
			if len(payload.Pending) != 1 || payload.Pending[0] != "agy-11111111-2222-3333-4444-555555555555" {
				t.Fatalf("unexpected pending_interaction_sessions: %v", payload.Pending)
			}
			return *payload.Policy
		}
		t.Fatalf("nodeConnectCalls did not include node.configure for AGY idle compaction: %+v", calls)
		return assistantwire.AgyIdleCompaction{}
	}
	want := assistantwire.AgyIdleCompaction{
		Enabled: true, IdleMinutes: 10, ContextTokens: 200_000, AssistantIdleMinutes: 30, AssistantContextTokens: 300_000,
		MainCompactWindow: 400_000,
	}
	if got := connectedPolicy(); !reflect.DeepEqual(got, want) {
		t.Fatalf("default agy_idle_compaction = %+v, want %+v", got, want)
	}
	off, minutes, tokens := false, 45, 450_000
	setSettings(t, s, func(v *Settings) {
		v.IdleCompact.Turn(idlecompact.OnKey, off)
		v.IdleCompact.SetInt(idlecompact.MinutesKey, minutes)
		v.IdleCompact.SetInt(idlecompact.TokensKey, tokens)
	})
	want.AssistantOff, want.AssistantIdleMinutes, want.AssistantContextTokens = true, minutes, tokens
	if got := connectedPolicy(); !reflect.DeepEqual(got, want) {
		t.Fatalf("configured agy_idle_compaction = %+v, want %+v", got, want)
	}
}

func TestAgyWarmCompactionConfigTracksActiveSessionAndSettings(t *testing.T) {
	ctx := t.Context()
	active := reloadSegment("two", 2, "agy-active", "agy", "agy", "active")
	active.MachineID = "second"
	s, _, _ := newMemLogicalFixture(t, active)
	d := newFleetDevs()
	d.add("server", "Computer")
	d.add("second", "Second computer")
	s.devs = d
	setDirections(t, s, map[string]*directionowner.Direction{
		"direction-outside": {Outside: &directionowner.DirectionOutside{MachineID: "server", SessionID: "outside-agent"}},
	})

	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.MachineID = "main", "server", "server"
		v.Leaders = []string{"lead", "direction-outside"}
		v.BackgroundSupervisor = "background"
	})
	decode := func(raw json.RawMessage) *assistantwire.AgyIdleCompaction {
		t.Helper()
		var p struct {
			Policy *assistantwire.AgyIdleCompaction `json:"agy_idle_compaction"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p.Policy
	}
	check := func(machine string, window int, sessions ...string) {
		t.Helper()
		matches := func(p *assistantwire.AgyIdleCompaction) bool {
			return p != nil && p.MainCompactWindow == window && slices.Equal(p.MainCompactSessions, sessions)
		}
		waitFor(t, "live compaction policy for "+machine, func() bool {
			for _, raw := range slices.Backward(d.callsTo(machine, "node.configure")) {
				if p := decode(raw); p != nil {
					return matches(p)
				}
			}
			return false
		})
		call, ok := s.agyNodeConfigureCall(ctx, machine)
		if !ok || !matches(decode(call.Params)) {
			t.Fatalf("connect policy for %s = %s, want window %d, sessions %v", machine, call.Params, window, sessions)
		}
	}
	check("server", 400_000, "lead")
	check("second", 400_000, "agy-active")

	window := 520_000
	setSettings(t, s, func(v *Settings) { v.MainCompactWindow = &window })
	check("second", 520_000, "agy-active")
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	check("server", 520_000)
	off := 0
	setSettings(t, s, func(v *Settings) { v.MainCompactWindow = &off })
	check("second", 0, "agy-active")
}
