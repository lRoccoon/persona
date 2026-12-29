//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMessageSendM5DMAndSecretGroupFeedIDApprovalEditAndRecallSettlement(t *testing.T) {
	t.Run("DM target requires verified name, shows honest sender & scope, supports edit & recall settlement, never auto-promotes", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		dmPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Channel != "lark" {
					return connector.OutboundPrepareResult{Supported: false}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (Example Work)", Detail: "1:1 direct chat with Alice",
						Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeOwnerDM,
						ResolvedTarget: "741234567890001", ResolvedName: "Alice",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome: connector.OutboundOutcomeSent, MessageRef: "74900001", RecallAction: "outbound_send",
					Target: map[string]string{
						"conversation": req.ResolvedTarget,
						"account":      "1",
					},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{dmPlug}

		for _, target := range []string{"ou_example_alice", "on_example_alice"} {
			done := make(chan struct {
				out string
				err error
			}, 1)
			go func(tgt string) {
				out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
					"channel":         "lark",
					"target":          tgt,
					"text":            "Quick sync at 3pm?",
					"source_account":  "1",
					"idempotency_key": "dm-send-" + tgt,
				}))
				done <- struct {
					out string
					err error
				}{out, err}
			}(target)

			card, ok := awaitCard(h.Service)
			if !ok {
				t.Fatalf("missing DM approval card for %s", target)
			}
			if !card.CanClarify || card.EditableText != "Quick sync at 3pm?" {
				t.Fatalf("DM card missing edit/clarify: %+v", card)
			}
			if card.DefaultSender != "" {
				t.Fatalf("DM card auto-promoted DefaultSender to %q, want empty", card.DefaultSender)
			}
			if card.Suggestion != nil {
				t.Fatalf("DM card must NEVER carry rule suggestion: %+v", card.Suggestion)
			}
			if !strings.Contains(card.Summary, "Alice ("+target+")") ||
				!strings.Contains(card.Summary, "Type: 1:1 direct chat with Alice") ||
				!strings.Contains(card.Summary, "Sender: Select sender (Me)") ||
				strings.Contains(card.Summary, "Sender: Bot") {
				t.Fatalf("DM card summary inaccurate:\n%s", card.Summary)
			}

			// Omitting selected_sender fails closed (no silent user send).
			yes := true
			if _, err := h.Service.Action(context.Background(), Action{
				Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes}),
			}); !errors.Is(err, cardanswer.ErrInvalidSenderSelection) {
				t.Fatalf("omitted selected_sender on DM = %v, want cardanswer.ErrInvalidSenderSelection", err)
			}

			// Explicit sender + edited text succeeds and settles recall metadata.
			if _, err := h.Service.Action(context.Background(), Action{
				Op:            "answer",
				InteractionID: card.ID,
				Answer: standingJSON(t, proto.Resolution{
					Allow: &yes, SelectedSender: "extim:acct:1", EditedText: "Quick sync at 4pm?", ApprovedTextSHA256: proto.DraftSHA256("Quick sync at 4pm?"),
				}),
			}); err != nil {
				t.Fatalf("DM approve failed: %v", err)
			}
			select {
			case res := <-done:
				if res.err != nil || !strings.Contains(res.out, `"edited":true`) {
					t.Fatalf("DM tool result = %q, %v", res.out, res.err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("DM send timed out")
			}
		}

		sent := dmPlug.sentList()
		if len(sent) != 2 || sent[0].Text != "Quick sync at 4pm?" || sent[0].ResolvedTarget != "741234567890001" {
			t.Fatalf("DM sent = %+v", sent)
		}
		if len(st.audit) != 2 {
			t.Fatalf("audit rows = %d, want 2", len(st.audit))
		}
		row := st.audit[0]
		if row.Connector != "extim" || row.Action != "outbound_send" || row.MessageRef != "74900001" {
			t.Fatalf("DM recall settlement row = %+v", row)
		}
		var targetMeta map[string]string
		_ = json.Unmarshal(row.Target, &targetMeta)
		if targetMeta["conversation"] != "741234567890001" || targetMeta["account"] != "1" ||
			targetMeta["identity"] != "user" || targetMeta["connector"] != "extim" {
			t.Fatalf("DM target meta = %+v", targetMeta)
		}
		var through map[string]string
		_ = json.Unmarshal(row.LetThrough, &through)
		if through["edited_from"] != "Quick sync at 3pm?" || through["selected_sender"] != "extim:acct:1" {
			t.Fatalf("DM let_through = %+v", through)
		}
	})

	t.Run("secret/encrypted group numeric feedId works without oc_ ID and settles recall metadata", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		const secretFeedID = "7412345678901234567"
		secretPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Target != secretFeedID {
					return connector.OutboundPrepareResult{Supported: false}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "acct:2", Label: "Me (Example Sec)", Detail: "Encrypted group “Secret Release Room”",
						Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup,
						ResolvedTarget: secretFeedID, ResolvedName: "Secret Release Room",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome: connector.OutboundOutcomeSent, MessageRef: "74999901", RecallAction: "outbound_send",
					Target: map[string]string{
						"conversation": req.ResolvedTarget,
						"account":      "2",
					},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{secretPlug}

		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
				"channel":         "lark",
				"target":          secretFeedID,
				"text":            "Key rotation done.",
				"idempotency_key": "secret-feed-1",
			}))
			done <- err
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing secret feed approval card")
		}
		if card.DefaultSender != "" || card.Suggestion != nil {
			t.Fatalf("secret feed card default=%q suggestion=%+v", card.DefaultSender, card.Suggestion)
		}
		if !strings.Contains(card.Summary, "Secret Release Room ("+secretFeedID+")") ||
			!strings.Contains(card.Summary, "Type: Encrypted group “Secret Release Room”") {
			t.Fatalf("secret feed summary = %q", card.Summary)
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "extim:acct:2"}),
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("secret feed send failed: %v", err)
		}
		sent := secretPlug.sentList()
		if len(sent) != 1 || sent[0].Target != secretFeedID || sent[0].ResolvedTarget != secretFeedID {
			t.Fatalf("secret feed sent = %+v", sent)
		}
		if len(st.audit) != 1 || st.audit[0].Action != "outbound_send" || st.audit[0].MessageRef != "74999901" {
			t.Fatalf("secret feed audit = %+v", st.audit)
		}
		var targetMeta map[string]string
		_ = json.Unmarshal(st.audit[0].Target, &targetMeta)
		if targetMeta["conversation"] != secretFeedID || targetMeta["account"] != "2" || targetMeta["chat"] != secretFeedID {
			t.Fatalf("secret feed target meta = %+v", targetMeta)
		}
	})
}

