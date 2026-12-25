package runtimeextras

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyMainPolicyAvoidsProtectedReferenceRead(t *testing.T) {
	main := assistantwire.SupervisionRoleMain
	guidedFull := prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, StartRemedies: true, TasksKernel: true})
	autoParts := prompts.SupervisionParts{Main: true, StartRemedies: true, ModelLed: true, Autonomous: true, TasksKernel: true}
	autoFull := prompts.RenderSupervisionReference(autoParts)
	autoPtr := prompts.RenderSupervisionPointer(autoParts)

	// Guided mode keeps full inline instructions on AGY instead of swapping in a .persona-supervision.md pointer.
	if got := AgyMainPolicy(guidedFull, main, guidedFull); got != guidedFull || strings.Contains(got, prompts.SupervisionReferenceFile) {
		t.Fatalf("AGY guided policy must stay inline without %s: %q", prompts.SupervisionReferenceFile, got)
	}
	// Direct/autonomous mode inlines the prepared full policy into AGY's AGENTS.md when available.
	if got := AgyMainPolicy(autoFull, main, autoPtr); got != autoFull || strings.Contains(got, prompts.SupervisionReferenceFile) {
		t.Fatalf("AGY direct policy with prepared reference should inline full policy, got %q", got)
	}
	// Without a prepared reference (e.g. cold restart before assistant.prepare), fall back to the inline-only pointer.
	if got := AgyMainPolicy("", main, autoPtr); got != prompts.RenderSupervisionPointerInline(autoParts) || strings.Contains(got, prompts.SupervisionReferenceFile) {
		t.Fatalf("AGY direct policy without prepared reference must omit %s, got %q", prompts.SupervisionReferenceFile, got)
	}
	// Defensive: a guided pointer also never leaks .persona-supervision.md to AGY.
	if got := AgyMainPolicy(guidedFull, main, prompts.RenderGuidedSupervisionPointer()); got != guidedFull {
		t.Fatalf("AGY guided pointer with prepared reference should inline full policy, got %q", got)
	}
	if got := AgyMainPolicy("", main, prompts.RenderGuidedSupervisionPointer()); strings.Contains(got, prompts.SupervisionReferenceFile) {
		t.Fatalf("AGY guided pointer without prepared reference must omit %s, got %q", prompts.SupervisionReferenceFile, got)
	}
	// Non-main roles and non-AGY runtimes pass through unchanged.
	if got := AgyMainPolicy(autoFull, assistantwire.SupervisionRoleLeader, autoPtr); got != autoPtr {
		t.Fatalf("non-main role changed: %q", got)
	}
	if got := RuntimeMainPolicy(false, autoFull, main, autoPtr); got != autoPtr {
		t.Fatalf("non-AGY runtime changed: %q", got)
	}
	if got := RuntimeMainPolicy(true, autoFull, main, autoPtr); got != autoFull {
		t.Fatalf("AGY runtime did not inline prepared policy: %q", got)
	}
	if got := RuntimeMainPolicy(true, autoFull, main, prompts.WithCodeModeGuidance(autoPtr)); got != prompts.WithCodeModeGuidance(autoFull) {
		t.Fatalf("AGY Code Mode guidance lost the inline supervision policy: %q", got)
	}
}

