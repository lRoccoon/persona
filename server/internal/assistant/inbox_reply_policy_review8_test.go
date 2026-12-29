//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/rpc"
)

func replyPolicyReview8Action(raw, op string) map[string]any {
	var decoded any
	if json.Unmarshal([]byte(raw), &decoded) != nil {
		return nil
	}
	var visit func(any) map[string]any
	visit = func(v any) map[string]any {
		switch x := v.(type) {
		case map[string]any:
			if x["op"] == op {
				return x
			}
			for _, child := range x {
				if found := visit(child); found != nil {
					return found
				}
			}
		case []any:
			for _, child := range x {
				if found := visit(child); found != nil {
					return found
				}
			}
		}
		return nil
	}
	return visit(decoded)
}

func replyPolicyReview8Version(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	default:
		return 0
	}
}

func replyPolicyReview8InputDefault(t *testing.T, raw, name string) string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("decode rendered Workbench card: %v", err)
	}
	var visit func(any) (string, bool)
	visit = func(v any) (string, bool) {
		switch x := v.(type) {
		case map[string]any:
			if x["tag"] == "input" && x["name"] == name {
				value, ok := x["default_value"].(string)
				return value, ok
			}
			for _, child := range x {
				if value, ok := visit(child); ok {
					return value, true
				}
			}
		case []any:
			for _, child := range x {
				if value, ok := visit(child); ok {
					return value, true
				}
			}
		}
		return "", false
	}
	value, ok := visit(decoded)
	if !ok {
		t.Fatalf("rendered Workbench card has no string default_value for input %q: %s", name, raw)
	}
	return value
}

func replyPolicyReview8DraftPosts(h *inboxHub) chan string {
	posts := make(chan string, 8)
	h.f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var in map[string]any
		_ = json.Unmarshal(raw, &in)
		if card, ok := in["card"].(string); ok {
			posts <- card
		} else {
			card, _ := json.Marshal(in["card"])
			posts <- string(card)
		}
		return map[string]any{"message_id": "synthetic-review8-draft-card"}, nil
	})
	return posts
}

func replyPolicyReview8WorkbenchAction(h *inboxHub, value map[string]any, form map[string]any, mid string) {
	action := &botcard.CardAction{}
	action.Action.Value = value
	action.Action.FormValue = form
	action.Context.MessageID = mid
	h.Service.workbenchInboxAction(context.Background(), action)
}

func replyPolicyReview8OrdinaryItemLegacy(h *inboxHub, it *InboxItem) {
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = legacyReplyPolicyTestConfig() })
	it.ReplyCategory, it.ReplyMode = "ordinary_coordination", "owner_draft"
	it.ReplyClassifiedOf, it.ReplyPolicyRev = record.ReplyPolicyContentVersion(it), "test-v1"
}

func TestInboxReplyPolicyWorkbenchDraftCardBindsGeneratedTextAndVersionLegacySchema(t *testing.T) {
	needsLarkLayer(t) // the integrated Workbench renderer and actions are the lark module's
	h, lark, it := handledHub(t)
	replyPolicyReview8OrdinaryItemLegacy(h, it)
	_ = replyPolicyEnableWorkbench(h)
	posts := replyPolicyReview8DraftPosts(h)
	const generated = "Synthetic generation whose text must stay bound to its own version"
	calls := replyPolicyDraftSequenceModel(t, h, nil, generated)
	h.Service.inbox.workbenchDraftHook = func() {
		h.Service.inbox.workbenchDraftHook = nil
		it.Lark.FeedID = "synthetic-new-recipient"
		finalReviewInstallMirror(h, it, "A newer replacement installed before Workbench renders")
	}
	replyPolicyReview8WorkbenchAction(h, map[string]any{"a": "ib", "op": "draft", "id": it.ID}, nil, "synthetic-review8-source-card")
	var card string
	select {
	case card = <-posts:
	case <-time.After(3 * time.Second):
		t.Fatal("Workbench did not publish its draft card")
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("Workbench draft made %d model calls, want one generation", got)
	}
	if action := replyPolicyReview8Action(card, "send"); action != nil {
		if version := replyPolicyReview8Version(action["version"]); version != 1 || !strings.Contains(card, generated) {
			t.Fatalf("Workbench combined one draft's text with another draft's version: version=%d card=%s", version, card)
		}
	}
	if g := record.CurrentSuggestion(it); g == nil || g.Version != 2 || g.Text == generated {
		t.Fatalf("test setup did not retain the newer replacement: %+v", g)
	}
	if len(lark.got) != 0 {
		t.Fatalf("Workbench version race reached the physical sender: %+v", lark.got)
	}
}

