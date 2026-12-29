//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func inboxCallWithRole(t *testing.T, h http.Handler, method, path, body, role string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		r.Header.Set("X-Persona-Role", role)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func makeLarkDualConnectors(t *testing.T) (larkPlug, larkCLI *stubSenderConnector, state *struct {
	mu            sync.Mutex
	acct2Disabled bool
	botDisabled   bool
	botOutcome    connector.OutboundOutcome
	userOutcome   connector.OutboundOutcome
	userErr       error
}) {
	t.Helper()
	st := &struct {
		mu            sync.Mutex
		acct2Disabled bool
		botDisabled   bool
		botOutcome    connector.OutboundOutcome
		userOutcome   connector.OutboundOutcome
		userErr       error
	}{
		botOutcome:  connector.OutboundOutcomeSent,
		userOutcome: connector.OutboundOutcomeSent,
	}

	larkPlug = &stubSenderConnector{
		id: "lark", name: "Lark Plugin",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			st.mu.Lock()
			a2Off := st.acct2Disabled
			st.mu.Unlock()
			if req.Target != "700123456" && req.Target != "oc_example_group" {
				return connector.OutboundPrepareResult{Supported: true}, nil
			}
			canonical := ""
			resolved := req.Target
			if req.Target == "700123456" {
				canonical = "oc_example_group"
			} else {
				resolved = "700123456"
			}
			disabledCrossThread := req.ReplyInThread && strings.HasPrefix(req.ReplyTo, "om_")
			return connector.OutboundPrepareResult{
				Supported:       true,
				CanonicalTarget: canonical,
				Options: []connector.OutboundOption{
					{
						OptionKey:      "acct:1:user",
						Label:          "Alice (Personal)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: resolved,
						Disabled:       disabledCrossThread,
					},
					{
						OptionKey:         "acct:2:user",
						Label:             "Alice (Work)",
						Identity:          connector.OutboundIdentityUser,
						ChatScope:         connector.OutboundChatScopeGroup,
						ResolvedTarget:    resolved,
						Disabled:          a2Off || disabledCrossThread,
						UnavailableReason: "session expired",
					},
				},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "700888999",
				RecallAction: "outbound_send",
				Target: map[string]string{
					"conversation": "700123456",
					"account":      "2",
					"open_chat_id": "oc_example_group",
				},
			}, nil
		},
	}

	larkCLI = &stubSenderConnector{
		id: "larkcli", name: "Lark via lark-cli",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			st.mu.Lock()
			botOff := st.botDisabled
			st.mu.Unlock()
			if !strings.HasPrefix(req.Target, "oc_") {
				return connector.OutboundPrepareResult{Supported: true}, nil
			}
			var degraded []string
			for _, m := range req.Mentions {
				if !strings.HasPrefix(m.Ref, "ou_") && !strings.EqualFold(m.Ref, "all") {
					degraded = append(degraded, "@"+m.Name)
				}
			}
			hint := ""
			if len(degraded) > 0 {
				hint = "Sent as plain text via lark-cli (no real mention): " + strings.Join(degraded, ", ") + "."
			}
			botHint := hint
			if botOff {
				botHint = ""
			}
			return connector.OutboundPrepareResult{
				InlineTags: true, Supported: true,
				Options: []connector.OutboundOption{
					{OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, Disabled: botOff, UnavailableReason: "bot not in chat", Hint: botHint},
					{OptionKey: "user", Label: "Me (lark-cli)", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, Hint: hint},
				},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			st.mu.Lock()
			bo, uo, uerr := st.botOutcome, st.userOutcome, st.userErr
			st.mu.Unlock()
			if req.OptionKey == "bot" {
				return connector.OutboundSendResult{
					Outcome:      bo,
					Reason:       "bot not in chat",
					MessageRef:   "om_example_bot_1",
					RecallAction: "message_send",
					Target:       map[string]string{"chat": req.Target, "identity": "bot"},
				}, nil
			}
			if uerr != nil {
				return connector.OutboundSendResult{}, uerr
			}
			return connector.OutboundSendResult{
				Outcome:      uo,
				MessageRef:   "om_example_user_1",
				RecallAction: "message_send",
				Target:       map[string]string{"chat": req.Target, "identity": "user"},
			}, nil
		},
	}
	return larkPlug, larkCLI, st
}

func TestInboxSendersRouteLazyResolutionAndDefaultPolicy(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, connState := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["mail:1"] = &InboxItem{ID: "mail:1", Source: "mail", Kind: KindMail, Last: "u1", UpdatedAt: now, Mail: &InboxMail{AccountID: "a1", Mailbox: "INBOX", UIDs: []uint32{1}}}
	h.Service.inbox.look().Items()["doc:1"] = &InboxItem{ID: "doc:1", Source: "lark", Kind: KindDoc, Last: "d1", UpdatedAt: now, Doc: &InboxDoc{NoticeID: "n1"}}
	h.Service.inbox.look().Items()["moment:1"] = &InboxItem{ID: "moment:1", Source: "lark", Kind: KindMoment, Last: "m1", UpdatedAt: now, Moment: &InboxMoment{PostID: "p1"}}
	h.Service.inbox.look().Items()["gh:1"] = &InboxItem{ID: "gh:1", Source: "github", Kind: KindGroup, Last: "g1", UpdatedAt: now, Connector: &InboxConnector{Thread: "org/repo#1", CanReply: true}}
	h.Service.inbox.look().Items()["ro:1"] = &InboxItem{ID: "ro:1", Source: "larkcli", Kind: KindGroup, Last: "om_1", UpdatedAt: now, Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: false}}
	h.Service.inbox.look().Items()["lark:plain"] = &InboxItem{
		ID: "lark:plain", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.look().Items()["lark:topic"] = &InboxItem{
		ID: "lark:topic", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999", ThreadKind: LarkThreadTopic},
	}
	h.Service.inbox.look().Items()["lark:missingacct"] = &InboxItem{
		ID: "lark:missingacct", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 99, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.look().Items()["lark:merged"] = &InboxItem{
		ID: "lark:merged", Source: "lark", Kind: KindGroup, Last: "700998", UpdatedAt: now, MergedInto: "lark:plain",
	}
	h.Service.inbox.look().Items()["cli:plain"] = &InboxItem{
		ID: "cli:plain", Source: "larkcli", Kind: KindGroup, Last: "om_100", UpdatedAt: now,
		Connector:  &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: true},
		Suggestion: &InboxSuggestion{Version: 3, Kind: SuggestTodo, Text: "Follow up"},
	}
	h.Service.inbox.Release()

	t.Run("non-IM, read-only, and non-reply version return empty list with zero prepare calls", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/inbox/mail:1/senders",
			"/api/v1/inbox/doc:1/senders",
			"/api/v1/inbox/moment:1/senders",
			"/api/v1/inbox/gh:1/senders",
			"/api/v1/inbox/ro:1/senders",
			"/api/v1/inbox/cli:plain/senders?version=3", // version 3 is SuggestTodo, not SuggestReply
		} {
			code, out := inboxCall(t, mux, "GET", path, "")
			opts, _ := out["options"].([]any)
			if code != http.StatusOK || len(opts) != 0 {
				t.Fatalf("%s: got %d %v, want 200 []", path, code, out)
			}
		}
		if larkPlug.prepares() != 0 || larkCLI.prepares() != 0 {
			t.Fatalf("non-IM items must not trigger prepare: plug=%d cli=%d", larkPlug.prepares(), larkCLI.prepares())
		}
	})

	t.Run("lark item resolves two-phase canonical target, locks default to AccountID, and never switches accounts", func(t *testing.T) {
		code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/lark:plain/senders", "")
		if code != http.StatusOK || out["default_sender"] != "lark:acct:2:user" {
			t.Fatalf("lark:plain senders = %d %v, want default lark:acct:2:user", code, out)
		}
		opts, _ := out["options"].([]any)
		if len(opts) != 4 {
			t.Fatalf("lark:plain options = %d (%v), want 4", len(opts), opts)
		}

		// Merged item resolves survivor.
		code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:merged/senders", "")
		if code != http.StatusOK || out["default_sender"] != "lark:acct:2:user" {
			t.Fatalf("lark:merged senders = %d %v", code, out)
		}

		// Disabled account stays default (never silently switches to acct:1 or bot).
		connState.mu.Lock()
		connState.acct2Disabled = true
		connState.mu.Unlock()
		code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:plain/senders", "")
		if code != http.StatusOK || out["default_sender"] != "lark:acct:2:user" {
			t.Fatalf("disabled account default = %d %v, want lark:acct:2:user", code, out)
		}
		connState.mu.Lock()
		connState.acct2Disabled = false
		connState.mu.Unlock()

		// Missing account yields empty default (never switches to another account).
		code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:missingacct/senders", "")
		if code != http.StatusOK {
			t.Fatalf("missingacct senders = %d %v", code, out)
		}
		if def, _ := out["default_sender"].(string); def != "" {
			t.Fatalf("missingacct default_sender = %q, want empty", def)
		}

		// Topic item disables cross-channel phase-2 larkcli options.
		code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:topic/senders", "")
		if code != http.StatusOK {
			t.Fatalf("lark:topic senders = %d %v", code, out)
		}
		for _, raw := range out["options"].([]any) {
			m, _ := raw.(map[string]any)
			if m["connector"] == "larkcli" && m["disabled"] != true {
				t.Fatalf("topic cross-channel larkcli option must be disabled: %v", m)
			}
		}
	})

	t.Run("larkcli item honors outbound identity and never auto-promotes disabled bot to user", func(t *testing.T) {
		connState.mu.Lock()
		connState.botDisabled = true
		connState.mu.Unlock()
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "bot"); err != nil {
			t.Fatal(err)
		}
		code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/cli:plain/senders", "")
		if code != http.StatusOK || out["default_sender"] != "larkcli:bot" {
			t.Fatalf("disabled bot default = %d %v, want larkcli:bot", code, out)
		}
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/cli:plain/senders", "")
		if code != http.StatusOK || out["default_sender"] != "larkcli:user" {
			t.Fatalf("user identity default = %d %v, want larkcli:user", code, out)
		}
	})

	t.Run("answer-only device gets 403 and missing item gets 404", func(t *testing.T) {
		if code, _ := inboxCallWithRole(t, mux, "GET", "/api/v1/inbox/lark:plain/senders", "", "answer"); code != http.StatusForbidden {
			t.Fatalf("answer-only senders = %d, want 403", code)
		}
		if code, _ := inboxCall(t, mux, "GET", "/api/v1/inbox/does-not-exist/senders", ""); code != http.StatusNotFound {
			t.Fatalf("missing item senders = %d, want 404", code)
		}
	})
}

