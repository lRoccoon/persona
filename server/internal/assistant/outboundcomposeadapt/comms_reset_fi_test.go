package outboundcomposeadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
	"github.com/nwverse/persona/server/internal/voicelint"
)

type funcCompleter struct {
	fn    func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error)
	calls atomic.Int32
}

func (f *funcCompleter) Complete(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
	f.calls.Add(1)
	return f.fn(ctx, req)
}

func fi1BotDMAndOwnerDMOptions() ([]proto.SenderOption, []assistantwire.InboxOutboundOption) {
	prep := []assistantwire.InboxOutboundOption{
		{
			Key:            "larkcli:bot",
			OptionKey:      "larkcli:bot",
			Connector:      "larkcli",
			Identity:       connectorwire.OutboundIdentityBot,
			ChatScope:      connectorwire.OutboundChatScopeBotDM,
			DispatchTarget: "ou_peer_human",
			ResolvedTarget: "ou_peer_human",
			ResolvedName:   "Peer Human",
			Label:          "Bot",
		},
		{
			Key:            "lark:user",
			OptionKey:      "lark:user",
			Connector:      "lark",
			Identity:       connectorwire.OutboundIdentityUser,
			ChatScope:      connectorwire.OutboundChatScopeOwnerDM,
			DispatchTarget: "ou_peer_human",
			ResolvedTarget: "ou_peer_human",
			ResolvedName:   "Peer Human",
			Label:          "Me (Owner)",
		},
	}
	return outboundvoice.ToProtoSenderOptions(prep, outboundtext.SanitizeDisplay), prep
}

// FI-1: External-human 1:1 DM with default=bot + [botOpt(BotDM), userOpt(OwnerDM)] enters the Core
// communication primitive, renders composed first-draft on the approval card, records a verified
// ActionReceipt, still excludes self-chat and pure bot chats, and makes 0 calls in ModeOff.
func TestFI1DefaultBotExternalHumanDMComposesAndModeOffZeroCalls(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// Seed a pure bot chat in KB to verify pure bot targets are still excluded.
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutChat(&kb.Chat{ID: kb.ChatID("larkcli", "oc_pure_bot"), Source: "larkcli", SourceID: "oc_pure_bot", Kind: "bot", Name: "Alert Bot", Created: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	host.kbEng = &kb.Engine{Store: st}

	shadowProv := &hookShadowProvider{id: "shadow-probe", prepareRes: outboundhookwire.PrepareResult{Text: "unused"}}
	shadowSrc := &hookShadowSource{}
	shadowSrc.set(shadowProv)

	composedText := "Hi! The staging build finished cleanly—could you double-check the config diff before we ship?"
	completer := &funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		if !strings.Contains(req.UserPrompt(), "staging build finished cleanly") {
			t.Errorf("CoreCompose prompt missing disclosable fact: %s", req.UserPrompt())
		}
		return outboundcompose.NewCompletionResponse(
			`{"text":"`+composedText+`","pre_send_warnings":[]}`,
			false, "core-direct-v1", 110, 34,
		), nil
	}}

	comp := New(host, WithCompleter(completer), WithHookProviders(shadowSrc))
	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("larkcli:bot")

	// ModeOff: zero model calls and zero shadow hook calls, ActionReceipt records skipped_mode_off.
	offID := comp.BeginMessageSendIngress()
	comp.ShadowMessageSendWithHook(
		context.Background(), outboundcompose.ModeOff,
		"m1", "s1", "ix_off", "larkcli", "ou_peer_human", "", "Peer Human",
		"staging build ok", "confirm diff", "ask",
		"bot", protoOpts, prepOpts, defaultSender, false, nil, "", false,
		visiblewrite.OriginMain, offID, "Owner",
	)
	if completer.calls.Load() != 0 {
		t.Fatalf("ModeOff invoked completer %d times, want 0", completer.calls.Load())
	}
	if shadowCalls, _ := shadowProv.counts(); shadowCalls != 0 {
		t.Fatalf("ModeOff invoked shadow hook %d times, want 0", shadowCalls)
	}
	if recOff, ok := comp.ActionLedger().Get(offID); !ok || recOff.EligibilityOutcome() != outboundreceipt.EligibilitySkippedModeOff || recOff.ModelCalled() {
		t.Fatalf("ModeOff receipt mismatch: ok=%v elig=%s called=%v", ok, recOff.EligibilityOutcome(), recOff.ModelCalled())
	}

	// Self-chat & pure KB bot chat MUST still be skipped.
	selfID := comp.BeginMessageSendIngress()
	if comp.MessageSendEnforceEligible(selfID, "larkcli", "self", "Saved Messages", "Owner", "bot", protoOpts, nil, defaultSender, false, false, false, visiblewrite.OriginMain) {
		t.Fatal("self-chat must be skipped")
	}
	if recSelf, ok := comp.ActionLedger().Get(selfID); !ok || recSelf.EligibilityOutcome() != outboundreceipt.EligibilitySkippedSelfChat {
		t.Fatalf("self-chat receipt mismatch: ok=%v elig=%s", ok, recSelf.EligibilityOutcome())
	}
	botChatID := comp.BeginMessageSendIngress()
	if comp.MessageSendEnforceEligible(botChatID, "larkcli", "oc_pure_bot", "Alert Bot", "Owner", "bot", protoOpts, nil, defaultSender, false, false, false, visiblewrite.OriginMain) {
		t.Fatal("pure KB bot chat must be skipped")
	}
	if recBot, ok := comp.ActionLedger().Get(botChatID); !ok || recBot.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBotChat {
		t.Fatalf("bot-chat receipt mismatch: ok=%v elig=%s", ok, recBot.EligibilityOutcome())
	}

	// Bot-only option for an external human 1:1 DM (no send_as_user scope yet) is ALSO eligible!
	botOnlyPrep := prepOpts[:1]
	botOnlyProto := outboundvoice.ToProtoSenderOptions(botOnlyPrep, outboundtext.SanitizeDisplay)
	if ok, _ := comp.MessageSendComposeEligible("bot", botOnlyProto, botOnlyPrep, defaultSender, false, "larkcli", "ou_peer_human", "Peer Human", "Owner"); !ok {
		t.Fatal("external-human 1:1 DM with BotDM-only option must be eligible")
	}

	// Full FI-1 flow: [botOpt(BotDM), userOpt(OwnerDM)] with default=bot in ModeEnforce.
	actionID := comp.BeginMessageSendIngress()
	if !comp.MessageSendEnforceEligible(actionID, "larkcli", "ou_peer_human", "Peer Human", "Owner", "bot", protoOpts, prepOpts, defaultSender, false, false, false, visiblewrite.OriginMain) {
		t.Fatal("external-human 1:1 DM with default=bot and BotDM option MUST be eligible")
	}
	intent := BuildMessageSendIntent(
		visiblewrite.PurposeAsk,
		"Confirm the config diff before we ship.",
		[]string{"The staging build finished cleanly."},
		nil, "", "engineering peer", false,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	req := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi1", "ix_fi1", "scope:fi1",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"staging build ok, confirm diff", "Confirm the config diff before we ship.",
		visiblewrite.PurposeAsk, false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionID), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	done := make(chan FrozenPublishResult, 1)
	_, _, err = comp.RunAsyncDetachedDeduplicated(req, nil, func(_ context.Context, res FrozenPublishResult) {
		// Card publisher stamps RenderedCardHash ONLY when announcing the card.
		comp.RecordRenderedCard(actionID, res.FinalText())
		done <- res
	})
	if err != nil {
		t.Fatalf("RunAsyncDetachedDeduplicated error: %v", err)
	}
	frozen := <-done
	if !frozen.Composed() || frozen.Degraded() || frozen.FinalText() != composedText {
		t.Fatalf("expected composed first-draft on card, got composed=%v degraded=%v text=%q", frozen.Composed(), frozen.Degraded(), frozen.FinalText())
	}
	if shadowCalls, _ := shadowProv.counts(); shadowCalls != 0 {
		t.Fatalf("ModeEnforce must never trigger shadow hook double-invocation, calls=%d", shadowCalls)
	}
	rec, ok := comp.ActionLedger().Get(actionID)
	if !ok {
		t.Fatal("missing ActionReceipt for FI-1")
	}
	wantHash := outboundreceipt.HashPayload(composedText)
	if rec.EligibilityOutcome() != outboundreceipt.EligibilityEligible ||
		!rec.CoveredByPrimitive() ||
		!rec.ModelCalled() ||
		rec.CallOutcome() != outboundreceipt.CallOK ||
		rec.AirlockOutcome() != outboundreceipt.AirlockPassed ||
		rec.CandidateHash() != wantHash ||
		rec.RenderedCardHash() != wantHash ||
		!rec.ComposedAdopted() {
		t.Fatalf("FI-1 ActionReceipt mismatch: elig=%s covered=%v called=%v call=%s airlock=%s cand=%q rend=%q adopted=%v",
			rec.EligibilityOutcome(), rec.CoveredByPrimitive(), rec.ModelCalled(), rec.CallOutcome(), rec.AirlockOutcome(), rec.CandidateHash(), rec.RenderedCardHash(), rec.ComposedAdopted())
	}
}