func TestInboxReplyPolicyIdenticalReplacementRequiresFreshIndependentReviewLegacySchema(t *testing.T) {
	h, lark, it := handledHub(t)
	replyPolicyReview8OrdinaryItemLegacy(h, it)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Original draft before owner instruction"}`); err != nil {
		t.Fatal(err)
	}
	instruction := "Synthetic owner instruction whose replacement later needs independent review"
	if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestInstruct, Text: &instruction}, true); err != nil {
		t.Fatal(err)
	}
	toldConv(t, h, instruction)
	calls := replyPolicyDraftSequenceModel(t, h, nil,
		`{"category":"ordinary_coordination"}`,
		`{"category":"ordinary_coordination"}`, `{"category":"ordinary_coordination"}`,
		`{"category":"ordinary_coordination"}`, `{"category":"ordinary_coordination"}`)
	const replacement = "Identical instructed replacement under a newly strengthened review policy"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+replacement+`"}`); err != nil {
		t.Fatal(err)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy.RequireIndependentReview = true })
	h.Service.classifyInboxReplyPolicies(t.Context(), h.in.cfg.ReplyPolicy)
	if !it.ReplyReviewed {
		t.Fatal("test setup did not reclassify the original item with independent review")
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+replacement+`"}`); err != nil {
		t.Fatalf("identical replacement was rejected after its fresh independent review: %v", err)
	}
	if got := len(calls()); got != 5 {
		t.Fatalf("identical replacement skipped newly required independent review: model calls=%d want=5", got)
	}
	if g := record.CurrentSuggestion(it); g == nil || !g.ReplyReviewed || g.Text != replacement {
		t.Fatalf("reviewed identical replacement was not published: %+v", g)
	}
	if len(lark.got) != 0 {
		t.Fatalf("replacement review test reached the physical sender: %+v", lark.got)
	}
}

func TestInboxReplyPolicyReportedProgressCannotEvictRewriteAuthorizationLegacySchema(t *testing.T) {
	h, lark, it := handledHub(t)
	replyPolicyReview8OrdinaryItemLegacy(h, it)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Original draft before owner instruction"}`); err != nil {
		t.Fatal(err)
	}
	instruction := "Synthetic owner rewrite instruction that progress must not evict"
	if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestInstruct, Text: &instruction}, true); err != nil {
		t.Fatal(err)
	}
	toldConv(t, h, instruction)
	calls := replyPolicyDraftSequenceModel(t, h, nil, `{"category":"ordinary_coordination"}`, `{"category":"approval_permission"}`)
	const ordinary = "First replacement retaining the instruction ID"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+ordinary+`"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	for i := 0; i < chainMax; i++ {
		h.Service.inbox.ChainAdd(it, InboxChainEntry{Kind: ChainReported, Detail: "synthetic-progress-" + strconv.Itoa(i)})
	}
	h.Service.inbox.Release()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Changed replacement after rewrite instruction eviction"}`); !errors.Is(err, record.ErrReplyPolicyDenied) {
		t.Fatalf("evicted rewrite instruction authorized an unclassified replacement: %v", err)
	}
	if g := record.CurrentSuggestion(it); g == nil || g.Text != ordinary {
		t.Fatalf("unclassified post-eviction replacement displaced the authorized draft: %+v", g)
	}
	if got := len(calls()); got > 2 {
		t.Fatalf("post-eviction replacement made unexpected model calls: %d", got)
	}
	if len(lark.got) != 0 {
		t.Fatalf("post-eviction replacement reached the physical sender: %+v", lark.got)
	}
}

func TestInboxReplyPolicyFailedPublicationMarkerSurvivesConcurrentMetadataReloadLegacySchema(t *testing.T) {
	checkFailedPublicationMarkerSurvivesConcurrentMetadataReload(t, legacyReplyPolicySchema)
}

func TestInboxReplyPolicyFailedPublicationMarkerSurvivesConcurrentMetadataReload(t *testing.T) {
	checkFailedPublicationMarkerSurvivesConcurrentMetadataReload(t, currentReplyPolicySchema)
}

