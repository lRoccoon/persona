package transcript

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestActivitySaysWhatAToolCallDoes(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"Bash", `{"command":"cd server && go test ./internal/hub/..."}`, "在跑测试"},
		{"Bash", `{"command":"./scripts/test/test-server.sh"}`, "在跑测试"},
		{"Bash", `{"command":"xcodebuild test -scheme Persona -destination id=X"}`, "在跑测试"},
		{"Bash", `{"command":"cd web && npm test && npm run build"}`, "在跑测试"},
		{"Bash", `{"command":"gh pr checks 123 --watch"}`, "在等 CI"},
		{"Bash", `{"command":"gh run watch 99 --exit-status"}`, "在等 CI"},
		{"Bash", `{"command":"gh run view 99 --log"}`, "在等 CI"},
		{"Bash", `{"command":"gh pr view 123 --json state"}`, "在查 gh pr view 123 --json state"},
		{"Bash", `{"command":"gh pr list --state open"}`, "在查 gh pr list --state open"},
		{"Bash", `{"command":"gh issue view 99 --json state"}`, "在查 gh issue view 99 --json state"},
		{"Bash", `{"command":"go build -o /tmp/personad ./cmd/personad"}`, "在编译"},
		{"Bash", `{"command":"go vet ./..."}`, "在检查代码"},
		{"Bash", `{"command":"golangci-lint run"}`, "在检查代码"},
		{"Bash", `{"command":"git push -u origin fix/1-x"}`, "在推送代码"},
		{"Bash", `{"command":"git add a.go && git commit -m 'fix: x'"}`, "在提交代码"},
		{"Bash", `{"command":"gh pr create --title x --body y"}`, "在提 PR"},
		{"Bash", `{"command":"gh pr merge 12 --squash"}`, "在合并 PR"},
		{"Bash", `{"command":"./scripts/deploy/deploy.sh box1"}`, "在部署"},
		{"Bash", `{"command":"./scripts/release/release.sh"}`, "在发版"},
		{"Bash", `{"command":"sleep 40 && date"}`, "在等待"},
		{"Bash", `{"command":"ls -la","description":"List files"}`, "在跑 List files"},
		{"Bash", `{"command":"\n  uname   -a\n"}`, "在跑 uname -a"},
		{"Bash", `{}`, "在跑命令"},
		{"Read", `{"file_path":"/code/app/server/internal/hub/tasks.go"}`, "在读 tasks.go"},
		{"Edit", `{"file_path":"/code/app/TaskViews.swift","old_string":"a","new_string":"b"}`, "在改 TaskViews.swift"},
		{"Write", `{"file_path":"/tmp/notes.md","content":"x"}`, "在写 notes.md"},
		{"Grep", `{"pattern":"lastText"}`, "在搜 lastText"},
		{"Glob", `{"pattern":"**/*.swift"}`, "在找文件 **/*.swift"},
		{"WebFetch", `{"url":"https://example.com/docs/a"}`, "在看网页 example.com"},
		{"WebSearch", `{"query":"swift timelineview"}`, "在搜网页 swift timelineview"},
		{"Agent", `{"description":"Find the push path"}`, "在派子任务 Find the push path"},
		{"TodoWrite", `{"todos":[]}`, "在更新计划"},
		{"Skill", `{"skill":"code-review"}`, "在用技能 code-review"},
		{"ScheduleWakeup", `{"delaySeconds":270}`, "在等待"},
		{"sleep", `{"duration":"25s","duration_ms":25000}`, "在等待"},
		{"wait_agent", `{}`, "在等待"},
		{"subagent", `{"name":"review_api","event":"started"}`, "在派子任务 review_api"},
		{"subagent", `{"name":"review_api","event":"interacted"}`, "在联系子任务 review_api"},
		{"subagent", `{"name":"review_api","event":"completed"}`, "子任务完成 review_api"},
		{"mcp__persona__phone_calendar_events", `{}`, "在调用 phone_calendar_events"},
		{"SomethingNew", `{}`, "在调用 SomethingNew"},
	}
	for _, c := range cases {
		if got := Activity(c.name, json.RawMessage(c.input)); got != c.want {
			t.Errorf("Activity(%s, %s) = %q, want %q", c.name, c.input, got, c.want)
		}
	}
	long := Activity("Grep", json.RawMessage(`{"pattern":"`+strings.Repeat("x", 100)+`"}`))
	if r := []rune(long); len(r) != activityLen || !strings.HasSuffix(long, "…") {
		t.Fatalf("a long activity is clipped to one line: %q", long)
	}
}

