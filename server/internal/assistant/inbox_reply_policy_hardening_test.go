//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func replyPolicyTestConfig() *assistantwire.InboxReplyPolicyConfig {
	return &assistantwire.InboxReplyPolicyConfig{
		Enabled: true, Revision: "test-v1", Sources: []string{"lark"},
		Categories: map[string]string{
			"personal_transaction": "owner_only", "security_compliance": "owner_only",
			"approval_permission": "owner_only", "decision_delegation": "owner_only",
			"technical_qa": "bot", "research": "bot", "alert_triage": "bot", "ppe_deploy": "bot", "mr_precheck": "bot",
			"no_reply": "no_reply", "ordinary_coordination": "owner_draft", "logistical_followup": "owner_draft",
			"acknowledgement": "owner_draft", "other_owner_reply": "owner_draft", "unknown": "owner_only",
		},
	}
}

func TestInboxReplyPolicyClassifiesTwinFirstFYIBeforeQueue(t *testing.T) {
	h := agentHub(t)
	h.in.model = fakeModel(t, `{"category":"no_reply"}`)
	h.setConfig(func(c *assistantwire.InboxConfig) {
		c.Agent.Enabled = true
		c.ReplyPolicy = replyPolicyTestConfig()
	})
	it := actionItem("lark:queued:twin-first-fyi", time.Now())
	it.Source, it.Tier, it.TriagedAt = "lark", TierFYI, it.Last
	it.Lark = &InboxLark{FeedID: "synthetic-fyi-chat", IsGroup: true}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	setPolicyFor(t, h, InboxPolicy{Source: "lark", Tag: "chat", Value: "synthetic-fyi-chat", Twin: TwinFirst})
	h.Service.handPass(context.Background())
	if replyPolicyTestCategory(it) != "no_reply" || replyPolicyTestRoute(it) != "no_reply" || replyPolicyTestContentVersion(it) != record.ReplyPolicyContentVersion(it) {
		t.Fatalf("TwinFirst FYI remained unclassifiable: %+v", it)
	}
	h.Service.inbox.escalate(time.Now().Add(-time.Hour), time.Now())
	before := len(conversationStarts(h.f))
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	checkReplyPolicyReleased(t, it, h.Service.inbox.UserLang())
	if got := len(conversationStarts(h.f)); got != before {
		t.Fatalf("classified TwinFirst FYI started %d conversations", got-before)
	}
}

