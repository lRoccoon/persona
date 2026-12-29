//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An open "Needs you" item the model sorted under older criteria is sorted again once, and only that one: not one
// sorted under the current criteria, not FYI, not one its conversation handles, not one a policy sets, and not twice.
func TestInboxRetriagesStaleNeedsYouOnce(t *testing.T) {
	m, client := newTriageModel(t, "ok", `{"tier":"fyi","summary":"示例：群里在问别人","reason":"不是找你"}`)
	h, st := admitHub(t, client)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	add := func(id string, change func(*InboxItem)) *InboxItem {
		it := &InboxItem{ID: id, Source: "lark", Kind: KindGroup, Title: "示例 " + id, Summary: "示例旧总结", Tier: TierAction, Reason: "示例",
			Context: "示例群：丙：@丁 帮忙看下", Last: "10", TriagedAt: "10", UpdatedAt: now, StartedAt: now,
			Lark: &InboxLark{FeedID: "F" + id, IsGroup: true}}
		if change != nil {
			change(it)
		}
		h.Service.inbox.Hold() // inboxReady's needs-you count reads the items from its own goroutine
		h.Service.inbox.look().Items()[id] = it
		h.Service.inbox.Release()
		return it
	}
	stale := add("a", nil)
	current := add("b", func(it *InboxItem) { it.TriageRev = inboxTriageRev })
	fyi := add("c", func(it *InboxItem) { it.Tier = TierFYI })
	handled := add("d", func(it *InboxItem) { it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingLooking} })
	policied := add("e", func(it *InboxItem) { it.Lark.SenderID = "u9" })
	setPolicyFor(t, h, InboxPolicy{Source: "lark", Tag: "sender", Value: "u9", Name: "示例同事", Tier: TierAction})

	h.Service.triageInbox(context.Background())
	// A nonempty pass runs in its own goroutine: its lock can be released again before the model is called.
	waitFor(t, "the stale item's triage call", func() bool { return len(m.asked()) == 1 })
	h.Service.inbox.triaging.Lock()
	h.Service.inbox.triaging.Unlock() //nolint:staticcheck // waiting for the pass

	if n := len(m.asked()); n != 1 {
		t.Fatalf("%d triage calls, want 1 (the stale one)", n)
	}
	if stale.Tier != TierFYI || stale.Reason != "不是找你" || stale.TriageRev != inboxTriageRev || stale.Summary != "示例：群里在问别人" || !st.saved("a") {
		t.Fatalf("stale item: %+v", stale)
	}
	if last := stale.Chain[len(stale.Chain)-1]; last.Kind != ChainTriaged {
		t.Fatalf("chain %+v, want a triaged entry last", stale.Chain)
	}
	for _, it := range []*InboxItem{current, handled, policied} {
		if it.Tier != TierAction {
			t.Errorf("%s: tier %q", it.ID, it.Tier)
		}
	}
	if fyi.Tier != TierFYI {
		t.Errorf("fyi: tier %q", fyi.Tier)
	}

	// Sorted again, the stale item is not asked about again; a failed try is not retried in the same run.
	h.Service.inbox.Hold()
	stale.Tier, stale.TriageRev = TierAction, 0
	h.Service.inbox.Release()
	h.Service.triageInbox(context.Background())
	h.Service.inbox.triaging.Lock()
	h.Service.inbox.triaging.Unlock() //nolint:staticcheck // waiting for the pass
	if n := len(m.asked()); n != 1 {
		t.Fatalf("%d triage calls after a second pass, want 1", n)
	}
}

// A model that fails on a stale item leaves it as it was: no rule tier replaces the model's earlier one.
func TestInboxRetriageFailureKeepsTheTier(t *testing.T) {
	_, client := newTriageModel(t, "fail", "")
	h, _ := admitHub(t, client)
	it := &InboxItem{ID: "lark:F1:1", Source: "lark", Kind: KindDM, Title: "示例", Summary: "示例总结", Tier: TierAction, Reason: "示例理由",
		Context: "示例：在吗", Last: "1", TriagedAt: "1", UpdatedAt: time.Now(), Lark: &InboxLark{FeedID: "F1"}}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.triageInbox(context.Background())
	h.Service.inbox.triaging.Lock()
	h.Service.inbox.triaging.Unlock() //nolint:staticcheck // waiting for the pass
	if it.Tier != TierAction || it.Reason != "示例理由" || it.Summary != "示例总结" || it.TriageRev != 0 {
		t.Fatalf("item %+v", it)
	}
}

// The grouping model may say a batch closed an open event: "over" files it done_by manager with a done entry saying
// so, "replied" files it as replied; never one it keeps in "Needs you", and never one its conversation handles.
func TestInboxGroupSettledFilesTheEvent(t *testing.T) {
	for _, tc := range []struct {
		name, settled, tier, doneBy, kind string
	}{
		{"over", SettledOver, TierFYI, doneByManager, ChainDone},
		{"replied", SettledReplied, TierNoise, "replied", ChainSelfReplied},
		{"still needs you", SettledOver, TierAction, "", ""},
		{"unknown value", "maybe", TierFYI, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := `{"assign":[{"message":"m1060","event":"lark:F1:1051"},{"message":"m1061","event":"lark:F1:1051"}],
				"events":[{"event":"lark:F1:1051","title":"示例 A 方案评审","summary":"丙说好了","tier":"` + tc.tier + `","reason":"对方说好了","settled":"` + tc.settled + `"}]}`
			g := &groupLark{batch: groupBatch(), placed: map[string]bool{}}
			_, client := newGroupModel(t, answer)
			h, _ := groupHub(t, g, client)
			h.collectInbox(context.Background(), roundPoll)
			h.waitGrouping()
			it := h.Service.inbox.look().Items()["lark:F1:1051"]
			if tc.doneBy == "" {
				if !it.Open() {
					t.Fatalf("filed: %+v", it)
				}
				return
			}
			if it.Open() || it.DoneBy != tc.doneBy || it.SettledOf != it.Last {
				t.Fatalf("item %+v", it)
			}
			last := it.Chain[len(it.Chain)-1]
			if last.Kind != tc.kind || last.Detail != "对方说好了" {
				t.Fatalf("last chain entry %+v", last)
			}
			if tc.kind == ChainDone && (last.By != doneByManager || last.Text != i18n.T(h.Service.inbox.UserLang(), "assistant-inbox_chain.done_over")) {
				t.Fatalf("done entry %+v", last)
			}
		})
	}
}

// settleLark is the Lark plugin's connector as the handled-elsewhere pass reads it: messages_around answers what the
// test set, and the calls are kept.
type settleLark struct {
	groupLark
	mu     sync.Mutex
	answer string
	err    error
	asks   []connector.GroupToolCall
}

func (c *settleLark) GroupTool(_ context.Context, call connector.GroupToolCall) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks = append(c.asks, call)
	if c.err != nil {
		return nil, c.err
	}
	return json.RawMessage(c.answer), nil
}

func (c *settleLark) set(answer string) {
	c.mu.Lock()
	c.answer = answer
	c.mu.Unlock()
}

func (c *settleLark) askedCalls() []connector.GroupToolCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connector.GroupToolCall(nil), c.asks...)
}

