// Persona: layer application

package approvaldurable

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type messageSendIntentRef struct {
	Ref              string `json:"id,omitempty"`
	Title            string `json:"title,omitempty"`
	URL              string `json:"url,omitempty"`
	MissingURLReason string `json:"missing_url_reason,omitempty"`
}

// MessageSendIntentRef is one structured reference inside an optional message_send intent.
type MessageSendIntentRef = messageSendIntentRef

type messageSendIntent struct {
	Purpose          string                 `json:"purpose,omitempty"`
	RequestedAction  string                 `json:"requested_action,omitempty"`
	DisclosableFacts []string               `json:"disclosable_facts,omitempty"`
	Refs             []messageSendIntentRef `json:"refs,omitempty"`
	DecisionEvidence string                 `json:"decision_evidence,omitempty"`
	AudienceHint     string                 `json:"audience_hint,omitempty"`
}

// MessageSendIntent is the optional first-class structured intent on message_send.
type MessageSendIntent = messageSendIntent

// ValidateAndNormalizeMessageSendIntent validates an optional message_send intent payload and
// converts it into a normalized OutboundIntent along with normalized purpose/ask/facts.
// When in.Purpose or in.RequestedAction is omitted, fallbackPurpose and fallbackAsk are inherited.
func ValidateAndNormalizeMessageSendIntent(in *MessageSendIntent, fallbackPurpose visiblewrite.IntentPurpose, fallbackAsk string) (
	intent outboundcompose.OutboundIntent,
	purpose visiblewrite.IntentPurpose,
	reqAction string,
	facts []string,
	err error,
) {
	if in == nil {
		return outboundcompose.OutboundIntent{}, visiblewrite.IntentPurpose{}, "", nil, nil
	}
	if len(in.Refs) > outboundvoice.MaxIntentRefs {
		return outboundcompose.OutboundIntent{}, visiblewrite.IntentPurpose{}, "", nil, fmt.Errorf("intent.refs allows at most %d items", outboundvoice.MaxIntentRefs)
	}
	rawRefs := make([]outboundcompose.IntentRef, 0, len(in.Refs))
	for _, r := range in.Refs {
		validatedRef, refErr := outboundvoice.ValidateRawIntentRef(r.Ref, r.Title, r.URL, r.MissingURLReason)
		if refErr != nil {
			return outboundcompose.OutboundIntent{}, visiblewrite.IntentPurpose{}, "", nil, refErr
		}
		if validatedRef.Valid() {
			rawRefs = append(rawRefs, validatedRef)
		}
	}
	p, normAct, normFacts, normRefs, normEv, normCue, vErr := outboundvoice.ValidateAndNormalizeMessageSendIntent(
		in.Purpose, in.RequestedAction, in.DisclosableFacts, rawRefs, in.DecisionEvidence, in.AudienceHint,
	)
	if vErr != nil {
		return outboundcompose.OutboundIntent{}, visiblewrite.IntentPurpose{}, "", nil, vErr
	}
	if len(normFacts) == 0 && normAct == "" && len(normRefs) == 0 {
		return outboundcompose.OutboundIntent{}, p, "", nil, nil
	}
	effPurpose := p
	if !effPurpose.Valid() && fallbackPurpose.Valid() {
		effPurpose = fallbackPurpose
	}
	effAction := normAct
	if len(normFacts) > 0 || normAct != "" {
		effAction = cmp.Or(normAct, fallbackAsk)
	}
	// Pass zero AudienceRegister so RecipientProfile.RegisterExplicit() is false and ContextPack's
	// RegisterExecutive is never overwritten by a synthetic default.
	rec := outboundcompose.NewRecipientProfile(outboundcompose.AudienceIMDM, true, 0, visiblewrite.AudienceRegister{}, visiblewrite.PrivacyExternalShared, normCue)
	df := make([]outboundcompose.DisclosableFact, 0, len(normFacts))
	for _, f := range normFacts {
		df = append(df, outboundcompose.NewDisclosableFact(f, visiblewrite.EpistemicObserved, "caller_intent"))
	}
	opts := []outboundcompose.OutboundIntentOption{
		outboundcompose.WithRequestedAction(effAction),
		outboundcompose.WithDisclosableFacts(df),
		outboundcompose.WithIntentRefs(normRefs),
		outboundcompose.WithDecisionEvidence(normEv),
	}
	return outboundcompose.NewOutboundIntent(rec, effPurpose, opts...), p, normAct, normFacts, nil
}

