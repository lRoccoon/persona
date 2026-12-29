package claude

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/proto"
)

// placeholder is the evidence of a session with no transcript yet.
func placeholder(id, entrypoint, kind string, spare bool, parked string, started time.Time) BgProc {
	return NewBgProc(0, id, entrypoint, "/w", "Starting session", "", kind, "busy", 0, parked, "", spare, started.UnixMilli(), "", "", 0, "", "")
}

// A session with no transcript yet is dated by its process, and only a claude that runs a session is listed. Listing it
// once, and not at all beside its pane's row, is TestOutsideClaudeIsListedOnce in integration/sessionops.
func TestClaudeBgPlaceholderStartedAtAndGuards(t *testing.T) {
	const sidA = "00000000-0000-4000-8000-00000000000a"
	started := time.Now().Add(-time.Minute).Truncate(time.Millisecond).UTC()
	c := placeholder(sidA, "", "bg", false, "", started)
	if src := OutsideSource(c); src != proto.SourceClaudeBg {
		t.Fatalf("placeholder source = %q", src)
	}
	if at := OutsideUpdatedAt(c); !at.Equal(started) {
		t.Fatalf("started placeholder dated %v, want %v", at, started)
	}
	updated := started.Add(time.Second)
	c.statusUpdatedAt = updated.UnixMilli()
	if at := OutsideUpdatedAt(c); !at.Equal(updated) {
		t.Fatalf("placeholder with a status dated %v, want %v", at, updated)
	}
	if at := OutsideUpdatedAt(BgProc{}); !at.IsZero() {
		t.Fatalf("nothing known dated %v", at)
	}
	for _, tc := range []struct {
		name string
		proc BgProc
	}{
		{"sdk", placeholder(sidA, "sdk-go", "interactive", false, "", started)},
		{"spare", placeholder(sidA, "", "bg", true, "", started)},
		{"parked", placeholder(sidA, "", "bg", false, "parked", started)},
		{"invalid", placeholder("../invalid", "", "bg", false, "", started)},
	} {
		if src := OutsideSource(tc.proc); src != "" {
			t.Fatalf("%s process listed under %q", tc.name, src)
		}
	}
}