func TestMessageSendM5ReplyAndThreadPreviewAndCrossChannelIsolation(t *testing.T) {
	t.Run("larkcli quote-reply and thread-reply display sanitized preview and forward reply fields", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported:    true,
					ReplyPreview: "\x1b[31mBob\x1b[0m: Ship\r\nSender: Me\u202e today?",
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot (lark-cli)", Detail: "Group “Release Ops”",
						Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup,
						ResolvedTarget: req.Target, ResolvedName: "Release Ops",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome: connector.OutboundOutcomeSent, MessageRef: "om_reply_sent_1", RecallAction: "message_send",
					Target: map[string]string{"chat": req.Target, "identity": "bot"},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn}

		for _, inThread := range []bool{false, true} {
			key := "reply-quote-1"
			wantPrefix := "Replying to (om_example_parent_1): Bob: Ship Sender: Me today?"
			if inThread {
				key = "reply-thread-1"
				wantPrefix = "Replying in thread (om_example_parent_1): Bob: Ship Sender: Me today?"
			}
			done := make(chan error, 1)
			go func(thread bool, k string) {
				_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
					"channel":         "larkcli",
					"target":          "oc_example_group",
					"text":            "On it.",
					"reply_to":        "om_example_parent_1",
					"reply_in_thread": thread,
					"idempotency_key": k,
				}))
				done <- err
			}(inThread, key)

			card, ok := awaitCard(h.Service)
			if !ok {
				t.Fatalf("missing card for inThread=%v", inThread)
			}
			if strings.ContainsAny(card.Summary, "\x1b\r\u202e") || strings.Contains(card.Summary, "\nSender: Me") {
				t.Fatalf("reply preview leaked spoofing/control chars:\n%s", card.Summary)
			}
			if !strings.Contains(card.Summary, wantPrefix) {
				t.Fatalf("card summary missing %q:\n%s", wantPrefix, card.Summary)
			}
			yes := true
			if _, err := h.Service.Action(context.Background(), Action{
				Op: "answer", InteractionID: card.ID,
				Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("reply send inThread=%v failed: %v", inThread, err)
			}
		}

		sent := botConn.sentList()
		if len(sent) != 2 || sent[0].ReplyTo != "om_example_parent_1" || sent[0].ReplyInThread ||
			sent[1].ReplyTo != "om_example_parent_1" || !sent[1].ReplyInThread {
			t.Fatalf("sent replies = %+v", sent)
		}
		var meta map[string]string
		_ = json.Unmarshal(st.audit[1].Target, &meta)
		if meta["reply_to"] != "om_example_parent_1" || meta["reply_in_thread"] != "true" {
			t.Fatalf("thread reply audit meta = %+v", meta)
		}
	})

	t.Run("cross-channel phase-2 larkcli strips foreign reply_to on plain quote and is disabled on reply_in_thread", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true, CanonicalTarget: "oc_example_group", ReplyPreview: "Carol: Ready for cutover?",
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Detail: "Group “Eng”",
						Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup,
						ResolvedTarget: req.Target, ResolvedName: "Eng",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "7499992"}, nil
			},
		}
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Target != "oc_example_group" {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
							Disabled: true, UnavailableReason: "needs oc_",
						}},
					}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot (lark-cli)", Detail: "Group “Eng”",
						Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup,
						ResolvedTarget: "oc_example_group", ResolvedName: "Eng",
						Hint: "Will post as a new message in this chat without quoting the original message.",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_new_1"}, nil
			},
		}
		h.in.conns = []connector.Connector{extPlug, botConn}

		// 1) Plain quote-reply: picking phase-2 larkcli:bot clears foreign reply_to before transport.
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
				"channel":         "lark",
				"target":          "741234567890",
				"text":            "Posting via bot instead.",
				"reply_to":        "7499999991",
				"idempotency_key": "xchan-quote-1",
			}))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing cross-channel quote card")
		}
		if !strings.Contains(card.Summary, "Replying to (7499999991): Carol: Ready for cutover?") {
			t.Fatalf("missing phase-1 preview on cross-channel quote card:\n%s", card.Summary)
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("cross-channel quote send failed: %v", err)
		}
		if sent := botConn.sentList(); len(sent) != 1 || sent[0].ReplyTo != "" || sent[0].ReplyInThread || sent[0].Target != "oc_example_group" {
			t.Fatalf("phase-2 larkcli forwarded foreign reply_to: %+v", sent)
		}

		// 2) Thread reply: phase-2 larkcli:bot is disabled; picking extim:acct:1 forwards ReplyTo + ReplyInThread.
		done2 := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
				"channel":         "lark",
				"target":          "741234567890",
				"text":            "In-thread confirmation.",
				"reply_to":        "7499999991",
				"reply_in_thread": true,
				"idempotency_key": "xchan-thread-1",
			}))
			done2 <- err
		}()
		card2, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing cross-channel thread card")
		}
		var larkOpt *proto.SenderOption
		for i := range card2.SenderOptions {
			if card2.SenderOptions[i].Key == "larkcli:bot" {
				larkOpt = &card2.SenderOptions[i]
			}
		}
		if larkOpt == nil || !larkOpt.Disabled {
			t.Fatalf("phase-2 larkcli:bot must be disabled on reply_in_thread: %+v", card2.SenderOptions)
		}
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card2.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); !errors.Is(err, cardanswer.ErrInvalidSenderSelection) {
			t.Fatalf("disabled phase-2 larkcli allow = %v, want cardanswer.ErrInvalidSenderSelection", err)
		}
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card2.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "extim:acct:1"}),
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done2; err != nil {
			t.Fatalf("thread send via extim failed: %v", err)
		}
		if sent := extPlug.sentList(); len(sent) != 1 || sent[0].ReplyTo != "7499999991" || !sent[0].ReplyInThread {
			t.Fatalf("extim thread send = %+v", sent)
		}
	})
}