func TestInboxReplySuggestionSendGate(t *testing.T) {
	newDraft := func(t *testing.T) (*inboxHub, *extensionLark, *InboxItem) {
		h, lark, it := handledHub(t)
		h.in.model = fakeModel(t, `{"category":"ordinary_coordination"}`)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
		{
			replyPolicyTestSetCategory(it, "ordinary_coordination")
			replyPolicyTestSetRoute(it, "owner_draft")
			replyPolicyTestSetContentVersion(it, record.ReplyPolicyContentVersion(it))
			replyPolicyTestSetPolicyRevision(it, "test-v1")
		}
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"The original synthetic reply"}`); err != nil {
			t.Fatal(err)
		}
		return h, lark, it
	}
	t.Run("ordinary draft stores proposal actual and category", func(t *testing.T) {
		h, lark, it := newDraft(t)
		edited := "The owner-edited synthetic reply"
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm, Text: &edited}, true); err != nil {
			t.Fatal(err)
		}
		if len(lark.got) != 1 || lark.got[0].Text != edited {
			t.Fatalf("confirmed sender calls = %+v", lark.got)
		}
		a := record.SuggestionAttempt(it, 1)
		if a == nil || a.Status != suggestionSent || a.Text != edited || a.Proposal == nil || a.Proposal.Text != "The original synthetic reply" || replyPolicyTestCategory(a.Proposal) != "ordinary_coordination" || replyPolicyTestRoute(a.Proposal) != "owner_draft" || replyPolicyTestPolicyRevision(a.Proposal) != "test-v1" {
			t.Fatalf("attempt snapshot = %+v", a)
		}
	})
	for _, tc := range []struct {
		name   string
		mutate func(*InboxItem)
	}{
		{"legacy draft has no category", func(it *InboxItem) {
			{
				replyPolicyTestSetCategory(it, "")
				replyPolicyTestSetRoute(it, "")
				replyPolicyTestSetContentVersion(it, "")
				replyPolicyTestSetPolicyRevision(it, "")
			}
			{
				replyPolicyTestSetCategory(it.Suggestion, "")
				replyPolicyTestSetRoute(it.Suggestion, "")
				replyPolicyTestSetContentVersion(it.Suggestion, "")
				replyPolicyTestSetPolicyRevision(it.Suggestion, "")
			}
		}},
		{"policy revision changed", func(it *InboxItem) {
			{
				replyPolicyTestSetPolicyRevision(it, "test-v2")
			}
		}},
		{"content changed", func(it *InboxItem) { it.Last = "newer-content" }},
		{"route is no longer owner draft", func(it *InboxItem) {
			{
				replyPolicyTestSetCategory(it, "technical_qa")
				replyPolicyTestSetRoute(it, "bot")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, it := newDraft(t)
			tc.mutate(it)
			if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
				t.Fatal("stale or forbidden reply was confirmed")
			}
			if len(lark.got) != 0 {
				t.Fatalf("refused confirmation called sender: %+v", lark.got)
			}
		})
	}
	t.Run("policy changes while the reservation is saved", func(t *testing.T) {
		h, lark, it := newDraft(t)
		st := recoveryBeforeWrite(h.st, func() {
			h.Service.inbox.Hold()
			defer h.Service.inbox.Release()
			{
				replyPolicyTestSetCategory(it, "approval_permission")
				replyPolicyTestSetRoute(it, "owner_only")
			}
		})
		h.Service.setStore(func() Store { return st })
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
			t.Fatal("reply was confirmed after its policy became forbidden during persistence")
		}
		if len(lark.got) != 0 {
			t.Fatalf("pre-send recheck missed the policy change and called sender: %+v", lark.got)
		}
	})
	t.Run("policy revision changes while the reservation is saved", func(t *testing.T) {
		h, lark, it := newDraft(t)
		st := recoveryBeforeWrite(h.st, func() {
			// Deliberately keep the manager's five-second cache alive. Only the fresh outbound read may observe this.
			h.in.mu.Lock()
			cfg := replyPolicyTestConfig()
			cfg.Revision = "test-v2"
			h.in.cfg.ReplyPolicy = cfg
			h.in.mu.Unlock()
		})
		h.Service.setStore(func() Store { return st })
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
			t.Fatal("reply was confirmed against a superseded policy revision during persistence")
		}
		if len(lark.got) != 0 {
			t.Fatalf("pre-send recheck missed the revision change and called sender: %+v", lark.got)
		}
	})
	t.Run("fresh configuration failure is known not sent", func(t *testing.T) {
		h, lark, it := newDraft(t)
		st := recoveryBeforeWrite(h.st, func() {
			h.in.mu.Lock()
			h.in.configErr = errors.New("synthetic configuration outage")
			h.in.mu.Unlock()
		})
		h.Service.setStore(func() Store { return st })
		_, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true)
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeInboxSendFailed {
			t.Fatalf("fresh configuration failure error = %v", err)
		}
		if len(lark.got) != 0 {
			t.Fatalf("configuration outage called sender: %+v", lark.got)
		}
		a := record.SuggestionAttempt(it, 1)
		if a == nil || a.Status != suggestionFailed || !a.Retryable || a.Code != assistantwire.CodeInboxSendFailed {
			t.Fatalf("known-none configuration failure was not retryable: %+v", a)
		}
	})
	t.Run("empty or null configuration is not authorization", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  json.RawMessage
		}{
			{name: "empty", raw: json.RawMessage{}},
			{name: "null", raw: json.RawMessage("null")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, lark, it := newDraft(t)
				st := recoveryBeforeWrite(h.st, func() {
					h.in.mu.Lock()
					h.in.configRaw = tc.raw
					h.in.mu.Unlock()
				})
				h.Service.setStore(func() Store { return st })
				_, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true)
				var rpcErr *rpc.Error
				if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeInboxSendFailed {
					t.Fatalf("absent configuration error = %v", err)
				}
				if len(lark.got) != 0 {
					t.Fatalf("absent configuration called sender: %+v", lark.got)
				}
			})
		}
	})
	t.Run("inert disabled configuration changes preserve legacy sends", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			before assistantwire.InboxConfig
			after  assistantwire.InboxConfig
		}{
			{name: "nil to disabled", after: assistantwire.InboxConfig{ReplyPolicy: &assistantwire.InboxReplyPolicyConfig{Enabled: false}}},
			{name: "disabled revision", before: assistantwire.InboxConfig{ReplyPolicy: &assistantwire.InboxReplyPolicyConfig{Revision: "unused-v1"}},
				after: assistantwire.InboxConfig{ReplyPolicy: &assistantwire.InboxReplyPolicyConfig{Revision: "unused-v2"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, lark, it := handledHub(t)
				if _, err := suggestTool(t, h, `{"kind":"reply","text":"Legacy synthetic reply"}`); err != nil {
					t.Fatal(err)
				}
				st := recoveryBeforeWrite(h.st, func() {
					h.in.mu.Lock()
					h.in.configQueue = []assistantwire.InboxConfig{tc.before, tc.after}
					h.in.mu.Unlock()
				})
				h.Service.setStore(func() Store { return st })
				if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err != nil {
					t.Fatalf("inert disabled configuration rejected a legacy send: %v", err)
				}
				if len(lark.got) != 1 {
					t.Fatalf("legacy sender calls = %+v", lark.got)
				}
			})
		}
	})
	t.Run("policy changes between the two final fresh reads", func(t *testing.T) {
		h, lark, it := newDraft(t)
		st := recoveryBeforeWrite(h.st, func() {
			oldCfg := assistantwire.InboxConfig{ReplyPolicy: replyPolicyTestConfig()}
			newCfg := assistantwire.InboxConfig{ReplyPolicy: replyPolicyTestConfig()}
			newCfg.ReplyPolicy.Revision = "test-v2"
			h.in.mu.Lock()
			h.in.configQueue = []assistantwire.InboxConfig{oldCfg, newCfg}
			h.in.mu.Unlock()
		})
		h.Service.setStore(func() Store { return st })
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
			t.Fatal("reply used the pre-veto policy after the final fresh read changed")
		}
		if len(lark.got) != 0 {
			t.Fatalf("second fresh-read race called sender: %+v", lark.got)
		}
	})
	t.Run("a stale edit veto does not reject a newly legacy send", func(t *testing.T) {
		h, lark, it := newDraft(t)
		h.in.mu.Lock()
		h.in.cfg.ReplyPolicy = &assistantwire.InboxReplyPolicyConfig{}
		h.in.mu.Unlock()
		h.in.model = fakeModel(t, `{"category":"approval_permission"}`)
		edited := "I approve the synthetic legacy request"
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm, Text: &edited}, true); err != nil {
			t.Fatalf("stale cached veto rejected a newly disabled policy: %v", err)
		}
		if len(lark.got) != 1 {
			t.Fatalf("newly legacy sender calls = %+v", lark.got)
		}
	})
	t.Run("policy snapshots do not change uncertain send identity", func(t *testing.T) {
		h, lark, it := newDraft(t)
		g := record.CurrentSuggestion(it)
		old := record.CopySuggestion(g)
		{
			replyPolicyTestSetCategory(old, "acknowledgement")
			replyPolicyTestSetRoute(old, "owner_draft")
			replyPolicyTestSetPolicyRevision(old, "test-v0")
			replyPolicyTestSetReviewed(old, true)
		}
		{
			replyPolicyTestSetContentVersion(old, "synthetic-previous-content-version")
		}
		proof := &InboxSuggestionAttempt{Version: 0, Status: suggestionUnknown, Text: g.Text, ClientID: namedClientID("same synthetic send"),
			Proposal: old, Target: record.SuggestionReplyTarget(it)}
		it.KeepSuggestionAttempt(proof)
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); err == nil {
			t.Error("an uncertain equivalent reply was allowed to send again")
		}
		if len(lark.got) != 0 {
			t.Fatalf("policy snapshot change defeated send-once protection: %+v", lark.got)
		}
		a := record.SuggestionAttempt(it, 1)
		if a == nil || a.ClientID != proof.ClientID || a.Status != suggestionUnknown {
			t.Fatalf("uncertain receipt was not inherited: %+v", a)
		}
	})
	t.Run("owner edit is classified with its original conversation", func(t *testing.T) {
		h, lark, it := newDraft(t)
		it.Context = "Synthetic scheduling context with a conditional request for access: ORIGINAL-AUTHORITY-MARKER"
		model, calls := captureModel(t, `{"category":"approval_permission"}`)
		h.in.model = model
		edited := "Yes, go ahead: EDIT-ASSENT-MARKER"
		_, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm, Text: &edited}, true)
		if !replyPolicyDenied(err) {
			t.Fatalf("contextual owner edit error = %v", err)
		}
		call := onlyCall(t, calls())
		if !strings.Contains(call.User, "ORIGINAL-AUTHORITY-MARKER") || !strings.Contains(call.User, "EDIT-ASSENT-MARKER") {
			t.Fatalf("edit veto lost its context or replacement text: %q", call.User)
		}
		if len(lark.got) != 0 {
			t.Fatalf("contextual approval edit called sender: %+v", lark.got)
		}
	})
	t.Run("owner edit introduces approval", func(t *testing.T) {
		h, lark, it := newDraft(t)
		h.in.model = fakeModel(t, `{"category":"approval_permission"}`)
		edited := "I approve access and authorize the synthetic request"
		_, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm, Text: &edited}, true)
		if err == nil || !replyPolicyDenied(err) {
			t.Fatalf("edited approval confirmation error = %v", err)
		}
		if len(lark.got) != 0 {
			t.Fatalf("edited approval called sender: %+v", lark.got)
		}
	})
}

func TestInboxReplyPolicyOnDemandDraftGate(t *testing.T) {
	t.Run("nil policy keeps the draft transient", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.in.model = fakeModel(t, "Legacy transient on-demand draft")
		if _, err := h.Service.draftReply(t.Context(), it.ID, ""); err != nil {
			t.Fatalf("legacy on-demand draft failed: %v", err)
		}
		if record.CurrentSuggestion(it) != nil || record.MirroredLegacyReply(it) != nil {
			t.Fatalf("nil-policy on-demand draft changed legacy state: %+v", record.CurrentSuggestion(it))
		}
	})
	t.Run("owner-only draft is refused before the model", func(t *testing.T) {
		h, lark, it := handledHub(t)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
		replyPolicyTestClassify(it, "approval_permission", "owner_only", "test-v1")
		model, calls := captureModel(t, "Synthetic owner-voice approval")
		h.in.model = model
		// Upstream's /draft contract reports a policy veto as a coded 422 rather than the legacy bare 403.
		// Keep the pre-model denial assertion and pin the complete coded response instead of accepting either status.
		code, out := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/draft", `{}`)
		if code != http.StatusUnprocessableEntity || out["code"] != assistantwire.CodeInboxReplyPolicyBlocked {
			t.Fatalf("owner-only on-demand draft response = %d %+v, want coded %d", code, out, http.StatusUnprocessableEntity)
		}
		if got := len(calls()); got != 0 {
			t.Fatalf("owner-only on-demand draft made %d model calls", got)
		}
		if record.CurrentSuggestion(it) != nil || record.MirroredLegacyReply(it) != nil {
			t.Fatalf("owner-only on-demand draft left a sendable suggestion: %+v", record.CurrentSuggestion(it))
		}
		if len(lark.got) != 0 {
			t.Fatalf("owner-only on-demand draft called sender: %+v", lark.got)
		}
	})
	t.Run("policy revision changes while the model runs", func(t *testing.T) {
		h, lark, it := handledHub(t)
		replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
		model, calls := captureModel(t, "Synthetic draft from the revoked policy revision")
		h.in.model = fakeModel(t, `{"category":"ordinary_coordination"}`)
		h.in.models[purposeDraft] = model
		next := replyPolicyTestConfig()
		next.Revision = "test-v2"
		h.in.mu.Lock()
		h.in.configQueue = []assistantwire.InboxConfig{{ReplyPolicy: replyPolicyTestConfig()}, {ReplyPolicy: next}}
		h.in.mu.Unlock()
		if _, err := h.Service.draftReply(t.Context(), it.ID, ""); !replyPolicyDenied(err) {
			t.Fatalf("draft from the old policy revision error = %v", err)
		}
		if got := len(calls()); got != 1 {
			t.Fatalf("revision-race draft made %d model calls, want 1", got)
		}
		if record.CurrentSuggestion(it) != nil || record.MirroredLegacyReply(it) != nil {
			t.Fatalf("revoked policy revision published a sendable draft: %+v", record.CurrentSuggestion(it))
		}
		if len(lark.got) != 0 {
			t.Fatalf("revoked policy revision called sender: %+v", lark.got)
		}
	})
	t.Run("another device publishes while the model runs", func(t *testing.T) {
		h, lark, it := handledHub(t)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
		replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
		var changed atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if changed.CompareAndSwap(false, true) {
				h.Service.inbox.Hold()
				now := time.Now().UTC()
				g := &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Newer draft from another device", At: now, SourceOf: record.SuggestionReplyTarget(it)}
				record.SnapshotReplyPolicy(g, it, replyPolicyTestConfig())
				it.SuggestSeq, it.Suggestion = 1, g
				it.SetHandling(HandlingDone, "", now)
				h.Service.inbox.Release()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "Stale on-demand draft"}}})
		}))
		t.Cleanup(srv.Close)
		h.in.model = fakeModel(t, `{"category":"ordinary_coordination"}`)
		h.in.models[purposeDraft] = modelAt(t, srv.URL)
		if _, err := h.Service.draftReply(t.Context(), it.ID, ""); !errors.Is(err, record.ErrSuggestionStale) {
			t.Fatalf("on-demand draft replaced a newer device draft: %v", err)
		}
		if !changed.Load() {
			t.Fatal("test model did not publish the other device's draft")
		}
		if g := record.CurrentSuggestion(it); g == nil || g.Text != "Newer draft from another device" || g.Version != 1 {
			t.Fatalf("on-demand draft overwrote the newer device state: %+v", g)
		}
		if len(lark.got) != 0 {
			t.Fatalf("concurrent on-demand draft called sender: %+v", lark.got)
		}
	})
	for _, tc := range []struct {
		name     string
		fromCard bool
	}{
		{name: "direct reply"},
		{name: "workbench card reply", fromCard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, it := handledHub(t)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
			replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
			replyPolicyOrdinaryDraftModel(t, h, "Synthetic on-demand coordination draft")
			text, err := h.Service.draftReply(t.Context(), it.ID, "")
			if err != nil {
				t.Fatalf("ordinary on-demand draft failed: %v", err)
			}
			g := record.MirroredLegacyReply(it)
			if g == nil || g.Text != text || record.CompileReplyPolicy(replyPolicyTestConfig()).AllowsOwnerDraft(it.ReplyPolicy, record.ReplyPolicyContentVersion(it)) != nil {
				t.Fatalf("on-demand draft has no current policy-bound mirror: agent=%+v suggestion=%+v", it.Agent, record.CurrentSuggestion(it))
			}
			h.in.model = fakeModel(t, `{"category":"approval_permission"}`)
			edited := "I approve the synthetic on-demand permission request"
			if tc.fromCard {
				_, err = h.Service.replyInboxFromVersion(t.Context(), it.ID, edited, "feishu-workbench-synthetic-send", true, 1)
			} else {
				_, err = h.Service.replyInboxChecked(t.Context(), it.ID, edited, "", false, nil, nil)
			}
			if !replyPolicyDenied(err) {
				t.Fatalf("edited on-demand draft error = %v", err)
			}
			if len(lark.got) != 0 {
				t.Fatalf("edited on-demand draft reached sender through the direct-owner path: %+v", lark.got)
			}
		})
	}
	t.Run("unmodified on-demand draft sends through its mirror", func(t *testing.T) {
		h, lark, it := handledHub(t)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
		replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
		replyPolicyOrdinaryDraftModel(t, h, "Synthetic confirmed on-demand draft")
		text, err := h.Service.draftReply(t.Context(), it.ID, "")
		if err != nil {
			t.Fatalf("ordinary on-demand draft failed: %v", err)
		}
		if record.MirroredLegacyReply(it) == nil {
			t.Fatal("on-demand draft did not use the old-client mirror")
		}
		if _, err := h.Service.replyInboxChecked(t.Context(), it.ID, text, "", false, nil, nil); err != nil {
			t.Fatalf("confirmed on-demand draft failed: %v", err)
		}
		if len(lark.got) != 1 || lark.got[0].Text != text {
			t.Fatalf("confirmed on-demand sender calls = %+v", lark.got)
		}
	})
}

func TestInboxReplyPolicyWorkbenchDraftRejectedBeforeSend(t *testing.T) {
	needsLarkLayer(t) // the integrated Workbench renderer and actions are the lark module's
	h, lark, it := handledHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
	if _, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Workbench draft rejected before its send"}`); err != nil {
		t.Fatal(err)
	}
	text := record.CurrentSuggestion(it).Text
	if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestReject}, true); err != nil {
		t.Fatal(err)
	}
	if record.MirroredLegacyReply(it) != nil {
		t.Fatal("test rejection left a mirror")
	}
	if _, err := h.Service.replyInboxFrom(t.Context(), it.ID, text, "feishu-workbench-synthetic-after-reject", true); !errors.Is(err, record.ErrSuggestionStale) {
		t.Fatalf("retained workbench text sent after its suggestion was rejected: %v", err)
	}
	if len(lark.got) != 0 {
		t.Fatalf("rejected workbench draft reached sender before its send began: %+v", lark.got)
	}
}

