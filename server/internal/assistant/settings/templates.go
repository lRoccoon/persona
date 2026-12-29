package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Templates (#16772, docs/protocol/protocol.md "Templates"): a template is a named set of configuration the owner applies
// in one step from Settings › General › Templates. The apps apply its browser, navigation and extension parts through
// their own routes; its `settings` part is persona_settings keys, which only the manager can check and write. This route
// is that part: each item goes through the same setter persona_settings uses (its validation, its before → after words
// and its write), so a template can carry any of the assistant's own settings without a second copy of their rules.
//
// It is the owner's own action from the settings page (a full device, as every other settings write), so it takes no
// card; `dry_run` answers what each item would do first, and the app shows that before the owner applies it. Items run
// in order and independently: one that fails does not stop the rest, and each answers what happened to it.

// MaxTemplateSettings bounds one template's settings part.
const MaxTemplateSettings = 64

// Template setting statuses: what the item would do (change, unchanged) on a dry run, what it did (applied, unchanged,
// failed) otherwise, or why it was left alone (unsupported: not a setting this manager writes; not_allowed: excluded
// below; invalid: its setter refused the value).
const (
	TemplateStatusChange      = "change"
	TemplateStatusUnchanged   = "unchanged"
	TemplateStatusApplied     = "applied"
	TemplateStatusFailed      = "failed"
	TemplateStatusUnsupported = "unsupported"
	TemplateStatusNotAllowed  = "not_allowed"
	TemplateStatusInvalid     = "invalid"
)

// templateExcludedKeys are settings a template may not carry: they grant permissions, alter outbound safeguards,
// change spend/retention/autonomy hard red lines, or require dedicated owner approval cards / explicit confirmation,
// so they stay changes the owner makes one by one. IsTemplateExcluded also rejects every Tier3HardRedLine key
// (from SettingRiskTier) so future Tier 3 additions cannot be bypassed through templates.
var templateExcludedKeys = map[string]bool{
	DeliveryGateKey:                     true,
	DoneNeedsDeliveryKey:                true,
	ParkWatchAutoApproveKey:             true,
	OrchestrationPolicyKey:              true,
	PermissionTierKey:                   true,
	CrossSpaceBorrowKey:                 true,
	DiscoveredOptInKey:                  true,
	LaunchersHiddenKey:                  true,
	AutoApproveReversibleSettingsKey:    true,
	SpendingCapSettingToolKey:           true,
	WorkflowBudgetSettingToolKey:        true,
	RelayMaxHopsKey:                     true,
	"assistant.standing_authorizations": true,
	OwnerAliasesKey:                     true,
	"assistant.outbound_identity":       true,
	OutboundUserConfirmKey:              true,
	"assistant.outbound_privacy":        true,
	"assistant.outbound_compose_mode":   true,
	"assistant.outbound_doc_brief_mode": true,
	"assistant.agent_communication":     true,
	"assistant.inbox_automation":        true,
	"assistant.modules":                 true,
	db.ModulesSettingKey:                true,
	"assistant.recording_audio_days":    true,
	"assistant.recording_days":          true,
	"assistant.recording_text_days":     true,
	"assistant.minutes_days":            true,
	trustSettingKey:                     true,
}

// templateStoreError wraps a store/infrastructure error observed while preparing a template setting so
// IsTemplatePrepareFailure classifies it as failed rather than invalid.
type templateStoreError struct{ err error }

func (e templateStoreError) Error() string { return e.err.Error() }
func (e templateStoreError) Unwrap() error { return e.err }

// TemplateStoreError returns err wrapped as a storage/infrastructure failure during template setting preparation.
func TemplateStoreError(err error) error {
	if err == nil {
		return nil
	}
	return templateStoreError{err: err}
}

// IsTemplatePrepareFailure reports whether err from preparing a setting action is a storage, context, or
// infrastructure failure (status "failed") rather than a rejected setting value or action (status "invalid").
// It checks typed/sentinel failures first, then known store-unavailable diagnostics, and finally probes st for the
// target key or profile row so arbitrary underlying database errors stay classified as failed.
func IsTemplatePrepareFailure(ctx context.Context, st platform.Store, key string, err error, extraSentinels ...error) bool {
	if err == nil {
		return false
	}
	var storeErr templateStoreError
	if errors.As(err, &storeErr) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrProfileConflict) {
		return true
	}
	for _, sentinel := range extraSentinels {
		if sentinel != nil && errors.Is(err, sentinel) {
			return true
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "no database on this ") ||
		strings.Contains(msg, "needs persistent settings") ||
		strings.Contains(msg, "need persistent settings") ||
		strings.Contains(msg, "need a database") ||
		strings.Contains(msg, "needs a database") ||
		strings.Contains(msg, "durable storage") ||
		strings.Contains(msg, "atomic settings storage") ||
		strings.Contains(msg, "atomic settings store") {
		return true
	}
	// If the setter failed because the backing store could not read this key (or the profile row),
	// a direct probe reproduces the same underlying store error and classifies it as failed rather than invalid.
	if st != nil && key != "" {
		var raw json.RawMessage
		if _, readErr := st.Setting(ctx, key, &raw); readErr != nil && (errors.Is(err, readErr) || readErr.Error() == msg) {
			return true
		}
		if key != ProfileKey {
			if _, readErr := st.Setting(ctx, ProfileKey, &raw); readErr != nil && (errors.Is(err, readErr) || readErr.Error() == msg) {
				return true
			}
		}
	}
	return false
}

type templateSettingItem struct {
	Key    string          `json:"key"`
	Action string          `json:"action,omitempty"` // set (the default), add or remove, as the setting takes
	Value  json.RawMessage `json:"value"`
}

type templateSettingsRequest struct {
	Settings []templateSettingItem `json:"settings"`
	DryRun   bool                  `json:"dry_run"`
}

type templateSettingResult struct {
	Key    string `json:"key"`
	Action string `json:"action"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status"`
	// Text is the change in the owner's words (the card persona_settings would show) for change, or what the setter
	// said for applied and unchanged.
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

// TemplateAction runs one prepared template setting item: unchanged when apply is nil, preview on dry run, write otherwise.
type TemplateAction struct {
	title   string
	summary string
	card    func(i18n.Lang) string
	apply   func(context.Context) (string, error)
}

// NewTemplateAction builds a prepared template setting action for TemplateRoutes.
func NewTemplateAction(title, summary string, card func(i18n.Lang) string, apply func(context.Context) (string, error)) TemplateAction {
	return TemplateAction{title: title, summary: summary, card: card, apply: apply}
}

// TemplateHost connects POST /api/v1/templates/settings to the manager's persona_settings setters.
type TemplateHost interface {
	Lang(context.Context) i18n.Lang
	PrepareTemplateSetting(ctx context.Context, key, action string, value json.RawMessage, l i18n.Lang) (actionPlan TemplateAction, found bool, invalid bool, err error)
}

// TemplateRoutes registers POST /api/v1/templates/settings.
func TemplateRoutes(handle func(string, http.HandlerFunc), h TemplateHost) {
	handle(assistantwire.RouteTemplateSettings, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may apply a template"))
			return
		}
		var body templateSettingsRequest
		if err := reqbody.Decode(w, r, &body, 256<<10); err != nil || body.Settings == nil {
			reqbody.WriteErr(w, err, errors.New("settings is required"))
			return
		}
		if len(body.Settings) > MaxTemplateSettings {
			apierr.Write(w, http.StatusBadRequest, errors.New("a template carries at most 64 settings"))
			return
		}
		ctx := r.Context()
		l := h.Lang(ctx)
		results := make([]templateSettingResult, 0, len(body.Settings))
		for _, item := range body.Settings {
			results = append(results, runTemplateSetting(ctx, h, item, body.DryRun, l))
		}
		apierr.WriteJSON(w, map[string]any{"results": results, "dry_run": body.DryRun})
	})
}