// DurableMessageSendEventID extracts the frozen outbound_event_id from a durable message_send descriptor.
func DurableMessageSendEventID(d approvalops.Durable) string {
	var meta MessageSendDurableMeta
	if json.Unmarshal(d.Meta(), &meta) != nil {
		return ""
	}
	return meta.EventID
}

// DecodeAndPrepareMessageSendInput decodes strict message_send JSON, validates brief/purpose/intent
// fields, and prepares wire/editable text and mentions in one call.
func DecodeAndPrepareMessageSendInput(raw json.RawMessage) (
	in MessageSendInput,
	purpose visiblewrite.IntentPurpose,
	msgIntent outboundcompose.OutboundIntent,
	lintSource string,
	prepared outboundtext.Message,
	plainBotGroup, standingBotGroup bool,
	err error,
) {
	if err = outboundvoice.DecodeStrictJSON(raw, &in, "message_send arguments must contain a single JSON object"); err != nil {
		return
	}
	var normMsgType, normSingleAsk, normPriorRef string
	var normFacts []string
	normMsgType, normSingleAsk, normFacts, normPriorRef, purpose, lintSource, prepared, plainBotGroup, standingBotGroup, err = outboundvoice.PrepareMessageSendValidated(
		in.Channel, in.Target, in.Text, in.Key, in.ReplyTo, in.ReplyInThread, in.SourceAccount,
		in.MsgType, in.SingleAsk, in.SourceFacts, in.PriorThreadRef, in.Purpose, in.Mentions,
	)
	if err != nil {
		return
	}
	var intentPurpose visiblewrite.IntentPurpose
	var intentAsk string
	var intentFacts []string
	if msgIntent, intentPurpose, intentAsk, intentFacts, err = ValidateAndNormalizeMessageSendIntent(in.Intent, purpose, normSingleAsk); err != nil {
		return
	}
	if !purpose.Valid() && intentPurpose.Valid() {
		purpose = intentPurpose
	}
	in.MsgType, in.SingleAsk, in.SourceFacts, in.PriorThreadRef = normMsgType, cmp.Or(normSingleAsk, intentAsk), normFacts, normPriorRef
	if len(in.SourceFacts) == 0 && len(intentFacts) > 0 {
		in.SourceFacts, lintSource = intentFacts, outboundvoice.BuildLintSource(intentFacts)
	}
	return
}

// MessageSendInput is one approved outward message_send's canonical arguments.
type messageSendInput struct {
	Channel           string                 `json:"channel"`
	Target            string                 `json:"target"`
	Text              string                 `json:"text"`
	Mentions          []outboundtext.Mention `json:"mentions,omitempty"`
	ReplyTo           string                 `json:"reply_to,omitempty"`
	ReplyInThread     bool                   `json:"reply_in_thread,omitempty"`
	SourceAccount     string                 `json:"source_account,omitempty"`
	Key               string                 `json:"idempotency_key"`
	MsgType           string                 `json:"msg_type,omitempty"`
	SingleAsk         string                 `json:"single_ask,omitempty"`
	SourceFacts       []string               `json:"source_facts,omitempty"`
	PriorThreadRef    string                 `json:"prior_thread_ref,omitempty"`
	AllowLong         bool                   `json:"allow_long,omitempty"`
	AllowTruncatedURL bool                   `json:"allow_truncated_url,omitempty"`
	Purpose           string                 `json:"purpose,omitempty"`
	Verbatim          bool                   `json:"verbatim,omitempty"`
	Intent            *messageSendIntent     `json:"intent,omitempty"`
}