func TestInboxReplyPolicyMirroredSendChecksRecipientBinding(t *testing.T) {
	for _, fromCard := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "workbench"}[fromCard], func(t *testing.T) {
			h, lark, it := handledHub(t)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
			replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
			if _, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Draft bound to the original recipient"}`); err != nil {
				t.Fatal(err)
			}
			text := record.CurrentSuggestion(it).Text
			h.Service.inbox.Hold()
			it.Lark.ReplyTo = "synthetic-changed-recipient"
			h.Service.inbox.Release()
			var err error
			if fromCard {
				_, err = h.Service.replyInboxFromVersion(t.Context(), it.ID, text, "feishu-workbench-synthetic-target-card", true, 1)
			} else {
				_, err = h.Service.replyInboxChecked(t.Context(), it.ID, text, "synthetic-target-direct", false, nil, nil)
			}
			if !errors.Is(err, record.ErrReplyTargetChanged) {
				t.Fatalf("changed recipient should report a reply target conflict: %v", err)
			}
			if len(lark.got) != 0 {
				t.Fatalf("changed recipient received the approved text: %+v", lark.got)
			}
		})
	}
}

func TestInboxReplyPolicyInstructedDraftClassifiesGeneratedText(t *testing.T) {
	for _, tc := range []struct {
		name     string
		category string
		denied   bool
	}{
		{name: "restricted instruction", category: "approval_permission", denied: true},
		{name: "ordinary instruction", category: "ordinary_coordination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, it := handledHub(t)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
			it.Context = "Synthetic original conversation marker"
			replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
			generated := "Synthetic generated draft marker"
			instruction := "Synthetic owner instruction marker"
			var modelCalls []capturedCall
			classifierCalls := 0
			classifierSystem := replyPolicyTestClassifierSystem(h, replyPolicyTestConfig())
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in struct {
					System   string `json:"system"`
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				_ = json.NewDecoder(r.Body).Decode(&in)
				call := capturedCall{System: in.System}
				if len(in.Messages) > 0 {
					call.User = in.Messages[0].Content
				}
				h.in.mu.Lock()
				modelCalls = append(modelCalls, call)
				reply := generated
				if in.System == classifierSystem {
					classifierCalls++
					reply = `{"category":"ordinary_coordination"}`
					if classifierCalls > 1 {
						reply = `{"category":"` + tc.category + `"}`
					}
				}
				h.in.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}})
			}))
			t.Cleanup(srv.Close)
			h.in.model = modelAt(t, srv.URL)
			text, err := h.Service.draftReply(t.Context(), it.ID, instruction)
			if tc.denied {
				if !replyPolicyDenied(err) || text != "" {
					t.Fatalf("restricted instructed draft was published: text=%q err=%v", text, err)
				}
				if record.CurrentSuggestion(it) != nil || record.MirroredLegacyReply(it) != nil {
					t.Fatalf("restricted instructed draft left a sendable mirror: %+v", record.CurrentSuggestion(it))
				}
			} else {
				if err != nil || record.MirroredLegacyReply(it) == nil {
					t.Fatalf("ordinary instructed draft was not published safely: text=%q err=%v", text, err)
				}
			}
			h.in.mu.Lock()
			calls := append([]capturedCall(nil), modelCalls...)
			h.in.mu.Unlock()
			if len(calls) != 3 {
				t.Fatalf("instructed draft made %d model calls, want generation plus generated-text classification", len(calls))
			}
			if calls[0].System != classifierSystem || calls[2].System != classifierSystem {
				t.Fatalf("draft did not use initial and generated-text reply-policy classification: %+v", calls)
			}
			for _, marker := range []string{generated, instruction, "Synthetic original conversation marker"} {
				if !strings.Contains(calls[2].User, marker) {
					t.Fatalf("classifier input lacks %q: %+v", marker, calls[2])
				}
			}
			if len(lark.got) != 0 {
				t.Fatalf("instructed draft unexpectedly called sender: %+v", lark.got)
			}
		})
	}
}

