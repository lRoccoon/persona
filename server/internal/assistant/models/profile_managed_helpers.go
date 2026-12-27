package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsAPILauncher reports whether launcher name is a Persona-managed metered API provider (Kind == "api")
// or a composite fallback provider reaching any metered API target.
func (c *Component) IsAPILauncher(ctx context.Context, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	stored := c.StoredLaunchers(ctx)
	for _, l := range stored {
		if l.Name != name {
			continue
		}
		if l.Kind == "api" {
			return true
		}
		if l.Kind == proto.KindFallback {
			for _, t := range fallback.Expand(managedLaunchersOf(stored), name, "", "") {
				if strings.HasPrefix(t.Provider, "legacy.") {
					return true
				}
				if ln, ok := strings.CutPrefix(t.Provider, "launcher."); ok && slices.ContainsFunc(stored, func(s StoredLauncher) bool {
					return s.Name == ln && (s.Kind == "api" || (MessagesAPI(s.API) && s.LaunchBaseURL() != ""))
				}) {
					return true
				}
			}
		}
		return false
	}
	return false
}

// IsAPIProvider reports whether providerID refers to a metered API provider (legacy.* or Kind == "api").
func (c *Component) IsAPIProvider(ctx context.Context, providerID string) bool {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return false
	}
	if strings.HasPrefix(providerID, "legacy.") {
		return true
	}
	if name, ok := strings.CutPrefix(providerID, "launcher."); ok {
		return c.IsAPILauncher(ctx, name)
	}
	for _, p := range c.ModelProviders(ctx) {
		if p.ID == providerID && p.Kind == "api" {
			return true
		}
	}
	return false
}

// LauncherAPIWarning evaluates BindingAPIWarning for a launcher name and optional model ID.
func (c *Component) LauncherAPIWarning(ctx context.Context, launcher, model string) string {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return ""
	}
	return c.BindingAPIWarning(ctx, "api", assistantwire.ModelBinding{Provider: "launcher." + launcher, Model: model})
}

type managedProfilePurposeInput struct {
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	PermissionMode string `json:"permission_mode"`
}

// DecodeManagedProfileJSON decodes a strict managed profile JSON object while rejecting forbidden credential fields.
func DecodeManagedProfileJSON(raw json.RawMessage, dst any) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if top == nil {
		return errors.New("value must be a JSON object")
	}
	if err := CheckForbiddenProfilePayload(top); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// ParseManagedPurpose parses one purpose binding patch value for model_profiles.bindings.
func ParseManagedPurpose(raw json.RawMessage) (assistantwire.ModelBinding, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return assistantwire.ModelBinding{}, nil
	}
	var in managedProfilePurposeInput
	if err := DecodeManagedProfileJSON(raw, &in); err != nil {
		return assistantwire.ModelBinding{}, err
	}
	if strings.Contains(in.Provider, " ") || in.Model != "" && !proto.ValidModelID(in.Model) {
		return assistantwire.ModelBinding{}, errors.New("purpose provider or model is not a valid identifier")
	}
	return assistantwire.ModelBinding{Provider: in.Provider, Model: in.Model, Effort: in.Effort, PermissionMode: in.PermissionMode}, nil
}

// ParseManagedLauncher returns nil for removal and a non-nil field patch for any object, including {}.
func ParseManagedLauncher(raw json.RawMessage) (*LauncherModels, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, nil
	}
	if err := CheckForbiddenObjectKeys(fields); err != nil {
		return nil, err
	}
	var out LauncherModels
	known := LauncherModelFields(&out, nil)
	for name, rawValue := range fields {
		i := slices.IndexFunc(known, func(f LauncherField) bool { return f.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("unknown launcher model field %q", name)
		}
		if bytes.Equal(bytes.TrimSpace(rawValue), []byte("null")) {
			*known[i].Set = ProfileValue("")
			continue
		}
		var value string
		if err := json.Unmarshal(rawValue, &value); err != nil {
			return nil, fmt.Errorf("launcher field %s must be a string or null: %w", name, err)
		}
		if !validManagedLauncherValue(name, value) {
			return nil, fmt.Errorf("launcher field %s has an invalid model identifier", name)
		}
		*known[i].Set = ProfileValue(value)
	}
	return &out, nil
}

func validManagedLauncherValue(name, value string) bool {
	return name == "effort" || value == "" || proto.ValidModelID(value)
}

// ModelProfileCardChange formats one changed field of a model profile for approval cards and audit summaries.
func ModelProfileCardChange(l i18n.Lang, id, field string, before, after ModelProfile) string {
	beforeText, afterText := ModelProfileCardValues(l, field, before, after)
	return i18n.T(l, "assistant-settings_tool.change_model_binding", i18n.Args{"profile": id, "field": field, "before": beforeText, "after": afterText})
}

