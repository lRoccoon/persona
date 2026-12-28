package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestModelProfileSaveEventRecordsActualWebDiffNotLiveDrift(t *testing.T) {
	s, _, st := managedProfileServiceM8(t)
	storeProfiles(t, st, ModelProfile{ID: "performance", Name: "Performance",
		Purposes:  map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.gw", Model: "stored-old"}},
		Launchers: map[string]LauncherModels{"gw": {SmallModel: ProfileValue("old-small")}},
		Tiers:     map[string]ModelTier{"dev": {Launcher: "gw", Model: "old-tier"}}})
	body := `{"revision":1,"name":"Performance","purposes":{"assistant":{"provider":"launcher.gw","model":"stored-new"}},"launchers":{"gw":{"small_model":"new-small"}},"tiers":{"dev":{"launcher":"gw","model":"new-tier"}}}`
	response := request(s, http.MethodPut, "/api/v1/model-profiles/performance", body)
	if response.Code != http.StatusOK {
		t.Fatalf("web save: %d %s", response.Code, response.Body)
	}
	state, err := s.ReadModelProfileState(context.Background())
	if err != nil || len(state.Events) != 1 {
		t.Fatalf("events: %+v %v", state.Events, err)
	}
	want := []string{"purposes.assistant", "launchers.gw.small_model", "tiers.dev"}
	if event := state.Events[0]; event.Action != "save" || !slices.Equal(event.Changed, want) || event.By.Kind != "hub" {
		t.Fatalf("save event: %+v, want changed %v", event, want)
	}
	p := managedProfileM8(t, s, "performance")
	if p.Purposes["assistant"].Model != "stored-new" || !slices.Contains(p.Changes, "assistant") {
		t.Fatalf("saved value and independent live drift should coexist: %+v", p)
	}
	// Older readers that do not know changed still decode the event normally.
	var oldReader struct {
		Action string `json:"action"`
		To     string `json:"to"`
	}
	if raw := managedJSONM8(t, state.Events[0]); json.Unmarshal([]byte(raw), &oldReader) != nil || oldReader.Action != "save" || oldReader.To != "performance" {
		t.Fatalf("old reader compatibility: %s", raw)
	}
}

func TestMissingLauncherStillBlocksSaveSwitchAndRollback(t *testing.T) {
	s, _, st := managedProfileServiceM8(t)
	ctx := context.Background()
	overrides := map[string]LauncherModels{"retired": {Model: ProfileValue("old")}}
	storeProfiles(t, st, ModelProfile{ID: "work", Name: "Work", Launchers: overrides})
	state := ModelProfileState{Previous: &ModelProfileImage{Profile: "work", Launchers: overrides}}
	if err := st.PutSetting(ctx, ModelProfileStateKey, state); err != nil {
		t.Fatal(err)
	}
	requireMissing := func(err error) {
		t.Helper()
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "assistant-model_profiles.err_launcher_missing" {
			t.Fatalf("expected missing launcher, got %v", err)
		}
	}
	_, err := s.PrepareModelProfileEdit(ctx, "work", false, nil, nil)
	requireMissing(err)
	_, err = s.ApplyModelProfile(ctx, "work", ProfileActor{Kind: "hub"})
	requireMissing(err)
	_, err = s.RollbackModelProfile(ctx, ProfileActor{Kind: "hub"})
	requireMissing(err)
	got, err := s.ReadModelProfileState(ctx)
	if err != nil || len(got.Events) != 0 || len(got.RollbackStack()) != 1 {
		t.Fatalf("failed operation changed history: %+v %v", got, err)
	}
}

func TestManagedLauncherPatchShapes(t *testing.T) {
	if _, err := ParseManagedLauncher(json.RawMessage(" null ")); err != nil {
		t.Fatalf("whole-entry removal rejected: %v", err)
	}
	for _, invalid := range []string{`""`, `[]`, `false`, `{"unknown":null}`, `{"api_key":null}`, `{"model":"bad model"}`} {
		if _, err := ParseManagedLauncher(json.RawMessage(invalid)); err == nil {
			t.Errorf("accepted invalid launcher patch %s", invalid)
		}
	}
}