func TestInboxSuggestionSelectedSenderDispatchRetryAndGuards(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, connState := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["lark:s1"] = &InboxItem{
		ID: "lark:s1", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "Hi @Alice and @Bob", ToneCard: proto.ToneCardRef{ID: "tc_00000000000000f3", Version: 2},
			Mentions: []InboxMention{{ID: "ou_alice_1", Name: "Alice"}, {ID: "700111", Name: "Bob"}},
		},
	}
	h.Service.inbox.look().Items()["lark:s2"] = &InboxItem{
		ID: "lark:s2", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "Plugin mention @Alice and @Bob",
			Mentions: []InboxMention{{ID: "ou_alice_1", Name: "Alice"}, {ID: "700111", Name: "Bob"}},
		},
	}
	h.Service.inbox.look().Items()["lark:unknown"] = &InboxItem{
		ID: "lark:unknown", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark:       &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Uncertain"},
	}
	h.Service.inbox.look().Items()["mail:s1"] = &InboxItem{
		ID: "mail:s1", Source: "mail", Kind: KindMail, Last: "u1", UpdatedAt: now,
		Mail:       &InboxMail{AccountID: "a1", Mailbox: "INBOX", UIDs: []uint32{1}},
		Suggestion: &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Mail reply"},
	}
	h.Service.inbox.Release()

	t.Run("answer-only, unknown/disabled sender, non-IM, and non-confirm reject fail-closed without mutating attempts", func(t *testing.T) {
		connState.mu.Lock()
		connState.acct2Disabled = true
		connState.mu.Unlock()
		defer func() { connState.mu.Lock(); connState.acct2Disabled = false; connState.mu.Unlock() }()

		if code, _ := inboxCallWithRole(t, mux, "POST", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`, "answer"); code != http.StatusForbidden {
			t.Fatalf("answer-only confirm with selected_sender = %d, want 403", code)
		}
		for _, tc := range []struct{ name, path, body string }{
			{"unknown sender", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"confirm","selected_sender":"evil:user"}`},
			{"disabled sender", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`},
			{"non-confirm action", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"reject","selected_sender":"larkcli:user"}`},
			{"non-IM mail item", "/api/v1/inbox/mail:s1/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`},
			{"structured changes", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"confirm","changes":[{"ref":"r1","field":"Status","value":"Done"}],"selected_sender":"larkcli:user"}`},
		} {
			if code, out := inboxCall(t, mux, "POST", tc.path, tc.body); code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" || out["delivered"] != "none" || out["retryable"] != false {
				t.Fatalf("%s: got %d %v, want 400 invalid_sender_selection", tc.name, code, out)
			}
		}
		h.Service.inbox.Hold()
		attempts := len(h.Service.inbox.look().Items()["lark:s1"].SuggestionAttempts)
		h.Service.inbox.Release()
		if attempts != 0 || len(larkCLI.sentList()) != 0 || len(larkPlug.sentList()) != 0 {
			t.Fatalf("rejected confirms mutated state: attempts=%d cli=%d plug=%d", attempts, len(larkCLI.sentList()), len(larkPlug.sentList()))
		}
	})

	t.Run("refused attempt is retryable with switched selected_sender and settles SentAsUser", func(t *testing.T) {
		connState.mu.Lock()
		connState.botOutcome = connector.OutboundOutcomeRefused
		connState.mu.Unlock()
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:bot"}`); code != http.StatusBadGateway || out["delivered"] != "none" || out["retryable"] != true {
			t.Fatalf("refused suggestion confirm = %d %v", code, out)
		}
		if len(larkCLI.sentList()) != 1 || len(larkPlug.sentList()) != 0 {
			t.Fatalf("refused must not fall back: cli=%d plug=%d", len(larkCLI.sentList()), len(larkPlug.sentList()))
		}
		h.Service.inbox.Hold() // the same text suggested again with another card: the confirmed attempt keeps its own
		h.Service.inbox.look().Items()["lark:s1"].Suggestion.ToneCard = proto.ToneCardRef{ID: "tc_00000000000000f9", Version: 1}
		h.Service.inbox.Release()
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:s1/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusOK {
			t.Fatalf("switched suggestion confirm = %d %v", code, out)
		}
		sent := larkCLI.sentList()
		if len(sent) != 2 || sent[0].RequestKey != sent[1].RequestKey || sent[1].Target != "oc_example_group" ||
			sent[1].OptionKey != "user" || sent[1].ReplyTo != "" || sent[1].Text != `Hi <at user_id="ou_alice_1">Alice</at> and @Bob` {
			t.Fatalf("switched suggestion reqs = %+v", sent)
		}
		lastRow, lt := st.lastAudit()
		if lastRow.Connector != "larkcli" || lastRow.Action != "message_send" || lastRow.MessageRef != "om_example_user_1" ||
			lt["kind"] != "user_direct" || lt["surface"] != inboxSurfaceSuggestion || lt["selected_sender"] != "larkcli:user" || lt["outcome"] != "sent" || lastRow.Authored != "model" ||
			lastRow.ToneCard != "tc_00000000000000f3" || lastRow.ToneCardVersion != 2 || st.audit[len(st.audit)-2].ToneCard != "" { // the suggestion's card (#28985); the bot's attempt none
			t.Fatalf("suggestion SentAsUser row = %+v let_through=%v", lastRow, lt)
		}
	})

	t.Run("same-channel plugin suggestion keeps XML-free text, surviving structured mentions, and native reply_to", func(t *testing.T) {
		code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:s2/suggestion",
			`{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`)
		if code != http.StatusOK {
			t.Fatalf("plugin suggestion confirm = %d %v", code, out)
		}
		plugSent := larkPlug.sentList()
		if len(plugSent) != 1 {
			t.Fatalf("plug sent = %d, want 1", len(plugSent))
		}
		got := plugSent[0]
		if got.Target != "700123456" || got.OptionKey != "acct:2:user" || got.ReplyTo != "700999" ||
			got.Text != "Plugin mention @Alice and @Bob" || len(got.Mentions) != 2 {
			t.Fatalf("plugin suggestion req = %+v", got)
		}
		lastRow, _ := st.lastAudit()
		var target map[string]string
		_ = json.Unmarshal(lastRow.Target, &target)
		if lastRow.Connector != "lark" || lastRow.Action != "outbound_send" || lastRow.MessageRef != "700888999" ||
			target["conversation"] != "700123456" || target["account"] != "2" || lastRow.ToneCard != "" || lastRow.ToneCardVersion != 0 { // no card
			t.Fatalf("plugin suggestion SentAsUser row = %+v target=%v", lastRow, target)
		}
	})

	t.Run("unknown attempt stays locked against switching selected_sender", func(t *testing.T) {
		connState.mu.Lock()
		connState.userErr = errors.New("connection reset")
		connState.mu.Unlock()
		defer func() { connState.mu.Lock(); connState.userErr = nil; connState.mu.Unlock() }()

		beforePlug := len(larkPlug.sentList())
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:unknown/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusBadGateway || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" {
			t.Fatalf("unknown suggestion confirm = %d %v", code, out)
		}
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:unknown/suggestion", `{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`); code != http.StatusBadGateway || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" {
			t.Fatalf("switched confirm while unknown = %d %v", code, out)
		}
		if len(larkPlug.sentList()) != beforePlug {
			t.Fatalf("unknown suggestion allowed second send on switched connector")
		}
	})

	t.Run("advisory suggestion strips telemetry_lint_report on wire and persists raw hard_blocks in sent_as_user", func(t *testing.T) {
		setSettings(t, h.Service, func(v *Settings) { m := proto.OutboundVoiceGateModeAdvisory; v.OutboundVoiceGate = &m })
		const draft = "要不我直接帮你把配置改掉" // i18n-ignore: Chinese unprompted-commitment fixture
		h.Service.inbox.Hold()
		it := &InboxItem{ID: "lark:adv", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now, Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"}, Agent: &InboxAgent{MachineID: "server", SessionID: "s_adv"}}
		h.Service.inbox.look().Items()["lark:adv"] = it
		h.Service.inbox.Release()
		if _, err := h.Service.toolInboxSuggest(context.Background(), "s_adv", json.RawMessage(`{"kind":"reply","text":"`+draft+`"}`)); err != nil {
			t.Fatalf("inbox_suggest err = %v", err)
		}
		h.Service.inbox.Hold()
		live := h.Service.inbox.look().Items()["lark:adv"]
		listedItem := live.Listed()
		sameIgnoringTelemetry := live.Suggestion != nil && live.SamePendingReply(&InboxSuggestion{Version: 99, Kind: SuggestReply, Text: draft, SourceOf: live.Suggestion.SourceOf, MailTarget: live.Suggestion.MailTarget, Owner: live.Suggestion.Owner})
		h.Service.inbox.Release()
		wireJSON, _ := json.Marshal(listedItem)
		if listedItem.Suggestion == nil || listedItem.Suggestion.LintReport == nil || len(listedItem.Suggestion.LintReport.HardBlocks) != 0 ||
			len(listedItem.Suggestion.LintReport.SoftHints) == 0 || listedItem.Suggestion.TelemetryLintReport != nil ||
			strings.Contains(string(wireJSON), "telemetry_lint_report") || !sameIgnoringTelemetry {
			t.Fatalf("advisory listed=%+v same=%v wire=%s", listedItem.Suggestion, sameIgnoringTelemetry, wireJSON)
		}
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:adv/suggestion", `{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`); code != http.StatusOK {
			t.Fatalf("advisory suggestion confirm = %d %v", code, out)
		}
		lastRow, _ := st.lastAudit()
		if lastRow.LintHits == nil || len(lastRow.LintHits.HardBlocks) == 0 || lastRow.LintHits.HardBlocks[0].Code != proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT {
			t.Fatalf("advisory suggestion SentAsUser.LintHits must keep raw hard_blocks: %+v", lastRow.LintHits)
		}
	})
}