// settleModel answers the settle prompt with reply and counts those calls; any other prompt gets the judge's "no".
func settleModel(t *testing.T, reply string) (*int, *sync.Mutex, *ai.Client) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			System string `json:"system"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		text := `{"handle":false,"reason":"示例"}`
		if strings.Contains(in.System, "还要不要用户管") {
			mu.Lock()
			n++
			mu.Unlock()
			text = reply
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}})
	}))
	t.Cleanup(srv.Close)
	return &n, &mu, modelAt(t, srv.URL)
}

// settleHub is a hub with the connector, the model and one open "Needs you" event of chat F1 (group or direct),
// whose messages are m1051 (position 1051, its newest from someone else) and m1050.
func settleHub(t *testing.T, c *settleLark, model *ai.Client, group bool) (*inboxHub, *InboxItem) {
	t.Helper()
	h, _ := admitHub(t, model, c)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	kind := KindDM
	if group {
		kind = KindGroup
	}
	it := &InboxItem{ID: "lark:F1:1050", Source: "lark", Kind: kind, Title: "示例：问部署时间", Summary: "丙问什么时候部署", Tier: TierAction,
		Reason: "示例", Context: "示例：丙：什么时候部署？", Last: "1051", TriagedAt: "1051", TriagedBy: "model", UpdatedAt: time.Now(),
		Group: &InboxGroup{Connector: "lark", Thread: "chat:F1"},
		Lark:  &InboxLark{AccountID: 1, FeedID: "F1", IsGroup: group, StartPosition: "1050", ReplyTo: "m1051"}}
	// inboxReady starts the asynchronous Needs-you counter, which reads this map under inbox.mu.
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	return h, it
}

func (h *inboxHub) settleAndWait() {
	h.Service.inbox.Hold()
	h.Service.inbox.settlePass = time.Time{} // passes are spaced a minute apart: each call here is a pass
	h.Service.inbox.Release()
	h.Service.settleInbox(context.Background())
	h.Service.inbox.settling.Lock()
	h.Service.inbox.settling.Unlock() //nolint:staticcheck // waiting for the pass
}

// The owner's own message after the event in a direct chat goes to the model (#21483): an answer files it as
// replied; reopened by hand, the same message never files it again, and a newer one does.
func TestInboxSettleDirectReply(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1050","pos":"1050","sender":"丙","text":"示例：在吗"},{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
		{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午三点","mine":true}]}`)
	n, mu, model := settleModel(t, `{"state":"replied","reason":"示例"}`)
	h, it := settleHub(t, c, model, false)
	h.settleAndWait()

	if it.Open() || it.DoneBy != "replied" || it.SettledOf != "1052" {
		t.Fatalf("item %+v", it)
	}
	last := it.Chain[len(it.Chain)-1]
	if last.Kind != ChainSelfReplied || last.Link == nil || last.Link.Position != "1052" || last.Via != "lark" {
		t.Fatalf("chain entry %+v", last)
	}
	if !h.st.saved(it.ID) {
		t.Fatal("not saved")
	}
	if len(c.asks) != 1 || c.asks[0].Name != connector.GroupMessagesAround || c.asks[0].Thread != "chat:F1" || !strings.Contains(string(c.asks[0].Args), `"message":"m1051"`) {
		t.Fatalf("asks %+v", c.asks)
	}
	mu.Lock()
	if *n != 1 {
		t.Fatalf("%d model calls for a direct reply, want 1", *n)
	}
	mu.Unlock()

	// Reopened by hand: the same reply doesn't file it again.
	h.Service.inbox.Hold()
	it.DoneAt, it.DoneBy = nil, ""
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.Release()
	h.settleAndWait()
	if !it.Open() {
		t.Fatalf("filed again on the same reply: %+v", it)
	}
	// A newer message of the owner's does.
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午三点","mine":true},
		{"id":"m1053","pos":"1053","sender":"我","text":"示例：已经部署了","mine":true}]}`)
	h.Service.inbox.Hold()
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.Release()
	h.settleAndWait()
	if it.Open() || it.DoneBy != "replied" || it.SettledOf != "1053" {
		t.Fatalf("after a newer reply: %+v", it)
	}
}

// The owner's reply that takes on more work keeps the event open and offers a to-do; nothing is created, and the
// same reply is not asked about again.
func TestInboxSettleCommittedReplyOffersATodo(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：初稿什么时候好？"},
		{"id":"m1052","pos":"1052","sender":"我","text":"示例：明天发你","mine":true}]}`)
	n, mu, model := settleModel(t, `{"state":"committed","reason":"答应明天","todo":"示例：明天把初稿发给丙"}`)
	h, it := settleHub(t, c, model, false)
	h.settleAndWait()
	if !it.Open() {
		t.Fatalf("filed a promise: %+v", it)
	}
	g := record.CurrentSuggestion(it)
	if g == nil || g.Kind != SuggestTodo || g.Text != "示例：明天把初稿发给丙" {
		t.Fatalf("suggestion %+v", g)
	}
	if last := it.Chain[len(it.Chain)-1]; last.Kind != ChainHandling || last.Detail != "示例：明天把初稿发给丙" {
		t.Fatalf("chain entry %+v", last)
	}
	if !h.st.saved(it.ID) {
		t.Fatal("not saved")
	}
	h.Service.inbox.Hold()
	it.Suggestion = nil // dismissed by hand
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.Release()
	h.settleAndWait()
	mu.Lock()
	defer mu.Unlock()
	if *n != 1 {
		t.Fatalf("%d model calls, want 1: the same reply was asked again", *n)
	}
}

// In a group, what came after the event and concerns the owner goes to the model, the owner's message quoting it too
// (#21483), which files it as replied or over or leaves it open; nothing after the event, or only chatter while a
// grouping model reads the group, asks nothing. Without one, a third party's message is asked about (it may close it).
func TestInboxSettleGroup(t *testing.T) {
	for _, tc := range []struct {
		name, answer, reply string
		calls               int
		doneBy              string
		change              func(*InboxItem)
	}{
		{"quoted", `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"我","text":"示例：下午","reply_to":"m1051","mine":true}]}`, `{"state":"replied"}`, 1, "replied", nil},
		{"model over", `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"丁","text":"示例：已经部署好了，不用等了","reply_to":"m1051"}]}`, `{"state":"over","reason":"已部署"}`, 1, doneByManager, nil},
		{"model open", `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"我","text":"示例：午饭吃啥","mine":true}]}`, `{"state":"open","reason":"无关"}`, 1, "", nil},
		{"chatter", `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"丁","text":"示例：午饭吃啥"}]}`, `{"state":"over"}`, 0, "", nil},
		{"chatter, no grouping model", `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"丁","text":"示例：已经部署好了"}]}`, `{"state":"over"}`, 1, doneByManager, nil},
		{"nothing after", `{"messages":[{"id":"m1050","pos":"1050","sender":"丙","text":"示例：在吗"},
			{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"}]}`, `{"state":"over"}`, 0, "", nil},
		{"cut answer", `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1060","pos":"1060","sender":"我","text":"示例`,
			`{"state":"over"}`, 0, "", nil},
		// The event's context names its messages: a quote of another event's message between them is not a reply to it.
		{"quotes another event", `{"messages":[{"id":"m1045","pos":"1045","sender":"丁","text":"示例：另一件事"},{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"我","text":"示例：好","reply_to":"m1045","mine":true}]}`, `{"state":"open"}`, 1, "",
			func(it *InboxItem) {
				it.Lark.StartPosition = "1040"
				it.Context = "飞书群「示例」里的一件事：\n[11-10 09:00] 丙：示例：在吗 (id=m1040)\n[11-10 09:05] 丙：示例：什么时候部署？ (id=m1051)"
			}},
		{"quotes the event", `{"messages":[{"id":"m1040","pos":"1040","sender":"丙","text":"示例：在吗"},{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1060","pos":"1060","sender":"我","text":"示例：好","reply_to":"m1040","mine":true}]}`, `{"state":"replied"}`, 1, "replied",
			func(it *InboxItem) {
				it.Lark.StartPosition = "1040"
				it.Context = "飞书群「示例」里的一件事：\n[11-10 09:00] 丙：示例：在吗 (id=m1040)\n[11-10 09:05] 丙：示例：什么时候部署？ (id=m1051)"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
			c.set(tc.answer)
			n, mu, model := settleModel(t, tc.reply)
			h, it := settleHub(t, c, model, true)
			if tc.change != nil {
				tc.change(it)
			}
			h.Service.inbox.pace.Related("lark", "chat:F1", "1061", tc.name != "chatter, no grouping model") // who related its batches
			h.settleAndWait()
			mu.Lock()
			calls := *n
			mu.Unlock()
			if calls != tc.calls {
				t.Fatalf("%d model calls, want %d", calls, tc.calls)
			}
			if tc.doneBy == "" {
				if !it.Open() {
					t.Fatalf("filed: %+v", it)
				}
				return
			}
			if it.Open() || it.DoneBy != tc.doneBy {
				t.Fatalf("item %+v", it)
			}
		})
	}
}

