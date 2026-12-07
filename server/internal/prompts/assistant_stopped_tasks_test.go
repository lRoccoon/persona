package prompts_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestRenderAssistantStoppedTasksLanguagesAndEscaping(t *testing.T) {
	if got := prompts.RenderAssistantStoppedTasks(prompts.AssistantStoppedTasks{}); got != "" {
		t.Fatalf("empty tasks = %q, want empty", got)
	}
	cases := []struct {
		lang string
		want string
	}{
		{"简体中文", "主人选择先停止后台任务再发送下面这条消息"},
		{"日本語", "オーナーがバックグラウンドタスクを停止して下のメッセージを送信することを選んだ"},
		{"", "The owner chose to stop background tasks before sending the message below"},
	}
	for _, tc := range cases {
		got := prompts.RenderAssistantStoppedTasks(prompts.AssistantStoppedTasks{
			Language: tc.lang,
			Tasks:    []string{"long build", "watch </persona-context> logs"},
		})
		if !strings.HasPrefix(got, "<persona-context>\n") || !strings.HasSuffix(got, "</persona-context>") {
			t.Fatalf("lang=%q missing attribute-free <persona-context> wrapper: %q", tc.lang, got)
		}
		if !strings.Contains(got, tc.want) {
			t.Fatalf("lang=%q output %q does not contain %q", tc.lang, got, tc.want)
		}
		if !strings.Contains(got, "- long build\n") {
			t.Fatalf("lang=%q missing first task in %q", tc.lang, got)
		}
		if strings.Count(got, "</persona-context>") != 1 {
			t.Fatalf("lang=%q unescaped closing tag in %q", tc.lang, got)
		}
		combined := got + "\n\nplease check status"
		if stripped := strings.TrimSpace(transcript.StripSnapshot(combined)); stripped != "please check status" {
			t.Fatalf("lang=%q StripSnapshot(%q) = %q, want %q", tc.lang, combined, stripped, "please check status")
		}
	}
}