func TestInboxReplySelectedSenderDispatchAndLegacyCompat(t *testing.T) {
	h, st, legacyCLI, _ := outboundTestHub(t)
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	// Keep legacyCLI for selected_sender=="" compatibility and add outbound connectors.
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["lark:r1"] = &InboxItem{
		ID: "lark:r1", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now, HandedDrafts: []string{"Can we move the call to Friday?"},
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.look().Items()["mail:r1"] = &InboxItem{
		ID: "mail:r1", Source: "mail", Kind: KindMail, Last: "u1", UpdatedAt: now,
		Mail: &InboxMail{AccountID: "a1", Mailbox: "INBOX", UIDs: []uint32{1}},
	}
	h.Service.inbox.Release()

	t.Run("guards: answer-only 403, invalid/non-IM/changes 400, expected_sender_identity 409", func(t *testing.T) {
		if code, _ := inboxCallWithRole(t, mux, "POST", "/api/v1/inbox/lark:r1/reply",
			`{"text":"hi","selected_sender":"larkcli:user"}`, "answer"); code != http.StatusForbidden {
			t.Fatalf("answer-only reply with selected_sender = %d, want 403", code)
		}
		for _, tc := range []struct {
			name, path, body string
		}{
			{"unknown sender", "/api/v1/inbox/lark:r1/reply", `{"text":"hi","selected_sender":"evil:user"}`},
			{"non-IM mail", "/api/v1/inbox/mail:r1/reply", `{"text":"hi","selected_sender":"larkcli:user"}`},
			{"with changes", "/api/v1/inbox/lark:r1/reply", `{"text":"hi","changes":[{"ref":"r1","field":"Status","value":"Done"}],"selected_sender":"larkcli:user"}`},
		} {
			code, out := inboxCall(t, mux, "POST", tc.path, tc.body)
			if code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" || out["delivered"] != "none" || out["retryable"] != false {
				t.Fatalf("%s: got %d %v, want 400 invalid_sender_selection", tc.name, code, out)
			}
		}
		// expected_sender_identity mismatch against chosen option identity -> 409 outbound_sender_changed.
		code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:r1/reply",
			`{"text":"hi","selected_sender":"larkcli:user","expected_sender_identity":"bot"}`)
		if code != http.StatusConflict || out["code"] != "outbound_sender_changed" {
			t.Fatalf("expected_sender_identity mismatch = %d %v, want 409", code, out)
		}
		if len(larkCLI.sentList()) != 0 || len(larkPlug.sentList()) != 0 {
			t.Fatalf("guards failed to block transport")
		}
	})

	t.Run("valid selected_sender dispatches cross-channel and records inbox_reply SentAsUser", func(t *testing.T) {
		code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:r1/reply",
			`{"text":"Manual cross-channel reply","client_id":"6f1c2b9e-4d3a-4c5b-8e7f-0a1b2c3d4e51","selected_sender":"larkcli:user"}`)
		if code != http.StatusOK || out["done_by"] != "replied" {
			t.Fatalf("reply with selected_sender = %d %v", code, out)
		}
		sent := larkCLI.sentList()
		if len(sent) != 1 || sent[0].Target != "oc_example_group" || sent[0].OptionKey != "user" || sent[0].ReplyTo != "" {
			t.Fatalf("reply outbound req = %+v", sent)
		}
		lastRow, lt := st.lastAudit()
		if lt["kind"] != "user_direct" || lt["surface"] != inboxSurfaceReply || lt["selected_sender"] != "larkcli:user" || lt["outcome"] != "sent" || lastRow.Authored != "owner" ||
			lastRow.ToneCard != "" || lastRow.ToneCardVersion != 0 {
			t.Fatalf("reply SentAsUser let_through = %v, authored %q, card %q", lt, lastRow.Authored, lastRow.ToneCard)
		}
		// Made from a handed draft: its card (#28985); a tone adaptation's text as it came back: the adaptation's card.
		h.Service.ownerstyle().SetTone(func(context.Context, assistantwire.TonePlace) assistantwire.ToneResolution {
			return assistantwire.ToneResolution{Card: &assistantwire.ToneCard{ID: "tc_00000000000000e3", Version: 4}, Block: `<tone-card name="mine">short</tone-card>`}
		})
		const adapted = "I can review the release plan for next week and share what I think before the Friday meeting."
		h.Service.ownerstyle().UseToneModel(&fakeToneModel{fn: func(context.Context, ai.Request) (ai.Reply, error) { return ai.Reply{Text: adapted}, nil }})
		if rec, out := postToneAdapt(t, h.Service, `{"text":"Persona can review the release plan for next week and share what it thinks before the Friday meeting.","from_identity":"bot","to_identity":"user","locale":"en"}`,
			map[string]string{RoleHeader: roleFull, assistantwire.DeviceIDHeader: "dev_web_1"}); rec.Code != http.StatusOK || out["text"] != adapted {
			t.Fatalf("adapt: %d %v", rec.Code, out)
		}
		for id, c := range map[string]struct {
			text string
			card proto.ToneCardRef
		}{"lark:r2": {"Can we move the call to Friday afternoon?", proto.ToneCardRef{ID: "tc_00000000000000f6", Version: 1}}, "lark:r3": {adapted, proto.ToneCardRef{ID: "tc_00000000000000e3", Version: 4}}} {
			h.Service.inbox.Hold()
			h.Service.inbox.look().Items()[id] = &InboxItem{ID: id, Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now, Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"}}
			h.Service.inbox.look().Items()[id].HandedDrafts, h.Service.inbox.look().Items()[id].HandedCards = outboundvoice.HandDraftWith(nil, nil, "Can we move the call to Friday?", proto.ToneCardRef{ID: "tc_00000000000000f6", Version: 1})
			h.Service.inbox.Release()
			if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/"+id+"/reply", fmt.Sprintf(`{"text":%q,"selected_sender":"larkcli:user"}`, c.text)); code != http.StatusOK {
				t.Fatalf("%s: %d %v", id, code, out)
			}
			if row, _ := st.lastAudit(); row.ToneCard != c.card.ID || row.ToneCardVersion != c.card.Version {
				t.Fatalf("%s: card %q v%d", id, row.ToneCard, row.ToneCardVersion)
			}
		}
	})

	t.Run("empty selected_sender preserves legacy connectorReply path", func(t *testing.T) {
		h.in.conns = []connector.Connector{legacyCLI}
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()["cli:legacy"] = &InboxItem{
			ID: "cli:legacy", Source: "larkcli", Kind: KindGroup, Last: "om_1", UpdatedAt: now,
			Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: true},
		}
		h.Service.inbox.Release()
		code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/cli:legacy/reply", `{"text":"Legacy path"}`)
		if code != http.StatusOK || out["done_by"] != "replied" || len(legacyCLI.got) != 1 || legacyCLI.got[0].Text != "Legacy path" {
			t.Fatalf("legacy reply = %d %v got=%+v", code, out, legacyCLI.got)
		}
	})
}