func checkFailedPublicationMarkerSurvivesConcurrentMetadataReload(t *testing.T, v replyPolicySchema) {
	c := &recoveryReplier{}
	h, _, it := handledHub(t)
	h.in.mu.Lock()
	h.in.conns[0] = c
	h.in.mu.Unlock()
	v.ordinary(h, it)
	v.draft(t, h, "Synthetic draft whose failed-publication marker must persist")
	st := replyPolicyDraftOneShotFail(h.st, func() {
		h.Service.inbox.Hold()
		h.Service.inbox.Touched(it.ID)
		h.Service.inbox.Release()
	})
	h.Service.setStore(func() Store { return st })
	h.Service.inbox.onDemandDraftSaveHook = func() {
		h.Service.inbox.onDemandDraftSaveHook = nil
		if _, err := suggestTool(t, h, `{"recap":"Concurrent metadata persisted before the failure tombstone"}`); err != nil {
			t.Errorf("concurrent metadata write failed: %v", err)
		}
	}
	if text, err := h.Service.draftReply(t.Context(), it.ID, ""); err == nil || text != "" {
		t.Fatalf("failed publication returned text: text=%q err=%v", text, err)
	}
	restarted := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
	if err := restarted.inboxReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	restarted.inbox.Hold()
	loaded := restarted.inbox.look().Items()[it.ID]
	g := record.MirroredLegacyReply(loaded)
	restarted.inbox.Release()
	if g == nil {
		t.Fatal("reload lost the unpublished mirror")
	}
	if !g.ReplyPublicationFailed {
		t.Errorf("failed-publication marker was lost by a concurrent persisted metadata change")
	}
	if _, err := restarted.replyInboxChecked(t.Context(), it.ID, g.Text, recoveryFreshID, false, nil, nil); err == nil {
		t.Errorf("lost failed-publication marker authorized an old-client reply after reload")
	}
	if got := len(c.calls()); got != 0 {
		t.Fatalf("lost failed-publication marker caused %d physical sends after reload", got)
	}
}

func TestInboxReplyPolicyUnversionedWorkbenchRedraftFailsClosedLegacySchema(t *testing.T) {
	checkUnversionedWorkbenchRedraftFailsClosed(t, legacyReplyPolicySchema)
}

func TestInboxReplyPolicyUnversionedWorkbenchRedraftFailsClosed(t *testing.T) {
	checkUnversionedWorkbenchRedraftFailsClosed(t, currentReplyPolicySchema)
}

func checkUnversionedWorkbenchRedraftFailsClosed(t *testing.T, v replyPolicySchema) {
	needsLarkLayer(t) // the integrated Workbench renderer and actions are the lark module's
	c := &recoveryReplier{}
	h, _, it := handledHub(t)
	h.in.mu.Lock()
	h.in.conns[0] = c
	h.in.mu.Unlock()
	v.ordinary(h, it)
	updated := replyPolicyEnableWorkbench(h)
	const oldText = "Old unversioned Workbench draft"
	finalReviewInstallMirror(h, it, oldText)
	value := replyPolicyWorkbenchActionValue(t, h.Service.draftCard(context.Background(), *it, oldText, nil, "").JSON(), "redraft")
	delete(value, "version")
	const current = "Current replacement that an old card must not supersede"
	finalReviewInstallMirror(h, it, current)
	calls := replyPolicyDraftSequenceModel(t, h, nil, "Forbidden generation from an unversioned card", `{"category":"ordinary_coordination"}`)
	replyPolicyReview8WorkbenchAction(h, value, map[string]any{"text": oldText, "instruction": "Synthetic old-card redraft"}, "synthetic-unversioned-redraft")
	select {
	case <-updated:
	case <-time.After(3 * time.Second):
		t.Fatal("unversioned Workbench redraft did not finish")
	}
	if got := len(calls()); got != 0 {
		t.Fatalf("unversioned Workbench redraft bypassed the current suggestion version: model calls=%d", got)
	}
	if g := record.CurrentSuggestion(it); g == nil || g.Version != 2 || g.Text != current {
		t.Fatalf("unversioned Workbench redraft superseded the current suggestion: %+v", g)
	}
	if len(c.calls()) != 0 {
		t.Fatalf("unversioned Workbench redraft reached the physical sender: %+v", c.calls())
	}
}

type replyPolicyReview8Connector struct{ *recoveryReplier }