// What the pass leaves alone: FYI, an item its conversation handles, one with no anchor, ungrouped non-DM chats,
// non-replaceable suggestions, Persona's own sends, visibility/external-routing guards, and one asked about recently.
func TestInboxSettleSkips(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1052","pos":"1052","sender":"我","text":"示例：好","mine":true}]}`)
	_, _, model := settleModel(t, `{"state":"over"}`)
	h, it := settleHub(t, c, model, false)
	for _, change := range []func(*InboxItem){
		func(it *InboxItem) { it.Tier = TierFYI },
		func(it *InboxItem) { it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingLooking} },
		func(it *InboxItem) { it.Lark.ReplyTo = "" },
		func(it *InboxItem) { it.Group = nil; it.Lark.IsGroup = true; it.Kind = KindGroup },
		func(it *InboxItem) { it.Group = nil; it.Kind = KindBot },
		func(it *InboxItem) { it.Group = nil; it.Lark.FeedID = "" },
		func(it *InboxItem) { it.Group = nil; it.Source = "example" },
		func(it *InboxItem) {
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestTodo, Text: "示例：跟进"}
		},
		func(*InboxItem) { h.switchOff(t, assistantwire.PurposeInboxTriageRecheck) }, // Settings › Models: no pass at all
	} {
		h.Service.inbox.Hold()
		saved := *it
		lark := *it.Lark
		change(it)
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.Release()
		h.settleAndWait()
		h.Service.inbox.Hold()
		if !it.Open() {
			t.Fatalf("filed: %+v", it)
		}
		*it = saved
		it.Lark = &lark
		h.Service.inbox.Release()
	}
	if len(c.asks) != 0 {
		t.Fatalf("asked %d times", len(c.asks))
	}
	h.switchOff(t)
	// Asked once, the item isn't asked again within settleEvery.
	h.settleAndWait()
	c.set(`{"messages":[]}`)
	h.Service.inbox.Hold()
	it.DoneAt, it.DoneBy = nil, ""
	h.Service.inbox.Release()
	h.settleAndWait()
	if len(c.asks) != 1 {
		t.Fatalf("asked %d times, want 1", len(c.asks))
	}
}