// MessageSendInput names the root's message_send arguments while the live card
// builder still lives there. The concrete struct stays unexported for the
// application-record ratchet.
type MessageSendInput = messageSendInput

type messageSendDurableMeta struct {
	SendID                string                              `json:"send_id"`
	EventID               string                              `json:"outbound_event_id,omitempty"`
	Identity              string                              `json:"identity"`
	Scenario              string                              `json:"scenario"`
	PlainBotGroupRequest  bool                                `json:"plain_bot_group_request,omitempty"`
	NeedsPrivacyReview    bool                                `json:"needs_privacy_review,omitempty"`
	PrepHasCapOutbound    bool                                `json:"prep_has_cap_outbound,omitempty"`
	PrepErr               bool                                `json:"prep_err,omitempty"`
	DefaultSender         proto.SenderKey                     `json:"default_sender,omitempty"`
	PrepOptions           []assistantwire.InboxOutboundOption `json:"prep_options,omitempty"`
	PrepCanonicalTargets  []string                            `json:"prep_canonical_targets,omitempty"`
	LintReport            *proto.VoiceLintReport              `json:"lint_report,omitempty"`
	TelemetryLintReport   *proto.VoiceLintReport              `json:"telemetry_lint_report,omitempty"`
	ComposeAnnotated      bool                                `json:"compose_annotated,omitempty"`
	DraftSHA256           string                              `json:"draft_sha256,omitempty"`
	PayloadHashVersion    int                                 `json:"payload_hash_version,omitempty"`
	DraftRendererVersion  string                              `json:"draft_renderer_version,omitempty"`
	FrozenEditableText    string                              `json:"frozen_editable_text,omitempty"`
	FrozenDraftMentions   []connectorwire.OutboundMention     `json:"frozen_draft_mentions,omitempty"`
	BaselineDraftHash     string                              `json:"baseline_draft_hash,omitempty"`
	DraftPayloadHash      string                              `json:"draft_payload_hash,omitempty"`
	ApprovedPayloadHash   string                              `json:"approved_payload_hash,omitempty"`
	ApprovedOptions       []outboundvoice.FrozenOptionPayload `json:"approved_options,omitempty"`
	UnresolvedEntityCount int                                 `json:"unresolved_entity_count,omitempty"`
	SourceFacts           string                              `json:"source_facts,omitempty"`
	ToneCard              proto.ToneCardRef                   `json:"tone_card,omitzero"`
}

// MessageSendDurableMeta names the frozen preparation/audit metadata at the root's
// card builder and wire adapter.
type MessageSendDurableMeta = messageSendDurableMeta

// outboundApprovalState is the audit identity of one approved send, carried on the
// context to the transport boundary and recorded with the outbound row.
type outboundApprovalState struct {
	ID, Kind, Surface, Scenario, Identity, Machine, Session, Thread, EditedFrom, SelectedSender, Decision, Todo, ReplyTo, Recipient, Draft string
	AccountScope, RendererVersion, DraftPayloadHash, ApprovedPayloadHash, SentPayloadHash, EventID, ResolvedTarget, InboxItemID            string
	UnresolvedEntityCount, SuggestionVersion                                                                                               int
	ReplyInThread, LegacyNoPayloadHash, IdentitySwitched                                                                                   bool
	TargetKind                                                                                                                             connectorwire.TargetKind
	OriginKind                                                                                                                             connectorwire.SentOriginKind
	VoiceTier                                                                                                                              connectorwire.VoiceTier
	LintReport                                                                                                                             *proto.VoiceLintReport
	EditReason                                                                                                                             proto.VoiceLintEditReason
	ToneCard                                                                                                                               proto.ToneCardRef
}