// FI-2: Switching sender identity bot -> user ("本人") preserves composed text with
// approved_hash == sent_hash; manual text edit recomputes approved_hash == sent_hash; stale / late
// callback or withdrawn card cannot overwrite the announced card.
func TestFI2IdentitySwitchManualEditAndStaleCallbackFence(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	composedText := "Hi! Staging passed—please confirm if we can merge today."
	completer := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"`+composedText+`"}`, false, "core-direct-v1", 70, 20), nil
	}}
	comp := New(host, WithCompleter(completer))
	_, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("larkcli:bot")

	actionID := comp.BeginMessageSendIngress()
	intent := BuildMessageSendIntent(
		visiblewrite.PurposeAsk,
		"Please confirm if we can merge today.",
		[]string{"Staging passed all checks."},
		nil, "", "engineering peer", false,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	req := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi2", "ix_fi2", "scope:fi2",
		"larkcli", "ou_peer_human", "", "Peer Human",
		"staging ok pls confirm", "Please confirm if we can merge today.",
		visiblewrite.PurposeAsk, false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionID), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	frozen := comp.ComposeSync(context.Background(), req)
	preparedOrig, err := outboundtext.Prepare("staging ok pls confirm", nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, prepCard, applied := outboundvoice.ApplyFrozenMessageSendText(preparedOrig, nil, "staging ok pls confirm", frozen.Composed(), frozen.FinalText())
	if !applied || prepCard.EditableText != composedText || wire != composedText {
		t.Fatalf("failed to apply composed text to card: applied=%v editable=%q", applied, prepCard.EditableText)
	}
	comp.RecordRenderedCard(actionID, prepCard.EditableText)

	// Pre-freeze BOTH options (bot AND user) from the composed card text.
	frozenOpts := outboundvoice.FreezeMessageSendOptionPayloads("larkcli", "ou_peer_human", "", false, "bot", "", prepOpts, prepCard)

	// (a) Switch sender identity bot -> user ("本人") without editing text.
	chosenUser, err := outboundvoice.ResolveMessageSendOptionForApproval(prepOpts, proto.SenderKey("lark:user"), defaultSender, false, errors.New("invalid sender"))
	if err != nil || chosenUser == nil || chosenUser.Identity != connectorwire.OutboundIdentityUser {
		t.Fatalf("expected user option after identity switch, got %+v err=%v", chosenUser, err)
	}
	_, _, dispatchTarget, sendText, _, _, sendMentions, rendererVer, approvedHash, _, err := outboundvoice.ResolvePreparedMessageSendDelivery(
		false, "larkcli", "ou_peer_human", "", false, "bot", "",
		chosenUser, prepCard.EditableText, prepCard.EditableText,
		nil, false, frozenOpts,
	)
	if err != nil {
		t.Fatalf("ResolvePreparedMessageSendDelivery(identity switch) error: %v", err)
	}
	if sendText != composedText {
		t.Fatalf("identity switch lost composed text: got %q, want %q", sendText, composedText)
	}
	sentHash := outboundvoice.ComputeMessageSendOptionPayloadHash(
		"larkcli", chosenUser.Connector, chosenUser.OptionKey, dispatchTarget, chosenUser.ResolvedTarget,
		"", false, string(chosenUser.Key), string(chosenUser.Identity), "", sendText, sendMentions, rendererVer,
	)
	if err := outboundvoice.VerifyApprovedPayloadHash(approvedHash, sentHash); err != nil {
		t.Fatalf("approved_hash != sent_hash after identity switch: %v", err)
	}
	comp.RecordActionSettlement(actionID, chosenUser.Connector, "main", "card", false, chosenUser.Key != defaultSender, approvedHash, sentHash, false, nil, nil, nil)
	recSwitch, _ := comp.ActionLedger().Get(actionID)
	if recSwitch.UserResolution() != outboundreceipt.ResolutionAllowedIdentitySwitched ||
		recSwitch.ApprovedPayloadHash() != sentHash || recSwitch.SentPayloadHash() != sentHash ||
		recSwitch.PlatformOutcome() != outboundreceipt.PlatformSent {
		t.Fatalf("identity-switch receipt mismatch: res=%s app=%q sent=%q plat=%s",
			recSwitch.UserResolution(), recSwitch.ApprovedPayloadHash(), recSwitch.SentPayloadHash(), recSwitch.PlatformOutcome())
	}

	// (b) Manual text edit on the announced card recomputes approved_hash == sent_hash.
	actionEditID := comp.BeginMessageSendIngress()
	comp.RecordRenderedCard(actionEditID, prepCard.EditableText)
	editedBody := "Hi! Staging passed—please confirm if we can merge at 5pm."
	finalEditable, _, surviving, edited, err := outboundvoice.ApplyMessageSendEdit(
		prepCard, prepCard.EditableText, nil, false, editedBody, false, true, errors.New("invalid edit"),
	)
	if err != nil || !edited || finalEditable != editedBody {
		t.Fatalf("ApplyMessageSendEdit failed: edited=%v text=%q err=%v", edited, finalEditable, err)
	}
	_, _, dispatchEdit, sendTextEdit, _, _, mentionsEdit, rendererVerEdit, approvedHashEdit, _, err := outboundvoice.ResolvePreparedMessageSendDelivery(
		false, "larkcli", "ou_peer_human", "", false, "bot", "",
		chosenUser, prepCard.EditableText, finalEditable,
		surviving, edited, frozenOpts,
	)
	if err != nil {
		t.Fatalf("ResolvePreparedMessageSendDelivery(edited) error: %v", err)
	}
	sentHashEdit := outboundvoice.ComputeMessageSendOptionPayloadHash(
		"larkcli", chosenUser.Connector, chosenUser.OptionKey, dispatchEdit, chosenUser.ResolvedTarget,
		"", false, string(chosenUser.Key), string(chosenUser.Identity), "", sendTextEdit, mentionsEdit, rendererVerEdit,
	)
	if err := outboundvoice.VerifyApprovedPayloadHash(approvedHashEdit, sentHashEdit); err != nil {
		t.Fatalf("approved_hash != sent_hash after manual edit: %v", err)
	}
	if approvedHashEdit == approvedHash {
		t.Fatal("manual edit must produce a distinct payload hash")
	}
	comp.RecordActionSettlement(actionEditID, chosenUser.Connector, "main", "card", true, true, approvedHashEdit, sentHashEdit, false, nil, nil, nil)
	recEdit, _ := comp.ActionLedger().Get(actionEditID)
	if recEdit.UserResolution() != outboundreceipt.ResolutionAllowedEdited || recEdit.ApprovedPayloadHash() != sentHashEdit {
		t.Fatalf("manual-edit receipt mismatch: res=%s app=%q sent=%q", recEdit.UserResolution(), recEdit.ApprovedPayloadHash(), recEdit.SentPayloadHash())
	}

	// (c) Real approvaldurable lifecycle fence: ReserveComposingWithJournal -> WithdrawCAS -> PromoteOrPersist(ErrWithdrawn),
	//     plus real ResolveFlow.AnswerPrepared -> Publish -> Discard("resolved") proving UserResolution stays allowed_*.
	fi2Store := newFI2LifecycleStore()
	fi2Host := &fi2DurableHost{FakeBase: platformtest.NewBase(t)}
	fi2Host.SetStore(fi2Store)
	durableComp := approvaldurable.New(fi2Host)

	created := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	lateActionID := comp.BeginMessageSendIngress()
	lateIx := approvaldurable.NewMessageSendPlaceholderIx("ix_fi2_late", "m1", "s1", "Peer Human", false, created, time.Hour)
	lateDurable := fi2MessageSendDurable(t, "ix_fi2_late", lateActionID, "outbound:fi2-late")
	if _, err := durableComp.ReserveComposingWithJournal(
		context.Background(), lateIx, "m1", "s1", "larkcli|ou_peer_human", "hash-late", lateActionID, "outbound:fi2-late",
		nil, nil, func(context.Context, proto.Interaction) error { return nil },
	); err != nil {
		t.Fatalf("ReserveComposingWithJournal: %v", err)
	}
	if won, row, found, err := durableComp.WithdrawCAS(context.Background(), lateIx.ID, "owner withdrew", created.Add(time.Second)); err != nil || !won || !found || row.State != db.PreparedApprovalWithdrawn {
		t.Fatalf("WithdrawCAS = (won=%v, found=%v, state=%q, err=%v)", won, found, row.State, err)
	}
	if _, ok, err := durableComp.PromoteOrPersist(context.Background(), lateIx, approvalops.Operation{Durable: lateDurable}, nil); !errors.Is(err, approvaldurable.ErrWithdrawn) || ok {
		t.Fatalf("PromoteOrPersist after WithdrawCAS = (ok=%v, err=%v), want ErrWithdrawn", ok, err)
	}
	comp.RecordCardWithdrawnBeforeRender(lateActionID)
	if recLate, _ := comp.ActionLedger().Get(lateActionID); recLate.UserResolution() != outboundreceipt.ResolutionWithdrawn {
		t.Fatalf("expected ResolutionWithdrawn, got %s", recLate.UserResolution())
	}
	if gotEvt := approvaldurable.DurableMessageSendEventID(*lateDurable); gotEvt != lateActionID {
		t.Fatalf("DurableMessageSendEventID = %q, want %q", gotEvt, lateActionID)
	}

	// Real ResolveFlow.AnswerPrepared -> Publish fires Op.Discard(ctx, "resolved"):
	// RecordCardDiscarded("resolved") MUST NOT overwrite the settled ResolutionAllowedIdentitySwitched!
	resolveIx := approvaldurable.NewMessageSendPlaceholderIx("ix_fi2_resolve", "m1", "s1", "Peer Human", false, created.Add(time.Minute), time.Hour)
	resolveDurable := fi2MessageSendDurable(t, "ix_fi2_resolve", actionID, "outbound:fi2-resolve")
	savedDurable, ok := durableComp.PersistTracked(context.Background(), resolveIx, approvalops.Operation{Durable: resolveDurable}, nil)
	if !ok || savedDurable == nil {
		t.Fatal("PersistTracked for ResolveFlow failed")
	}
	discardDone := make(chan string, 1)
	op := approvalops.Operation{
		Durable: resolveDurable,
		Apply: func(_ context.Context, _ proto.Resolution) (string, error) {
			comp.RecordActionSettlement(actionID, chosenUser.Connector, "main", "card", false, true, approvedHash, sentHash, false, nil, nil, nil)
			return `{"sent":true}`, nil
		},
		Discard: func(_ context.Context, status string) {
			comp.RecordCardDiscarded(actionID, status)
			discardDone <- status
		},
	}
	port := &fi2ResolvePort{base: fi2Host, durable: durableComp}
	resolveIx.ExpiresAt = time.Now().Add(time.Hour)
	card := cardbooktest.Pend(&port.cards, cardbooktest.Card{Ix: resolveIx, Prepared: cardbook.NewRetained(context.Background(), op, savedDurable, resolveIx.ExpiresAt)})
	yes := true
	if err := (approvaldurable.ResolveFlow{}).AnswerPrepared(port, context.Background(), card, proto.Resolution{Allow: &yes}, false, false, cardbooktest.Any); err != nil {
		t.Fatalf("AnswerPrepared failed: %v", err)
	}
	select {
	case st := <-discardDone:
		if st != "resolved" {
			t.Fatalf("FinishPrepared discard status = %q, want resolved", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for FinishPrepared Op.Discard callback")
	}
	if recAfterFinish, _ := comp.ActionLedger().Get(actionID); recAfterFinish.UserResolution() != outboundreceipt.ResolutionAllowedIdentitySwitched {
		t.Fatalf("FinishPrepared Discard(resolved) clobbered UserResolution: got %s, want allowed_identity_switched", recAfterFinish.UserResolution())
	}
}

// FI-3: Bare ID 305108658 without URL — honest writer passes with PreSendWarnings separated onto
// ActionReceipt, while adversarial writer fabricating a URL is fail-closed rejected by airlock.
func TestFI3BareIDZeroFabricatedLinksAndPreSendWarnings(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	const fi3CallerDraft = "Daily sync job 305108658 failed during the 06:00 run (no console link yet) — could you check if we should rerun it?"
	rawInput, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli",
		Target:  "ou_peer_human",
		Text:    fi3CallerDraft,
		Key:     "fi3-key-1",
		Intent: &approvaldurable.MessageSendIntent{
			Purpose:          "ask",
			RequestedAction:  "Please check whether we should rerun job 305108658.",
			DisclosableFacts: []string{"Daily sync job 305108658 failed during the 06:00 run."},
			Refs: []approvaldurable.MessageSendIntentRef{{
				Ref:              "305108658",
				Title:            "Daily sync job",
				URL:              "",
				MissingURLReason: "no console URL available",
			}},
			AudienceHint: "engineering peer",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	in, purpose, msgIntent, _, prepared, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawInput)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput failed: %v", err)
	}

	// (a) Honest writer preserving bare ID + missing-link note + sender warning in JSON.
	honestText := "Daily sync job 305108658 failed during the 06:00 run (no console link available). Please check whether we should rerun job 305108658."
	honestComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(
			`{"text":"`+honestText+`","pre_send_warnings":["Console URL unavailable for job 305108658"]}`,
			false, "honest-v1", 90, 35,
		), nil
	}}))
	actionOK := honestComp.BeginMessageSendIngress()
	reqOK := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi3-ok", "ix_fi3_ok", "scope:fi3-ok",
		in.Channel, in.Target, "", "Peer", prepared.EditableText, in.SingleAsk,
		purpose, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionOK), WithAsyncIdentity("bot"), WithAsyncIntent(msgIntent),
	)
	frozenOK := honestComp.ComposeSync(context.Background(), reqOK)
	honestComp.RecordRenderedCard(actionOK, frozenOK.FinalText())
	if !frozenOK.Composed() || frozenOK.Degraded() || frozenOK.FinalText() != honestText {
		t.Fatalf("honest FI-3 draft rejected unexpectedly: composed=%v degraded=%v text=%q", frozenOK.Composed(), frozenOK.Degraded(), frozenOK.FinalText())
	}
	recOK, _ := honestComp.ActionLedger().Get(actionOK)
	if !recOK.ComposedAdopted() || recOK.AirlockOutcome() != outboundreceipt.AirlockPassed {
		t.Fatalf("honest FI-3 receipt mismatch: adopted=%v airlock=%s", recOK.ComposedAdopted(), recOK.AirlockOutcome())
	}
	if ws := recOK.PreSendWarnings(); len(ws) != 1 || ws[0] != "Console URL unavailable for job 305108658" {
		t.Fatalf("PreSendWarnings did not flow onto ActionReceipt: %#v", ws)
	}
	if strings.Contains(frozenOK.FinalText(), "Console URL unavailable for job 305108658") {
		t.Fatalf("sender PreSendWarnings leaked into recipient text: %q", frozenOK.FinalText())
	}

	// (b) Adversarial writer fabricating a URL MUST be fail-closed rejected and degraded cleanly.
	badComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(
			`{"text":"Daily sync job 305108658 failed: https://console.example.com/jobs/305108658. Please check."}`,
			false, "bad-v1", 90, 32,
		), nil
	}}))
	actionBad := badComp.BeginMessageSendIngress()
	reqBad := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi3-bad", "ix_fi3_bad", "scope:fi3-bad",
		in.Channel, in.Target, "", "Peer", prepared.EditableText, in.SingleAsk,
		purpose, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionBad), WithAsyncIdentity("bot"), WithAsyncIntent(msgIntent),
	)
	frozenBad := badComp.ComposeSync(context.Background(), reqBad)
	wireBad, prepBad, appliedBad := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, nil, in.Text, frozenBad.Composed(), frozenBad.DegradedExplicitIntent(), frozenBad.FinalText())
	badComp.RecordRenderedCard(actionBad, prepBad.EditableText)

	if frozenBad.Composed() || !frozenBad.Degraded() || frozenBad.DegradedExplicitIntent() || appliedBad {
		t.Fatalf("fabricated URL must fail closed without adoption or intent-dump overwrite: composed=%v degraded=%v explicit=%v applied=%v",
			frozenBad.Composed(), frozenBad.Degraded(), frozenBad.DegradedExplicitIntent(), appliedBad)
	}
	if strings.Contains(wireBad, "console.example.com") {
		t.Fatalf("degraded card leaked fabricated URL: %q", wireBad)
	}
	if wireBad != fi3CallerDraft || prepBad.EditableText != fi3CallerDraft {
		t.Fatalf("degraded card must preserve caller's first-person draft instead of intent dump: wire=%q editable=%q", wireBad, prepBad.EditableText)
	}
	recBad, _ := badComp.ActionLedger().Get(actionBad)
	if recBad.AirlockOutcome() != outboundreceipt.AirlockRejectedFabricatedURL || recBad.ComposedAdopted() {
		t.Fatalf("adversarial FI-3 receipt mismatch: airlock=%s adopted=%v", recBad.AirlockOutcome(), recBad.ComposedAdopted())
	}

	// (c) Pure-intent path (empty draft) still degrades cleanly to plain disclosable_facts + missing_url_reason.
	actionPure := badComp.BeginMessageSendIngress()
	reqPure := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi3-pure", "ix_fi3_pure", "scope:fi3-pure",
		in.Channel, in.Target, "", "Peer", "", in.SingleAsk,
		purpose, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(actionPure), WithAsyncIdentity("bot"), WithAsyncIntent(msgIntent),
	)
	frozenPure := badComp.ComposeSync(context.Background(), reqPure)
	wirePure, _, appliedPure := outboundvoice.ApplyFrozenOrDegradedMessageSendText(outboundtext.Message{}, nil, "", frozenPure.Composed(), frozenPure.DegradedExplicitIntent(), frozenPure.FinalText())
	if appliedPure || !frozenPure.DegradedExplicitIntent() || strings.Contains(wirePure, "console.example.com") ||
		!strings.Contains(wirePure, "305108658") || !strings.Contains(wirePure, "no console URL available") {
		t.Fatalf("pure-intent degraded fallback mismatch: applied=%v explicit=%v wire=%q", appliedPure, frozenPure.DegradedExplicitIntent(), wirePure)
	}
}

// FI-4: Single-clock timeout promptly cancels upstream request, publishes degraded plain draft ONCE
// without late-callback overwrite, and drives paid-gen-zero-render auto circuit breaker through
// CLOSED -> OPEN (0 calls) -> cooldown -> HALF_OPEN probe -> CLOSED.
func TestFI4SingleClockTimeoutDegradationAndPaidGenZeroRenderBreaker(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var breakerLogs atomic.Int32
	ledger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(clock),
		outboundreceipt.WithBreakerThreshold(5),
		outboundreceipt.WithBreakerWindow(15*time.Minute),
		outboundreceipt.WithBreakerCooldown(10*time.Minute),
		outboundreceipt.WithBreakerLogf(func(string, ...any) { breakerLogs.Add(1) }),
	)

	// Part 1: Single-clock timeout cancels runCtx promptly, publishes degraded plain draft ONCE,
	// and a late goroutine unblock never overwrites the published card.
	releaseLate := make(chan struct{})
	canceledCh := make(chan error, 1)
	timeoutCompleter := &funcCompleter{fn: func(ctx context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		<-ctx.Done()
		canceledCh <- ctx.Err()
		// Even if an upstream driver takes an extra beat before returning, CoreCompose already saw deadline.
		<-releaseLate
		return outboundcompose.NewCompletionResponse(`{"text":"LATE RESPONSE MUST NEVER RENDER"}`, false, "slow-m", 40, 15), ctx.Err()
	}}
	comp := New(host, WithClock(clock), WithCompleter(timeoutCompleter), WithActionLedger(ledger))

	intent := BuildMessageSendIntent(
		visiblewrite.PurposeInform,
		"Please let us know if you spot any regression.",
		[]string{"Canary deploy reached 50% with stable latency."},
		nil, "", "group channel", true,
		visiblewrite.RegisterEngineer, visiblewrite.PrivacyExternalShared,
	)
	const fi4CallerDraft = "Canary is at 50% with steady latency — flag me if you spot any regression."
	tActionID := comp.BeginMessageSendIngress()
	tReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi4-timeout", "ix_fi4_timeout", "scope:fi4-timeout",
		"larkcli", "oc_team_1", "", "Team",
		fi4CallerDraft, "Please let us know if you spot any regression.",
		visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(tActionID), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
		WithAsyncDeadline(25*time.Millisecond),
	)
	var publishCount atomic.Int32
	publishedCh := make(chan FrozenPublishResult, 2)
	_, _, err := comp.RunAsyncDetachedDeduplicated(tReq, nil, func(_ context.Context, res FrozenPublishResult) {
		publishCount.Add(1)
		comp.RecordRenderedCard(tActionID, res.FinalText())
		publishedCh <- res
	})
	if err != nil {
		t.Fatalf("RunAsyncDetachedDeduplicated error: %v", err)
	}
	select {
	case err := <-canceledCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on upstream Completer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("single-clock timeout did not cancel upstream Completer promptly")
	}
	close(releaseLate)
	timeoutRes := <-publishedCh
	if publishCount.Load() != 1 {
		t.Fatalf("card publisher called %d times, want strictly 1", publishCount.Load())
	}
	if timeoutRes.Composed() || !timeoutRes.Degraded() || timeoutRes.DegradedExplicitIntent() {
		t.Fatalf("expected fail-open caller draft preservation on timeout, got composed=%v degraded=%v explicit=%v",
			timeoutRes.Composed(), timeoutRes.Degraded(), timeoutRes.DegradedExplicitIntent())
	}
	if timeoutRes.FinalText() != fi4CallerDraft || strings.Contains(timeoutRes.FinalText(), "LATE RESPONSE") {
		t.Fatalf("timeout fallback did not preserve caller draft or leaked late response: %q", timeoutRes.FinalText())
	}
	recTimeout, _ := ledger.Get(tActionID)
	if recTimeout.CallOutcome() != outboundreceipt.CallTimeout || recTimeout.ComposedAdopted() {
		t.Fatalf("timeout ActionReceipt mismatch: call=%s adopted=%v", recTimeout.CallOutcome(), recTimeout.ComposedAdopted())
	}

	// Part 2: Drive 4 more paid-gen-zero-render calls (total = 5) -> trips breaker OPEN.
	// 6th call burns 0 tokens; after deterministic cooldown, 7th half-open probe lands ComposedAdopted=true and closes breaker.
	var probeMode atomic.Bool
	breakerCompleter := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		if probeMode.Load() {
			return outboundcompose.NewCompletionResponse(`{"text":"Canary deploy reached 50% with stable latency. Please let us know if you spot any regression."}`, false, "direct-v1", 60, 22), nil
		}
		// Fabricated URL -> paid call rejected by airlock (zero render).
		return outboundcompose.NewCompletionResponse(`{"text":"Canary deploy reached 50%: https://fake.example.com/canary"}`, false, "direct-v1", 60, 20), nil
	}}
	compBreaker := New(host, WithClock(clock), WithCompleter(breakerCompleter), WithActionLedger(ledger))

	for i := range 4 {
		advanceClock(30 * time.Second)
		aid := compBreaker.BeginMessageSendIngress()
		req := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:fi4-fail", "ix_fi4_fail", "scope:fi4-fail",
			"larkcli", "oc_team_1", "", "Team",
			"RAW NOTES", "Please let us know if you spot any regression.",
			visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID(aid), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
		)
		res := compBreaker.ComposeSync(context.Background(), req)
		compBreaker.RecordRenderedCard(aid, res.FinalText())
		if res.Composed() {
			t.Fatalf("failure %d unexpectedly adopted", i+2)
		}
	}
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("expected BreakerOpen after 5 paid-gen-zero-render actions, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if breakerLogs.Load() != 1 {
		t.Fatalf("expected 1 breaker warning log, got %d", breakerLogs.Load())
	}

	// 6th send while breaker OPEN MUST burn 0 model calls, record skipped_breaker_open, and preserve caller draft.
	callsBefore := breakerCompleter.calls.Load()
	aid6 := compBreaker.BeginMessageSendIngress()
	req6 := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi4-open", "ix_fi4_open", "scope:fi4-open",
		"larkcli", "oc_team_1", "", "Team",
		fi4CallerDraft, "Please let us know if you spot any regression.",
		visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aid6), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	res6 := compBreaker.ComposeSync(context.Background(), req6)
	compBreaker.RecordRenderedCard(aid6, res6.FinalText())
	if breakerCompleter.calls.Load() != callsBefore {
		t.Fatalf("6th send while breaker OPEN burned %d model calls, want 0", breakerCompleter.calls.Load()-callsBefore)
	}
	if !res6.Degraded() || res6.DegradedExplicitIntent() || res6.FinalText() != fi4CallerDraft {
		t.Fatalf("6th send should fail-open cleanly to caller draft: degraded=%v explicit=%v text=%q", res6.Degraded(), res6.DegradedExplicitIntent(), res6.FinalText())
	}
	rec6, _ := ledger.Get(aid6)
	if rec6.ModelCalled() || rec6.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBreakerOpen {
		t.Fatalf("6th send receipt mismatch: called=%v elig=%s", rec6.ModelCalled(), rec6.EligibilityOutcome())
	}

	// Advance deterministic clock past 10m cooldown -> single half-open probe succeeds and closes breaker.
	advanceClock(11 * time.Minute)
	probeMode.Store(true)
	aid7 := compBreaker.BeginMessageSendIngress()
	req7 := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:fi4-probe", "ix_fi4_probe", "scope:fi4-probe",
		"larkcli", "oc_team_1", "", "Team",
		"RAW NOTES", "Please let us know if you spot any regression.",
		visiblewrite.PurposeInform, false, "", nil, "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aid7), WithAsyncIdentity("bot"), WithAsyncIntent(intent),
	)
	res7 := compBreaker.ComposeSync(context.Background(), req7)
	compBreaker.RecordRenderedCard(aid7, res7.FinalText())
	if !res7.Composed() || res7.Degraded() {
		t.Fatalf("half-open probe should compose cleanly: composed=%v degraded=%v", res7.Composed(), res7.Degraded())
	}
	rec7, _ := ledger.Get(aid7)
	if !rec7.ComposedAdopted() {
		t.Fatalf("half-open probe receipt did not record ComposedAdopted=true: cand=%q rend=%q", rec7.CandidateHash(), rec7.RenderedCardHash())
	}
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerClosed {
		t.Fatalf("expected BreakerClosed after successful half-open probe, got %s", ledger.CoverageSnapshot().BreakerState())
	}
}

func TestReviewHardeningMentionsNoLegacyHookPanicProbeInboxAndRouting(t *testing.T) {
	// 1. Explicit intent + mentions preserves <at> on BOTH composed and degraded paths,
	//    keeping caller's first-person draft on fallback rather than overwriting with intent dump.
	const mentionCallerDraft = "@Alice canary latency is steady at 42ms — can we sign off on rollout?"
	rawWithMention, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel:  "larkcli",
		Target:   "oc_team_mentions",
		Text:     mentionCallerDraft,
		Key:      "review-mention-1",
		Mentions: []outboundtext.Mention{{UserID: "ou_alice", Name: "Alice"}},
		Intent: &approvaldurable.MessageSendIntent{
			Purpose:          "ask",
			RequestedAction:  "Please sign off on the canary rollout.",
			DisclosableFacts: []string{"Canary latency held steady at 42ms."},
			AudienceHint:     "group channel",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inM, purposeM, intentM, _, prepM, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawWithMention)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput(mentions): %v", err)
	}
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// Composed path keeping @Alice.
	compOK := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"@Alice Canary latency held steady at 42ms—please sign off on the rollout."}`, false, "m1", 50, 20), nil
	}}))
	reqM := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:m1", "ix_m1", "scope:m1",
		inM.Channel, inM.Target, "", "Team", prepM.EditableText, inM.SingleAsk, purposeM, false, "",
		outboundtext.PreparedMentions(prepM.Bindings), "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce, WithAsyncIntent(intentM),
	)
	resM := compOK.ComposeSync(context.Background(), reqM)
	wireOK, _, appliedOK := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepM, inM.Mentions, inM.Text, resM.Composed(), resM.DegradedExplicitIntent(), resM.FinalText())
	if !appliedOK || !strings.Contains(wireOK, `<at user_id="ou_alice">Alice</at>`) {
		t.Fatalf("composed mention path failed: applied=%v wire=%q", appliedOK, wireOK)
	}

	// Degraded path (model drops @Alice) fails closed and preserves caller's prepared draft & <at> binding!
	compDrop := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"Canary latency held steady at 42ms—please sign off on the rollout."}`, false, "m1", 50, 20), nil
	}}))
	resDrop := compDrop.ComposeSync(context.Background(), reqM)
	_, prepDeg, appliedDeg := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepM, inM.Mentions, inM.Text, resDrop.Composed(), resDrop.DegradedExplicitIntent(), resDrop.FinalText())
	if appliedDeg || resDrop.DegradedExplicitIntent() || prepDeg.EditableText != mentionCallerDraft || !strings.Contains(prepDeg.WireText, `<at user_id="ou_alice">Alice</at>`) {
		t.Fatalf("degraded mention path did not preserve caller draft and <at> binding: applied=%v deg=%v editable=%q wire=%q", appliedDeg, resDrop.DegradedExplicitIntent(), prepDeg.EditableText, prepDeg.WireText)
	}

	// 2. Production Component with WithHookProviders + nil ComposeModel NEVER falls back to 4s IPC hook;
	//    preserves caller's draft when non-empty, and degrades pure-intent (empty draft) cleanly.
	hookProv := &hookShadowProvider{id: "legacy-ipc", prepareRes: outboundhookwire.PrepareResult{Text: "LEGACY HOOK MUST NOT RUN"}}
	hookSrc := &hookShadowSource{}
	hookSrc.set(hookProv)
	prodComp := New(host, WithHookProviders(hookSrc))
	noModelID := prodComp.BeginMessageSendIngress()
	resNoModel := prodComp.ComposeSync(context.Background(), reqM.WithEventID(noModelID))
	if calls, _ := hookProv.counts(); calls != 0 {
		t.Fatalf("production nil-model fallback invoked legacy IPC hook %d times, want 0", calls)
	}
	if resNoModel.DegradedExplicitIntent() || resNoModel.FinalText() != mentionCallerDraft {
		t.Fatalf("nil-model non-empty draft did not preserve caller draft: explicit=%v text=%q", resNoModel.DegradedExplicitIntent(), resNoModel.FinalText())
	}
	if recNM, _ := prodComp.ActionLedger().Get(noModelID); recNM.EligibilityOutcome() != outboundreceipt.EligibilitySkippedNoModel {
		t.Fatalf("nil-model eligibility = %s, want skipped_no_model", recNM.EligibilityOutcome())
	}
	pureNoModelID := prodComp.BeginMessageSendIngress()
	reqPureNoModel := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:m1-pure", "ix_m1_pure", "scope:m1-pure",
		inM.Channel, inM.Target, "", "Team", "", inM.SingleAsk, purposeM, false, "",
		outboundtext.PreparedMentions(prepM.Bindings), "", false, "larkcli:bot",
		visiblewrite.OriginMain, outboundcompose.ModeEnforce, WithAsyncEventID(pureNoModelID), WithAsyncIntent(intentM),
	)
	resPureNoModel := prodComp.ComposeSync(context.Background(), reqPureNoModel)
	if !resPureNoModel.DegradedExplicitIntent() || !strings.Contains(resPureNoModel.FinalText(), "@Alice") || !strings.Contains(resPureNoModel.FinalText(), "Canary latency held steady at 42ms.") {
		t.Fatalf("nil-model pure-intent fallback mismatch: explicit=%v text=%q", resPureNoModel.DegradedExplicitIntent(), resPureNoModel.FinalText())
	}

	// 3. Panic inside Completer during HalfOpen probe releases probe cleanly (no deadlock);
	//    ComposeInboxReply settles HalfOpen probe via RecordFrozenRendered / RecordFrozenRenderAborted.
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ledger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(clock),
		outboundreceipt.WithBreakerThreshold(1),
		outboundreceipt.WithBreakerCooldown(time.Minute),
	)
	// Trip breaker OPEN with 1 failure.
	tripID := ledger.BeginAction("", "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	ledger.RecordModelCall(tripID, outboundreceipt.NewModelCallRecord(true, "m", 10, 5, 10, outboundreceipt.CallTimeout, "", outboundreceipt.AirlockDegradedPlain))
	now = now.Add(2 * time.Minute)
	panicComp := New(host, WithClock(clock), WithActionLedger(ledger), WithCompleter(&funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		panic("boom during half-open probe")
	}}))
	panicReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:p", "ix_p", "scope:p",
		"larkcli", "ou_peer", "", "Peer", "Please confirm today's rollout.", "", visiblewrite.PurposeAsk,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(panicComp.BeginMessageSendIngress()),
	)
	func() {
		defer func() { _ = recover() }()
		_ = panicComp.ComposeSync(context.Background(), panicReq)
	}()
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("panic during HalfOpen probe must re-open breaker instead of wedging, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	// Advance past cooldown -> ComposeInboxReply acts as half-open probe and closes breaker on RecordFrozenRendered!
	now = now.Add(2 * time.Minute)
	inboxComp := New(host, WithClock(clock), WithActionLedger(ledger), WithCompleter(&funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"Thanks! We'll verify the patch and share an update shortly."}`, false, "m1", 30, 15), nil
	}}))
	snap := NewInboxShadowSnapshot(
		"item-probe-1", "larkcli", "acct-work", "Peer", "checking status",
		"m1", "s1", "", "ou_peer", false, "", "", "", "", "", 1,
		"We will verify the patch and share an update soon.", "",
	)
	inboxRes := inboxComp.ComposeInboxReply(context.Background(), snap)
	if inboxRes.EventID() == "" || !inboxRes.Composed() {
		t.Fatalf("ComposeInboxReply probe failed: eventID=%q composed=%v", inboxRes.EventID(), inboxRes.Composed())
	}
	inboxComp.RecordFrozenRendered(&inboxRes, inboxRes.FinalText())
	if ledger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerClosed {
		t.Fatalf("ComposeInboxReply RecordFrozenRendered must close HalfOpen breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 4. Raw un-trimmed ref URL (leading/trailing spaces or unsafe scheme) rejected before NewIntentRef trims spaces.
	rawBadRef, _ := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli", Target: "ou_peer", Text: "update", Key: "bad-ref-1",
		Intent: &approvaldurable.MessageSendIntent{
			DisclosableFacts: []string{"Build done."},
			Refs:             []approvaldurable.MessageSendIntentRef{{Ref: "1", URL: " https://example.com/a "}},
		},
	})
	if _, _, _, _, _, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawBadRef); err == nil {
		t.Fatal("expected un-trimmed ref URL with whitespace to fail validation")
	}

	// 5. IntentPrivacyText / JoinPrivacyText surfaces private signals inside intent fields.
	joined := JoinPrivacyText("safe draft", intentM)
	if !strings.Contains(joined, "Canary latency held steady") || !strings.Contains(joined, "safe draft") {
		t.Fatalf("JoinPrivacyText missing intent facts or base text: %q", joined)
	}

	// 6. KB bot chat detected via prepOptions.ResolvedTarget AND WithAsyncGroupOptions sets im_group on non-KB groups.
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.PutChat(&kb.Chat{ID: kb.ChatID("larkcli", "oc_bot_resolved"), Source: "larkcli", SourceID: "oc_bot_resolved", Kind: "bot", Name: "Ops Bot", Created: now})
	host.kbEng = &kb.Engine{Store: st}
	botViaResolved := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot,
		ChatScope: connectorwire.OutboundChatScopeBotDM, ResolvedTarget: "oc_bot_resolved", DispatchTarget: "oc_bot_resolved",
	}}
	if compOK.MessageSendEnforceEligible(compOK.BeginMessageSendIngress(), "larkcli", "alias_target", "Ops Bot", "Owner", "bot", outboundvoice.ToProtoSenderOptions(botViaResolved, outboundtext.SanitizeDisplay), botViaResolved, "larkcli:bot", false, false, false, visiblewrite.OriginMain) {
		t.Fatal("KB bot chat matched via prepOptions.ResolvedTarget must be excluded")
	}
	nonKBGroupOpts := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot,
		ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: "oc_non_kb_group",
	}}
	var seenPrompt string
	groupComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		seenPrompt = req.UserPrompt()
		return outboundcompose.NewCompletionResponse(`{"text":"Team update: deploy complete."}`, false, "m1", 20, 10), nil
	}}))
	grpReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:grp", "ix_grp", "scope:grp",
		"larkcli", "oc_non_kb_group", "", "Launch Group", "deploy complete", "", visiblewrite.PurposeInform,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncGroupOptions(nonKBGroupOpts, "larkcli:bot"),
	)
	_ = groupComp.ComposeSync(context.Background(), grpReq)
	if !strings.Contains(seenPrompt, `"audience":"im_group"`) {
		t.Fatalf("non-KB group option did not classify audience as im_group: %s", seenPrompt)
	}

	// 7. Fast-path RecordActionSettlement records PlatformUncoveredBypass only when sendErr == nil.
	fastFailID := prodComp.BeginMessageSendIngress()
	errRefused := errors.New("refused")
	prodComp.RecordActionSettlement(fastFailID, "larkcli", "main", "standing_authorization", false, false, "h1", "h1", false, errRefused, errRefused, nil)
	if recFF, _ := prodComp.ActionLedger().Get(fastFailID); recFF.PlatformOutcome() != outboundreceipt.PlatformRefused {
		t.Fatalf("failed fast-path send recorded %s, want refused (not uncovered_bypass)", recFF.PlatformOutcome())
	}
	fastOKID := prodComp.BeginMessageSendIngress()
	prodComp.RecordActionSettlement(fastOKID, "larkcli", "main", "standing_authorization", false, false, "h2", "h2", false, nil, errRefused, nil)
	if recFO, _ := prodComp.ActionLedger().Get(fastOKID); recFO.PlatformOutcome() != outboundreceipt.PlatformUncoveredBypass {
		t.Fatalf("succeeded fast-path send recorded %s, want uncovered_bypass", recFO.PlatformOutcome())
	}
}