// replyPolicyDraftFail is st whose row writes run before, then fail.
func replyPolicyDraftFail(st *inboxMemStore, before func()) *inboxOver {
	return &inboxOver{inboxMemStore: st, putInboxItem: func(ctx context.Context, id string, data []byte, updated time.Time, done *time.Time) error {
		before()
		return errors.New("controlled on-demand draft write failure")
	}}
}

func TestInboxReplyPolicyDraftFailedWriteWithoutRollbackDoesNotReturnText(t *testing.T) {
	h, _, it := handledHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
	replyPolicyOrdinaryDraftModel(t, h, "Draft whose only publication write fails")
	st := replyPolicyDraftFail(h.st, func() {
		// A concurrent same-valued update advances the mutation stamp without changing the stored item. It prevents
		// rollback while the mirror and full-state freshness checks still match, so only the failed-write result
		// proves that this exact suggestion was not persisted.
		h.Service.inbox.Hold()
		h.Service.inbox.Touched(it.ID)
		h.Service.inbox.Release()
	})
	h.Service.setStore(func() Store { return st })
	text, err := h.Service.draftReply(t.Context(), it.ID, "")
	if err == nil || text != "" {
		t.Fatalf("unpersisted intact mirror returned a successful draft: text=%q err=%v", text, err)
	}
	if !errors.Is(err, errInboxNotPersisted) {
		t.Fatalf("unpersisted intact mirror returned the wrong persistence error: %v", err)
	}
}

