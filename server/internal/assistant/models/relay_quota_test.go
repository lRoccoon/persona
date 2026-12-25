package models

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSupervisionChecksTheSelectedModelAndQuotaScope(t *testing.T) {
	s, f := profileFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(time.Hour)
	row := proto.Session{SessionID: "native", Launcher: "claude", Model: "opus", Assistant: true, UpdatedAt: now}
	check := func(model string, want time.Time) {
		t.Helper()
		f.setSessions("server", row)
		err := s.checkSupervisionQuota(t.Context(), "server", row.SessionID, map[string]any{"launcher": "claude", "model": model})
		if want.IsZero() && err != nil || !want.IsZero() && (!errors.Is(err, rpc.ErrNotSent) || !RelayWaitUntil(err).Equal(want)) {
			t.Fatalf("%s after %q: wait=%v err=%v want %v", model, row.TurnError, RelayWaitUntil(err), err, want)
		}
	}
	row.TurnErrorKind, row.TurnError = proto.TurnErrorTransient, "API Error: 429 Too many requests"
	check("opus", now.Add(time.Minute))
	row.UpdatedAt = now.Add(-2 * time.Minute)
	check("opus", time.Time{})
	row.UpdatedAt, row.TurnErrorKind = now, ""
	row.TurnError = "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at " + reset.Format("2006-01-02 15:04 UTC") + " (in 60m)"
	check("opus", reset.Truncate(time.Minute))
	check("haiku", time.Time{})
	// Older workers downgraded the gateway quota to a transient error and lost the reset field.
	row.TurnErrorKind = proto.TurnErrorTransient
	check("opus", reset.Truncate(time.Minute))
	row.TurnError, row.TurnErrorKind, row.TurnErrorResetsAt = "You've hit your weekly limit", proto.TurnErrorUsageLimit, &reset
	check("haiku", reset)
	row.TurnError = "You've hit your Opus limit"
	check("haiku", time.Time{})
	row.TurnErrorResumes = true
	check("opus", reset.Add(10*time.Minute))
}

func TestSupervisionHonorsSharedHealthEvenWhenRecipientIsIdle(t *testing.T) {
	s, _ := profileFixture(t)
	reset := time.Now().UTC().Add(time.Hour)
	s.RecordHealth(t.Context(), "server", "claude", HealthResult{Kind: ErrKindUsageLimit, Err: "You've hit your weekly limit", ResetsAt: &reset, Agent: "claude", Source: HealthSourceSession})
	for _, model := range []string{"opus", ""} {
		err := s.checkSupervisionQuota(t.Context(), "server", "native", map[string]any{"model": model})
		if !RelayWaitUntil(err).Equal(reset) {
			t.Fatalf("model %q: lost shared quota reset, got %v (%v)", model, RelayWaitUntil(err), err)
		}
	}
}

func TestSupervisionIncompatibleDedicatedProfileDoesNotFallThrough(t *testing.T) {
	s, _ := profileFixture(t)
	setModel(t, s, PurposeSupervise, assistantwire.ModelBinding{Provider: "launcher.gw-oauth"})
	params := map[string]any{"session_id": "side"}
	if err := s.applyRelayDefault(t.Context(), "server", "side", s.DefaultOf(PurposeSupervise), params, true); err == nil || params["launcher"] != nil {
		t.Fatalf("used a different profile or silently resumed: err=%v params=%v", err, params)
	}
}

func TestSupervisionInvalidLegacyModelDoesNotUseLauncherDefault(t *testing.T) {
	s, _ := profileFixture(t)
	setModel(t, s, PurposeSupervise, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "invalid model id"})
	params := map[string]any{"session_id": "native"}
	if err := s.applyRelayDefault(t.Context(), "server", "native", s.DefaultOf(PurposeSupervise), params, true); err == nil || params["launcher"] != nil {
		t.Fatalf("malformed supervision pick silently chose the launcher default: err=%v params=%v", err, params)
	}
}

func TestBackgroundSupervisionRelayUsesInheritedModelAndOwnEffort(t *testing.T) {
	s, f := profileFixture(t)
	withRootHostM8(f)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "opus", Effort: "low"})
	setModel(t, s, PurposeSupervise, assistantwire.ModelBinding{Effort: "high"})
	params := map[string]any{"session_id": "bg"}
	if err := s.ApplyRelay(t.Context(), "server", "bg", PurposeSupervise, true, false, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "gw-b" || params["model"] != "opus" || params["effort"] != "high" {
		t.Fatalf("background supervision lost its effective default: %v", params)
	}
}