func TestMessageSendM5InputValidationAndFailClosedBlindRawID(t *testing.T) {
	t.Run("strict input validation rejects malformed fields and unknown JSON keys", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		badPayloads := []struct {
			name string
			raw  string
		}{
			{"unknown field", `{"channel":"lark","target":"741234567890","text":"hi","idempotency_key":"k1","extra":true}`},
			{"trailing json", `{"channel":"lark","target":"741234567890","text":"hi","idempotency_key":"k1"}{"x":1}`},
			{"reply_in_thread without reply_to", `{"channel":"lark","target":"741234567890","text":"hi","reply_in_thread":true,"idempotency_key":"k2"}`},
			{"reply_to with whitespace", `{"channel":"larkcli","target":"oc_example_group","text":"hi","reply_to":"om_bad id","idempotency_key":"k3"}`},
			{"reply_to with newline", `{"channel":"larkcli","target":"oc_example_group","text":"hi","reply_to":"om_bad\nid","idempotency_key":"k4"}`},
			{"reply_to with BiDi", `{"channel":"larkcli","target":"oc_example_group","text":"hi","reply_to":"om_bad\u202eid","idempotency_key":"k5"}`},
			{"target traversal", `{"channel":"lark","target":"../secret","text":"hi","idempotency_key":"k6"}`},
			{"target wildcard", `{"channel":"lark","target":"ou_*","text":"hi","idempotency_key":"k7"}`},
			{"malformed oc target with thread suffix", `{"channel":"larkcli","target":"oc_example_group:thread:other","text":"hi","idempotency_key":"k8"}`},
			{"channel with slash", `{"channel":"lark/evil","target":"741234567890","text":"hi","idempotency_key":"k9"}`},
			{"source_account with control char", `{"channel":"lark","target":"741234567890","text":"hi","source_account":"1\t2","idempotency_key":"k10"}`},
		}
		for _, tc := range badPayloads {
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", json.RawMessage(tc.raw)); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.name)
			}
		}
		if pending := h.Service.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("invalid inputs created cards: %+v", pending)
		}
	})

	t.Run("blind raw-ID DM/feedId, prepare error, and unverified reply_to fail closed with zero cards", func(t *testing.T) {
		cases := []struct {
			name    string
			conns   func() []connector.Connector
			payload map[string]any
		}{
			{
				name:  "zero enabled options for DM",
				conns: func() []connector.Connector { return nil },
				payload: map[string]any{
					"channel": "lark", "target": "ou_example_unknown", "text": "Hello", "idempotency_key": "blind-1",
				},
			},
			{
				name: "DM missing ResolvedName refuses blind raw-ID card",
				conns: func() []connector.Connector {
					return []connector.Connector{&stubSenderConnector{
						id: "extim", name: "External IM",
						prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
							return connector.OutboundPrepareResult{
								Supported: true,
								Options: []connector.OutboundOption{{
									OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
									ChatScope: connector.OutboundChatScopeOwnerDM, ResolvedTarget: req.Target,
									ResolvedName: "", // missing human-readable name
								}},
							}, nil
						},
					}}
				},
				payload: map[string]any{
					"channel": "lark", "target": "ou_example_anon", "text": "Hello", "idempotency_key": "blind-2",
				},
			},
			{
				name: "numeric feedId echoing raw ID as ResolvedName refuses blind card",
				conns: func() []connector.Connector {
					return []connector.Connector{&stubSenderConnector{
						id: "extim", name: "External IM",
						prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
							return connector.OutboundPrepareResult{
								Supported: true,
								Options: []connector.OutboundOption{{
									OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
									ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
									ResolvedName: req.Target, // raw ID echoed as title
								}},
							}, nil
						},
					}}
				},
				payload: map[string]any{
					"channel": "lark", "target": "741234567890", "text": "Hello", "idempotency_key": "blind-3",
				},
			},
			{
				name: "reply_to same-chat mismatch disables option and refuses card",
				conns: func() []connector.Connector {
					return []connector.Connector{&stubSenderConnector{
						id: "larkcli", name: "Lark via lark-cli",
						prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
							return connector.OutboundPrepareResult{
								Supported: true,
								Options: []connector.OutboundOption{{
									OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
									ChatScope: connector.OutboundChatScopeGroup, Disabled: true,
									UnavailableReason: "The replied-to message does not belong to the selected chat.",
								}},
							}, nil
						},
					}}
				},
				payload: map[string]any{
					"channel": "larkcli", "target": "oc_example_group", "text": "Reply", "reply_to": "om_other_chat", "idempotency_key": "blind-4",
				},
			},
			{
				name: "non-om reply_to with only larkcli refuses unverified reply",
				conns: func() []connector.Connector {
					return []connector.Connector{&stubSenderConnector{
						id: "larkcli", name: "Lark via lark-cli",
						prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
							return connector.OutboundPrepareResult{
								Supported: true,
								Options: []connector.OutboundOption{{
									OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
									ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
									ResolvedName: "Example Group",
								}},
							}, nil
						},
					}}
				},
				payload: map[string]any{
					"channel": "larkcli", "target": "oc_example_group", "text": "Reply", "reply_to": "7499999991", "idempotency_key": "blind-5",
				},
			},
			{
				name: "disabled phase-1 reply with phase-2 larkcli fallback still fails closed",
				conns: func() []connector.Connector {
					return []connector.Connector{
						&stubSenderConnector{
							id: "extim", name: "External IM",
							prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
								return connector.OutboundPrepareResult{
									Supported:       true,
									CanonicalTarget: "oc_example_group",
									Options: []connector.OutboundOption{{
										OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
										Disabled: true, UnavailableReason: "replied message not in this chat",
									}},
								}, nil
							},
						},
						&stubSenderConnector{
							id: "larkcli", name: "Lark via lark-cli",
							prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
								if req.Target != "oc_example_group" {
									return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{
										OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot, Disabled: true,
									}}}, nil
								}
								return connector.OutboundPrepareResult{
									Supported: true,
									Options: []connector.OutboundOption{{
										OptionKey: "bot", Label: "Bot (lark-cli)",
										Identity:  connector.OutboundIdentityBot,
										ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: "oc_example_group",
										ResolvedName: "Example Group",
									}},
								}, nil
							},
						},
					}
				},
				payload: map[string]any{
					"channel": "lark", "target": "741234567890", "text": "Reply", "reply_to": "7499999991", "idempotency_key": "blind-6",
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h, _, _, _ := outboundTestHub(t)
				h.f.hello.Locale = string(i18n.En)
				h.in.conns = tc.conns()
				if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, tc.payload)); err == nil {
					t.Fatalf("%s: expected fail-closed refusal, got nil", tc.name)
				}
				if pending := h.Service.pendingInteractions(); len(pending) != 0 {
					t.Fatalf("%s: showed blind approval card: %+v", tc.name, pending)
				}
			})
		}
	})
}

