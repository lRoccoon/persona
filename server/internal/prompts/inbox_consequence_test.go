package prompts

import (
	"strings"
	"testing"
)

// consequenceWords are the tier criteria's sentences in one language: what makes a notice nobody expects an answer to
// Needs you, what keeps routine traffic out, and when it is urgent. The whole wording is in the assistant's goldens.
type consequenceWords struct {
	someone, consequence   string   // how the two grounds for action start
	grounds                []string // the second ground: what is at stake, what is lost, sent in any way, borne by the user
	marker, unsure, urgent string   // the lines that used to leave only "someone is waiting"
	missed, costly         string   // missing a deadline; the only miss that counts
	everyone               []string // the @everyone line in its order: not the first ground, no consequence by date alone, the exception
	routine                []string // the start of each "not action" line routine traffic falls under
	automated              string   // what the first of them, routine automated messages, leaves to the second ground
}

var inboxConsequenceWords = map[string]consequenceWords{
	"": {
		someone: "  1. 有人找用户：冲着用户本人来，", consequence: "  2. 后果落在用户身上：",
		grounds: []string{"用户本人名下或由他本人负责的东西", "安全风险、财产损失、服务中断，或错过会带来实际损失的时限", "哪怕是群发或系统自动发的通知、没有人在等他回复，也是 action",
			"看后果落在谁身上，不看是怎么发来的", "正文点名说的是别人，就是那个人的事", "别人的事、泛泛的团队的事，再严重也不算第 2 条"},
		marker: "没有标记时不要当成 @ 了用户本人；符合 action 第 2 条的仍是 action，其余默认按 fyi 处理",
		unsure: "只有能具体说出是谁在等、等什么，或者用户自己的什么会受损、怎么受损，才选 action；只是「可能有关」的，选 fyi",
		urgent: "用户自己的损失正在发生或马上就要发生、要立刻止住；其余一律 false（离出后果还有几天的不算急）",
		missed: "错过", costly: "错过会带来实际损失的时限",
		everyone: []string{"不算 action 第 1 条的找用户本人", "光有截止时间，哪怕就在今天，也不算后果", "写明了不处理的人会有 action 第 2 条那样的后果时例外：用户也在其中，是 action"},
		routine: []string{"- 告警、监控、水位 / 容量报告、Oncall 通知、工单进度这类例行自动发的消息，同一个告警反复来的更是", "- @所有人 的常规通知和提醒",
			"- 结果正常的回执和公告"},
		automated: "或者确实符合 action 第 2 条",
	},
	"English": {
		someone: "  1. Someone needs the user: directed at the user personally;", consequence: "  2. The consequence falls on the user: ",
		grounds: []string{"theirs or their own responsibility", "a security risk, lost money, an interrupted service or a missed deadline that costs them something",
			"action even if it is an automated or mass-sent notice and nobody is waiting for a reply",
			"by who bears the consequence, not by how the notice was sent", "one whose text names someone else as the person concerned is that person's", "Someone else's matter, or a team's in general, never meets 2 however serious"},
		marker: "default to fyi rather than assuming a personal mention, unless 2 of action applies",
		unsure: "specifically who is waiting and for what, or what of the user's own would be harmed and how; “maybe relevant” is fyi",
		urgent: "under way or about to happen and must be stopped at once; false otherwise (a consequence still days away is not urgent)",
		missed: "missed", costly: "missed deadline that costs them something",
		everyone: []string{"so 1 of action does not apply", "a due date alone, even today, is no consequence",
			"whoever does not act bears a consequence as in 2 of action: that includes the user, so it is action"},
		routine: []string{"- Routine automated messages: alerts, monitoring, water/capacity reports, Oncall notices, ticket progress, especially repeated alerts",
			"- Routine @everyone announcements and reminders", "- Receipts and announcements of normal results"},
		automated: "or 2 of action clearly applies",
	},
	"日本語": {
		someone: "  1. 本人を必要とする人がいる：ユーザー本人に向けられ、", consequence: "  2. 影響が本人に及ぶ：",
		grounds: []string{"本人のもの、または本人が責任を持つもの", "セキュリティ上の危険、金銭的損失、サービスの停止、実害のある期限切れ", "一斉送信や自動通知で、誰も返事を待っていなくても action とする",
			"送られ方ではなく、影響が誰に及ぶかで判断する", "本文が他人を名指ししているものはその人の件である", "他人の件やチーム一般の件はどれほど重大でも 2 に当たらず"},
		marker: "action の 2 に当てはまらない限り既定で fyi とする",
		unsure: "誰が何を待っているか、または本人の何がどう損なわれるかを具体的に指せる場合だけ action を選ぶ。「関係しているかもしれない」程度なら fyi",
		urgent: "本人自身への損害が発生中または発生寸前ですぐ止める必要がある場合だけ true。",
		missed: "期限切れ", costly: "実害のある期限切れ",
		everyone: []string{"action の 1 には当たらず", "期限があるだけでは、それが今日でも影響とみなさない",
			"対応しない人に action の 2 のような影響が及ぶと書かれている場合は、本人も含まれるので action とする"},
		routine: []string{"- アラート、監視、使用量・容量報告、Oncall 通知、チケット進捗などの定例の自動メッセージ、特に同じ警告の繰り返し", "- 全員宛ての通常の通知やリマインダー",
			"- 正常な結果の控えやお知らせ"},
		automated: "または action の 2 に確かに当てはまる場合を除く",
	},
}

