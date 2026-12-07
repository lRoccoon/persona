package larkcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func writeFakeOutboundCLI(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-outbound.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  case "${LARKCLI_OUTBOUND_AUTH:-default}" in
    send_as_user)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user"]}}}'
      ;;
    not_logged_in)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"not_logged_in","tokenStatus":"missing"}}}'
      ;;
    *)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly"]}}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  chat=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  case "$ident:$chat" in
    bot:oc_example_nobot_group)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_example_nobot_group)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_nobot_group","name":"Private Project","chat_mode":"group","chat_type":"group"}}'
      ;;
    bot:oc_example_owner_dm)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_example_owner_dm|:oc_example_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_owner_dm","name":"Example Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    bot:oc_example_bot_dm|user:oc_example_bot_dm|:oc_example_bot_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_bot_dm","name":"Example Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    *:oc_example_excluded)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_excluded","name":"Secret Group","chat_mode":"group","chat_type":"group"}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-send" ]; then
  case "${LARKCLI_OUTBOUND_SEND:-ok}" in
    bot_not_in_chat)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    rate_limited)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"message_id":"om_example_sent_42"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  msg=""
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--message-ids" ]; then msg="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  mode="${LARKCLI_OUTBOUND_MGET:-ok}"
  if [ "$ident" = "bot" ] && [ -n "${LARKCLI_OUTBOUND_MGET_BOT:-}" ]; then
    mode="${LARKCLI_OUTBOUND_MGET_BOT}"
  elif [ "$ident" = "user" ] && [ -n "${LARKCLI_OUTBOUND_MGET_USER:-}" ]; then
    mode="${LARKCLI_OUTBOUND_MGET_USER}"
  fi
  case "$mode" in
    missing_scope)
      printf '%s\n' '{"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:message:readonly"}}' >&2
      exit 1
      ;;
    forbidden)
      printf '%s\n' '{"error":{"type":"permission","subtype":"forbidden","message":"forbidden for this chat"}}' >&2
      exit 1
      ;;
    not_found)
      printf '%s\n' '{"error":{"type":"permission","subtype":"not_found","message":"message not found"}}' >&2
      exit 1
      ;;
    not_logged_in)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"not_logged_in","message":"not logged in"}}' >&2
      exit 1
      ;;
    expired)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}' >&2
      exit 1
      ;;
  esac
  case "$msg" in
    om_example_parent_1)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_parent_1","chat_id":"oc_example_group","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Can we ship today?\\nPlease confirm.\"}"}]}}'
      ;;
    om_example_other_chat)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_other_chat","chat_id":"oc_example_other","msg_type":"text","sender":{"name":"Other Peer"},"content":"{\"text\":\"Wrong chat\"}"}]}}'
      ;;
    om_example_bot_dm)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_bot_dm","chat_id":"oc_example_bot_dm","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Bot DM msg\"}"}]}}'
      ;;
    om_example_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_owner_dm","chat_id":"oc_example_owner_dm","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Owner DM msg\"}"}]}}'
      ;;
    om_example_missing)
      printf '%s\n' '{"ok":true,"data":{"messages":[]}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"messages":[]}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-reply" ]; then
  case "${LARKCLI_OUTBOUND_REPLY:-ok}" in
    bot_not_in_chat)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    echo_parent)
      msg=""
      prev=""
      for arg in "$@"; do
        if [ "$prev" = "--message-id" ]; then msg="$arg"; fi
        prev="$arg"
      done
      printf '{"ok":true,"data":{"message_id":"%s"}}\n' "$msg"
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"message_id":"om_example_reply_99"}}'
      ;;
  esac
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestLarkCLIOutboundPrepareOptionsAndVisibility(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	if !c.Manifest().Has(connectorwire.CapOutboundSend) {
		t.Fatal("larkcli manifest must declare CapOutboundSend")
	}
	if _, ok := connectorwire.OutboundSenderOf(c); !ok {
		t.Fatal("OutboundSenderOf(larkcli) = false, want true")
	}

	// Non-lark channel returns Supported: false.
	unsup, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "mail", Target: "example@example.com", Text: "hello",
	})
	if err != nil || unsup.Supported || len(unsup.Options) != 0 {
		t.Fatalf("non-lark prepare = %+v, err=%v", unsup, err)
	}

	// Default auth (no im:message:send_as_user, default bot): emits ONLY larkcli:bot (clean picker).
	prep, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_group", Text: "hello",
	})
	if err != nil || !prep.Supported || len(prep.Options) != 1 {
		t.Fatalf("group prepare = %+v, err=%v", prep, err)
	}
	if opt := prep.Options[0]; opt.OptionKey != "bot" || opt.Disabled || opt.Identity != connectorwire.OutboundIdentityBot ||
		opt.ChatScope != connectorwire.OutboundChatScopeGroup || opt.ResolvedName != "Example Team" {
		t.Fatalf("bot option = %+v", opt)
	}

	// Bot not in group -> bot option is Disabled with clear reason, chat_scope=group.
	noBot, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_example_nobot_group", Text: "hello",
	})
	if err != nil || !noBot.Supported || len(noBot.Options) != 1 {
		t.Fatalf("nobot group prepare = %+v, err=%v", noBot, err)
	}
	if opt := noBot.Options[0]; !opt.Disabled || opt.UnavailableReason == "" ||
		opt.ChatScope != connectorwire.OutboundChatScopeGroup || opt.ResolvedName != "Private Project" {
		t.Fatalf("nobot group option = %+v", opt)
	}

	// Owner 1:1 DM where bot is not in chat -> bot option disabled, chat_scope=owner_dm.
	ownerDM, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(ownerDM.Options) != 1 {
		t.Fatalf("owner dm prepare = %+v, err=%v", ownerDM, err)
	}
	if opt := ownerDM.Options[0]; !opt.Disabled || opt.ChatScope != connectorwire.OutboundChatScopeOwnerDM {
		t.Fatalf("owner dm option = %+v", opt)
	}

	// Bot 1:1 DM where bot IS in chat -> bot option enabled, chat_scope=bot_dm.
	botDM, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_bot_dm", Text: "hello",
	})
	if err != nil || len(botDM.Options) != 1 {
		t.Fatalf("bot dm prepare = %+v, err=%v", botDM, err)
	}
	if opt := botDM.Options[0]; opt.Disabled || opt.ChatScope != connectorwire.OutboundChatScopeBotDM {
		t.Fatalf("bot dm option = %+v", opt)
	}

	// Default identity is user, scope missing -> larkcli:user IS emitted, marked disabled with missing scope reason.
	prefCtx := connectorwire.WithPreferredOutboundIdentity(context.Background(), connectorwire.OutboundIdentityUser)
	withUserDisabled, err := c.PrepareOutbound(prefCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_group", Text: "hello",
	})
	if err != nil || len(withUserDisabled.Options) != 2 {
		t.Fatalf("preferred user prepare = %+v, err=%v", withUserDisabled, err)
	}
	if u := withUserDisabled.Options[1]; u.OptionKey != "user" || !u.Disabled || !strings.Contains(u.UnavailableReason, sendAsUserScope) {
		t.Fatalf("disabled user option = %+v", u)
	}

	// Auth with im:message:send_as_user scope -> larkcli:user IS emitted and enabled even when default is bot!
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r2 := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c2 := NewWithRunner(r2)
	withUserEnabled, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(withUserEnabled.Options) != 2 {
		t.Fatalf("send_as_user prepare = %+v, err=%v", withUserEnabled, err)
	}
	if u := withUserEnabled.Options[1]; u.OptionKey != "user" || u.Disabled || u.Identity != connectorwire.OutboundIdentityUser ||
		u.ChatScope != connectorwire.OutboundChatScopeOwnerDM || !strings.Contains(u.Label, "Example Owner") {
		t.Fatalf("enabled user option = %+v", u)
	}

	// Excluded chat under visibility rules must NOT expose chat name or chat scope.
	if err := c2.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	excl, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_excluded", Text: "hello",
	})
	if err != nil || len(excl.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", excl, err)
	}
	for _, opt := range excl.Options {
		if opt.ResolvedName != "" || strings.Contains(opt.Detail, "Secret Group") || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded chat leaked metadata: %+v", opt)
		}
	}

	// Direct-chats visibility exclusion must suppress p2p DM metadata even after GetChat lookup.
	if err := c2.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	exclDM, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(exclDM.Options) == 0 {
		t.Fatalf("excluded dm prepare = %+v, err=%v", exclDM, err)
	}
	for _, opt := range exclDM.Options {
		if opt.ResolvedName != "" || strings.Contains(opt.Detail, "Example Peer") || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded direct chat leaked metadata: %+v", opt)
		}
	}
}