// replyPolicyDraftReplacement is st whose row writes run before first.
func replyPolicyDraftReplacement(st *inboxMemStore, before func()) *inboxOver {
	return &inboxOver{inboxMemStore: st, putInboxItem: func(ctx context.Context, id string, data []byte, updated time.Time, done *time.Time) error {
		before()
		return st.PutInboxItem(ctx, id, data, updated, done)
	}}
}

func TestInboxReplyPolicyDraftDoesNotReturnReplacedText(t *testing.T) {
	h, _, it := handledHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
	replyPolicyOrdinaryDraftModel(t, h, "Draft replaced just after its successful write")
	st := replyPolicyDraftReplacement(h.st, func() {
		h.Service.inbox.Hold()
		it.Suggestion = nil
		it.Agent.State, it.Agent.Draft = AgentSkipped, ""
		h.Service.inbox.Release()
	})
	h.Service.setStore(func() Store { return st })
	text, err := h.Service.draftReply(t.Context(), it.ID, "")
	if !errors.Is(err, record.ErrSuggestionStale) || text != "" {
		t.Fatalf("successful write returned text whose mirror was replaced: text=%q err=%v", text, err)
	}
}

func TestInboxReplyPolicyMergedContextInvalidatesDraft(t *testing.T) {
	h, lark, it := handledHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	// A full survivor used to clip the entire appended member away, leaving both the text and its authorization hash unchanged.
	it.Context = strings.Repeat("s", mergeCtxMax)
	{
		replyPolicyTestSetCategory(it, "ordinary_coordination")
		replyPolicyTestSetRoute(it, "owner_draft")
		replyPolicyTestSetContentVersion(it, record.ReplyPolicyContentVersion(it))
		replyPolicyTestSetPolicyRevision(it, "test-v1")
	}
	if _, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Synthetic scheduling assent"}`); err != nil {
		t.Fatal(err)
	}
	oldLast := it.Last
	member := actionItem("lark:restricted-member", it.UpdatedAt.Add(-time.Second))
	member.Source = "lark"
	member.Context = "Synthetic request to approve access and authorize a restricted permission change"
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[member.ID] = member
	survivor, _ := h.Service.inbox.Merge([]*InboxItem{it, member}, time.Now())
	h.Service.inbox.Release()
	if survivor != it || it.Last != oldLast {
		t.Fatalf("test merge unexpectedly changed the survivor or Last: %+v", it)
	}
	if !it.ReplyContextTruncated {
		t.Fatal("merge discarded the clipped member's truncation boundary")
	}
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true); !replyPolicyDenied(err) {
		t.Fatalf("clipped restricted member retained its old authorization: %v", err)
	}
	if len(lark.got) != 0 {
		t.Fatalf("merged restricted context called sender: %+v", lark.got)
	}
	model, calls := captureModel(t, `{"category":"ordinary_coordination"}`)
	h.in.model = model
	cfg := replyPolicyTestConfig()
	for _, revision := range []string{"test-v1", "test-v2"} {
		cfg.Revision = revision
		h.Service.gateReplyPolicyQueue(t.Context(), record.CompileReplyPolicy(cfg), time.Time{})
		if replyPolicyTestCategory(it) != "unknown" || replyPolicyTestRoute(it) != "owner_only" {
			t.Fatalf("clipped merge was reauthorized under %s: category=%q mode=%q", revision, replyPolicyTestCategory(it), replyPolicyTestRoute(it))
		}
	}
	if got := len(calls()); got != 0 {
		t.Fatalf("clipped merge made %d classification calls instead of failing closed", got)
	}
}

