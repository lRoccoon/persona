package integration_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestManagedProfileRemoveStaleLauncher(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)
	ctx := t.Context()
	initial := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{{
		ID: "work", Name: "Work", Launchers: map[string]models.LauncherModels{
			"retired.one": {Model: models.ProfileValue("old-main"), SmallModel: models.ProfileValue("")},
			"metered":     {Model: models.ProfileValue("kept")},
		},
	}}}
	if err := store.PutSetting(ctx, models.ModelProfilesKey, initial); err != nil {
		t.Fatal(err)
	}
	call := assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.bindings","value":{"profile":"work","launchers":{"retired.one":null,"metered":{}}}}`)}
	read := func(revision int64) map[string]models.LauncherModels {
		t.Helper()
		var saved models.ModelProfiles
		if ok, err := store.Setting(ctx, models.ModelProfilesKey, &saved); err != nil || !ok || saved.Revision != revision || len(saved.Profiles) != 1 {
			t.Fatalf("profile revision: %+v %v", saved, err)
		}
		return saved.Profiles[0].Launchers
	}
	// A stale entry cannot be put back while its launcher is missing. Even a trusted caller needs a card.
	_, card, shown := runToolWithCardDeny(t, s, hub, call)
	if !shown || !strings.Contains(card.Summary, "launchers.retired.one.model") || !strings.Contains(card.Summary, "old-main") {
		t.Fatalf("expected removal preview, shown=%t class=%s summary=%s", shown, card.DecisionClass, card.Summary)
	}
	for _, external := range []bool{true, false} {
		caller := autonomy.EvaluateCaller(autonomy.NewCallerContext(settings.OrchestrationAutonomous, "server", "main-1").
			WithRoles(true, false, false, false).WithExternalDataTurn(external))
		if decision := autonomy.EvaluatePreparedCard(caller, card, func() bool { return false }, nil); decision.Allowed() {
			t.Errorf("non-restorable removal approved without owner, external=%t class=%s", external, card.DecisionClass)
		}
	}
	if card.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("expected owner confirmation, got %s", card.DecisionClass)
	}
	// A simultaneous metered edit must not downgrade the owner-only requirement.
	mixed := call
	mixed.Arguments = json.RawMessage(`{"action":"set","key":"model_profiles.bindings","value":{"profile":"work","launchers":{"retired.one":null,"metered":{"model":"new"}}}}`)
	if _, combined, shown := runToolWithCardDeny(t, s, hub, mixed); !shown || combined.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("mixed removal: shown=%t class=%s", shown, combined.DecisionClass)
	}
	if len(read(1)) != 2 {
		t.Fatal("denial changed the profile")
	}
	res, _, shown := runToolWithCardAllow(t, s, hub, call)
	if !shown || res.IsError || strings.Contains(toolText(res), "retired.one") {
		t.Fatalf("removal result: %+v", res)
	}
	got := read(2)
	if len(got) != 1 || got["metered"].Model == nil || *got["metered"].Model != "kept" {
		t.Fatalf("unexpected overrides: %+v", got)
	}
	var state models.ModelProfileState
	if ok, err := store.Setting(ctx, models.ModelProfileStateKey, &state); err != nil || !ok || len(state.Events) != 1 ||
		!slices.Equal(state.Events[0].Changed, []string{"launchers.retired.one.model", "launchers.retired.one.small_model"}) {
		t.Fatalf("save audit: %+v %v", state, err)
	}
	if res, _, shown := runToolWithCardDeny(t, s, hub, call); res.IsError || shown {
		t.Fatalf("repeated removal: %+v", res)
	}
	read(2)
	var live []models.StoredLauncher
	if ok, err := store.Setting(ctx, models.LaunchersManagedKey, &live); err != nil || !ok || len(live) != 2 || live[0].Model != "gpt-5" {
		t.Fatalf("live launchers changed: %v", err)
	}
}