func TestLarkCLIOutboundSendStrictIdentityAndNoFallback(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "send.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	// Invalid option_key is refused without invoking CLI.
	bad, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_bad", OptionKey: "admin", Channel: "lark", Target: "oc_example_group", Text: "hi",
	})
	if err != nil || bad.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bad option_key = %+v, err=%v", bad, err)
	}

	// Sending as bot invokes --as bot and returns receipt + recall_action + target.identity="bot".
	resBot, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_bot", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Hello as bot",
	})
	if err != nil || resBot.Outcome != connectorwire.OutboundOutcomeSent || resBot.MessageRef != "om_example_sent_42" ||
		resBot.RecallAction != "message_send" || resBot.Target["identity"] != "bot" || resBot.Target["chat"] != "oc_example_group" {
		t.Fatalf("bot send = %+v, err=%v", resBot, err)
	}

	// Sending as user invokes --as user and records target.identity="user".
	resUser, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_user", OptionKey: "user", Channel: "larkcli", Target: "oc_example_group", Text: "Hello as user",
	})
	if err != nil || resUser.Outcome != connectorwire.OutboundOutcomeSent || resUser.Target["identity"] != "user" {
		t.Fatalf("user send = %+v, err=%v", resUser, err)
	}

	// Bot failure returns Refused and NEVER falls back to --as user.
	t.Setenv("LARKCLI_OUTBOUND_SEND", "bot_not_in_chat")
	beforeLog, _ := os.ReadFile(logPath)
	failed, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_fail", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Should fail",
	})
	if err != nil || failed.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bot_not_in_chat send = %+v, err=%v", failed, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	delta := strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as user") {
		t.Fatalf("bot failure fell back or used wrong identity: %q", delta)
	}

	// Rate limit maps to Unavailable.
	t.Setenv("LARKCLI_OUTBOUND_SEND", "rate_limited")
	limited, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_limit", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Limited",
	})
	if err != nil || limited.Outcome != connectorwire.OutboundOutcomeUnavailable {
		t.Fatalf("rate_limited send = %+v, err=%v", limited, err)
	}
}