// ModelProfileCardValues represents absent and launcher-default values consistently in both approval layouts.
func ModelProfileCardValues(l i18n.Lang, field string, before, after ModelProfile) (string, string) {
	beforeText, afterText := "(unknown)", "(unknown)"
	switch {
	case strings.HasPrefix(field, "purposes."):
		purpose := strings.TrimPrefix(field, "purposes.")
		beforeText, afterText = bindingCardText(l, before.Purposes, purpose), bindingCardText(l, after.Purposes, purpose)
	case strings.HasPrefix(field, "launchers."):
		remainder := strings.TrimPrefix(field, "launchers.")
		name, nameField := launcherCardField(remainder, before)
		if nameField == "" {
			return "{}", i18n.T(l, "assistant-settings_tool.none")
		}
		if name != "" {
			beforeText = launcherCardText(l, before.Launchers, name, nameField)
			afterText = launcherCardText(l, after.Launchers, name, nameField)
		}
	case strings.HasPrefix(field, "tiers."):
		name := strings.TrimPrefix(field, "tiers.")
		a, aok := before.Tiers[name]
		b, bok := after.Tiers[name]
		beforeText, afterText = settings.TierCardText(l, mapTierPtr(a, aok)), settings.TierCardText(l, mapTierPtr(b, bok))
	case field == "name":
		beforeText, afterText = before.Name, after.Name
	case field == "description":
		beforeText, afterText = before.Description, after.Description
	}
	return beforeText, afterText
}

func mapTierPtr(t ModelTier, ok bool) *ModelTier {
	if !ok {
		return nil
	}
	return &t
}

func bindingCardText(l i18n.Lang, bindings map[string]assistantwire.ModelBinding, id string) string {
	b, ok := bindings[id]
	if !ok {
		return i18n.T(l, "assistant-settings_tool.none")
	}
	if b == (assistantwire.ModelBinding{}) {
		return i18n.T(l, "assistant-settings_tool.model_binding_default")
	}
	raw, _ := json.Marshal(b)
	return string(raw)
}

// An empty legacy entry has only a presence change, with no field suffix. Names can contain dots.
func launcherCardField(path string, before ModelProfile) (string, string) {
	if old, ok := before.Launchers[path]; ok && old == (LauncherModels{}) {
		return path, ""
	}
	if dot := strings.LastIndexByte(path, '.'); dot > 0 {
		return path[:dot], path[dot+1:]
	}
	return "", ""
}

func launcherCardText(l i18n.Lang, launchers map[string]LauncherModels, name, field string) string {
	m, ok := launchers[name]
	if !ok {
		return i18n.T(l, "assistant-settings_tool.none")
	}
	for _, f := range LauncherModelFields(&m, nil) {
		if f.Name != field {
			continue
		}
		if *f.Set == nil {
			return i18n.T(l, "assistant-settings_tool.none")
		}
		if **f.Set == "" {
			return i18n.T(l, "assistant-settings_tool.model_launcher_default")
		}
		return **f.Set
	}
	return i18n.T(l, "assistant-settings_tool.none")
}

// ModelGroupProviderValue validates a persona_settings model_config.<group> provider ID string.
func ModelGroupProviderValue(v json.RawMessage) (string, error) {
	var provider string
	if len(v) == 0 || json.Unmarshal(v, &provider) != nil || strings.TrimSpace(provider) != provider || provider == "" || len(provider) > 512 || strings.ContainsAny(provider, "\r\n\x00") {
		return "", errors.New("value must be one provider ID string from get's purpose.provider_ids")
	}
	return provider, nil
}

// modelGroupProviders is the provider view persona_settings uses for model_config groups. ModelProviders keeps
// Models as the durable checked selection (the pre-catalog contract #25509); a managed gateway's ready sync catalog
// is the full compatible universe, so it is merged into the advertised rows here without changing the checked-set
// semantics of the Model Settings UI. The GET view always merges the catalog, including for a gateway whose durable
// selection is empty (passthrough): there the catalog is shown as recommendations and metadata.
func (c *Component) modelGroupProviders(ctx context.Context) []ModelProvider {
	return c.modelGroupProvidersWithCatalog(ctx, true)
}

// modelGroupEditProviders is the provider universe for strict group edits. It matches modelGroupProviders except for
// a managed gateway whose durable selection is empty: that empty selection means passthrough, so its synced catalog
// stays a recommendation and is not turned into a hard allow-list. Leaving Models empty makes the background-group
// model validator defer to generic validation, which still admits a custom or undiscovered id the gateway serves.
// A gateway with a non-empty durable selection keeps the checked-plus-catalog strict union.
func (c *Component) modelGroupEditProviders(ctx context.Context) []ModelProvider {
	return c.modelGroupProvidersWithCatalog(ctx, false)
}

