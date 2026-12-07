package extmgr

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

// botConfigure retains only what the localized pairing hint needs, never the platform's raw error text.
// It belongs to the saved credentials and survives pairing-code renewal and manager restarts.
type botConfigure struct {
	Issue      botcard.ConfigureIssue `json:"issue,omitempty"`
	Configured bool                   `json:"configured,omitempty"`
}

var errBotSettingsSave = i18n.Err("hub-bots.settings_save_failed")

// botConfigureReceipt is private to the request that committed credentials. It is never sent or persisted.
type botConfigureReceipt struct {
	appID, secretEnc, domain string
	pairLifecycle            uint64
}

// botConfigureReceiptLocked captures a receipt while the successful settings commit still holds b.mu.
func (h *Manager) botConfigureReceiptLocked() botConfigureReceipt {
	b := &h.bots
	return botConfigureReceipt{b.set.AppID, b.set.SecretEnc, b.set.Domain, b.pairLifecycle}
}

func (r botConfigureReceipt) currentLocked(b *botHub) bool {
	return r.appID != "" && r.secretEnc != "" && b.set.AppID == r.appID && b.set.SecretEnc == r.secretEnc && b.set.Domain == r.domain && b.pairLifecycle == r.pairLifecycle && b.set.Owner == nil
}

// configureBotForPairing runs only for the exact saved receipt, before and after the remote call.
func (h *Manager) configureBotForPairing(ctx context.Context, receipt botConfigureReceipt) error {
	b := &h.bots
	b.mu.Lock()
	current := receipt.currentLocked(b)
	b.mu.Unlock()
	if !current {
		return nil
	}
	secret, err := h.openKey(receipt.secretEnc)
	if err != nil {
		return errBotSettingsSave
	}
	if !botport.Available(h.modules()) {
		return botport.ErrUnavailable
	}
	rep := botport.New(receipt.appID, secret, receipt.domain).AutoConfigure(ctx)
	if rep.Detail != "" {
		h.logf("bots: auto-configure: %s", rep.Detail)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !receipt.currentLocked(b) {
		return nil
	}
	previous := b.set.Configure
	b.set.Configure = nil
	if !rep.Skipped {
		b.set.Configure = &botConfigure{Issue: rep.Issue, Configured: rep.Configured}
	}
	if err := h.saveBotSettingsLocked(); err != nil {
		b.set.Configure = previous
		return errBotSettingsSave
	}
	return nil
}

// clearBotConfigureOnChangeLocked compares the actual commit-time credentials, not the snapshot taken before
// validation: another save may have committed while that network request was pending. b.mu is held.
func (h *Manager) clearBotConfigureOnChangeLocked(next FeishuBotSettings) {
	cur := &h.bots.set
	if cur.Configure == nil {
		return
	}
	if next.AppID == cur.AppID && next.Domain == cur.Domain {
		previous, previousErr := h.openKey(cur.SecretEnc)
		incoming, incomingErr := h.openKey(next.SecretEnc)
		if previousErr == nil && incomingErr == nil && previous == incoming {
			return
		}
	}
	cur.Configure = nil
}

// postBotMeetingConfigure handles POST /api/v1/bots/feishu/meetings/configure: an owner-triggered
// application PATCH + publish to add meeting scopes and events to an already-paired bot.
func (h *Manager) postBotMeetingConfigure(w http.ResponseWriter, r *http.Request) {
	if err := h.loadBotSettings(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if !botport.Available(h.modules()) {
		writeErr(w, http.StatusServiceUnavailable, botport.ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := h.configureBotMeeting(ctx)
	if err != nil {
		code := http.StatusServiceUnavailable
		if errors.Is(err, errBotOff) {
			code = http.StatusConflict
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, res)
}

func (h *Manager) configureBotMeeting(ctx context.Context) (larkmeetingwire.ConfigureResult, error) {
	api, _ := h.botAPI()
	if api == nil {
		return larkmeetingwire.ConfigureResult{}, errBotOff
	}
	rep := api.ConfigureMeeting(ctx)
	if rep.Detail != "" {
		h.logf("bots: configure meetings: %s", rep.Detail)
	}
	lang := h.botLang(ctx)
	consoleBase := botcard.ConsoleURL(api.Domain())
	res := larkmeetingwire.ConfigureResult{
		OK:               !rep.Skipped && rep.Configured && rep.Published && rep.Issue == botcard.IssueNone,
		Configured:       rep.Configured,
		Published:        rep.Published,
		Skipped:          rep.Skipped,
		VersionID:        larkmeetingwire.VersionID(rep.VersionID),
		Issue:            larkmeetingwire.ConfigureIssue(rep.Issue),
		ApplyURL:         larkmeetingwire.ApplyURL(consoleBase, api.AppID()),
		MaterialApplyURL: larkmeetingwire.MaterialApplyURL(consoleBase, api.AppID()),
		ConsoleURL:       botcard.AppConsoleURL(api.Domain(), api.AppID()),
	}
	if !res.OK {
		res.Reason = meetingConfigureReason(lang, rep)
	}
	detail := map[string]any{
		"ok":         res.OK,
		"configured": res.Configured,
		"published":  res.Published,
	}
	if res.Skipped {
		detail["skipped"] = true
	}
	if res.Issue != larkmeetingwire.IssueNone {
		detail["issue"] = string(res.Issue)
	}
	h.auditBot(ctx, botRecord{action: auditBotMeetingConfigure, detail: detail})
	return res, nil
}

func meetingConfigureReason(lang i18n.Lang, rep botcard.ConfigureReport) string {
	if rep.Skipped {
		return i18n.T(lang, "hub-bots.meeting_config_skipped")
	}
	switch rep.Issue {
	case botcard.IssuePatchScope:
		return i18n.T(lang, "hub-bots.meeting_config_patch_scope")
	case botcard.IssueUnderReview:
		return i18n.T(lang, "hub-bots.meeting_config_under_review")
	case botcard.IssueBotCapability:
		return i18n.T(lang, "hub-bots.meeting_config_bot_capability")
	case botcard.IssueNotSelfBuilt, botcard.IssueIncompatible:
		return i18n.T(lang, "hub-bots.meeting_config_incompatible")
	default:
		return i18n.T(lang, "hub-bots.meeting_config_unreachable")
	}
}