func TestLarkCLIOutboundReplyAndThreadFidelity(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "reply.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	// 1. Non-oc_ target (e.g. phase 1 with private numeric target) returns immediately with ZERO CLI calls.
	nonOC, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "700123456", Text: "hi",
	})
	if err != nil || !nonOC.Supported || len(nonOC.Options) != 1 || !nonOC.Options[0].Disabled || nonOC.Options[0].ResolvedTarget != "" {
		t.Fatalf("non-oc prepare = %+v, err=%v", nonOC, err)
	}
	if _, statErr := os.Stat(logPath); !os.IsNotExist(statErr) {
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("non-oc prepare must make zero CLI calls, got log: %q", string(raw))
	}

	// 2. Native om_ reply (plain and thread) keeps options enabled with NO cross-channel hint.
	for _, inThread := range []bool{false, true} {
		native, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
			Channel: "lark", Target: "oc_example_group", Text: "hi",
			ReplyTo: "om_example_parent_1", ReplyInThread: inThread,
		})
		if err != nil || len(native.Options) != 2 {
			t.Fatalf("native prepare (inThread=%v) = %+v, err=%v", inThread, native, err)
		}
		for _, opt := range native.Options {
			if opt.Disabled || opt.Hint != "" {
				t.Fatalf("native om_ option (inThread=%v) should be enabled without hint: %+v", inThread, opt)
			}
		}
	}

	// 3. Cross-channel non-om_ plain quote-reply: enabled options stay enabled with explicit Hint;
	// already-disabled options (bot not in chat) keep their primary reason without misleading Hint.
	enCtx := i18n.With(context.Background(), i18n.En)
	crossQuote, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_nobot_group", Text: "hi",
		ReplyTo: "700987654", ReplyInThread: false,
	})
	if err != nil || len(crossQuote.Options) != 2 {
		t.Fatalf("cross-channel quote prepare = %+v, err=%v", crossQuote, err)
	}
	if botOpt := crossQuote.Options[0]; !botOpt.Disabled || botOpt.Hint != "" ||
		botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("disabled bot option on cross-channel quote = %+v", botOpt)
	}
	if userOpt := crossQuote.Options[1]; userOpt.Disabled ||
		userOpt.Hint != i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_reply_as_new") {
		t.Fatalf("enabled user option on cross-channel quote = %+v", userOpt)
	}

	// 4. Cross-channel non-om_ thread reply (or empty reply_to with reply_in_thread): FAIL CLOSED!
	for _, badReply := range []string{"700987654", "", "om_", "om_bad id"} {
		crossThread, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "lark", Target: "oc_example_group", Text: "hi",
			ReplyTo: badReply, ReplyInThread: true,
		})
		if err != nil || len(crossThread.Options) != 2 {
			t.Fatalf("cross-channel thread prepare (%q) = %+v, err=%v", badReply, crossThread, err)
		}
		for _, opt := range crossThread.Options {
			if !opt.Disabled || opt.Hint != "" ||
				opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_thread_unsupported") {
				t.Fatalf("cross-channel thread option (%q) must be disabled without hint: %+v", badReply, opt)
			}
		}
	}

	// Verify zh-Hans and ja localizations exist and are distinct from raw keys.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{
			"assistant-outbound.larkcli_cross_channel_thread_unsupported",
			"assistant-outbound.larkcli_cross_channel_reply_as_new",
			"assistant-outbound.larkcli_chat_excluded",
			"assistant-outbound.larkcli_reply_target_mismatch",
		} {
			got := i18n.T(lang, key)
			if got == "" || got == key {
				t.Fatalf("missing localization for %s %s: %q", lang, key, got)
			}
		}
	}

	// 5. SendOutbound with native om_ quote-reply invokes +messages-reply WITHOUT --reply-in-thread.
	beforeLog, _ := os.ReadFile(logPath)
	quoteRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_quote_1", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Quote reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: false,
	})
	if err != nil || quoteRes.Outcome != connectorwire.OutboundOutcomeSent ||
		quoteRes.MessageRef != "om_example_reply_99" || quoteRes.RecallAction != "message_send" ||
		quoteRes.Target["chat"] != "oc_example_group" || quoteRes.Target["identity"] != "bot" {
		t.Fatalf("native quote send = %+v, err=%v", quoteRes, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	delta := strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-reply") || !strings.Contains(delta, "--message-id om_example_parent_1") ||
		!strings.Contains(delta, "--as bot") || strings.Contains(delta, "--reply-in-thread") {
		t.Fatalf("native quote CLI args = %q", delta)
	}

	// 6. SendOutbound with native om_ thread reply invokes +messages-reply WITH --reply-in-thread as user.
	beforeLog = afterLog
	threadRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_thread_1", OptionKey: "user", Channel: "lark",
		Target: "oc_example_group", Text: "Thread reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || threadRes.Outcome != connectorwire.OutboundOutcomeSent ||
		threadRes.MessageRef != "om_example_reply_99" || threadRes.Target["identity"] != "user" {
		t.Fatalf("native thread send = %+v, err=%v", threadRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-reply") || !strings.Contains(delta, "--reply-in-thread") || !strings.Contains(delta, "--as user") {
		t.Fatalf("native thread CLI args = %q", delta)
	}

	// 7. Parent message_id echo guard: if CLI echoes the replied-to parent id, MessageRef MUST be cleared to "".
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "echo_parent")
	echoRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_echo_parent", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Topic reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || echoRes.Outcome != connectorwire.OutboundOutcomeSent || echoRes.MessageRef != "" {
		t.Fatalf("echoed parent message_ref must be cleared: %+v, err=%v", echoRes, err)
	}

	// 8. Cross-channel non-om_ thread reply fails closed (Refused) with ZERO CLI invocations!
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "ok")
	beforeLog, _ = os.ReadFile(logPath)
	for _, badReply := range []string{"700987654", "", "om_"} {
		refused, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_refuse_thread_" + badReply, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: badReply, ReplyInThread: true,
		})
		if err != nil || refused.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("cross-channel thread send (%q) = %+v, err=%v, want refused", badReply, refused, err)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("refused cross-channel thread send invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	// 9. Cross-channel non-om_ plain quote-reply falls back cleanly to +messages-send (matching PrepareOutbound Hint).
	beforeLog = afterLog
	fallbackRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_cross_quote", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "New chat message",
		ReplyTo: "700987654", ReplyInThread: false,
	})
	if err != nil || fallbackRes.Outcome != connectorwire.OutboundOutcomeSent || fallbackRes.MessageRef != "om_example_sent_42" {
		t.Fatalf("cross-channel quote send = %+v, err=%v", fallbackRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-send") || strings.Contains(delta, "+messages-reply") {
		t.Fatalf("cross-channel quote CLI args = %q", delta)
	}

	// 10. Bot reply failure returns Refused and NEVER falls back to --as user or +messages-send.
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "bot_not_in_chat")
	beforeLog = afterLog
	botFail, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_reply_bot_fail", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Bot reply fail",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || botFail.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bot reply failure = %+v, err=%v, want refused", botFail, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as user") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("bot reply failure fell back: %q", delta)
	}

	// 11. Trimmed RequestKey is forwarded cleanly to CLI without whitespace.
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "ok")
	beforeLog = afterLog
	trimRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "  rk_trimmed_1  ", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Trimmed key",
	})
	if err != nil || trimRes.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("trimmed RequestKey send = %+v, err=%v", trimRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--idempotency-key rk_trimmed_1 ") && !strings.HasSuffix(strings.TrimSpace(delta), "--idempotency-key rk_trimmed_1") {
		if !strings.Contains(delta, "--idempotency-key rk_trimmed_1") || strings.Contains(delta, "--idempotency-key   rk_trimmed_1") {
			t.Fatalf("RequestKey was not trimmed before CLI invocation: %q", delta)
		}
	}

	// 12. Same-chat reply_to ownership verification refuses cross-chat and missing messages with ZERO +messages-reply calls.
	beforeLog = afterLog
	for _, badMsg := range []string{"om_example_other_chat", "om_example_missing"} {
		mismatch, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_mismatch_" + badMsg, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Cross-chat spoof",
			ReplyTo: badMsg, ReplyInThread: false,
		})
		if err != nil || mismatch.Outcome != connectorwire.OutboundOutcomeRefused ||
			mismatch.Reason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
			t.Fatalf("mismatch (%s) = %+v, err=%v, want refused mismatch", badMsg, mismatch, err)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if strings.Contains(delta, "+messages-reply") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("cross-chat reply_to invoked write CLI: %q", delta)
	}

	// 13. In-memory inboxThings mismatch refuses with ZERO CLI calls.
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_other": {Last: "om_example_mem_other"},
	}
	c.inboxMu.Unlock()
	beforeLog = afterLog
	memMismatch, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_mem_mismatch", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Mem mismatch",
		ReplyTo: "om_example_mem_other", ReplyInThread: true,
	})
	if err != nil || memMismatch.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("in-memory mismatch = %+v, err=%v, want refused", memMismatch, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("in-memory mismatch invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	// 14. Strict fail-closed matrix on mget errors:
	// (a) mget returning not_found or pure forbidden (non-missing-scope) MUST fail closed (Refused, zero writes).
	beforeLog = afterLog
	for _, mode := range []string{"not_found", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET", mode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_mget_fail_" + mode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("bot mget=%s -> %+v, err=%v, want refused", mode, res, err)
		}
	}
	// (b) bot missing_scope + user not_found/forbidden MUST fail closed (Refused, zero writes).
	t.Setenv("LARKCLI_OUTBOUND_MGET", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	for _, userMode := range []string{"not_found", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_bot_ms_user_" + userMode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("bot missing_scope + user %s -> %+v, err=%v, want refused", userMode, res, err)
		}
	}
	// (c) identity == "user" NEVER fails open on not_logged_in, expired, forbidden, or missing_scope!
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	for _, tc := range []struct {
		mode        string
		wantOutcome connectorwire.OutboundOutcome
	}{
		{"not_logged_in", connectorwire.OutboundOutcomeUnavailable},
		{"expired", connectorwire.OutboundOutcomeUnavailable},
		{"forbidden", connectorwire.OutboundOutcomeRefused},
		{"missing_scope", connectorwire.OutboundOutcomeRefused},
		{"not_found", connectorwire.OutboundOutcomeRefused},
	} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", tc.mode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_user_fail_" + tc.mode, OptionKey: "user", Channel: "lark",
			Target: "oc_example_group", Text: "User must fail closed",
			ReplyTo: "om_example_parent_1", ReplyInThread: true,
		})
		if err != nil || res.Outcome != tc.wantOutcome {
			t.Fatalf("user mget=%s -> %+v, err=%v, want outcome=%s", tc.mode, res, err, tc.wantOutcome)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if strings.Contains(delta, "+messages-reply") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("fail-closed mget cases invoked write CLI: %q", delta)
	}
	// (d) Bot-only missing-scope fallback succeeds ONLY when bot lacks scope AND user lacks read capability (not_logged_in / missing_scope).
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	for _, userMode := range []string{"not_logged_in", "missing_scope"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		botOnlyRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_bot_only_" + userMode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Bot only reply",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || botOnlyRes.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("bot-only missing_scope + user %s -> %+v, err=%v, want sent", userMode, botOnlyRes, err)
		}
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET", "ok")

	// 15. Visibility-excluded chats make ZERO CLI calls in PrepareOutbound, disable options, and refuse in SendOutbound with ZERO writes.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	beforeLog, _ = os.ReadFile(logPath)
	exclPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_excluded", Text: "hi",
	})
	if err != nil || len(exclPrep.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", exclPrep, err)
	}
	for _, opt := range exclPrep.Options {
		if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded") ||
			opt.ResolvedName != "" || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded prepare option = %+v", opt)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("explicitly excluded PrepareOutbound must make zero CLI calls: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
	beforeLog = afterLog
	exclSend, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_excl_send", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_excluded", Text: "Must refuse excluded",
	})
	if err != nil || exclSend.Outcome != connectorwire.OutboundOutcomeRefused ||
		exclSend.Reason != i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded") {
		t.Fatalf("excluded send = %+v, err=%v, want refused excluded", exclSend, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("excluded send invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
	if err := c.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	exclDMSend, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_excl_dm", OptionKey: "user", Channel: "lark",
		Target: "oc_example_owner_dm", Text: "Must refuse excluded DM",
	})
	if err != nil || exclDMSend.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("excluded DM send = %+v, err=%v, want refused", exclDMSend, err)
	}
}

