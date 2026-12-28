package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const modelProfileBindingsKey = "model_profiles.bindings"

// modelProfileBindingsInput is persona_settings model_profiles.bindings' set value. Each purpose replaces that whole
// binding; null or {} restores inheritance on the next switch. A null launcher removes its saved override. Objects patch only
// the fields sent, where null or "" selects the launcher default on switch (except for the required main model).
type modelProfileBindingsInput struct {
	Profile   string                     `json:"profile"`
	Purposes  map[string]json.RawMessage `json:"purposes"`
	Launchers map[string]json.RawMessage `json:"launchers"`
}

func (s *Service) setModelProfileBindings(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var in modelProfileBindingsInput
	if err := models.DecodeManagedProfileJSON(raw, &in); err != nil {
		return nil, err
	}
	if in.Purposes == nil && in.Launchers == nil {
		return nil, errors.New("give purposes and/or launchers to patch")
	}
	purposes := make(map[string]ModelBinding, len(in.Purposes))
	for id, value := range in.Purposes {
		binding, err := models.ParseManagedPurpose(value)
		if err != nil {
			return nil, fmt.Errorf("purpose %s: %w", id, err)
		}
		purposes[id] = binding
	}
	launchers := make(map[string]*models.LauncherModels, len(in.Launchers))
	for name, value := range in.Launchers {
		fields, err := models.ParseManagedLauncher(value)
		if err != nil {
			return nil, fmt.Errorf("launcher %s: %w", name, err)
		}
		launchers[name] = fields
	}
	proposal, err := s.models().PrepareModelProfileEdit(ctx, in.Profile, false, purposes, launchers)
	if err != nil {
		return nil, err
	}
	return s.modelProfileOwnChange(ctx, proposal, s.lang(ctx)), nil
}

func (s *Service) captureModelProfile(ctx context.Context, machine, self string, raw json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := models.DecodeManagedProfileJSON(raw, &in); err != nil {
		return "", err
	}
	setting := ownSetting{Setting: Setting{Key: "model_profile_capture", Title: "Model profile capture"}, toolName: "model_profile_capture",
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_model_capture") },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			proposal, err := s.models().PrepareModelProfileEdit(ctx, in.ID, true, nil, nil)
			if err != nil {
				return nil, err
			}
			return s.modelProfileOwnChange(ctx, proposal, s.lang(ctx)), nil
		}}
	return s.ownSettingAction(ctx, ToolCall{MachineID: machine, SessionID: self}, setting, "set", raw)
}

func (s *Service) modelProfileOwnChange(ctx context.Context, p *models.ModelProfileEdit, lang i18n.Lang) *ownChange {
	before, after, changed, revision := p.Before(), p.After(), p.Changed(), p.Revision()
	if len(changed) == 0 {
		return &ownChange{summary: i18n.T(lang, "assistant-settings_tool.model_profile_unchanged", i18n.Args{"profile": p.ID()})}
	}
	applyFn := func(ctx context.Context) (string, error) { return s.applyModelProfileProposal(ctx, p) }
	ch := &ownChange{applyChecksProposal: true, revision: &revision, proposalDigest: p.Digest(), modelProfileWrite: true,
		profileAfter: map[string]models.ModelProfile{p.ID(): after}, cardText: func(l i18n.Lang) string {
			lines := make([]string, 0, len(changed)+2)
			for _, field := range changed {
				lines = append(lines, models.ModelProfileCardChange(l, p.ID(), field, before, after))
			}
			if p.Capture() {
				lines = append(lines, i18n.T(l, "assistant-settings_tool.model_profile_capture_note"))
			}
			lines = append(lines, i18n.T(l, "assistant-settings_tool.model_profile_save_only"))
			return strings.Join(lines, "\n")
		}, apply: applyFn}
	ch.decisionClass = proto.DecisionDirection
	reversibleOK := true
	if !p.Capture() {
		ch.cardDiff = func(l i18n.Lang) *settings.CardDiff {
			return models.ModelProfileBindingsCardDiff(l, p.ID(), before, after, changed)
		}
	}
	if verdict := p.Guard(); !p.Capture() || verdict.DecisionClass() != "" {
		ch.decisionClass, reversibleOK = verdict.DecisionClass(), verdict.ReversibleOK()
	}
	if reversibleOK {
		toolName, op := settings.ToolName, "persona_settings.set"
		if p.Capture() {
			toolName, op = "model_profile_capture", "model_profile_capture"
		}
		ch.reversible = &reversibleSetting{
			before:      reversibleSettingJSON(map[string]any{"revision": revision, "profile": before}),
			after:       reversibleSettingJSON(map[string]any{"revision": revision, "profile": after}),
			customSave:  applyFn,
			toolName:    toolName,
			operation:   op,
			restoreTool: settings.ToolName,
			restoreArgs: settings.ProfileBindingsRestoreArgs(p.ID(), changed, before),
		}
	}
	return ch
}

func (s *Service) applyModelProfileProposal(ctx context.Context, p *models.ModelProfileEdit) (string, error) {
	if err := s.models().ApplyModelProfileEdit(ctx, p); err != nil {
		return "", err
	}
	// A successful save is followed by an independent read-back. Any failure
	// below is after the commit: exact batches record the item as completed and
	// stop later items rather than falsely saying the write did not happen.
	view, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	i := slices.IndexFunc(view.Profiles, func(candidate models.ModelProfileView) bool { return candidate.ID == p.ID() })
	if i < 0 {
		return "", ownerActionCompletedError{err: errors.New("the saved model profile was not present on read-back")}
	}
	saved := view.Profiles[i]
	if changed := models.ModelProfileChangedFields(p.After(), saved.ModelProfile); len(changed) != 0 {
		return "", ownerActionCompletedError{err: fmt.Errorf("saved model profile read-back differs in %s", strings.Join(changed, ", "))}
	}
	raw, err := json.Marshal(struct {
		Revision int64                   `json:"revision"`
		Profile  models.ModelProfileView `json:"profile"`
		Note     string                  `json:"note"`
	}{Revision: view.Revision, Profile: saved, Note: i18n.T(s.lang(ctx), "assistant-settings_tool.model_profile_save_only")})
	return string(raw), err
}

func (s *Service) getModelProfileBindings(ctx context.Context) (string, error) {
	view, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", err
	}
	if len(view.Profiles) == 0 {
		return "", models.ErrModelProfileEmpty
	}
	type bindings struct {
		ID        string                           `json:"id"`
		Name      string                           `json:"name"`
		Active    bool                             `json:"active,omitempty"`
		Purposes  map[string]ModelBinding          `json:"purposes,omitempty"`
		Launchers map[string]models.LauncherModels `json:"launchers,omitempty"`
	}
	out := struct {
		Revision int64      `json:"revision"`
		Profiles []bindings `json:"profiles"`
	}{Revision: view.Revision, Profiles: []bindings{}}
	for _, p := range view.Profiles {
		out.Profiles = append(out.Profiles, bindings{ID: p.ID, Name: p.Name, Active: p.Active, Purposes: p.Purposes, Launchers: p.Launchers})
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}