func TestInboxReplyPolicyMergePropagatesTruncation(t *testing.T) {
	t.Run("member with identical context", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
		member := actionItem("lark:already-truncated-member", it.UpdatedAt.Add(-time.Second))
		member.Source = "lark"
		member.Context = it.Context
		member.ReplyContextTruncated = true
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()[member.ID] = member
		h.Service.inbox.Merge([]*InboxItem{it, member}, time.Now())
		h.Service.inbox.Release()
		if !it.ReplyContextTruncated {
			t.Error("merging an already-truncated member with identical context dropped its truncation boundary")
		}
		model, calls := captureModel(t, `{"category":"ordinary_coordination"}`)
		h.in.model = model
		h.Service.gateReplyPolicyQueue(t.Context(), record.CompileReplyPolicy(replyPolicyTestConfig()), time.Time{})
		if replyPolicyTestCategory(it) != "unknown" || replyPolicyTestRoute(it) != "owner_only" || len(calls()) != 0 {
			t.Fatalf("incomplete member text regained owner-draft authorization: category=%q mode=%q calls=%d", replyPolicyTestCategory(it), replyPolicyTestRoute(it), len(calls()))
		}
	})
	t.Run("pre-upgrade clipped merged row", func(t *testing.T) {
		h, _, it := handledHub(t)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
		it.Context = strings.Repeat("s", mergeCtxMax)
		it.ReplyContextTruncated = false // a row clipped before this persistent field existed
		member := actionItem("lark:pre-upgrade-clipped-member", it.UpdatedAt.Add(-time.Second))
		member.Source = "lark"
		member.MergedInto = it.ID
		it.MergedFrom = []InboxMergeRef{{ID: member.ID, Source: member.Source}}
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()[member.ID] = member
		h.Service.inbox.Release()
		model, calls := captureModel(t, `{"category":"ordinary_coordination"}`)
		h.in.model = model
		h.Service.gateReplyPolicyQueue(t.Context(), record.CompileReplyPolicy(replyPolicyTestConfig()), time.Time{})
		if replyPolicyTestCategory(it) != "unknown" || replyPolicyTestRoute(it) != "owner_only" || len(calls()) != 0 {
			t.Fatalf("pre-upgrade clipped row was authorized from its retained prefix: category=%q mode=%q calls=%d", replyPolicyTestCategory(it), replyPolicyTestRoute(it), len(calls()))
		}
		h.Service.inbox.Hold()
		h.Service.inbox.Unmerge(it, time.Now())
		h.Service.inbox.Release()
		if !it.ReplyContextTruncated {
			t.Fatal("undo discarded the inferred pre-upgrade truncation boundary")
		}
	})
}