func TestInboxHandoffCardSelectedSender(t *testing.T) {
	h, _, it := handoffHub(t)
	st := &outboundMemoryStore{inboxMemStore: h.st}
	h.Service.setStore(func() Store { return st })
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}

	h.Service.inbox.Hold()
	it.Lark = &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"}
	it.Suggestion = &InboxSuggestion{
		Version:      1,
		Kind:         SuggestReply,
		Text:         "Quote will arrive Friday.",
		Conversation: &SessionRef{MachineID: "server", SessionID: "m1"},
		ToneCard:     proto.ToneCardRef{ID: "tc_00000000000000f4", Version: 5},
	}
	h.Service.inbox.Release()

	mux := h.routes()
	// Invalid selected_sender fails closed without closing item or notifying m1.
	code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/"+it.ID+"/suggestion",
		`{"version":1,"action":"confirm","selected_sender":"evil:user"}`)
	if code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
		t.Fatalf("invalid handoff selected_sender = %d %v", code, out)
	}
	if len(larkCLI.sentList()) != 0 {
		t.Fatalf("invalid handoff confirm called transport")
	}

	// Valid selected_sender dispatches via InboxOutboundSend, records handoff_card surface, closes item, notifies m1.
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/"+it.ID+"/suggestion",
		`{"version":1,"action":"confirm","text":"Quote will arrive Friday morning.","selected_sender":"larkcli:user"}`)
	if code != http.StatusOK || out["done_by"] != "replied" {
		t.Fatalf("handoff confirm with selected_sender = %d %v", code, out)
	}
	sent := larkCLI.sentList()
	if len(sent) != 1 || sent[0].Target != "oc_example_group" || sent[0].OptionKey != "user" {
		t.Fatalf("handoff outbound req = %+v", sent)
	}
	lastRow, lt := st.lastAudit()
	if lt["kind"] != "user_direct" || lt["surface"] != inboxSurfaceHandoff || lt["selected_sender"] != "larkcli:user" || lt["outcome"] != "sent" ||
		lastRow.Authored != "model_edited" || lastRow.ToneCard != "tc_00000000000000f4" || lastRow.ToneCardVersion != 5 { // the suggestion, edited (#28305), with its card (#28985)
		t.Fatalf("handoff SentAsUser let_through = %v, authored %q, card %q", lt, lastRow.Authored, lastRow.ToneCard)
	}
	toldMain(t, h, "Quote will arrive Friday morning.")
}

type taskCardOutboundStore struct {
	*outboundMemoryStore
	pmu   sync.Mutex
	plans map[string]db.TaskPlanRow
}

func (s *taskCardOutboundStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if s.plans == nil {
		s.plans = map[string]db.TaskPlanRow{}
	}
	s.plans[p.ID] = p
	return nil
}

func (s *taskCardOutboundStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &p, nil
}

func (s *taskCardOutboundStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *taskCardOutboundStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	return memPlansByID(s.plans, ids), nil
}

func (s *taskCardOutboundStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, _ time.Time) (bool, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State, p.Tasks = to, tasks
	s.plans[id] = p
	return true, nil
}

func (s *taskCardOutboundStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	for i := len(s.feed) - 1; i >= 0; i-- {
		if s.feed[i].ID == id {
			r := s.feed[i]
			return &r, nil
		}
	}
	return nil, nil
}

func (s *taskCardOutboundStore) MarkFeedSent(_ context.Context, kind, ref string, at time.Time, patch json.RawMessage) ([]db.FeedRow, error) {
	s.imu.Lock()
	defer s.imu.Unlock()
	var p map[string]any
	_ = json.Unmarshal(patch, &p)
	var changed []db.FeedRow
	for i := range s.feed {
		r := &s.feed[i]
		if r.Kind != kind || r.Ref != ref || r.At.After(at) {
			continue
		}
		var body map[string]any
		_ = json.Unmarshal(r.Body, &body)
		if body == nil {
			body = map[string]any{}
		}
		if _, already := body["sent_at"]; already {
			continue
		}
		for k, v := range p {
			body[k] = v
		}
		r.Body, _ = json.Marshal(body)
		changed = append(changed, *r)
	}
	return changed, nil
}