// OwnSettingCardTitle returns the localized approval-card title for a managed setting.
func OwnSettingCardTitle(key, fallbackTitle string, cardTitle func(i18n.Lang) string, l i18n.Lang) string {
	if cardTitle != nil {
		return cardTitle(l)
	}
	if k := CardTitleKey(key); k != "" {
		return i18n.T(l, "assistant-settings_tool."+k)
	}
	return fallbackTitle
}

// MissingManagedSettingError reports a known reason why a managed setting key is absent, or nil when it is simply
// unknown. k supplies the loaded module registrations so a compiled-but-off module's registered key answers the same
// "module is off" as the legacy module keys.
func MissingManagedSettingError(k *kernel.Kernel, key string, errUIUnavailable, errNoDirection error) error {
	switch {
	case key == UIPlacementsKey:
		return errUIUnavailable
	}
	if _, ok := DirectionPromptID(key); ok {
		return errNoDirection
	}
	if _, ok := DirectionAutoReviewPolicyID(key); ok {
		return errNoDirection
	}
	if err := MissingModuleSetting(key); err != nil {
		return err
	}
	return RegisteredSettingUnavailable(k, key)
}

// IsTemplateExcluded reports whether a template may never carry key.
// It rejects explicit denylist keys, direction prompts, and every Tier3HardRedLine key from SettingRiskTier
// (including aliases and sensitive keys) so future Tier 3 safeguards cannot be bypassed through templates.
func IsTemplateExcluded(key string) bool {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return false
	}
	canonical := ManagerKey(trimmed)
	lower := strings.ToLower(canonical)
	if _, directionPrompt := DirectionPromptID(lower); directionPrompt {
		return true
	}
	if templateExcludedKeys[canonical] || templateExcludedKeys[lower] || templateExcludedKeys[BatchConflictGroup(lower)] {
		return true
	}
	return SettingRiskTier(canonical, "set", false, true) == Tier3HardRedLine
}