func TestLauncherRemovalCardValues(t *testing.T) {
	before := ModelProfile{Name: "Work", Launchers: map[string]LauncherModels{
		"old.one": {Model: ProfileValue("old-main"), SmallModel: ProfileValue("")},
		"old.two": {},
	}}
	after := ModelProfile{Name: before.Name}
	changed := ModelProfileChangedFields(before, after)
	diff := ModelProfileBindingsCardDiff(i18n.En, "work", before, after, changed)
	if diff == nil || len(diff.Groups) != 3 {
		t.Fatalf("removal preview: %+v", diff)
	}
	none := i18n.T(i18n.En, "assistant-settings_tool.none")
	for i, want := range []string{"old-main", i18n.T(i18n.En, "assistant-settings_tool.model_launcher_default"), "{}"} {
		group := diff.Groups[i]
		name := []string{"old.one", "old.one", "old.two"}[i]
		if group.Title != "Work · "+name || len(group.Fields) != 1 || group.Fields[0].Before != want ||
			group.Fields[0].After == nil || *group.Fields[0].After != none {
			t.Fatalf("group %d: %+v", i, group)
		}
	}
}

func TestLauncherRemovalRechecksRestoreEligibility(t *testing.T) {
	s, _, st := managedProfileServiceM8(t)
	ctx := t.Context()
	storeProfiles(t, st, ModelProfile{ID: "work", Name: "Work", Launchers: map[string]LauncherModels{
		"gw": {Model: ProfileValue("saved")},
	}})
	remove := map[string]*LauncherModels{"gw": nil}
	edit, err := s.PrepareModelProfileEdit(ctx, "work", false, nil, remove)
	if err != nil || !edit.Guard().ReversibleOK() {
		t.Fatalf("expected a reversible removal: %v", err)
	}
	putLaunchers(t, s)
	if err := s.ApplyModelProfileEdit(ctx, edit); !errors.Is(err, ErrModelProfileConflict) {
		t.Fatalf("launcher disappeared after preview: %v", err)
	}
	fresh, err := s.PrepareModelProfileEdit(ctx, "work", false, nil, remove)
	if err != nil || fresh.Guard().ReversibleOK() || len(fresh.Changed()) != 1 {
		t.Fatalf("expected a new confirmation for cleanup: %+v %v", fresh, err)
	}
}

func TestLauncherRemovalRequiresReplayableInverse(t *testing.T) {
	for _, tc := range []struct {
		name  string
		old   LauncherModels
		patch *LauncherModels
	}{
		{"old model accepted by PUT but not by the tool", LauncherModels{Model: ProfileValue("bad model")}, nil},
		{"cannot unset a field added to a retained entry", LauncherModels{SmallModel: ProfileValue("small")}, &LauncherModels{Model: ProfileValue("new")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, st := managedProfileServiceM8(t)
			ctx := t.Context()
			gw := s.StoredLaunchers(ctx)[0]
			other := gw
			other.Name = "other"
			putLaunchers(t, s, gw, other)
			before := ModelProfile{ID: "work", Name: "Work", Launchers: map[string]LauncherModels{
				"other": {Model: ProfileValue("saved")}, "gw": tc.old,
			}}
			if err := CheckModelProfile(&before, s.StoredLaunchers(ctx)); err != nil {
				t.Fatal(err)
			}
			storeProfiles(t, st, before)
			edit, err := s.PrepareModelProfileEdit(ctx, "work", false, nil, map[string]*LauncherModels{"other": nil, "gw": tc.patch})
			if err != nil || edit.Guard().ReversibleOK() {
				t.Fatalf("expected owner confirmation: %+v %v", edit, err)
			}
		})
	}
}