func TestLarkCLIOutboundPrepareReplyVerificationAndPreview(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound-reply-prep.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)
	enCtx := i18n.With(context.Background(), i18n.En)

	// 1. Same-chat om_ reply_to verifies cleanly and extracts concise ReplyPreview.
	okPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Yes, shipping now.",
		ReplyTo: "om_example_parent_1",
	})
	if err != nil || !okPrep.Supported || len(okPrep.Options) != 2 {
		t.Fatalf("same-chat reply prepare = %+v, err=%v", okPrep, err)
	}
	if okPrep.Options[0].Disabled || okPrep.Options[1].Disabled {
		t.Fatalf("expected bot and user options enabled for same-chat reply: %+v", okPrep.Options)
	}
	if okPrep.ReplyPreview != "Example Peer: Can we ship today? Please confirm." {
		t.Fatalf("ReplyPreview = %q, want %q", okPrep.ReplyPreview, "Example Peer: Can we ship today? Please confirm.")
	}

	// 2. Cross-chat om_ reply_to disables all options with mismatch reason and clears ReplyPreview.
	mismatchPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Mismatch",
		ReplyTo: "om_example_other_chat",
	})
	if err != nil || len(mismatchPrep.Options) != 2 {
		t.Fatalf("mismatch prepare = %+v, err=%v", mismatchPrep, err)
	}
	for _, opt := range mismatchPrep.Options {
		if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
			t.Fatalf("mismatch option = %+v, want disabled mismatch", opt)
		}
	}
	if mismatchPrep.ReplyPreview != "" {
		t.Fatalf("mismatch leaked ReplyPreview: %q", mismatchPrep.ReplyPreview)
	}

	// 3. Missing om_ reply_to fails closed (all options disabled, empty ReplyPreview).
	missingPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Missing",
		ReplyTo: "om_example_missing",
	})
	if err != nil || len(missingPrep.Options) != 2 {
		t.Fatalf("missing prepare = %+v, err=%v", missingPrep, err)
	}
	for _, opt := range missingPrep.Options {
		if !opt.Disabled {
			t.Fatalf("missing reply option must be disabled: %+v", opt)
		}
	}
	if missingPrep.ReplyPreview != "" {
		t.Fatalf("missing leaked ReplyPreview: %q", missingPrep.ReplyPreview)
	}

	// 4. Bot-only missing_scope tolerance NEVER propagates to user option (confirmedSameChat stays false).
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "missing_scope")
	scopePrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Scope check",
		ReplyTo: "om_example_parent_1",
	})
	if err != nil || len(scopePrep.Options) != 2 {
		t.Fatalf("scope prepare = %+v, err=%v", scopePrep, err)
	}
	if scopePrep.Options[0].Disabled {
		t.Fatalf("bot-only missing_scope fallback unexpectedly disabled bot option: %+v", scopePrep.Options[0])
	}
	if !scopePrep.Options[1].Disabled {
		t.Fatalf("user option must NOT inherit bot missing_scope fallback: %+v", scopePrep.Options[1])
	}
	if scopePrep.ReplyPreview != "" {
		t.Fatalf("unconfirmed scope fallback must not emit ReplyPreview: %q", scopePrep.ReplyPreview)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")

	// 5. Explicitly excluded chat with reply_to makes ZERO CLI calls and leaks ZERO preview.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	beforeLog, _ := os.ReadFile(logPath)
	exclPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_excluded",
		Text:    "Excluded reply",
		ReplyTo: "om_example_parent_1",
	})
	if err != nil || len(exclPrep.Options) == 0 {
		t.Fatalf("excluded reply prepare = %+v, err=%v", exclPrep, err)
	}
	if exclPrep.ReplyPreview != "" {
		t.Fatalf("excluded chat leaked ReplyPreview: %q", exclPrep.ReplyPreview)
	}
	afterLog, _ := os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("excluded reply PrepareOutbound invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
}