func (*replyPolicyReview8Connector) ID() string   { return "synthetic" }
func (*replyPolicyReview8Connector) Name() string { return "Synthetic connector" }
func (*replyPolicyReview8Connector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}, Kinds: []string{KindDM}}
}

func replyPolicyReview8NonLarkLegacy(t *testing.T) (*inboxHub, *replyPolicyReview8Connector, *InboxItem) {
	t.Helper()
	h, _, it := handledHub(t)
	c := &replyPolicyReview8Connector{&recoveryReplier{}}
	h.addConnector(c, true)
	cfg := legacyReplyPolicyTestConfig()
	cfg.Sources = nil
	h.setConfig(func(out *assistantwire.InboxConfig) { out.ReplyPolicy = cfg })
	h.Service.inbox.Hold()
	delete(h.Service.inbox.look().Items(), it.ID)
	it.ID = "synthetic:omitted-sources"
	it.Source = "synthetic"
	it.Lark = nil
	it.Connector = &InboxConnector{Thread: "omitted-sources", ReplyTo: "synthetic-target", CanReply: true}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	it.ReplyCategory, it.ReplyMode = "approval_permission", "owner_only"
	it.ReplyClassifiedOf, it.ReplyPolicyRev = record.ReplyPolicyContentVersion(it), "test-v1"
	return h, c, it
}