// The model said "open" to what came after an item: the next look asks again only once something newer came.
func TestInboxSettleAsksTheModelOncePerNews(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1060","pos":"1060","sender":"丁","text":"示例：我也想知道","reply_to":"m1051"}]}`)
	n, mu, model := settleModel(t, `{"state":"open"}`)
	h, it := settleHub(t, c, model, true)
	look := func() int {
		h.Service.inbox.Hold()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.Release()
		h.settleAndWait()
		mu.Lock()
		defer mu.Unlock()
		return *n
	}
	if got := look(); got != 1 {
		t.Fatalf("%d model calls, want 1", got)
	}
	if got := look(); got != 1 {
		t.Fatalf("%d model calls on nothing new, want 1", got)
	}
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1060","pos":"1060","sender":"丁","text":"示例：我也想知道","reply_to":"m1051"},
		{"id":"m1061","pos":"1061","sender":"丙","text":"示例：好了，已经部署了"}]}`)
	if got := look(); got != 2 || !it.Open() {
		t.Fatalf("%d model calls after news, open %v", got, it.Open())
	}
	// A second pass within a minute of the last does nothing.
	h.Service.inbox.Hold()
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.settlePass = time.Now()
	h.Service.inbox.Release()
	asks := len(c.asks)
	h.Service.settleInbox(context.Background())
	h.Service.inbox.settling.Lock()
	h.Service.inbox.settling.Unlock() //nolint:staticcheck // waiting for a pass, if one started
	if len(c.asks) != asks {
		t.Fatalf("a pass ran within a minute of the last")
	}
}

// The settle prompt as the model reads it (testdata/prompts/inbox_settled.*.golden; UPDATE_GOLDEN=1 writes them).
func TestGoldenInboxSettled(t *testing.T) {
	golden(t, "inbox_settled.system", prompts.RenderInboxSettled(prompts.InboxSettled{Owner: "示例用户"}))
	golden(t, "inbox_settled.user", prompts.RenderInboxSettledInput(prompts.InboxSettledInput{Title: "示例：问部署时间", Summary: "丙问什么时候部署",
		Context: "飞书群「示例」里的一件事：\n[11-10 09:05] 丙：什么时候部署？ (id=m1051)",
		Later:   []prompts.InboxSettledLine{{At: "11-10 09:20", Sender: "丁", Text: "已经部署好了"}, {Sender: "我", Text: "好的", Mine: true}}}))
}

// Grouping is told who the other side of a direct chat is (the connector's words for the kind): a bot's "在问你" is not
// a person asking. A group batch gets no such line; its messages carry their mention markers.
func TestInboxGroupInputNamesTheDirectChat(t *testing.T) {
	for _, kind := range []string{KindBot, KindGroup} {
		t.Run(kind, func(t *testing.T) {
			g := &groupLark{batch: groupBatch(), placed: map[string]bool{}}
			model, client := newGroupModel(t, groupAnswerOK)
			h, _ := groupHub(t, g, client)
			setGroupConversationKind(g, h, kind)
			h.Service.inbox.srcMu.Lock()
			h.Service.inbox.kinds["lark/"+KindBot] = "示例：机器人或应用发来的私聊"
			h.Service.inbox.kinds["lark/"+KindGroup] = "示例：群消息"
			h.Service.inbox.srcMu.Unlock()
			h.collectInbox(context.Background(), roundPoll)
			h.waitGrouping()
			calls := model.asked()
			if len(calls) == 0 {
				t.Fatal("no grouping call")
			}
			named := strings.Contains(calls[0].User, "会话：chat:F1（示例：机器人或应用发来的私聊）")
			if named != (kind == KindBot) || strings.Contains(calls[0].User, "示例：群消息") {
				t.Fatalf("input:\n%s", calls[0].User)
			}
		})
	}
}

// Review fixes (#7986): what the re-sort leaves alone, and a model that isn't there gives the try back.
func TestInboxRetriageSkipsAndRetries(t *testing.T) {
	m, client := newTriageModel(t, "busy", `{"tier":"fyi","summary":"示例","reason":"示例"}`)
	h, _ := admitHub(t, client)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	add := func(id string, change func(*InboxItem)) *InboxItem {
		it := &InboxItem{ID: id, Source: "lark", Kind: KindGroup, Title: "示例 " + id, Tier: TierAction, Reason: "示例", Context: "示例群：丙：在吗",
			Last: "10", TriagedAt: "10", UpdatedAt: now, Lark: &InboxLark{FeedID: "F" + id, IsGroup: true}}
		if change != nil {
			change(it)
		}
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()[id] = it
		h.Service.inbox.Release()
		return it
	}
	stale := add("a", nil)
	add("failed", func(it *InboxItem) { it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingFailed} })
	add("due", func(it *InboxItem) { it.Follow = &InboxFollow{Due: true} })
	add("agent", func(it *InboxItem) { it.Agent = &InboxAgent{State: AgentSkipped} })
	add("github", func(it *InboxItem) {
		it.Source, it.Lark = "github", nil
		it.Connector = &InboxConnector{Thread: "example-org/example-repo#1", RuleTier: TierAction}
	})
	pass := func() {
		h.Service.triageInbox(context.Background())
		h.Service.inbox.triaging.Lock()
		h.Service.inbox.triaging.Unlock() //nolint:staticcheck // waiting for the pass
	}
	pass()
	if n := len(m.asked()); n != 1 || !strings.Contains(m.asked()[0].User, "在吗") {
		t.Fatalf("%d calls, want only the stale one", n)
	}
	if stale.Tier != TierAction || h.Service.inbox.retriaged[stale.ID] {
		t.Fatalf("a busy model: item %+v, tried %v", stale, h.Service.inbox.retriaged[stale.ID])
	}
	back, client2 := newTriageModel(t, "ok", `{"tier":"fyi","summary":"示例","reason":"示例"}`)
	h.in.mu.Lock()
	h.in.model = client2 // the model is back (a fresh connection: the busy one stays held a while)
	h.in.mu.Unlock()
	pass()
	if stale.Tier != TierFYI || len(back.asked()) != 1 {
		t.Fatalf("model back: tier %q after %d calls", stale.Tier, len(back.asked()))
	}
}

// A "settled" the model writes as something other than a string is ignored, not a reason to throw the answer away;
// and a new event is never filed on arrival.
func TestInboxGroupSettledOddValues(t *testing.T) {
	answer := `{"assign":[{"message":"m1060","event":"lark:F1:1051"},{"message":"m1061","event":"new:1"}],
		"events":[{"event":"lark:F1:1051","title":"示例 A","summary":"示例","tier":"fyi","reason":"示例","settled":false},
		{"event":"new:1","title":"示例 B","summary":"示例","tier":"fyi","reason":"示例","settled":"over"}]}`
	g := &groupLark{batch: groupBatch(), placed: map[string]bool{}}
	model, client := newGroupModel(t, answer)
	h, _ := groupHub(t, g, client)
	h.collectInbox(context.Background(), roundPoll)
	h.waitGrouping()
	if n := len(model.asked()); n != 1 {
		t.Fatalf("%d grouping calls: the answer was re-asked", n)
	}
	if _, _, fallbacks := g.counts(); fallbacks != 0 {
		t.Fatal("went to the fallback")
	}
	for id, it := range h.Service.inbox.look().Items() {
		if id != "lark:F1:900" && !it.Open() {
			t.Fatalf("%s filed: %+v", id, it)
		}
	}
}

// After a hand reopen, a newer message that isn't the owner's doesn't file the item again on the old reply; in a
// direct chat with another open event in between, the owner's message goes to the model; a recalled one is nothing;
// "replied" with no message of the owner's is "over"; a failed model call is asked again.
func TestInboxSettleReviewCases(t *testing.T) {
	t.Run("reopened, newer message from the other side", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午","mine":true},
			{"id":"m1053","pos":"1053","sender":"丙","text":"示例：好的，那我等你"}]}`)
		n, mu, model := settleModel(t, `{"state":"open"}`)
		h, it := settleHub(t, c, model, false)
		h.Service.inbox.Hold()
		it.SettledOf = "1052" // filed on the reply, then reopened by hand
		h.Service.inbox.Release()
		h.settleAndWait()
		mu.Lock()
		calls := *n
		mu.Unlock()
		if !it.Open() || calls != 1 {
			t.Fatalf("open %v, %d model calls: want left open after the model saw only 1053", it.Open(), calls)
		}
	})
	t.Run("direct chat, another open event in between", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1055","pos":"1055","sender":"丙","text":"示例：另外，周报呢"},
			{"id":"m1056","pos":"1056","sender":"我","text":"示例：周报晚点发","mine":true}]}`)
		n, mu, model := settleModel(t, `{"state":"open"}`)
		h, it := settleHub(t, c, model, false)
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()["lark:F1:1055"] = &InboxItem{ID: "lark:F1:1055", Source: "lark", Kind: KindDM, Tier: TierFYI, Last: "1055",
			Group: &InboxGroup{Connector: "lark", Thread: "chat:F1"}, Lark: &InboxLark{FeedID: "F1", ReplyTo: "m1055"}}
		h.Service.inbox.Release()
		h.settleAndWait()
		mu.Lock()
		calls := *n
		mu.Unlock()
		if !it.Open() || calls != 1 {
			t.Fatalf("open %v after %d model calls: the reply may answer the other event, so the model decides", it.Open(), calls)
		}
	})
	t.Run("recalled", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1052","pos":"1052","sender":"我","text":"(撤回了一条消息)","mine":true}]}`)
		n, mu, model := settleModel(t, `{"state":"over"}`)
		h, it := settleHub(t, c, model, false)
		h.settleAndWait()
		mu.Lock()
		calls := *n
		mu.Unlock()
		if !it.Open() || calls != 0 {
			t.Fatalf("open %v, %d model calls", it.Open(), calls)
		}
	})
	t.Run("replied without the owner", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1060","pos":"1060","sender":"丁","text":"示例：我来答，下午部署","reply_to":"m1051"}]}`)
		_, _, model := settleModel(t, `{"state":"replied","reason":"已答复"}`)
		h, it := settleHub(t, c, model, true)
		h.settleAndWait()
		if it.Open() || it.DoneBy != doneByManager {
			t.Fatalf("item %+v, want done_by manager", it)
		}
	})
	t.Run("failed call asked again", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},{"id":"m1060","pos":"1060","sender":"丁","text":"示例：我也想知道","reply_to":"m1051"}]}`)
		n, mu, model := settleModel(t, `not json at all`)
		h, it := settleHub(t, c, model, true)
		for range 2 {
			h.Service.inbox.Hold()
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.Release()
			h.settleAndWait()
		}
		mu.Lock()
		calls := *n
		mu.Unlock()
		if !it.Open() || calls < 2 {
			t.Fatalf("open %v, %d model calls: a failed call must be asked again", it.Open(), calls)
		}
	})
}

// A settled event keeps its own slot when the batch also opens a noise event: noise folding doesn't swallow it.
func TestInboxGroupSettledSurvivesNoiseFolding(t *testing.T) {
	answer := `{"assign":[{"message":"m1060","event":"new:1"},{"message":"m1061","event":"lark:F1:1051"}],
		"events":[{"event":"new:1","title":"示例闲聊","summary":"示例","tier":"noise","reason":"闲聊"},
		{"event":"lark:F1:1051","title":"示例 A","summary":"丙说不用了","tier":"noise","reason":"对方说不用了","settled":"over"}]}`
	g := &groupLark{batch: groupBatch(), placed: map[string]bool{}}
	_, client := newGroupModel(t, answer)
	h, _ := groupHub(t, g, client)
	h.collectInbox(context.Background(), roundPoll)
	h.waitGrouping()
	if it := h.Service.inbox.look().Items()["lark:F1:1051"]; it.Open() || it.DoneBy != doneByManager {
		t.Fatalf("settled event %+v", it)
	}
}

// What the manager filed an event on counts as the connector's reply report at or before that position: reopened by
// hand, a repeated report doesn't file it again; a report at a newer position, or mail / to-do evidence, doesn't count.
func TestGroupStateHasSelfReplyReadsSettledOf(t *testing.T) {
	it := &InboxItem{SettledOf: "1052"}
	if !groupStateHasSelfReply(it, "1051") || !groupStateHasSelfReply(it, "1052") || groupStateHasSelfReply(it, "1053") {
		t.Fatal("conversation evidence")
	}
	for _, ev := range []string{"todo:t1", "mail:7", ""} {
		if groupStateHasSelfReply(&InboxItem{SettledOf: ev}, "1") {
			t.Fatalf("%q counted", ev)
		}
	}
}

func attachReplyDraft(it *InboxItem, mode string) {
	now := time.Now().UTC()
	switch mode {
	case "twin":
		it.SuggestSeq = 2
		it.Suggestion = &InboxSuggestion{Version: 2, Kind: SuggestReply, Text: "示例：待确认回复草稿", At: now}
		it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingDone, MachineID: "server", SessionID: "s1"}
		it.Agent = &InboxAgent{State: AgentDrafted, Draft: "示例：待确认回复草稿", MachineID: "server", SessionID: "s1", Of: it.Last}
		it.ReplyInstruction = &InboxChainEntry{ID: "c1", Kind: ChainInstructed, Detail: "示例：更简短"}
	case "legacy":
		it.Suggestion = nil
		it.Handling = nil
		it.Agent = &InboxAgent{State: AgentDrafted, Draft: "示例：旧版回复草稿"}
	case "on_demand":
		it.SuggestSeq = 1
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "示例：按需生成草稿", OnDemand: true, At: now}
		it.Handling = nil
		it.Agent = nil
	case "failed_attempt":
		it.SuggestSeq = 1
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "示例：发送失败草稿", At: now}
		it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingFailed, MachineID: "server", SessionID: "s1", Error: "send failed"}
		it.Agent = &InboxAgent{State: AgentFailed, MachineID: "server", SessionID: "s1", Of: it.Last}
		it.SuggestionAttempts = []*InboxSuggestionAttempt{{Version: 1, Status: suggestionFailed, Retryable: true, Text: "示例：发送失败草稿", At: now}}
	}
}

// Open "Needs you" items with a waiting reply draft (grouped or ungrouped Lark direct chats, twin / legacy / on_demand /
// failed attempt drafts, including items already read) are settled by settleInbox: replied clears the draft, closes
// handling and delivers NoteClosed via tellSoon, records self_replied and files done_by=replied; over clears the draft
// and files done_by=manager; reopening keeps no ghost draft and is not re-filed on the same evidence.
func TestInboxSettleReplyDraftSettledRepliedAndOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		ungrouped bool
		read      bool
		draftMode string
		verdict   string
		wantBy    string
		wantKind  string
	}{
		{"grouped twin replied", false, false, "twin", `{"state":"replied","reason":"已回复"}`, "replied", ChainSelfReplied},
		{"ungrouped dm twin replied", true, false, "twin", `{"state":"replied","reason":"已回复"}`, "replied", ChainSelfReplied},
		{"ungrouped dm read twin replied", true, true, "twin", `{"state":"replied","reason":"已回复"}`, "replied", ChainSelfReplied},
		{"ungrouped dm legacy draft replied", true, false, "legacy", `{"state":"replied","reason":"已回复"}`, "replied", ChainSelfReplied},
		{"ungrouped dm on_demand draft replied", true, false, "on_demand", `{"state":"replied","reason":"已回复"}`, "replied", ChainSelfReplied},
		{"grouped failed attempt draft replied", false, false, "failed_attempt", `{"state":"replied","reason":"已回复"}`, "replied", ChainSelfReplied},
		{"ungrouped dm twin over", true, false, "twin", `{"state":"over","reason":"对方取消"}`, doneByManager, ChainDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
			c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
				{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午三点","mine":true}]}`)
			n, mu, model := settleModel(t, tc.verdict)
			h, it := settleHub(t, c, model, false)
			if tc.draftMode == "twin" {
				h.setConfig(func(cfg *assistantwire.InboxConfig) { cfg.Agent.Enabled = true })
				h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
			}
			h.Service.inbox.Hold()
			if tc.ungrouped {
				it.Group = nil
			}
			it.Read = tc.read
			attachReplyDraft(it, tc.draftMode)
			h.Service.inbox.Release()

			h.settleAndWait()
			if tc.draftMode == "twin" {
				// Serialize with tellSoon and drain the queued NoteClosed delivery.
				h.Service.deliverNotes(context.Background(), it)
			}

			h.Service.inbox.Hold()
			open, doneBy, settledOf := it.Open(), it.DoneBy, it.SettledOf
			sug := record.CurrentSuggestion(it)
			replyInstr := it.ReplyInstruction
			listed := it.Listed()
			last := it.Chain[len(it.Chain)-1]
			var draft string
			if it.Agent != nil {
				draft = it.Agent.Draft
			}
			attempts := len(it.SuggestionAttempts)
			rejectedDraft := it.RejectedReplyDraft
			rejectedDrafts := slices.Clone(it.RejectedReplyDrafts)
			h.Service.inbox.Release()

			if open || doneBy != tc.wantBy || settledOf != "1052" {
				t.Fatalf("open=%v doneBy=%q settledOf=%q, want false %q 1052", open, doneBy, settledOf, tc.wantBy)
			}
			if sug != nil || listed.Suggestion != nil || draft != "" || replyInstr != nil {
				t.Fatalf("stale draft remained: sug=%+v listed=%+v draft=%q instr=%+v", sug, listed.Suggestion, draft, replyInstr)
			}
			if last.Kind != tc.wantKind {
				t.Fatalf("last chain entry %+v, want %q", last, tc.wantKind)
			}
			if tc.wantBy == "replied" && listed.DoneBy != "source_replied" {
				t.Fatalf("listed.DoneBy=%q, want source_replied", listed.DoneBy)
			}
			if tc.draftMode == "twin" {
				wantClose := "self_replied"
				if tc.wantBy == doneByManager {
					wantClose = "read"
				}
				wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(inboxNote{Name: prompts.NoteClosed, Text: wantClose}, h.Service.owner(context.Background())))
				sent := h.f.sentToAgents()
				if len(sent) != 1 || sent[0] != wantPrompt {
					t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
				}
			}
			if tc.draftMode == "on_demand" {
				if rejectedDraft != "示例：按需生成草稿" || !slices.Contains(rejectedDrafts, "示例：按需生成草稿") {
					t.Fatalf("on-demand rejected history missing: last=%q all=%q", rejectedDraft, rejectedDrafts)
				}
			}
			if tc.draftMode == "failed_attempt" && attempts != 1 {
				t.Fatalf("failed attempt history lost: %d", attempts)
			}
			mu.Lock()
			calls := *n
			mu.Unlock()
			if calls != 1 {
				t.Fatalf("%d model calls, want 1", calls)
			}

			// Reopened by hand: no ghost draft returns, and the same reply does not re-file it even if a new draft is added.
			h.Service.inbox.Hold()
			it.DoneAt, it.DoneBy = nil, ""
			it.SuggestSeq++
			it.Suggestion = &InboxSuggestion{Version: it.SuggestSeq, Kind: SuggestReply, Text: "示例：重开后新草稿"}
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.Release()
			h.settleAndWait()
			h.Service.inbox.Hold()
			reopened := it.Open()
			stillSug := record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !reopened || stillSug == nil || stillSug.Text != "示例：重开后新草稿" {
				t.Fatalf("reopened item was re-filed on SettledOf: open=%v sug=%+v", reopened, stillSug)
			}
		})
	}
}