func TestRuntimeSupervisionTurnIsolationHelpers(t *testing.T) {
	turn := map[string]any{}
	ApplyRuntimeTurnModel(turn, "gemini-helium-high", "high", true)
	if turn["model"] != "gemini-helium-high" || turn["effort"] != "high" || turn["temporary_model"] != true {
		t.Fatalf("supervision turn payload missing temporary_model: %v", turn)
	}
	normal := map[string]any{}
	ApplyRuntimeTurnModel(normal, "gemini-neon-high", "low", false)
	if _, hasTemp := normal["temporary_model"]; hasTemp || normal["model"] != "gemini-neon-high" || normal["effort"] != "low" {
		t.Fatalf("ordinary turn should not mark temporary_model: %v", normal)
	}
	if got := RuntimeSupervisionEffort(true, "high"); got != "" {
		t.Fatalf("supervision effort leaked into persistence: %q", got)
	}
	if got := RuntimeSupervisionEffort(false, "high"); got != "high" {
		t.Fatalf("ordinary effort dropped: %q", got)
	}
	ownerSrc := modelhttp.Source{Role: "assistant", Session: "s1"}
	supSrc := modelhttp.Source{Role: "supervise", Session: "s1"}
	l, src := RuntimePersistedState(true, true, "agy", "agy-sup", ownerSrc, supSrc)
	if l != "agy" || src != ownerSrc {
		t.Fatalf("supervision overwrote persisted runtime state: launcher=%q source=%+v", l, src)
	}
	l, src = RuntimePersistedState(false, true, "agy", "agy-new", ownerSrc, supSrc)
	if l != "agy-new" || src != supSrc {
		t.Fatalf("ordinary send did not update runtime state: launcher=%q source=%+v", l, src)
	}
}

func TestApplyIdleSupervisionSessionMask(t *testing.T) {
	t.Run("idle borrowed supervision process restores owner launcher and model without setting RequestedModel", func(t *testing.T) {
		s := proto.Session{Launcher: "gw-sup", Model: "gemini-helium-high"}
		ApplyIdleSupervisionSessionMask(&s, true, false, "gw-sup", "gemini-helium-high", true, "claude", "opus")
		if s.Launcher != "claude" || s.Model != "opus" || s.RequestedModel != nil {
			t.Fatalf("idle borrowed supervision leaked: %+v", s)
		}
	})
	t.Run("idle borrowed supervision process clears model when owner uses launcher default", func(t *testing.T) {
		s := proto.Session{Launcher: "claude", Model: "haiku"}
		ApplyIdleSupervisionSessionMask(&s, true, false, "claude", "haiku", true, "claude", "")
		if s.Launcher != "claude" || s.Model != "" || s.RequestedModel != nil {
			t.Fatalf("idle borrowed supervision leaked default owner model: %+v", s)
		}
	})
	t.Run("idle supervision with empty procModel still restores explicit ownerModel when transcript model drifted", func(t *testing.T) {
		s := proto.Session{Launcher: "claude", Model: "sonnet"}
		ApplyIdleSupervisionSessionMask(&s, true, false, "claude", "", true, "claude", "opus")
		if s.Launcher != "claude" || s.Model != "opus" || s.RequestedModel != nil {
			t.Fatalf("idle supervision with empty procModel leaked drifted model: %+v", s)
		}
	})
	t.Run("busy or errored supervision process preserves attribution for live progress and quota", func(t *testing.T) {
		busy := proto.Session{Launcher: "gw-sup", Model: "haiku"}
		ApplyIdleSupervisionSessionMask(&busy, true, true, "gw-sup", "haiku", true, "claude", "opus")
		if busy.Model != "haiku" || busy.RequestedModel == nil || *busy.RequestedModel != "haiku" {
			t.Fatalf("busy supervision attribution lost: %+v", busy)
		}
		failed := proto.Session{Launcher: "gw-sup", Model: "haiku", TurnError: "You've hit your usage limit"}
		ApplyIdleSupervisionSessionMask(&failed, true, false, "gw-sup", "haiku", true, "claude", "opus")
		if failed.Model != "haiku" || failed.RequestedModel == nil || *failed.RequestedModel != "haiku" {
			t.Fatalf("failed supervision quota attribution lost: %+v", failed)
		}
	})
	t.Run("non-borrowed idle supervision process keeps transcript model", func(t *testing.T) {
		s := proto.Session{Launcher: "claude", Model: "opus"}
		ApplyIdleSupervisionSessionMask(&s, true, false, "claude", "", true, "claude", "")
		if s.Model != "opus" || s.RequestedModel != nil {
			t.Fatalf("non-borrowed supervision cleared owner model: %+v", s)
		}
	})
}