func TestInboxReplyPolicyOmittedSourcesNonLarkCoverAllStagesLegacySchema(t *testing.T) {
	t.Run("queue", func(t *testing.T) {
		h, _, it := replyPolicyReview8NonLarkLegacy(t)
		it.Agent = &InboxAgent{State: AgentQueued}
		it.Handling = nil
		before := len(conversationStarts(h.f))
		h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
		if got := len(conversationStarts(h.f)); got != before {
			t.Errorf("omitted sources excluded a non-Lark restricted queue item: %d conversations started", got-before)
		}
		checkPolicyReleased(t, it, h.Service.inbox.UserLang())
	})
	t.Run("suggestion", func(t *testing.T) {
		h, _, it := replyPolicyReview8NonLarkLegacy(t)
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"Restricted non-Lark draft with omitted sources"}`); !errors.Is(err, record.ErrReplyPolicyDenied) {
			t.Errorf("omitted sources excluded non-Lark suggestion authorization: %v", err)
		}
		if record.CurrentSuggestion(it) != nil {
			t.Fatalf("restricted non-Lark suggestion was published with omitted sources: %+v", record.CurrentSuggestion(it))
		}
	})
	t.Run("send", func(t *testing.T) {
		h, c, it := replyPolicyReview8NonLarkLegacy(t)
		authorized := legacyReplyPolicyTestConfig()
		authorized.Sources = []string{"synthetic"}
		h.setConfig(func(out *assistantwire.InboxConfig) { out.ReplyPolicy = authorized })
		it.ReplyCategory, it.ReplyMode = "ordinary_coordination", "owner_draft"
		it.ReplyClassifiedOf, it.ReplyPolicyRev = record.ReplyPolicyContentVersion(it), "test-v1"
		g := finalReviewInstallMirror(h, it, "Authorized non-Lark mirror before the source list changes")
		entered := make(chan struct{})
		once := newInboxReply(func() { close(entered) })
		once.Lock()
		unlocked := false
		defer func() {
			if !unlocked {
				once.Unlock()
			}
		}()
		h.Service.inbox.replies.Store(it.ID, once)
		result := make(chan error, 1)
		go func() {
			_, err := h.Service.replyInboxChecked(t.Context(), it.ID, g.Text, recoveryFreshID, false, nil, nil)
			result <- err
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("authorized non-Lark mirror did not reach the reserved-send wait")
		}
		// Omitting sources means every source. Change only that list after the early route admitted the mirror, so this
		// subtest exercises the final physical authorization fence rather than another pre-reservation rejection.
		omitted := legacyReplyPolicyTestConfig()
		omitted.Sources = nil
		h.setConfig(func(out *assistantwire.InboxConfig) { out.ReplyPolicy = omitted })
		once.Unlock()
		unlocked = true
		select {
		case err := <-result:
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeInboxSendFailed {
				t.Fatalf("source-list change returned %v, want known non-delivery send failure", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("reserved non-Lark send did not finish after the source-list change")
		}
		if len(c.calls()) != 0 {
			t.Fatalf("omitted sources allowed a reserved non-Lark physical send after authorization changed: %+v", c.calls())
		}
	})
}

func TestInboxReplyPolicyWorkbenchPublishedCardSendLegacySchema(t *testing.T) {
	checkWorkbenchPublishedCardSend(t, legacyReplyPolicySchema)
}

func TestInboxReplyPolicyWorkbenchPublishedCardSend(t *testing.T) {
	checkWorkbenchPublishedCardSend(t, currentReplyPolicySchema)
}

func checkWorkbenchPublishedCardSend(t *testing.T, v replyPolicySchema) {
	needsLarkLayer(t) // the integrated Workbench renderer and actions are the lark module's
	c := &recoveryReplier{}
	h, _, it := handledHub(t)
	h.in.mu.Lock()
	h.in.conns[0] = c
	h.in.mu.Unlock()
	v.ordinary(h, it)
	updated := replyPolicyEnableWorkbench(h)
	posts := replyPolicyReview8DraftPosts(h)
	const generated = "Synthetic draft emitted by the real Workbench publication path"
	replies := []string{`{"category":"ordinary_coordination"}`, generated, `{"category":"ordinary_coordination"}`}
	if v.legacy {
		replies = []string{generated}
	}
	replyPolicyDraftSequenceModel(t, h, nil, replies...)
	replyPolicyReview8WorkbenchAction(h, map[string]any{"a": "ib", "op": "draft", "id": it.ID}, nil, "synthetic-published-draft-source")
	var card string
	select {
	case card = <-posts:
	case <-time.After(3 * time.Second):
		t.Fatal("real Workbench draft publication did not emit a card")
	}
	value := replyPolicyWorkbenchActionValue(t, card, "send")
	if version := replyPolicyReview8Version(value["version"]); version == 0 {
		t.Fatalf("published Workbench card was born stale: version=0 card=%s", card)
	}
	rendered := replyPolicyReview8InputDefault(t, card, "text")
	if rendered != generated {
		t.Fatalf("published Workbench editable text = %q, want exact generated draft %q", rendered, generated)
	}
	v.classify(t, h)
	replyPolicyReview8WorkbenchAction(h, value, map[string]any{"text": rendered}, "synthetic-published-draft-card")
	select {
	case <-updated:
	case <-time.After(3 * time.Second):
		t.Fatal("published Workbench card send did not finish")
	}
	if calls := c.calls(); len(calls) != 1 || calls[0].Text != generated {
		t.Fatalf("published Workbench card did not send through its emitted version: %+v", calls)
	}
}

func TestInboxReplyPolicyWorkbenchFeishuActionDispatchLegacySchema(t *testing.T) {
	checkWorkbenchFeishuActionDispatch(t, legacyReplyPolicySchema)
}

func TestInboxReplyPolicyWorkbenchFeishuActionDispatch(t *testing.T) {
	checkWorkbenchFeishuActionDispatch(t, currentReplyPolicySchema)
}

func checkWorkbenchFeishuActionDispatch(t *testing.T, v replyPolicySchema) {
	needsLarkLayer(t) // the Workbench action arrives through the lark module's real card handler
	c := &recoveryReplier{}
	h, _, it := handledHub(t)
	h.in.mu.Lock()
	h.in.conns[0] = c
	h.in.mu.Unlock()
	v.ordinary(h, it)
	updated := replyPolicyEnableWorkbench(h)
	const text = "Synthetic rendered card submitted through FeishuAction"
	finalReviewInstallMirror(h, it, text)
	v.classify(t, h)
	value := replyPolicyWorkbenchActionValue(t, h.Service.draftCard(context.Background(), *it, text, nil, "").JSON(), "send")
	action := &botcard.CardAction{}
	action.Action.Value = value
	action.Action.FormValue = map[string]any{"text": text}
	action.Context.MessageID = "synthetic-real-feishu-action-card"
	event, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Service.FeishuAction(t.Context(), FeishuAction{Event: event, Action: "oa_option"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-updated:
	case <-time.After(3 * time.Second):
		t.Fatal("real FeishuAction did not dispatch the rendered Inbox send")
	}
	if calls := c.calls(); len(calls) != 1 || calls[0].Text != text {
		t.Fatalf("real FeishuAction did not send the rendered Inbox card: %+v", calls)
	}
}

func replyPolicyReview8OrdinaryItem(h *inboxHub, it *InboxItem) {
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	replyPolicyTestClassify(it, "ordinary_coordination", "owner_draft", "test-v1")
}

// replyPolicySchema is what a reply-policy test changes between its run on the legacy item fields (the test named
// ...LegacySchema) and its run on the current policy snapshot; the check both runs share takes it.
type replyPolicySchema struct {
	legacy     bool
	config     func() *assistantwire.InboxReplyPolicyConfig        // the enabled test policy
	off        func() *assistantwire.InboxReplyPolicyConfig        // the policy switched off
	ordinary   func(*inboxHub, *InboxItem)                         // the policy on, the item ordinary_coordination
	restricted func(*InboxItem)                                    // the item approval_permission, owner_only, unreviewed
	suggest    func(*testing.T, *inboxHub, string) (string, error) // the suggestion the test starts from
	denied     func(error) bool                                    // the policy's refusal
	draft      func(*testing.T, *inboxHub, string)                 // the model that writes the draft
	classify   func(*testing.T, *inboxHub)                         // the classifier the operation under test calls
}

var legacyReplyPolicySchema = replyPolicySchema{
	legacy: true, config: legacyReplyPolicyTestConfig, ordinary: replyPolicyReview8OrdinaryItemLegacy, suggest: suggestTool,
	off: func() *assistantwire.InboxReplyPolicyConfig { return nil },
	restricted: func(it *InboxItem) {
		it.ReplyCategory, it.ReplyMode = "approval_permission", "owner_only"
		it.ReplyClassifiedOf, it.ReplyPolicyRev = record.ReplyPolicyContentVersion(it), "test-v1"
		it.ReplyReviewed = false
	},
	denied:   func(err error) bool { return errors.Is(err, record.ErrReplyPolicyDenied) },
	draft:    func(t *testing.T, h *inboxHub, text string) { h.in.model = fakeModel(t, text) },
	classify: func(*testing.T, *inboxHub) {},
}

var currentReplyPolicySchema = replyPolicySchema{
	config: replyPolicyTestConfig, ordinary: replyPolicyReview8OrdinaryItem, suggest: suggestOrdinaryReplyForFixture,
	off: func() *assistantwire.InboxReplyPolicyConfig { return &assistantwire.InboxReplyPolicyConfig{} },
	restricted: func(it *InboxItem) {
		replyPolicyTestSetCategory(it, "approval_permission")
		replyPolicyTestSetRoute(it, "owner_only")
		replyPolicyTestSetContentVersion(it, record.ReplyPolicyContentVersion(it))
		replyPolicyTestSetPolicyRevision(it, "test-v1")
		replyPolicyTestSetReviewed(it, false)
	},
	denied: replyPolicyDenied, draft: replyPolicyOrdinaryDraftModel,
	classify: func(t *testing.T, h *inboxHub) { h.in.setModel(fakeModel(t, `{"category":"ordinary_coordination"}`)) },
}

func TestInboxReplyPolicyWorkbenchDraftCardBindsGeneratedTextAndVersion(t *testing.T) {
	needsLarkLayer(t) // the integrated Workbench renderer and actions are the lark module's
	h, lark, it := handledHub(t)
	replyPolicyReview8OrdinaryItem(h, it)
	_ = replyPolicyEnableWorkbench(h)
	posts := replyPolicyReview8DraftPosts(h)
	const generated = "Synthetic generation whose text must stay bound to its own version"
	calls := replyPolicyDraftSequenceModel(t, h, nil, `{"category":"ordinary_coordination"}`, generated, `{"category":"ordinary_coordination"}`)
	h.Service.inbox.workbenchDraftHook = func() {
		h.Service.inbox.workbenchDraftHook = nil
		it.Lark.FeedID = "synthetic-new-recipient"
		finalReviewInstallMirror(h, it, "A newer replacement installed before Workbench renders")
	}
	replyPolicyReview8WorkbenchAction(h, map[string]any{"a": "ib", "op": "draft", "id": it.ID}, nil, "synthetic-review8-source-card")
	var card string
	select {
	case card = <-posts:
	case <-time.After(3 * time.Second):
		t.Fatal("Workbench did not publish its draft card")
	}
	if got := len(calls()); got != 3 {
		t.Fatalf("Workbench draft made %d model calls, want initial classification, generation, and generated-text classification", got)
	}
	if action := replyPolicyReview8Action(card, "send"); action != nil {
		if version := replyPolicyReview8Version(action["version"]); version != 1 || !strings.Contains(card, generated) {
			t.Fatalf("Workbench combined one draft's text with another draft's version: version=%d card=%s", version, card)
		}
	}
	if g := record.CurrentSuggestion(it); g == nil || g.Version != 2 || g.Text == generated {
		t.Fatalf("test setup did not retain the newer replacement: %+v", g)
	}
	if len(lark.got) != 0 {
		t.Fatalf("Workbench version race reached the physical sender: %+v", lark.got)
	}
}

func TestInboxReplyPolicyIdenticalReplacementRequiresFreshIndependentReview(t *testing.T) {
	h, lark, it := handledHub(t)
	replyPolicyReview8OrdinaryItem(h, it)
	if _, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Original draft before owner instruction"}`); err != nil {
		t.Fatal(err)
	}
	instruction := "Synthetic owner instruction whose replacement later needs independent review"
	if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestInstruct, Text: &instruction}, true); err != nil {
		t.Fatal(err)
	}
	toldConv(t, h, instruction)
	calls := replyPolicyDraftSequenceModel(t, h, nil,
		`{"category":"ordinary_coordination"}`, `{"category":"ordinary_coordination"}`, `{"category":"ordinary_coordination"}`)
	const replacement = "Identical instructed replacement under a newly strengthened review policy"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+replacement+`"}`); err != nil {
		t.Fatal(err)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy.RequireIndependentReview = true })
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+replacement+`"}`); err != nil {
		t.Fatalf("identical replacement was rejected after its fresh independent review: %v", err)
	}
	if got := len(calls()); got != 3 {
		t.Fatalf("identical replacement skipped newly required independent review: model calls=%d want=3", got)
	}
	if !replyPolicyTestReviewed(it) {
		t.Fatal("the reviewed replacement did not reclassify the item with independent review")
	}
	if g := record.CurrentSuggestion(it); g == nil || !replyPolicyTestReviewed(g) || g.Text != replacement {
		t.Fatalf("reviewed identical replacement was not published: %+v", g)
	}
	if len(lark.got) != 0 {
		t.Fatalf("replacement review test reached the physical sender: %+v", lark.got)
	}
}