// A committed verdict replaces a waiting reply draft with a follow-up to-do suggestion (bumping SuggestSeq past the
// superseded draft's version) and remains idempotent across subsequent passes and hand dismissal until a newer message arrives.
func TestInboxSettleReplyDraftCommittedReplacesWithTodoIdempotently(t *testing.T) {
	for _, ungrouped := range []bool{false, true} {
		name := "grouped"
		if ungrouped {
			name = "ungrouped_dm"
		}
		t.Run(name, func(t *testing.T) {
			c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
			c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：初稿什么时候发？"},
				{"id":"m1052","pos":"1052","sender":"我","text":"示例：明天发你","mine":true}]}`)
			n, mu, model := settleModel(t, `{"state":"committed","reason":"答应明天","todo":"示例：明天把初稿发给丙"}`)
			h, it := settleHub(t, c, model, false)
			h.Service.inbox.Hold()
			if ungrouped {
				it.Group = nil
			}
			attachReplyDraft(it, "twin")
			h.Service.inbox.Release()

			h.settleAndWait()

			h.Service.inbox.Hold()
			open := it.Open()
			g := record.CurrentSuggestion(it)
			draft := it.Agent.Draft
			replyInstr := it.ReplyInstruction
			h.Service.inbox.Release()
			if !open || g == nil || g.Kind != SuggestTodo || g.Text != "示例：明天把初稿发给丙" || g.Version != 3 {
				t.Fatalf("open=%v sug=%+v, want open SuggestTodo v3", open, g)
			}
			if draft != "" || replyInstr != nil {
				t.Fatalf("superseded draft fields leaked: draft=%q instr=%+v", draft, replyInstr)
			}

			// A later pass while SuggestTodo is waiting must not touch it or clear settleSeen.
			h.Service.inbox.Hold()
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.Release()
			h.settleAndWait()
			h.Service.inbox.Hold()
			g2 := record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if g2 == nil || g2.Kind != SuggestTodo || g2.Version != 3 {
				t.Fatalf("SuggestTodo changed on repeat pass: %+v", g2)
			}

			// Dismissing the SuggestTodo must not re-ask the model for the same message position 1052.
			h.Service.inbox.Hold()
			it.Suggestion = nil
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.Release()
			h.settleAndWait()

			mu.Lock()
			calls := *n
			mu.Unlock()
			if calls != 1 {
				t.Fatalf("%d model calls after repeat + dismiss, want 1", calls)
			}
		})
	}
}

// An "open" verdict keeps the waiting reply draft intact and does not re-ask the model on the same message position.
func TestInboxSettleReplyDraftOpenKeepsDraft(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
		{"id":"m1052","pos":"1052","sender":"我","text":"示例：收到，我先看下","mine":true}]}`)
	n, mu, model := settleModel(t, `{"state":"open","reason":"尚未答复"}`)
	h, it := settleHub(t, c, model, false)
	h.Service.inbox.Hold()
	it.Group = nil
	attachReplyDraft(it, "twin")
	h.Service.inbox.Release()

	for range 2 {
		h.Service.inbox.Hold()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.Release()
		h.settleAndWait()
	}

	h.Service.inbox.Hold()
	open, g := it.Open(), record.CurrentSuggestion(it)
	h.Service.inbox.Release()
	if !open || g == nil || g.Kind != SuggestReply || g.Version != 2 || g.Text != "示例：待确认回复草稿" {
		t.Fatalf("open=%v sug=%+v, want untouched SuggestReply v2", open, g)
	}
	mu.Lock()
	calls := *n
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("%d model calls, want 1", calls)
	}
}