// The AI twin writes with its first message's card until the owner's override for its item rides its slot, and with it
// again once that override is removed: its reply suggestion and its message_send name the same card (#28985). After a
// restart forgot the note, a suggestion keeps the first message's card the item keeps.
func TestTwinOverrideCardForSuggestionsAndSends(t *testing.T) {
	h, st, _, it := outboundTestHub(t)
	ctx, yes, first, override := context.Background(), true, proto.ToneCardRef{ID: "tc_00000000000000f1", Version: 3}, proto.ToneCardRef{ID: "tc_00000000000000b2", Version: 1}
	styleFleet(h.Service, "server", proto.Session{SessionID: "s1", Origin: OriginInbox, OriginRef: it.ID})
	h.Service.inbox.Hold()
	it.Agent.ToneCard = first
	h.Service.inbox.Release()
	if err := st.PutSetting(ctx, outboundIdentityKey, "user"); err != nil {
		t.Fatal(err)
	}
	place, _, _, _ := h.Service.twinPlace("s1", true)
	for i, want := range []proto.ToneCardRef{override, first, first} {
		switch i {
		case 0:
			storeToneSentinels(h.Service, assistantwire.ToneBinding{Conversation: place.Conversation, Card: "tc_00000000000000b2"})
		case 1: // removed: the note the earlier set made stays until the twin's next message
			storeToneSentinels(h.Service)
			h.Service.tonecards().Spoke("s1", override)
		case 2: // a restart: nothing noted, no message since
			storeToneSentinels(h.Service)
		}
		if i < 2 {
			if err := h.Service.call(ctx, "server", DeviceAssistantSend, map[string]any{"session_id": "s1", "text": "Wake up."}, nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := suggestTool(t, h, fmt.Sprintf(`{"kind":"reply","text":"Suggested reply %d."}`, i)); err != nil || it.Suggestion == nil || it.Suggestion.ToneCard != want {
			t.Fatalf("%d: suggestion %v %+v (place %+v)", i, err, it.Suggestion, place)
		}
		card, done := startMessageSendCard(t, h.Service, "server", "s1", fmt.Sprintf(`{"channel":"larkcli","target":"oc_example_group","text":"Sent %d.","idempotency_key":"twin-%d"}`, i, i))
		if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
			t.Fatal(err)
		}
		if i == 2 { // the send reads only what the prompt was noted to carry: none after a restart until a message
			want = proto.ToneCardRef{}
		}
		if res := <-done; res.err != nil || len(st.audit) != i+1 || st.audit[i].ToneCard != want.ID || st.audit[i].ToneCardVersion != want.Version {
			t.Fatalf("%d: message_send %v %+v", i, res.err, st.audit)
		}
	}
}

func TestInboxTaskDraftCardSelectedSender(t *testing.T) {
	base := &outboundMemoryStore{inboxMemStore: newInboxMemStore()}
	st := &taskCardOutboundStore{outboundMemoryStore: base}
	s, f := newTaskServiceOn(t, st)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	h := &inboxHub{Service: s, f: f, in: in, st: base.inboxMemStore}
	h.Service.inboxReady(context.Background())
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	todo := startedTask(t, s, f)
	it := &InboxItem{
		ID: "lark:card1", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: time.Now().UTC(),
		Lark:  &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Agent: &InboxAgent{State: AgentRunning, SessionID: "s1", TodoID: todo.ID, ToneCard: proto.ToneCardRef{ID: "tc_00000000000000f1", Version: 3}},
	}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()

	mux := h.routes()
	draft(t, h, "Fix is live, please verify.")
	list := cards(t, h, time.Time{})
	if len(list) != 1 {
		t.Fatalf("draft cards = %+v, want 1", list)
	}
	card := list[0]

	// Invalid selected_sender fails closed without marking the card sent or calling transport.
	badBody, _ := json.Marshal(map[string]any{"text": "Fix is live, please verify.", "card": card.ID, "selected_sender": "evil:user"})
	code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/"+it.ID+"/reply", string(badBody))
	if code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
		t.Fatalf("invalid card selected_sender = %d %v", code, out)
	}
	if cardSentAt(cards(t, h, time.Time{})[0]) != nil || len(larkCLI.sentList()) != 0 {
		t.Fatalf("invalid card reply marked sent or called transport")
	}

	// Valid selected_sender sends via InboxOutboundSend, marks card sent, records task_draft surface.
	goodBody, _ := json.Marshal(map[string]any{"text": "Fix is live, please verify (owner edit).", "card": card.ID, "selected_sender": "larkcli:user"})
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/"+it.ID+"/reply", string(goodBody))
	if code != http.StatusOK || out["done_by"] != "replied" {
		t.Fatalf("card reply with selected_sender = %d %v", code, out)
	}
	if len(larkCLI.sentList()) != 1 || cardSentAt(cards(t, h, time.Time{})[0]) == nil {
		t.Fatalf("card reply did not send or mark card sent: sent=%d", len(larkCLI.sentList()))
	}
	lastRow, lt := st.lastAudit()
	if lt["kind"] != "user_direct" || lt["surface"] != inboxSurfaceTaskDraft || lt["selected_sender"] != "larkcli:user" || lt["outcome"] != "sent" ||
		lastRow.Authored != "model_edited" || lastRow.ToneCard != "tc_00000000000000f1" || lastRow.ToneCardVersion != 3 { // the card's draft, edited (#28305), with the twin's card (#28985)
		t.Fatalf("task_draft SentAsUser let_through = %v, authored %q, card %q", lt, lastRow.Authored, lastRow.ToneCard)
	}

	// Repeat with same card ID is idempotent (zero second send).
	code, _ = inboxCall(t, mux, "POST", "/api/v1/inbox/"+it.ID+"/reply", string(goodBody))
	if code != http.StatusOK || len(larkCLI.sentList()) != 1 {
		t.Fatalf("repeat card reply sent again: code=%d sent=%d", code, len(larkCLI.sentList()))
	}
}

func TestInboxLegacyReplyPolicyPassthroughWithSelectedSender(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	it := &InboxItem{
		ID: "lark:rp1", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Preview: "Please confirm ETA",
		Lark:    &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Agent:   &InboxAgent{State: AgentDrafted, Draft: "ETA is tomorrow morning."},
	}
	replyPolicyReview8OrdinaryItemLegacy(h, it)
	it.Suggestion = &InboxSuggestion{
		Version:           1,
		Kind:              SuggestReply,
		Text:              "ETA is tomorrow morning.",
		ReplyCategory:     "ordinary_coordination",
		ReplyMode:         "owner_draft",
		ReplyClassifiedOf: it.ReplyClassifiedOf,
		ReplyPolicyRev:    it.ReplyPolicyRev,
		ReplyReviewed:     it.ReplyReviewed,
		SourceOf:          record.SuggestionReplyTarget(it),
		ToneCard:          proto.ToneCardRef{ID: "tc_00000000000000f5", Version: 4},
	}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()

	mux := h.routes()
	// 1) Invalid selected_sender through /reply -> routeLegacyReplyConfirmation -> actOnSuggestion fails closed 400.
	codeBad, outBad := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:rp1/reply",
		`{"text":"ETA is tomorrow morning.","selected_sender":"evil:user"}`)
	if codeBad != http.StatusBadRequest || outBad["code"] != "invalid_sender_selection" {
		t.Fatalf("invalid selected_sender on policy mirror = %d %v, want 400 invalid_sender_selection", codeBad, outBad)
	}
	if len(larkCLI.sentList()) != 0 {
		t.Fatalf("invalid selected_sender on policy mirror called transport")
	}

	// 2) Valid selected_sender flows through routeLegacyReplyConfirmation -> actOnSuggestion -> InboxOutboundSend.
	code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:rp1/reply",
		`{"text":"ETA is tomorrow morning.","selected_sender":"larkcli:user"}`)
	if code != http.StatusOK {
		t.Fatalf("policy mirror /reply with selected_sender = %d %v", code, out)
	}
	sent := larkCLI.sentList()
	if len(sent) != 1 || sent[0].Target != "oc_example_group" || sent[0].OptionKey != "user" {
		t.Fatalf("policy mirror outbound req = %+v", sent)
	}
	lastRow, lt := st.lastAudit()
	if lt["kind"] != "user_direct" || lt["surface"] != inboxSurfaceReply || lt["selected_sender"] != "larkcli:user" || lt["outcome"] != "sent" || lastRow.Authored != "model" ||
		lastRow.ToneCard != "tc_00000000000000f5" || lastRow.ToneCardVersion != 4 {
		t.Fatalf("policy mirror SentAsUser let_through = %v, authored %q, card %q (the suggestion's, #28305, #28985)", lt, lastRow.Authored, lastRow.ToneCard)
	}
}