// OutboundApproval names the audit payload at the root's transport and tests.
type OutboundApproval = outboundApprovalState

type outboundApprovalKey struct{}

// OutboundApprovalKey is the context key the root's send path and tests use.
type OutboundApprovalKey = outboundApprovalKey

// MessageSendPort is what the approved message-send execution takes from the root:
// fresh configuration, the transport and the audit sender, and the conversation
// policy/rule side effects. It is a local seam, not the capped Host interface.
type MessageSendPort interface {
	platform.Base

	OutboundSendBlocked(ctx context.Context, machine, session string) bool
	InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error)
	OutboundIdentity(ctx context.Context) (string, error)
	OutboundPreTransportError(err error) bool
	ToneCardFor(text string, card proto.ToneCardRef) proto.ToneCardRef
	OwnerMessageSendDecided(ctx context.Context, machine, session, channel, target, scenario, identity string, approved bool, interactionID string)
	StandingLock()
	StandingUnlock()
	ConnectorReply(ctx context.Context, source string, reply connector.InboxReply, sendID string) (bool, error)
	SendPreparedOutbound(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, dispatchTarget, sendText, auditText, sendID string, mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool, approval OutboundApproval) (bool, error)
}

type messageSendFlow struct{}

// MessageSendFlow is the stateless approved message-send execution.
type MessageSendFlow = messageSendFlow