func TestLarkCLIMessageChatReaderStrictFailClosed(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "message-chat.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	if _, ok := connectorwire.MessageChatReaderOf(c); !ok {
		t.Fatal("larkcli connector must implement connectorwire.MessageChatReader")
	}

	// 1. Positive bot lookup resolves owning chat_id via MessageChatIDAs.
	chatID, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1")
	if err != nil || !found || chatID != "oc_example_group" {
		t.Fatalf("bot lookup = (%q, %v, %v), want (oc_example_group, true, nil)", chatID, found, err)
	}

	// 2. Cross-chat message resolves its real owning chat_id (oc_example_other).
	otherChat, found, err := c.MessageChat(context.Background(), "bot", "om_example_other_chat")
	if err != nil || !found || otherChat != "oc_example_other" {
		t.Fatalf("cross-chat lookup = (%q, %v, %v), want (oc_example_other, true, nil)", otherChat, found, err)
	}

	// 3. Missing message fails closed (found=false).
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_missing"); err != nil || found || cid != "" {
		t.Fatalf("missing message = (%q, %v, %v), want empty/false", cid, found, err)
	}

	// 4. Invalid identity, non-om message ID, CLI flag injection, and nil runner fail closed with error.
	if _, _, err := c.MessageChat(context.Background(), "admin", "om_example_parent_1"); err == nil {
		t.Fatal("invalid identity accepted")
	}
	for _, badMsg := range []string{"", "7499991", "--flag", "om_", "om_bad id"} {
		if _, _, err := c.MessageChat(context.Background(), "bot", badMsg); err == nil {
			t.Fatalf("invalid message id %q accepted", badMsg)
		}
	}
	nilRunnerConn := NewWithRunner(nil)
	if _, _, err := nilRunnerConn.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil {
		t.Fatal("nil runner accepted")
	}

	// 5. Bot missing_scope + user readable succeeds read-only; bot missing_scope + user unreadable STRICTLY FAILS CLOSED.
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err != nil || !found || cid != "oc_example_group" {
		t.Fatalf("bot missing_scope + user ok = (%q, %v, %v), want oc_example_group", cid, found, err)
	}
	for _, userMode := range []string{"not_logged_in", "missing_scope", "expired", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil || found || cid != "" {
			t.Fatalf("bot missing_scope + user %s MUST fail closed, got (%q, %v, %v)", userMode, cid, found, err)
		}
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "forbidden")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil || found || cid != "" {
		t.Fatalf("bot forbidden MUST fail closed without user fallback, got (%q, %v, %v)", cid, found, err)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")

	// 6. In-memory inboxThings hit returns chat_id with zero CLI calls, and visibility-excluded chats fail closed.
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_mem": {
			Last: "om_example_mem_1",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_mem"}},
		},
	}
	c.inboxMu.Unlock()
	beforeLog, _ := os.ReadFile(logPath)
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_mem_1"); err != nil || !found || cid != "oc_example_mem" {
		t.Fatalf("in-memory lookup = (%q, %v, %v), want oc_example_mem", cid, found, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("in-memory MessageChat hit invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	if err := c.SetManagedInboxVisibility([]string{"oc_example_mem", "oc_example_group"}, false); err != nil {
		t.Fatal(err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_mem_1"); err != nil || found || cid != "" {
		t.Fatalf("excluded in-memory chat leaked = (%q, %v, %v)", cid, found, err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err != nil || found || cid != "" {
		t.Fatalf("excluded CLI chat leaked = (%q, %v, %v)", cid, found, err)
	}

	// 7. DirectChats visibility exclusion blocks CLI lookups for bot_dm and owner_dm while allowing verified group chats.
	if err := c.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_bot_dm"); err != nil || found || cid != "" {
		t.Fatalf("DirectChats excluded bot_dm leaked = (%q, %v, %v)", cid, found, err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "user", "om_example_owner_dm"); err != nil || found || cid != "" {
		t.Fatalf("DirectChats excluded user owner_dm leaked = (%q, %v, %v)", cid, found, err)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_owner_dm"); err != nil || found || cid != "" {
		t.Fatalf("DirectChats excluded bot->user fallback owner_dm leaked = (%q, %v, %v)", cid, found, err)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err != nil || !found || cid != "oc_example_group" {
		t.Fatalf("DirectChats excluded must still allow group lookup = (%q, %v, %v), want oc_example_group", cid, found, err)
	}

	// 8. Deterministic fail-closed scan of inboxThings when duplicate Last entries conflict or any match is excluded.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded_dup"}, false); err != nil {
		t.Fatal(err)
	}
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_dup_a": {
			Last: "om_example_dup_conflict",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_dup_a"}},
		},
		"larkcli:chat:oc_example_dup_b": {
			Last: "om_example_dup_conflict",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_dup_b"}},
		},
		"larkcli:chat:oc_example_ok_dup": {
			Last: "om_example_dup_excl",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_ok_dup"}},
		},
		"larkcli:chat:oc_example_excluded_dup": {
			Last: "om_example_dup_excl",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_excluded_dup"}},
		},
		"larkcli:chat:oc_example_same_dup": {
			Last: "om_example_dup_same",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_same_dup"}},
		},
		"larkcli:chat:oc_example_same_dup:thread:omt_1": {
			Last: "om_example_dup_same",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_same_dup"}},
		},
	}
	c.inboxMu.Unlock()
	for i := 0; i < 16; i++ {
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_dup_conflict"); err != nil || found || cid != "" {
			t.Fatalf("conflicting duplicate inboxThings must fail closed (iter %d): (%q, %v, %v)", i, cid, found, err)
		}
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_dup_excl"); err != nil || found || cid != "" {
			t.Fatalf("partially excluded duplicate inboxThings must fail closed (iter %d): (%q, %v, %v)", i, cid, found, err)
		}
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_dup_same"); err != nil || !found || cid != "oc_example_same_dup" {
			t.Fatalf("same-chat duplicate inboxThings should succeed (iter %d): (%q, %v, %v)", i, cid, found, err)
		}
	}

	// 9. Under bot missing_scope + user not_logged_in, PrepareOutbound keeps bot enabled for manual cards,
	//    while MessageChat strictly fails closed so standing auto-sends never bypass verification.
	if err := c.SetManagedInboxVisibility(nil, false); err != nil {
		t.Fatal(err)
	}
	c.inboxMu.Lock()
	c.inboxThings = nil
	c.inboxMu.Unlock()
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "not_logged_in")
	prep, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_example_group", Text: "Reply", ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || len(prep.Options) == 0 || prep.Options[0].Disabled || prep.ReplyPreview != "" {
		t.Fatalf("bot-only missing_scope prepare = %+v, err=%v", prep, err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil || found || cid != "" {
		t.Fatalf("bot missing_scope + user not_logged_in MessageChat MUST fail closed: (%q, %v, %v)", cid, found, err)
	}
}