// Ungrouped Lark direct chats respect secondary account thread keys, settlePerPass quota, settleEvery/settleSpacing
// throttling, and fail-closed visibility boundaries before any connector or model call.
func TestInboxSettleUngroupedDirectChatQuotaAccountAndVisibility(t *testing.T) {
	t.Run("secondary account thread and bounded quota", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：在吗"}]}`)
		_, _, model := settleModel(t, `{"state":"open"}`)
		h, _ := admitHub(t, model, c)
		if err := h.Service.inboxReady(context.Background()); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		h.Service.inbox.Hold()
		for i := range settlePerPass + 4 {
			id := "lark:DM" + string(rune('A'+i)) + ":1050"
			feed := "DM" + string(rune('A'+i))
			acc := 1
			if i == 0 {
				acc = 2
			}
			it := &InboxItem{
				ID: id, Source: "lark", Kind: KindDM, Title: "示例私聊", Summary: "示例",
				Tier: TierAction, Last: "1051", TriagedAt: "1051", UpdatedAt: now.Add(time.Duration(i) * time.Second),
				Lark: &InboxLark{AccountID: acc, FeedID: feed, IsGroup: false, StartPosition: "1050", ReplyTo: "m1051"},
			}
			attachReplyDraft(it, "twin")
			h.Service.inbox.look().Items()[id] = it
		}
		// Force the account-2 item to be oldest-updated? Make it newest so it's in the first pass.
		h.Service.inbox.look().Items()["lark:DMA:1050"].UpdatedAt = now.Add(time.Hour)
		h.Service.inbox.Release()

		h.settleAndWait()
		if len(c.asks) != settlePerPass {
			t.Fatalf("got %d connector calls, want bounded settlePerPass=%d", len(c.asks), settlePerPass)
		}
		sawAcc2 := false
		for _, ask := range c.asks {
			if ask.Thread == "chat:2:DMA" {
				sawAcc2 = true
			}
		}
		if !sawAcc2 {
			t.Fatalf("expected chat:2:DMA in asks %+v", c.asks)
		}

		// Immediate second pass within settleSpacing does zero connector calls.
		h.Service.inbox.Hold()
		h.Service.inbox.settlePass = time.Now()
		h.Service.inbox.Release()
		h.Service.settleInbox(context.Background())
		h.Service.inbox.settling.Lock()
		h.Service.inbox.settling.Unlock() //nolint:staticcheck // waiting for pass
		if len(c.asks) != settlePerPass {
			t.Fatalf("spacing ignored: got %d asks, want %d", len(c.asks), settlePerPass)
		}

		// Next pass after spacing scans only the remaining 4 items; the first 8 stay throttled by settleEvery.
		h.settleAndWait()
		if len(c.asks) != settlePerPass+4 {
			t.Fatalf("got %d asks after second pass, want %d", len(c.asks), settlePerPass+4)
		}
		h.settleAndWait()
		if len(c.asks) != settlePerPass+4 {
			t.Fatalf("settleEvery violated: got %d asks, want %d", len(c.asks), settlePerPass+4)
		}
	})

	t.Run("visibility direct_chats fails closed on ungrouped reply draft", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：私聊"},{"id":"m1052","pos":"1052","sender":"我","text":"示例：好","mine":true}]}`)
		n, mu, model := settleModel(t, `{"state":"replied","reason":"已回复"}`)
		h, it := settleHub(t, c, model, false)
		h.Service.inbox.Hold()
		it.Group = nil
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()
		h.setConfig(func(cfg *assistantwire.InboxConfig) {
			cfg.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, DirectChats: true}
		})

		h.settleAndWait()
		if len(c.asks) != 0 {
			t.Fatalf("excluded ungrouped DM called messages_around: %+v", c.asks)
		}
		mu.Lock()
		calls := *n
		mu.Unlock()
		if calls != 0 {
			t.Fatalf("excluded ungrouped DM called model %d times", calls)
		}
		h.Service.inbox.Hold()
		open, excluded, g := it.Open(), it.VisibilityExcluded, record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || !excluded || g == nil || g.Kind != SuggestReply {
			t.Fatalf("excluded DM mutated: open=%v excluded=%v sug=%+v", open, excluded, g)
		}
	})

	t.Run("ungrouped direct chat tracks other open items in same chat", func(t *testing.T) {
		raw := `{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1055","pos":"1055","sender":"丙","text":"示例：另外，周报呢"},
			{"id":"m1056","pos":"1056","sender":"我","text":"示例：周报晚点发","mine":true}]}`
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(raw)
		n, mu, model := settleModel(t, `{"state":"open"}`)
		h, it := settleHub(t, c, model, false)
		h.Service.inbox.Hold()
		it.Group = nil
		attachReplyDraft(it, "twin")
		h.Service.inbox.look().Items()["lark:F1:1055"] = &InboxItem{ID: "lark:F1:1055", Source: "lark", Kind: KindDM, Tier: TierFYI, Last: "1055",
			Lark: &InboxLark{AccountID: 1, FeedID: "F1", IsGroup: false, ReplyTo: "m1055"}}
		snap, ok := h.Service.inbox.settleSnapshotLocked(it)
		h.Service.inbox.Release()
		if !ok || !slices.Contains(snap.others, "1055") {
			t.Fatalf("ungrouped snapshot missed sibling open item: ok=%v others=%v", ok, snap.others)
		}
		msgs := settleMessages(raw)
		if how, at, newest := settleVerdict(snap, msgs); how != "" || at != "" || newest != "1056" {
			t.Fatalf("settleVerdict with sibling open item = (%q, %q, %q), want (\"\", \"\", \"1056\")", how, at, newest)
		}
		noOthers := snap
		noOthers.others = nil
		if how, at, newest := settleVerdict(noOthers, msgs); how != SettledReplied || at != "1056" || newest != "1056" {
			t.Fatalf("settleVerdict without sibling open item = (%q, %q, %q), want (replied, 1056, 1056)", how, at, newest)
		}

		h.settleAndWait()
		mu.Lock()
		calls := *n
		mu.Unlock()
		h.Service.inbox.Hold()
		open, g := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open || g == nil || g.Kind != SuggestReply || calls != 1 {
			t.Fatalf("open=%v sug=%+v calls=%d", open, g, calls)
		}
	})
}