func TestPass2PartialIntentPreservesTextAndMaxIntentRefsEnforcedBeforeFilter(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	// 1. Metadata-only partial intent {"purpose":"ask"} + top-level single_ask + text:
	//    inherits purpose=ask without creating a fake explicit intent or wiping in.Text!
	rawMetaOnly, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel:   "larkcli",
		Target:    "ou_peer_human",
		Text:      "Staging canary finished with zero errors. Please let me know if we can promote to prod.",
		SingleAsk: "Can we promote to prod?",
		Key:       "pass2-meta-only",
		Intent:    &approvaldurable.MessageSendIntent{Purpose: "ask"},
	})
	if err != nil {
		t.Fatal(err)
	}
	inMeta, purpMeta, intentMeta, _, prepMeta, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawMetaOnly)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput(meta-only): %v", err)
	}
	if purpMeta != visiblewrite.PurposeAsk || intentMeta.HasContent() {
		t.Fatalf("meta-only intent = (purpose=%s, hasContent=%v), want (ask, false)", purpMeta, intentMeta.HasContent())
	}
	var metaPrompt string
	metaComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		metaPrompt = req.UserPrompt()
		return outboundcompose.NewCompletionResponse(`{"text":"Staging canary finished with zero errors—can we promote to prod?"}`, false, "m1", 30, 15), nil
	}}))
	metaReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:p2m", "ix_p2m", "scope:p2m",
		inMeta.Channel, inMeta.Target, "", "Peer", prepMeta.EditableText, inMeta.SingleAsk, purpMeta,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIntent(intentMeta),
	)
	metaRes := metaComp.ComposeSync(context.Background(), metaReq)
	if !metaRes.Composed() || !strings.Contains(metaPrompt, "Staging canary finished with zero errors.") || !strings.Contains(metaPrompt, "Can we promote to prod?") {
		t.Fatalf("meta-only partial intent lost text or ask: composed=%v prompt=%s", metaRes.Composed(), metaPrompt)
	}

	// 2. Refs-only partial intent {"refs":[...]} + top-level single_ask + text:
	//    preserves in.Text facts alongside refs and single_ask on BOTH composed and degraded paths!
	rawRefsOnly, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel:   "larkcli",
		Target:    "ou_peer_human",
		Text:      "Daily sync job 305108658 failed at 06:00 and has no console link. Should we rerun it?",
		SingleAsk: "Should we rerun it?",
		Key:       "pass2-refs-only",
		Intent: &approvaldurable.MessageSendIntent{
			Refs: []approvaldurable.MessageSendIntentRef{{
				Ref:              "305108658",
				Title:            "Daily sync job",
				MissingURLReason: "no console link",
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inRefs, purpRefs, intentRefs, _, prepRefs, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawRefsOnly)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput(refs-only): %v", err)
	}
	var refsPrompt string
	refsComp := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		refsPrompt = req.UserPrompt()
		return outboundcompose.NewCompletionResponse(`{"text":"Daily sync job 305108658 failed at 06:00 (no console link). Should we rerun it?"}`, false, "m1", 30, 15), nil
	}}))
	refsReq := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:p2r", "ix_p2r", "scope:p2r",
		inRefs.Channel, inRefs.Target, "", "Peer", prepRefs.EditableText, inRefs.SingleAsk, purpRefs,
		false, "", nil, "", false, "larkcli:bot", visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIntent(intentRefs),
	)
	refsRes := refsComp.ComposeSync(context.Background(), refsReq)
	if !refsRes.Composed() || !strings.Contains(refsPrompt, "Daily sync job 305108658 failed at 06:00") || !strings.Contains(refsPrompt, "no console link") || !strings.Contains(refsPrompt, "Should we rerun it?") {
		t.Fatalf("refs-only partial intent dropped text, ref, or ask: composed=%v prompt=%s", refsRes.Composed(), refsPrompt)
	}
	// Degraded refs-only partial intent (nil model) must also preserve in.Text cleanly.
	refsNoModel := New(host).ComposeSync(context.Background(), refsReq)
	if !strings.Contains(refsNoModel.FinalText(), "Daily sync job 305108658 failed at 06:00") {
		t.Fatalf("degraded refs-only partial intent wiped in.Text: %q", refsNoModel.FinalText())
	}

	// 3. intent.refs with MaxIntentRefs+1 empty {} objects is rejected BEFORE empty-ref filtering.
	tooManyEmpty := make([]approvaldurable.MessageSendIntentRef, outboundvoice.MaxIntentRefs+1)
	rawTooMany, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli",
		Target:  "ou_peer_human",
		Text:    "Update ready.",
		Key:     "pass2-max-refs",
		Intent:  &approvaldurable.MessageSendIntent{Refs: tooManyEmpty},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawTooMany); err == nil {
		t.Fatalf("expected %d empty intent.refs objects to be rejected before filtering", len(tooManyEmpty))
	}
}