func TestLarkCLIOutboundPrepareMentionDegradationHints(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "mentions-hint.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 10 * time.Second})
	c := NewWithRunner(r)

	// 1. Numeric user_id emits localized plain-text hint on enabled options across all locales,
	//    while ou_ and all mentions produce NO degradation hint.
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Sent as plain text via lark-cli (no real mention): @Alice Chen."},
		{i18n.ZhHans, "通过 lark-cli 发送时，@Alice Chen 将作为纯文本发送（不会触发真实 @ 提醒）。"},
		{i18n.Ja, "lark-cli 経由で送信すると、@Alice Chen は通常テキストになります（メンション通知なし）。"},
	} {
		ctx := i18n.With(context.Background(), tc.lang)
		prep, err := c.PrepareOutbound(ctx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "@Alice Chen @Bob please check",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
				{Ref: "ou_synthetic_bob", Name: "Bob"},
				{Ref: "all", Name: "All"},
			},
		})
		if err != nil || len(prep.Options) != 2 {
			t.Fatalf("lang=%s prepare = %+v, err=%v", tc.lang, prep, err)
		}
		for _, opt := range prep.Options {
			if opt.Disabled {
				t.Fatalf("lang=%s option unexpectedly disabled: %+v", tc.lang, opt)
			}
			if opt.Hint != tc.want {
				t.Fatalf("lang=%s option %s hint = %q, want %q", tc.lang, opt.OptionKey, opt.Hint, tc.want)
			}
		}

		// Native ou_/all only -> no degradation hint.
		cleanPrep, err := c.PrepareOutbound(ctx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "@Bob @All please check",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "ou_synthetic_bob", Name: "Bob"},
				{Ref: "all", Name: "All"},
			},
		})
		if err != nil {
			t.Fatalf("lang=%s clean prepare err = %v", tc.lang, err)
		}
		for _, opt := range cleanPrep.Options {
			if opt.Hint != "" {
				t.Fatalf("lang=%s ou_/all option unexpectedly had hint %q", tc.lang, opt.Hint)
			}
		}
	}

	// 2. Combines cleanly with cross-channel reply_as_new hint without overwriting it, and NEVER
	//    attaches a hint to disabled or excluded options.
	enCtx := i18n.With(context.Background(), i18n.En)
	combined, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark",
		Target:  "oc_example_group",
		Text:    "@Alice Chen check",
		ReplyTo: "700999888",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "7000000000000000001", Name: "Alice Chen"},
		},
	})
	if err != nil || len(combined.Options) != 2 {
		t.Fatalf("combined prepare = %+v, err=%v", combined, err)
	}
	for _, opt := range combined.Options {
		if !strings.Contains(opt.Hint, "without quoting") || !strings.Contains(opt.Hint, "@Alice Chen") {
			t.Fatalf("combined hint lost one part: %q", opt.Hint)
		}
	}

	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	excl, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_excluded",
		Text:    "@Alice Chen check",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "7000000000000000001", Name: "Alice Chen"},
		},
	})
	if err != nil || len(excl.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", excl, err)
	}
	for _, opt := range excl.Options {
		if !opt.Disabled || opt.Hint != "" {
			t.Fatalf("excluded option must stay disabled with empty hint: %+v", opt)
		}
	}

	// 3. Whitespace-padded open_id/all refs are NOT treated as native <at> refs, and >80-rune names truncate with "…".
	if isLarkCLIAtTagRef(" ou_synthetic_1 ") || isLarkCLIAtTagRef(" all ") {
		t.Fatal("isLarkCLIAtTagRef must reject whitespace-padded refs")
	}
	longLabel := sanitizeLarkCLIMentionLabel(strings.Repeat("A", 85))
	if want := strings.Repeat("A", 80) + "…"; longLabel != want {
		t.Fatalf("sanitizeLarkCLIMentionLabel(>80 runes) = %q, want %q", longLabel, want)
	}
}