// Non-Grouper sources do not spam failing messages_around RPCs or consume settlePerPass quota: sources reporting
// Group=false via InboxCollected are skipped until Group turns on, and unsupported/does-not-relate-batches errors
// short-circuit the rest of the current pass and stay cached for subsequent passes.
func TestInboxSettleNonGrouperSourceSkippedAndReenabled(t *testing.T) {
	t.Run("InboxCollected Group=false skips RPC and preserves quota until re-enabled", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：问进度"},
			{"id":"m1052","pos":"1052","sender":"我","text":"示例：已完成","mine":true}]}`)
		n, mu, model := settleModel(t, `{"state":"replied","reason":"已回复"}`)
		h, _ := admitHub(t, model, c)
		if err := h.Service.inboxReady(context.Background()); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		h.Service.inbox.Hold()
		for i := range settlePerPass {
			id := "lark:NG" + string(rune('A'+i)) + ":1050"
			it := &InboxItem{
				ID: id, Source: "lark", Kind: KindDM, Title: "示例私聊", Summary: "示例",
				Tier: TierAction, Last: "1051", TriagedAt: "1051", UpdatedAt: now.Add(time.Duration(i+10) * time.Second),
				Lark: &InboxLark{AccountID: 1, FeedID: "NG" + string(rune('A'+i)), IsGroup: false, StartPosition: "1050", ReplyTo: "m1051"},
			}
			attachReplyDraft(it, "twin")
			h.Service.inbox.look().Items()[id] = it
		}
		evItem := &InboxItem{
			ID: "example:ev", Source: "example", Kind: KindDM, Title: "示例证据条目", Summary: "示例",
			Tier: TierAction, Last: "1", TriagedAt: "1", UpdatedAt: now,
			Connector: &InboxConnector{Thread: "chat:ev"},
			OwnerResponse: &connectorwire.OwnerResponse{
				Kind: connectorwire.OwnerResponseReply, Position: "2", Text: "示例：已处理", At: now,
			},
		}
		h.Service.inbox.look().Items()[evItem.ID] = evItem
		h.Service.inbox.Release()

		// Round reports lark without Group capability: ungrouped Lark DMs must not consume quota or call messages_around.
		h.Service.InboxCollected(context.Background(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{ID: "lark", Name: "飞书", Group: false}},
		})
		h.settleAndWait()
		if got := len(c.askedCalls()); got != 0 {
			t.Fatalf("non-Grouper source called messages_around %d times", got)
		}
		h.Service.inbox.Hold()
		evOpen, larkOpen := evItem.Open(), h.Service.inbox.look().Items()["lark:NGA:1050"].Open()
		h.Service.inbox.Release()
		if evOpen || !larkOpen {
			t.Fatalf("quota stolen or non-Grouper settled: evOpen=%v larkOpen=%v", evOpen, larkOpen)
		}

		// When the source later gains Group capability, ungrouped Lark DMs become eligible immediately.
		h.Service.InboxCollected(context.Background(), assistantwire.InboxRound{
			Sources: []assistantwire.InboxSource{{ID: "lark", Name: "飞书", Group: true}},
		})
		h.settleAndWait()
		if got := len(c.askedCalls()); got != settlePerPass {
			t.Fatalf("after Group=true got %d messages_around calls, want %d", got, settlePerPass)
		}
		mu.Lock()
		calls := *n
		mu.Unlock()
		if calls != settlePerPass+1 {
			t.Fatalf("model calls=%d, want %d", calls, settlePerPass+1)
		}
	})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"does not relate batches", errors.New("lark does not relate batches")},
		{"rpc unsupported", &rpc.Error{Code: "unsupported", Message: "unsupported"}},
	} {
		t.Run("error short-circuits pass and caches "+tc.name, func(t *testing.T) {
			c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}, err: tc.err}
			_, _, model := settleModel(t, `{"state":"replied","reason":"已回复"}`)
			h, _ := admitHub(t, model, c)
			if err := h.Service.inboxReady(context.Background()); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			h.Service.inbox.Hold()
			for i := range 3 {
				id := "lark:ERR" + string(rune('A'+i)) + ":1050"
				it := &InboxItem{
					ID: id, Source: "lark", Kind: KindDM, Title: "示例私聊", Summary: "示例",
					Tier: TierAction, Last: "1051", TriagedAt: "1051", UpdatedAt: now.Add(time.Duration(i) * time.Second),
					Lark: &InboxLark{AccountID: 1, FeedID: "ERR" + string(rune('A'+i)), IsGroup: false, StartPosition: "1050", ReplyTo: "m1051"},
				}
				attachReplyDraft(it, "twin")
				h.Service.inbox.look().Items()[id] = it
			}
			h.Service.inbox.Release()

			h.settleAndWait()
			if got := len(c.askedCalls()); got != 1 {
				t.Fatalf("pass 1 made %d RPCs, want 1 (short-circuited remaining items)", got)
			}
			h.Service.inbox.Hold()
			cached := h.Service.inbox.settleNoGroup["lark"]
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.Release()
			if !cached {
				t.Fatal("settleNoGroup did not cache unsupported connector")
			}

			// Second pass makes zero RPCs even after settleEvery expires.
			h.settleAndWait()
			if got := len(c.askedCalls()); got != 1 {
				t.Fatalf("pass 2 repeated unsupported RPC: total=%d, want 1", got)
			}
		})
	}
}

// When InboxLark.ReplyTo is empty, settleAnchor falls back to the newest message id named in Context; items with
// neither ReplyTo nor a context message id are skipped cleanly.
func TestInboxSettleAnchorFallsBackToContextIDs(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
		{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午三点","mine":true}]}`)
	_, _, model := settleModel(t, `{"state":"replied","reason":"已回复"}`)
	h, it := settleHub(t, c, model, false)
	h.Service.inbox.Hold()
	it.Group = nil
	it.Lark.ReplyTo = ""
	it.Context = "[11-10 09:00] 丙：示例第一句 (id=m1050)\n[11-10 09:05] 丙：什么时候部署？ (id=m1051, 回复 m1050)"
	attachReplyDraft(it, "twin")
	noAnchor := &InboxItem{
		ID: "lark:F2:1050", Source: "lark", Kind: KindDM, Title: "示例无锚点", Summary: "示例",
		Tier: TierAction, Last: "1051", TriagedAt: "1051", UpdatedAt: time.Now(),
		Context: "[11-10 09:05] 丙：无消息ID上下文",
		Lark:    &InboxLark{AccountID: 1, FeedID: "F2", IsGroup: false, StartPosition: "1050"},
	}
	h.Service.inbox.look().Items()[noAnchor.ID] = noAnchor
	h.Service.inbox.Release()

	h.settleAndWait()
	asks := c.askedCalls()
	if len(asks) != 1 || asks[0].Thread != "chat:F1" || !strings.Contains(string(asks[0].Args), `"message":"m1051"`) {
		t.Fatalf("unexpected messages_around asks: %+v", asks)
	}
	h.Service.inbox.Hold()
	itOpen, itSug, noAnchorOpen := it.Open(), record.CurrentSuggestion(it), noAnchor.Open()
	h.Service.inbox.Release()
	if itOpen || itSug != nil || !noAnchorOpen {
		t.Fatalf("itOpen=%v itSug=%+v noAnchorOpen=%v", itOpen, itSug, noAnchorOpen)
	}
}