func TestSupervisionQuotaMatchesManagedModelAliases(t *testing.T) {
	for _, source := range []string{"turn", "launcher"} {
		t.Run(source, func(t *testing.T) {
			s, f := profileFixture(t)
			putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "relay", Agent: "claude", BaseURL: "https://relay.example", OpusModel: "provider/model-a", SonnetModel: "provider/model-b",
			}})
			now := time.Now().UTC().Truncate(time.Second)
			reset := now.Add(time.Hour)
			const message = "You've hit your Opus limit"
			row := proto.Session{SessionID: "chat", Launcher: "relay", Agent: "claude", Assistant: true, Model: "opus", UpdatedAt: now}
			if source == "turn" {
				row.TurnError, row.TurnErrorKind, row.TurnErrorResetsAt = message, proto.TurnErrorUsageLimit, &reset
			} else {
				s.RecordHealth(t.Context(), "server", row.Launcher, HealthResult{Kind: ErrKindUsageLimit, Err: message,
					ResetsAt: &reset, Agent: "claude", Model: "opus", Source: HealthSourceSession})
			}
			f.setSessions("server", row)
			check := func(model string) error {
				return s.checkSupervisionQuota(t.Context(), "server", row.SessionID, map[string]any{"model": model})
			}
			if err := check("provider/model-a"); !errors.Is(err, rpc.ErrNotSent) || !RelayWaitUntil(err).Equal(reset) {
				t.Errorf("Opus alias must wait until %v, got %v (%v)", reset, RelayWaitUntil(err), err)
			}
			if err := check("provider/model-b"); err != nil {
				t.Errorf("Opus limit blocked Sonnet: %v", err)
			}
		})
	}
}

func TestSupervisionRuntimeMismatchIsCodedBeforeSend(t *testing.T) {
	s, f := profileFixture(t)
	withRootHostM8(f)
	f.setSessions("server", proto.Session{SessionID: "chat", Assistant: true, SourceKind: proto.SourceRuntime, Launcher: "agy"})
	setModel(t, s, PurposeSupervise, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "opus"})
	params := map[string]any{"session_id": "chat"}
	err := s.ApplyRelay(t.Context(), "server", "chat", PurposeMain, true, false, params)
	var refusal *rpc.Error
	if !errors.Is(err, rpc.ErrNotSent) || !errors.As(err, &refusal) || refusal.Code != "supervision_model_incompatible" || len(params) != 1 {
		t.Fatalf("want a coded, unsent mismatch with untouched parameters, got %v (%v)", err, params)
	}
	if err := s.ApplyRelay(t.Context(), "server", "chat", PurposeMain, false, false, params); err != nil {
		t.Fatalf("supervision binding blocked an ordinary relay: %v", err)
	}
}

type unavailableAdapterHost struct{ Host }

func (unavailableAdapterHost) LogicalAdapterPick(context.Context, string, proto.Session, string) error {
	return context.DeadlineExceeded
}

func TestSupervisionLookupFailureIsNotAModelMismatch(t *testing.T) {
	s, f := profileFixture(t)
	withRootHostM8(f)
	s.host = unavailableAdapterHost{s.host}
	setModel(t, s, PurposeSupervise, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "opus"})
	for _, sid := range []string{"native", "unlisted"} {
		err := s.ApplyRelay(t.Context(), "server", sid, PurposeMain, true, false, map[string]any{})
		var refusal *rpc.Error
		if !errors.Is(err, rpc.ErrNotSent) || errors.As(err, &refusal) && refusal.Code == assistantwire.CodeSupervisionModelIncompatible {
			t.Fatalf("%s: unavailable session or adapter must wait without blaming the binding: %v", sid, err)
		}
	}
}