func (f messageSendFlow) Apply(p MessageSendPort,
	applyCtx context.Context,
	machine, session, cardID string,
	in MessageSendInput,
	meta MessageSendDurableMeta,
	prepared outboundtext.Message,
	res proto.Resolution,
	liveCard bool,
	recordFailure func(error),
) (string, error) {
	fail := func(err error) {
		if recordFailure != nil {
			recordFailure(err)
		}
	}
	if p.OutboundSendBlocked(applyCtx, machine, session) {
		err := errors.New("this conversation cannot send outward messages")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	allowUserAutonomous := !settings.OutboundUserConfirm(applyCtx, p.Store()) && !prepared.HasAllMention()
	identityAllowed := meta.Identity == "bot" || (allowUserAutonomous && meta.Identity == "user")
	preview := proto.ApprovalMessagePreview{
		Channel: "message_send", Operation: "send",
		Body: prepared.EditableText, OriginalRunes: utf8.RuneCountInString(prepared.EditableText),
	}
	if len(prepared.MentionLabels) > 0 {
		preview.Mentions = append([]string(nil), prepared.MentionLabels...)
	}
	if prepared.HasAllMention() {
		preview.Mentions = append(preview.Mentions, "\u6240\u6709\u4eba") // i18n-ignore: canonical everyone label
	}
	autonomousSend := !meta.NeedsPrivacyReview && identityAllowed &&
		proto.AutonomousAllowedWithUserSender(outboundvoice.MessageSendAutonomousInteraction(meta.NeedsPrivacyReview, meta.PrepOptions, meta.DefaultSender, preview), res, time.Now(), allowUserAutonomous)
	if (!res.UserAllowed() && !autonomousSend) || (meta.NeedsPrivacyReview && res.Remembered) {
		err := errors.New("the owner did not approve: nothing was sent.")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	legacyNoHash := !liveCard && meta.PayloadHashVersion == 0 && meta.DraftRendererVersion == "" && meta.FrozenEditableText == "" && meta.DraftPayloadHash == "" && meta.ApprovedPayloadHash == "" && len(meta.ApprovedOptions) == 0 && meta.UnresolvedEntityCount == 0
	if legacyNoHash {
		p.Logf("outbound: legacy durable message_send %s has no payload hash commitment", cardID)
	}
	baselineEditable, vErr := outboundvoice.ValidatePreparedMessageSendResolution(
		legacyNoHash, in.Channel, in.Target, in.ReplyTo, in.ReplyInThread, string(meta.DefaultSender), in.SourceAccount,
		meta.DraftSHA256, prepared.EditableText, meta.DraftRendererVersion, meta.FrozenEditableText, meta.FrozenDraftMentions,
		meta.ApprovedPayloadHash, meta.LintReport, meta.SourceFacts, res,
	)
	if vErr != nil {
		fail(vErr)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, vErr)
	}
	chosen, optErr := outboundvoice.ResolveMessageSendOptionForApprovalWithUserSender(meta.PrepOptions, res.SelectedSender, meta.DefaultSender, autonomousSend, allowUserAutonomous, cardanswer.ErrInvalidSenderSelection)
	if optErr != nil {
		fail(optErr)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, optErr)
	}
	freshCfg, freshErr := p.InboxConfigFresh(applyCtx)
	if freshErr != nil {
		err := i18n.Err("assistant-outbound.prepare_failed")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	if outboundvoice.MessageSendExcludedNow(freshCfg.Visibility, in.Channel, in.Target, meta.PrepCanonicalTargets, meta.PrepOptions, chosen) {
		err := i18n.Err("assistant-outbound.larkcli_chat_excluded")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	initialMentions := outboundtext.PreparedMentions(prepared.Bindings)
	if !legacyNoHash {
		initialMentions = slices.Clone(meta.FrozenDraftMentions)
	}
	// Version 1 did not record how to render an owner edit. Unedited
	// approvals always use the verified snapshot, including pre-upgrade data.
	inline := chosen == nil
	if chosen != nil {
		if meta.PayloadHashVersion < 2 {
			inline = chosen.Connector == "larkcli"
		} else {
			inline = slices.ContainsFunc(meta.ApprovedOptions, func(opt outboundvoice.FrozenOptionPayload) bool {
				return opt.OptionKey() == string(chosen.Key) && opt.RendererVersion() == connectorwire.InlineAtVersion
			})
		}
	}
	finalEditableText, finalWireText, survivingMentions, edited, editErr := outboundvoice.ApplyMessageSendEdit(
		prepared, baselineEditable, initialMentions, inline, res.EditedText,
		res.Remembered, res.PlainAllowWithEditedText(), cardanswer.ErrInvalidEditedAnswer,
	)
	if editErr != nil {
		fail(editErr)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, editErr)
	}

	approvalKind := "card"
	if autonomousSend {
		approvalKind = "autonomous"
	}
	a := OutboundApproval{
		ID:         cardID,
		EventID:    meta.EventID,
		Kind:       approvalKind,
		Scenario:   meta.Scenario,
		Identity:   meta.Identity,
		Machine:    machine,
		Session:    session,
		LintReport: outboundvoice.TelemetryLintReportForCard(meta.TelemetryLintReport, meta.LintReport, meta.ComposeAnnotated),
		ToneCard:   p.ToneCardFor(finalEditableText, meta.ToneCard), // a tone adaptation's text names its card
	}
	if edited && res.EditReason.Valid() {
		a.EditReason = res.EditReason
	}
	var (
		already        bool
		sendErr        error
		actualChannel  = in.Channel
		actualTarget   = in.Target
		actualIdentity = meta.Identity
	)
	if len(meta.PrepOptions) == 0 {
		sendApproval := a
		sendApproval.AccountScope = in.SourceAccount
		sendApproval.DraftPayloadHash = meta.DraftPayloadHash
		sendApproval.UnresolvedEntityCount = meta.UnresolvedEntityCount
		sendApproval.LegacyNoPayloadHash = legacyNoHash
		if edited {
			sendApproval.EditedFrom = prepared.WireText
		}
		sendText := finalWireText
		if !legacyNoHash {
			resolvedText, _, rendererVer, approvedHash, editedUnresolved, hErr := outboundvoice.ResolveMessageSendApproval(in.Channel, in.Target, "", false, meta.Identity, in.SourceAccount, nil, finalEditableText, finalWireText, survivingMentions, edited, meta.ApprovedOptions)
			if hErr != nil {
				fail(hErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, hErr)
			}
			sendText = resolvedText
			sendApproval.RendererVersion = rendererVer
			sendApproval.ApprovedPayloadHash = approvedHash
			if edited {
				sendApproval.UnresolvedEntityCount = editedUnresolved
			}
		}
		msg := outboundConnectorMessage(in.Target, sendText)
		p.StandingLock()
		sendCtx := context.WithValue(applyCtx, outboundApprovalKey{}, sendApproval)
		already, sendErr = p.ConnectorReply(sendCtx, in.Channel, msg, meta.SendID)
		p.StandingUnlock()
	} else {
		if res.SelectedSender == "" {
			p.StandingLock()
			curIdentity, idErr := p.OutboundIdentity(applyCtx)
			p.StandingUnlock()
			if idErr != nil {
				if edited {
					idErr = commandgate.WrapEditedExecutionError(idErr, finalEditableText)
				}
				fail(idErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, idErr)
			}
			if curIdentity != meta.Identity {
				staleErr := i18n.Err("assistant-outbound.scope_changed")
				if edited {
					staleErr = commandgate.WrapEditedExecutionError(staleErr, finalEditableText)
				}
				fail(staleErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrStale, staleErr)
			}
		}
		original, body := baselineEditable, finalEditableText
		if inline {
			original, body = prepared.WireText, finalWireText
		}
		sendReplyTo, sendReplyInThread, dispatchTarget, sendText, auditText, editedFrom, sendMentions, rendererVer, approvedHash, editedUnresolved, dErr := outboundvoice.ResolvePreparedMessageSendDelivery(
			legacyNoHash, in.Channel, in.Target, in.ReplyTo, in.ReplyInThread, meta.Identity, in.SourceAccount,
			chosen, original, body, survivingMentions, edited, meta.ApprovedOptions,
		)
		if dErr != nil {
			fail(dErr)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, dErr)
		}
		sendApproval := a
		sendApproval.Identity, sendApproval.SelectedSender = string(chosen.Identity), string(chosen.Key)
		sendApproval.IdentitySwitched = meta.DefaultSender != "" && chosen.Key != meta.DefaultSender
		sendApproval.ReplyTo, sendApproval.ReplyInThread = sendReplyTo, sendReplyInThread
		sendApproval.AccountScope, sendApproval.DraftPayloadHash = in.SourceAccount, meta.DraftPayloadHash
		sendApproval.UnresolvedEntityCount, sendApproval.LegacyNoPayloadHash = meta.UnresolvedEntityCount, legacyNoHash
		if edited {
			sendApproval.EditedFrom = editedFrom
		}
		if !legacyNoHash {
			sendApproval.RendererVersion, sendApproval.ApprovedPayloadHash = rendererVer, approvedHash
			if edited {
				sendApproval.UnresolvedEntityCount = editedUnresolved
			}
		}
		actualChannel, actualTarget, actualIdentity = chosen.Connector, dispatchTarget, string(chosen.Identity)
		already, sendErr = p.SendPreparedOutbound(applyCtx, chosen, in.Channel, dispatchTarget, sendText, auditText, meta.SendID, sendMentions, sendReplyTo, sendReplyInThread, sendApproval)
	}
	if sendErr != nil {
		if edited {
			sendErr = commandgate.WrapEditedExecutionError(sendErr, finalEditableText)
		}
		fail(sendErr)
		if outboundScopeChanged(sendErr) {
			return "", fmt.Errorf("%w: %w", approvalops.ErrStale, sendErr)
		}
		if p.OutboundPreTransportError(sendErr) {
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, sendErr)
		}
		return "", sendErr
	}
	if already {
		dupErr := i18n.Err("assistant-outbound.already_delivered")
		fail(dupErr)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, dupErr)
	}
	if res.UserAllowed() && meta.PlainBotGroupRequest && !meta.PrepErr && !meta.NeedsPrivacyReview && !edited && res.EditedText == "" &&
		outboundvoice.AuthorizedBotGroup(actualChannel, actualTarget, actualIdentity) && actualTarget == in.Target &&
		((!meta.PrepHasCapOutbound && chosen == nil) || (chosen != nil && outboundvoice.StandingBotOption([]assistantwire.InboxOutboundOption{*chosen}, actualTarget, actualTarget) != nil)) {
		p.OwnerMessageSendDecided(applyCtx, machine, session, actualChannel, actualTarget, meta.Scenario, actualIdentity, true, cardID)
	}
	if edited {
		out, _ := json.Marshal(struct {
			Sent   bool   `json:"sent"`
			Edited bool   `json:"edited"`
			Text   string `json:"text"`
		}{Sent: true, Edited: true, Text: res.EditedText})
		return string(out), nil
	}
	return `{"sent":true}`, nil
}