func TestLauncherPatchAndRestoreProperties(t *testing.T) {
	s, _, st := managedProfileServiceM8(t)
	ctx := t.Context()
	rapid.Check(t, func(rt *rapid.T) {
		generate := func(prefix string) LauncherModels {
			var m LauncherModels
			for _, f := range LauncherModelFields(&m, nil) {
				if !rapid.Bool().Draw(rt, prefix+f.Name) {
					continue
				}
				values := []string{"", "small", "vendor/large"}
				switch f.Name {
				case "model":
					values = values[1:]
				case "effort":
					values = []string{"", "low", "high"}
				}
				*f.Set = ProfileValue(rapid.SampledFrom(values).Draw(rt, prefix+f.Name+" value"))
			}
			return m
		}
		before := ModelProfile{ID: "work", Name: "Work"}
		old := generate("before ")
		if old != (LauncherModels{}) && rapid.Bool().Draw(rt, "existing") {
			before.Launchers = map[string]LauncherModels{"gw": old}
		}
		storeProfiles(t, st, before)
		next := generate("patch ")
		raw, err := json.Marshal(next)
		if err != nil {
			rt.Fatal(err)
		}
		want := &next
		if rapid.Bool().Draw(rt, "remove") {
			raw, want = json.RawMessage("null"), nil
		}
		patch, err := ParseManagedLauncher(raw)
		if err != nil || !reflect.DeepEqual(patch, want) {
			rt.Fatalf("decode %s: %+v %v", raw, patch, err)
		}
		edit, err := s.PrepareModelProfileEdit(ctx, before.ID, false, nil, map[string]*LauncherModels{"gw": patch})
		if err != nil {
			rt.Fatal(err)
		}
		if !edit.Guard().ReversibleOK() {
			if edit.Guard().DecisionClass() != proto.DecisionInPerson {
				rt.Fatal("an unrepeatable edit must require the owner")
			}
			return
		}
		if len(edit.Changed()) == 0 {
			return
		}
		args := settings.ProfileBindingsRestoreArgs(before.ID, edit.Changed(), before)
		var undo struct {
			Value struct {
				Launchers map[string]json.RawMessage
			}
		}
		if err := json.Unmarshal(args, &undo); err != nil {
			rt.Fatal(err)
		}
		inverse, err := ParseManagedLauncher(undo.Value.Launchers["gw"])
		if err != nil {
			rt.Fatalf("invalid restore %s: %v", args, err)
		}
		storeProfiles(t, st, edit.After())
		restored, err := s.PrepareModelProfileEdit(ctx, before.ID, false, nil, map[string]*LauncherModels{"gw": inverse})
		if err != nil || !reflect.DeepEqual(restored.After().Launchers, before.Launchers) {
			rt.Fatalf("restore %s failed to reconstruct the saved fields: %v", args, err)
		}
	})
}

func TestLauncherPatchRejectsMalformedFields(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		field := rapid.SampledFrom(LauncherModelFields(&LauncherModels{}, nil)).Draw(rt, "field")
		value := rapid.SampledFrom([]string{"false", "1", "[]", "{}"}).Draw(rt, "value")
		raw := json.RawMessage(`{"` + field.Name + `":` + value + `}`)
		if _, err := ParseManagedLauncher(raw); err == nil {
			rt.Fatalf("accepted %s", raw)
		}
	})
}

func TestModelProfileCaptureRequiresReplayableLaunchers(t *testing.T) {
	for _, name := range []string{"gw", "retired"} {
		t.Run(name, func(t *testing.T) {
			s, _, st := managedProfileServiceM8(t)
			ctx := t.Context()
			if err := st.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.gw"}}); err != nil {
				t.Fatal(err)
			}
			storeProfiles(t, st, ModelProfile{ID: "work", Name: "Work", Launchers: map[string]LauncherModels{
				name: {Model: ProfileValue("saved")},
			}})
			edit, err := s.PrepareModelProfileEdit(ctx, "work", true, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, kept := edit.After().Launchers[name]
			if name == "gw" && (!kept || got.SmallModel == nil || got.Effort == nil) || name == "retired" && kept {
				t.Fatalf("unexpected captured override: %+v, kept=%t", got, kept)
			}
			if guard := edit.Guard(); guard.DecisionClass() != proto.DecisionInPerson || guard.ReversibleOK() {
				t.Errorf("capture must require the owner: %+v", guard)
			}
			if name == "retired" {
				// Restoring the missing launcher changes only the inverse, not the captured target.
				putLaunchers(t, s, s.StoredLaunchers(ctx)[0], StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: name, Model: "saved"}})
				if err := s.ApplyModelProfileEdit(ctx, edit); !errors.Is(err, ErrModelProfileConflict) {
					t.Fatalf("restore eligibility changed after preview: %v", err)
				}
			}
		})
	}
}