func inboxCallWithHeaders(t *testing.T, h http.Handler, method, path, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestInboxOwnFullDeviceHeaderEnforcement(t *testing.T) {
	h, _, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["lark:dev1"] = &InboxItem{
		ID: "lark:dev1", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark:       &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Device check"},
	}
	h.Service.inbox.Release()

	rejectedHeaders := []struct {
		name string
		hdrs map[string]string
	}{
		{"hub master or pairing token (full without DeviceIDHeader)", map[string]string{RoleHeader: roleFull}},
		{"extension claiming full device", map[string]string{RoleHeader: roleFull, assistantwire.DeviceIDHeader: "dev_phone", ExtensionHeader: "example"}},
		{"extension without RoleHeader", map[string]string{ExtensionHeader: "example"}},
		{"answer-only device", map[string]string{RoleHeader: "answer", assistantwire.DeviceIDHeader: "dev_watch"}},
	}
	for _, tc := range rejectedHeaders {
		if code, _ := inboxCallWithHeaders(t, mux, "GET", "/api/v1/inbox/lark:dev1/senders", "", tc.hdrs); code != http.StatusForbidden {
			t.Fatalf("%s GET /senders = %d, want 403", tc.name, code)
		}
		if code, _ := inboxCallWithHeaders(t, mux, "POST", "/api/v1/inbox/lark:dev1/reply", `{"text":"hi","selected_sender":"larkcli:user"}`, tc.hdrs); code != http.StatusForbidden {
			t.Fatalf("%s POST /reply with selected_sender = %d, want 403", tc.name, code)
		}
		if code, _ := inboxCallWithHeaders(t, mux, "POST", "/api/v1/inbox/lark:dev1/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`, tc.hdrs); code != http.StatusForbidden {
			t.Fatalf("%s POST /suggestion with selected_sender = %d, want 403", tc.name, code)
		}
	}
	if len(larkCLI.sentList()) != 0 || len(larkPlug.sentList()) != 0 {
		t.Fatalf("non-device credentials reached transport")
	}

	// Registered full user device with DeviceIDHeader passes cleanly.
	phoneHdrs := map[string]string{RoleHeader: roleFull, assistantwire.DeviceIDHeader: "dev_phone"}
	if code, out := inboxCallWithHeaders(t, mux, "GET", "/api/v1/inbox/lark:dev1/senders", "", phoneHdrs); code != http.StatusOK || out["default_sender"] != "lark:acct:2:user" {
		t.Fatalf("registered full device GET /senders = %d %v", code, out)
	}
	if code, out := inboxCallWithHeaders(t, mux, "POST", "/api/v1/inbox/lark:dev1/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`, phoneHdrs); code != http.StatusOK {
		t.Fatalf("registered full device POST /suggestion = %d %v", code, out)
	}
}

func TestInboxOutboundMentionSmugglingProseOnlyAndConflicts(t *testing.T) {
	h, _, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["lark:at1"] = &InboxItem{
		ID: "lark:at1", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark:       &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "OK"},
	}
	h.Service.inbox.look().Items()["lark:conflict"] = &InboxItem{
		ID: "lark:conflict", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version:  1,
			Kind:     SuggestReply,
			Text:     "Hi @Alice",
			Mentions: []InboxMention{{ID: "ou_alice_1", Name: "Alice"}, {ID: "ou_alice_2", Name: "Alice"}},
		},
	}
	h.Service.inbox.look().Items()["lark:cf_name"] = &InboxItem{
		ID: "lark:cf_name", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version:  1,
			Kind:     SuggestReply,
			Text:     "Hi @Ali\u200bce",
			Mentions: []InboxMention{{ID: "ou_alice_1", Name: "Ali\u200bce"}},
		},
	}
	proseMsg := "Hi @Alice, see `@Bob`, [doc](https://example.com/@Bob), https://example.com/@Bob, user@Bob.example.com, @Bobhttps://example.com, @allhttps://example.com\n```\n@Bob\n```"
	h.Service.inbox.look().Items()["lark:prose_cli"] = &InboxItem{
		ID: "lark:prose_cli", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: proseMsg,
			Mentions: []InboxMention{
				{ID: "ou_alice_1", Name: "Alice"},
				{ID: "ou_bob_1", Name: "Bob"},
				{ID: "all", Name: "all"},
				{ID: "ou_carol_1", Name: "Carol"},
			},
		},
	}
	h.Service.inbox.look().Items()["lark:prose_plug"] = &InboxItem{
		ID: "lark:prose_plug", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: proseMsg,
			Mentions: []InboxMention{
				{ID: "ou_alice_1", Name: "Alice"},
				{ID: "ou_bob_1", Name: "Bob"},
				{ID: "all", Name: "all"},
				{ID: "ou_carol_1", Name: "Carol"},
			},
		},
	}
	h.Service.inbox.look().Items()["lark:url_adj"] = &InboxItem{
		ID: "lark:url_adj", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "@Alicehttps://example.com and @allhttps://example.com",
			Mentions: []InboxMention{{ID: "ou_alice_1", Name: "Alice"}, {ID: "all", Name: "all"}},
		},
	}
	h.Service.inbox.Release()

	// 1) Raw <at ...> XML smuggling rejected fail-closed on both /suggestion and /reply for both larkcli and plugin.
	for _, rawText := range []string{
		`<at user_id="all">OK</at>`,
		"`<at user_id=\"all\">OK</at>`",
		`<at user_id="700111">Bob</at>`,
		`hello </AT>`,
	} {
		sBody, _ := json.Marshal(map[string]any{"version": 1, "action": "confirm", "text": rawText, "selected_sender": "larkcli:user"})
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:at1/suggestion", string(sBody)); code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
			t.Fatalf("raw <at> suggestion (%q) = %d %v, want 400", rawText, code, out)
		}
		rBody, _ := json.Marshal(map[string]any{"text": rawText, "selected_sender": "lark:acct:2:user"})
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:at1/reply", string(rBody)); code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
			t.Fatalf("raw <at> reply (%q) = %d %v, want 400", rawText, code, out)
		}
	}
	// 2) Conflicting same-Name different-Ref and unicode.Cf control runes in mention names rejected fail-closed.
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:conflict/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
		t.Fatalf("conflicting mentions = %d %v, want 400", code, out)
	}
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:cf_name/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
		t.Fatalf("unicode.Cf mention name = %d %v, want 400", code, out)
	}
	if len(larkCLI.sentList()) != 0 || len(larkPlug.sentList()) != 0 {
		t.Fatalf("smuggled/conflicting mentions reached transport")
	}

	// 3) Single-pass prose scanner skips code/links/URLs/emails, preserves full-text URL boundary, and prunes unmentioned mentions.
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:prose_cli/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusOK {
		t.Fatalf("prose_cli confirm = %d %v", code, out)
	}
	cliSent := larkCLI.sentList()[0]
	wantCLI := strings.Replace(proseMsg, "@Alice", `<at user_id="ou_alice_1">Alice</at>`, 1)
	if cliSent.Text != wantCLI || len(cliSent.Mentions) != 1 || cliSent.Mentions[0].Ref != "ou_alice_1" {
		t.Fatalf("larkcli prose send = text:%q mentions:%+v", cliSent.Text, cliSent.Mentions)
	}
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:url_adj/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusOK {
		t.Fatalf("url_adj confirm = %d %v", code, out)
	}
	urlAdjSent := larkCLI.sentList()[1]
	if urlAdjSent.Text != "@Alicehttps://example.com and @allhttps://example.com" || len(urlAdjSent.Mentions) != 0 {
		t.Fatalf("URL-adjacent @Alice/@all falsely matched: text=%q mentions=%+v", urlAdjSent.Text, urlAdjSent.Mentions)
	}

	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:prose_plug/suggestion", `{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`); code != http.StatusOK {
		t.Fatalf("prose_plug confirm = %d %v", code, out)
	}
	plugSent := larkPlug.sentList()[0]
	if plugSent.Text != proseMsg || len(plugSent.Mentions) != 1 || plugSent.Mentions[0].Ref != "ou_alice_1" {
		t.Fatalf("plugin prose send = text:%q mentions:%+v", plugSent.Text, plugSent.Mentions)
	}
}