func outboundConnectorMessage(target, text string) connector.InboxReply {
	return connector.InboxReply{Thread: "larkcli:chat:" + target, Text: text}
}

func outboundScopeChanged(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-outbound.scope_changed"
}

// BuildMessageSendDurable freezes a prepared message_send's canonical arguments and
// metadata into the durable approval descriptor.
func BuildMessageSendDurable(machine, session string, in MessageSendInput, meta MessageSendDurableMeta,
	ix proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	rawArgs, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return nil
	}
	return outboundvoice.BuildMessageSendDurable(machine, session, rawArgs, rawMeta, meta.SendID, meta.NeedsPrivacyReview, ix, replacement, denied, unanswered)
}

// ExecuteDurableMessageSend re-reads the frozen descriptor and executes it.
func (f messageSendFlow) ExecuteDurable(p MessageSendPort, ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var in MessageSendInput
	if err := json.Unmarshal(d.CanonicalArgs(), &in); err != nil {
		return "", fmt.Errorf("%w: invalid durable message_send args: %v", approvalops.ErrNotApplied, err)
	}
	var meta MessageSendDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.SendID == "" {
		return "", fmt.Errorf("%w: invalid durable message_send metadata", approvalops.ErrNotApplied)
	}
	prepared, err := outboundtext.Prepare(in.Text, in.Mentions)
	if err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	// Older descriptors may have been prepared by a different renderer.
	// Version 2 binds the reviewed draft as well as its selected representation.
	if meta.PayloadHashVersion >= 2 && (prepared.EditableText != meta.FrozenEditableText || !slices.Equal(outboundtext.PreparedMentions(prepared.Bindings), meta.FrozenDraftMentions)) {
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundvoice.ErrApprovedTextMismatch)
	}
	return f.Apply(p, ctx, d.MachineID(), d.SessionID(), d.InteractionID(), in, meta, prepared, r, false, nil)
}

// DiscardDurableMessageSend records the owner's decline for a denied send card.
func DiscardDurableMessageSend(p MessageSendPort, ctx context.Context, d approvalops.Durable, status string) {
	if status != "denied" {
		return
	}
	var in MessageSendInput
	var meta MessageSendDurableMeta
	if json.Unmarshal(d.CanonicalArgs(), &in) != nil || json.Unmarshal(d.Meta(), &meta) != nil {
		return
	}
	RecordMessageSendDecline(p, ctx, d.MachineID(), d.SessionID(), d.InteractionID(), in, meta)
}

// RecordMessageSendDecline teaches the rule suggestion that this exact target was
// denied; invalid descriptors simply record nothing.
func RecordMessageSendDecline(p MessageSendPort, ctx context.Context, machine, session, cardID string,
	in MessageSendInput, meta MessageSendDurableMeta) {
	if meta.PlainBotGroupRequest && !meta.NeedsPrivacyReview && outboundvoice.AuthorizedBotGroup(in.Channel, in.Target, "bot") {
		p.OwnerMessageSendDecided(ctx, machine, session, in.Channel, in.Target, meta.Scenario, "bot", false, cardID)
	}
}