func runTemplateSetting(ctx context.Context, h TemplateHost, item templateSettingItem, dryRun bool, l i18n.Lang) templateSettingResult {
	res := templateSettingResult{Key: item.Key, Action: item.Action}
	if res.Action == "" {
		res.Action = "set"
	}
	if IsTemplateExcluded(item.Key) {
		res.Status = TemplateStatusNotAllowed
		return res
	}
	if !slices.Contains([]string{"set", "add", "remove"}, res.Action) {
		_, found, _, err := h.PrepareTemplateSetting(ctx, item.Key, "", nil, l)
		switch {
		case err != nil:
			res.Status, res.Error = TemplateStatusFailed, err.Error()
		case !found:
			res.Status = TemplateStatusUnsupported
		default:
			res.Status, res.Error = TemplateStatusInvalid, "action must be set, add or remove"
		}
		return res
	}
	plan, found, invalid, err := h.PrepareTemplateSetting(ctx, item.Key, res.Action, item.Value, l)
	switch {
	case err != nil && !invalid:
		res.Title = plan.title
		res.Status, res.Error = TemplateStatusFailed, err.Error()
	case !found:
		res.Status = TemplateStatusUnsupported
	case invalid:
		res.Title = plan.title
		res.Status, res.Error = TemplateStatusInvalid, err.Error()
	case plan.apply == nil:
		res.Title = plan.title
		res.Status, res.Text = TemplateStatusUnchanged, plan.summary
	case dryRun:
		res.Title = plan.title
		if plan.card != nil {
			res.Text = plan.card(l)
		}
		res.Status = TemplateStatusChange
	default:
		res.Title = plan.title
		text, applyErr := plan.apply(ctx)
		if applyErr != nil {
			res.Status, res.Error = TemplateStatusFailed, applyErr.Error()
			return res
		}
		res.Status, res.Text = TemplateStatusApplied, text
	}
	return res
}
