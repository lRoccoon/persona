package runtimeextras

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestExternalEnforcedReadonlyAgent(t *testing.T) {
	agents := map[string]bool{
		"":       false,
		"claude": false,
		"codex":  false,
		"cursor": false,
		"agy":    true,
		"acme":   true,
		"pi":     true,
		"custom": true,
		"Claude": true,
	}
	for agent, want := range agents {
		if got := IsExternalEnforcedReadonlyAgent(agent); got != want {
			t.Errorf("IsExternalEnforcedReadonlyAgent(%q) = %v, want %v", agent, got, want)
		}
	}
}

func TestIsExternalEnforcedReadonlyRuntime(t *testing.T) {
	tests := []struct {
		name      string
		runtimeID string
		agent     string
		engine    bool
		want      bool
	}{
		{name: "external", runtimeID: "acme", agent: "acme", want: true},
		{name: "agent overrides runtime id", runtimeID: "paseo", agent: "acme", want: true},
		{name: "runtime id is agent", runtimeID: "acme", want: true},
		{name: "claude hello", runtimeID: "paseo", agent: "claude"},
		{name: "codex hello", runtimeID: "paseo", agent: "codex"},
		{name: "cursor hello", runtimeID: "paseo", agent: "cursor"},
		{name: "agy hello", runtimeID: "agy", agent: "agy", want: true},
		{name: "engine excluded before agent family", runtimeID: "paseo", agent: "acme", engine: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsExternalEnforcedReadonlyRuntime(tt.runtimeID, tt.agent, tt.engine); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSupportsEnforcedReadonly(t *testing.T) {
	tests := []struct {
		name          string
		runtimeID     string
		helloAgent    string
		launcherAgent string
		daemon        string
		remote        bool
		cap           bool
		engine        bool
		agySandbox    bool
		want          bool
	}{
		{name: "external runtime", runtimeID: "acme", helloAgent: "acme", cap: true, want: true},
		{name: "compatible external launcher", runtimeID: "acme", helloAgent: "acme", launcherAgent: "reviewbot", cap: true, want: true},
		{name: "built-in launcher cannot project through external connection", runtimeID: "acme", helloAgent: "acme", launcherAgent: "claude", cap: true},
		{name: "agy launcher cannot project through external connection", runtimeID: "acme", helloAgent: "acme", launcherAgent: "agy", cap: true, agySandbox: true},
		{name: "built-in connection cannot project external launcher", runtimeID: "claude", helloAgent: "claude", launcherAgent: "reviewbot", cap: true},
		{name: "empty launcher falls back to hello", runtimeID: "paseo", helloAgent: "acme", cap: true, want: true},
		{name: "empty agents fall back to runtime", runtimeID: "acme", cap: true, want: true},
		{name: "agy supported", runtimeID: "agy", helloAgent: "agy", cap: true, agySandbox: true, want: true},
		{name: "agy unsupported host sandbox", runtimeID: "agy", helloAgent: "agy", cap: true},
		{name: "agy launcher on another runtime rejected", runtimeID: "acme", helloAgent: "acme", launcherAgent: "agy", cap: true, agySandbox: true},
		{name: "external launcher on agy connection rejected", runtimeID: "agy", helloAgent: "agy", launcherAgent: "reviewbot", cap: true, agySandbox: true},
		{name: "built-in claude", runtimeID: "claude", helloAgent: "claude", cap: true},
		{name: "built-in codex", runtimeID: "codex", helloAgent: "codex", cap: true},
		{name: "built-in cursor", runtimeID: "cursor", helloAgent: "cursor", cap: true},
		{name: "daemon excluded", runtimeID: "acme", helloAgent: "acme", daemon: "remote", cap: true},
		{name: "remote excluded", runtimeID: "acme", helloAgent: "acme", remote: true, cap: true},
		{name: "cap missing", runtimeID: "acme", helloAgent: "acme"},
		{name: "engine excluded before agy check", runtimeID: "agy", helloAgent: "agy", engine: true, cap: true, agySandbox: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SupportsEnforcedReadonly(
				tt.runtimeID, tt.helloAgent, tt.launcherAgent, tt.daemon,
				tt.remote, tt.cap, tt.engine, tt.agySandbox,
			)
			if got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsBuiltinEnforcedReadonlyAgent(t *testing.T) {
	for agent, want := range map[string]bool{
		"": true, "claude": true, "codex": true, "cursor": true,
		"agy": false, "reviewbot": false, "pi": false,
	} {
		if got := IsBuiltinEnforcedReadonlyAgent(agent); got != want {
			t.Errorf("IsBuiltinEnforcedReadonlyAgent(%q) = %v, want %v", agent, got, want)
		}
	}
}

func TestReadonlyInteractionNeeded(t *testing.T) {
	tests := []struct {
		name       string
		permission bool
		bound      string
		meta       bool
		session    bool
		assistant  bool
		family     bool
		want       bool
	}{
		{name: "non permission", permission: false, bound: "rt", want: false},
		{name: "sticky binding after family change", permission: true, bound: "rt", family: false, want: true},
		{name: "meta only external", permission: true, meta: true, family: true, want: true},
		{name: "session dispatch external", permission: true, session: true, family: true, want: true},
		{name: "assistant dispatch external", permission: true, assistant: true, family: true, want: true},
		{name: "dispatch on unsupported family", permission: true, session: true, family: false},
		{name: "meta on unsupported family", permission: true, meta: true, family: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ReadonlyInteractionNeeded(tt.permission, tt.bound, tt.meta, tt.session, tt.assistant, tt.family)
			if got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUseOSReadonlySandbox(t *testing.T) {
	tests := []struct {
		name             string
		agent            string
		runtime          string
		bound            string
		persistedSandbox bool
		connSandboxSent  bool
		supported        bool
		want             bool
	}{
		{name: "agy unbound with current sandbox is not enough", agent: "agy", runtime: "agy", connSandboxSent: true, supported: true},
		{name: "agy unbound without current sandbox", agent: "agy", runtime: "agy", supported: true},
		{name: "agy bound with durable and current evidence", agent: "agy", runtime: "agy", bound: "agy", persistedSandbox: true, connSandboxSent: true, supported: true, want: true},
		{name: "agy bound loses current handshake evidence", agent: "agy", runtime: "agy", bound: "agy", persistedSandbox: true, supported: true},
		{name: "agy bound without durable evidence", agent: "agy", runtime: "agy", bound: "agy", connSandboxSent: true, supported: true},
		{name: "agy bound to external runtime", agent: "agy", runtime: "agy", bound: "acme", persistedSandbox: true, connSandboxSent: true, supported: true},
		{name: "rehandshake same external runtime id as agy", agent: "agy", runtime: "acme", bound: "acme", persistedSandbox: false, connSandboxSent: true, supported: true},
		{name: "external runtime bound must not upgrade to agy sandbox", agent: "agy", runtime: "acme", bound: "acme", persistedSandbox: false, connSandboxSent: false, supported: true},
		{name: "agy unsupported", agent: "agy", runtime: "agy", connSandboxSent: true, supported: false},
		{name: "external runtime uses server gate", agent: "acme", runtime: "acme", bound: "acme", persistedSandbox: true, connSandboxSent: true, supported: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := UseOSReadonlySandbox(tt.agent, tt.runtime, tt.bound, tt.persistedSandbox, tt.connSandboxSent, tt.supported); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEnforceRuntimeDispatchReadonly(t *testing.T) {
	tests := []struct {
		name     string
		bound    string
		dispatch bool
		family   bool
		want     bool
	}{
		{name: "bound survives family change", bound: "old", dispatch: false, family: false, want: true},
		{name: "dispatch external", dispatch: true, family: true, want: true},
		{name: "dispatch agy", dispatch: true, family: true, want: true},
		{name: "dispatch built-in", dispatch: true, family: false},
		{name: "plain session", family: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EnforceRuntimeDispatchReadonly(tt.bound, tt.dispatch, tt.family); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEnforceReadonlyRequested(t *testing.T) {
	if EnforceReadonlyRequested(false, false, false) {
		t.Fatal("plain start must not request enforcement")
	}
	if !EnforceReadonlyRequested(true, false, false) ||
		!EnforceReadonlyRequested(false, true, false) ||
		!EnforceReadonlyRequested(false, false, true) {
		t.Fatal("explicit, bound, and dispatch resume must request enforcement")
	}
}

func TestMergeBinding(t *testing.T) {
	var got string
	MergeBinding(&got, "first")
	MergeBinding(&got, "second")
	if got != "first" {
		t.Fatalf("binding = %q, want first", got)
	}
	MergeBinding(nil, "ignored")
}

func TestBindRuntimeID(t *testing.T) {
	var got string
	if !BindRuntimeID(&got, "runtime") || got != "runtime" {
		t.Fatalf("first bind = %q", got)
	}
	if BindRuntimeID(&got, "other") {
		t.Fatal("existing binding must not be replaced")
	}
	if BindRuntimeID(&got, "") {
		t.Fatal("empty runtime ID must not bind")
	}
}

func TestBindReadonlyStart(t *testing.T) {
	dispatch := false
	runtimeID := ""
	launcher := ""
	cwd := ""
	changed := BindReadonlyStart(&dispatch, &runtimeID, &launcher, &cwd,
		"", "fallback-launcher", "/fallback-cwd")
	if !changed || dispatch || runtimeID != "" {
		t.Fatalf("normal start changed readonly state: changed=%v dispatch=%v runtime=%q", changed, dispatch, runtimeID)
	}
	if launcher != "fallback-launcher" || cwd != "/fallback-cwd" {
		t.Fatalf("fallbacks not filled: launcher=%q cwd=%q", launcher, cwd)
	}

	changed = BindReadonlyStart(&dispatch, &runtimeID, &launcher, &cwd,
		"runtime", "other-launcher", "/other-cwd")
	if !changed || !dispatch || runtimeID != "runtime" {
		t.Fatalf("enforced start not bound: changed=%v dispatch=%v runtime=%q", changed, dispatch, runtimeID)
	}
	if launcher != "fallback-launcher" || cwd != "/fallback-cwd" {
		t.Fatalf("existing fallbacks overwritten: launcher=%q cwd=%q", launcher, cwd)
	}
	if BindReadonlyStart(&dispatch, &runtimeID, &launcher, &cwd,
		"other-runtime", "other-launcher", "/other-cwd") {
		t.Fatal("second enforced bind reported a change")
	}
}

func TestReadonlyStartDecision(t *testing.T) {
	tests := []struct {
		name              string
		agent             string
		engine            bool
		requested         bool
		familyEnforced    bool
		resumeBound       bool
		shell             bool
		wrapper           bool
		launcherSupported bool
		wantEnforce       bool
		wantReject        bool
	}{
		{name: "plain start", agent: "acme", requested: false},
		{name: "external supported", agent: "acme", requested: true, familyEnforced: true, launcherSupported: true, wantEnforce: true},
		{name: "external shell rejected", agent: "acme", requested: true, familyEnforced: true, shell: true, wantReject: true},
		{name: "external unsupported launcher rejected", agent: "acme", requested: true, familyEnforced: true, wantReject: true},
		{name: "bound resume survives family change", agent: "claude", requested: true, resumeBound: true, launcherSupported: true, wantEnforce: true},
		{name: "unbound unsupported family", agent: "claude", requested: true},
		{name: "agy supported", agent: "agy", requested: true, launcherSupported: true, wantEnforce: true},
		{name: "engine agy bound resume rejected", agent: "agy", engine: true, requested: true, resumeBound: true, launcherSupported: true, wantReject: true},
		{name: "engine agy unbound request stays outside readonly policy", agent: "agy", engine: true, requested: true},
		{name: "agy shell rejected", agent: "agy", requested: true, shell: true, wantReject: true},
		{name: "agy wrapper rejected", agent: "agy", requested: true, wrapper: true, wantReject: true},
		{name: "agy unsupported launcher rejected", agent: "agy", requested: true, wantReject: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enforce, reject := ReadonlyStartDecision(
				tt.agent, tt.engine, tt.requested, tt.familyEnforced, tt.resumeBound,
				tt.shell, tt.wrapper, tt.launcherSupported,
			)
			if enforce != tt.wantEnforce || reject != tt.wantReject {
				t.Fatalf("got enforce=%v reject=%v, want %v/%v", enforce, reject, tt.wantEnforce, tt.wantReject)
			}
		})
	}
}

func TestResumeRoute(t *testing.T) {
	tests := []struct {
		name       string
		bound      string
		knownOwner bool
		explicit   bool
		dispatch   bool
		family     bool
		want       string
	}{
		{name: "sticky binding", bound: "rt", knownOwner: false, want: "bound"},
		{name: "known external explicit owner", knownOwner: true, explicit: true, family: true, want: "owner"},
		{name: "known external dispatch owner", knownOwner: true, dispatch: true, family: true, want: "owner"},
		{name: "unknown explicit discovery", explicit: true, family: true},
		{name: "known built-in owner", knownOwner: true, explicit: true, family: false},
		{name: "known owner without request", knownOwner: true, family: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResumeRoute(tt.bound, tt.knownOwner, tt.explicit, tt.dispatch, tt.family); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseSessionRowExtrasUsesSeparateIDValidators(t *testing.T) {
	params := json.RawMessage(`{
		"sessions": [
			{
				"session_id": "ext-ro-offline-1",
				"resume_argv": ["ext-agent", "resume", "--session", "ext-ro-offline-1"],
				"transcript": "transcript-uuid",
				"earlier_transcripts": ["ext-ro-offline-1", "transcript-earlier"]
			},
			{
				"session_id": "plain-session",
				"resume_argv": ["agent", "resume", "plain-session"],
				"transcript": "transcript-uuid-2"
			}
		]
	}`)
	validRuntimeID := func(id string) bool {
		return id == "ext-ro-offline-1" || id == "plain-session"
	}
	validTranscriptID := func(id string) bool {
		return id == "transcript-uuid" || id == "transcript-earlier" || id == "transcript-uuid-2"
	}
	resume, transcripts, earlier, _, _, _, _, _, ok := ParseSessionRowExtras(
		params, 2, validRuntimeID, validTranscriptID,
		func([]string) map[string]bool { return map[string]bool{} },
		func(_, transcript string) bool { return transcript != "" },
		func(string, string) bool { return false },
		func(string, string) (string, bool) { return "", false },
		func(held []string) []string { return held },
	)
	if !ok {
		t.Fatal("legacy extras shape was not accepted")
	}
	if got := resume["ext-ro-offline-1"]; len(got) != 4 {
		t.Fatalf("non-UUID runtime resume argv = %#v", got)
	}
	if got := resume["plain-session"]; len(got) != 3 {
		t.Fatalf("ordinary non-UUID resume argv = %#v", got)
	}
	if len(transcripts) != 2 {
		t.Fatalf("transcripts = %#v", transcripts)
	}
	if got := earlier["ext-ro-offline-1"]; len(got) != 1 || got[0] != "transcript-earlier" {
		t.Fatalf("earlier transcripts should use transcript validator, got %#v", got)
	}
}

func TestAggregateReadonlyBindingsSandboxIntersection(t *testing.T) {
	for _, tt := range []struct {
		name    string
		sandbox []bool
		want    bool
	}{
		{name: "false then true stays false", sandbox: []bool{false, true}, want: false},
		{name: "true then false becomes false", sandbox: []bool{true, false}, want: false},
		{name: "true then true stays true", sandbox: []bool{true, true}, want: true},
		{name: "false then false stays false", sandbox: []bool{false, false}, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ids := []string{"parent", "child"}
			runtimes := map[string]string{"parent": "agy", "child": "agy"}
			lookup := func(id string) (string, bool, bool, string, bool) {
				idx := 0
				if id == "child" {
					idx = 1
				}
				return runtimes[id], tt.sandbox[idx], true, "/cwd", true
			}
			gotID, gotSandbox, _, _, conflict := AggregateReadonlyBindings(ids, lookup)
			if conflict {
				t.Fatal("same runtime must not report a conflict")
			}
			if gotID != "agy" {
				t.Fatalf("runtimeID = %q, want agy", gotID)
			}
			if gotSandbox != tt.want {
				t.Fatalf("persistedSandbox = %v, want %v", gotSandbox, tt.want)
			}
		})
	}
}

func TestAggregateReadonlyBindingsDifferentRuntimeConflict(t *testing.T) {
	lookup := func(id string) (string, bool, bool, string, bool) {
		if id == "parent" {
			return "agy", true, true, "", true
		}
		return "acme", false, false, "", true
	}
	_, _, _, _, conflict := AggregateReadonlyBindings([]string{"parent", "child"}, lookup)
	if !conflict {
		t.Fatal("different bound runtimes must report a conflict")
	}
}

func TestAskReadonlyGateNonPermissionInteraction(t *testing.T) {
	for _, pending := range []bool{false, true} {
		gate, readonly, osSandboxed := AskReadonlyGate(
			false, pending, true, "acme", "acme", "acme",
			true, true, true, true, true, true, true,
		)
		if gate || readonly || osSandboxed {
			t.Fatalf("pending=%v got (%v,%v,%v), want all false", pending, gate, readonly, osSandboxed)
		}
	}
}

func TestAskReadonlyGatePendingPermission(t *testing.T) {
	gate, readonly, _ := AskReadonlyGate(
		true, true, false, "acme", "acme", "acme",
		true, true, true, true, false, false, false,
	)
	if !gate || readonly {
		t.Fatalf("got pendingGate=%v readonly=%v, want true/false", gate, readonly)
	}
}

func TestReadonlyLauncherRejectedBuiltinFamily(t *testing.T) {
	tests := []struct {
		name              string
		want              bool
		sticky            bool
		engine            bool
		daemon            bool
		launcherNonEmpty  bool
		launcherKnown     bool
		launcherSupported bool
		permissionMode    string
		capsReadonly      bool
		connAgent         string
		launcherAgent     string
		requestedLauncher string
		boundLauncher     string
		wantReject        bool
	}{
		{name: "builtin claude plan with caps", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: "plan", capsReadonly: true, connAgent: "claude", launcherAgent: "claude"},
		{name: "builtin codex default with caps", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: proto.ModeDefault, capsReadonly: true, connAgent: "codex", launcherAgent: "codex"},
		{name: "builtin empty mode with caps", want: true, launcherNonEmpty: true, launcherKnown: true, capsReadonly: true, connAgent: "claude", launcherAgent: "claude"},
		{name: "builtin bypass rejected", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: proto.ModeBypass, capsReadonly: true, connAgent: "claude", launcherAgent: "claude", wantReject: true},
		{name: "builtin plan without caps rejected", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: "plan", capsReadonly: false, connAgent: "claude", launcherAgent: "claude", wantReject: true},
		{name: "mixed external launcher rejected", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: "plan", capsReadonly: true, connAgent: "claude", launcherAgent: "reviewbot", wantReject: true},
		{name: "unknown launcher rejected", want: true, launcherNonEmpty: true, launcherKnown: false, permissionMode: "plan", capsReadonly: true, connAgent: "claude", wantReject: true},
		{name: "no launcher alias still requires caps", want: true, permissionMode: "plan", capsReadonly: true, connAgent: "claude"},
		{name: "plain start not evaluated", want: false, permissionMode: proto.ModeBypass, capsReadonly: false, connAgent: "claude"},
		{name: "engine without caps rejected", want: true, engine: true, connAgent: "paseo", wantReject: true},
		{name: "engine plan accepted with caps", want: true, engine: true, capsReadonly: true, permissionMode: "plan", connAgent: "paseo"},
		{name: "engine default accepted with caps", want: true, engine: true, capsReadonly: true, permissionMode: proto.ModeDefault, connAgent: "paseo"},
		{name: "engine empty mode accepted with caps", want: true, engine: true, capsReadonly: true, connAgent: "paseo"},
		{name: "engine bypass rejected", want: true, engine: true, capsReadonly: true, permissionMode: proto.ModeBypass, connAgent: "paseo", wantReject: true},
		{name: "engine auto rejected", want: true, engine: true, capsReadonly: true, permissionMode: "auto", connAgent: "paseo", wantReject: true},
		{name: "daemon bypasses gate", want: true, daemon: true, connAgent: "claude"},
		{name: "cursor trusted path with default mode", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: proto.ModeDefault, capsReadonly: true, connAgent: "cursor", launcherAgent: "cursor"},
		{name: "cursor external known launcher rejected", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: proto.ModeBypass, capsReadonly: true, connAgent: "cursor", launcherAgent: "acme-alias", wantReject: true},
		{name: "cursor external alias plan rejected", want: true, launcherNonEmpty: true, launcherKnown: true, permissionMode: "plan", capsReadonly: true, connAgent: "cursor", launcherAgent: "acme-alias", wantReject: true},
		{name: "cursor unknown launcher rejected", want: true, launcherNonEmpty: true, launcherKnown: false, permissionMode: "plan", capsReadonly: true, connAgent: "cursor", wantReject: true},
		{name: "external family supported launcher", want: true, launcherNonEmpty: true, launcherKnown: true, launcherSupported: true, connAgent: "acme", launcherAgent: "acme"},
		{name: "external family unsupported launcher rejected", want: true, launcherNonEmpty: true, launcherKnown: true, launcherSupported: false, connAgent: "acme", launcherAgent: "acme", wantReject: true},
		{name: "sticky binding cannot fall back to builtin protocol", want: true, sticky: true, launcherNonEmpty: true, launcherKnown: true, capsReadonly: true, connAgent: "claude", launcherAgent: "reviewbot", wantReject: true},
		{name: "sticky binding cannot switch to unknown alias", want: true, sticky: true, launcherNonEmpty: true, launcherKnown: false, capsReadonly: true, connAgent: "acme", launcherAgent: "other", wantReject: true},
		{name: "sticky binding still requires launcher support", want: true, sticky: true, launcherNonEmpty: true, launcherKnown: true, launcherSupported: false, connAgent: "acme", launcherAgent: "acme", requestedLauncher: "acme", boundLauncher: "acme", wantReject: true},
		{name: "sticky binding accepts its original launcher", want: true, sticky: true, launcherNonEmpty: true, launcherKnown: true, launcherSupported: true, connAgent: "acme", launcherAgent: "acme", requestedLauncher: "acme", boundLauncher: "acme"},
		{name: "sticky binding rejects another launcher alias", want: true, sticky: true, launcherNonEmpty: true, launcherKnown: true, launcherSupported: true, connAgent: "acme", launcherAgent: "acme", requestedLauncher: "alias", boundLauncher: "acme", wantReject: true},
		{name: "non-sticky builtin family keeps old capability path", want: true, launcherNonEmpty: true, launcherKnown: true, capsReadonly: true, connAgent: "claude", launcherAgent: "claude"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requestedLauncher := tt.requestedLauncher
			if requestedLauncher == "" && tt.launcherNonEmpty {
				requestedLauncher = tt.launcherAgent
			}
			got := ReadonlyLauncherRejected(
				tt.want, tt.sticky, tt.engine, tt.daemon,
				tt.launcherNonEmpty, tt.launcherKnown, tt.launcherSupported,
				tt.permissionMode, tt.capsReadonly, tt.connAgent, tt.launcherAgent,
				requestedLauncher, tt.boundLauncher,
			)
			if got != tt.wantReject {
				t.Fatalf("rejected = %v, want %v", got, tt.wantReject)
			}
		})
	}
}

func TestReadonlyPendingWindowLifecycle(t *testing.T) {
	const (
		knownID  = "ro-known-1"
		finalID  = "ro-final-1"
		windowID = "ro-window-1"
	)
	newState := func() (uint64, map[string]int, map[string]map[uint64]map[string]bool, map[string]bool, map[string]bool, map[string]uint64, map[string]string) {
		return 0, map[string]int{}, map[string]map[uint64]map[string]bool{},
			map[string]bool{}, map[string]bool{}, map[string]uint64{}, map[string]string{}
	}
	t.Run("successful window releases temporary taint", func(t *testing.T) {
		seq, pending, windows, tainted, knownTainted, windowSeq, windowOwner := newState()
		starts := map[string]int{}
		windowSeqID, finish := BeginReadonlyWindowByID(&seq, &starts, "conn-a", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &windowOwner, nil, nil, knownID)
		TaintUnknownReadonlySessionsByWindow(starts["conn-a"], map[string]bool{},
			[]proto.Session{{SessionID: windowID}}, windows, "conn-a", windowSeq, windowOwner, nil, &seq)
		if windowSeq[windowID] == 0 {
			t.Fatal("window taint must record a causal sequence")
		}
		firstSeq := windowSeq[windowID]
		TaintUnknownReadonlySessionsByWindow(starts["conn-a"], map[string]bool{},
			[]proto.Session{{SessionID: windowID}}, windows, "conn-a", windowSeq, windowOwner, nil, &seq)
		if windowSeq[windowID] != firstSeq {
			t.Fatalf("first causal sequence must stay stable, got %d want %d", windowSeq[windowID], firstSeq)
		}
		if !IsReadonlySessionPending(windowID, pending, windows["conn-a"][windowSeqID], tainted, nil) {
			t.Fatal("unknown session must be pending during the window")
		}
		finish(true, finalID)
		if len(windows) != 0 {
			t.Fatalf("window taint survived success: %v", windows)
		}
		if tainted[windowID] || tainted[knownID] || tainted[finalID] {
			t.Fatalf("persistent taint survived success: %v", tainted)
		}
		if _, ok := windowSeq[windowID]; ok {
			t.Fatalf("window sequence survived success: %v", windowSeq)
		}
		if IsReadonlySessionPending(windowID, pending, nil, tainted, nil) {
			t.Fatal("ordinary session must not stay blocked after successful start")
		}
	})

	t.Run("failed window promotes unknown sessions persistently", func(t *testing.T) {
		seq, pending, windows, tainted, knownTainted, windowSeq, windowOwner := newState()
		starts := map[string]int{}
		_, finish := BeginReadonlyWindowByID(&seq, &starts, "conn-a", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &windowOwner, nil, nil, knownID)
		TaintUnknownReadonlySessionsByWindow(starts["conn-a"], map[string]bool{},
			[]proto.Session{{SessionID: windowID}}, windows, "conn-a", windowSeq, windowOwner, nil, &seq)
		finish(false, finalID)
		for _, id := range []string{knownID, finalID, windowID} {
			if !tainted[id] {
				t.Fatalf("id %q missing from persistent taint: %v", id, tainted)
			}
		}
		if windowSeq[windowID] == 0 {
			t.Fatal("failed-window promotion must keep a causal sequence for window ids")
		}
		if !IsReadonlySessionPending(windowID, pending, nil, tainted, nil) {
			t.Fatal("unconfirmed window session must stay blocked after failure")
		}
	})
}

func TestPlainStartTaintDecision(t *testing.T) {
	const id = "sid-1"
	tests := []struct {
		name        string
		tainted     bool
		known       bool
		pending     int
		bound       string
		dispatch    bool
		expectedID  string
		ownerMatch  bool
		inWindow    bool
		seq         uint64
		plainSeq    uint64
		wantBlocked bool
		wantClear   bool
	}{
		{name: "clean", wantBlocked: false, wantClear: false},
		{name: "known failed id never clearable", known: true, seq: 2, plainSeq: 1, wantBlocked: true},
		{name: "readonly prediction blocks", pending: 1, seq: 2, plainSeq: 1, wantBlocked: true},
		{name: "readonly prediction blocks even for expected id", pending: 1, expectedID: id, wantBlocked: true},
		{name: "another prediction for the id blocks", pending: 1, expectedID: "other", wantBlocked: true},
		{name: "own prediction still blocks inside a window", pending: 1, expectedID: id, inWindow: true, ownerMatch: true, seq: 3, plainSeq: 1, wantBlocked: true},
		{name: "runtime binding blocks", bound: "agy", seq: 2, plainSeq: 1, wantBlocked: true},
		{name: "persistent taint before plain start blocks", tainted: true, seq: 1, plainSeq: 5, wantBlocked: true},
		{name: "window taint older than plain start blocks as laundering", inWindow: true, seq: 1, plainSeq: 1, wantBlocked: true},
		{name: "window taint after plain start is clearable", inWindow: true, seq: 3, plainSeq: 1, expectedID: id, ownerMatch: true, wantBlocked: false, wantClear: true},
		{name: "wrong expected id cannot reclaim orphan", inWindow: true, seq: 3, plainSeq: 1, expectedID: "other", ownerMatch: true, wantBlocked: true},
		{name: "other connection cannot reclaim window", inWindow: true, seq: 3, plainSeq: 1, expectedID: id, ownerMatch: false, wantBlocked: true},
		{name: "dispatch mark blocks plain row", dispatch: true, seq: 3, plainSeq: 1, expectedID: id, ownerMatch: true, wantBlocked: true},
		{name: "fork without predicted id cannot reclaim", inWindow: true, seq: 3, plainSeq: 1, ownerMatch: true, wantBlocked: true},
		{name: "older causal sequence cannot reclaim", inWindow: true, seq: 1, plainSeq: 1, expectedID: id, ownerMatch: true, wantBlocked: true},
		{name: "unrecorded window taint fails closed", inWindow: true, seq: 0, plainSeq: 0, expectedID: id, ownerMatch: true, wantBlocked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tainted := map[string]bool{}
			knownTainted := map[string]bool{}
			if tt.tainted {
				tainted[id] = true
			}
			if tt.known {
				knownTainted[id] = true
			}
			windowSeq := map[string]uint64{}
			if tt.seq != 0 {
				windowSeq[id] = tt.seq
			}
			pending := map[string]int{}
			if tt.pending != 0 {
				pending[id] = tt.pending
			}
			blocked, clearable := PlainStartTaintDecision(
				id, tainted, knownTainted, windowSeq, pending, tt.inWindow, tt.bound, tt.dispatch,
				tt.expectedID, tt.ownerMatch, tt.plainSeq,
			)
			if blocked != tt.wantBlocked || clearable != tt.wantClear {
				t.Fatalf("decision = (%v, %v), want (%v, %v)", blocked, clearable, tt.wantBlocked, tt.wantClear)
			}
		})
	}
}

func TestWindowTaintOwnerIsFirstConnection(t *testing.T) {
	seq := uint64(0)
	starts := map[string]int{}
	windows := map[string]map[uint64]map[string]bool{}
	windowSeq := map[string]uint64{}
	owner := map[string]string{}
	pending := map[string]int{}
	tainted, knownTainted := map[string]bool{}, map[string]bool{}
	_, finishA := BeginReadonlyWindowByID(&seq, &starts, "conn-a", &pending, &windows, &tainted, &knownTainted, &windowSeq, &owner, nil, nil)
	_, finishB := BeginReadonlyWindowByID(&seq, &starts, "conn-b", &pending, &windows, &tainted, &knownTainted, &windowSeq, &owner, nil, nil)
	rows := []proto.Session{{SessionID: "orphan"}}
	TaintUnknownReadonlySessionsByWindow(starts["conn-a"], map[string]bool{}, rows, windows, "conn-a", windowSeq, owner, nil, &seq)
	TaintUnknownReadonlySessionsByWindow(starts["conn-b"], map[string]bool{}, rows, windows, "conn-b", windowSeq, owner, nil, &seq)
	if owner["orphan"] != "conn-a" {
		t.Fatalf("owner = %q, want first connection conn-a", owner["orphan"])
	}
	ClearWindowTaint("orphan", map[string]bool{}, windowSeq, windows, owner)
	if _, ok := owner["orphan"]; ok {
		t.Fatal("window owner survived clear")
	}
	finishA(true, "")
	finishB(true, "")
}

func TestDirectModesReadonlyReplyAction(t *testing.T) {
	tests := []struct {
		name         string
		enforceRO    bool
		protectedNow bool
		requested    string
		reply        string
		wantRefuse   bool
		wantClear    bool
	}{
		{name: "writable session ignores reply", enforceRO: false, protectedNow: false, requested: "", reply: proto.ModeBypass},
		{name: "entry enforced effort only with bypass reply refuses", enforceRO: true, requested: "", reply: proto.ModeBypass, wantRefuse: true, wantClear: true},
		{name: "entry enforced explicit mode refuses", enforceRO: true, requested: proto.ModeBypass, reply: proto.ModeBypass, wantRefuse: true, wantClear: true},
		{name: "entry enforced effort only with default reply clears", enforceRO: true, requested: "", reply: proto.ModeDefault, wantClear: true},
		{name: "legacy default gate rejects plan reply", enforceRO: true, reply: proto.ModePlan, wantRefuse: true, wantClear: true},
		{name: "entry enforced empty reply clears", enforceRO: true, requested: "", reply: "", wantClear: true},
		{name: "late binding effort only with bypass reply refuses", enforceRO: false, protectedNow: true, requested: "", reply: proto.ModeBypass, wantRefuse: true, wantClear: true},
		{name: "late binding effort only with default reply clears", enforceRO: false, protectedNow: true, requested: "", reply: proto.ModeDefault, wantClear: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refuse, clear := DirectModesReadonlyReplyAction(tt.enforceRO, tt.protectedNow, tt.requested, tt.reply, proto.ModeDefault)
			if refuse != tt.wantRefuse || clear != tt.wantClear {
				t.Fatalf("action = (%v, %v), want (%v, %v)", refuse, clear, tt.wantRefuse, tt.wantClear)
			}
		})
	}
}

func TestDirectModesReadonlyPrecheckBlocked(t *testing.T) {
	modes := []string{"", proto.ModeDefault, proto.ModePlan, "auto", proto.ModeBypass}
	for _, useGuestPolicy := range []bool{false, true} {
		for _, protected := range []bool{false, true} {
			for _, requestedMode := range modes {
				want := !useGuestPolicy && protected && requestedMode != ""
				name := fmt.Sprintf("guest=%v/protected=%v/mode=%q", useGuestPolicy, protected, requestedMode)
				t.Run(name, func(t *testing.T) {
					if got := DirectModesReadonlyPrecheckBlocked(useGuestPolicy, protected, requestedMode); got != want {
						t.Fatalf("blocked = %v, want %v", got, want)
					}
				})
			}
		}
	}
}

func TestCommitGuardedModeBlocksAfterConcurrentBind(t *testing.T) {
	var mu sync.Mutex
	bound := false
	ack := proto.ModeBypass
	memMode := proto.ModeDefault
	commitCalls, eventSends := 0, 0
	preCheckPassed := make(chan struct{})
	release := make(chan struct{})
	result := make(chan bool, 1)

	go func() {
		// The event path passed its lock-free protection precheck, then paused at the barrier.
		if bound {
			result <- false
			return
		}
		close(preCheckPassed)
		<-release
		committed := CommitGuardedMode(&mu,
			func() bool { return bound },
			func() { ack = "" },
			func() {
				commitCalls++
				memMode = proto.ModeBypass
			})
		if committed {
			eventSends++
		}
		result <- committed
	}()

	<-preCheckPassed
	// The bind path holds the same mutex while it lands the binding and clears the stale ack.
	mu.Lock()
	bound = true
	ack = ""
	mu.Unlock()
	close(release)

	if committed := <-result; committed {
		t.Fatal("commit must be skipped after a concurrent read-only bind")
	}
	if commitCalls != 0 {
		t.Fatalf("commit ran %d times, want 0", commitCalls)
	}
	if ack != "" {
		t.Fatalf("ack must stay cleared, got %q", ack)
	}
	if memMode != proto.ModeDefault {
		t.Fatalf("cached mode must not be overwritten, got %q", memMode)
	}
	if eventSends != 0 {
		t.Fatalf("stale mode event sent %d times, want 0", eventSends)
	}
}

func TestWindowTaintExcludesPreExistingOwnersOnReappear(t *testing.T) {
	const (
		existingID = "ro-existing-reappear"
		predicted  = "ro-predicted"
		unknownID  = "ro-unknown-new"
	)
	seq := uint64(0)
	starts := map[string]int{}
	pending := map[string]int{}
	windows := map[string]map[uint64]map[string]bool{}
	tainted, knownTainted := map[string]bool{}, map[string]bool{}
	windowSeq := map[string]uint64{}
	windowOwner := map[string]string{}
	windowOwners := map[string]map[uint64]map[string]bool{}
	// At window open the registry owner snapshot already contains the unrelated session and the predicted id.
	existingOwners := map[string]bool{existingID: true, predicted: true}

	_, finish := BeginReadonlyWindowByID(&seq, &starts, "conn-a", &pending, &windows,
		&tainted, &knownTainted, &windowSeq, &windowOwner, &windowOwners, existingOwners, predicted)

	if got := windowOwners["conn-a"]; got == nil || got[1] == nil || !got[1][existingID] {
		t.Fatalf("pre-existing owner snapshot missing: %#v", windowOwners)
	}
	if windowOwners["conn-a"][1][predicted] {
		t.Fatalf("predicted id must not be recorded as a pre-existing owner: %#v", windowOwners)
	}

	// Push 1 drops the session: the previous snapshot still contains it, so it is ignored and then removed.
	TaintUnknownReadonlySessionsByWindow(starts["conn-a"], map[string]bool{existingID: true},
		nil, windows, "conn-a", windowSeq, windowOwner, windowOwners, &seq)
	// Push 2 re-reports it next to the predicted and a genuinely unknown session.
	TaintUnknownReadonlySessionsByWindow(starts["conn-a"], map[string]bool{},
		[]proto.Session{{SessionID: existingID}, {SessionID: predicted}, {SessionID: unknownID}},
		windows, "conn-a", windowSeq, windowOwner, windowOwners, &seq)

	if WindowContains(windows, existingID) {
		t.Fatalf("pre-existing reappearing session must not enter the window bucket: %v", windows)
	}
	if _, ok := windowOwner[existingID]; ok {
		t.Fatalf("pre-existing reappearing session must not record a window owner: %v", windowOwner)
	}
	if windowSeq[existingID] != 0 {
		t.Fatalf("pre-existing reappearing session must not record a window seq: %v", windowSeq)
	}
	for _, id := range []string{predicted, unknownID} {
		if !WindowContains(windows, id) {
			t.Fatalf("id %q must stay window-tainted: %v", id, windows)
		}
		if windowOwner[id] != "conn-a" || windowSeq[id] == 0 {
			t.Fatalf("id %q must record owner and seq, got owner=%q seq=%d", id, windowOwner[id], windowSeq[id])
		}
	}

	finish(false, "")

	if tainted[existingID] || knownTainted[existingID] {
		t.Fatalf("pre-existing session must not be promoted to persistent taint: %v %v", tainted, knownTainted)
	}
	for _, id := range []string{predicted, unknownID} {
		if !tainted[id] {
			t.Fatalf("id %q must be promoted to persistent taint after failed window: %v", id, tainted)
		}
	}
	if !knownTainted[predicted] || knownTainted[unknownID] {
		t.Fatalf("only predicted ids join known taint: %v", knownTainted)
	}
	if len(windowOwners) != 0 {
		t.Fatalf("window owner metadata must be cleaned after finish: %#v", windowOwners)
	}
}

func TestReadonlyAcceptBlockedConcurrentWindows(t *testing.T) {
	newState := func() (uint64, map[string]int, map[string]map[uint64]map[string]bool, map[string]bool, map[string]bool, map[string]uint64, map[string]string) {
		return 0, map[string]int{}, map[string]map[uint64]map[string]bool{},
			map[string]bool{}, map[string]bool{}, map[string]uint64{}, map[string]string{}
	}
	push := func(starts map[string]int, windows map[string]map[uint64]map[string]bool, seq *uint64,
		windowSeq map[string]uint64, owner map[string]string, conn, id string,
	) {
		TaintUnknownReadonlySessionsByWindow(starts[conn], map[string]bool{},
			[]proto.Session{{SessionID: id}}, windows, conn, windowSeq, owner, nil, seq)
	}

	t.Run("same connection windows share accepted row until owner succeeds", func(t *testing.T) {
		seq, pending, windows, tainted, knownTainted, windowSeq, owner := newState()
		starts := map[string]int{}
		w1, finish1 := BeginReadonlyWindowByID(&seq, &starts, "conn", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &owner, nil, nil)
		_, finish2 := BeginReadonlyWindowByID(&seq, &starts, "conn", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &owner, nil, nil)
		push(starts, windows, &seq, windowSeq, owner, "conn", "S1")

		if ReadonlyAcceptBlocked("S1", nil, w1, 0, pending, windows, "conn",
			tainted, knownTainted, nil) {
			t.Fatal("row in w1 bucket was rejected by w1")
		}
		finish1(true, "S1")
		finish2(false, "")
		if tainted["S1"] {
			t.Fatalf("successful w1 promoted shared row into taint: %v", tainted)
		}
	})

	t.Run("row from earlier window blocks a later window", func(t *testing.T) {
		seq, pending, windows, tainted, knownTainted, windowSeq, owner := newState()
		starts := map[string]int{}
		w1, _ := BeginReadonlyWindowByID(&seq, &starts, "conn", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &owner, nil, nil)
		push(starts, windows, &seq, windowSeq, owner, "conn", "S0")
		w2, _ := BeginReadonlyWindowByID(&seq, &starts, "conn", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &owner, nil, nil)

		if ReadonlyAcceptBlocked("S0", nil, w1, 0, pending, windows, "conn",
			tainted, knownTainted, nil) {
			t.Fatal("earlier window should accept its own row")
		}
		if !ReadonlyAcceptBlocked("S0", nil, w2, 0, pending, windows, "conn",
			tainted, knownTainted, nil) {
			t.Fatal("later window accepted a row owned by an earlier bucket")
		}
	})

	t.Run("failed first window blocks concurrent second window", func(t *testing.T) {
		seq, pending, windows, tainted, knownTainted, windowSeq, owner := newState()
		starts := map[string]int{}
		_, finish1 := BeginReadonlyWindowByID(&seq, &starts, "conn", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &owner, nil, nil)
		w2, _ := BeginReadonlyWindowByID(&seq, &starts, "conn", &pending, &windows,
			&tainted, &knownTainted, &windowSeq, &owner, nil, nil)
		push(starts, windows, &seq, windowSeq, owner, "conn", "S1")

		finish1(false, "S1")
		if !ReadonlyAcceptBlocked("S1", nil, w2, 0, pending, windows, "conn",
			tainted, knownTainted, nil) {
			t.Fatal("failed window did not permanently taint the shared row")
		}
	})
}

func TestFinishReadonlyPendingByIDCleansFinalIDMetadata(t *testing.T) {
	const (
		conn    = "conn-a"
		knownID = "ro-known-final-meta"
		finalID = "ro-final-meta"
	)
	seq := uint64(0)
	starts := map[string]int{}
	windows := map[string]map[uint64]map[string]bool{}
	windowSeq := map[string]uint64{}
	windowOwner := map[string]string{}
	pending := map[string]int{}
	tainted, knownTainted := map[string]bool{}, map[string]bool{}

	_, finish := BeginReadonlyWindowByID(&seq, &starts, conn, &pending, &windows,
		&tainted, &knownTainted, &windowSeq, &windowOwner, nil, nil, knownID)
	TaintUnknownReadonlySessionsByWindow(starts[conn], map[string]bool{},
		[]proto.Session{{SessionID: finalID}}, windows, conn, windowSeq, windowOwner, nil, &seq)

	if windowSeq[finalID] == 0 {
		t.Fatal("precondition: finalID must have windowSeq metadata")
	}
	if owner := windowOwner[finalID]; owner != conn {
		t.Fatalf("precondition: windowOwner[%s] = %q, want %q", finalID, owner, conn)
	}

	finish(true, finalID)

	if _, hasSeq := windowSeq[finalID]; hasSeq {
		t.Fatalf("windowSeq metadata for finalID survived success: %v", windowSeq)
	}
	if _, hasOwner := windowOwner[finalID]; hasOwner {
		t.Fatalf("windowOwner metadata for finalID survived success: %v", windowOwner)
	}
	if tainted[finalID] || knownTainted[finalID] {
		t.Fatalf("accepted finalID must not be persistently tainted: %v %v", tainted, knownTainted)
	}
}

func TestAssistantROLauncherDecision(t *testing.T) {
	supportAll := func() bool { return true }
	supportOnly := func(want string) func(string) bool {
		return func(name string) bool { return name == want }
	}
	tests := []struct {
		name        string
		isAgy       bool
		helloMain   string
		requested   string
		supportsAny func() bool
		support     func(string) bool
		wantName    string
		wantOK      bool
	}{
		{
			name:  "non-agy explicit alias from another family rejected",
			isAgy: false, helloMain: "reviewbot", requested: "ext-alias",
			supportsAny: supportAll, support: func(string) bool { return true },
			wantName: "", wantOK: false,
		},
		{
			name:  "non-agy empty requested falls back to hello main",
			isAgy: false, helloMain: "reviewbot", requested: "",
			supportsAny: supportAll, support: supportOnly("reviewbot"),
			wantName: "reviewbot", wantOK: true,
		},
		{
			name:  "non-agy matching main accepted",
			isAgy: false, helloMain: "reviewbot", requested: "reviewbot",
			supportsAny: supportAll, support: supportOnly("reviewbot"),
			wantName: "reviewbot", wantOK: true,
		},
		{
			name:  "non-agy unknown effective launcher unsupported",
			isAgy: false, helloMain: "reviewbot", requested: "",
			supportsAny: supportAll, support: func(string) bool { return false },
			wantName: "reviewbot", wantOK: false,
		},
		{
			name:  "agy keeps the requested launcher",
			isAgy: true, helloMain: "agy", requested: "my-agy",
			supportsAny: supportAll, support: supportOnly("my-agy"),
			wantName: "my-agy", wantOK: true,
		},
		{
			name:  "agy unsupported requested launcher rejected",
			isAgy: true, helloMain: "agy", requested: "rogue",
			supportsAny: supportAll, support: func(string) bool { return false },
			wantName: "rogue", wantOK: false,
		},
		{
			name:  "both empty asks supportsAny",
			isAgy: false, helloMain: "", requested: "",
			supportsAny: func() bool { return true }, support: func(string) bool { return false },
			wantName: "", wantOK: true,
		},
		{
			name:  "both empty with no support rejected",
			isAgy: false, helloMain: "", requested: "",
			supportsAny: func() bool { return false }, support: func(string) bool { return true },
			wantName: "", wantOK: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotName, gotOK := AssistantROLauncherDecision(
				tt.isAgy, tt.helloMain, tt.requested, tt.supportsAny, tt.support,
			)
			if gotName != tt.wantName || gotOK != tt.wantOK {
				t.Fatalf("decision = (%q, %v), want (%q, %v)", gotName, gotOK, tt.wantName, tt.wantOK)
			}
		})
	}
}

func TestForkCandidateIDs(t *testing.T) {
	valid := func(id string) bool {
		return id != "bad-id"
	}
	tests := []struct {
		name      string
		source    string
		outer     string
		row       *proto.Session
		excluded  func(string) bool
		wantOuter string
		wantInner string
	}{
		{
			name:      "two distinct ids",
			source:    "source",
			outer:     "fork-outer",
			row:       &proto.Session{SessionID: "fork-inner"},
			wantOuter: "fork-outer",
			wantInner: "fork-inner",
		},
		{
			name:      "outer equals source is dropped",
			source:    "source",
			outer:     "source",
			row:       &proto.Session{SessionID: "fork-inner"},
			wantOuter: "",
			wantInner: "fork-inner",
		},
		{
			name:      "nil row yields only outer",
			source:    "source",
			outer:     "fork-outer",
			row:       nil,
			wantOuter: "fork-outer",
			wantInner: "",
		},
		{
			name:      "inner equals outer is deduped",
			source:    "source",
			outer:     "fork-outer",
			row:       &proto.Session{SessionID: "fork-outer"},
			wantOuter: "fork-outer",
			wantInner: "",
		},
		{
			name:      "inner equals source is dropped",
			source:    "source",
			outer:     "fork-outer",
			row:       &proto.Session{SessionID: "source"},
			wantOuter: "fork-outer",
			wantInner: "",
		},
		{
			name:      "empty and invalid ids are dropped",
			source:    "source",
			outer:     "bad-id",
			row:       &proto.Session{SessionID: ""},
			wantOuter: "",
			wantInner: "",
		},
		{
			name:      "excluded outer and inner are dropped",
			source:    "source",
			outer:     "unrelated-outer",
			row:       &proto.Session{SessionID: "unrelated-inner"},
			excluded:  func(id string) bool { return id == "unrelated-outer" || id == "unrelated-inner" },
			wantOuter: "",
			wantInner: "",
		},
		{
			name:      "excluded outer keeps a new inner",
			source:    "source",
			outer:     "unrelated-outer",
			row:       &proto.Session{SessionID: "new-inner"},
			excluded:  func(id string) bool { return id == "unrelated-outer" },
			wantOuter: "",
			wantInner: "new-inner",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			outer, inner := ForkCandidateIDs(tc.source, tc.outer, tc.row, valid, tc.excluded)
			if outer != tc.wantOuter || inner != tc.wantInner {
				t.Fatalf("ForkCandidateIDs() = (%q, %q), want (%q, %q)",
					outer, inner, tc.wantOuter, tc.wantInner)
			}
		})
	}
}

func TestReadonlyWriteMode(t *testing.T) {
	tests := []struct {
		name     string
		dispatch bool
		enforced bool
		mode     string
		want     string
	}{
		{name: "not bound keeps mode", mode: proto.ModeBypass, want: proto.ModeBypass},
		{name: "dispatch default allowed", dispatch: true, mode: proto.ModeDefault, want: proto.ModeDefault},
		{name: "enforced plan allowed", enforced: true, mode: proto.ModePlan, want: proto.ModePlan},
		{name: "dispatch bypass dropped", dispatch: true, mode: proto.ModeBypass, want: ""},
		{name: "enforced accept edits dropped", enforced: true, mode: "acceptEdits", want: ""},
		{name: "empty stays empty", dispatch: true, mode: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadonlyWriteMode(tc.dispatch, tc.enforced, tc.mode); got != tc.want {
				t.Fatalf("ReadonlyWriteMode(%q) = %q, want %q", tc.mode, got, tc.want)
			}
		})
	}
}

func TestForkExcludedID(t *testing.T) {
	owned := map[string]bool{"before": true}
	otherOwners := map[string]bool{"other-conn": true}
	otherOwner := func(id string) bool { return otherOwners[id] }
	known := func(id string) bool { return id == "persisted" }
	excluded := ForkExcludedID(owned, otherOwner, known)
	for _, id := range []string{"before", "other-conn", "persisted"} {
		if !excluded(id) {
			t.Fatalf("excluded(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"new-outer", "new-inner", ""} {
		if excluded(id) {
			t.Fatalf("excluded(%q) = true, want false", id)
		}
	}
	if ForkExcludedID(nil, nil, nil)("anything") {
		t.Fatal("nil predicates must exclude nothing")
	}

	// A typed-nil pointer owner must not read as another connection: the caller compares the concrete pointer
	// before wrapping it, so the bool predicate stays nil-safe.
	type conn struct{ id string }
	self := &conn{id: "self"}
	var absent *conn
	owners := map[string]*conn{"typed-nil": absent, "self-conn": self}
	liveOwner := func(id string) bool {
		owner := owners[id]
		return owner != nil && owner != self
	}
	excludedOwners := ForkExcludedID(nil, liveOwner, nil)
	for _, id := range []string{"typed-nil", "self-conn", "new-id"} {
		if excludedOwners(id) {
			t.Fatalf("excludedOwners(%q) = true, want false", id)
		}
	}
}

func TestStartTaintCandidateID(t *testing.T) {
	valid := func(id string) bool { return id != "bad-id" }
	excluded := func(id string) bool { return id == "owned-before" || id == "other-conn" || id == "persisted" }
	tests := []struct {
		name      string
		id        string
		predicted []string
		validID   func(string) bool
		excluded  func(string) bool
		want      string
	}{
		{name: "predicted id kept even when excluded", id: "owned-before", predicted: []string{"owned-before"}, validID: valid, excluded: excluded, want: "owned-before"},
		{name: "unexpected owned id excluded", id: "owned-before", validID: valid, excluded: excluded, want: ""},
		{name: "unexpected other-connection id excluded", id: "other-conn", validID: valid, excluded: excluded, want: ""},
		{name: "unexpected persisted id excluded", id: "persisted", validID: valid, excluded: excluded, want: ""},
		{name: "fresh id kept", id: "brand-new", validID: valid, excluded: excluded, want: "brand-new"},
		{name: "empty id dropped", id: "", validID: valid, excluded: excluded, want: ""},
		{name: "invalid id dropped", id: "bad-id", validID: valid, excluded: excluded, want: ""},
		{name: "nil valid predicate skips validation", id: "anything", validID: nil, excluded: nil, want: "anything"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StartTaintCandidateID(tc.id, tc.predicted, tc.validID, tc.excluded); got != tc.want {
				t.Fatalf("StartTaintCandidateID(%q, %v) = %q, want %q", tc.id, tc.predicted, got, tc.want)
			}
		})
	}
}

func TestBeginReadonlyWindowFailureTaintsAllFinalIDs(t *testing.T) {
	var seq uint64
	starts := map[string]int{}
	pending := map[string]int{}
	windows := map[string]map[uint64]map[string]bool{}
	tainted := map[string]bool{}
	knownTainted := map[string]bool{}
	windowSeq := map[string]uint64{}
	windowOwner := map[string]string{}

	_, finish := BeginReadonlyWindowByID(&seq, &starts, "rt-1", &pending, &windows,
		&tainted, &knownTainted, &windowSeq, &windowOwner, nil, nil, "known-id")
	finish(false, "final-a", "final-b", "")

	for _, id := range []string{"known-id", "final-a", "final-b"} {
		if !tainted[id] {
			t.Errorf("tainted missing %q: %#v", id, tainted)
		}
		if !knownTainted[id] {
			t.Errorf("knownTainted missing %q: %#v", id, knownTainted)
		}
	}
	if len(pending) != 0 {
		t.Errorf("pending should be released after failure, got %#v", pending)
	}
	if _, ok := windows["rt-1"]; ok {
		t.Errorf("window bucket should be removed after failure: %#v", windows)
	}
}

func TestReadonlySinkHelpers(t *testing.T) {
	t.Run("closed sessions", func(t *testing.T) {
		list := []proto.Session{
			{SessionID: "idle", Status: proto.StatusIdle},
			{SessionID: "done", Status: proto.StatusDone},
			{SessionID: "archived", Status: proto.StatusDone, Archived: true},
			{SessionID: "starting", Starting: true, Status: proto.StatusIdle},
			{SessionID: "working", Status: proto.StatusWorking},
			{SessionID: "blocked", Status: proto.StatusBlocked},
			{SessionID: "offline", Status: proto.StatusOffline},
			{SessionID: "unmarked", Status: proto.StatusIdle},
		}
		closed := map[string]bool{"idle": true, "done": true, "archived": true, "starting": true, "working": true, "blocked": true, "offline": true}
		keep, stale := ClosedSessionsToKeep(list, closed)
		if !reflect.DeepEqual(keep, map[string]bool{"idle": true, "done": true}) {
			t.Fatalf("keep = %#v", keep)
		}
		if !reflect.DeepEqual(stale, []string{"starting", "working", "blocked"}) {
			t.Fatalf("stale = %#v", stale)
		}
	})

	t.Run("session modes params", func(t *testing.T) {
		params := BuildSessionModesParams("sid", "default", "model", "high", true, &proto.OrchestratorConfig{Planner: " planner ", Executor: "exec"})
		want := map[string]any{
			"session_id":          "sid",
			"permission_mode":     "default",
			"effort":              "high",
			"model":               "model",
			"cancel_queued_model": true,
			"orchestrator":        &proto.OrchestratorConfig{Planner: "planner", Executor: "exec"},
		}
		if !reflect.DeepEqual(params, want) {
			t.Fatalf("params = %#v, want %#v", params, want)
		}
		empty := BuildSessionModesParams("sid", "", "", "", false, &proto.OrchestratorConfig{Planner: " "})
		if _, ok := empty["orchestrator"]; ok {
			t.Fatalf("empty orchestrator was included: %#v", empty)
		}
	})

	t.Run("cursor patch", func(t *testing.T) {
		model, effort, changed := CursorModelEffortPatch("old-model", "low", "new-model", "")
		if !changed || model != "new-model" || effort != "" {
			t.Fatalf("model-only patch = %q,%q,%v", model, effort, changed)
		}
		model, effort, changed = CursorModelEffortPatch("old-model", "low", "", "high")
		if !changed || model != "old-model" || effort != "high" {
			t.Fatalf("effort-only patch = %q,%q,%v", model, effort, changed)
		}
		if _, _, changed = CursorModelEffortPatch("old-model", "low", "", ""); changed {
			t.Fatal("empty report should not change the row")
		}
	})

	t.Run("replay route", func(t *testing.T) {
		expected, target := ReadonlyReplayExpectedRuntime("rt-bound", false, false, false, func() string { return "ignored" })
		if expected != "rt-bound" || !target {
			t.Fatalf("bound route = %q,%v", expected, target)
		}
		if expected, target = ReadonlyReplayExpectedRuntime("", false, true, true, func() string { return "ignored" }); target {
			t.Fatalf("dispatch without binding should not require a target: %q,%v", expected, target)
		}
		called := false
		expected, target = ReadonlyReplayExpectedRuntime("", true, true, true, func() string {
			called = true
			return "rt-owner"
		})
		if !target || expected != "rt-owner" || !called {
			t.Fatalf("owner route = %q,%v,called=%v", expected, target, called)
		}
		if !ReplayRouteAllowed("rt-owner", "rt-owner", true) || ReplayRouteAllowed("rt-owner", "rt-other", true) || ReplayRouteAllowed("rt-owner", "rt-owner", false) {
			t.Fatal("target/owner match decision failed")
		}
	})

	t.Run("agy start mode", func(t *testing.T) {
		mode, degraded, tracked := AgyStartModeDecision(true, "auto", proto.ModeBypass)
		if mode != proto.ModeDefault || !degraded || !tracked {
			t.Fatalf("enforced start = %q,%v,%v", mode, degraded, tracked)
		}
		mode, degraded, tracked = AgyStartModeDecision(false, proto.ModeBypass, proto.ModeBypass)
		if mode != proto.ModeBypass || degraded || !tracked {
			t.Fatalf("bypass start = %q,%v,%v", mode, degraded, tracked)
		}
		if mode, degraded, tracked = AgyStartModeDecision(false, "", ""); mode != "" || degraded || tracked {
			t.Fatalf("empty start = %q,%v,%v", mode, degraded, tracked)
		}
	})

	t.Run("clear writable mode", func(t *testing.T) {
		if got := ClearWritableMode(proto.ModeBypass); got != proto.ModeDefault {
			t.Fatalf("bypass = %q", got)
		}
		if got := ClearWritableMode(proto.ModePlan); got != proto.ModePlan {
			t.Fatalf("plan = %q", got)
		}
		if got := ClearWritableMode(proto.ModeDefault); got != proto.ModeDefault {
			t.Fatalf("default = %q", got)
		}
	})

	t.Run("mode write blocked", func(t *testing.T) {
		if !ModeWriteBlocked(proto.ModeBypass, false) || !ModeWriteBlocked(proto.ModeDefault, true) {
			t.Fatal("non-default mode or a modes call with a mode should block writes")
		}
		if ModeWriteBlocked(proto.ModeDefault, false) || ModeWriteBlocked("", true) || ModeWriteBlocked("", false) {
			t.Fatal("default/empty effort-only mode should be allowed")
		}
	})

	t.Run("mode lock release", func(t *testing.T) {
		var mu sync.Mutex
		release := AcquireModeLock(&mu, true)
		if mu.TryLock() {
			t.Fatal("lock should be held")
		}
		release()
		release()
		if !mu.TryLock() {
			t.Fatal("release should unlock the mutex")
		}
		mu.Unlock()
		release = AcquireModeLock(&mu, false)
		release()
		if !mu.TryLock() {
			t.Fatal("disabled lock should not be acquired")
		}
		mu.Unlock()
	})
}

func TestParseGateBashCommand(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		truncated bool
		want      string
		ok        bool
	}{
		{name: "valid", input: `{"command":"ls -la"}`, want: "ls -la", ok: true},
		{name: "whitespace", input: `{"command":"  "}`, ok: false},
		{name: "bad json", input: `{`, ok: false},
		{name: "truncated", input: `{"command":"long"}`, truncated: true, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, ok := ParseGateBashCommand(json.RawMessage(tc.input), func(string) bool { return tc.truncated })
			if ok != tc.ok || cmd != tc.want {
				t.Fatalf("got (%q, %v), want (%q, %v)", cmd, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestIsTruncatedCommandNote(t *testing.T) {
	if !IsTruncatedCommandNote("echo hi\n…（已截断，共 123 字节）") {
		t.Fatal("truncation suffix should match")
	}
	if IsTruncatedCommandNote("echo hi") {
		t.Fatal("plain command must not match")
	}
}

func TestGateInteractionCopiesClearKeys(t *testing.T) {
	ix := proto.Interaction{
		ID: "ix1", SessionID: "old", Agent: "claude", AgentLabel: "Claude", ToolName: "WebFetch",
		AlwaysKeys: []string{"Read"}, AlwaysLabel: "Read always",
	}
	gate := GateSessionInteraction(ix, "sess")
	if gate.SessionID != "sess" || len(gate.AlwaysKeys) != 0 || gate.AlwaysLabel != "" {
		t.Fatalf("unexpected gate interaction: %#v", gate)
	}
	if len(ix.AlwaysKeys) != 1 || ix.SessionID != "old" {
		t.Fatalf("original interaction mutated: %#v", ix)
	}
	bash := BashGateInteraction(ix, "sess")
	if bash.ToolName != "Bash" || bash.Agent != "" || bash.AgentLabel != "" || bash.SessionID != "sess" {
		t.Fatalf("unexpected bash gate interaction: %#v", bash)
	}
}

func TestGateCommandHelpers(t *testing.T) {
	if got := GateCommandCwd("/work", "/home"); got != "/work" {
		t.Fatalf("exec cwd should win, got %q", got)
	}
	if got := GateInSpace("", false, proto.Session{}); got {
		t.Fatal("row-less session without space should not be in space")
	}
	if !GateInSpace("", true, proto.Session{Space: "space-1"}) {
		t.Fatal("row carrying a space should count as in space")
	}
	if GateEditableText(false, "orig") != "" || GateEditableText(true, "orig") != "orig" {
		t.Fatal("editable text mapping wrong")
	}
	card := proto.LarkLetThrough{}
	if got := LarkCardWithInteractionID(card, "ix1"); got.InteractionID != "ix1" {
		t.Fatalf("interaction id should be filled, got %#v", got)
	}
	card.InteractionID = "existing"
	if got := LarkCardWithInteractionID(card, "ix1"); got.InteractionID != "existing" {
		t.Fatal("existing interaction id must be preserved")
	}
	if RowPermissionMode(false, proto.Session{PermissionMode: proto.ModeBypass}) != "" {
		t.Fatal("missing row must report empty mode")
	}
	if RowPermissionMode(true, proto.Session{PermissionMode: proto.ModeBypass}) != proto.ModeBypass {
		t.Fatal("row mode should be returned")
	}
}

func TestCommandGateDenyResolution(t *testing.T) {
	r := CommandGateDenyResolution(true, false, false, "ap", "rule", "pending", "", "write_boundary")
	if !r.Dismiss || !r.Pending || r.ApprovalID != "ap" || r.Message != "pending" {
		t.Fatalf("pending resolution wrong: %#v", r)
	}
	r = CommandGateDenyResolution(false, true, false, "ap", "rule", "denied", "", "write_boundary")
	if !r.Dismiss || r.Reason != "rule" {
		t.Fatalf("dismiss resolution wrong: %#v", r)
	}
	r = CommandGateDenyResolution(false, false, true, "ap", "", "", "note", "write_boundary")
	if r.Allow == nil || *r.Allow || r.Message != "note" {
		t.Fatalf("user-denied resolution wrong: %#v", r)
	}
	r = CommandGateDenyResolution(false, false, false, "", "write_boundary", "blocked", "", "write_boundary")
	if r.Reason != "write_boundary" {
		t.Fatalf("boundary reason should be preserved, got %q", r.Reason)
	}
	r = CommandGateDenyResolution(false, false, false, "", "gate", "blocked", "", "write_boundary")
	if r.Reason != "gate_rule" {
		t.Fatalf("other rule reason should map to gate_rule, got %q", r.Reason)
	}
}

func TestCommandGateOutcomeResolution(t *testing.T) {
	t.Run("continuation mismatch dismisses", func(t *testing.T) {
		r, handled := CommandGateOutcomeResolution("allow", "c1", "c2", "ok", proto.LarkLetThrough{}, "ix1",
			false, false, false, "", "", "", "orig", false, true, "write_boundary", "", "", false, "", nil)
		if !handled || !r.Dismiss {
			t.Fatalf("got %#v handled=%v", r, handled)
		}
	})

	t.Run("guest native card is not owned", func(t *testing.T) {
		r, handled := CommandGateOutcomeResolution("allow", "", "", "ok", proto.LarkLetThrough{Kind: "native"}, "ix1",
			false, false, false, "", "", "", "orig", false, true, "write_boundary", "", "", false, "", nil)
		if handled {
			t.Fatalf("guest non-through card must continue ordinary flow, got %#v", r)
		}
	})

	t.Run("edited allow applies edit and allows", func(t *testing.T) {
		var editedCard proto.LarkLetThrough
		var editedText string
		apply := func(card proto.LarkLetThrough, text string) error {
			editedCard, editedText = card, text
			return nil
		}
		r, handled := CommandGateOutcomeResolution("allow", "", "ap", "ok", proto.LarkLetThrough{Kind: proto.LarkThroughCard}, "ix1",
			false, false, false, "", "", "new", "orig", true, true, "write_boundary", "", "", false, "", apply)
		if !handled || r.Allow == nil || !*r.Allow || r.ApprovalID != "ap" {
			t.Fatalf("allow resolution wrong: %#v handled=%v", r, handled)
		}
		if editedCard.InteractionID != "ix1" || editedText != "new" {
			t.Fatalf("edit callback got card=%#v text=%q", editedCard, editedText)
		}
	})

	t.Run("edit failure denies", func(t *testing.T) {
		apply := func(proto.LarkLetThrough, string) error { return errors.New("boom") }
		r, handled := CommandGateOutcomeResolution("allow", "", "", "", proto.LarkLetThrough{Kind: proto.LarkThroughCard}, "ix1",
			false, false, false, "", "", "new", "orig", true, true, "write_boundary", "", "", false, "", apply)
		if !handled || r.Allow == nil || *r.Allow || r.Message != "boom" || r.Reason != "gate_rule" {
			t.Fatalf("edit failure resolution wrong: %#v", r)
		}
	})

	t.Run("deny pending", func(t *testing.T) {
		r, handled := CommandGateOutcomeResolution("deny", "", "", "", proto.LarkLetThrough{}, "ix1",
			true, false, false, "rule", "msg", "", "", false, false, "write_boundary", "", "", false, "", nil)
		if !handled || !r.Dismiss || !r.Pending {
			t.Fatalf("deny resolution wrong: %#v", r)
		}
	})

	t.Run("bypass auto allow", func(t *testing.T) {
		r, handled := CommandGateOutcomeResolution("ask", "", "", "", proto.LarkLetThrough{}, "ix1",
			false, false, false, "", "", "", "", true, false, "write_boundary",
			proto.ModeBypass, "", false, "", nil)
		if !handled || r.Allow == nil || !*r.Allow {
			t.Fatalf("bypass should auto-allow: %#v handled=%v", r, handled)
		}
	})

	t.Run("no rule continues ordinary flow", func(t *testing.T) {
		r, handled := CommandGateOutcomeResolution("ask", "", "", "", proto.LarkLetThrough{}, "ix1",
			false, false, false, "", "", "", "", false, false, "write_boundary",
			"", "", false, "", nil)
		if handled {
			t.Fatalf("unmatched outcome must not be handled: %#v", r)
		}
	})
}

func TestSupportsNegotiatedEnforcedReadonly(t *testing.T) {
	tests := []struct {
		name            string
		rt, agent, la   string
		sandboxOK       bool
		checkNegotiated bool
		sentRO, sentSB  bool
		want            bool
	}{
		{"agy before hello check uses capability", "agy", "agy", "agy", true, false, false, false, true},
		{"agy negotiated without enforce_readonly refused", "agy", "agy", "agy", true, true, false, false, false},
		{"agy negotiated without sandbox refused", "agy", "agy", "agy", true, true, true, false, false},
		{"agy negotiated with enforce_readonly and sandbox accepted", "agy", "agy", "agy", true, true, true, true, true},
		{"external negotiated without enforce_readonly refused", "ext-ro", "reviewbot", "reviewbot", false, true, false, false, false},
		{"external negotiated with enforce_readonly accepted", "ext-ro", "reviewbot", "reviewbot", false, true, true, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SupportsNegotiatedEnforcedReadonly(tc.rt, tc.agent, tc.la, "", false, true, false, tc.sandboxOK, tc.checkNegotiated, tc.sentRO, tc.sentSB)
			if got != tc.want {
				t.Fatalf("SupportsNegotiatedEnforcedReadonly() = %v, want %v", got, tc.want)
			}
		})
	}
}
