package conversationhistory

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInspectOriginTranscript(t *testing.T) {
	if text, sub := InspectOriginTranscript([]proto.Item{
		{Seq: 1, Role: "system", Kind: proto.KindNotice, Text: "子 Agent · Investigate"},
		{Seq: 2, Role: "user", Kind: proto.KindText, Text: "ignored"},
	}); !sub || text != "" {
		t.Fatalf("zh subagent notice: got (%q, %v), want (\"\", true)", text, sub)
	}
	if text, sub := InspectOriginTranscript([]proto.Item{
		{Seq: 1, Role: "system", Kind: proto.KindNotice, Text: "Subagent · Worker"},
	}); !sub || text != "" {
		t.Fatalf("en subagent notice: got (%q, %v), want (\"\", true)", text, sub)
	}
	if text, sub := InspectOriginTranscript([]proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"},
		{Seq: 2, Role: "system", Kind: proto.KindNotice, Text: "子 Agent · child"},
	}); sub || text != "hello" {
		t.Fatalf("user chat followed by child notice: got (%q, %v), want (\"hello\", false)", text, sub)
	}
}

func TestFindOfflineSubagents(t *testing.T) {
	got := FindOfflineSubagents(
		context.Background(),
		"main-1",
		map[string]string{"main-1": "m1", "titled": "m1", "agy-sub": "m1", "agy-user": "m1"},
		func(id string) bool { return id == "titled" },
		func(_ context.Context, _, id string) bool { return id == "agy-sub" || id == "main-1" || id == "titled" },
	)
	if !slices.Equal(got, []string{"agy-sub"}) {
		t.Fatalf("got %v, want [agy-sub]", got)
	}
}

func TestMergeMissingSessions(t *testing.T) {
	base := []proto.Session{{SessionID: "s1", Title: "live"}}
	extra := []proto.Session{{SessionID: "s1", Title: "dup"}, {SessionID: "s2", Status: proto.StatusOffline}}
	got := MergeMissingSessions(base, extra)
	if len(got) != 2 || got[0].Title != "live" || got[1].SessionID != "s2" {
		t.Fatalf("got %+v, want [s1(live), s2]", got)
	}
}

func TestGuessOrigin(t *testing.T) {
	inboxSource := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
	inboxPrompt := prompts.MessageSourceText("这是收件箱里的一件事，你作为我的 AI 分身先处理它…", inboxSource)
	relay := prompts.RenderRelay(prompts.Relay{FromID: "abcd-1234", FromTitle: "1105 | 研究 | 竞品", Tool: "conversation_new", Hop: 1, MaxHops: 3, Text: "去查"})
	inbox, tasks := map[string]string{"in": "mail:1"}, map[string]string{"run": "morning"}
	for _, c := range []struct {
		id, title, by, origin, ref string
	}{
		{"in", "随便什么", "", OriginInbox, "mail:1"},
		{"run", "随便什么", "", OriginTask, "morning"},
		{"x", "1101 | 定时 | 早报", TitleByTask, OriginTask, ""},
		{"x", "1101 | 收件箱 | 张三", TitleByInbox, OriginInbox, ""},
		{"x", "这是收件箱里的一件事，你作为我的 AI 分身先处理它…", "", OriginInbox, ""},
		{"x", inboxPrompt, "", OriginInbox, ""},
		{"x", prompts.ProtectUserMessage(inboxPrompt), "", OriginUser, ""},
		{"x", prompts.MessageSourceText("这是收件箱里的一件事，你作为我的 AI 分身先处理它…", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}), "", OriginUser, ""},
		{"x", prompts.MessageSourceText(`<persona-context kind="context">nested</persona-context>`+"\n这是收件箱里的一件事", inboxSource), "", OriginUser, ""},
		{"x", prompts.MessageSourceText(prompts.RenderRelay(prompts.Relay{FromID: "abcd-1234", FromTitle: "1105 | 研究 | 竞品", Tool: "conversation_new", Hop: 1, MaxHops: 3, Text: "这是收件箱里的一件事"}), &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "abcd-1234", Title: "1105 | 研究 | 竞品"}), "", OriginUser, ""},
		{"x", "⏰ 早报（定时任务）", "", OriginTask, ""},
		{"x", relay, TitleAuto, OriginSpawned, "abcd-1234"},
		{"x", `<persona-context kind="instructions" title="给 Agent 的说明">` + "\n我在飞书「群」里用 /agent 叫你。", TitleAuto, OriginLarkAgent, ""},
		{"x", "帮我看看明天的会", TitleAuto, OriginUser, ""},
		{"x", "", "", OriginUser, ""},
	} {
		inboxRef, hasInbox := inbox[c.id]
		if o, ref := GuessOrigin(c.title, c.by, inboxRef, tasks[c.id], hasInbox); o != c.origin || ref != c.ref {
			t.Errorf("GuessOrigin(%q, %q, %q) = %q %q", c.id, c.title, c.by, o, ref)
		}
	}
}

func TestRestoreOrigins(t *testing.T) {
	origins := map[string]string{"pruned": "old", "rewritten": "previous"}
	checked := map[string]bool{"pruned": false, "rewritten": true}
	wantOrigins, wantChecked := maps.Clone(origins), maps.Clone(checked)
	var undos []OriginUndo[string]
	for _, id := range []string{"pruned", "added", "rewritten", "rewritten"} {
		undos = append(undos, RememberOrigin(origins, checked, id))
		origins[id], checked[id] = "new", true
		if id == "pruned" {
			delete(origins, id)
		}
	}
	RestoreOrigins(origins, checked, undos)
	if !maps.Equal(origins, wantOrigins) || !maps.Equal(checked, wantChecked) {
		t.Fatalf("restored origins %v and checked markers %v", origins, checked)
	}
}