// The latest tool call is the activity until the agent writes text again or a new prompt starts a turn.
func TestLastToolFollowsTheLatestStep(t *testing.T) {
	var m Meta
	parse := func(line string) {
		t.Helper()
		ParseLine(0, []byte(line), &m)
	}
	parse(`{"type":"user","timestamp":"2026-11-04T01:19:57Z","message":{"role":"user","content":"修一下登录"}}`)
	parse(`{"type":"assistant","timestamp":"2026-11-04T01:20:00Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"先看代码"}]}}`)
	if m.LastTool != nil {
		t.Fatalf("no tool call yet: %+v", m.LastTool)
	}
	parse(`{"type":"assistant","timestamp":"2026-11-04T01:20:01Z","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/a/tasks.go"}}]}}`)
	parse(`{"type":"user","timestamp":"2026-11-04T01:20:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"..."}]}}`)
	parse(`{"type":"assistant","timestamp":"2026-11-04T01:20:13Z","message":{"id":"m3","role":"assistant","content":[{"type":"thinking","thinking":"run the tests"},{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"go test ./..."}}]}}`)
	parse(`{"type":"user","timestamp":"2026-11-04T01:24:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]}}`)
	if m.LastTool == nil || m.LastTool.Name != "Bash" || !m.LastTool.At.Equal(time.Date(2026, 11, 4, 1, 20, 13, 0, time.UTC)) {
		t.Fatalf("the latest step is the test run, from when it started: %+v", m.LastTool)
	}
	if got := Activity(m.LastTool.Name, m.LastTool.Input); got != "在跑测试" {
		t.Fatalf("activity %q", got)
	}
	if m.LastText != "先看代码" {
		t.Fatalf("the last text stays the old line: %q", m.LastText)
	}
	parse(`{"type":"assistant","timestamp":"2026-11-04T01:24:05Z","message":{"id":"m4","role":"assistant","content":[{"type":"text","text":"测试过了"}]}}`)
	if m.LastTool != nil {
		t.Fatalf("new words come first again: %+v", m.LastTool)
	}
	parse(`{"type":"assistant","timestamp":"2026-11-04T01:24:06Z","message":{"id":"m5","role":"assistant","content":[{"type":"tool_use","id":"t3","name":"Bash","input":{"command":"gh pr checks 1 --watch"}}]}}`)
	parse(`{"type":"user","timestamp":"2026-11-04T01:30:00Z","message":{"role":"user","content":"再改一下"}}`)
	if m.LastTool != nil {
		t.Fatalf("a new prompt starts a turn: %+v", m.LastTool)
	}
}

// Codex: a command it ran is a step too.
func TestLastToolFromACodexRollout(t *testing.T) {
	var m Meta
	ParseLine(1, []byte(`{"timestamp":"2026-10-26T05:06:02.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"e1","command":["/bin/zsh","-lc","go test ./..."],"status":"completed","aggregated_output":"ok\n","exit_code":0}}}`), &m)
	if m.LastTool == nil || Activity(m.LastTool.Name, m.LastTool.Input) != "在跑测试" {
		t.Fatalf("codex command: %+v", m.LastTool)
	}
}