// Concurrent /draft replacement while askSettled runs discards the stale verdict and re-evaluates next pass; failed
// persistence rolls back and skips tellSoon until the retry succeeds.
func TestInboxSettleConcurrentDraftRaceAndTellSoon(t *testing.T) {
	t.Run("concurrent draft bump discards stale verdict and re-evaluates next pass", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午三点","mine":true}]}`)
		m, model := newOwnerModel(t, `{"state":"replied","reason":"已回复"}`)
		h, it := settleHub(t, c, model, false)
		h.Service.inbox.Hold()
		it.Group = nil
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		m.mu.Lock()
		m.during = func() {
			h.Service.inbox.Hold()
			it.SuggestSeq = 3
			it.Suggestion = &InboxSuggestion{Version: 3, Kind: SuggestReply, Text: "示例：并发新草稿", At: time.Now().UTC()}
			h.Service.inbox.Release()
		}
		m.mu.Unlock()

		h.settleAndWait()
		h.Service.inbox.Hold()
		open1, sug1 := it.Open(), record.CurrentSuggestion(it)
		_, stillAsked := h.Service.inbox.settleAsked[it.ID]
		h.Service.inbox.Release()
		if !open1 || sug1 == nil || sug1.Version != 3 || sug1.Text != "示例：并发新草稿" || stillAsked {
			t.Fatalf("concurrent draft not protected: open=%v sug=%+v stillAsked=%v", open1, sug1, stillAsked)
		}

		// Because settleAgain cleared settleAsked, the very next pass re-evaluates and settles v3.
		h.settleAndWait()
		h.Service.inbox.Hold()
		open2, sug2 := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if open2 || sug2 != nil || len(m.asked()) != 2 {
			t.Fatalf("next pass did not settle after race: open=%v sug=%+v asks=%d", open2, sug2, len(m.asked()))
		}
	})

	t.Run("failed save skips tellSoon and retry delivers NoteClosed", func(t *testing.T) {
		c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
		c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
			{"id":"m1052","pos":"1052","sender":"我","text":"示例：下午三点","mine":true}]}`)
		_, _, model := settleModel(t, `{"state":"replied","reason":"已回复"}`)
		h, it := settleHub(t, c, model, false)
		h.setConfig(func(cfg *assistantwire.InboxConfig) { cfg.Agent.Enabled = true })
		h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
		h.Service.inbox.Hold()
		it.Group = nil
		attachReplyDraft(it, "twin")
		h.Service.inbox.Release()

		inboxWriteFails(h.st, true)
		h.settleAndWait()
		h.Service.deliverNotes(context.Background(), it)
		h.Service.inbox.Hold()
		open1, sug1 := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		if !open1 || sug1 == nil || sug1.Version != 2 || len(h.f.sentToAgents()) != 0 {
			t.Fatalf("failed save leaked closure or tellSoon: open=%v sug=%+v sent=%q", open1, sug1, h.f.sentToAgents())
		}

		inboxWriteFails(h.st, false)
		h.settleAndWait()
		h.Service.deliverNotes(context.Background(), it)
		wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(inboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
		h.Service.inbox.Hold()
		open2, sug2 := it.Open(), record.CurrentSuggestion(it)
		h.Service.inbox.Release()
		sent := h.f.sentToAgents()
		if open2 || sug2 != nil || len(sent) != 1 || sent[0] != wantPrompt {
			t.Fatalf("retry failed to file or deliver NoteClosed: open=%v sug=%+v sent=%q", open2, sug2, sent)
		}
	})
}

// An item carrying connector OwnerResponse evidence is owned by ownerResponseCandidate; settleCandidate skips it so
// settleOne and judgeOwnerResponse never ping-pong settleSeen.
func TestInboxSettleNoPingPongWithOwnerResponse(t *testing.T) {
	c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
	c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：什么时候部署？"},
		{"id":"m1052","pos":"1052","sender":"我","text":"示例：我先看下","mine":true}]}`)
	n, mu, model := settleModel(t, `{"state":"open","reason":"待确认"}`)
	h, it := settleHub(t, c, model, false)
	h.Service.inbox.Hold()
	it.Group = nil
	attachReplyDraft(it, "twin")
	it.OwnerResponse = &connectorwire.OwnerResponse{
		Kind: connectorwire.OwnerResponseReaction, Position: "reaction:m1051:THUMBSUP", Reaction: "THUMBSUP", At: time.Now(),
	}
	cand := settleCandidate(it)
	h.Service.inbox.Release()
	if cand {
		t.Fatal("settleCandidate returned true for item with OwnerResponse")
	}

	for range 3 {
		h.Service.inbox.Hold()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.Release()
		h.settleAndWait()
	}
	if got := len(c.askedCalls()); got != 0 {
		t.Fatalf("messages_around called %d times on OwnerResponse item, want 0", got)
	}
	mu.Lock()
	calls := *n
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("model called %d times across 3 passes, want 1 (no ping-pong)", calls)
	}
}

// settledAtOrAfter compares decimal conversation positions numerically (unequal lengths included) and matches
// non-numeric positions (message/reaction IDs) only on exact equality.
func TestSettledAtOrAfterBoundaries(t *testing.T) {
	for _, tc := range []struct {
		settledOf, pos string
		want           bool
	}{
		{"10", "9", true},
		{"9", "10", false},
		{"100", "99", true},
		{"10", "10", true},
		{"om_abc", "om_abc", true},
		{"om_abc", "om_abd", false},
		{"reaction:m1:OK", "reaction:m1:OK", true},
		{"reaction:m1:OK", "reaction:m1:THUMBSUP", false},
		{"", "10", false},
		{"10", "", false},
	} {
		if got := settledAtOrAfter(tc.settledOf, tc.pos); got != tc.want {
			t.Errorf("settledAtOrAfter(%q, %q) = %v, want %v", tc.settledOf, tc.pos, got, tc.want)
		}
	}
}

// Negative safety invariants for settleInbox when a reply draft or other suggestion is present: ownSend, active
// conversationHandles states, non-reply/handback/active-attempt suggestions, VisibilityExcluded, and ExternallyRouted.
func TestInboxSettleNegativeGuardsWithDrafts(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name  string
		setup func(*InboxItem)
	}{
		{"ownSend with follow-up reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Agent.SentOf = it.Last
		}},
		{"VisibilityExcluded with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.VisibilityExcluded = true
		}},
		{"externallyRouted with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.ExternalRouteOf = it.Last
		}},
		{"HandlingLooking with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Handling.State = HandlingLooking
		}},
		{"HandlingAgent with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Handling.State = HandlingAgent
		}},
		{"HandlingWaiting with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Handling.State = HandlingWaiting
		}},
		{"Agent wake pending with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Agent.Wake = true
		}},
		{"Agent deferred wake with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Agent.DeferredAt = &now
		}},
		{"Agent wake slot active with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Agent.WakeSlot = true
		}},
		{"Agent savingRetry with reply draft", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.Agent.HoldForRetry()
		}},
		{"AgentQueued without Handling", func(it *InboxItem) {
			it.Handling = nil
			it.Agent = &InboxAgent{State: AgentQueued}
		}},
		{"AgentRunning without Handling", func(it *InboxItem) {
			it.Handling = nil
			it.Agent = &InboxAgent{State: AgentRunning}
		}},
		{"SuggestReply publication pending tombstone", func(it *InboxItem) {
			it.SuggestSeq = 1
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, OnDemand: true, ReplyPublicationPending: true, Text: "示例：待发布草稿"}
		}},
		{"SuggestReply publication failed tombstone", func(it *InboxItem) {
			it.SuggestSeq = 1
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, OnDemand: true, ReplyPublicationFailed: true, Text: "示例：发布失败草稿"}
		}},
		{"SuggestTodo", func(it *InboxItem) {
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestTodo, Text: "示例：待办"}
		}},
		{"SuggestAgent", func(it *InboxItem) {
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "示例：查日志"}
		}},
		{"SuggestHandoff", func(it *InboxItem) {
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestHandoff, Text: "示例：转交", MachineID: "m1", SessionID: "s2"}
		}},
		{"SuggestConclusion", func(it *InboxItem) {
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "示例：结论"}
		}},
		{"SuggestReply handback", func(it *InboxItem) {
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Handback: true, Text: "示例：请确认方向"}
		}},
		{"SuggestReply attempt sending", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.SuggestionAttempts = []*InboxSuggestionAttempt{{Version: 2, Status: suggestionSending, Text: "示例：发送中"}}
			it.SuggestionAttempts[0].SenderStarted()
		}},
		{"SuggestReply attempt unknown", func(it *InboxItem) {
			attachReplyDraft(it, "twin")
			it.SuggestionAttempts = []*InboxSuggestionAttempt{{Version: 2, Status: suggestionUnknown, Text: "示例：状态未知"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &settleLark{groupLark: groupLark{placed: map[string]bool{}}}
			c.set(`{"messages":[{"id":"m1051","pos":"1051","sender":"丙","text":"示例：问进度"},{"id":"m1052","pos":"1052","sender":"我","text":"示例：已处理","mine":true}]}`)
			n, mu, model := settleModel(t, `{"state":"replied","reason":"已回复"}`)
			h, it := settleHub(t, c, model, false)
			h.Service.inbox.Hold()
			it.Group = nil
			tc.setup(it)
			beforeSug := record.CopySuggestion(record.CurrentSuggestion(it))
			h.Service.inbox.Release()

			h.settleAndWait()

			if len(c.asks) != 0 {
				t.Fatalf("guard bypassed: messages_around called %d times", len(c.asks))
			}
			mu.Lock()
			calls := *n
			mu.Unlock()
			if calls != 0 {
				t.Fatalf("guard bypassed: model called %d times", calls)
			}
			h.Service.inbox.Hold()
			open := it.Open()
			afterSug := record.CurrentSuggestion(it)
			h.Service.inbox.Release()
			if !open {
				t.Fatalf("item was filed despite guard")
			}
			if (beforeSug == nil) != (afterSug == nil) || beforeSug != nil && (afterSug.Kind != beforeSug.Kind || afterSug.Version != beforeSug.Version || afterSug.Text != beforeSug.Text) {
				t.Fatalf("suggestion mutated: before=%+v after=%+v", beforeSug, afterSug)
			}
		})
	}
}