func TestManagedProfileLauncherRestoreRoundTrip(t *testing.T) {
	s, hub, store, _, _, _ := newFleetHarness(t, true)
	if err := store.PutSetting(t.Context(), models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "live"}}}); err != nil {
		t.Fatal(err)
	}
	call := assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.bindings","value":{"profile":"work","launchers":{"gw":{"model":"saved","small_model":null}}}}`)}
	// Add, replay the audit to remove, then replay the removal audit to put back every saved field.
	for step := range 3 {
		if res, _, shown := runToolWithCardDeny(t, s, hub, call); res.IsError || shown {
			t.Fatalf("step %d: %+v", step, res)
		}
		var saved models.ModelProfiles
		if ok, err := store.Setting(t.Context(), models.ModelProfilesKey, &saved); err != nil || !ok {
			t.Fatalf("read profile: %v", err)
		}
		got, ok := saved.Profiles[0].Launchers["gw"]
		if step == 1 && ok || step != 1 && (!ok || got.Model == nil || *got.Model != "saved" || got.SmallModel == nil || *got.SmallModel != "") {
			t.Fatalf("step %d: %+v", step, got)
		}
		audit, ok := store.lastAudit()
		var input struct {
			Restore struct {
				Tool      string
				Arguments json.RawMessage
			}
		}
		if !ok || audit.outcome != "saved" || json.Unmarshal(audit.ix.ToolInput, &input) != nil {
			t.Fatalf("missing audit at step %d", step)
		}
		call.Name, call.Arguments = input.Restore.Tool, input.Restore.Arguments
	}
}

func TestManagedProfileCaptureRequiresOwner(t *testing.T) {
	for _, name := range []string{"proxy", "retired"} {
		t.Run(name, func(t *testing.T) {
			s, hub, store, _, _, _ := newFleetHarness(t, true)
			ctx := t.Context()
			seedAutonomousDirectionSettings(ctx, t, store, "main-1")
			if err := store.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{
				Binding: assistant.ModelBinding{Provider: "launcher.proxy"},
			}); err != nil {
				t.Fatal(err)
			}
			initial := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{{
				ID: "work", Name: "Work", Launchers: map[string]models.LauncherModels{name: {Model: models.ProfileValue("saved")}},
			}}}
			if err := store.PutSetting(ctx, models.ModelProfilesKey, initial); err != nil {
				t.Fatal(err)
			}
			call := assistant.ToolCall{Name: "model_profile_capture", MachineID: "server", SessionID: "main-1", Arguments: json.RawMessage(`{"id":"work"}`)}
			_, card, shown := runToolWithCardDeny(t, s, hub, call)
			if !shown || card.DecisionClass != proto.DecisionInPerson {
				t.Fatalf("expected owner approval, shown=%t class=%s", shown, card.DecisionClass)
			}
			var saved models.ModelProfiles
			if ok, err := store.Setting(ctx, models.ModelProfilesKey, &saved); err != nil || !ok || saved.Revision != initial.Revision {
				t.Fatalf("denied capture changed the profile: %+v %v", saved, err)
			}
			res, card, shown := runToolWithCardAllow(t, s, hub, call)
			if res.IsError || !shown || card.DecisionClass != proto.DecisionInPerson || store.auditCount() != 0 {
				t.Fatalf("expected confirmed capture without automatic restore: %+v, audits=%d", res, store.auditCount())
			}
			var captured models.ModelProfiles
			if ok, err := store.Setting(ctx, models.ModelProfilesKey, &captured); err != nil || !ok || captured.Revision != 2 || len(captured.Profiles) != 1 {
				t.Fatalf("confirmed capture was not saved: %+v %v", captured, err)
			}
			live := captured.Profiles[0].Launchers
			if _, stale := live["retired"]; stale || live["proxy"].SmallModel == nil || live["proxy"].Effort == nil {
				t.Fatalf("unexpected captured overrides: %+v", live)
			}
		})
	}
}