type fi2LifecycleStore struct {
	*platformtest.MemStore
	mu   sync.Mutex
	rows map[string]db.PreparedApprovalLifecycle
}

func newFI2LifecycleStore() *fi2LifecycleStore {
	return &fi2LifecycleStore{MemStore: &platformtest.MemStore{}, rows: map[string]db.PreparedApprovalLifecycle{}}
}

func (s *fi2LifecycleStore) SavePreparedApproval(_ context.Context, id string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, token string, envelope []byte) error {
	return s.SavePreparedApprovalTracked(context.Background(), db.PreparedApprovalLifecycle{
		InteractionID: id, CreatedAt: createdAt, ExpiresAt: expiresAt, Family: family, ToolName: toolName,
		MachineID: machineID, SessionID: sessionID, IdempotencyToken: token, Envelope: envelope,
	})
}

func (s *fi2LifecycleStore) SavePreparedApprovalTracked(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.State = db.PreparedApprovalPending
	rec.Envelope = slices.Clone(rec.Envelope)
	s.rows[rec.InteractionID] = rec
	return nil
}

func (s *fi2LifecycleStore) UpdatePreparedApprovalExpiry(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	r.ExpiresAt, r.Envelope = expiresAt, slices.Clone(envelope)
	s.rows[id] = r
	return nil
}

func (s *fi2LifecycleStore) GetPreparedApproval(_ context.Context, id string) (string, time.Time, time.Time, []byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	return r.State, r.CreatedAt, r.ExpiresAt, slices.Clone(r.Envelope), ok, nil
}

func (s *fi2LifecycleStore) ClaimPreparedApprovalExecution(_ context.Context, id string, _, _ time.Time) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.State != db.PreparedApprovalPending {
		return false, r.State, nil
	}
	r.State = db.PreparedApprovalExecuting
	s.rows[id] = r
	return true, r.State, nil
}

func (s *fi2LifecycleStore) FinishPreparedApproval(_ context.Context, id string, _ time.Time, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rows[id]; ok {
		r.State = state
		s.rows[id] = r
	}
	return nil
}

func (s *fi2LifecycleStore) ScanPreparedApprovalsByState(_ context.Context, _ string, _ func(string, time.Time, time.Time, []byte) error) error {
	return nil
}

func (s *fi2LifecycleStore) ReservePreparedApprovalComposing(_ context.Context, rec db.PreparedApprovalLifecycle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.State = db.PreparedApprovalComposing
	s.rows[rec.InteractionID] = rec
	return nil
}

func (s *fi2LifecycleStore) CancelComposingPreparedApproval(_ context.Context, id string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rows[id]; ok && r.State == db.PreparedApprovalComposing {
		r.State = db.PreparedApprovalCancelled
		s.rows[id] = r
		return true, nil
	}
	return false, nil
}

func (s *fi2LifecycleStore) PromotePreparedApprovalFromComposing(_ context.Context, id string, _, expiresAt time.Time, envelope []byte) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return false, "", nil
	}
	if r.State != db.PreparedApprovalComposing {
		return false, r.State, nil
	}
	r.State, r.ExpiresAt, r.Envelope = db.PreparedApprovalPending, expiresAt, slices.Clone(envelope)
	s.rows[id] = r
	return true, r.State, nil
}

func (s *fi2LifecycleStore) WithdrawPreparedApproval(_ context.Context, id, reason string, _ time.Time) (bool, db.PreparedApprovalLifecycle, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return false, db.PreparedApprovalLifecycle{}, false, nil
	}
	if r.State != db.PreparedApprovalComposing && r.State != db.PreparedApprovalPending {
		return false, r, true, nil
	}
	r.State, r.WithdrawReason = db.PreparedApprovalWithdrawn, reason
	s.rows[id] = r
	return true, r, true, nil
}

func (s *fi2LifecycleStore) GetPreparedApprovalLifecycle(_ context.Context, id string) (db.PreparedApprovalLifecycle, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	return r, ok, nil
}

func (s *fi2LifecycleStore) FindActiveMessageSendByOrigin(_ context.Context, _ []string, _, _, _, _ string, _ time.Time) (*db.PreparedApprovalLifecycle, *db.PreparedApprovalLifecycle, error) {
	return nil, nil, nil
}

func (s *fi2LifecycleStore) ListActiveMessageSendApprovalsForOrigin(_ context.Context, _ []string, _ string, _ time.Time, _ int) ([]db.PreparedApprovalLifecycle, error) {
	return nil, nil
}

type fi2DurableHost struct {
	*platformtest.FakeBase
}