func TestInheritSendModelRuntimeFollowsSettingVsSide(t *testing.T) {
	s, f := profileFixture(t)
	withRootHostM8(f)
	row := proto.Session{SessionID: "lead-agy", Assistant: true, SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy"}
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"})
	def := s.DefaultOf("assistant")

	// Direction lead / task / FollowsDefaults runtime chat (followsSetting=true) must NOT skip applying the same-launcher default.
	p := map[string]any{}
	if l, inherited, err := s.InheritSendModel(t.Context(), "server", def, row, p, true, false); err != nil || inherited || l != "" {
		t.Fatalf("followsSetting runtime chat skipped default inheritance: launcher=%q inherited=%v err=%v", l, inherited, err)
	}

	// Ordinary side runtime chat (followsSetting=false) keeps runtime inheritance untouched.
	p = map[string]any{}
	if _, inherited, err := s.InheritSendModel(t.Context(), "server", def, row, p, false, false); err != nil || !inherited {
		t.Fatalf("ordinary side runtime chat must stay inherited: inherited=%v err=%v", inherited, err)
	}

	// Handed-off runtime chat also stays inherited.
	p = map[string]any{}
	if _, inherited, err := s.InheritSendModel(t.Context(), "server", def, row, p, true, true); err != nil || !inherited {
		t.Fatalf("handed-off runtime chat must stay inherited: inherited=%v err=%v", inherited, err)
	}

	// Default targeting another launcher must never cross into the runtime chat.
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "opus", Effort: "high"})
	p = map[string]any{}
	if _, inherited, err := s.InheritSendModel(t.Context(), "server", s.DefaultOf("assistant"), row, p, true, false); err != nil || !inherited {
		t.Fatalf("foreign launcher crossed into runtime chat: inherited=%v err=%v", inherited, err)
	}
}

func TestApplyRelayFollowsDefaultAssistantConversations(t *testing.T) {
	s, f := profileFixture(t)
	withRootHostM8(f)
	f.setSessions("server",
		proto.Session{SessionID: "lead", Assistant: true, SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy"},
		proto.Session{SessionID: "side", Assistant: true, SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy"},
		proto.Session{SessionID: "followed-side", Assistant: true, SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy"},
	)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh"})
	if err := s.updateFollowMarks(t.Context(), func(m map[string]followMark) bool {
		m["followed-side"] = followMark{MachineID: "server", At: time.Now().UTC()}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Non-supervision relay to a direction lead (purpose="assistant", followsDefault=true) applies the default model.
	leadParams := map[string]any{"session_id": "lead"}
	if err := s.ApplyRelay(t.Context(), "server", "lead", "assistant", false, true, leadParams); err != nil {
		t.Fatal(err)
	}
	if leadParams["launcher"] != "agy" || leadParams["model"] != "gemini-4-neon-xhigh" || leadParams["effort"] != "xhigh" {
		t.Fatalf("non-supervision relay to direction lead dropped default model: %v", leadParams)
	}

	// 2. Supervision relay without a dedicated supervision binding to a direction lead also applies its own default model.
	leadSupParams := map[string]any{"session_id": "lead"}
	if err := s.ApplyRelay(t.Context(), "server", "lead", "assistant", true, true, leadSupParams); err != nil {
		t.Fatal(err)
	}
	if leadSupParams["launcher"] != "agy" || leadSupParams["model"] != "gemini-4-neon-xhigh" || leadSupParams["effort"] != "xhigh" {
		t.Fatalf("supervision relay without dedicated binding to direction lead dropped default model: %v", leadSupParams)
	}

	// 3. A side conversation marked FollowsDefaults inherits default on relay even when followsDefault arg is false.
	followedParams := map[string]any{"session_id": "followed-side"}
	if err := s.ApplyRelay(t.Context(), "server", "followed-side", "assistant", false, false, followedParams); err != nil {
		t.Fatal(err)
	}
	if followedParams["launcher"] != "agy" || followedParams["model"] != "gemini-4-neon-xhigh" {
		t.Fatalf("FollowsDefaults conversation did not inherit default on relay: %v", followedParams)
	}

	// 4. An ordinary side conversation (!followsDefault, !FollowsDefaults) keeps its runtime model untouched.
	for _, sup := range []bool{false, true} {
		sideParams := map[string]any{"session_id": "side"}
		if err := s.ApplyRelay(t.Context(), "server", "side", "assistant", sup, false, sideParams); err != nil {
			t.Fatal(err)
		}
		if sideParams["launcher"] != nil || sideParams["model"] != nil || sideParams["effort"] != nil {
			t.Fatalf("ordinary side chat (supervision=%v) was overwritten by assistant default: %v", sup, sideParams)
		}
	}
}