func TestInboxSendersAndReplyVisibilityFreshConfigMergedAndDoneGuards(t *testing.T) {
	h, _, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, _ := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()
	doneAt := now.Add(-time.Minute)

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["lark:vis"] = &InboxItem{
		ID: "lark:vis", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		VisibilityExcluded: true,
		Lark:               &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.look().Items()["lark:orphan_merged"] = &InboxItem{
		ID: "lark:orphan_merged", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		MergedInto: "lark:missing_survivor",
		Lark:       &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.look().Items()["lark:done"] = &InboxItem{
		ID: "lark:done", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		DoneAt: &doneAt, DoneBy: "replied",
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.look().Items()["lark:open"] = &InboxItem{
		ID: "lark:open", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
	}
	h.Service.inbox.Release()

	// 1) Persisted VisibilityExcluded=true with nil inboxCfg.Visibility: GET returns [] (0 prepares), POST refused (0 sends).
	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/lark:vis/senders", "")
	if code != http.StatusOK || len(out["options"].([]any)) != 0 {
		t.Fatalf("visibility-excluded GET /senders = %d %v, want 200 []", code, out)
	}
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/lark:vis/reply", `{"text":"hi","selected_sender":"larkcli:user"}`)
	if code != http.StatusConflict || out["code"] != assistantwire.CodeInboxCannotReply {
		t.Fatalf("visibility-excluded POST /reply = %d %v, want 409 inbox_cannot_reply", code, out)
	}

	// 2) MergedInto missing survivor on GET -> []; direct POST /reply on merged member -> 409 inbox_item_done.
	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:orphan_merged/senders", "")
	if code != http.StatusOK || len(out["options"].([]any)) != 0 {
		t.Fatalf("orphan merged GET /senders = %d %v, want 200 []", code, out)
	}
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/lark:orphan_merged/reply", `{"text":"hi","selected_sender":"larkcli:user"}`)
	if code != http.StatusConflict || out["code"] != "inbox_item_done" {
		t.Fatalf("merged member POST /reply = %d %v, want 409 inbox_item_done", code, out)
	}

	// 3) Done item on GET /senders -> [] with zero prepare calls.
	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:done/senders", "")
	if code != http.StatusOK || len(out["options"].([]any)) != 0 {
		t.Fatalf("done item GET /senders = %d %v, want 200 []", code, out)
	}

	// 4) inboxConfigFresh error fails closed on BOTH GET /senders and POST /reply with zero prepare/send calls.
	h.in.mu.Lock()
	h.in.configErr = errors.New("config unavailable")
	h.in.mu.Unlock()
	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:open/senders", "")
	if code != http.StatusOK || len(out["options"].([]any)) != 0 {
		t.Fatalf("config error GET /senders = %d %v, want 200 []", code, out)
	}
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/lark:open/reply", `{"text":"hi","selected_sender":"larkcli:user"}`)
	if code == http.StatusOK {
		t.Fatalf("config error POST /reply must fail closed, got %d %v", code, out)
	}
	h.in.mu.Lock()
	h.in.configErr = nil
	h.in.mu.Unlock()

	if larkPlug.prepares() != 0 || larkCLI.prepares() != 0 || len(larkPlug.sentList()) != 0 || len(larkCLI.sentList()) != 0 {
		t.Fatalf("guarded requests called prepare/send: prep=(%d,%d) send=(%d,%d)",
			larkPlug.prepares(), larkCLI.prepares(), len(larkPlug.sentList()), len(larkCLI.sentList()))
	}
}

func TestInboxSelectedSenderPrePrepareReceiptAuditSettlementAndCrossThreadGuard(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, connState := makeLarkDualConnectors(t)
	// Override larkPlug prepare to deliberately omit self-disabling on cross-channel thread to verify m1 guard.
	buggyPlug := &stubSenderConnector{
		id: "lark", name: "Lark Plugin",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "acct:2:user",
					Label:          "Alice (Work)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "700123456",
				}},
			}, nil
		},
		sendFn: larkPlug.sendFn,
	}
	h.in.conns = []connector.Connector{buggyPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["cli:thread1"] = &InboxItem{
		ID: "cli:thread1", Source: "larkcli", Kind: KindGroup, Last: "om_123", UpdatedAt: now,
		Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group:thread:omt_1", CanReply: true},
	}
	h.Service.inbox.look().Items()["cli:m2"] = &InboxItem{
		ID: "cli:m2", Source: "larkcli", Kind: KindGroup, Last: "om_123", UpdatedAt: now,
		Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: true},
	}
	h.Service.inbox.look().Items()["cli:m2_unk"] = &InboxItem{
		ID: "cli:m2_unk", Source: "larkcli", Kind: KindGroup, Last: "om_123", UpdatedAt: now,
		Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: true},
	}
	h.Service.inbox.look().Items()["cli:m3_outcome"] = &InboxItem{
		ID: "cli:m3_outcome", Source: "larkcli", Kind: KindGroup, Last: "om_123", UpdatedAt: now,
		Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: true},
	}
	h.Service.inbox.look().Items()["cli:m3_audit"] = &InboxItem{
		ID: "cli:m3_audit", Source: "larkcli", Kind: KindGroup, Last: "om_123", UpdatedAt: now,
		Connector: &InboxConnector{Thread: "larkcli:chat:oc_example_group", CanReply: true},
	}
	h.Service.inbox.Release()

	// 1) m1: cross-connector reply_in_thread=true disabled on GET /senders and rejected 400 before SentAsUser insert.
	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/cli:thread1/senders", "")
	if code != http.StatusOK {
		t.Fatalf("GET /senders cli:thread1 = %d %v", code, out)
	}
	for _, raw := range out["options"].([]any) {
		m, _ := raw.(map[string]any)
		if m["connector"] == "lark" && m["disabled"] != true {
			t.Fatalf("cross-connector lark option must be disabled on larkcli thread item: %v", m)
		}
	}
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/cli:thread1/reply", `{"text":"cross thread","selected_sender":"lark:acct:2:user"}`)
	if code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
		t.Fatalf("cross-connector thread POST /reply = %d %v, want 400", code, out)
	}
	st.auditMu.Lock()
	auditBefore := len(st.audit)
	st.auditMu.Unlock()
	if auditBefore != 0 {
		t.Fatalf("rejected cross-connector thread inserted %d SentAsUser rows", auditBefore)
	}

	// 2) M2: pre-prepare SendState check on unified "inbox:" + sendID claim key.
	cidDone := "6f1c2b9e-4d3a-4c5b-8e7f-0a1b2c3d4e91"
	sendIDDone := replySendID("cli:m2", "Already sent", cidDone, nil)
	st.auditMu.Lock()
	if st.claims == nil {
		st.claims = map[string]string{}
	}
	st.claims["inbox:"+sendIDDone] = db.SendStateDelivered
	st.auditMu.Unlock()

	connState.mu.Lock()
	connState.botDisabled = true
	connState.mu.Unlock()
	// Retrying with a NOW-DISABLED sender MUST converge archival (done_by=="replied") and never re-send.
	bodyDone, _ := json.Marshal(map[string]any{"text": "Already sent", "client_id": cidDone, "selected_sender": "larkcli:bot"})
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/cli:m2/reply", string(bodyDone)); code != http.StatusOK || out["done_by"] != "replied" {
		t.Fatalf("already-delivered retry with disabled sender = %d %v, want 200 done_by=replied", code, out)
	}
	// A second retry stays idempotent (200 done_by=replied, zero sends).
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/cli:m2/reply", string(bodyDone)); code != http.StatusOK || out["done_by"] != "replied" {
		t.Fatalf("second already-delivered retry = %d %v, want 200 done_by=replied", code, out)
	}

	// Pre-populated SendStateUnknown on "inbox:" + sendID -> 502 assistant_in_doubt even with disabled sender!
	cidUnk := "6f1c2b9e-4d3a-4c5b-8e7f-0a1b2c3d4e92"
	sendIDUnk := replySendID("cli:m2_unk", "In doubt", cidUnk, nil)
	st.auditMu.Lock()
	st.claims["inbox:"+sendIDUnk] = db.SendStateUnknown
	st.auditMu.Unlock()
	bodyUnk, _ := json.Marshal(map[string]any{"text": "In doubt", "client_id": cidUnk, "selected_sender": "larkcli:bot"})
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/cli:m2_unk/reply", string(bodyUnk)); code != http.StatusBadGateway || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" {
		t.Fatalf("unknown retry with disabled sender = %d %v, want 502 assistant_in_doubt", code, out)
	}
	if len(larkCLI.sentList()) != 0 {
		t.Fatalf("pre-prepare receipt checks invoked transport")
	}

	// 3) M3a: SetSentAsUserSettlement failure settles claim to SendStateUnknown and returns 502 assistant_in_doubt without DB error leak.
	connState.mu.Lock()
	connState.botDisabled = false
	connState.mu.Unlock()
	st.auditMu.Lock()
	st.failOutcome = true
	st.auditMu.Unlock()
	cidM3 := "6f1c2b9e-4d3a-4c5b-8e7f-0a1b2c3d4e93"
	sendIDM3 := replySendID("cli:m3_outcome", "Outcome fail", cidM3, nil)
	bodyM3, _ := json.Marshal(map[string]any{"text": "Outcome fail", "client_id": cidM3, "selected_sender": "larkcli:user"})
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/cli:m3_outcome/reply", string(bodyM3))
	if code != http.StatusBadGateway || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" || out["retryable"] != false {
		t.Fatalf("audit settlement failure = %d %v, want 502 assistant_in_doubt", code, out)
	}
	if errMsg, _ := out["error"].(string); strings.Contains(errMsg, "outcome write failed") {
		t.Fatalf("audit settlement error leaked raw DB message: %q", errMsg)
	}
	st.auditMu.Lock()
	m3State := st.claims["inbox:"+sendIDM3]
	st.failOutcome = false
	st.auditMu.Unlock()
	if m3State != db.SendStateUnknown {
		t.Fatalf("claim state after settlement error = %q, want unknown", m3State)
	}

	// 4) M3b: RecordSentAsUser pre-transport failure releases claim cleanly even if request ctx was canceled.
	st.auditMu.Lock()
	st.failAudit = true
	st.auditMu.Unlock()
	cidAudit := "6f1c2b9e-4d3a-4c5b-8e7f-0a1b2c3d4e94"
	sendIDAudit := replySendID("cli:m3_audit", "Audit fail", cidAudit, nil)
	bodyAudit, _ := json.Marshal(map[string]any{"text": "Audit fail", "client_id": cidAudit, "selected_sender": "larkcli:user"})
	code, out = inboxCall(t, mux, "POST", "/api/v1/inbox/cli:m3_audit/reply", string(bodyAudit))
	if code != http.StatusServiceUnavailable || out["code"] != assistantwire.CodeInboxSendUnrecorded {
		t.Fatalf("audit record failure = %d %v, want 503 inbox_send_unrecorded", code, out)
	}
	st.auditMu.Lock()
	auditClaim, stillClaimed := st.claims["inbox:"+sendIDAudit]
	st.failAudit = false
	st.auditMu.Unlock()
	if stillClaimed {
		t.Fatalf("failed pre-transport audit left zombie claim %q", auditClaim)
	}
}