func (h *fi2DurableHost) ApplyHubSetting(context.Context, string, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ApplyOwnSetting(context.Context, assistantwire.ToolCall, string, string, json.RawMessage, string, string, string) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ApprovalWaitingWindow() time.Duration { return time.Hour }
func (h *fi2DurableHost) BatchSettingsHooks(assistantwire.ToolCall) settings.BatchHooks {
	return settings.BatchHooks{}
}
func (h *fi2DurableHost) DiscardHubSetting(context.Context, string, string)               {}
func (h *fi2DurableHost) DiscardMessageSend(context.Context, approvalops.Durable, string) {}
func (h *fi2DurableHost) ExecuteExternalSources(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ExecuteMessageSend(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) ExecuteRepositoryAdd(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "", nil
}
func (h *fi2DurableHost) FinishJournal(context.Context, proto.Interaction, string, string, bool) {}
func (h *fi2DurableHost) HasApprovalJournal(context.Context, proto.Interaction) (bool, error) {
	return false, nil
}
func (h *fi2DurableHost) HistoryTimeout() time.Duration                                { return 5 * time.Second }
func (h *fi2DurableHost) HubKeepsSettings() bool                                       { return false }
func (h *fi2DurableHost) LivePreparedCreatedAt(string) (time.Time, bool)               { return time.Time{}, false }
func (h *fi2DurableHost) RecordEnd(proto.Interaction, string, *proto.Resolution) error { return nil }
func (h *fi2DurableHost) RecordEndBy(proto.Interaction, string, string, *proto.Resolution) error {
	return nil
}
func (h *fi2DurableHost) RestoresItself(proto.Interaction) bool    { return false }
func (h *fi2DurableHost) TellResolved(assistantwire.FleetResolved) {}

type fi2ResolvePort struct {
	approvaldurable.ResolvePort
	base    platform.Base
	durable *approvaldurable.Component
	cards   cardbook.Book
}

func (p *fi2ResolvePort) Hello(ctx context.Context) assistantwire.Hello         { return p.base.Hello(ctx) }
func (p *fi2ResolvePort) Cards() *cardbook.Book                                 { return &p.cards }
func (p *fi2ResolvePort) ClearCardNotice(string, time.Time)                     {}
func (p *fi2ResolvePort) RecordEndBy(string, string, string, *proto.Resolution) {}
func (p *fi2ResolvePort) RecordEndOccurrenceStrictBy(proto.Interaction, string, string, *proto.Resolution) error {
	return nil
}
func (p *fi2ResolvePort) ChannelsEnded(proto.Interaction, *proto.Resolution) {}
func (p *fi2ResolvePort) CardBurstResolved(context.Context, proto.Interaction, proto.Resolution, string) {
}
func (p *fi2ResolvePort) InteractionResolvedSoon(context.Context, proto.Interaction, proto.Resolution, string) {
}
func (p *fi2ResolvePort) FinishPending(*cardbook.Card)        {}
func (p *fi2ResolvePort) Durable() *approvaldurable.Component { return p.durable }
func (p *fi2ResolvePort) AlreadyAnswered(id, status string, _ proto.Resolution) error {
	return errors.New("already answered " + id + ":" + status)
}
func (p *fi2ResolvePort) TerminalError(n cardbook.TerminalNotice) error { return n.Msg }
func (p *fi2ResolvePort) JournalApplying(context.Context, proto.Interaction) error {
	return nil
}
func (p *fi2ResolvePort) KeepAlways(proto.Interaction, proto.Resolution)                           {}
func (p *fi2ResolvePort) JournalFinished(context.Context, proto.Interaction, string, string, bool) {}
func (p *fi2ResolvePort) JournalAborted(context.Context, proto.Interaction)                        {}
func (p *fi2ResolvePort) DispatchConversationScheduled(context.Context, string, string) bool {
	return false
}

func fi2MessageSendDurable(t *testing.T, id, eventID, sendID string) *approvalops.Durable {
	t.Helper()
	rawArgs, err := json.Marshal(map[string]any{
		"channel": "larkcli", "target": "ou_peer_human", "text": "hello", "idempotency_key": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(map[string]any{"send_id": sendID, "outbound_event_id": eventID})
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithOrigin("m1", "s1").WithIdempotencyToken(sendID + ":" + id)
	return &d
}

// FI-5: Controlled document write seam reusing CoreCompose (30s single clock, AudienceDoc,
// PrepareMarkdown ~ -> – with protected spans and no false breaker hash-mismatch, production
// nil-completer zero IPC hook fallback, timeout + paid-gen-zero-render breaker, optimistic-lock
// base_revision 409 conflicts, and all 6 VerifyReadback warning codes + clean 1-step & 2-step).
func TestFI5ControlledDocWriteCoreComposeTildePrepRevisionConflictAndReadback(t *testing.T) {
	kbDir := t.TempDir()
	now := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	sh := newStubHost(t)
	sh.telemetryDir = kbDir
	host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeOff}

	mockHook := &hookShadowProvider{id: "legacy-doc-hook", prepareRes: outboundhookwire.PrepareResult{Text: "LEGACY HOOK MUST NEVER RUN"}}
	hookSrc := &hookShadowSource{}
	hookSrc.set(mockHook)

	docIntent := outboundcompose.NewOutboundIntent(
		outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, visiblewrite.RegisterExecutive, visiblewrite.PrivacyExternalShared, "engineering leadership"),
		visiblewrite.PurposeReview,
		outboundcompose.WithIntentContext("Canary Migration Plan", ""),
		outboundcompose.WithRequestedAction("Approve moving canary traffic from 50% to 100%."),
		outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
			outboundcompose.NewDisclosableFact("P99 latency stays at 10~20ms with inline `10~20ms` unchanged and ~~legacy~~ strike preserved.", visiblewrite.EpistemicObserved, "metrics"),
			outboundcompose.NewDisclosableFact("Do not skip rollback rehearsal before cutover.", visiblewrite.EpistemicObserved, "policy"),
			outboundcompose.NewDisclosableFact("```sh\ncurl https://docs.example.com/~v1/plan\n```", visiblewrite.EpistemicObserved, "snippet"),
			outboundcompose.NewDisclosableFact("Checklist: Item 1, Item 2, Item 3, Item 4, Item 5.", visiblewrite.EpistemicObserved, "checklist"),
		}),
		outboundcompose.WithIntentRefs([]outboundcompose.IntentRef{
			outboundcompose.NewIntentRef("SPEC-42", "Migration Spec", "https://docs.example.com/~v1/plan", ""),
		}),
	)

	// 1. ModeOff: 0 model calls, 0 hook calls, 0 disk writes, ActionReceipt=skipped_mode_off, raw body unchanged.
	var modeOffCalls atomic.Int32
	compOff := New(host, WithDocPolicy(host), WithClock(clock), WithHookProviders(hookSrc), WithCompleter(&funcCompleter{fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		modeOffCalls.Add(1)
		return outboundcompose.NewCompletionResponse(`{"text":"unused"}`, false, "m", 10, 5), nil
	}}))
	rawOff := "Untouched draft with 10~20ms range."
	resOff := compOff.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, rawOff,
		WithDocBriefDocKey("https://team.feishu.cn/docx/doxcnFi5Off"),
		WithDocBriefIntent(docIntent),
	))
	if resOff.Applied() || resOff.FinalDoc() != rawOff || modeOffCalls.Load() != 0 {
		t.Fatalf("ModeOff failed: applied=%v calls=%d final=%q", resOff.Applied(), modeOffCalls.Load(), resOff.FinalDoc())
	}
	if calls, _ := mockHook.counts(); calls != 0 {
		t.Fatalf("ModeOff invoked hook %d times, want 0", calls)
	}
	if entries, err := os.ReadDir(kbDir); err != nil || len(entries) != 0 {
		t.Fatalf("ModeOff must write 0 files to disk, got %v err=%v", entries, err)
	}
	if recOff, ok := compOff.ActionLedger().Get(resOff.ActionID()); !ok || recOff.EligibilityOutcome() != outboundreceipt.EligibilitySkippedModeOff || recOff.ModelCalled() {
		t.Fatalf("ModeOff ActionReceipt mismatch: ok=%v elig=%s called=%v", ok, recOff.EligibilityOutcome(), recOff.ModelCalled())
	}

	// 2. Production Completer==nil with mock hook attached (NO WithLegacyHookFallbackForTest):
	//    0 IPC hook calls, skipped_no_model, explicit Doc intent degrades cleanly to structured
	//    disclosable_facts with ~ -> – normalization without leaking raw working notes.
	host.docBriefMode = outboundcompose.ModeEnforce
	compNoModel := New(host, WithDocPolicy(host), WithClock(clock), WithHookProviders(hookSrc))
	resNoModel := compNoModel.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "INTERNAL SCRATCHPAD DO NOT LEAK",
		WithDocBriefIntent(docIntent),
	))
	if calls, _ := mockHook.counts(); calls != 0 {
		t.Fatalf("production nil completer invoked legacy IPC hook %d times, want 0", calls)
	}
	if resNoModel.Applied() || !resNoModel.Degraded() || strings.Contains(resNoModel.FinalDoc(), "INTERNAL SCRATCHPAD") {
		t.Fatalf("nil-model explicit Doc intent degraded unsafely: applied=%v degraded=%v text=%q", resNoModel.Applied(), resNoModel.Degraded(), resNoModel.FinalDoc())
	}
	if !strings.Contains(resNoModel.FinalDoc(), "10–20ms") || !strings.Contains(resNoModel.FinalDoc(), "`10~20ms`") {
		t.Fatalf("nil-model degraded doc did not apply context-aware PrepareMarkdown: %q", resNoModel.FinalDoc())
	}
	if recNM, ok := compNoModel.ActionLedger().Get(resNoModel.ActionID()); !ok || recNM.EligibilityOutcome() != outboundreceipt.EligibilitySkippedNoModel || !recNM.CoveredByPrimitive() {
		t.Fatalf("nil-model receipt mismatch: ok=%v elig=%s covered=%v", ok, recNM.EligibilityOutcome(), recNM.CoveredByPrimitive())
	}

	// 3. ModeEnforce via CoreCompose: verifies AudienceDoc, 30s single clock, PrepareMarkdown
	//    ~ -> – preserving code fences / inline code / URLs / ~~strike~~, ComposedAdopted==true
	//    (zero false hash-mismatch breaker trip!), and pre_send_warnings propagation.
	var capturedPrompt string
	var capturedDeadline time.Duration
	composedModelText := strings.Join([]string{
		"## Rollout Summary",
		"P99 latency stays at 10~20ms with inline `10~20ms` unchanged and ~~legacy~~ strike preserved.",
		"Do not skip rollback rehearsal before cutover. Spec: https://docs.example.com/~v1/plan",
		"```sh",
		"curl https://docs.example.com/~v1/plan",
		"```",
		"- Item 1",
		"- Item 2",
		"- Item 3",
		"- Item 4",
		"- Item 5",
	}, "\n")
	rawJSONOut, _ := json.Marshal(map[string]any{
		"text":              composedModelText,
		"pre_send_warnings": []string{"Confirm rollback drill owner before 100% cutover."},
	})
	docLedger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(clock),
		outboundreceipt.WithBreakerThreshold(5),
		outboundreceipt.WithBreakerWindow(15*time.Minute),
		outboundreceipt.WithBreakerCooldown(10*time.Minute),
	)
	compEnf := New(host, WithDocPolicy(host), WithClock(clock), WithActionLedger(docLedger), WithHookProviders(hookSrc), WithCompleter(&funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			capturedPrompt = req.UserPrompt()
			if dl, ok := ctx.Deadline(); ok {
				capturedDeadline = time.Until(dl)
			}
			return outboundcompose.NewCompletionResponse(string(rawJSONOut), false, "doc-core-v1", 120, 64), nil
		},
	}))

	docURL := "https://team.feishu.cn/docx/doxcnFi5Enf"
	resEnf := compEnf.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefDocTitle("Canary Migration Plan"),
		WithDocBriefDocKey(docURL),
		WithDocBriefBaseRevision("rev-10"),
		WithDocBriefIntent(docIntent),
	))
	if !resEnf.Applied() || !resEnf.Composed() || resEnf.Degraded() {
		t.Fatalf("ModeEnforce doc compose failed: applied=%v composed=%v degraded=%v outcome=%s guards=%v",
			resEnf.Applied(), resEnf.Composed(), resEnf.Degraded(), resEnf.Outcome().Kind(), resEnf.Outcome().GuardCodes())
	}
	if !strings.Contains(capturedPrompt, `"audience":"doc"`) {
		t.Fatalf("CoreCompose prompt did not target AudienceDoc: %s", capturedPrompt)
	}
	if capturedDeadline < 25*time.Second || capturedDeadline > 31*time.Second {
		t.Fatalf("single-clock doc deadline = %s, want ~30s", capturedDeadline)
	}
	finalDoc := resEnf.FinalDoc()
	if !strings.Contains(finalDoc, "P99 latency stays at 10–20ms") ||
		!strings.Contains(finalDoc, "`10~20ms`") ||
		!strings.Contains(finalDoc, "~~legacy~~") ||
		!strings.Contains(finalDoc, "https://docs.example.com/~v1/plan") ||
		!strings.Contains(finalDoc, "```sh\ncurl https://docs.example.com/~v1/plan\n```") {
		t.Fatalf("PrepareMarkdown context-aware escaping mismatch:\n%s", finalDoc)
	}
	recEnf, ok := docLedger.Get(resEnf.ActionID())
	if !ok || !recEnf.ComposedAdopted() || recEnf.CandidateHash() != outboundreceipt.HashPayload(finalDoc) ||
		recEnf.RenderedCardHash() != outboundreceipt.HashPayload(finalDoc) ||
		docLedger.CoverageSnapshot().PaidZeroRenderCount() != 0 {
		t.Fatalf("tilde normalization caused false hash mismatch or breaker count: ok=%v adopted=%v cand=%q rend=%q zeroRender=%d",
			ok, recEnf.ComposedAdopted(), recEnf.CandidateHash(), recEnf.RenderedCardHash(), docLedger.CoverageSnapshot().PaidZeroRenderCount())
	}
	if ws := resEnf.PreSendWarnings(); len(ws) != 1 || ws[0] != "Confirm rollback drill owner before 100% cutover." {
		t.Fatalf("pre_send_warnings mismatch: %#v", ws)
	}
	if lRec, found := compEnf.DocWriteLedger().Lookup(docURL, "", visiblewrite.PrivacyExternalShared); !found || lRec.Revision() != "rev-10" {
		t.Fatalf("DocWriteLedger did not record rev-10: found=%v rev=%q", found, lRec.Revision())
	}

	// 4. Revision conflict checks (local ledger mismatch, explicit base != current, edit missing base_revision):
	//    HTTP 409 Conflict (doc_brief_revision_conflict), 0 LLM calls, 0 ledger writes, PlatformRefused.
	var conflictHandler http.HandlerFunc
	RegisterDocBriefRoute(func(_ string, fn http.HandlerFunc) { conflictHandler = fn }, func() *Component { return compEnf })
	for _, tc := range []struct {
		name string
		req  assistantwire.OutboundDocBriefRequest
	}{
		{"explicit_mismatch", assistantwire.OutboundDocBriefRequest{RawBody: "body", BaseRevision: "rev-1", CurrentRevision: "rev-2"}},
		{"local_ledger_mismatch", assistantwire.OutboundDocBriefRequest{RawBody: "body", DocKey: docURL, BaseRevision: "rev-9"}},
		{"edit_missing_base", assistantwire.OutboundDocBriefRequest{RawBody: "body", Operation: "partial_edit", CurrentRevision: "rev-10"}},
	} {
		t.Run("conflict_"+tc.name, func(t *testing.T) {
			aid := compEnf.BeginMessageSendIngress()
			tc.req.ActionID = connectorwire.OutboundEventID(aid)
			raw, _ := json.Marshal(tc.req)
			hReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(raw))
			hRec := httptest.NewRecorder()
			conflictHandler(hRec, hReq)
			if hRec.Code != http.StatusConflict || !strings.Contains(hRec.Body.String(), assistantwire.CodeDocBriefRevisionConflict) {
				t.Fatalf("conflict %s status=%d body=%s", tc.name, hRec.Code, hRec.Body.String())
			}
			if rConf, ok := docLedger.Get(aid); !ok || rConf.PlatformOutcome() != outboundreceipt.PlatformRefused || rConf.ModelCalled() {
				t.Fatalf("conflict %s receipt mismatch: ok=%v plat=%s called=%v", tc.name, ok, rConf.PlatformOutcome(), rConf.ModelCalled())
			}
		})
	}

	// 5. VerifyReadback fault injection across ALL 6 warning codes + clean 1-step & 2-step readback.
	faultCases := []struct {
		name     string
		format   string
		remote   string
		wantCode assistantwire.DocReadbackWarningCode
	}{
		{
			name:     "unexpected_strikethrough_xml",
			format:   voicelint.ReadbackFormatXML,
			remote:   "<doc><h2>Rollout Summary</h2><p>P99 latency <del>old</del> <del>unexpected</del> 10–20ms. Do not skip rollback rehearsal. https://docs.example.com/~v1/plan</p><code lang=\"sh\">curl</code><ul><li>1</li><li>2</li><li>3</li><li>4</li><li>5</li></ul></doc>",
			wantCode: assistantwire.DocReadbackWarningUnexpectedStrikethrough,
		},
		{
			name:     "missing_url",
			format:   voicelint.ReadbackFormatMarkdown,
			remote:   strings.ReplaceAll(finalDoc, "https://docs.example.com/~v1/plan", "link-removed"),
			wantCode: assistantwire.DocReadbackWarningMissingURL,
		},
		{
			name:     "missing_heading",
			format:   voicelint.ReadbackFormatMarkdown,
			remote:   strings.ReplaceAll(finalDoc, "## Rollout Summary", "Rollout body"),
			wantCode: assistantwire.DocReadbackWarningMissingHeading,
		},
		{
			name:     "missing_code_block",
			format:   voicelint.ReadbackFormatMarkdown,
			remote:   strings.ReplaceAll(finalDoc, "```sh\ncurl https://docs.example.com/~v1/plan\n```", "curl https://docs.example.com/~v1/plan"),
			wantCode: assistantwire.DocReadbackWarningMissingCodeBlock,
		},
		{
			name:     "list_item_drop",
			format:   voicelint.ReadbackFormatMarkdown,
			remote:   strings.ReplaceAll(finalDoc, "- Item 3\n- Item 4\n- Item 5", ""),
			wantCode: assistantwire.DocReadbackWarningListItemDrop,
		},
		{
			name:     "missing_negation_anchor",
			format:   voicelint.ReadbackFormatMarkdown,
			remote:   strings.ReplaceAll(finalDoc, "Do not skip rollback rehearsal", "Proceed directly with rehearsal"),
			wantCode: assistantwire.DocReadbackWarningMissingNegationAnchor,
		},
	}
	for _, fc := range faultCases {
		t.Run("readback_"+fc.name, func(t *testing.T) {
			rb := compEnf.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
				"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, finalDoc,
				WithDocBriefActionID(resEnf.ActionID()),
				WithDocBriefDocTitle("Canary Migration Plan"),
				WithDocBriefWrittenContent(fc.remote, fc.format),
			))
			v := rb.ReadbackVerdict()
			if v == nil || v.Status != assistantwire.DocReadbackStatusWarned || v.OK {
				t.Fatalf("expected warned verdict for %s, got %+v", fc.name, v)
			}
			found := false
			for _, w := range v.Warnings {
				if w.Code == fc.wantCode && w.Count > 0 {
					found = true
				}
				if strings.Contains(w.Detail, "docs.example.com") || strings.Contains(w.Detail, "Rollout") {
					t.Fatalf("readback warning detail leaked raw prose/URL: %+v", w)
				}
			}
			if !found {
				t.Fatalf("expected warning code %s in %+v", fc.wantCode, v.Warnings)
			}
		})
	}

	// Clean 2-step readback reusing resEnf.ActionID() settles PlatformSent without re-calling LLM.
	rbClean2 := compEnf.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, finalDoc,
		WithDocBriefActionID(resEnf.ActionID()),
		WithDocBriefDocTitle("Canary Migration Plan"),
		WithDocBriefWrittenContent(finalDoc, voicelint.ReadbackFormatMarkdown),
	))
	if v := rbClean2.ReadbackVerdict(); v == nil || v.Status != assistantwire.DocReadbackStatusPassed || !v.OK || len(v.Warnings) != 0 {
		t.Fatalf("expected clean 2-step readback passed, got %+v", v)
	}
	if rSettled, _ := docLedger.Get(resEnf.ActionID()); rSettled.PlatformOutcome() != outboundreceipt.PlatformSent ||
		rSettled.ApprovedPayloadHash() != outboundreceipt.HashPayload(finalDoc) ||
		rSettled.SentPayloadHash() != outboundreceipt.HashPayload(finalDoc) {
		t.Fatalf("2-step readback did not settle PlatformSent cleanly: %+v", rSettled)
	}

	// Clean 1-step compose + readback in one call.
	rbClean1 := compEnf.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefDocTitle("Canary Migration Plan"),
		WithDocBriefIntent(docIntent),
		WithDocBriefWrittenContent(finalDoc, voicelint.ReadbackFormatMarkdown),
	))
	if !rbClean1.Applied() || rbClean1.ReadbackVerdict() == nil || !rbClean1.ReadbackVerdict().OK {
		t.Fatalf("1-step compose+readback mismatch: applied=%v verdict=%+v", rbClean1.Applied(), rbClean1.ReadbackVerdict())
	}

	// 6. Timeout injection (25ms single clock) + 5 paid-gen-zero-render trips BreakerOpen -> 6th burns 0 tokens.
	canceledCh := make(chan error, 1)
	timeoutLedger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(clock),
		outboundreceipt.WithBreakerThreshold(5),
		outboundreceipt.WithBreakerWindow(15*time.Minute),
		outboundreceipt.WithBreakerCooldown(10*time.Minute),
	)
	var failCalls atomic.Int32
	compTimeout := New(host, WithDocPolicy(host), WithClock(clock), WithActionLedger(timeoutLedger), WithCompleter(&funcCompleter{
		fn: func(ctx context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			n := failCalls.Add(1)
			if n == 1 {
				<-ctx.Done()
				canceledCh <- ctx.Err()
				return outboundcompose.NewCompletionResponse("", false, "slow-doc", 50, 0), ctx.Err()
			}
			// Subsequent 4 calls inject fabricated URL -> airlock rejection (paid-gen-zero-render).
			return outboundcompose.NewCompletionResponse(`{"text":"See https://fabricated.example.com/nope"}`, false, "bad-doc", 50, 20), nil
		},
	}))
	resTO := compTimeout.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefIntent(docIntent),
		WithDocBriefDeadline(25*time.Millisecond),
	))
	select {
	case err := <-canceledCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on upstream doc completer, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("doc timeout did not cancel upstream completer promptly")
	}
	if resTO.Applied() || !resTO.Degraded() || !strings.Contains(resTO.FinalDoc(), "10–20ms") {
		t.Fatalf("timeout degraded doc missing ~ -> – protection: applied=%v degraded=%v doc=%q", resTO.Applied(), resTO.Degraded(), resTO.FinalDoc())
	}
	if recTO, _ := timeoutLedger.Get(resTO.ActionID()); recTO.CallOutcome() != outboundreceipt.CallTimeout || recTO.ComposedAdopted() {
		t.Fatalf("timeout receipt mismatch: call=%s adopted=%v", recTO.CallOutcome(), recTO.ComposedAdopted())
	}

	for i := range 4 {
		advanceClock(20 * time.Second)
		r := compTimeout.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
			"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
			WithDocBriefIntent(docIntent),
		))
		if r.Applied() {
			t.Fatalf("failure %d unexpectedly adopted", i+2)
		}
	}
	if timeoutLedger.CoverageSnapshot().BreakerState() != outboundreceipt.BreakerOpen {
		t.Fatalf("expected BreakerOpen after 5 doc paid-gen-zero-render calls, got %s", timeoutLedger.CoverageSnapshot().BreakerState())
	}

	callsBeforeOpen := failCalls.Load()
	resOpen := compTimeout.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefIntent(docIntent),
	))
	if failCalls.Load() != callsBeforeOpen {
		t.Fatalf("6th call while BreakerOpen burned %d model calls, want 0", failCalls.Load()-callsBeforeOpen)
	}
	if resOpen.Applied() || !resOpen.Degraded() || !strings.Contains(resOpen.FinalDoc(), "10–20ms") {
		t.Fatalf("breaker-open degraded doc mismatch: %q", resOpen.FinalDoc())
	}
	if recOpen, _ := timeoutLedger.Get(resOpen.ActionID()); recOpen.ModelCalled() || recOpen.EligibilityOutcome() != outboundreceipt.EligibilitySkippedBreakerOpen {
		t.Fatalf("breaker-open receipt mismatch: called=%v elig=%s", recOpen.ModelCalled(), recOpen.EligibilityOutcome())
	}
}

type fi6Devices struct{}