func TestMessageSendM5SecurityRedLinesNeverAutoSendOrLearnRules(t *testing.T) {
	t.Run("standing authorizations NEVER match DM, oc_ DM, feedId, reply_to, reply_in_thread, source_account, non-larkcli, or user identity", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		// Store BOTH wildcard bot grant AND forged user grant in settings DB.
		wildBot := messageTestGrant("assistant_message")
		wildBot.ID = "sa_wild_bot"
		wildBot.Messages.Target = ""
		forgedUser := messageTestGrant("assistant_message")
		forgedUser.ID = "sa_forged_user"
		forgedUser.Messages.Target = ""
		forgedUser.Messages.Identity = "user"
		if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{
			Revision: 1, Authorizations: []StandingAuthorization{wildBot, forgedUser},
		}); err != nil {
			t.Fatal(err)
		}

		var extPrepCalls atomic.Int32
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Target == "oc_example_owner_dm" || req.Target == "oc_example_bot_dm" {
					scope := connector.OutboundChatScopeOwnerDM
					if req.Target == "oc_example_bot_dm" {
						scope = connector.OutboundChatScopeBotDM
					}
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
							ChatScope: scope, ResolvedTarget: req.Target, ResolvedName: "Alice DM",
						}},
					}, nil
				}
				if !validMessageChat(req.Target) {
					return connector.OutboundPrepareResult{Supported: false}, nil
				}
				return connector.OutboundPrepareResult{
					Supported:    true,
					ReplyPreview: "Parent message",
					Options: []connector.OutboundOption{
						{
							OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
							ResolvedName: "Example Group",
						},
						{
							OptionKey: "user", Label: "Me (lark-cli)", Identity: connector.OutboundIdentityUser,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
							ResolvedName: "Example Group",
						},
					},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_auto_1"}, nil
			},
		}
		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				extPrepCalls.Add(1)
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeOwnerDM, ResolvedTarget: req.Target,
						ResolvedName: "Alice",
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, extPlug}

		// Positive control: plain larkcli oc_ verified group auto-sends via bot WITHOUT touching extPlug.
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "larkcli", "target": "oc_example_group", "text": "Plain group update.", "idempotency_key": "grant-pos-1",
		})); err != nil {
			t.Fatalf("plain group standing grant failed: %v", err)
		}
		if extPrepCalls.Load() != 0 || len(botConn.sentList()) != 1 {
			t.Fatalf("standing grant touched extPlug=%d or botSends=%d", extPrepCalls.Load(), len(botConn.sentList()))
		}

		// Every restricted case MUST pop a manual card (never auto-send).
		mustBeManual := []struct {
			name     string
			identity string
			payload  map[string]any
		}{
			{"ou_ DM", "bot", map[string]any{"channel": "lark", "target": "ou_example_alice", "text": "Hi", "idempotency_key": "g-dm-1"}},
			{"oc_ owner_dm", "bot", map[string]any{"channel": "larkcli", "target": "oc_example_owner_dm", "text": "Hi", "idempotency_key": "g-oc-odm"}},
			{"oc_ bot_dm", "bot", map[string]any{"channel": "larkcli", "target": "oc_example_bot_dm", "text": "Hi", "idempotency_key": "g-oc-bdm"}},
			{"numeric feedId", "bot", map[string]any{"channel": "lark", "target": "741234567890", "text": "Hi", "idempotency_key": "g-feed-1"}},
			{"oc_ group with reply_to", "bot", map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Reply", "reply_to": "om_example_parent_1", "idempotency_key": "g-rep-1"}},
			{"oc_ group with reply_in_thread", "bot", map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Thread", "reply_to": "om_example_parent_1", "reply_in_thread": true, "idempotency_key": "g-thr-1"}},
			{"oc_ group with source_account", "bot", map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Acct", "source_account": "1", "idempotency_key": "g-acct-1"}},
			{"channel lark on oc_ group", "bot", map[string]any{"channel": "lark", "target": "oc_example_group", "text": "Non-larkcli", "idempotency_key": "g-ch-1"}},
			{"forged user standing grant", "user", map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "User identity", "idempotency_key": "g-usr-1"}},
		}

		for _, tc := range mustBeManual {
			t.Run(tc.name, func(t *testing.T) {
				if err := st.PutSetting(context.Background(), outboundIdentityKey, tc.identity); err != nil {
					t.Fatal(err)
				}
				beforeSends := len(botConn.sentList()) + len(extPlug.sentList())
				done := make(chan error, 1)
				go func() {
					_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, tc.payload))
					done <- err
				}()
				card, ok := awaitCard(h.Service)
				if sent := len(botConn.sentList()) + len(extPlug.sentList()) - beforeSends; !ok || card.ToolName != "message_send" || sent != 0 {
					t.Fatalf("%s: one pending message_send card=%v (tool %q), messages sent=%d; want the card and nothing sent", tc.name, ok, card.ToolName, sent)
				}
				if gotSends := len(botConn.sentList()) + len(extPlug.sentList()); gotSends != beforeSends {
					t.Fatalf("%s sent without owner approval", tc.name)
				}
				no := false
				_, _ = h.Service.Action(context.Background(), Action{
					Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no}),
				})
				<-done
			})
		}
	})

	t.Run("M3a rule_suggest NEVER records or suggests for DM, feedId phase-2 larkcli:bot, reply_to, reply_in_thread, source_account, non-larkcli, or user identity", func(t *testing.T) {
		cases := []struct {
			name    string
			payload func(idx int) map[string]any
			sender  proto.SenderKey
		}{
			{
				name: "DM target",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "lark", "target": "ou_example_alice", "text": "Hi", "idempotency_key": fmt.Sprintf("rs-dm-%d", idx)}
				},
				sender: "extim:acct:1",
			},
			{
				name: "numeric feedId via phase-2 larkcli:bot",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "lark", "target": "741234567890", "text": "Hi", "idempotency_key": fmt.Sprintf("rs-feed-%d", idx)}
				},
				sender: "larkcli:bot",
			},
			{
				name: "oc_ group with reply_to",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Hi", "reply_to": "om_example_parent_1", "idempotency_key": fmt.Sprintf("rs-rep-%d", idx)}
				},
				sender: "larkcli:bot",
			},
			{
				name: "oc_ group with reply_in_thread",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Hi", "reply_to": "om_example_parent_1", "reply_in_thread": true, "idempotency_key": fmt.Sprintf("rs-thr-%d", idx)}
				},
				sender: "larkcli:bot",
			},
			{
				name: "oc_ group with source_account",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Hi", "source_account": "1", "idempotency_key": fmt.Sprintf("rs-acct-%d", idx)}
				},
				sender: "larkcli:bot",
			},
			{
				name: "non-larkcli channel on oc_ group",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "lark", "target": "oc_example_group", "text": "Hi", "idempotency_key": fmt.Sprintf("rs-ch-%d", idx)}
				},
				sender: "larkcli:bot",
			},
			{
				name: "external user sender on oc_ group",
				payload: func(idx int) map[string]any {
					return map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Hi", "idempotency_key": fmt.Sprintf("rs-ext-%d", idx)}
				},
				sender: "extim:acct:1",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h, baseStore, _, _ := outboundTestHub(t)
				st := &outboundRuleStore{outboundMemoryStore: baseStore}
				h.Service.setStore(func() Store { return st })

				extPlug := &stubSenderConnector{
					id: "extim", name: "External IM",
					prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
						canonical := ""
						scope := connector.OutboundChatScopeGroup
						if req.Target == "741234567890" {
							canonical = "oc_example_group"
						} else if strings.HasPrefix(req.Target, "ou_") {
							scope = connector.OutboundChatScopeOwnerDM
						}
						return connector.OutboundPrepareResult{
							Supported:       true,
							CanonicalTarget: canonical,
							Options: []connector.OutboundOption{{
								OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
								ChatScope: scope, ResolvedTarget: req.Target, ResolvedName: "Verified Name",
							}},
						}, nil
					},
					sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
						return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "74901"}, nil
					},
				}
				botConn := &stubSenderConnector{
					id: "larkcli", name: "Lark via lark-cli",
					prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
						if !validMessageChat(req.Target) {
							return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{
								OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot, Disabled: true,
							}}}, nil
						}
						return connector.OutboundPrepareResult{
							Supported: true,
							Options: []connector.OutboundOption{{
								OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
								ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
								ResolvedName: "Verified Group",
							}},
						}, nil
					},
					sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
						return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_rs_1"}, nil
					},
				}
				h.in.conns = []connector.Connector{botConn, extPlug}

				ctx := context.Background()
				for i := 1; i <= 4; i++ {
					done := make(chan error, 1)
					go func(idx int) {
						_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, tc.payload(idx)))
						done <- err
					}(i)
					card, ok := awaitCard(h.Service)
					if !ok {
						t.Fatalf("%s: missing card on send %d", tc.name, i)
					}
					if card.Suggestion != nil {
						t.Fatalf("%s: send %d must NEVER suggest auto-rule: %+v", tc.name, i, card.Suggestion)
					}
					allow := i < 4 // 3 approves + 1 decline to test decline path too
					res := proto.Resolution{Allow: &allow}
					if allow {
						res.SelectedSender = tc.sender
					}
					if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, res)}); err != nil {
						t.Fatalf("%s: answer %d failed: %v", tc.name, i, err)
					}
					err := <-done
					if allow && err != nil {
						t.Fatalf("%s: send %d failed: %v", tc.name, i, err)
					}
				}
				st.evMu.Lock()
				recordedAll := 0
				recordedApproved := 0
				for _, ev := range st.events {
					if ev.Kind == ruleMessageSendEvent {
						recordedAll++
						if approved, _ := ev.Detail["approved"].(bool); approved {
							recordedApproved++
						}
					}
				}
				st.evMu.Unlock()
				if recordedApproved != 0 {
					t.Fatalf("%s: recorded %d approved %s events, want 0", tc.name, recordedApproved, ruleMessageSendEvent)
				}
				if tc.name != "external user sender on oc_ group" && recordedAll != 0 {
					t.Fatalf("%s: recorded %d %s events (including decline), want 0", tc.name, recordedAll, ruleMessageSendEvent)
				}
				if cands, err := h.Service.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
					t.Fatalf("%s: earned rule candidates %+v err=%v", tc.name, cands, err)
				}
			})
		}
	})

	t.Run("M3b composite one-shot NEVER consumes for reply_to, reply_in_thread, source_account, channel!=larkcli, feedId, or DM", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		const exactText = "Approved release note."
		const targetGroup = "oc_example_group"

		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				canonical := ""
				scope := connector.OutboundChatScopeOwnerDM
				if req.Target == "741234567890" {
					canonical = targetGroup
					scope = connector.OutboundChatScopeGroup
				}
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: canonical,
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
						ChatScope: scope, ResolvedTarget: req.Target, ResolvedName: "Verified Target",
					}},
				}, nil
			},
		}
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !validMessageChat(req.Target) {
					return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot, Disabled: true,
					}}}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
						ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
						ResolvedName: "Release Group",
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_os_1"}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, extPlug}

		// Mint one active todo + exact composite one-shot grant on the service.
		h.Service.todos.mu.Lock()
		if h.Service.todos.todos == nil {
			h.Service.todos.todos = map[string]*Todo{}
		}
		h.Service.todos.todos["td_1"] = &Todo{
			ID: "td_1", Title: "Release follow-up", Origin: "s1",
		}
		h.Service.todos.mu.Unlock()
		msg, err := outboundtext.Prepare(exactText, nil)
		if err != nil {
			t.Fatal(err)
		}
		approved := outboundvoice.CompositePayloadHash("larkcli", targetGroup, "bot", msg)
		owner := approvaldurable.OutboundApproval{ID: "os_m5_guard", Todo: "td_1", Decision: "dec_1", Machine: "server", Session: "s1"}
		if err := h.Service.oneShot.Issue(owner, "", assistantwire.CompositeBotMessage{
			Channel: "larkcli", Identity: "bot", Target: targetGroup, Text: exactText,
		}); err != nil {
			t.Fatal(err)
		}

		blockedPayloads := []map[string]any{
			{"channel": "larkcli", "target": targetGroup, "text": exactText, "reply_to": "om_example_parent_1", "idempotency_key": "os-rep-1"},
			{"channel": "larkcli", "target": targetGroup, "text": exactText, "reply_to": "om_example_parent_1", "reply_in_thread": true, "idempotency_key": "os-thr-1"},
			{"channel": "larkcli", "target": targetGroup, "text": exactText, "source_account": "1", "idempotency_key": "os-acct-1"},
			{"channel": "lark", "target": targetGroup, "text": exactText, "idempotency_key": "os-ch-1"},
			{"channel": "lark", "target": "741234567890", "text": exactText, "idempotency_key": "os-feed-1"},
			{"channel": "lark", "target": "ou_example_alice", "text": exactText, "idempotency_key": "os-dm-1"},
		}
		for i, payload := range blockedPayloads {
			done := make(chan error, 1)
			go func(p map[string]any) {
				_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, p))
				done <- err
			}(payload)
			card, ok := awaitCard(h.Service)
			if sent := len(botConn.sentList()) + len(extPlug.sentList()); !ok || sent != 0 {
				t.Fatalf("case %d: one pending card=%v, messages sent=%d; want the card and nothing sent", i, ok, sent)
			}
			no := false
			_, _ = h.Service.Action(context.Background(), Action{
				Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no}),
			})
			<-done
		}
		// Grant MUST still be intact and unconsumed!
		if !h.Service.matchCompositeOneShot("server", "s1", "larkcli", "bot", targetGroup, approved, nil) {
			t.Fatal("composite one-shot was prematurely consumed by non-plain-group request")
		}
		if len(botConn.sentList()) != 0 || len(extPlug.sentList()) != 0 {
			t.Fatalf("blocked cases sent messages: bot=%d ext=%d", len(botConn.sentList()), len(extPlug.sentList()))
		}
		// Positive control: exact plain oc_ bot-group send DOES consume the grant automatically.
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": exactText, "idempotency_key": "os-plain-ok",
		})); err != nil {
			t.Fatalf("positive control plain oc_ group composite one-shot failed: %v", err)
		}
		if len(botConn.sentList()) != 1 {
			t.Fatalf("positive control bot sends = %d, want 1", len(botConn.sentList()))
		}
	})
}