// inboxTierPrompts are the two prompts that grade the Inbox, in one language.
func inboxTierPrompts(language string) map[string]string {
	return map[string]string{
		"triage": RenderInboxTriage(InboxTriage{Language: language}),
		"group":  RenderInboxGroup(InboxGroup{Language: language}),
	}
}

// A notice nobody waits on an answer to is Needs you when its consequence falls on the user, in both prompts and every
// language; every line that used to ask only who is waiting leaves room for it.
func TestInboxTiersCountAConsequenceForTheUser(t *testing.T) {
	for language, words := range inboxConsequenceWords {
		for name, text := range inboxTierPrompts(language) {
			t.Run(name+"/"+language, func(t *testing.T) {
				action, rest, ok := strings.Cut(text, "\n- fyi")
				if !ok {
					t.Fatalf("no fyi tier in:\n%s", text)
				}
				_, second, ok := strings.Cut(action, words.consequence)
				if !ok || !strings.Contains(action, words.someone) || strings.Index(action, words.someone) > strings.Index(action, words.consequence) {
					t.Fatalf("action does not give its two grounds in order:\n%s", action)
				}
				for _, want := range words.grounds {
					if !strings.Contains(second, want) {
						t.Errorf("the second ground misses %q:\n%s", want, second)
					}
				}
				for _, want := range []string{words.marker, words.unsure} {
					if !strings.Contains(rest, want) {
						t.Errorf("missing %q in:\n%s", want, rest)
					}
				}
				if urgent := lineStarting(text, "urgent"); !strings.Contains(urgent, words.urgent) {
					t.Errorf("urgent is %q, want it to say %q", urgent, words.urgent)
				}
			})
		}
	}
}

// A due date alone stays out of Needs you all the way through the criteria (an @everyone "hand in your weekly report by
// Friday"). The @everyone line closes both ways in: the message is not for the user in person (the first ground has "an
// approaching deadline for their own work"), and its date is no consequence. The line leaves out only what the second
// ground names, so that ground must name no miss but a costly one, and "when unsure" must ask for harm: a bare missed
// deadline in either makes the exception hold for every reminder with a date.
func TestInboxTiersDoNotCountADueDateAlone(t *testing.T) {
	for language, words := range inboxConsequenceWords {
		for name, text := range inboxTierPrompts(language) {
			t.Run(name+"/"+language, func(t *testing.T) {
				action, rest, _ := strings.Cut(text, "\n- fyi")
				_, second, ok := strings.Cut(action, words.consequence)
				if all, costly := strings.Count(second, words.missed), strings.Count(second, words.costly); !ok || all != 1 || costly != 1 {
					t.Errorf("the second ground names %d missed deadline(s), %d of them costly, want one, costly:\n%s", all, costly, second)
				}
				everyone := lineStarting(rest, words.routine[1])
				left := everyone
				for _, want := range words.everyone {
					if _, left, ok = strings.Cut(left, want); !ok {
						t.Errorf("the @everyone line does not say %q in its place: %q", want, everyone)
						break
					}
				}
				unsure := ""
				for line := range strings.Lines(rest) {
					if strings.Contains(line, words.unsure) {
						unsure = line
					}
				}
				if unsure == "" || strings.Contains(unsure, words.missed) || strings.Contains(unsure, "逃す") {
					t.Errorf("when unsure, something merely missed is enough: %q", unsure)
				}
			})
		}
	}
}

// The second ground does not let routine traffic back into Needs you: it stays on the "not action" list, where only the
// consequence itself is the exception.
func TestInboxTiersKeepRoutineTrafficOutOfNeedsYou(t *testing.T) {
	// The line about group messages for someone else names no exception: a stake of theirs is not the user's (#48962).
	others := map[string]string{
		"":        "- 群里 @ 或点名的是别人（哪怕写着「是你」「请确认」），或者 @ 的是机器人、Oncall 助手、Agent（它们会去答）；群里没有 @ 用户、没点用户名字、也不是接着用户的话说的讨论、提问、求助、评审请求；",
		"English": "- Group messages that @ or name someone else (even with “it's you” or “please confirm”), or that @ a bot, Oncall assistant or Agent (they will answer); group discussions, questions, requests for help or review without a mention/name of the user or a reply to them;",
		"日本語":     "- グループで他人を @ または名指ししている（「あなたです」「確認してください」とあっても）、またはボット、Oncall アシスタント、Agent に @ している（相手が答える）。本人への @ や名指し、本人への返信がない議論、質問、支援・レビュー依頼。",
	}
	for language, words := range inboxConsequenceWords {
		for name, text := range inboxTierPrompts(language) {
			t.Run(name+"/"+language, func(t *testing.T) {
				if got := lineStarting(text, others[language]); got != others[language] {
					t.Errorf("the line about messages for someone else changed: %q", got)
				}
				for _, start := range words.routine {
					if lineStarting(text, start) == "" {
						t.Errorf("not on the list: %q", start)
					}
				}
				if line := lineStarting(text, words.routine[0]); !strings.Contains(line, words.automated) {
					t.Errorf("%q does not leave out what falls on the user (%q)", line, words.automated)
				}
			})
		}
	}
}

// lineStarting is text's only line that starts with start; "" when there is none or more than one.
func lineStarting(text, start string) string {
	var found []string
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, start) {
			found = append(found, strings.TrimSuffix(line, "\n"))
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}