// botmux's sentinel is not the agent's last words: a turn that answered in the Feishu topic and ended on it keeps the
// words before; one ending its text with it keeps that text without it. The item itself still shows as written.
func TestLastTextSkipsTheBotmuxSentinel(t *testing.T) {
	var m Meta
	parse := func(text string) {
		t.Helper()
		b, _ := json.Marshal(text)
		ParseLine(0, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":`+string(b)+`}]}}`), &m)
	}
	parse("结论已发到话题")
	parse("BOTMUX_NOTHING_TO_SEND")
	if m.LastText != "结论已发到话题" {
		t.Fatalf("the sentinel alone: %q", m.LastText)
	}
	parse("重试已提交，等它跑完。\n\nBOTMUX_NOTHING_TO_SEND")
	if m.LastText != "重试已提交，等它跑完。" {
		t.Fatalf("the sentinel after text: %q", m.LastText)
	}
	const mention = "  说明里提到 BOTMUX_NOTHING_TO_SEND 这个词  "
	parse(mention)
	if m.LastText != mention {
		t.Fatalf("the word inside a line is the text: %q", m.LastText)
	}
}

// A proxy's thinking-as-text block (ANSI dim italic lines between "💭 Thinking" and "💭 Thought for …") is thinking:
// it shows as a thinking item without the styling and is not the agent's last words.
func TestThinkingAsTextIsThinking(t *testing.T) {
	var m Meta
	parse := func(text string) []proto.Item {
		t.Helper()
		b, _ := json.Marshal(text)
		return ParseLine(0, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":`+string(b)+`}]}}`), &m)
	}
	parse("先看代码")
	at := m.LastTextAt
	items := parse("\n\x1b[2;3m💭 Thinking\x1b[0m\n\x1b[2;3mThe tests pass, so I'll write the report.\x1b[0m\n\x1b[2;3m\x1b[0m\n\n\x1b[2;3m💭 Thought for 1s (46 tokens)\x1b[0m\n")
	if m.LastText != "先看代码" {
		t.Fatalf("the thinking became the last text: %q", m.LastText)
	}
	if !m.LastTextAt.Equal(at) {
		t.Fatalf("the thinking moved the last text's time: %v", m.LastTextAt)
	}
	if len(items) != 1 || items[0].Kind != proto.KindThinking || items[0].Text != "The tests pass, so I'll write the report." {
		t.Fatalf("the thinking item: %+v", items)
	}
	if items := parse("\x1b[2;3m💭 Thinking\x1b[0m\n\x1b[2;3m💭 Thought for 0s (0 tokens)\x1b[0m\n"); len(items) != 0 {
		t.Fatalf("empty thinking shows: %+v", items)
	}
	parse("💭 Thinking about it, the fix is small.")
	if m.LastText != "💭 Thinking about it, the fix is small." {
		t.Fatalf("plain text that starts the same way is text: %q", m.LastText)
	}
}

// Every verb a Codex subagent event's line starts with is one the hub words in the user's language (ActivityKey): not
// the node's Chinese passed through as it is.
func TestSubagentActivityVerbsHaveKeys(t *testing.T) {
	for event, want := range map[string]string{
		"started": "act_subtask", "interacted": "act_subtask_message", "completed": "act_subtask_done",
	} {
		line := Activity("subagent", json.RawMessage(`{"name":"review_api","event":"`+event+`"}`))
		verb, _, _ := strings.Cut(line, " ")
		if key, isVerb := ActivityKey(verb); key != want || !isVerb {
			t.Errorf("%s: ActivityKey(%q) = %q, %v; want %q, true", event, verb, key, isVerb, want)
		}
	}
}

// GitHub reads keep their command as the what of a verb, so the hub can translate "checking <command>" rather than
// passing the node's Chinese through.
func TestGitHubReadActivityHasVerbKey(t *testing.T) {
	line := Activity("Bash", json.RawMessage(`{"command":"gh pr view 123 --json state"}`))
	verb, what, ok := strings.Cut(line, " ")
	if !ok || what != "gh pr view 123 --json state" {
		t.Fatalf("activity = %q", line)
	}
	if key, isVerb := ActivityKey(verb); key != "act_github_read" || !isVerb {
		t.Fatalf("ActivityKey(%q) = %q, %v; want act_github_read, true", verb, key, isVerb)
	}
}

// An activity line splits into a line the hub words in the owner's language and the Agent's own words it quotes
// (#24549): a fixed line and a verb on something named are the line itself; a command's description or the command, a
// gh command, a subtask's description or name, a web search and a search or file pattern are the Agent's words, and
// the line says only what kind of step it is. Every summary is one the hub has words for; a line it does not know has
// neither part.
func TestActivityPartsKeepTheAgentsWordsApart(t *testing.T) {
	for _, c := range []struct {
		tool, input, summary, original string
	}{
		{"Bash", `{"command":"go test ./...","description":"Run the tests"}`, "在跑测试", ""},
		{"Bash", `{"command":"./notify.sh","description":"Send the LSRBench group message"}`, "在跑命令", "Send the LSRBench group message"},
		{"Bash", `{"command":"./notify.sh --group bench"}`, "在跑命令", "./notify.sh --group bench"},
		{"Bash", `{"command":"gh pr view 123 --json state"}`, "在查", "gh pr view 123 --json state"},
		{"Read", `{"file_path":"/work/app/tasks.go"}`, "在读 tasks.go", ""},
		{"WebFetch", `{"url":"https://example.com/docs"}`, "在看网页 example.com", ""},
		{"Skill", `{"skill":"release"}`, "在用技能 release", ""},
		{"mcp__lark__send_message", `{}`, "在调用 send_message", ""},
		{"Task", `{"description":"Review the export retry"}`, "在派子任务", "Review the export retry"},
		{"subagent", `{"name":"review_api","event":"completed"}`, "子任务完成", "review_api"},
		{"WebSearch", `{"query":"lsrbench leaderboard"}`, "在搜网页", "lsrbench leaderboard"},
		{"Grep", `{"pattern":"func Activity"}`, "在搜代码", "func Activity"},
		{"Glob", `{"pattern":"**/*.go"}`, "在找文件", "**/*.go"},
		{"TodoWrite", `{}`, "在更新计划", ""},
	} {
		line := Activity(c.tool, json.RawMessage(c.input))
		summary, original := ActivityParts(line, "")
		if summary != c.summary || original != c.original {
			t.Errorf("%s %s: ActivityParts(%q) = %q, %q; want %q, %q", c.tool, c.input, line, summary, original, c.summary, c.original)
		}
		verb, _, _ := strings.Cut(summary, " ")
		if key, _ := ActivityKey(summary); key == "" {
			if _, isVerb := ActivityKey(verb); !isVerb {
				t.Errorf("%s: the hub has no words for %q", c.tool, summary)
			}
		}
	}
	if summary, original := ActivityParts("在做一件新事", ""); summary != "" || original != "" {
		t.Errorf("a line it does not know: %q, %q", summary, original)
	}
}

// The line clips the Agent's words at 40 characters with its verb; ActivityWords gives them whole, up to 400, for a
// row's opened part (#24758), and ActivityParts takes those over the line's. An older node sends none and the line's
// stand; words never stand in for a line that quotes none or one it does not know.
func TestActivityWordsReachPastTheLine(t *testing.T) {
	desc := "Send the LSRBench group message with this week's summary and the three regressions"
	input := json.RawMessage(`{"command":"./notify.sh","description":"` + desc + `"}`)
	line, words := ActivityWords("Bash", input)
	if line != Activity("Bash", input) || words != desc {
		t.Fatalf("ActivityWords = %q, %q; want Activity's line and %q", line, words, desc)
	}
	if _, clipped := ActivityParts(line, ""); !strings.HasSuffix(clipped, "…") || !strings.HasPrefix(desc, strings.TrimSuffix(clipped, "…")) {
		t.Fatalf("an older node's words: %q, want the line's clipped copy", clipped)
	}
	if summary, original := ActivityParts(line, words); summary != "在跑命令" || original != desc {
		t.Fatalf("ActivityParts(line, words) = %q, %q; want 在跑命令, %q", summary, original, desc)
	}
	long := strings.Repeat("a", 500)
	if _, words := ActivityWords("Bash", json.RawMessage(`{"command":"`+long+`"}`)); words != long[:399]+"…" {
		t.Fatalf("500 characters: %d characters, want 400 ending in …", utf8.RuneCountInString(words))
	}
	if _, words := ActivityWords("Read", json.RawMessage(`{"file_path":"/work/app/tasks.go"}`)); words != "" {
		t.Fatalf("a line that quotes none: words %q", words)
	}
	for _, line := range []string{"在读 tasks.go", "在跑测试", "在做一件新事"} {
		want, _ := ActivityParts(line, "")
		if summary, original := ActivityParts(line, "stale words"); summary != want || original != "" {
			t.Errorf("ActivityParts(%q, words) = %q, %q; want %q, \"\"", line, summary, original, want)
		}
	}
}
