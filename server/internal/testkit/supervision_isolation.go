package testkit

import (
	"strings"
	"testing"
)

// FoldedEffortHarness adapts a node Claude conversation fixture for folded-effort live switch checks.
type FoldedEffortHarness struct {
	Send        func(text, mode, effort, model, specEffort, fp string) error
	Effort      func() string
	ProcEffort  func() string
	LiveSwitch  func(model, effort, fp string) bool
	SameProcess func() bool
	Starts      func() int
	Stdin       func() string
}

// CheckFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl verifies that switching from a standard-effort model
// to folded-suffix variants updates displayed effort without sending redundant apply_flag_settings or restarting.
func CheckFoldedSuffixEffortUpdatesDisplayedEffortWithoutWireControl(t *testing.T, h FoldedEffortHarness) {
	t.Helper()
	if err := h.Send("turn 1", "default", "medium", "claude-sonnet-5-5", "", "fp-1"); err != nil {
		t.Fatal(err)
	}
	if eff := h.Effort(); eff != "medium" {
		t.Fatalf("initial effort = %q, want medium", eff)
	}
	beforeFlagCount := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`)
	if err := h.Send("turn 2", "", "", "gemini-4-neon-high", "high", "fp-2"); err != nil {
		t.Fatal(err)
	}
	if !h.SameProcess() || h.Starts() != 1 {
		t.Fatalf("folded switch restarted process (%d starts)", h.Starts())
	}
	if eff := h.Effort(); eff != "high" {
		t.Fatalf("effort after folded high = %q, want high (stale effort must not linger)", eff)
	}
	if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded model sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}
	if err := h.Send("turn 3", "", "", "gemini-4-neon-xhigh", "xhigh", "fp-3"); err != nil {
		t.Fatal(err)
	}
	if !h.SameProcess() || h.Starts() != 1 {
		t.Fatalf("folded high -> xhigh restarted process (%d starts)", h.Starts())
	}
	if eff := h.Effort(); eff != "xhigh" {
		t.Fatalf("effort after folded xhigh = %q, want xhigh", eff)
	}
	if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlagCount {
		t.Fatalf("folded xhigh sent extra apply_flag_settings (%d -> %d)", beforeFlagCount, got)
	}
}

// CheckLiveSwitchClearsEffortBackToAuto verifies clearing effort back to auto on liveSwitch and from folded models.
func CheckLiveSwitchClearsEffortBackToAuto(t *testing.T, newHarness func(*testing.T, []string) FoldedEffortHarness) {
	t.Helper()
	t.Run("explicit effort to default sends effortLevel null and stays idle on repeat", func(t *testing.T) {
		h := newHarness(t, []string{"m1", "m2"})
		if err := h.Send("turn 1", "default", "high", "m1", "", "fp-high"); err != nil {
			t.Fatal(err)
		}
		if err := h.Send("turn 2", "", "", "m2", "", "fp-default"); err != nil {
			t.Fatal(err)
		}
		if !h.SameProcess() || h.Starts() != 1 {
			t.Fatalf("clearing effort restarted process (%d starts)", h.Starts())
		}
		if stdin := h.Stdin(); !strings.Contains(stdin, `"effortLevel":null`) {
			t.Fatalf("expected apply_flag_settings effortLevel:null, got:\n%s", stdin)
		}
		if got := h.ProcEffort(); got != "auto" {
			t.Fatalf("p.effort = %q, want %q", got, "auto")
		}
		if eff := h.Effort(); eff != "auto" {
			t.Fatalf("modesOf effort = %q, want %q", eff, "auto")
		}
		if h.LiveSwitch("m2", "", "fp-default") {
			t.Fatal("repeated default-effort execution redundantly triggered liveSwitch")
		}
		beforeFlags := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`)
		if err := h.Send("turn 3", "", "", "m2", "", "fp-default"); err != nil {
			t.Fatal(err)
		}
		if !h.SameProcess() || h.Starts() != 1 {
			t.Fatalf("repeated default-effort turn restarted process (%d starts)", h.Starts())
		}
		if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("repeated default-effort turn sent extra apply_flag_settings (%d -> %d)", beforeFlags, got)
		}
	})
	t.Run("folded suffix back to non-folded default clears prior wire effort", func(t *testing.T) {
		h := newHarness(t, []string{"claude-sonnet-5-5", "gemini-4-neon-high"})
		if err := h.Send("turn 1", "default", "medium", "claude-sonnet-5-5", "", "fp-1"); err != nil {
			t.Fatal(err)
		}
		beforeFlags := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`)
		if err := h.Send("turn 2", "", "", "gemini-4-neon-high", "high", "fp-2"); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(h.Stdin(), `"subtype":"apply_flag_settings"`); got != beforeFlags {
			t.Fatalf("folded switch sent unexpected apply_flag_settings (%d -> %d)", beforeFlags, got)
		}
		if err := h.Send("turn 3", "", "", "claude-sonnet-5-5", "", "fp-3"); err != nil {
			t.Fatal(err)
		}
		if !h.SameProcess() || h.Starts() != 1 {
			t.Fatalf("switching back from folded restarted process (%d starts)", h.Starts())
		}
		if !strings.Contains(h.Stdin(), `"effortLevel":null`) {
			t.Fatalf("expected effortLevel:null when leaving folded model for non-folded default:\n%s", h.Stdin())
		}
		if eff := h.Effort(); eff != "auto" {
			t.Fatalf("modesOf effort = %q, want %q", eff, "auto")
		}
	})
}

// SupervisionProcState snapshots a live process and persisted session state for supervision isolation checks.
type SupervisionProcState struct {
	SameProc         bool
	Supervision      bool
	Protected        bool
	FollowsSetting   bool
	SourceRole       string
	SourceSession    string
	NotedEffort      string
	PersistedModel   string
	PersistedFP      string
	PersistedFollows bool
	PersistedEffort  string
	ToolSearchOff    bool
}

// SupervisionReuseHarness adapts a live Claude process fixture for busy/idle supervision reuse and liveSwitch checks.
type SupervisionReuseHarness struct {
	PrepareBusySupervision func()
	PrepareIdleSupervision func(model, role, session string)
	MarkBusy               func(bool)
	ClearEffortState       func()
	SendRPC                func(payload map[string]any) error
	SendTurn               func(supervision bool, text, model, effort, fp string, follows bool, role, session string) error
	RecordEffort           func(effort string)
	Inspect                func() SupervisionProcState
}

// CheckBusySupervisionProcReuse verifies busy supervision/ordinary process adoption in both directions.
func CheckBusySupervisionProcReuse(t *testing.T, h SupervisionReuseHarness) {
	t.Helper()
	h.PrepareBusySupervision()
	if err := h.SendRPC(map[string]any{
		"text": "ordinary user message", "model": "claude-opus-4-6", "effort": "high", "follows_setting": true,
		"exec": map[string]any{"spec": map[string]any{"effort": "high"}}, "style_instructions": "Be concise.",
	}); err != nil {
		t.Fatalf("ordinary reuse send: %v", err)
	}
	st := h.Inspect()
	if !st.SameProc {
		t.Fatal("expected busy process reuse for ordinary turn")
	}
	if st.Supervision {
		t.Fatal("ordinary turn reusing busy supervision process left p.model.supervision=true")
	}
	if st.NotedEffort != "high" {
		t.Fatalf("ordinary turn reusing busy supervision process lost noteEffort: got %q, want high", st.NotedEffort)
	}
	if !st.PersistedFollows || st.PersistedEffort != "high" {
		t.Fatalf("ordinary turn reusing busy supervision process was treated as supervision in persistence: %+v", st)
	}

	h.MarkBusy(true)
	if err := h.SendRPC(map[string]any{
		"text": "supervision check", "model": "claude-opus-4-6", "effort": "high", "follows_setting": false,
		"exec": map[string]any{"spec": map[string]any{"effort": "high"}}, "message_source": map[string]any{"kind": "supervision"},
	}); err != nil {
		t.Fatalf("supervision reuse send: %v", err)
	}
	st = h.Inspect()
	if !st.SameProc {
		t.Fatal("expected busy ordinary process reuse for same-turn supervision")
	}
	if st.Supervision {
		t.Fatal("same-turn supervision reusing busy ordinary process marked p.model.supervision=true")
	}
	if !st.PersistedFollows {
		t.Fatalf("same-turn supervision reusing busy ordinary process overwrote FollowsSetting: %+v", st)
	}
}

// CheckLiveSwitchAndSameTurnIdleSupervisionReuse verifies both L0 liveSwitch from supervision back to ordinary
// (restoring FollowsSetting and Source) and same-turn supervision reuse of an idle ordinary process (arming supervision).
func CheckLiveSwitchAndSameTurnIdleSupervisionReuse(t *testing.T, h SupervisionReuseHarness) {
	t.Helper()
	// Direction A: idle supervision process L0 live-switched back to an ordinary turn must restore FollowsSetting & Source.
	h.PrepareIdleSupervision("m2", "main", "sup-session")
	if err := h.SendTurn(false, "ordinary after sup", "m1", "", "fp-m1", true, "main", "owner-session"); err != nil {
		t.Fatalf("ordinary liveSwitch send: %v", err)
	}
	st := h.Inspect()
	if !st.SameProc {
		t.Fatal("expected L0 liveSwitch on same process")
	}
	if st.Supervision || !st.FollowsSetting || st.SourceRole != "main" || st.SourceSession != "owner-session" {
		t.Fatalf("liveSwitch from supervision to ordinary lost owner flags: %+v", st)
	}

	// Direction B: idle ordinary process reused by a same-model/same-turnEffort supervision turn must arm supervision.
	h.ClearEffortState()
	if err := h.SendTurn(true, "same-model supervision", "m1", "", "fp-m1", true, "main", "sup-session"); err != nil {
		t.Fatalf("same-turn supervision send: %v", err)
	}
	st = h.Inspect()
	if !st.SameProc {
		t.Fatal("expected same-process reuse for same-turn supervision")
	}
	if !st.Supervision || !st.Protected {
		t.Fatalf("idle ordinary process reused by same-turn supervision did not arm supervision protection: %+v", st)
	}
	h.RecordEffort("high")
	st = h.Inspect()
	if st.PersistedEffort != "" || st.NotedEffort != "" {
		t.Fatalf("non-explicit effort on reused idle supervision process leaked: persisted=%q noted=%q", st.PersistedEffort, st.NotedEffort)
	}
}

// ToolSearchSupervisionHarness adapts a tool-search refusal CLI fixture for supervision retry isolation checks.
type ToolSearchSupervisionHarness struct {
	StartOwner        func() error
	ResetLogs         func() error
	SendSupervision   func() error
	WaitForResendIdle func()
	RecordEffort      func(effort string)
	Inspect           func() SupervisionProcState
}

// CheckToolSearchRefusalOnSupervisionTurn verifies that an automatic same-model tool-search retry keeps supervision
// context intact so the supervision model, fingerprint, FollowsSetting, and effort never leak into owner state.
func CheckToolSearchRefusalOnSupervisionTurn(t *testing.T, h ToolSearchSupervisionHarness) {
	t.Helper()
	if err := h.StartOwner(); err != nil {
		t.Fatal(err)
	}
	if err := h.ResetLogs(); err != nil {
		t.Fatal(err)
	}
	if err := h.SendSupervision(); err != nil {
		t.Fatal(err)
	}
	h.WaitForResendIdle()
	st := h.Inspect()
	if !st.ToolSearchOff {
		t.Fatalf("supervision tool-search retry did not restart with toolSearch.forceOff: %+v", st)
	}
	if !st.Supervision {
		t.Fatal("tool-search retry lost p.model.supervision=true on restarted process")
	}
	if st.PersistedModel != "claude-owner" || st.PersistedFP != "owner-fp" || !st.PersistedFollows || st.PersistedEffort != "" {
		t.Fatalf("supervision tool-search retry leaked into owner state: %+v", st)
	}
	h.RecordEffort("high")
	if after := h.Inspect(); after.PersistedEffort != "" {
		t.Fatalf("non-explicit recordAssistantMode after supervision tool-search retry persisted effort: %+v", after)
	}
}
