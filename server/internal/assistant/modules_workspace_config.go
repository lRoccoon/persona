package assistant

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type workspaceConfigPort struct{ s *Service }

func (p workspaceConfigPort) Manager() modapi.WorkspaceManagerID {
	return modapi.WorkspaceManagerID(p.s.managerIdentity())
}

// CheckTarget enforces the same manager scope for configuration, governance and orchestration.
// GET and HEAD may omit the manager, but an explicit target must always match.
func (p workspaceConfigPort) CheckTarget(w http.ResponseWriter, r *http.Request) bool {
	return p.s.settingsTarget(w, r, r.Method != http.MethodGet && r.Method != http.MethodHead)
}

// WriteError preserves the details clients need to resolve configuration conflicts.
// A stale notes edit returns the current notes and revision with the 409 response.
func (p workspaceConfigPort) WriteError(w http.ResponseWriter, err error) {
	var notes *directionowner.NotesChanged
	var naming workspacenaming.Problem
	switch {
	case errors.Is(err, directionowner.ErrNoDirection):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, errDirectionInvalid), errors.Is(err, modapi.ErrWorkspaceConfigInvalid):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, directionowner.ErrConflict), errors.Is(err, settings.ErrProfileConflict):
		apierr.Write(w, http.StatusConflict, err)
	case errors.As(err, &notes):
		writeDirectionNotesError(w, err)
	case errors.As(err, &naming):
		namingError(w, err)
	default:
		p.s.logf("workspace configuration: %v", err)
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
	}
}

func (p workspaceConfigPort) Profile(ctx context.Context) (modapi.WorkspaceProfile, error) {
	cfg, ok := p.s.savedSettings(ctx)
	if !ok {
		return modapi.WorkspaceProfile{}, errAssistantSettingsUnread
	}
	return workspaceProfile(p.Manager(), cfg), nil
}

func workspaceProfile(manager modapi.WorkspaceManagerID, cfg Settings) modapi.WorkspaceProfile {
	effective, _ := workspacenaming.Effective(cfg.WorkspaceRules, workspacenaming.Rules{})
	return modapi.WorkspaceProfile{
		Manager: manager, Rules: modapi.WorkspaceRules(cfg.WorkspaceRules), EffectiveRules: modapi.WorkspaceRules(effective),
		SystemDefaults: modapi.WorkspaceRules(workspacenaming.Defaults()), NamingVersion: workspacenaming.Version,
		Preference: modapi.WorkspacePreference(workspacePreferenceOf(cfg)),
	}
}

func (p workspaceConfigPort) EditProfile(ctx context.Context, edit modapi.WorkspaceProfileEdit) (modapi.WorkspaceProfile, error) {
	cfg, err := p.s.updateSettings(ctx, func(v *Settings) error { return editWorkspaceProfile(v, edit) })
	if err != nil {
		return modapi.WorkspaceProfile{}, err
	}
	p.s.settingsChanged(ctx)
	return workspaceProfile(p.Manager(), cfg), nil
}

func editWorkspaceProfile(cfg *Settings, edit modapi.WorkspaceProfileEdit) error {
	if len(edit.Rules) == 0 && edit.Preference == nil {
		return modapi.ErrWorkspaceConfigInvalid
	}
	if edit.Preference != nil && !validWorkspacePreference(string(*edit.Preference)) {
		return modapi.ErrWorkspaceConfigInvalid
	}
	rules, err := workspacenaming.Patch(cfg.WorkspaceRules, edit.Rules)
	if err != nil {
		return err
	}
	cfg.WorkspaceRules = rules
	if edit.Preference != nil {
		cfg.TaskWorkspacePreference = string(*edit.Preference)
	}
	return nil
}

func (p workspaceConfigPort) AttentionPrefs(ctx context.Context) (modapi.WorkspaceAttentionPrefs, error) {
	cfg, ok := p.s.savedSettings(ctx)
	if !ok {
		return modapi.WorkspaceAttentionPrefs{}, errAssistantSettingsUnread
	}
	return p.attentionPrefs(cfg), nil
}

func (p workspaceConfigPort) SaveAttentionPrefs(ctx context.Context, minutes int) (modapi.WorkspaceAttentionPrefs, error) {
	return p.saveAttentionPrefs(ctx, minutes, nil)
}

func (p workspaceConfigPort) saveAttentionPrefs(ctx context.Context, minutes int, expected *int) (modapi.WorkspaceAttentionPrefs, error) {
	if !slices.Contains(todosV2DigestWindowOptions, minutes) {
		return modapi.WorkspaceAttentionPrefs{}, modapi.ErrWorkspaceConfigInvalid
	}
	cfg, err := p.s.updateAttentionDigest(ctx, minutes, true, expected)
	if err != nil {
		return modapi.WorkspaceAttentionPrefs{}, err
	}
	p.s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
		Type: assistantwire.SettingsChangedEventType, Manager: p.Manager(),
	})
	return p.attentionPrefs(cfg), nil
}

func (p workspaceConfigPort) attentionPrefs(cfg Settings) modapi.WorkspaceAttentionPrefs {
	return modapi.WorkspaceAttentionPrefs{Manager: p.Manager(), DigestWindowMinutes: cfg.todosV2DigestWindowMinutes()}
}
