package models

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ModelProfileBindingsCardDiff is what a settings approval card shows of a change to model profile id's bindings (#29493):
// a group per changed purpose or launcher field, the last with the save-only note; nil for a change it does not cover,
// which keeps the card's ordinary summary. It moved here from the assistant root (#7891).
func ModelProfileBindingsCardDiff(l i18n.Lang, id string, beforeProfile, afterProfile ModelProfile, changed []string) *settings.CardDiff {
	profile := afterProfile.Name
	if profile == "" {
		profile = id
	}
	var groups []settings.CardDiffGroup
	for _, field := range changed {
		switch {
		case strings.HasPrefix(field, "purposes."):
			purpose := strings.TrimPrefix(field, "purposes.")
			before, hadBefore := beforeProfile.Purposes[purpose]
			after, hasAfter := afterProfile.Purposes[purpose]
			group := settings.CardDiffGroup{Title: profile + " · " + purpose, Fields: bindingCardFields(l, before, after)}
			beforeMode, afterMode := bindingCardMode(l, before, hadBefore), bindingCardMode(l, after, hasAfter)
			if beforeMode != afterMode {
				group.Fields = append([]settings.CardDiffField{settings.DiffField(settings.DiffLabel(l, "binding"), beforeMode, afterMode)}, group.Fields...)
			}
			groups = append(groups, group)
		case strings.HasPrefix(field, "launchers."):
			remainder := strings.TrimPrefix(field, "launchers.")
			name, label := launcherCardField(remainder, beforeProfile)
			if name == "" {
				return nil
			}
			if label == "" {
				label = settings.DiffLabel(l, "binding")
			}
			before, after := ModelProfileCardValues(l, field, beforeProfile, afterProfile)
			groups = append(groups, settings.CardDiffGroup{Title: profile + " · " + name, Fields: []settings.CardDiffField{
				settings.DiffField(strings.ReplaceAll(label, "_", " "), before, after),
			}})
		default:
			// The ordinary summary remains available for a proposal this projection does not cover.
			return nil
		}
	}
	if len(groups) > 0 {
		groups[len(groups)-1].Note = i18n.T(l, "assistant-settings_tool.model_profile_save_only")
	}
	return settings.NewCardDiff(l, groups)
}

func bindingCardMode(l i18n.Lang, binding assistantwire.ModelBinding, exists bool) string {
	switch {
	case !exists:
		return i18n.T(l, "assistant-settings_tool.none")
	case binding == (assistantwire.ModelBinding{}):
		return i18n.T(l, "assistant-settings_tool.model_binding_default")
	default:
		return settings.DiffLabel(l, "configured")
	}
}

func bindingCardFields(l i18n.Lang, before, after assistantwire.ModelBinding) []settings.CardDiffField {
	var fields []settings.CardDiffField
	for _, field := range []struct{ label, old, next string }{
		{"provider", before.Provider, after.Provider},
		{"model", before.Model, after.Model},
		{"effort", before.Effort, after.Effort},
		{"permission", before.PermissionMode, after.PermissionMode},
		{"profile", before.ConfigDir, after.ConfigDir},
		{"planner", before.Orchestrator.Planner, after.Orchestrator.Planner},
		{"executor", before.Orchestrator.Executor, after.Orchestrator.Executor},
	} {
		if field.old == field.next {
			continue
		}
		old, next := settings.DiffDefault(l, field.old), settings.DiffDefault(l, field.next)
		switch field.label {
		case "permission":
			old, next = settings.DiffPermission(l, field.old), settings.DiffPermission(l, field.next)
		case "effort":
			old, next = settings.DiffEffort(l, field.old), settings.DiffEffort(l, field.next)
		}
		fields = append(fields, settings.DiffField(settings.DiffLabel(l, field.label), old, next))
	}
	return fields
}
