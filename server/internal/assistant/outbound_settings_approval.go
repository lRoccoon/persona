package assistant

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/appointments"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistant/tonecardstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const outboundSettingsCardPrefix = "ix_outbound_settings_"
const toneProposalCardPrefix = tonecards.ProposalCardPrefix // a tone card proposal (tonecards), the same kind of card
const outboundSettingsCardTTL = 24 * time.Hour

var errOutboundSettingsChanged = i18n.Err("assistant-outbound.settings_changed")
var errOwnerCardsBusy = errors.New("too many pending outward-message approvals")

type outboundSettingsProposal struct {
	AgentCommunication *bool                 `json:"agent_communication,omitempty"`
	Identity           string                `json:"identity,omitempty"`
	Privacy            string                `json:"privacy,omitempty"`
	Before             string                `json:"before,omitempty"`
	Revision           int64                 `json:"revision"`
	Scope              *MessageAuthorization `json:"scope,omitempty"`
}

type outboundSettingsStore interface {
	FinishSettingInteraction(context.Context, string, string, proto.Resolution, *db.ApprovedSetting) (string, error)
}

func outboundSettingsCard(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission && ix.ToolName == "persona_settings" && ix.Resumable && ix.MachineID == "" && ix.SessionID == "" && ownerSettingsCardID(ix.ID)
}

func ownerSettingsCardID(id string) bool {
	return strings.HasPrefix(id, outboundSettingsCardPrefix) || strings.HasPrefix(id, toneProposalCardPrefix) || strings.HasPrefix(id, appointments.CardPrefix)
}

func (p outboundSettingsProposal) standingChange(before StandingAuthorizations, now time.Time) (StandingAuthorizations, error) {
	scope, _ := json.Marshal(p.Scope)
	grant := StandingAuthorization{Actions: []string{"send"}, Conditions: []string{},
		Quote: "Allow automatic messages within this exact scope: " + string(scope), Source: "settings", Reversible: true, Messages: p.Scope}
	in := StandingAuthorizations{Revision: p.Revision, Authorizations: append(before.Authorizations, grant)}
	return prepareStandingChange(before, in, now)
}