func (c *Component) modelGroupProvidersWithCatalog(ctx context.Context, mergeEmptySelection bool) []ModelProvider {
	providers := c.ModelProviders(ctx)
	stored, _ := c.StoredLaunchersKnown(ctx)
	catalogRows := make(map[string][]proto.ProviderModel, len(stored))
	for _, l := range stored {
		// A persisted catalog is written only after a successful bounded sync; SyncedAt zero means it never synced.
		if l.GatewayCatalog == nil || l.GatewayCatalog.SyncedAt.IsZero() || len(l.GatewayCatalog.Models) == 0 {
			continue
		}
		rows, _ := reconcileGatewayCatalog(l, nil)
		if len(rows) > 0 {
			catalogRows[l.Name] = rows
		}
	}
	for i := range providers {
		name, ok := strings.CutPrefix(providers[i].ID, "launcher.")
		if !ok {
			continue
		}
		if rows, ok := catalogRows[name]; ok {
			// Empty durable selection is passthrough. In the strict edit view do not fill it with the catalog.
			if len(providers[i].Models) == 0 && !mergeEmptySelection {
				continue
			}
			providers[i].Models = mergeProviderModelUniverse(providers[i].Models, rows)
		}
	}
	return providers
}

// mergeProviderModelUniverse unions the durable checked rows with the reconciled synced catalog rows. Checked rows
// keep their order first; catalog-only rows follow. Empty ids are dropped and exact duplicate ids collapse to one
// row, so a model present in both lists is advertised once.
func mergeProviderModelUniverse(selected, catalog []proto.ProviderModel) []proto.ProviderModel {
	seen := make(map[string]struct{}, len(selected)+len(catalog))
	out := make([]proto.ProviderModel, 0, len(selected)+len(catalog))
	add := func(m proto.ProviderModel) {
		if m.ID == "" {
			return
		}
		if _, ok := seen[m.ID]; ok {
			return
		}
		seen[m.ID] = struct{}{}
		out = append(out, m)
	}
	for _, m := range selected {
		add(m)
	}
	for _, m := range catalog {
		add(m)
	}
	return out
}

// ModelGroupSetting is the purpose and its compatible providers as shown by persona_settings.
func (c *Component) ModelGroupSetting(ctx context.Context, id string) (string, error) {
	providers := c.modelGroupProviders(ctx)
	p, err := c.ModelPurpose(ctx, id, providers)
	if err != nil {
		return "", err
	}
	compatible := make([]ModelProvider, 0, len(p.ProviderIDs))
	for _, provider := range providers {
		if slices.Contains(p.ProviderIDs, provider.ID) {
			compatible = append(compatible, provider)
		}
	}
	p = p.Localized(c.RequestCtxLang(ctx))
	raw, err := json.Marshal(map[string]any{"key": ModelKey(id), "purpose": p, "providers": compatible})
	return string(raw), err
}

// ModelGroupProviderChoice validates that provider id is configured and compatible with purpose p.
func ModelGroupProviderChoice(p ModelPurpose, providers []ModelProvider, id string) (ModelProvider, error) {
	for _, provider := range providers {
		if provider.ID == id && slices.Contains(p.ProviderIDs, id) {
			return provider, nil
		}
	}
	choices := strings.Join(p.ProviderIDs, ", ")
	if choices == "" {
		choices = "(none configured)"
	}
	return ModelProvider{}, fmt.Errorf("%q is not a valid provider for %s; valid configured providers: %s", id, ModelKey(p.ID), choices)
}

// ModelGroupCardBinding renders a model group binding line for approval cards.
func ModelGroupCardBinding(l i18n.Lang, b assistantwire.ModelBinding) string {
	provider, model := b.Provider, b.Model
	if provider == "" {
		provider = i18n.T(l, "assistant-settings_tool.none")
	}
	if model == "" {
		model = i18n.T(l, "assistant-settings_tool.none")
	}
	text := provider + " · " + model
	if b.Effort != "" {
		text += " · effort=" + b.Effort
	}
	return text
}

// ModelGroupCardText formats the approval summary for changing or clearing a model group override.
func ModelGroupCardText(l i18n.Lang, purposeID string, beforeB, afterB assistantwire.ModelBinding, inheritedBefore, inheritedAfter bool, apiWarning string) string {
	describe := func(b assistantwire.ModelBinding, inherited bool) string {
		binding := ModelGroupCardBinding(l, b)
		if inherited {
			return binding + " (" + i18n.T(l, "assistant-settings_tool.model_group_inherited") + ")"
		}
		return binding + " (" + i18n.T(l, "assistant-settings_tool.model_group_explicit") + ")"
	}
	args := i18n.Args{
		"purpose": PurposeName(l, purposeID) + " (" + ModelKey(purposeID) + ")",
		"before":  describe(beforeB, inheritedBefore),
		"after":   describe(afterB, inheritedAfter),
	}
	var text string
	if inheritedAfter {
		text = i18n.T(l, "assistant-settings_tool.restore_model_group_default", args)
	} else {
		text = i18n.T(l, "assistant-settings_tool.change_model_group_provider", args)
	}
	if apiWarning != "" {
		text += "\n\n" + i18n.T(l, "assistant-models.claude_api_warning")
	}
	return text
}