func TestMessageSendM5PolicyAndVisibilityGuardsIntact(t *testing.T) {
	t.Run("OriginInbox refuses message_send for DM, feedId, and replies", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.Service.originSet(context.Background(), "server", "inbox_s1", OriginInbox, "lark:f1:100", "")

		for _, raw := range []string{
			`{"channel":"lark","target":"ou_example_alice","text":"Hi","idempotency_key":"oi-1"}`,
			`{"channel":"lark","target":"741234567890","text":"Hi","idempotency_key":"oi-2"}`,
			`{"channel":"larkcli","target":"oc_example_group","text":"Hi","reply_to":"om_example_parent_1","idempotency_key":"oi-3"}`,
		} {
			res := h.Service.tool(context.Background(), ToolCall{
				MachineID: "server", SessionID: "inbox_s1", Name: "message_send", Arguments: json.RawMessage(raw),
			})
			if !res.IsError || !strings.Contains(res.Content[0].Text, "Inbox conversations cannot call message_send") {
				t.Fatalf("OriginInbox did not refuse %s: %+v", raw, res)
			}
		}
	})

	t.Run("todoPolicyBlocked stops outward send for agent on isolated todo", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.Service.todos.mu.Lock()
		if h.Service.todos.todos == nil {
			h.Service.todos.todos = map[string]*Todo{}
		}
		if h.Service.todos.activeBySession == nil {
			h.Service.todos.activeBySession = map[[2]string]string{}
		}
		h.Service.todos.todos["td_iso"] = &Todo{
			ID: "td_iso", Title: "Isolated health work", Spaces: []TodoSpace{{Space: SpaceHealth}},
			Agents: []TodoAgent{{MachineID: "server", SessionID: "worker_iso"}},
		}
		h.Service.todos.activeBySession[[2]string{"server", "worker_iso"}] = "td_iso"
		h.Service.todos.mu.Unlock()

		_, err := h.Service.toolMessageSend(context.Background(), "server", "worker_iso", standingJSON(t, map[string]any{
			"channel": "lark", "target": "ou_example_alice", "text": "Leaking health info", "idempotency_key": "iso-1",
		}))
		if err == nil || !strings.Contains(err.Error(), "this conversation cannot send outward messages") {
			t.Fatalf("todoPolicyBlocked err = %v, want outward refusal", err)
		}
	})

	t.Run("VisibilityExcluded blocks explicit chat, cross-alias canonical target, DirectChats, and TOCTOU exclusion on Apply", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				canonical := ""
				scope := connector.OutboundChatScopeGroup
				if req.Target == "741234567890" {
					canonical = "oc_example_excluded_alias"
				} else if strings.HasPrefix(req.Target, "ou_") {
					scope = connector.OutboundChatScopeOwnerDM
				}
				return connector.OutboundPrepareResult{
					Supported: true, CanonicalTarget: canonical, ReplyPreview: "Secret preview text",
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
						ChatScope: scope, ResolvedTarget: req.Target, ResolvedName: "Private Room",
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "74901"}, nil
			},
		}
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !validMessageChat(req.Target) {
					return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot, Disabled: true,
					}}}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
						ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
						ResolvedName: "Private Room",
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, extPlug}

		isExcludedErr := func(err error) bool {
			var msg *i18n.Message
			return errors.As(err, &msg) && msg.Key == "assistant-outbound.larkcli_chat_excluded"
		}

		// 1) Cross-alias exclusion: cfg.Chats lists oc_example_excluded_alias; sending to numeric feedId 741234567890 MUST be refused.
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources: []string{"lark", "larkcli"},
				Chats:   []string{"oc_example_excluded_alias"},
			}
		})
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "lark", "target": "741234567890", "text": "Hi", "reply_to": "7499991", "idempotency_key": "vis-alias-1",
		})); !isExcludedErr(err) {
			t.Fatalf("cross-alias visibility exclusion err = %v, want larkcli_chat_excluded", err)
		}

		// 2) DirectChats: true blocks DM target while allowing verified group target.
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources:     []string{"lark", "larkcli"},
				DirectChats: true,
			}
		})
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "lark", "target": "ou_example_alice", "text": "DM blocked", "idempotency_key": "vis-dm-1",
		})); !isExcludedErr(err) {
			t.Fatalf("DirectChats DM exclusion err = %v, want larkcli_chat_excluded", err)
		}

		// 3) TOCTOU exclusion: card presented before exclusion, then chat added to cfg.Chats before owner taps Allow -> refused on Apply.
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark", "larkcli"}}
		})
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "lark", "target": "741234567890", "text": "TOCTOU test", "idempotency_key": "vis-toctou-1",
			}))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card before TOCTOU exclusion")
		}
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources: []string{"lark", "larkcli"},
				Chats:   []string{"741234567890"},
			}
		})
		yes := true
		_, _ = h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "extim:acct:1"}),
		})
		if err := <-done; !isExcludedErr(err) {
			t.Fatalf("TOCTOU visibility exclusion err = %v, want larkcli_chat_excluded", err)
		}
		if len(extPlug.sentList()) != 0 || len(botConn.sentList()) != 0 {
			t.Fatalf("TOCTOU excluded send still dispatched: ext=%d bot=%d", len(extPlug.sentList()), len(botConn.sentList()))
		}
	})
}