func TestInboxSendersHintAndNumericMentionParity(t *testing.T) {
	h, _, _, _ := outboundTestHub(t)
	larkPlug, larkCLI, connState := makeLarkDualConnectors(t)
	h.in.conns = []connector.Connector{larkPlug, larkCLI}
	mux := h.routes()
	now := time.Now().UTC()

	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()["lark:num_plug"] = &InboxItem{
		ID: "lark:num_plug", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "请@Alice Chen今天看下，抄送@Bob",
			Mentions: []InboxMention{
				{ID: "7000000000000000001", Name: "Alice Chen"},
				{ID: "ou_synthetic_bob", Name: "Bob"},
			},
		},
	}
	h.Service.inbox.look().Items()["lark:num_cli"] = &InboxItem{
		ID: "lark:num_cli", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "请@Alice Chen今天看下，抄送@Bob",
			Mentions: []InboxMention{
				{ID: "7000000000000000001", Name: "Alice Chen"},
				{ID: "ou_synthetic_bob", Name: "Bob"},
			},
		},
	}
	h.Service.inbox.look().Items()["lark:boundary_hint"] = &InboxItem{
		ID: "lark:boundary_hint", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
		Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
		Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "Hi @Alice, cc@Bob and https://u@Carol/p",
			Mentions: []InboxMention{
				{ID: "ou_synthetic_alice", Name: "Alice"},
				{ID: "ou_synthetic_bob", Name: "Bob"},
				{ID: "ou_synthetic_carol", Name: "Carol"},
				{ID: "ou_synthetic_absent", Name: "AbsentPerson"},
			},
		},
	}
	h.Service.inbox.Release()

	// Disable larkcli bot so we verify hints attach ONLY to enabled larkcli options (user), never disabled bot or lark plugin.
	connState.mu.Lock()
	connState.botDisabled = true
	connState.mu.Unlock()

	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/lark:num_plug/senders?version=1", "")
	if code != http.StatusOK {
		t.Fatalf("GET senders = %d %v", code, out)
	}
	opts, _ := out["options"].([]any)
	sawCLIUser, sawCLIBot, sawPlug := false, false, false
	for _, raw := range opts {
		m, _ := raw.(map[string]any)
		key, _ := m["key"].(string)
		hint, _ := m["hint"].(string)
		disabled, _ := m["disabled"].(bool)
		switch key {
		case "larkcli:user":
			sawCLIUser = true
			if !strings.Contains(hint, "@Alice Chen") || strings.Contains(hint, "@Bob") {
				t.Fatalf("larkcli:user hint = %q, want plain-text hint for @Alice Chen only", hint)
			}
		case "larkcli:bot":
			sawCLIBot = true
			if !disabled || hint != "" {
				t.Fatalf("disabled larkcli:bot leaked hint: %v", m)
			}
		case "lark:acct:2:user":
			sawPlug = true
			if hint != "" {
				t.Fatalf("lark plugin option should have no larkcli degradation hint, got %q", hint)
			}
		}
	}
	if !sawCLIUser || !sawCLIBot || !sawPlug {
		t.Fatalf("missing expected sender options: cliUser=%v cliBot=%v plug=%v", sawCLIUser, sawCLIBot, sawPlug)
	}

	// Confirm via lark connector -> numeric Ref passes through intact with XML-free text.
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:num_plug/suggestion", `{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`); code != http.StatusOK {
		t.Fatalf("confirm plug = %d %v", code, out)
	}
	plugSent := larkPlug.sentList()[0]
	if plugSent.Text != "请@Alice Chen今天看下，抄送@Bob" {
		t.Fatalf("plug text = %q", plugSent.Text)
	}
	if len(plugSent.Mentions) != 2 || plugSent.Mentions[0].Ref != "7000000000000000001" || plugSent.Mentions[1].Ref != "ou_synthetic_bob" {
		t.Fatalf("plug mentions = %+v, want numeric Alice Chen + ou Bob", plugSent.Mentions)
	}

	// Confirm via larkcli -> numeric Ref degrades honestly to plain text (zero numeric <at> XML), ou_ binds as <at>.
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/lark:num_cli/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`); code != http.StatusOK {
		t.Fatalf("confirm cli = %d %v", code, out)
	}
	cliSent := larkCLI.sentList()[0]
	wantCLI := `请@Alice Chen今天看下，抄送<at user_id="ou_synthetic_bob">Bob</at>`
	if cliSent.Text != wantCLI || strings.Contains(cliSent.Text, "7000000000000000001") {
		t.Fatalf("cli text = %q, want %q", cliSent.Text, wantCLI)
	}
	if len(cliSent.Mentions) != 2 || cliSent.Mentions[0].Ref != "7000000000000000001" || cliSent.Mentions[1].Ref != "ou_synthetic_bob" {
		t.Fatalf("cli mentions = %+v, want numeric Alice Chen + ou_synthetic_bob", cliSent.Mentions)
	}

	// Legacy/unmatched boundary mentions in stored suggestion surface mentions_boundary_plain_text hint on enabled options.
	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/lark:boundary_hint/senders?version=1", "")
	if code != http.StatusOK {
		t.Fatalf("GET boundary_hint senders = %d %v", code, out)
	}
	for _, raw := range out["options"].([]any) {
		m, _ := raw.(map[string]any)
		hint, _ := m["hint"].(string)
		disabled, _ := m["disabled"].(bool)
		if disabled {
			if hint != "" {
				t.Fatalf("disabled option leaked boundary hint: %v", m)
			}
			continue
		}
		if !strings.Contains(hint, "@Bob") || !strings.Contains(hint, "@Carol") || strings.Contains(hint, "@Alice") || strings.Contains(hint, "@AbsentPerson") {
			t.Fatalf("enabled option %v boundary hint = %q, want @Bob and @Carol only (never @Alice or absent @AbsentPerson)", m["key"], hint)
		}
	}
}