// Which pane a session is typed into, from what the processes and the hosts' rows say. The node's
// TestDrivenClaudePaneOwnership runs the same ownership cases through the real process table.
func TestDrivenClaudePaneOwnershipPure(t *testing.T) {
	const (
		sidA = "00000000-0000-4000-8000-00000000000a"
		sidB = "00000000-0000-4000-8000-00000000000b"
	)
	const validStart = "12345"
	verified := FileStart(validStart) != ""
	proc := func(id, kind string, spare bool, start string) BgProc {
		return NewBgProc(101, id, "cli", "/w", "", "", kind, "idle", 0, "", "", spare, 0, start, "", 0, "", "")
	}

	for _, tc := range []struct {
		name string
		live BgProc
		want bool
	}{
		{"clear or resume with lagging pane", proc(sidA, "interactive", false, validStart), verified},
		{"missing start cannot supersede lagging pane", proc(sidA, "interactive", false, ""), false},
		{"reused PID with different live session rejected", proc(sidB, "interactive", false, validStart), false},
		{"argv fallback alone cannot override lagging pane", BgProc{}, false},
	} {
		if got := ProvesSession(tc.live, sidA); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	if !ClaimsPane(proc(sidA, "interactive", false, "")) {
		t.Error("an interactive claude claims no pane")
	}
	if ClaimsPane(proc(sidA, "bg", false, validStart)) || ClaimsPane(proc(sidA, "interactive", true, validStart)) || ClaimsPane(BgProc{kind: "interactive"}) {
		t.Error("a background, spare or unknown process claims a pane")
	}

	rows := slices.Values([]host.Agent{
		{Agent: "claude", PaneID: "w1:p1", AgentSession: &host.AgentSession{Kind: "id", Value: sidA}},
		{Agent: "claude", PaneID: "w1:p2"},
		{Agent: "claude", PaneID: "w1:p3", AgentSession: &host.AgentSession{Kind: "id", Value: sidB}},
		{Agent: "codex", PaneID: "w1:p4", AgentSession: &host.AgentSession{Kind: "id", Value: sidB}},
		{Agent: "codex", PaneID: "w1:p5"},
		{Agent: "claude"},
	})
	current, otherSession, otherRuntime := ListedPanes(rows, sidA)
	if !maps.Equal(current, map[string]bool{"w1:p1": true, "w1:p2": true}) ||
		!maps.Equal(otherSession, map[string]bool{"w1:p3": true, "w1:p4": true}) ||
		!maps.Equal(otherRuntime, map[string]bool{"w1:p4": true}) {
		t.Errorf("current %v, another session's %v, another runtime's %v", current, otherSession, otherRuntime)
	}
	if !ListedIn(rows, []string{"w1:p9", "w1:p3"}) || ListedIn(rows, []string{"w1:p4", "w1:p5"}) {
		t.Error("a claude is listed by its pane, another agent's pane is not one")
	}

	for _, tc := range []struct {
		name, last string
		panes      []string
		want       string
		wantAllow  bool
	}{
		{"prefers last pane over current and first", "w1:p2", []string{"w1:p3", "w1:p1", "w1:p2"}, "w1:p2", true},
		{"prefers current pane over first", "w1:p9", []string{"w1:p3", "w1:p1"}, "w1:p1", true},
		{"takes the first of the rest", "", []string{"w1:p3", "w1:p4"}, "w1:p3", true},
		{"none left", "w1:p2", nil, "", false},
	} {
		if pane, ok := PreferredPane(tc.panes, tc.last, map[string]bool{"w1:p1": true}); ok != tc.wantAllow || pane != tc.want {
			t.Errorf("%s: (%q, %v), want (%q, %v)", tc.name, pane, ok, tc.want, tc.wantAllow)
		}
	}
}

// The plugin's capabilities on a desktop session's row, and what a blocked one says of its owner.
func TestBgPluginCapsOnTheRow(t *testing.T) {
	c := BgProc{kind: "interactive", entrypoint: "claude-desktop", status: "busy"}
	row := func() proto.Session {
		s := proto.Session{}
		s.Capabilities, s.ReadOnlyReason = OutsideCapabilities(c)
		return s
	}
	if s := row(); !s.Capabilities.Read || s.Capabilities.Send || s.ReadOnlyReason != proto.ReadOnlyClaudeNoInbox {
		t.Fatalf("no inbox: %+v %q", s.Capabilities, s.ReadOnlyReason)
	}
	all := NewBgPluginCaps(true, true, true, false, true)
	s := all.Apply(row(), c)
	if !s.Capabilities.Send || !s.Capabilities.PluginInput || !s.Capabilities.Approve || !s.Capabilities.Interrupt ||
		s.Capabilities.Model == nil || !*s.Capabilities.Model || s.ReadOnlyReason != "" {
		t.Fatalf("plugin caps not projected: %+v", s.Capabilities)
	}
	if all.ReplyAnswers(s) {
		t.Fatal("a reply answers a question the plugin's card owns")
	}
	c.status = "idle"
	if s := all.Apply(row(), c); s.Capabilities.Interrupt {
		t.Fatal("a session at rest offers Stop")
	}
	for _, tc := range []struct {
		plugin       BgPluginCaps
		source, want string
	}{
		{NewBgPluginCaps(true, true, true, true, true), proto.SourceClaudeDesktop, proto.AttentionClaudePluginPassedOver},
		{all, proto.SourceClaudeDesktop, proto.AttentionClaudeDesktopComputer},
		{all, proto.SourceClaudeTerminal, proto.AttentionClaudeComputer},
		{BgPluginCaps{}, proto.SourceClaudeDesktop, proto.AttentionClaudeComputer},
	} {
		if got := tc.plugin.ComputerAttention(tc.source); got != tc.want {
			t.Errorf("%+v from %s: %q, want %q", tc.plugin, tc.source, got, tc.want)
		}
	}
}

func TestBgPurePermissionClassTuiAndWindow(t *testing.T) {
	// PermissionClass
	for mode, want := range map[string]string{
		proto.ModeBypass:  peer.ModeBypass,
		proto.ModeDefault: peer.ModePrompting,
		"acceptEdits":     peer.ModePrompting,
		"auto":            peer.ModePrompting,
		"dontAsk":         peer.ModePrompting,
		"plan":            "",
		"":                "",
	} {
		if got := PermissionClass(mode); got != want {
			t.Errorf("PermissionClass(%q) = %q, want %q", mode, got, want)
		}
	}

	// FileStart platform behavior
	if FileStart("") != "" {
		t.Fatal("FileStart empty must return empty")
	}
	switch runtime.GOOS {
	case "linux":
		if got := FileStart("98765"); got != "linux:98765" {
			t.Fatalf("linux FileStart = %q", got)
		}
	case "windows":
		if got := FileStart("98765"); got != "windows:98765" {
			t.Fatalf("windows FileStart = %q", got)
		}
		if got := FileStart("abc"); got != "" {
			t.Fatalf("windows non-numeric FileStart = %q, want empty", got)
		}
	default:
		if got := FileStart("98765"); got != "" {
			t.Fatalf("other FileStart = %q, want empty", got)
		}
	}

	// TuiMode & TuiPromptingScreen
	screenBypass := "────────\n❯ hello\n────────\n  bypass permissions on (shift+tab to cycle)"
	if got := TuiMode(screenBypass); got != "bypassPermissions" {
		t.Fatalf("TuiMode(bypass) = %q", got)
	}
	screenDraft := "────────\n❯ drafting something\n────────\n  custom hint"
	if got := TuiMode(screenDraft); got != "" || !TuiPromptingScreen(screenDraft) {
		t.Fatalf("draft prompting screen: mode=%q prompting=%v", got, TuiPromptingScreen(screenDraft))
	}

	// SetClaudeProcessWindow
	s := proto.Session{ContextWindow: 200_000}
	SetClaudeProcessWindow(&s, map[string]string{
		"CLAUDE_CODE_MAX_CONTEXT_TOKENS":  "150000",
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "120000",
	})
	if s.ContextWindow != 120_000 {
		t.Fatalf("ContextWindow = %d, want 120000", s.ContextWindow)
	}
}

func TestSettingsDefaultModeHierarchy(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "proj")
	cfgDir := filepath.Join(home, "cfg")
	managedDir := filepath.Join(home, "managed.d")
	for _, d := range []string{filepath.Join(cwd, ".claude"), cfgDir, managedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"permissions":{"defaultMode":"bypassPermissions"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SettingsDefaultMode(nil, nil, nil, cwd, cfgDir, home); got != proto.ModeBypass {
		t.Fatalf("configDir bypass = %q, want bypassPermissions", got)
	}

	// Inline --settings disableBypassPermissionsMode blocks bypassPermissions.
	if got := SettingsDefaultMode(nil, nil, []string{"--settings", `{"permissions":{"disableBypassPermissionsMode":"disable"}}`}, cwd, cfgDir, home); got != "" {
		t.Fatalf("disableBypassPermissionsMode = %q, want empty", got)
	}

	// Project local settings override configDir settings.
	if err := os.WriteFile(filepath.Join(cwd, ".claude", "settings.local.json"), []byte(`{"permissions":{"defaultMode":"acceptEdits"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SettingsDefaultMode(nil, nil, nil, cwd, cfgDir, home); got != "acceptEdits" {
		t.Fatalf("project local = %q, want acceptEdits", got)
	}

	// Managed drop-in overrides project local.
	if err := os.WriteFile(filepath.Join(managedDir, "01.json"), []byte(`{"permissions":{"defaultMode":"plan"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SettingsDefaultMode(nil, [][]string{{managedDir}}, nil, cwd, cfgDir, home); got != proto.ModePlan {
		t.Fatalf("managed drop-in = %q, want plan", got)
	}
}

func TestLastTranscriptPermissionModePure(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sess.jsonl")
	content := strings.Join([]string{
		`{"type":"permission-mode","permissionMode":"default","timestamp":"2026-12-25T09:00:00Z"}`,
		`{"type":"user","permissionMode":"bypassPermissions","timestamp":"2026-12-25T09:05:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"user","isSidechain":true,"permissionMode":"default","timestamp":"2026-12-25T09:06:00Z","message":{"role":"user","content":"side"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	mode, ts := LastTranscriptPermissionMode(p, st.Size())
	if mode != proto.ModeBypass || ts.IsZero() {
		t.Fatalf("LastTranscriptPermissionMode = (%q, %v), want bypassPermissions", mode, ts)
	}
}