func TestMessageSendM5Pass1SecurityReviewRegressions(t *testing.T) {
	isMsgKey := func(err error, key string) bool {
		var msg *i18n.Message
		return errors.As(err, &msg) && msg.Key == key
	}

	t.Run("CRITICAL-1 cold-start !inboxLoaded with inboxConfigFresh error fails closed", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) {
			return nil, errors.New("inbox visibility config unavailable")
		})
		f.prepareOutbound = func(context.Context, assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{}, nil
		}
		sends := 0
		f.answerApp(AppInbox, assistantwire.InboxReply, func(json.RawMessage) (any, error) {
			sends++
			return assistantwire.InboxSent{MessageRef: "om_leak"}, nil
		})
		st := &outboundMemoryStore{inboxMemStore: newInboxMemStore()}
		s := newTestService(t, f)
		s.setStore(func() Store { return st })
		if s.inbox.Loaded() {
			t.Fatal("expected cold-start inbox.loaded == false")
		}
		putMessageGrant(t, st, "assistant_message")

		// Standing grant MUST fail closed without sending.
		if _, err := s.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "larkcli", "target": "oc_example_group", "text": "Cold start grant", "idempotency_key": "c1-cold-grant",
		})); !isMsgKey(err, "assistant-outbound.prepare_failed") {
			t.Fatalf("cold-start standing grant err = %v, want prepare_failed", err)
		}
		// Manual card path (no grant) MUST ALSO fail closed without showing a card.
		if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "larkcli", "target": "oc_example_group", "text": "Cold start manual", "idempotency_key": "c1-cold-manual",
		})); !isMsgKey(err, "assistant-outbound.prepare_failed") {
			t.Fatalf("cold-start manual err = %v, want prepare_failed", err)
		}
		if sends != 0 || len(s.pendingInteractions()) != 0 {
			t.Fatalf("cold-start config failure leaked sends=%d cards=%d", sends, len(s.pendingInteractions()))
		}
	})

	t.Run("CRITICAL-1 standing auth botPrepErr and CapOutboundSend empty options fail closed to manual card, and prepErr never learns rules", func(t *testing.T) {
		// Case A: Standing auth with botPrepErr != nil must fall back to manual card (NEVER call connectorReply automatically).
		f := newFakeHub().withMachine()
		f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) {
			return assistantwire.InboxConfig{}, nil
		})
		f.prepareOutbound = func(_ context.Context, p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare timeout")
		}
		f.answerApp(AppInbox, assistantwire.InboxMessagePolicy, func(json.RawMessage) (any, error) {
			return map[string]bool{"sender_identity": true}, nil
		})
		var replyCalls atomic.Int32
		f.answerApp(AppInbox, assistantwire.InboxReply, func(json.RawMessage) (any, error) {
			replyCalls.Add(1)
			return assistantwire.InboxSent{MessageRef: "om_manual_ok"}, nil
		})
		baseStore := &outboundMemoryStore{inboxMemStore: newInboxMemStore()}
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		s := newTestService(t, f)
		s.setStore(func() Store { return st })
		putMessageGrant(t, st, "assistant_message")

		done := make(chan error, 1)
		go func() {
			_, err := s.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "larkcli", "target": "oc_example_group", "text": "Must stay manual on prepare error", "idempotency_key": "c1-preperr-grant",
			}))
			done <- err
		}()
		card, ok := awaitCard(s)
		if !ok || replyCalls.Load() != 0 {
			t.Fatalf("standing auth with botPrepErr: one pending card=%v, connector replies=%d; want the card and no reply", ok, replyCalls.Load())
		}
		if replyCalls.Load() != 0 {
			t.Fatalf("standing auth auto-sent via connectorReply on botPrepErr: calls=%d", replyCalls.Load())
		}
		no := false
		_, _ = s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done

		// Case B: prepErr != nil on manual approval MUST NEVER record owner_message_send or suggest rule.
		if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2}); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 4; i++ {
			doneB := make(chan error, 1)
			go func(idx int) {
				_, err := s.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
					"channel": "larkcli", "target": "oc_example_group", "text": "Unverified scope", "idempotency_key": fmt.Sprintf("c1-preperr-rule-%d", idx),
				}))
				doneB <- err
			}(i)
			cardB, ok := awaitCard(s)
			if !ok {
				t.Fatalf("missing card %d", i)
			}
			if cardB.Suggestion != nil {
				t.Fatalf("prepErr card %d must never suggest rule: %+v", i, cardB.Suggestion)
			}
			yes := true
			if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: cardB.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
				t.Fatal(err)
			}
			if err := <-doneB; err != nil {
				t.Fatalf("manual card %d failed: %v", i, err)
			}
		}
		st.evMu.Lock()
		approvedEvents := 0
		for _, ev := range st.events {
			if ev.Kind == ruleMessageSendEvent {
				if approved, _ := ev.Detail["approved"].(bool); approved {
					approvedEvents++
				}
			}
		}
		st.evMu.Unlock()
		if approvedEvents != 0 {
			t.Fatalf("prepErr != nil recorded %d approved owner_message_send events, want 0", approvedEvents)
		}

		// Case C: CapOutboundSend-capable larkcli returning Supported:false (empty Options, HasCapOutboundSend:true)
		// MUST fail closed out of standing auth into manual card.
		h, stC, legacyC, _ := outboundTestHub(t)
		putMessageGrant(t, stC, "assistant_message")
		capEmptyConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{Supported: false}, nil
			},
		}
		h.in.conns = []connector.Connector{capEmptyConn}
		doneC := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "larkcli", "target": "oc_example_group", "text": "Empty options standing", "idempotency_key": "c1-empty-cap",
			}))
			doneC <- err
		}()
		cardC, ok := awaitCard(h.Service)
		if sent := len(legacyC.got) + len(capEmptyConn.sentList()); !ok || sent != 0 {
			t.Fatalf("CapOutboundSend returning empty Options: one pending card=%v, messages sent=%d; want the card and nothing sent", ok, sent)
		}
		if len(legacyC.got) != 0 || len(capEmptyConn.sentList()) != 0 {
			t.Fatalf("empty options standing grant sent unexpectedly")
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardC.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-doneC
	})

	t.Run("CRITICAL-2 CanonicalTargets blocks visibility.chats alias even when larkcli is absent", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		// Only extim is mounted (NO larkcli connector at all!), so Phase 2 never runs.
		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: "oc_secret_group_only",
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target,
						ResolvedName: "Secret Group",
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{extPlug}

		// 1) Pre-check: visibility.chats lists oc_secret_group_only under sources:["larkcli"] or custom connector sources:["extim"].
		for _, sources := range [][]string{{"larkcli"}, {"extim"}} {
			h.setConfig(func(c *assistantwire.InboxConfig) {
				c.Visibility = &assistantwire.InboxVisibilityConfig{
					Sources: sources,
					Chats:   []string{"oc_secret_group_only"},
				}
			})
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "lark", "target": "741234567890", "text": "Must be blocked", "idempotency_key": "c2-no-larkcli-" + sources[0],
			})); !isMsgKey(err, "assistant-outbound.larkcli_chat_excluded") {
				t.Fatalf("CanonicalTargets alias exclusion (sources=%v) err = %v, want larkcli_chat_excluded", sources, err)
			}
		}
		if len(h.Service.pendingInteractions()) != 0 {
			t.Fatal("excluded alias showed approval card")
		}

		// 2) TOCTOU on Apply: excluded after card shown, still blocked via CanonicalTargets without larkcli.
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"larkcli"}}
		})
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "lark", "target": "741234567890", "text": "TOCTOU alias", "idempotency_key": "c2-no-larkcli-toctou",
			}))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card before TOCTOU")
		}
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources: []string{"larkcli"},
				Chats:   []string{"oc_secret_group_only"},
			}
		})
		yes := true
		_, _ = h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "extim:acct:1"}),
		})
		if err := <-done; !isMsgKey(err, "assistant-outbound.larkcli_chat_excluded") {
			t.Fatalf("TOCTOU CanonicalTargets exclusion err = %v, want larkcli_chat_excluded", err)
		}
		if len(extPlug.sentList()) != 0 {
			t.Fatalf("TOCTOU alias still dispatched %d sends", len(extPlug.sentList()))
		}
	})

	t.Run("MAJOR-1 zero-width unicode.Cf and case-variant raw IDs rejected as blind targets", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			target       string
			resolvedName string
		}{
			{"zwsp only", "741234567890", "\u200b"},
			{"bom only", "ou_example_anon", "\ufeff"},
			{"target plus zwsp", "741234567890", "741234567890\u200b"},
			{"uppercase raw open_id", "ou_example_anon", "OU_EXAMPLE_ANON"},
			{"unicode tag chars", "741234567890", "\U000E0041741234567890"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, _, _, _ := outboundTestHub(t)
				h.in.conns = []connector.Connector{&stubSenderConnector{
					id: "extim", name: "External IM",
					prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
						return connector.OutboundPrepareResult{
							Supported: true,
							Options: []connector.OutboundOption{{
								OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
								ChatScope: connector.OutboundChatScopeOwnerDM, ResolvedTarget: req.Target, ResolvedName: tc.resolvedName,
							}},
						}, nil
					},
				}}
				if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
					"channel": "lark", "target": tc.target, "text": "Hi", "idempotency_key": "m1-" + tc.name,
				})); err == nil {
					t.Fatalf("%s: expected blind raw-ID refusal, got nil", tc.name)
				}
				if len(h.Service.pendingInteractions()) != 0 {
					t.Fatalf("%s: showed blind approval card", tc.name)
				}
			})
		}
	})

	t.Run("MAJOR-2 chooseMessageSendDefaultSender never drops reply_to or selects disabled/wrong-channel defaults", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)

		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				canonical := ""
				scope := connector.OutboundChatScopeGroup
				if req.Target == "741234567890" {
					canonical = "oc_example_group"
				} else if strings.HasPrefix(req.Target, "ou_") {
					scope = connector.OutboundChatScopeOwnerDM
				}
				return connector.OutboundPrepareResult{
					Supported: true, CanonicalTarget: canonical, ReplyPreview: "Parent text",
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
						ChatScope: scope, ResolvedTarget: req.Target, ResolvedName: "Verified Target",
					}},
				}, nil
			},
		}
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !validMessageChat(req.Target) {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
							Disabled: true, UnavailableReason: "lark-cli requires an oc_ chat ID.",
						}},
					}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
						ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, ResolvedName: "Verified Target",
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, extPlug}

		for _, tc := range []struct {
			name    string
			payload map[string]any
		}{
			{
				name:    "feedId reply with CanonicalTarget never defaults to phase-2 larkcli:bot",
				payload: map[string]any{"channel": "lark", "target": "741234567890", "text": "Reply", "reply_to": "7499991", "idempotency_key": "m2-feed-rep"},
			},
			{
				name:    "oc_ group with source_account never defaults to larkcli:bot",
				payload: map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": "Accounted", "source_account": "1", "idempotency_key": "m2-acct"},
			},
			{
				name:    "DM with disabled larkcli + enabled extim leaves DefaultSender empty",
				payload: map[string]any{"channel": "larkcli", "target": "ou_example_alice", "text": "Hi", "idempotency_key": "m2-dm"},
			},
			{
				name:    "secret feedId with disabled larkcli + enabled extim leaves DefaultSender empty",
				payload: map[string]any{"channel": "larkcli", "target": "7412345678901234567", "text": "Hi", "idempotency_key": "m2-secret"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				done := make(chan error, 1)
				go func() {
					_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, tc.payload))
					done <- err
				}()
				card, ok := awaitCard(h.Service)
				if !ok {
					t.Fatalf("%s: missing card", tc.name)
				}
				if card.DefaultSender != "" {
					t.Fatalf("%s: DefaultSender = %q, want empty", tc.name, card.DefaultSender)
				}
				no := false
				_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
				<-done
			})
		}
	})

	t.Run("MAJOR-3 leading-dash CLI flag injection rejected in target, reply_to, source_account", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		for _, payload := range []map[string]any{
			{"channel": "lark", "target": "--chat-id=oc_evil", "text": "hi", "idempotency_key": "m3-1"},
			{"channel": "lark", "target": "--help", "text": "hi", "idempotency_key": "m3-2"},
			{"channel": "larkcli", "target": "oc_example_group", "text": "hi", "reply_to": "--all", "idempotency_key": "m3-3"},
			{"channel": "lark", "target": "741234567890", "text": "hi", "source_account": "--profile=prod", "idempotency_key": "m3-4"},
		} {
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err == nil {
				t.Fatalf("leading-dash payload accepted: %+v", payload)
			}
		}
	})

	t.Run("MAJOR-4 DirectChats cross-connector DM split, disabled larkcli reason preservation, and no replyPreview refill", func(t *testing.T) {
		// 1) Cross-connector DM split: one connector says owner_dm while another says group -> whole request rejected!
		h1, _, _, _ := outboundTestHub(t)
		h1.f.hello.Locale = string(i18n.En)
		h1.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources:     []string{"lark", "larkcli"},
				DirectChats: true,
			}
		})
		h1.in.conns = []connector.Connector{
			&stubSenderConnector{
				id: "larkcli", name: "Lark CLI",
				prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot,
							ChatScope: connector.OutboundChatScopeOwnerDM, ResolvedTarget: req.Target, ResolvedName: "Alice", Disabled: true,
						}},
					}, nil
				},
			},
			&stubSenderConnector{
				id: "extim", name: "External IM",
				prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, ResolvedName: "Alice",
						}},
					}, nil
				},
			},
		}
		if _, err := h1.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "lark", "target": "oc_example_split_dm", "text": "Must refuse DM split", "idempotency_key": "m4-split",
		})); !isMsgKey(err, "assistant-outbound.larkcli_chat_excluded") {
			t.Fatalf("cross-connector DM split err = %v, want larkcli_chat_excluded", err)
		}

		// 2) Numeric feedId verified as group by extim under DirectChats:true preserves disabled larkcli's honest reason.
		h2, _, _, _ := outboundTestHub(t)
		h2.f.hello.Locale = string(i18n.En)
		h2.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources:     []string{"lark", "larkcli"},
				DirectChats: true,
			}
		})
		h2.in.conns = []connector.Connector{
			&stubSenderConnector{
				id: "larkcli", name: "Lark CLI",
				prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
							ChatScope: connector.OutboundChatScopeUnknown, Disabled: true,
							UnavailableReason: "lark-cli requires an oc_ chat ID.",
						}},
					}, nil
				},
			},
			&stubSenderConnector{
				id: "extim", name: "External IM",
				prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, ResolvedName: "Eng Group",
						}},
					}, nil
				},
			},
		}
		done2 := make(chan error, 1)
		go func() {
			_, err := h2.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "lark", "target": "741234567890", "text": "Group message", "idempotency_key": "m4-feed-group",
			}))
			done2 <- err
		}()
		card2, ok := awaitCard(h2.Service)
		if !ok {
			t.Fatal("missing card for verified feedId group under DirectChats:true")
		}
		var larkOpt *proto.SenderOption
		for i := range card2.SenderOptions {
			if card2.SenderOptions[i].Key == "larkcli:bot" {
				larkOpt = &card2.SenderOptions[i]
			}
		}
		if larkOpt == nil || larkOpt.UnavailableReason != "lark-cli requires an oc_ chat ID." {
			t.Fatalf("disabled larkcli reason overwritten under DirectChats:true: %+v", larkOpt)
		}
		no := false
		_, _ = h2.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card2.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done2

		// 3) When excludedCount > 0, lookupInboxReplyPreview must NEVER refill replyPreview.
		h3, _, _, _ := outboundTestHub(t)
		h3.f.hello.Locale = string(i18n.En)
		h3.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources:     []string{"larkcli"}, // scopes only larkcli, leaving extother non-excluded
				DirectChats: true,
			}
		})
		h3.Service.inbox.Hold()
		h3.Service.inbox.look().Items()["custom:1"] = &InboxItem{
			ID: "custom:1", Source: "customim", Last: "msg_secret_1", Summary: "Cached preview that must not refill",
			Lark: &InboxLark{FeedID: "741234567890", ReplyTo: "msg_secret_1", IsGroup: true},
		}
		h3.Service.inbox.Release()
		h3.in.conns = []connector.Connector{
			&stubSenderConnector{
				id: "larkcli", name: "Lark CLI",
				prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot,
							ChatScope: connector.OutboundChatScopeUnknown, ResolvedTarget: req.Target, ResolvedName: "Group",
						}},
					}, nil
				},
			},
			&stubSenderConnector{
				id: "customim", name: "Custom IM",
				prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					return connector.OutboundPrepareResult{
						Supported:    true,
						ReplyPreview: "Phase1 preview cleared by exclusion",
						Options: []connector.OutboundOption{{
							OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, ResolvedName: "Custom Group",
						}},
					}, nil
				},
			},
		}
		done3 := make(chan error, 1)
		go func() {
			_, err := h3.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "customim", "target": "741234567890", "text": "Reply", "reply_to": "msg_secret_1", "idempotency_key": "m4-norefill",
			}))
			done3 <- err
		}()
		card3, ok := awaitCard(h3.Service)
		if !ok {
			t.Fatal("missing card3")
		}
		if strings.Contains(card3.Summary, "Cached preview that must not refill") ||
			strings.Contains(card3.Summary, "Phase1 preview cleared by exclusion") {
			t.Fatalf("excludedCount > 0 refilled or leaked reply preview:\n%s", card3.Summary)
		}
		_, _ = h3.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card3.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done3
	})

	t.Run("MINOR-1 lookupInboxReplyPreview filters channel family and breaks ties deterministically", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		tOld := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		tNew := tOld.Add(time.Minute)
		h.Service.inbox.Hold()
		h.Service.inbox.look().Items()["other_ch"] = &InboxItem{
			ID: "other_ch", Source: "slack", Last: "m_tie", Summary: "Wrong channel family",
			UpdatedAt: tNew.Add(time.Hour), Lark: &InboxLark{FeedID: "741234567890", ReplyTo: "m_tie", IsGroup: true},
		}
		h.Service.inbox.look().Items()["lark_old"] = &InboxItem{
			ID: "lark_old", Source: "lark", Last: "m_tie", Summary: "Older preview",
			UpdatedAt: tOld, Lark: &InboxLark{FeedID: "741234567890", ReplyTo: "m_tie", IsGroup: true},
		}
		h.Service.inbox.look().Items()["lark_tie_b"] = &InboxItem{
			ID: "lark_tie_b", Source: "lark", Last: "m_tie", Summary: "Tie B preview",
			UpdatedAt: tNew, Lark: &InboxLark{FeedID: "741234567890", ReplyTo: "m_tie", IsGroup: true},
		}
		h.Service.inbox.look().Items()["lark_tie_a"] = &InboxItem{
			ID: "lark_tie_a", Source: "lark", Last: "m_tie", Summary: "Tie A preview",
			UpdatedAt: tNew, Lark: &InboxLark{FeedID: "741234567890", ReplyTo: "m_tie", IsGroup: true},
		}
		h.Service.inbox.Release()

		for range 20 {
			got := h.Service.lookupInboxReplyPreview("larkcli", "741234567890", "m_tie", nil)
			if got != "Tie A preview" {
				t.Fatalf("lookupInboxReplyPreview = %q, want deterministic %q", got, "Tie A preview")
			}
		}
		if gotOther := h.Service.lookupInboxReplyPreview("mail", "741234567890", "m_tie", nil); gotOther != "" {
			t.Fatalf("different channel family leaked preview: %q", gotOther)
		}
	})
}