func (s *Service) outboundMessageRoutes() {
	s.handle("GET /api/v1/style/resolve", func(w http.ResponseWriter, r *http.Request) { // tone cards (tonecards)
		if !todoWriter(r) { // a full device, or an extension token the hub let through with style.read
			apierr.Write(w, http.StatusForbidden, cardbook.ErrOwnerOutbound)
			return
		}
		s.tonecards().ServeResolve(w, r)
	})
	s.handle("GET /api/v1/assistant/outbound-messages", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, cardbook.ErrOwnerOutbound)
			return
		}
		if id := r.URL.Query().Get("approval"); id != "" {
			s.outboundApprovalStatus(w, r, id)
			return
		}
		identity, err := s.outboundIdentity(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		enabled, err := s.agentCommunicationEnabled(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		result := map[string]any{"identity": identity, "agent_communication": enabled}
		if privacy, err := s.outboundPrivacyMode(r.Context()); err == nil {
			result["privacy"] = privacy
		}
		var latest proto.Interaction
		for _, ix := range fleetstate.UnclaimedRawCards(s.fleet.cards.Views()) {
			if outboundSettingsCard(ix) && strings.HasPrefix(ix.ID, outboundSettingsCardPrefix) && time.Now().Before(ix.ExpiresAt) && ix.CreatedAt.After(latest.CreatedAt) {
				latest = ix
			}
		}
		if latest.ID != "" {
			result["approval_id"] = latest.ID
		}
		apierr.WriteJSON(w, result)
	})
	s.handle("POST /api/v1/assistant/outbound-messages", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, cardbook.ErrOwnerOutbound)
			return
		}
		// Before is captured by the manager; it is never supplied by the client.
		var in struct {
			AgentCommunication *bool                 `json:"agent_communication"`
			Identity           string                `json:"identity"`
			Privacy            string                `json:"privacy"`
			Revision           int64                 `json:"revision"`
			Scope              *MessageAuthorization `json:"scope"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ix, err := s.createOutboundSettingsCard(r.Context(), outboundSettingsProposal{AgentCommunication: in.AgentCommunication, Identity: in.Identity, Privacy: in.Privacy, Revision: in.Revision, Scope: in.Scope})
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errStandingConflict) {
				status = http.StatusConflict
			}
			apierr.Write(w, status, err)
			return
		}
		if ix.ID == "" {
			apierr.WriteJSON(w, map[string]string{"status": "unchanged"})
			return
		}
		s.tellApps(ix)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"approval_id": ix.ID, "status": "pending"})
	})
}

func (s *Service) createOutboundSettingsCard(ctx context.Context, proposal outboundSettingsProposal) (proto.Interaction, error) {
	var ix proto.Interaction
	if _, ok := s.store().(outboundSettingsStore); !ok || s.fleetStore() == nil {
		return ix, errors.New("outward-message approvals need persistent settings")
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	now, lang := time.Now().UTC(), s.lang(ctx)
	var summary string
	var decisionClass proto.DecisionClass
	if proposal.AgentCommunication != nil {
		if proposal.Privacy != "" || proposal.Scope != nil || proposal.Identity != "" {
			return ix, errors.New("only one setting may change")
		}
		before, err := s.agentCommunicationEnabled(ctx)
		if err != nil || before == *proposal.AgentCommunication {
			return ix, err
		}
		proposal.Before = fmt.Sprint(before)
		summary = i18n.T(lang, "assistant-agent_communication.setting_change", i18n.Args{"enabled": fmt.Sprint(*proposal.AgentCommunication)})
		decisionClass = proto.DecisionOutward
	} else if proposal.Privacy != "" {
		if proposal.Scope != nil || proposal.Identity != "" || !validOutboundPrivacyMode(proposal.Privacy) {
			return ix, errors.New("invalid outbound privacy setting proposal")
		}
		before, err := s.outboundPrivacyMode(ctx)
		if err != nil || before == proposal.Privacy {
			return ix, err
		}
		proposal.Before = before
		summary = outboundPrivacyChange(lang, before, proposal.Privacy)
		decisionClass = proto.SettingDecisionClass(outboundPrivacyKey, "set", false)
	} else if proposal.Scope == nil {
		if !validMessageIdentity(proposal.Identity) {
			return ix, errors.New("identity must be bot or user")
		}
		before, err := s.outboundIdentity(ctx)
		if err != nil || before == proposal.Identity {
			return ix, err
		}
		proposal.Before = before
		summary = i18n.T(lang, "assistant-outbound.identity_change", i18n.Args{"identity": i18n.T(lang, "assistant-outbound."+proposal.Identity)})
		decisionClass = proto.SettingDecisionClass(outboundIdentityKey, "set", false)
	} else {
		before, err := s.standingAuthorizations(ctx)
		if err != nil {
			return ix, err
		}
		if _, err := proposal.standingChange(before, now); err != nil {
			return ix, err
		}
		summary = messageScopeText(lang, *proposal.Scope)
		decisionClass = proto.DecisionOutward
	}
	raw, err := json.Marshal(proposal)
	if err != nil {
		return ix, err
	}
	return s.ownerSettingsCard(ctx, outboundSettingsCardPrefix, summary, raw, decisionClass)
}

// ownerSettingsCard puts a persona_settings card only the owner answers (outboundSettingsCard) on the apps, kept for
// outboundSettingsCardTTL across restarts. An identical pending card is answered instead.
func (s *Service) ownerSettingsCard(ctx context.Context, prefix, summary string, raw json.RawMessage, decisionClass proto.DecisionClass) (proto.Interaction, error) {
	var ix proto.Interaction
	st, now := s.fleetStore(), time.Now().UTC()
	if _, ok := s.store().(outboundSettingsStore); !ok || st == nil {
		return ix, errors.New("outward-message approvals need persistent settings")
	}
	active := 0
	for _, v := range s.fleet.cards.Views() {
		if open := v.Ix(); outboundSettingsCard(open) && strings.HasPrefix(open.ID, prefix) && now.Before(open.ExpiresAt) { // each kind its own budget
			active++
			if !v.Claimed() && bytes.Equal(open.ToolInput, raw) {
				return open, nil
			}
		}
	}
	if active >= 64 || prefix != outboundSettingsCardPrefix && active >= 8 {
		return ix, errOwnerCardsBusy
	}
	ix = s.ownCard(ctx, proto.Interaction{ID: prefix + rand.Text(),
		Kind: proto.IxPermission, ToolName: "persona_settings", SessionTitle: "Persona", Summary: summary,
		ToolInput: raw, DecisionClass: decisionClass, CreatedAt: now, ExpiresAt: now.Add(outboundSettingsCardTTL), Resumable: true})
	if prefix == toneProposalCardPrefix {
		ix.RequiresReview = true
	}
	if err := st.InsertInteraction(ctx, ix); err != nil {
		return proto.Interaction{}, err
	}
	s.fleet.cards.RegisterOutlasting(cardbook.NewDraft(ix, time.Time{}), s.cardGraceOf(ix))
	return ix, nil
}

func (s *Service) resolveOutboundSettingsCard(ctx context.Context, id string, r proto.Resolution) error {
	if !devicewire.IsOwnerAnswer(ctx) {
		return cardbook.ErrOwnerOutbound
	}
	if r.SelectedSender != "" {
		return cardanswer.ErrInvalidSenderSelection
	}
	if r.Always || r.EditedText != "" || !(r.UserAllowed() || r.UserDenied() || r.Dismiss && r.Allow == nil) {
		return cardanswer.ErrInvalidEditedAnswer
	}
	// The click may finish even if this client disconnects while the database commits.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	ix, ok := s.pendingIx(id)
	if !ok || !outboundSettingsCard(ix) || !time.Now().Before(ix.ExpiresAt) {
		return cardanswer.ErrNotPending
	}
	st, ok := s.store().(outboundSettingsStore)
	if !ok {
		return errors.New("outward-message approvals need persistent settings")
	}
	answer := proto.Resolution{Allow: r.Allow, Dismiss: r.Dismiss}
	status, answer, err := s.commitToneProposal(ctx, ix, answer) // endStatus(answer), or a tone proposal's own end
	if err != nil {
		return err
	}
	var change *db.ApprovedSetting
	if answer.UserAllowed() && strings.HasPrefix(id, outboundSettingsCardPrefix) {
		var proposal outboundSettingsProposal
		if err := json.Unmarshal(ix.ToolInput, &proposal); err != nil {
			return err
		}
		if proposal.AgentCommunication != nil {
			before := proposal.Before == "true"
			change = &db.ApprovedSetting{Key: agentCommunicationKey, BeforeBoolean: &before, Value: *proposal.AgentCommunication}
		} else if proposal.Privacy != "" {
			if !validOutboundPrivacyMode(proposal.Privacy) || !validOutboundPrivacyMode(proposal.Before) {
				return cardbook.ErrOwnerOutbound
			}
			change = &db.ApprovedSetting{Key: outboundPrivacyKey, Before: proposal.Before, Default: privacyCombined, Value: proposal.Privacy}
		} else if proposal.Scope == nil {
			if !validMessageIdentity(proposal.Identity) || !validMessageIdentity(proposal.Before) {
				return cardbook.ErrOwnerOutbound
			}
			change = &db.ApprovedSetting{Key: outboundIdentityKey, Before: proposal.Before, Default: "bot", Value: proposal.Identity}
		} else {
			before, err := s.standingAuthorizations(ctx)
			if err != nil {
				return err
			}
			after, err := proposal.standingChange(before, time.Now())
			if errors.Is(err, errStandingConflict) {
				status = "failed"
			} else if err != nil {
				return err
			} else {
				change = &db.ApprovedSetting{Key: standingAuthorizationsKey, Revision: &proposal.Revision, Value: after}
			}
		}
	}
	outcome, err := st.FinishSettingInteraction(ctx, id, status, answer, change)
	if err != nil {
		return err
	}
	if outcome == "" {
		return cardanswer.ErrNotPending
	}
	s.finishInteraction(id)
	if outcome == "failed" {
		return errOutboundSettingsChanged
	}
	return nil
}

func (s *Service) outboundApprovalStatus(w http.ResponseWriter, r *http.Request, id string) {
	st := s.fleetStore()
	if !strings.HasPrefix(id, outboundSettingsCardPrefix) || st == nil {
		apierr.Write(w, http.StatusNotFound, cardanswer.ErrNotPending)
		return
	}
	status, answer, err := st.InteractionOutcome(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	switch status {
	case "resolved":
		status = "declined"
		if answer != nil && answer.UserAllowed() {
			status = "approved"
		}
	case "pending", "failed":
		// Both statuses are directly visible to the settings page.
	case "":
		apierr.Write(w, http.StatusNotFound, cardanswer.ErrNotPending)
		return
	default:
		status = "declined"
	}
	apierr.WriteJSON(w, map[string]string{"status": status})
}

// tonecardSets is where the tone card sets are kept (a tonecardstore.Store); nil before the assistant has a database,
// when every place resolves to no card and nothing can be saved.
func (s *Service) tonecardSets() tonecards.Sets {
	switch st := s.store().(type) {
	case tonecards.Sets:
		return st
	case *repositorystore.Store: // the manager's store (main.go)
		return tonecardstore.New(st.DB)
	case *db.DB:
		return tonecardstore.New(st)
	}
	return nil
}

// askToneOwner puts ask on the owner's phone: an outward decision when the change can reach what is written as the
// owner. An extension has at most toneProposalsEach cards waiting at once, and all extensions 8 (ownerSettingsCard):
// tone_busy.
func (s *Service) askToneOwner(ctx context.Context, ask tonecards.Ask) (id assistantwire.ToneApprovalID, err error) {
	class, ix := proto.DecisionOwnerKnows, proto.Interaction{}
	if ask.Outward() {
		class = proto.DecisionOutward
	}
	if n := s.pendingToneProposals(ask.By()); n >= toneProposalsEach {
		return "", &rpc.Error{Code: assistantwire.CodeToneBusy, Message: "tone card proposals from " + ask.By() + " already wait for the owner"}
	}
	title, known := s.toneConversationTitle(ctx, ask.Conversation())
	if ask, err = ask.WithConversationTitle(title, known); err != nil {
		return "", err
	}
	raw, err := json.Marshal(ask)
	if err == nil {
		if ix, err = s.ownerSettingsCard(ctx, toneProposalCardPrefix, ask.Summary(s.lang(ctx)), raw, class); err == nil {
			s.tellApps(ix)
		} else if errors.Is(err, errOwnerCardsBusy) {
			err = &rpc.Error{Code: assistantwire.CodeToneBusy, Message: "too many tone card proposals wait for the owner"}
		}
	}
	return assistantwire.ToneApprovalID(ix.ID), err
}

func (s *Service) toneConversationTitle(ctx context.Context, ref assistantwire.ToneConversation) (string, bool) {
	hasStoredSession := s.titleMachine(ctx, string(ref)) != ""
	stored, _ := s.cachedConversationTitle(string(ref))
	return tonecards.ResolveConversationTitle(ctx, ref, stored.Title(), hasStoredSession,
		func(ctx context.Context, channel, target string) string {
			return s.lookupOutboundChatTitle(ctx, channel, target)
		},
		i18n.T(s.lang(ctx), "assistant-ask_todo.followup_chat_unnamed"))
}

// toneProposalsEach is how many tone card proposals of one extension may wait for the owner at once.
const toneProposalsEach = 2

// pendingToneProposals counts the tone card proposals from by still waiting for the owner.
func (s *Service) pendingToneProposals(by string) int {
	return tonecards.PendingProposals(s.pendingInteractions(), time.Now(), by)
}

func (s *Service) toneProposal(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error) {
	var rec *db.InteractionRecord
	var ask tonecards.Ask
	if st, ok := s.store().(interactionRecorder); ok && strings.HasPrefix(string(id), toneProposalCardPrefix) {
		if rec, _ = st.InteractionRecord(ctx, string(id)); rec != nil && json.Unmarshal(rec.Interaction.ToolInput, &ask) != nil {
			rec = nil
		}
	}
	if rec == nil || ask.By() != assistantwire.ToneCaller(ctx) {
		return assistantwire.ToneProposalStatus{}, &rpc.Error{Code: proto.CodeNotFound, Message: "no such tone card proposal"}
	}
	return s.tonecards().ProposalStatus(ctx, id, rec.Status, rec.Interaction.ExpiresAt), nil
}

// commitToneProposal is the end status and answer the card ix finishes with, answered with answer
// (outbound_settings_approval.go). A tone card proposal whose change this card already saved (an Allow whose finish
// failed) ends allowed whatever the answer now, so the card never reads declined while its change is in effect; an
// allowed one ends once its change is committed, or failed when the cards changed since or the change no longer holds;
// a denied one holds its extension's next proposals back a while (tonecards.Declined). Any other card ends as answered.
func (s *Service) commitToneProposal(ctx context.Context, ix proto.Interaction, answer proto.Resolution) (string, proto.Resolution, error) {
	if !strings.HasPrefix(ix.ID, toneProposalCardPrefix) {
		return endStatus(answer), answer, nil
	}
	return tonecards.CommitApproval(ctx, s.tonecards(), ix, answer)
}