func TestInboxReplyPolicyReportedProgressCannotEvictRewriteAuthorization(t *testing.T) {
	h, lark, it := handledHub(t)
	replyPolicyReview8OrdinaryItem(h, it)
	if _, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Original draft before owner instruction"}`); err != nil {
		t.Fatal(err)
	}
	instruction := "Synthetic owner rewrite instruction that progress must not evict"
	if _, err := h.Service.actOnSuggestion(t.Context(), it.ID, suggestionReq{Version: 1, Action: suggestInstruct, Text: &instruction}, true); err != nil {
		t.Fatal(err)
	}
	toldConv(t, h, instruction)
	calls := replyPolicyDraftSequenceModel(t, h, nil, `{"category":"ordinary_coordination"}`, `{"category":"approval_permission"}`)
	const ordinary = "First replacement retaining the instruction ID"
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"`+ordinary+`"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	for i := 0; i < chainMax; i++ {
		h.Service.inbox.ChainAdd(it, InboxChainEntry{Kind: ChainReported, Detail: "synthetic-progress-" + strconv.Itoa(i)})
	}
	h.Service.inbox.Release()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"Changed replacement after rewrite instruction eviction"}`); !replyPolicyDenied(err) {
		t.Fatalf("evicted rewrite instruction authorized an unclassified replacement: %v", err)
	}
	if g := record.CurrentSuggestion(it); g == nil || g.Text != ordinary {
		t.Fatalf("unclassified post-eviction replacement displaced the authorized draft: %+v", g)
	}
	got := calls()
	if len(got) != 2 {
		t.Fatalf("post-eviction replacement made %d model calls, want the initial replacement classification and the denied changed replacement classification", len(got))
	}
	if !strings.Contains(got[1].User, "Changed replacement after rewrite instruction eviction") || !strings.Contains(got[1].User, instruction) {
		t.Fatalf("changed replacement classifier did not receive both its text and the original rewrite instruction: %+v", got[1])
	}
	if len(lark.got) != 0 {
		t.Fatalf("post-eviction replacement reached the physical sender: %+v", lark.got)
	}
}

func replyPolicyReview8NonLark(t *testing.T) (*inboxHub, *replyPolicyReview8Connector, *InboxItem) {
	t.Helper()
	h, _, it := handledHub(t)
	c := &replyPolicyReview8Connector{&recoveryReplier{}}
	h.addConnector(c, true)
	cfg := replyPolicyTestConfig()
	cfg.Sources = nil
	h.setConfig(func(out *assistantwire.InboxConfig) { out.ReplyPolicy = cfg })
	h.Service.inbox.Hold()
	delete(h.Service.inbox.look().Items(), it.ID)
	it.ID = "synthetic:omitted-sources"
	it.Source = "synthetic"
	it.Lark = nil
	it.Connector = &InboxConnector{Thread: "omitted-sources", ReplyTo: "synthetic-target", CanReply: true}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	replyPolicyTestClassify(it, "approval_permission", "owner_only", "test-v1")
	return h, c, it
}

func TestInboxReplyPolicyOmittedSourcesNonLarkCoverAllStages(t *testing.T) {
	t.Run("queue", func(t *testing.T) {
		h, _, it := replyPolicyReview8NonLark(t)
		it.Agent = &InboxAgent{State: AgentQueued}
		it.Handling = nil
		before := len(conversationStarts(h.f))
		h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
		if got := len(conversationStarts(h.f)); got != before {
			t.Errorf("omitted sources excluded a non-Lark restricted queue item: %d conversations started", got-before)
		}
		checkReplyPolicyReleased(t, it, h.Service.inbox.UserLang())
	})
	t.Run("suggestion", func(t *testing.T) {
		h, _, it := replyPolicyReview8NonLark(t)
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"Restricted non-Lark draft with omitted sources"}`); !replyPolicyDenied(err) {
			t.Errorf("omitted sources excluded non-Lark suggestion authorization: %v", err)
		}
		if record.CurrentSuggestion(it) != nil {
			t.Fatalf("restricted non-Lark suggestion was published with omitted sources: %+v", record.CurrentSuggestion(it))
		}
	})
	t.Run("send", func(t *testing.T) {
		h, c, it := replyPolicyReview8NonLark(t)
		authorized := replyPolicyTestConfig()
		authorized.Sources = []string{"synthetic"}
		h.setConfig(func(out *assistantwire.InboxConfig) { out.ReplyPolicy = authorized })
		{
			replyPolicyTestSetCategory(it, "ordinary_coordination")
			replyPolicyTestSetRoute(it, "owner_draft")
		}
		{
			replyPolicyTestSetContentVersion(it, record.ReplyPolicyContentVersion(it))
			// The compiled revision covers Sources too; the default test-policy helper would otherwise reject this fixture
			// before the reserved-send window it is meant to exercise.
			replyPolicyTestEnsureSnapshot(it).PolicyRevision = record.CompileReplyPolicy(authorized).Revision()
		}
		g := finalReviewInstallMirror(h, it, "Authorized non-Lark mirror before the source list changes")
		h.in.setModel(fakeModel(t, `{"category":"ordinary_coordination"}`))
		entered := make(chan struct{})
		once := newInboxReply(func() { close(entered) })
		once.Lock()
		unlocked := false
		defer func() {
			if !unlocked {
				once.Unlock()
			}
		}()
		h.Service.inbox.replies.Store(it.ID, once)
		result := make(chan error, 1)
		go func() {
			_, err := h.Service.replyInboxChecked(t.Context(), it.ID, g.Text, recoveryFreshID, false, nil, nil)
			result <- err
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			select {
			case err := <-result:
				t.Fatalf("authorized non-Lark mirror returned before the reserved-send wait: %v", err)
			default:
			}
			t.Fatal("authorized non-Lark mirror did not reach the reserved-send wait")
		}
		// Omitting sources means every source. Change only that list after the early route admitted the mirror, so this
		// subtest exercises the final physical authorization fence rather than another pre-reservation rejection.
		omitted := replyPolicyTestConfig()
		omitted.Sources = nil
		h.setConfig(func(out *assistantwire.InboxConfig) { out.ReplyPolicy = omitted })
		once.Unlock()
		unlocked = true
		select {
		case err := <-result:
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeInboxSendFailed {
				t.Fatalf("source-list change returned %v, want known non-delivery send failure", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("reserved non-Lark send did not finish after the source-list change")
		}
		if len(c.calls()) != 0 {
			t.Fatalf("omitted sources allowed a reserved non-Lark physical send after authorization changed: %+v", c.calls())
		}
	})
}