func TestLarkCLIOutboundAndInboxReplyCard2Rendering(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound-card.log")
	bin := writeFakeOutboundCLI(t, logPath)
	c := NewWithRunner(adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second}))

	structured := "@Alice Chen\n# Daily Summary\n\n**空数据边界：**当前全部通过\n- [Check PR](https://example.com/pr/1)" // i18n-ignore: CJK bold fixture
	mentions := []connectorwire.OutboundMention{{Ref: "ou_synthetic_alice", Name: "Alice Chen"}}

	// 1. Bot SendOutbound with structured Markdown renders Card JSON 2.0 with mention footer.
	res, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "bot",
		Target:     "oc_example_group",
		Text:       structured,
		Mentions:   mentions,
		RequestKey: "req_card_send_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot card) = (%+v, %v)", res, err)
	}

	// 2. Bot SendOutbound reply-in-thread with structured Markdown uses +messages-reply --msg-type interactive.
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:       "larkcli",
		OptionKey:     "bot",
		Target:        "oc_example_group",
		ReplyTo:       "om_example_parent_1",
		ReplyInThread: true,
		Text:          structured,
		Mentions:      mentions,
		RequestKey:    "req_card_reply_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot card reply) = (%+v, %v)", res, err)
	}

	// 3. User SendOutbound with identical structured Markdown stays plain text.
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "user",
		Target:     "oc_example_group",
		Text:       structured,
		Mentions:   mentions,
		RequestKey: "req_card_user_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(user text) = (%+v, %v)", res, err)
	}

	// 4. Bot Inbox ReplyRef with structured Markdown renders Card JSON 2.0; plain chat stays text.
	if _, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
		Thread:   "larkcli:chat:oc_example_group:thread:omt_1",
		Last:     "om_example_parent_1",
		Text:     structured,
		ClientID: "cid_inbox_card_1",
		Mentions: []connectorwire.InboxMention{{ID: "ou_synthetic_alice", Name: "Alice Chen"}},
	}); err != nil {
		t.Fatalf("ReplyRef(bot card) err = %v", err)
	}
	if _, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
		Thread:   "larkcli:chat:oc_example_group:thread:omt_1",
		Last:     "om_example_parent_1",
		Text:     "Sounds good, thanks!",
		ClientID: "cid_inbox_plain_1",
	}); err != nil {
		t.Fatalf("ReplyRef(bot plain) err = %v", err)
	}

	// 5. Oversized structured Markdown (> 30,000 bytes) falls back cleanly to plain text in one send.
	oversized := "# Huge Report\n\n" + strings.Repeat("a", 31000)
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "bot",
		Target:     "oc_example_group",
		Text:       oversized,
		RequestKey: "req_card_over_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot oversized) = (%+v, %v)", res, err)
	}

	// 6. Leading space-joined mentions before an H1 heading strip cleanly into the footer
	//    so H1 promotes to heading-2 even when followed only by plain prose.
	leadingSpaceH1 := "@Alice Chen @Bob # Weekly Digest\n\nPlease ask @Alice Chen to confirm."
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "bot",
		Target:     "oc_example_group",
		Text:       leadingSpaceH1,
		Mentions:   []connectorwire.OutboundMention{{Ref: "ou_synthetic_alice", Name: "Alice Chen"}, {Ref: "ou_synthetic_bob", Name: "Bob"}},
		RequestKey: "req_card_leading_space_h1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot leading space h1) = (%+v, %v)", res, err)
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(rawLog)
	checks := []struct {
		name string
		want string
	}{
		{"bot send interactive", "+messages-send --chat-id oc_example_group --msg-type interactive --content "},
		{"bot send idempotency", "--idempotency-key req_card_send_1 --as bot"},
		{"bot reply interactive", "+messages-reply --message-id om_example_parent_1 --msg-type interactive --content "},
		{"bot reply idempotency", "--idempotency-key req_card_reply_1 --reply-in-thread --as bot"},
		{"user send plain text", "--idempotency-key req_card_user_1 --as user"},
		{"inbox reply interactive", "--idempotency-key cid_inbox_card_1 --reply-in-thread --as bot"},
		{"inbox reply plain text", `--msg-type text --content {"text":"Sounds good, thanks!"} --idempotency-key cid_inbox_plain_1`},
		{"oversized fallback text", "--idempotency-key req_card_over_1 --as bot"},
		{"heading promoted", `"content":"Daily Summary","tag":"markdown","text_size":"heading-2"`},
		{"cjk bold repaired", `**空数据边界**：当前全部通过`}, // i18n-ignore: CJK bold assertion
		{"footer mention bound", `<font color='grey'><at id=ou_synthetic_alice></at></font>`},
	}
	for _, chk := range checks {
		if !strings.Contains(logStr, chk.want) {
			t.Fatalf("log missing %s (%q):\n%s", chk.name, chk.want, logStr)
		}
	}
	// Verify user send and oversized send specifically used --msg-type text (not interactive).
	for _, line := range strings.Split(strings.TrimSpace(logStr), "\n") {
		if strings.Contains(line, "req_card_user_1") && !strings.Contains(line, "--msg-type text") {
			t.Fatalf("user send did not use text: %s", line)
		}
		if strings.Contains(line, "req_card_over_1") && !strings.Contains(line, "--msg-type text") {
			t.Fatalf("oversized bot send did not fall back to text: %s", line)
		}
		if strings.Contains(line, "cid_inbox_card_1") && !strings.Contains(line, "--msg-type interactive") {
			t.Fatalf("inbox structured reply did not use interactive: %s", line)
		}
		if strings.Contains(line, "req_card_leading_space_h1") {
			if !strings.Contains(line, "--msg-type interactive") ||
				!strings.Contains(line, `"content":"Weekly Digest","tag":"markdown","text_size":"heading-2"`) ||
				!strings.Contains(line, `"content":"Please ask @Alice Chen to confirm."`) ||
				!strings.Contains(line, `<font color='grey'><at id=ou_synthetic_alice></at> <at id=ou_synthetic_bob></at></font>`) {
				t.Fatalf("leading space H1 card rendering unexpected: %s", line)
			}
		}
	}
}