func (fi6Devices) Has(id string) bool { return id == "box" }
func (fi6Devices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (fi6Devices) Views() []devices.View {
	return []devices.View{{ID: "box", Name: "box", Online: true, Reachable: true}}
}

type fi6SentStore struct {
	mu   sync.Mutex
	rows []db.SentAsUser
}

func (s *fi6SentStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (s *fi6SentStore) PutSetting(context.Context, string, any) error      { return nil }
func (s *fi6SentStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, row)
	return int64(len(s.rows)), nil
}
func (s *fi6SentStore) SentAsUsers(context.Context, int64, int, string) ([]db.SentAsUser, int64, error) {
	return nil, 0, nil
}
func (s *fi6SentStore) PruneSentAsUser(context.Context, time.Time) (int64, error) { return 0, nil }
func (s *fi6SentStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

// FI-6: Full Bash lark-cli bypass chain (larkgateport.PostToolLarkWriteEvents -> extmgr.RecordNodeSent
// -> outboundcomposeadapt.RecordNodeDocWriteWithHook -> ActionLedger.CoverageSnapshot) proves all 7
// bypass shapes are audited with zero PII, 0 sent_as_user rows, 0 ModeOff disk writes, fail-closed
// action_id channel verification, and honest universal denominator math (CoverageRatio == 0.4).
func TestFI6BashLarkCLIBypassAuditGapAndActionReceiptUniversalDenominator(t *testing.T) {
	sentStore := &fi6SentStore{}
	extMgr := extmgr.New(extmgr.Options{
		Dir:     t.TempDir(),
		Config:  &extmgr.Config{},
		Store:   sentStore,
		Devices: fi6Devices{},
	})

	runThroughChain := func(t *testing.T, comp *Component, mode outboundcompose.Mode, cmd, resp string) ([]proto.LarkSent, bool) {
		t.Helper()
		inJSON, _ := json.Marshal(map[string]string{"command": cmd})
		events, noRef := larkgateport.PostToolLarkWriteEvents("Bash", inJSON, []byte(resp), "sess-fi6")
		for _, ev := range events {
			if ev.Text != "" || ev.MessageRef != "" {
				t.Fatalf("event leaked raw text or message_ref: %+v", ev)
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := extMgr.RecordNodeSent(context.Background(), "box", raw); err != nil {
				t.Fatalf("extmgr.RecordNodeSent rejected valid observe event (%s %s): %v", ev.Method, ev.Path, err)
			}
			comp.RecordNodeDocWriteWithHook(context.Background(), raw, mode)
		}
		return events, noRef
	}

	// Part 1: Verify all 7 direct Bash lark-cli bypass shapes through the full chain (including ModeOff -> 0 disk writes!).
	kbDirAll := t.TempDir()
	shAll := newStubHost(t)
	shAll.telemetryDir = kbDirAll
	hostAll := &docBriefStubHost{stubHost: shAll, docBriefMode: outboundcompose.ModeOff}
	compAll := New(hostAll, WithDocPolicy(hostAll))

	bypassCmds := []struct {
		name      string
		cmd       string
		resp      string
		wantNoRef bool
	}{
		{"docs_create_with_ref", `lark-cli docs +create --title 'Spec'`, `{"exit_code":0,"stdout":"{\"document_id\":\"doxcnFi6_1\"}"}`, false},
		{"docs_create_without_ref", `lark-cli docs +create --title 'SpecNoRef'`, `{"exit_code":0,"stdout":"done"}`, true},
		{"docs_update", `lark-cli docs +update --doc doxcnFi6_2 --markdown 'SECRET_DOC_BODY'`, `{"exit_code":0}`, false},
		{"docs_block_replace", `lark-cli docs +block-replace --doc doxcnFi6_3 --block-id blk_1`, `{"exit_code":0}`, false},
		{"im_messages_send", `lark-cli im +messages-send --receive-id oc_secretchat --receive-id-type chat_id --text 'SECRET_IM_MSG'`, `{"exit_code":0,"stdout":"{\"data\":{\"message_id\":\"om_secret1\"}}"}`, false},
		{"im_messages_reply", `lark-cli im +messages-reply --message-id om_secret2 --text 'SECRET_REPLY_MSG'`, `{"exit_code":0}`, false},
		{"api_post_docx", `lark-cli api POST /open-apis/docx/v1/documents/doxcnFi6_4/blocks/blk_2/children -d '{}'`, `{"exit_code":0}`, false},
		{"api_post_im", `lark-cli api POST "/open-apis/im/v1/messages?receive_id_type=chat_id" -d '{"receive_id":"oc_secretchat","content":"SECRET_API_MSG"}'`, `{"exit_code":0}`, false},
	}
	for _, bc := range bypassCmds {
		events, noRef := runThroughChain(t, compAll, outboundcompose.ModeOff, bc.cmd, bc.resp)
		if len(events) != 1 || noRef != bc.wantNoRef {
			t.Fatalf("%s: len(events)=%d noRef=%v (want 1, %v)", bc.name, len(events), noRef, bc.wantNoRef)
		}
		rawEv, _ := json.Marshal(events[0])
		for _, forbidden := range []string{"SECRET_DOC_BODY", "SECRET_IM_MSG", "SECRET_REPLY_MSG", "SECRET_API_MSG", "oc_secretchat", "om_secret1", "om_secret2"} {
			if strings.Contains(string(rawEv), forbidden) {
				t.Fatalf("%s leaked %q into wire event: %s", bc.name, forbidden, string(rawEv))
			}
		}
	}
	snapAll := compAll.ActionLedger().CoverageSnapshot()
	if snapAll.UncoveredBypassCount() != len(bypassCmds) || snapAll.TotalEligibleExternal() != len(bypassCmds) || snapAll.CoverageRatio() != 0 {
		t.Fatalf("all-bypass snapshot mismatch: %+v ratio=%v", snapAll, snapAll.CoverageRatio())
	}
	if sentStore.count() != 0 {
		t.Fatalf("observe-only bypass events inserted %d sent_as_user rows, want 0", sentStore.count())
	}
	if entries, err := os.ReadDir(kbDirAll); err != nil || len(entries) != 0 {
		t.Fatalf("ModeOff bypass auditing must write 0 files to disk, got %v err=%v", entries, err)
	}

	// Confirm non-anonymous / non-lark-cli IM observe report is STILL rejected by extmgr.
	badObs, _ := json.Marshal(proto.LarkSent{
		Command:    "ex",
		Method:     http.MethodPost,
		Path:       "/conversations/c1/messages",
		Text:       "hello",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughObserve},
	})
	if _, err := extMgr.RecordNodeSent(context.Background(), "box", badObs); err == nil {
		t.Fatal("extmgr must still reject non-anonymous ex /conversations/c1/messages observe report")
	}

	// Confirm read-only, --dry-run, non-zero exit, blocks/convert, and reactions emit 0 false positives.
	for _, quiet := range []struct{ cmd, resp string }{
		{`lark-cli docs +fetch --doc doxcn1`, `{"exit_code":0}`},
		{`lark-cli im +messages-send --dry-run --chat-id oc_1 --text hi`, `{"exit_code":0}`},
		{`lark-cli im +messages-send --chat-id oc_1 --text hi`, `{"exit_code":1}`},
		{`lark-cli api POST /open-apis/docx/v1/documents/blocks/convert -d '{}'`, `{"exit_code":0}`},
		{`lark-cli api POST /open-apis/im/v1/messages/om_1/reactions -d '{}'`, `{"exit_code":0}`},
	} {
		if events, _ := runThroughChain(t, compAll, outboundcompose.ModeOff, quiet.cmd, quiet.resp); len(events) != 0 {
			t.Fatalf("quiet command %q emitted false positive: %+v", quiet.cmd, events)
		}
	}
	if compAll.ActionLedger().CoverageSnapshot().UncoveredBypassCount() != len(bypassCmds) {
		t.Fatalf("quiet commands inflated uncovered bypass count: got %d, want %d", compAll.ActionLedger().CoverageSnapshot().UncoveredBypassCount(), len(bypassCmds))
	}

	// Part 2: Exact universal denominator math — 2 covered (1 doc + 1 im, valid PERSONA_OUTBOUND_ACTION_ID
	// settles PlatformSent) + 3 uncovered Bash bypasses (no id, forged id, cross-channel id in ModeOff)
	// => TotalEligibleExternal == 5, CoveredCount == 2, UncoveredBypassCount == 3, CoverageRatio() == 0.4!
	kbDirMath := t.TempDir()
	shMath := newStubHost(t)
	shMath.telemetryDir = kbDirMath
	hostMath := &docBriefStubHost{stubHost: shMath, docBriefMode: outboundcompose.ModeEnforce}
	compMath := New(hostMath, WithDocPolicy(hostMath), WithCompleter(&funcCompleter{
		fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse(`{"text":"Rollout update ready for review."}`, false, "core-v1", 40, 15), nil
		},
	}))

	// Covered #1: Doc composed via Core primitive, then written via lark-cli carrying PERSONA_OUTBOUND_ACTION_ID.
	docIntent := outboundcompose.NewOutboundIntent(
		outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, visiblewrite.RegisterExecutive, visiblewrite.PrivacyExternalShared, ""),
		visiblewrite.PurposeInform,
		outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
			outboundcompose.NewDisclosableFact("Rollout update ready for review.", visiblewrite.EpistemicObserved, "status"),
		}),
	)
	coveredDocRes := compMath.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeInform, outboundcompose.DocOpNew, "",
		WithDocBriefIntent(docIntent),
	))
	coveredDocID := coveredDocRes.ActionID()
	runThroughChain(t, compMath, outboundcompose.ModeOff,
		`PERSONA_OUTBOUND_ACTION_ID=`+coveredDocID+` lark-cli docs +create --title 'Covered Doc'`,
		`{"exit_code":0,"stdout":"{\"document_id\":\"doxcnCovDoc\"}"}`,
	)
	if recDoc, ok := compMath.ActionLedger().Get(coveredDocID); !ok || !recDoc.CoveredByPrimitive() || recDoc.PlatformOutcome() != outboundreceipt.PlatformSent {
		t.Fatalf("covered doc receipt did not settle PlatformSent via PERSONA_OUTBOUND_ACTION_ID: ok=%v covered=%v plat=%s", ok, recDoc.CoveredByPrimitive(), recDoc.PlatformOutcome())
	}

	// Covered #2: IM composed via Core primitive, then sent via lark-cli carrying matching IM PERSONA_OUTBOUND_ACTION_ID.
	coveredIMID := compMath.BeginMessageSendIngress()
	compMath.ActionLedger().UpdateEligibility(coveredIMID, "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
	runThroughChain(t, compMath, outboundcompose.ModeOff,
		`PERSONA_OUTBOUND_ACTION_ID=`+coveredIMID+` lark-cli im +messages-send --chat-id oc_team --text 'hi'`,
		`{"exit_code":0}`,
	)
	if recIM, ok := compMath.ActionLedger().Get(coveredIMID); !ok || !recIM.CoveredByPrimitive() || recIM.PlatformOutcome() != outboundreceipt.PlatformSent {
		t.Fatalf("covered IM receipt did not settle PlatformSent via PERSONA_OUTBOUND_ACTION_ID: ok=%v covered=%v plat=%s", ok, recIM.CoveredByPrimitive(), recIM.PlatformOutcome())
	}

	// Uncovered #1: No PERSONA_OUTBOUND_ACTION_ID (in ModeOff).
	runThroughChain(t, compMath, outboundcompose.ModeOff,
		`lark-cli im +messages-send --chat-id oc_bypass --text 'direct bypass'`,
		`{"exit_code":0}`,
	)
	// Uncovered #2: Syntactically valid but unknown/forged PERSONA_OUTBOUND_ACTION_ID (not in ActionLedger).
	runThroughChain(t, compMath, outboundcompose.ModeOff,
		`PERSONA_OUTBOUND_ACTION_ID=obe_deadbeefdeadbeefdeadbeefdeadbeef lark-cli docs +update --doc doxcnForge`,
		`{"exit_code":0}`,
	)
	// Uncovered #3: Cross-channel reuse (passing covered DOC action_id to an IM send -> MUST fail closed!).
	runThroughChain(t, compMath, outboundcompose.ModeOff,
		`PERSONA_OUTBOUND_ACTION_ID=`+coveredDocID+` lark-cli im +messages-reply --message-id om_cross --text 'cross'`,
		`{"exit_code":0}`,
	)

	snap := compMath.ActionLedger().CoverageSnapshot()
	if snap.TotalEligibleExternal() != 5 || snap.CoveredCount() != 2 || snap.UncoveredBypassCount() != 3 || snap.CoverageRatio() != 0.4 {
		t.Fatalf("universal denominator mismatch: total=%d covered=%d bypass=%d ratio=%v (want 5, 2, 3, 0.4)",
			snap.TotalEligibleExternal(), snap.CoveredCount(), snap.UncoveredBypassCount(), snap.CoverageRatio())
	}
	if sentStore.count() != 0 {
		t.Fatalf("expected 0 sent_as_user rows across entire FI-6 run, got %d", sentStore.count())
	}
	if entries, err := os.ReadDir(kbDirMath); err != nil || len(entries) != 0 {
		t.Fatalf("ModeOff bypass audit in compMath wrote unexpected disk files: %v err=%v", entries, err)
	}

	// Part 3: Pass-1 adversarial hardening — action_id replay spoofing, declined/withdrawn receipt
	// hijack, non-Lark IM channel rejection, concurrent TOCTOU double-claim, and expanded CLI shapes.
	t.Run("pass1_replay_declined_slack_concurrent_and_expanded_cli", func(t *testing.T) {
		shHard := newStubHost(t)
		shHard.telemetryDir = t.TempDir()
		hostHard := &docBriefStubHost{stubHost: shHard, docBriefMode: outboundcompose.ModeOff}
		compHard := New(hostHard, WithDocPolicy(hostHard))

		// 3a. Replay: first IM observe claims coveredIM; second replay MUST count as uncovered_bypass!
		covIM := compHard.BeginMessageSendIngress()
		compHard.ActionLedger().UpdateEligibility(covIM, "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
		runThroughChain(t, compHard, outboundcompose.ModeOff,
			`PERSONA_OUTBOUND_ACTION_ID=`+covIM+` lark-cli im +messages-send --chat-id oc_1 --text first`,
			`{"exit_code":0}`,
		)
		runThroughChain(t, compHard, outboundcompose.ModeOff,
			`PERSONA_OUTBOUND_ACTION_ID=`+covIM+` lark-cli im +messages-send --chat-id oc_2 --text replay`,
			`{"exit_code":0}`,
		)
		if got := compHard.ActionLedger().CoverageSnapshot().UncoveredBypassCount(); got != 1 {
			t.Fatalf("replayed IM action_id must record 1 uncovered_bypass, got %d", got)
		}

		// 3b. Declined receipt cannot be hijacked by Bash CLI.
		declinedIM := compHard.BeginMessageSendIngress()
		compHard.ActionLedger().UpdateEligibility(declinedIM, "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
		compHard.ActionLedger().RecordUserResolution(declinedIM, outboundreceipt.ResolutionDeclined, "")
		runThroughChain(t, compHard, outboundcompose.ModeOff,
			`PERSONA_OUTBOUND_ACTION_ID=`+declinedIM+` lark-cli im +messages-reply --message-id om_1 --text hijack`,
			`{"exit_code":0}`,
		)
		if got := compHard.ActionLedger().CoverageSnapshot().UncoveredBypassCount(); got != 2 {
			t.Fatalf("declined IM receipt hijack must record uncovered_bypass (want 2), got %d", got)
		}

		// 3c. Non-Lark IM channel (slack) receipt cannot cover lark-cli IM bypass.
		slackID := compHard.BeginMessageSendIngress()
		compHard.ActionLedger().UpdateEligibility(slackID, "slack", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
		runThroughChain(t, compHard, outboundcompose.ModeOff,
			`PERSONA_OUTBOUND_ACTION_ID=`+slackID+` lark-cli im +messages-edit --message-id om_1 --text edit`,
			`{"exit_code":0}`,
		)
		if got := compHard.ActionLedger().CoverageSnapshot().UncoveredBypassCount(); got != 3 {
			t.Fatalf("slack receipt must not cover lark-cli IM bypass (want 3), got %d", got)
		}

		// 3d. Concurrent TOCTOU double-claim race: 8 goroutines racing on the same covered IM action_id
		//     produce strictly 1 covered claim and 7 uncovered bypasses!
		raceIM := compHard.BeginMessageSendIngress()
		compHard.ActionLedger().UpdateEligibility(raceIM, "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
		raceEv, _ := json.Marshal(proto.LarkSent{
			Command:          "lark-cli",
			Method:           http.MethodPut,
			Path:             "/open-apis/im/v1/messages/_",
			OutboundActionID: proto.OutboundActionID(raceIM),
			LetThrough:       proto.LarkLetThrough{Kind: proto.LarkThroughObserve},
		})
		const racers = 8
		start := make(chan struct{})
		var recordedBypasses atomic.Int32
		var wg sync.WaitGroup
		wg.Add(racers)
		for range racers {
			go func() {
				defer wg.Done()
				<-start
				if rec, _ := compHard.RecordNodeWriteBypassAudit(raceEv); rec {
					recordedBypasses.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if got := recordedBypasses.Load(); got != racers-1 {
			t.Fatalf("concurrent double-claim recorded %d bypasses, want %d", got, racers-1)
		}

		// 3e. Expanded CLI bypass shapes through full chain: sh -c, dynamic $MSG_ID, PUT edit, native im messages.
		expandedCmds := []string{
			`sh -c 'lark-cli api PUT /open-apis/im/v1/messages/$MSG_ID -d"{\"content\":\"hi\"}"'`,
			`bash -lc 'env FOO="$BAR" lark-cli im messages create --chat-id oc_1'`,
			`timeout -s TERM 10s lark-cli im messages patch --message-id om_1`,
			`lark-cli -- im messages forward --message-id om_1`,
			`lark-cli im +messages-edit --message-id om_1 --text updated`,
		}
		beforeExp := compHard.ActionLedger().CoverageSnapshot().UncoveredBypassCount()
		for _, cmd := range expandedCmds {
			evs, _ := runThroughChain(t, compHard, outboundcompose.ModeOff, cmd, `{"exit_code":0}`)
			if len(evs) != 1 {
				t.Fatalf("expanded bypass %q emitted %d events, want 1", cmd, len(evs))
			}
		}
		if got := compHard.ActionLedger().CoverageSnapshot().UncoveredBypassCount(); got != beforeExp+len(expandedCmds) {
			t.Fatalf("expanded bypasses count = %d, want %d", got, beforeExp+len(expandedCmds))
		}
	})
}

// End-to-end P0 production regression test covering BOTH compounding Comms v3 defects:
// (1) IM compression dropping redundant dates/internal IDs or localizing 12-18 -> 12月18日 adopts cleanly;
// (2) ANY fallback (Airlock reject on fabricated URL / mutated ID / wrong date, timeout, provider error,
//
//	or circuit breaker OPEN) preserves the caller's first-person in.Text rather than overwriting the
//	approval card with third-person disclosable_facts + requested_action;
//
// (3) Pure-intent (empty draft) still degrades cleanly to plain disclosable_facts + requested_action.
func TestP0IMCompressionAndDegradedDraftStopBleedEndToEnd(t *testing.T) {
	const callerDraft = "本周能排上区域A同步到区域B的 3 个延迟指标埋点吗？动工时告诉我，我把指标和标签基数建议同步你。" // i18n-ignore: synthetic IM regression fixture
	rawInput, err := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli",
		Target:  "ou_peer_bob",
		Text:    callerDraft,
		Key:     "p0-im-regression-1",
		Intent: &approvaldurable.MessageSendIntent{
			Purpose:         "ask",
			RequestedAction: "询问Bob这周是否排得上该同步延迟指标埋点，动工时告知以便同步3个指标与标签基数建议", // i18n-ignore: synthetic IM regression fixture
			DisclosableFacts: []string{
				"12-18双方约定区域A通过relay_ci同步到区域B的3个延迟指标排到下周后半周（约12-25）", // i18n-ignore: synthetic IM regression fixture
				"12-18发送方表示动工时把3个指标和标签基数建议发给Bob参考",                   // i18n-ignore: synthetic IM regression fixture
			},
			AudienceHint: "engineering peer",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	in, purpose, msgIntent, _, prepared, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(rawInput)
	if err != nil {
		t.Fatalf("DecodeAndPrepareMessageSendInput: %v", err)
	}

	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	buildReq := func(actionID, draft string) AsyncPublishRequest {
		return BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:"+actionID, "ix_"+actionID, "scope:"+actionID,
			in.Channel, in.Target, "", "Bob", draft, in.SingleAsk, purpose,
			false, "", nil, "", false, "lark:user",
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncEventID(actionID), WithAsyncIdentity("user"), WithAsyncIntent(msgIntent),
		)
	}

	// Case 1: IM compression dropping 12-18 / 12-25 / relay_ci adopts cleanly.
	compressOut := "本周能排上区域A同步到区域B那 3 个延迟指标埋点吗？动工时叫我，我把指标和标签基数建议同步你。" // i18n-ignore: synthetic IM regression fixture
	comp1 := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"`+compressOut+`","pre_send_warnings":[]}`, false, "im-v1", 80, 30), nil
	}}))
	aid1 := comp1.BeginMessageSendIngress()
	frozen1 := comp1.ComposeSync(context.Background(), buildReq(aid1, prepared.EditableText))
	wire1, prep1, applied1 := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, in.Mentions, in.Text, frozen1.Composed(), frozen1.DegradedExplicitIntent(), frozen1.FinalText())
	if !frozen1.Composed() || !applied1 || wire1 != compressOut || prep1.EditableText != compressOut {
		t.Fatalf("Case 1 (IM compression) failed: composed=%v applied=%v guards=%v wire=%q", frozen1.Composed(), applied1, frozen1.HookGuardCodes(), wire1)
	}

	// Case 2: IM compression localizing 12-18 -> 12月18日 adopts cleanly.
	localizeOut := "12月18日约的区域A同步到区域B那 3 个指标埋点这周能排上吗？动工时同步我一下，我把指标和标签建议发你。" // i18n-ignore: synthetic IM regression fixture
	comp2 := New(host, WithCompleter(&funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"`+localizeOut+`","pre_send_warnings":[]}`, false, "im-v1", 80, 32), nil
	}}))
	aid2 := comp2.BeginMessageSendIngress()
	frozen2 := comp2.ComposeSync(context.Background(), buildReq(aid2, prepared.EditableText))
	wire2, prep2, applied2 := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, in.Mentions, in.Text, frozen2.Composed(), frozen2.DegradedExplicitIntent(), frozen2.FinalText())
	if !frozen2.Composed() || !applied2 || wire2 != localizeOut || prep2.EditableText != localizeOut {
		t.Fatalf("Case 2 (date localization) failed: composed=%v applied=%v guards=%v wire=%q", frozen2.Composed(), applied2, frozen2.HookGuardCodes(), wire2)
	}

	// Case 3: Forced Airlock reject (fabricated URL / mutated ID / wrong date), timeout, provider error,
	// and circuit breaker OPEN all fail closed AND preserve callerDraft with ZERO third-person dump!
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	ledger := outboundreceipt.NewActionLedger(
		outboundreceipt.WithLedgerClock(func() time.Time { return now }),
		outboundreceipt.WithBreakerThreshold(2),
	)
	faultCases := []struct {
		name string
		fn   func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error)
	}{
		{
			name: "fabricated_url",
			fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				return outboundcompose.NewCompletionResponse(`{"text":"看下 https://evil.example.com/metrics 这周能排吗？"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			},
		},
		{
			name: "mutated_identifier",
			fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				return outboundcompose.NewCompletionResponse(`{"text":"other_ci 那 3 个指标这周能排上吗？"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			},
		},
		{
			name: "wrong_localized_date",
			fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				return outboundcompose.NewCompletionResponse(`{"text":"12月19日约的那 3 个指标这周能排上吗？"}`, false, "m", 40, 20), nil // i18n-ignore: synthetic fixture
			},
		},
		{
			name: "timeout",
			fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				return outboundcompose.CompletionResponse{}, context.DeadlineExceeded
			},
		},
		{
			name: "provider_error",
			fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				return outboundcompose.CompletionResponse{}, errors.New("upstream 502")
			},
		},
	}
	for _, tc := range faultCases {
		t.Run("fallback_"+tc.name, func(t *testing.T) {
			comp := New(host, WithCompleter(&funcCompleter{fn: tc.fn}))
			aid := comp.BeginMessageSendIngress()
			frozen := comp.ComposeSync(context.Background(), buildReq(aid, prepared.EditableText))
			wire, prepCard, applied := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, in.Mentions, in.Text, frozen.Composed(), frozen.DegradedExplicitIntent(), frozen.FinalText())
			if frozen.Composed() || !frozen.Degraded() || frozen.DegradedExplicitIntent() || applied {
				t.Fatalf("%s state mismatch: composed=%v degraded=%v explicit=%v applied=%v", tc.name, frozen.Composed(), frozen.Degraded(), frozen.DegradedExplicitIntent(), applied)
			}
			if wire != callerDraft || prepCard.EditableText != callerDraft {
				t.Fatalf("%s overwrote caller draft: wire=%q editable=%q", tc.name, wire, prepCard.EditableText)
			}
			if strings.Contains(wire, "12-18双方约定") || strings.Contains(wire, "询问Bob这周是否排得上") { // i18n-ignore: synthetic regression check
				t.Fatalf("%s leaked third-person intent dump: %q", tc.name, wire)
			}
		})
	}

	// Circuit breaker OPEN fallback also preserves callerDraft with 0 LLM calls.
	for range 2 {
		id := ledger.BeginAction("", "larkcli", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)
		ledger.RecordModelCall(id, outboundreceipt.NewModelCallRecord(true, "m", 10, 5, 10, outboundreceipt.CallTimeout, "", outboundreceipt.AirlockDegradedPlain))
	}
	compOpen := New(host, WithActionLedger(ledger), WithClock(func() time.Time { return now }), WithCompleter(&funcCompleter{
		fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			t.Fatal("completer must not be invoked while breaker is OPEN")
			return outboundcompose.CompletionResponse{}, nil
		},
	}))
	aidOpen := compOpen.BeginMessageSendIngress()
	frozenOpen := compOpen.ComposeSync(context.Background(), buildReq(aidOpen, prepared.EditableText))
	wireOpen, prepOpen, appliedOpen := outboundvoice.ApplyFrozenOrDegradedMessageSendText(prepared, in.Mentions, in.Text, frozenOpen.Composed(), frozenOpen.DegradedExplicitIntent(), frozenOpen.FinalText())
	if appliedOpen || frozenOpen.DegradedExplicitIntent() || wireOpen != callerDraft || prepOpen.EditableText != callerDraft {
		t.Fatalf("breaker-open fallback overwrote caller draft: applied=%v explicit=%v wire=%q", appliedOpen, frozenOpen.DegradedExplicitIntent(), wireOpen)
	}

	// Case 4: Pure-intent (empty caller draft) degrades to plain disclosable_facts + requested_action.
	aidPure := compOpen.BeginMessageSendIngress()
	frozenPure := compOpen.ComposeSync(context.Background(), buildReq(aidPure, ""))
	wirePure, prepPure, appliedPure := outboundvoice.ApplyFrozenOrDegradedMessageSendText(outboundtext.Message{}, nil, "", frozenPure.Composed(), frozenPure.DegradedExplicitIntent(), frozenPure.FinalText())
	if appliedPure || !frozenPure.DegradedExplicitIntent() || !strings.Contains(wirePure, "12-18") || !strings.Contains(prepPure.EditableText, "询问Bob这周是否排得上") { // i18n-ignore: synthetic fixture
		t.Fatalf("pure-intent fallback mismatch: applied=%v explicit=%v wire=%q", appliedPure, frozenPure.DegradedExplicitIntent(), wirePure)
	}
}