func TestInboxReplyPolicyDeniedEditSurvivesConcurrentDisable(t *testing.T) {
	h, lark, it := handledHub(t)
	h.in.model = fakeModel(t, `{"category":"approval_permission"}`)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	{
		replyPolicyTestSetCategory(it, "ordinary_coordination")
		replyPolicyTestSetRoute(it, "owner_draft")
		replyPolicyTestSetContentVersion(it, record.ReplyPolicyContentVersion(it))
		replyPolicyTestSetPolicyRevision(it, "test-v1")
	}
	if _, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Original synthetic reply"}`); err != nil {
		t.Fatal(err)
	}
	// Prime the display cache, then make the veto's fresh read enabled and the second fresh read disabled. Calling the
	// complete action proves that the post-veto read cannot discard an established denial and reach the real send path.
	h.Service.inboxConfig(t.Context())
	h.in.mu.Lock()
	h.in.configQueue = []assistantwire.InboxConfig{{ReplyPolicy: replyPolicyTestConfig()}, {}}
	h.in.mu.Unlock()
	edited := "I approve the synthetic permission request"
	before := append([]byte(nil), record.StateOf(it)...)
	_, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm, Text: &edited}, true)
	if !replyPolicyDenied(err) {
		t.Fatalf("concurrent disable cleared an established edit veto: %v", err)
	}
	if len(lark.got) != 0 {
		t.Fatalf("rejected owner edit reached the sender through confirmation: %+v", lark.got)
	}
	if after := record.StateOf(it); !bytes.Equal(after, before) {
		t.Fatalf("denied edit consumed or reserved suggestion state before the final policy read:\nbefore=%s\nafter=%s", before, after)
	}
	restarted := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
	if err := restarted.inboxReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	restarted.inbox.Hold()
	loaded := restarted.inbox.look().Items()[it.ID]
	persisted := append([]byte(nil), record.StateOf(loaded)...)
	attempt := record.SuggestionAttempt(loaded, 1)
	restarted.inbox.Release()
	if !bytes.Equal(persisted, before) || attempt != nil {
		t.Fatalf("denied edit left persisted reservation/state despite live rollback:\nbefore=%s\nafter=%s\nattempt=%+v", before, persisted, attempt)
	}
}