// True end-to-end card publication + approval payload hash + mock transport verification test:
// (a) blank message_send.Text rejected at ingress;
// (b) ComposeSync, RunAsyncDetachedDeduplicated (bounded wait), no-model refs-only direct baseline,
//
//	saturated async queue, and post-guard-rejected (applied=false) rewrite ->
//	ApplyFrozenOrDegradedMessageSendTextForChannel -> BuildMessageSendCardArtifacts ->
//	ResolvePreparedMessageSendDelivery -> mock transport dispatch + approved_hash == sent_hash;
//
// (c) localized missing-ref card notice (EN/zh-Hans/ja) with safe display label ONLY (zero raw
//
//	https:// URLs, zero internal snake_case codes), suppressed in shadow mode & when URL present;
//
// (d) non-IM (email/web_publish) & sanitized-empty <at>-only IM drafts honor degradedExplicitIntent.
func TestP0EndToEndCardPublicationPayloadHashAndMissingRefWarning(t *testing.T) {
	// (a) Blank message_send.Text MUST fail ingress validation.
	blankRaw, _ := json.Marshal(approvaldurable.MessageSendInput{
		Channel: "larkcli",
		Target:  "oc_team_e2e",
		Text:    "   \n\t  ",
		Key:     "p0-blank-1",
		Intent: &approvaldurable.MessageSendIntent{
			Purpose:          "ask",
			DisclosableFacts: []string{"12-18 sync confirmed."},
		},
	})
	if _, _, _, _, _, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(blankRaw); err == nil {
		t.Fatal("blank message_send.Text must be rejected at ingress")
	}

	const specURL = "https://docs.example.com/team/spec/42?token=secret"
	const draftNoURL = "@Bob 本周能排上区域A同步到区域B的 3 个延迟指标埋点吗？动工时告诉我。" // i18n-ignore: synthetic IM fixture
	const draftWithURL = draftNoURL + " " + specURL
	mentions := []outboundtext.Mention{{UserID: "ou_bob", Name: "Bob"}}
	protoOpts, prepOpts := fi1BotDMAndOwnerDMOptions()
	defaultSender := proto.SenderKey("larkcli:bot")

	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce

	verifyCardDelivery := func(t *testing.T, label string, in approvaldurable.MessageSendInput, prepOrig outboundtext.Message, frozen FrozenPublishResult, wantMissingRefLabel string) {
		t.Helper()
		_, prepCard, applied := outboundvoice.ApplyFrozenOrDegradedMessageSendTextForChannel(
			in.Channel, prepOrig, in.Mentions, in.Text, frozen.Composed(), frozen.DegradedExplicitIntent(), frozen.FinalText(),
		)
		if applied {
			t.Fatalf("%s expected fallback applied=false", label)
		}
		if prepCard.EditableText != prepOrig.EditableText {
			t.Fatalf("%s editable text overwritten: got %q, want %q", label, prepCard.EditableText, prepOrig.EditableText)
		}
		if strings.Contains(prepCard.EditableText, "<at") || strings.Contains(prepCard.EditableText, visiblewrite.SlotOpenDelim) {
			t.Fatalf("%s editable text leaked raw <at> or slot delimiter: %q", label, prepCard.EditableText)
		}
		if !strings.Contains(prepCard.WireText, `<at user_id="ou_bob">Bob</at>`) {
			t.Fatalf("%s wire text lost structured <at> binding: %q", label, prepCard.WireText)
		}
		if strings.Contains(prepCard.EditableText, "12-18双方约定") { // i18n-ignore: synthetic regression check
			t.Fatalf("%s leaked third-person intent dump: %q", label, prepCard.EditableText)
		}
		effWarnings := frozen.EffectivePreSendWarnings(applied)
		if wantMissingRefLabel != "" {
			if len(effWarnings) != 1 {
				t.Fatalf("%s expected 1 missing-ref notice, got %#v", label, effWarnings)
			}
			gotLbl, ok := visiblewrite.DecodeMissingRefNotice(effWarnings[0])
			if !ok || gotLbl != wantMissingRefLabel || strings.Contains(effWarnings[0], "https://") || strings.Contains(effWarnings[0], "token=secret") {
				t.Fatalf("%s invalid missing-ref notice %#v (gotLbl=%q ok=%v want=%q)", label, effWarnings, gotLbl, ok, wantMissingRefLabel)
			}
		} else if len(effWarnings) != 0 {
			t.Fatalf("%s expected 0 warnings, got %#v", label, effWarnings)
		}

		// Verify localized rendering in en, zh-Hans, and ja (zero raw URLs, zero snake_case codes).
		for _, langCase := range []struct {
			lang   i18n.Lang
			phrase string
		}{
			{i18n.En, "Reference link not included in draft: " + wantMissingRefLabel},
			{i18n.ZhHans, "草稿未包含关联参考链接：" + wantMissingRefLabel},    // i18n-ignore: verifying localized zh-Hans copy
			{i18n.Ja, "下書きに参照リンクが含まれていません：" + wantMissingRefLabel}, // i18n-ignore: verifying localized ja copy
		} {
			wireReport, _, _, summary, envPrep, frozenOpts, _ := outboundvoice.BuildMessageSendCardArtifacts(
				langCase.lang, proto.OutboundVoiceGateModeAdvisory,
				in.Channel, in.Target, "Team Sync", "", false, "",
				"", "bot", defaultSender, prepOpts, protoOpts, prepCard,
				"", "ask", false, false, nil, applied, prepOrig.EditableText, false, false,
				effWarnings...,
			)
			if wireReport != nil && len(wireReport.HardBlocks) != 0 {
				t.Fatalf("%s (%s) missing-ref warning must remain non-blocking: %+v", label, langCase.lang, wireReport.HardBlocks)
			}
			if strings.Contains(summary, "missing_required_reference") || strings.Contains(summary, "__missing_ref__") {
				t.Fatalf("%s (%s) card summary leaked internal diagnostic code:\n%s", label, langCase.lang, summary)
			}
			if wantMissingRefLabel != "" {
				if !strings.Contains(summary, langCase.phrase) {
					t.Fatalf("%s (%s) card summary missing localized notice %q:\n%s", label, langCase.lang, langCase.phrase, summary)
				}
				if strings.Contains(summary, specURL) || strings.Contains(summary, "token=secret") {
					t.Fatalf("%s (%s) card summary leaked raw URL/query:\n%s", label, langCase.lang, summary)
				}
			}
			if langCase.lang != i18n.En {
				continue
			}
			if envPrep.DraftPayloadHash() == "" || len(frozenOpts) == 0 {
				t.Fatalf("%s failed to freeze card payload/options", label)
			}
			chosen, err := outboundvoice.ResolveMessageSendOptionForApproval(prepOpts, defaultSender, defaultSender, false, errors.New("invalid sender"))
			if err != nil || chosen == nil {
				t.Fatalf("%s ResolveMessageSendOptionForApproval: %v", label, err)
			}
			_, _, dispatchTarget, sendText, _, _, sendMentions, rendererVer, approvedHash, _, err := outboundvoice.ResolvePreparedMessageSendDelivery(
				false, in.Channel, in.Target, "", false, "bot", "",
				chosen, prepCard.EditableText, prepCard.EditableText,
				outboundtext.PreparedMentions(prepCard.Bindings), false, frozenOpts,
			)
			if err != nil {
				t.Fatalf("%s ResolvePreparedMessageSendDelivery: %v", label, err)
			}
			// Mock transport dispatch check verifying dispatched bytes and approved_hash == sent_hash.
			var dispatchedTarget, dispatchedWire string
			mockDispatch := func(target, body string) {
				dispatchedTarget = target
				dispatchedWire = body
			}
			mockDispatch(dispatchTarget, sendText)
			if dispatchedTarget != in.Target || dispatchedWire != prepCard.EditableText || !strings.Contains(dispatchedWire, "@Bob") || strings.Contains(dispatchedWire, "12-18双方约定") { // i18n-ignore: synthetic regression check
				t.Fatalf("%s mock transport dispatched unexpected payload: target=%q wire=%q", label, dispatchedTarget, dispatchedWire)
			}
			sentHash := outboundvoice.ComputeMessageSendOptionPayloadHash(
				in.Channel, chosen.Connector, chosen.OptionKey, dispatchTarget, chosen.ResolvedTarget,
				"", false, string(chosen.Key), string(chosen.Identity), "", dispatchedWire, sendMentions, rendererVer,
			)
			if err := outboundvoice.VerifyApprovedPayloadHash(approvedHash, sentHash); err != nil {
				t.Fatalf("%s approved_hash != sent_hash: %v", label, err)
			}
		}
	}

	makeCase := func(key, text string, refsOnly bool, refTitle string) (approvaldurable.MessageSendInput, visiblewrite.IntentPurpose, outboundcompose.OutboundIntent, outboundtext.Message) {
		intentPayload := &approvaldurable.MessageSendIntent{
			Purpose: "ask",
			Refs:    []approvaldurable.MessageSendIntentRef{{Ref: "SPEC-42", Title: refTitle, URL: specURL}},
		}
		if !refsOnly {
			intentPayload.RequestedAction = "询问Bob这周是否排得上该同步延迟指标埋点"                // i18n-ignore: synthetic fixture
			intentPayload.DisclosableFacts = []string{"12-18双方约定relay_ci同步3个延迟指标"} // i18n-ignore: synthetic fixture (URL ONLY in Refs)
		}
		raw, err := json.Marshal(approvaldurable.MessageSendInput{
			Channel:  "larkcli",
			Target:   "ou_peer_human",
			Text:     text,
			Mentions: mentions,
			Key:      key,
			Intent:   intentPayload,
		})
		if err != nil {
			t.Fatal(err)
		}
		in, purp, intent, _, prep, _, _, err := approvaldurable.DecodeAndPrepareMessageSendInput(raw)
		if err != nil {
			t.Fatalf("DecodeAndPrepareMessageSendInput: %v", err)
		}
		return in, purp, intent, prep
	}

	badModel := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		return outboundcompose.NewCompletionResponse(`{"text":"@Bob see https://evil.example.com/fake","pre_send_warnings":["LLM_REJECTED_WARNING_MUST_NOT_LEAK"]}`, false, "bad-m", 40, 20), nil
	}}
	comp := New(host, WithCompleter(badModel))

	// (b1) ComposeSync with URL ONLY in intent.Refs() (absent from facts & draft) -> preserves draft + safe localized notice.
	inNoURL, purpNoURL, intentNoURL, prepNoURL := makeCase("p0-e2e-sync", draftNoURL, false, "Sync Spec")
	aidSync := comp.BeginMessageSendIngress()
	reqSync := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-sync", "ix_e2e_sync", "scope:e2e-sync",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		false, "", outboundtext.PreparedMentions(prepNoURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aidSync), WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	frozenSync := comp.ComposeSync(context.Background(), reqSync)
	for _, w := range frozenSync.EffectivePreSendWarnings(false) {
		if strings.Contains(w, "LLM_REJECTED_WARNING_MUST_NOT_LEAK") {
			t.Fatalf("rejected LLM pre_send_warning leaked into card warnings: %#v", frozenSync.EffectivePreSendWarnings(false))
		}
	}
	verifyCardDelivery(t, "compose_sync_missing_ref", inNoURL, prepNoURL, frozenSync, "Sync Spec")

	// (b2) RunAsyncDetachedDeduplicated with bounded receive timeout -> identical stop-bleed, hash parity & localized notice.
	aidAsync := comp.BeginMessageSendIngress()
	reqAsync := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-async", "ix_e2e_async", "scope:e2e-async",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		false, "", outboundtext.PreparedMentions(prepNoURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aidAsync), WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	doneCh := make(chan FrozenPublishResult, 1)
	if _, _, err := comp.RunAsyncDetachedDeduplicated(reqAsync, nil, func(_ context.Context, res FrozenPublishResult) {
		doneCh <- res
	}); err != nil {
		t.Fatalf("RunAsyncDetachedDeduplicated: %v", err)
	}
	var frozenAsync FrozenPublishResult
	select {
	case frozenAsync = <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RunAsyncDetachedDeduplicated callback")
	}
	verifyCardDelivery(t, "async_detached_missing_ref", inNoURL, prepNoURL, frozenAsync, "Sync Spec")

	// (b3) Refs-only partial intent with NO configured model (direct baseline path) -> safe label via safeLinkLabel!
	inRefsOnly, purpRefsOnly, intentRefsOnly, prepRefsOnly := makeCase("p0-e2e-refsonly", draftNoURL, true, "")
	// Strip ID as well so safeLinkLabel ("docs.example.com/…/42") path is verified end-to-end.
	intentRefsOnlyNoID := outboundcompose.NewOutboundIntent(
		intentRefsOnly.Recipient(), intentRefsOnly.Purpose(),
		outboundcompose.WithIntentRefs([]outboundcompose.IntentRef{outboundcompose.NewIntentRef("", "", specURL, "")}),
	)
	compNoModel := New(host)
	aidNoModel := compNoModel.BeginMessageSendIngress()
	reqNoModel := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-nomodel", "ix_e2e_nomodel", "scope:e2e-nomodel",
		inRefsOnly.Channel, inRefsOnly.Target, "", "Peer Human", prepRefsOnly.EditableText, inRefsOnly.SingleAsk, purpRefsOnly,
		false, "", outboundtext.PreparedMentions(prepRefsOnly.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aidNoModel), WithAsyncIdentity("bot"), WithAsyncIntent(intentRefsOnlyNoID),
	)
	verifyCardDelivery(t, "refs_only_no_model_direct_baseline", inRefsOnly, prepRefsOnly, compNoModel.ComposeSync(context.Background(), reqNoModel), "docs.example.com/…/42")

	// (b4) Saturated async queue publishing direct baseline -> still surfaces missing-ref notice in enforce mode!
	compSat := New(host, WithCompleter(badModel))
	for range cap(compSat.asyncSem) {
		compSat.asyncSem <- struct{}{}
	}
	defer func() {
		for range cap(compSat.asyncSem) {
			<-compSat.asyncSem
		}
	}()
	satCh := make(chan FrozenPublishResult, 1)
	reqSat := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-sat", "ix_e2e_sat", "scope:e2e-sat",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		false, "", outboundtext.PreparedMentions(prepNoURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	compSat.RunAsyncDetached(reqSat, func(_ context.Context, res FrozenPublishResult) { satCh <- res })
	var frozenSat FrozenPublishResult
	select {
	case frozenSat = <-satCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for saturated async fallback")
	}
	verifyCardDelivery(t, "saturated_async_queue_baseline", inNoURL, prepNoURL, frozenSat, "Sync Spec")

	// (b5) Adopted rewrite rejected at final ApplyComposedMessageSendText (applied=false when
	//      post-guard detects dropped @Bob mention) -> suppresses discarded LLM warning and
	//      surfaces deterministic baseline missing-ref warning!
	adoptedDropMentionModel := &funcCompleter{fn: func(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
		b, _ := json.Marshal(map[string]any{
			"text":              "本周能排上那 3 个延迟指标埋点吗？ " + specURL, // i18n-ignore: synthetic post-guard rejection fixture (drops @Bob)
			"pre_send_warnings": []string{"DISCARDED_LLM_WARNING_ON_POST_GUARD_REJECT"},
		})
		return outboundcompose.NewCompletionResponse(string(b), false, "drop-m", 40, 20), nil
	}}
	compPostGuard := New(host, WithCompleter(adoptedDropMentionModel))
	aidPostGuard := compPostGuard.BeginMessageSendIngress()
	reqPostGuard := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-postguard", "ix_e2e_postguard", "scope:e2e-postguard",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aidPostGuard), WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	frozenPostGuard := compPostGuard.ComposeSync(context.Background(), reqPostGuard)
	if !frozenPostGuard.Composed() {
		t.Fatalf("expected adopted rewrite before post-guard check, got %+v", frozenPostGuard)
	}
	for _, w := range frozenPostGuard.EffectivePreSendWarnings(false) {
		if strings.Contains(w, "DISCARDED_LLM_WARNING_ON_POST_GUARD_REJECT") {
			t.Fatalf("post-guard-rejected LLM warning leaked: %#v", frozenPostGuard.EffectivePreSendWarnings(false))
		}
	}
	verifyCardDelivery(t, "post_guard_rejected_rewrite", inNoURL, prepNoURL, frozenPostGuard, "Sync Spec")

	// (c) Symmetric case: caller draft ALREADY contains specURL -> 0 missing-ref warnings; shadow mode -> 0 warnings!
	inWithURL, purpWithURL, intentWithURL, prepWithURL := makeCase("p0-e2e-hasurl", draftWithURL, false, "Sync Spec")
	aidHasURL := comp.BeginMessageSendIngress()
	reqHasURL := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-hasurl", "ix_e2e_hasurl", "scope:e2e-hasurl",
		inWithURL.Channel, inWithURL.Target, "", "Peer Human", prepWithURL.EditableText, inWithURL.SingleAsk, purpWithURL,
		false, "", outboundtext.PreparedMentions(prepWithURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncEventID(aidHasURL), WithAsyncIdentity("bot"), WithAsyncIntent(intentWithURL),
	)
	verifyCardDelivery(t, "compose_sync_with_url", inWithURL, prepWithURL, comp.ComposeSync(context.Background(), reqHasURL), "")

	// Shadow mode NEVER emits missing-ref warnings onto cards.
	hostShadow := newStubHost(t)
	hostShadow.mode = outboundcompose.ModeShadow
	compShadow := New(hostShadow, WithCompleter(badModel))
	aidShadow := compShadow.BeginMessageSendIngress()
	reqShadow := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-shadow", "ix_e2e_shadow", "scope:e2e-shadow",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		false, "", outboundtext.PreparedMentions(prepNoURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeShadow,
		WithAsyncEventID(aidShadow), WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	frozenShadow := compShadow.ComposeSync(context.Background(), reqShadow)
	if ws := frozenShadow.EffectivePreSendWarnings(false); len(ws) != 0 {
		t.Fatalf("shadow mode must never emit card warnings: %#v", ws)
	}

	// (d) Channel & sanitized-empty alignment between freezeCoreResult and ApplyFrozenOrDegradedMessageSendTextForChannel:
	//     - Non-IM (email, web_publish) with non-empty caller draft + explicit intent + unavailable model -> structured fallback applied;
	//     - Malformed <at>-only IM draft + explicit intent -> structured fallback applied.
	for _, ch := range []string{"email", "web_publish"} {
		prepNonIM, err := outboundtext.Prepare("Short working note draft", nil)
		if err != nil {
			t.Fatal(err)
		}
		reqNonIM := BuildMessageSendAsyncRequest(
			"m1", "s1", "outbound:e2e-"+ch, "ix_e2e_"+ch, "scope:e2e-"+ch,
			ch, "peer@example.com", "", "Status Update", prepNonIM.EditableText, "", purpNoURL,
			false, "", nil, "", false, string(defaultSender),
			visiblewrite.OriginMain, outboundcompose.ModeEnforce,
			WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
		)
		frozenNonIM := compNoModel.ComposeSync(context.Background(), reqNonIM)
		if !frozenNonIM.DegradedExplicitIntent() {
			t.Fatalf("%s expected DegradedExplicitIntent=true", ch)
		}
		wireNonIM, outNonIM, appliedNonIM := outboundvoice.ApplyFrozenOrDegradedMessageSendTextForChannel(
			ch, prepNonIM, nil, prepNonIM.WireText, frozenNonIM.Composed(), frozenNonIM.DegradedExplicitIntent(), frozenNonIM.FinalText(),
		)
		if appliedNonIM || !strings.Contains(wireNonIM, "12-18双方约定") || !strings.Contains(outNonIM.EditableText, specURL) { // i18n-ignore: synthetic non-IM fallback check
			t.Fatalf("%s must apply structured fallback: applied=%v wire=%q", ch, appliedNonIM, wireNonIM)
		}
	}
	malformedIM := outboundtext.Message{EditableText: `<at user_id="ou_evil">Evil</at>`, WireText: `<at user_id="ou_evil">Evil</at>`}
	reqMalformed := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-malformed", "ix_e2e_malformed", "scope:e2e-malformed",
		"larkcli", "ou_peer_human", "", "Peer Human", malformedIM.EditableText, "", purpNoURL,
		false, "", nil, "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	frozenMalformed := compNoModel.ComposeSync(context.Background(), reqMalformed)
	if !frozenMalformed.DegradedExplicitIntent() {
		t.Fatal("sanitized-empty <at>-only IM draft expected DegradedExplicitIntent=true")
	}
	wireMal, outMal, appliedMal := outboundvoice.ApplyFrozenOrDegradedMessageSendTextForChannel(
		"larkcli", malformedIM, nil, malformedIM.WireText, frozenMalformed.Composed(), frozenMalformed.DegradedExplicitIntent(), frozenMalformed.FinalText(),
	)
	if appliedMal || !strings.Contains(wireMal, "12-18双方约定") || !strings.Contains(outMal.EditableText, specURL) { // i18n-ignore: synthetic fallback check
		t.Fatalf("sanitized-empty <at>-only IM draft must apply structured fallback: applied=%v wire=%q", appliedMal, wireMal)
	}

	// (e) Recoverable async reservation failure helper FallbackMissingRefWarnings:
	//     returns localized-encodable missing-ref warnings in ModeEnforce when draft omits ref URL,
	//     and nil in ModeShadow, ModeOff, verbatim requests, or when draft already contains ref URL.
	if ws := comp.FallbackMissingRefWarnings(reqSync); len(ws) != 1 {
		t.Fatalf("FallbackMissingRefWarnings(ModeEnforce, missing URL) = %#v, want 1 notice", ws)
	} else if lbl, ok := visiblewrite.DecodeMissingRefNotice(ws[0]); !ok || lbl != "Sync Spec" {
		t.Fatalf("FallbackMissingRefWarnings decoded (%q, %v), want (Sync Spec, true)", lbl, ok)
	}
	if ws := comp.FallbackMissingRefWarnings(reqHasURL); len(ws) != 0 {
		t.Fatalf("FallbackMissingRefWarnings(ModeEnforce, URL present) = %#v, want nil", ws)
	}
	if ws := compShadow.FallbackMissingRefWarnings(reqShadow); len(ws) != 0 {
		t.Fatalf("FallbackMissingRefWarnings(ModeShadow) = %#v, want nil", ws)
	}
	reqOff := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-off", "ix_e2e_off", "scope:e2e-off",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		false, "", outboundtext.PreparedMentions(prepNoURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeOff,
		WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	if ws := comp.FallbackMissingRefWarnings(reqOff); len(ws) != 0 {
		t.Fatalf("FallbackMissingRefWarnings(ModeOff) = %#v, want nil", ws)
	}
	reqVerbatim := BuildMessageSendAsyncRequest(
		"m1", "s1", "outbound:e2e-verb", "ix_e2e_verb", "scope:e2e-verb",
		inNoURL.Channel, inNoURL.Target, "", "Peer Human", prepNoURL.EditableText, inNoURL.SingleAsk, purpNoURL,
		true, "", outboundtext.PreparedMentions(prepNoURL.Bindings), "", false, string(defaultSender),
		visiblewrite.OriginMain, outboundcompose.ModeEnforce,
		WithAsyncIdentity("bot"), WithAsyncIntent(intentNoURL),
	)
	if ws := comp.FallbackMissingRefWarnings(reqVerbatim); len(ws) != 0 {
		t.Fatalf("FallbackMissingRefWarnings(verbatim) = %#v, want nil", ws)
	}
}
