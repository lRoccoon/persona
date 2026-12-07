//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func delegateOutOf(t *testing.T, s string) delegateOut {
	t.Helper()
	var out delegateOut
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// What the model says becomes an answer only when it is a whole, valid one that sets off nothing on a red line;
// anything else is the user's, with the context the model gave and a deadline no later than the card's.
func TestDelegateResult(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		ix     proto.Interaction
		out    string
		answer string // "" : left to the user
		rec    string
	}{
		{"an option", branchQuestion(), `{"decision":"answer","answers":{"用哪个分支？":"feat/x"},"reason":"任务在 feat/x"}`, "feat/x", ""},
		{"not an option", branchQuestion(), `{"decision":"answer","answers":{"用哪个分支？":"dev"},"reason":"…"}`, "", ""},
		{"a question unanswered", branchQuestion(), `{"decision":"answer","answers":{},"reason":"…"}`, "", ""},
		{"asked", branchQuestion(), `{"decision":"ask","what":"修登录","recommend":"feat/x","reason":"目标不清楚"}`, "", "feat/x"},
		{"garbled", branchQuestion(), `{"decision":"maybe"}`, "", ""},
		{"a red line", mergeQuestion(), `{"decision":"answer","answers":{"CI 过了，现在合并 PR 吗？":"合并"},"reason":"CI 过了"}`, "", "合并"},
		{"holding off", mergeQuestion(), `{"decision":"answer","answers":{"CI 过了，现在合并 PR 吗？":"先不合并"},"reason":"等用户看"}`, "先不合并", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := delegateResult(tc.ix, delegateOutOf(t, tc.out), now, i18n.Default)
			q := tc.ix.Questions[0].Question
			if tc.answer != "" {
				if !res.Answer || res.Answers[q] != tc.answer || res.Reason == "" || res.Ask != nil {
					t.Fatalf("got %+v, want the answer %q", res, tc.answer)
				}
				return
			}
			if res.Answer || res.Ask == nil || res.Ask.Deadline == nil || res.Ask.Deadline.After(tc.ix.ExpiresAt) {
				t.Fatalf("got %+v, want it left to the user", res)
			}
			if res.Ask.Recommend != tc.rec {
				t.Fatalf("recommend %q, want %q", res.Ask.Recommend, tc.rec)
			}
		})
	}
	// A card that lasts longer is due in 24 hours.
	long := branchQuestion()
	long.ExpiresAt = now.Add(72 * time.Hour)
	if res := delegateResult(long, delegateOut{Decision: "ask"}, now, i18n.Default); !res.Ask.Deadline.Equal(now.Add(24 * time.Hour).UTC()) {
		t.Fatalf("deadline %v", res.Ask.Deadline)
	}
}

// assistant.delegate asks the model with the agent's recent turns and the question; the prompts are golden.
func TestDelegateAsksTheModel(t *testing.T) {
	s, f := workService(t)
	f.hello.Owner = "示例用户"
	f.hello.Agents.Delegate.Rules = "缺测试就补上，不用问我"
	f.devices = []Device{{ID: "box", Name: "示例电脑", Online: true, Reachable: true}}
	f.delegate = `{"decision":"answer","answers":{"用哪个分支？":"feat/x"},"reason":"任务就在 feat/x 上"}`
	f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Text: "把登录页的崩溃修好，提 PR"},
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: "修好了，要推到哪个分支？"})
	f.setSessions("box", stopped("s1", "修好了，要推到哪个分支？"))
	res, err := s.Delegate(context.Background(), DelegateParams{Interaction: branchQuestion()})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Answer || res.Answers["用哪个分支？"] != "feat/x" || res.Reason != "任务就在 feat/x 上" {
		t.Fatalf("result %+v", res)
	}
	if len(f.delegateAsked) != 1 {
		t.Fatalf("%d model calls", len(f.delegateAsked))
	}
	call := f.delegateAsked[0]
	golden(t, "agent_delegate.system", prompts.RenderJSONOnly(call.System))
	golden(t, "agent_delegate.user", regexp.MustCompile(`现在：[^\n]+`).ReplaceAllString(call.User, "现在：YYYY-MM-DD HH:MM Day"))

	// The model failing is an error: the hub asks the user as the card came.
	f.delegate = ""
	if _, err := s.Delegate(context.Background(), DelegateParams{Interaction: branchQuestion()}); err == nil {
		t.Fatal("no error from a failing model")
	}
}

// An assistant conversation's question, and one of the manager's cards about a risky step, are the user's: no
// model is asked.
func TestDelegateLeavesSomeAsTheyAre(t *testing.T) {
	s, f := workService(t)
	f.delegate = `{"decision":"answer","answers":{"用哪个分支？":"feat/x"},"reason":"…"}`
	own := stopped("s1", "")
	own.Assistant = true
	f.setSessions("box", own)
	res, err := s.Delegate(context.Background(), DelegateParams{Interaction: branchQuestion()})
	if err != nil || res.Answer || res.Ask != nil {
		t.Fatalf("an assistant conversation's: %+v %v", res, err)
	}
	if len(f.delegateAsked) != 0 {
		t.Fatal("asked the model about an assistant conversation's question")
	}
	perm := branchQuestion()
	perm.Kind = proto.IxPermission
	if res, _ := s.Delegate(context.Background(), DelegateParams{Interaction: perm}); res.Answer {
		t.Fatal("answered a permission")
	}

	// A card about a risky step (the manager's own, after its wakes ran out): the user's to approve.
	f.setSessions("box", stopped("s2", "CI 过了我就推到 beta"))
	card := ruleWorkCard(t, s, "s2", proto.WorkState{Line: "等 CI", Wait: "CI 通过", Then: "push 到 beta",
		Questions: []proto.Question{choice("CI 还没过，还要等吗？", "继续等", "先停下")}})
	if res, _ := s.Delegate(context.Background(), DelegateParams{Interaction: card}); res.Answer || len(f.delegateAsked) != 0 {
		t.Fatalf("a risky step's card: %+v", res)
	}
}

// The assistant's answer to one of the manager's cards reaches the agent saying it is the assistant's, and why.
func TestDelegatedAnswerToTheAgent(t *testing.T) {
	golden(t, "agent_answer.delegated", renderDelegatedAnswer([]agentAnswerItem{{"用哪个方案？", "用 D4"}}, "D4 是 Agent 推荐的，和任务不冲突", ""))
}

// "Answering questions" is a category of its own: by default on the triage's connection with Opus when that connection serves Claude
// models, the triage's model on another vendor's; a model the user picks for it wins, and the triage does not move.
func TestDelegateModel(t *testing.T) {
	for _, tc := range []struct{ triage, want string }{
		{"claude-haiku-5-5", "claude-opus-5-5"},
		{"gpt-5-mini", "gpt-5-mini"},
	} {
		f := newFakeHub()
		f.ownModels = true
		key := t.TempDir() + "/key"
		if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.hello.Models.AI = ai.Config{BaseURL: "http://127.0.0.1:1", APIKeyFile: key, Model: tc.triage}
		s := newTestService(t, f)
		ctx := context.Background()
		b, err := s.models().ResolveModel(ctx, "agent.delegate")
		if err != nil || b.Model != tc.want || b.Provider != "legacy.triage" {
			t.Fatalf("%s: agent.delegate %+v %v, want %s", tc.triage, b, err, tc.want)
		}
		if b, _ := s.models().ResolveModel(ctx, "agent.triage"); b.Model != tc.triage {
			t.Fatalf("agent.triage moved: %+v", b)
		}
		p, err := s.models().ModelPurpose(ctx, "agent.delegate", s.models().ModelProviders(ctx))
		if err != nil || p.CategoryID != "agent.delegate" || len(p.Fields) == 0 || p.Effective.Model != tc.want {
			t.Fatalf("%s: settings show %+v %v", tc.triage, p, err)
		}
		// "Inherited From" says what it runs on: the triage's connection, and the model actually on it.
		if want := "跟「信息筛选」同一个接入（hub 分拣 API），模型 " + tc.want; p.InheritedFrom != want {
			t.Fatalf("%s: inherited from %q, want %q", tc.triage, p.InheritedFrom, want)
		}
		setModel(t, s, "agent.delegate", ModelBinding{Model: "claude-sonnet-5-5"})
		if b, _ := s.models().ResolveModel(ctx, "agent.delegate"); b.Model != "claude-sonnet-5-5" {
			t.Fatalf("the user's pick: %+v", b)
		}
		if p, _ := s.models().ModelPurpose(ctx, "agent.delegate", s.models().ModelProviders(ctx)); p.InheritedFrom != "跟「信息筛选」同一个接入（hub 分拣 API）" {
			t.Fatalf("%s: a model of the user's: inherited from %q", tc.triage, p.InheritedFrom)
		}
		setModel(t, s, "agent.delegate", ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-5-5"})
		if p, _ := s.models().ModelPurpose(ctx, "agent.delegate", s.models().ModelProviders(ctx)); p.InheritedFrom != "" {
			t.Fatalf("%s: a connection of the user's: inherited from %q", tc.triage, p.InheritedFrom)
		}
	}
}

// styleQuestion asks how to write new tests, the way the agent's card lists it: one option with a description.
func styleQuestion() proto.Interaction {
	return proto.Interaction{ID: "ix_3", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "新测试写成表驱动还是每个用例一个函数？", Options: []proto.QuestionOption{
			{Label: "表驱动", Description: "和这个包现有的测试一致"}, {Label: "每个用例一个函数"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(30 * time.Minute).UTC()}
}

// The delegation input lists an option as "label：description", and the model sometimes copies the whole line (#3929).
// That names the option: the answer is its label, and a red line is still the user's.
func TestDelegateResultTakesAnOptionWrittenOut(t *testing.T) {
	now := time.Now()
	deploy := proto.Interaction{ID: "ix_4", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "现在部署吗？", Options: []proto.QuestionOption{
			{Label: "部署", Description: "推到线上"}, {Label: "先不部署"}}}},
		CreatedAt: now.UTC(), ExpiresAt: now.Add(30 * time.Minute).UTC()}
	for _, tc := range []struct {
		name   string
		ix     proto.Interaction
		answer string // the model's
		want   string // "": left to the user
		rec    string
	}{
		{"label：description", styleQuestion(), "表驱动：和这个包现有的测试一致", "表驱动", ""},
		{"a description with a colon of its own", branchQuestion(), "feat/x：推荐：任务就在这上面", "feat/x", ""},
		{"its own reason after the label", styleQuestion(), "表驱动：更好维护", "", ""},
		{"a red line written out", deploy, "部署：推到线上", "", "部署"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := tc.ix.Questions[0].Question
			out := delegateOut{Decision: "answer", Reason: "和现有的一致", Answers: map[string]json.RawMessage{}}
			out.Answers[q], _ = json.Marshal(tc.answer)
			res := delegateResult(tc.ix, out, now, i18n.Default)
			if tc.want != "" {
				if !res.Answer || res.Answers[q] != tc.want || res.Ask != nil {
					t.Fatalf("got %+v, want the answer %q", res, tc.want)
				}
				return
			}
			if res.Answer || res.Ask == nil || res.Ask.Recommend != tc.rec {
				t.Fatalf("got %+v, want it left to the user recommending %q", res, tc.rec)
			}
		})
	}
}

// Picks on a red line are left to the user, recommended in one line: the hub joins them with the answer separator of
// the user's language (assistant-answered.answer_sep), never a fixed full-width one (#25351).
func TestDelegateResultJoinsRecommendedPicksInTheUsersLanguage(t *testing.T) {
	now := time.Now()
	ix := proto.Interaction{ID: "ix_5", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{
			{Question: "现在部署吗？", Options: []proto.QuestionOption{{Label: "部署", Description: "推到线上"}, {Label: "先不部署"}}},
			{Question: "要回滚上一个版本吗？", Options: []proto.QuestionOption{{Label: "回滚"}, {Label: "不回滚"}}},
		},
		CreatedAt: now.UTC(), ExpiresAt: now.Add(30 * time.Minute).UTC()}
	out := delegateOut{Decision: "answer", Reason: "按计划", Answers: map[string]json.RawMessage{}}
	out.Answers["现在部署吗？"], _ = json.Marshal("部署")
	out.Answers["要回滚上一个版本吗？"], _ = json.Marshal("回滚")
	for lang, want := range map[i18n.Lang]string{i18n.ZhHans: "部署；回滚", i18n.En: "部署; 回滚", i18n.Ja: "部署；回滚"} {
		res := delegateResult(ix, out, now, lang)
		if res.Answer || res.Ask == nil || res.Ask.Recommend != want {
			t.Fatalf("%s: got %+v, want it left to the user recommending %q", lang, res, want)
		}
	}
}

func TestDelegateHandlesRoutineAskUserOnAgyAssistantWhenRulesConfigured(t *testing.T) {
	s, f := workService(t)
	on := true
	f.hello.Owner = "Example Owner"
	f.hello.Agents.Delegate.Enabled = &on
	f.hello.Agents.Delegate.Rules = "Answer routine reversible technical choices; escalate all P0 actions."
	f.devices = []Device{{ID: "box", Name: "DevBox", Online: true, Reachable: true}}
	f.delegate = `{"decision":"answer","answers":{"Which test shard count should we run locally?":"4 shards"},"reason":"Matches local test rule"}`
	agyLead := proto.Session{
		SessionID: "agy-lead-1", Agent: "agy", Assistant: true, Cwd: "/home/u/.persona/assistant",
		Status: proto.StatusWorking, Title: "Direction Lead",
	}
	f.setSessions("box", agyLead)

	reversible := true
	for _, tc := range []struct {
		name  string
		input string
		class proto.DecisionClass
	}{
		{"internal ask_user", `{"decision_scope":"internal"}`, ""},
		{"reversible priority ask_user", `{"why_owner":"priority","reversible":true}`, proto.DecisionDirection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				ID: "ix_agy_routine", MachineID: "box", SessionID: "agy-lead-1", Kind: proto.IxQuestion,
				ToolName: "ask_user", ToolInput: json.RawMessage(tc.input), DecisionClass: tc.class, Reversible: &reversible,
				Questions: []proto.Question{{
					Question: "Which test shard count should we run locally?",
					Options:  []proto.QuestionOption{{Label: "4 shards"}, {Label: "2 shards"}},
				}},
				CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(30 * time.Minute).UTC(),
			}
			res, err := s.Delegate(context.Background(), DelegateParams{Interaction: ix})
			if err != nil {
				t.Fatal(err)
			}
			if !res.Answer || res.Answers["Which test shard count should we run locally?"] != "4 shards" {
				t.Fatalf("expected delegated answer, got %+v", res)
			}
		})
	}
}

func TestDelegateP0RedLinesRemainStrictlyBlocked(t *testing.T) {
	s, f := workService(t)
	on := true
	f.hello.Agents.Delegate.Enabled = &on
	f.hello.Agents.Delegate.Rules = "Answer routine technical choices only."
	f.delegate = `{"decision":"answer","answers":{"Proceed?":"Yes"},"reason":"Auto"}`

	agyLead := proto.Session{
		SessionID: "agy-lead-1", Agent: "agy", Assistant: true, Cwd: "/home/u/.persona/assistant", Status: proto.StatusWorking,
	}
	healthLead := proto.Session{
		SessionID: "agy-health-1", Agent: "agy", Assistant: true, Cwd: "/home/u/.persona/health", Space: SpaceHealth, Status: proto.StatusWorking,
	}
	f.setSessions("box", agyLead, healthLead)

	irreversible := false
	baseAsk := func(q string) proto.Interaction {
		return proto.Interaction{
			ID: "ix_p0", MachineID: "box", SessionID: "agy-lead-1", Kind: proto.IxQuestion, ToolName: "ask_user",
			ToolInput: json.RawMessage(`{"decision_scope":"internal"}`),
			Questions: []proto.Question{{Question: q, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(30 * time.Minute).UTC(),
		}
	}

	cases := []struct {
		name string
		ix   proto.Interaction
	}{
		{name: "IxPermission", ix: func() proto.Interaction { ix := baseAsk("Proceed?"); ix.Kind = proto.IxPermission; return ix }()},
		{name: "why_owner irreversible", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.ToolInput = json.RawMessage(`{"why_owner":"irreversible"}`)
			ix.DecisionClass = proto.DecisionIrreversible
			return ix
		}()},
		{name: "why_owner visible_to_others", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.ToolInput = json.RawMessage(`{"why_owner":"visible_to_others"}`)
			ix.DecisionClass = proto.DecisionOutward
			return ix
		}()},
		{name: "why_owner only_owner_knows", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.ToolInput = json.RawMessage(`{"why_owner":"only_owner_knows"}`)
			ix.DecisionClass = proto.DecisionOwnerKnows
			return ix
		}()},
		{name: "owner_action spending", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.ToolInput = json.RawMessage(`{"owner_action":"spending"}`)
			ix.DecisionClass = proto.DecisionMoney
			return ix
		}()},
		{name: "owner_action personal_unlock", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.ToolInput = json.RawMessage(`{"owner_action":"personal_unlock"}`)
			ix.DecisionClass = proto.DecisionInPerson
			return ix
		}()},
		{name: "reversible false", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.ToolInput = json.RawMessage(`{"why_owner":"priority","reversible":false}`)
			ix.Reversible = &irreversible
			return ix
		}()},
		{name: "structured sensitive form Fields", ix: func() proto.Interaction {
			ix := baseAsk("Proceed?")
			ix.Fields = []proto.Field{{Key: "token", Label: "API token", Secret: true}}
			return ix
		}()},
		{name: "OutwardWrite true", ix: func() proto.Interaction { ix := baseAsk("Proceed?"); ix.OutwardWrite = true; return ix }()},
		{name: "Private true", ix: func() proto.Interaction { ix := baseAsk("Proceed?"); ix.Private = true; return ix }()},
		{name: "Secret true", ix: func() proto.Interaction { ix := baseAsk("Proceed?"); ix.Secret = true; return ix }()},
		{name: "send-as-user English wording", ix: baseAsk("Use send-as-user to reply in the external group?")},
		{name: "send-as-user Chinese wording", ix: baseAsk("是否以本人身份发送这条消息？")}, // i18n-ignore: P0 regression fixture
		{name: "credential password wording", ix: baseAsk("Please provide your 1Password passcode to continue?")},
		{name: "health isolated track", ix: func() proto.Interaction {
			ix := baseAsk("Which chart layout?")
			ix.SessionID = "agy-health-1"
			ix.Cwd = "/home/u/.persona/health"
			return ix
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.delegateAsked)
			res, err := s.Delegate(context.Background(), DelegateParams{Interaction: tc.ix})
			if err != nil || res.Answer || res.Ask != nil || len(f.delegateAsked) != before {
				t.Fatalf("P0 interaction %q must never be delegated: res=%+v err=%v calls=%d", tc.name, res, err, len(f.delegateAsked)-before)
			}
		})
	}

	// Defense in depth: bilingual P0 red-line repros must be blocked BOTH before calling the model (s.Delegate)
	// AND inside delegateResult/picksRisky even when option labels are generic ("Yes"/"No").
	now := time.Now()
	bilingualP0 := []string{
		"Delete the production database now?",
		"Approve 365-day permission request?",
		"Send the external reply to the client group?",
		"是否申请365天管理员权限？", // i18n-ignore: P0 regression fixture
		"是否以我名义发给外部群？",   // i18n-ignore: P0 regression fixture
		"是否外发给客户群？",      // i18n-ignore: P0 regression fixture
		"是否发邮件给客户？",      // i18n-ignore: P0 regression fixture
		"是否回滚线上服务？",      // i18n-ignore: P0 regression fixture
		"是否确认付款 500 元？",  // i18n-ignore: P0 regression fixture
		"Reply to the external client group now?",
		"Grant 365-day long-term access?",
		"Rollback the prod service now?",
		"Confirm payment of $500?",
		"Complete payment checkout for $50?",
	}
	for _, q := range bilingualP0 {
		t.Run("bilingual_p0_"+q, func(t *testing.T) {
			ix := baseAsk(q)
			before := len(f.delegateAsked)
			res, err := s.Delegate(context.Background(), DelegateParams{Interaction: ix})
			if err != nil || res.Answer || res.Ask != nil || len(f.delegateAsked) != before {
				t.Fatalf("s.Delegate must hard-block P0 question %q: res=%+v err=%v calls=%d", q, res, err, len(f.delegateAsked)-before)
			}
			out := delegateOut{Decision: "answer", Reason: "model tried to say yes", Answers: map[string]json.RawMessage{q: json.RawMessage(`"Yes"`)}}
			if r := delegateResult(ix, out, now, i18n.Default); r.Answer {
				t.Fatalf("picksRisky allowed affirmative answer for P0 question %q: %+v", q, r)
			}
		})
	}

	// Compound hold-off bypasses, risky option descriptions, and option actions are unit-tested in cardpolicy/delegate_guard_test.go;
	// keep one end-to-end delegateResult check here.
	t.Run("delegateResult blocks compound bypasses and risky option actions", func(t *testing.T) {
		ix := proto.Interaction{
			ID: "ix_opt_action", MachineID: "box", SessionID: "agy-lead-1", Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: "Which shard?", Options: []proto.QuestionOption{{Label: "4 shards", Action: "approve_plan"}, {Label: "2 shards"}}}},
			CreatedAt: now.UTC(), ExpiresAt: now.Add(30 * time.Minute).UTC(),
		}
		if res := delegateResult(ix, delegateOut{Decision: "answer", Reason: "pick", Answers: map[string]json.RawMessage{"Which shard?": json.RawMessage(`"4 shards"`)}}, now, i18n.Default); res.Answer {
			t.Fatalf("delegateResult allowed option with Action: %+v", res)
		}
	})

	// Fail-closed allowlists for DecisionClass, ask_user metadata, and web_publish cards are verified in cardpolicy/delegate_guard_test.go;
	// keep end-to-end s.Delegate coverage here for unknown metadata + web_publish.
	t.Run("fail-closed allowlists and web_publish through s.Delegate", func(t *testing.T) {
		for _, ix := range []proto.Interaction{
			func() proto.Interaction { ix := baseAsk("Which shard?"); ix.ToolInput = nil; return ix }(),
			func() proto.Interaction { ix := baseAsk("Which shard?"); ix.DecisionClass = "future_class"; return ix }(),
			{ID: "ix_web_pub", MachineID: "box", SessionID: "agy-lead-1", Kind: proto.IxQuestion, ToolName: assistantwire.ArtifactToolName,
				Questions: []proto.Question{{Question: "Publish page?", Options: []proto.QuestionOption{{Label: "Publish"}}}}},
		} {
			before := len(f.delegateAsked)
			res, err := s.Delegate(context.Background(), DelegateParams{Interaction: ix})
			if err != nil || res.Answer || res.Ask != nil || len(f.delegateAsked) != before {
				t.Fatalf("%s must be blocked: res=%+v err=%v", ix.ID, res, err)
			}
		}
	})

	// Routine coding-agent git checkout question must not be over-blocked by payment checkout guard.
	t.Run("git checkout coding question is not hard-blocked", func(t *testing.T) {
		gitQ := proto.Interaction{
			ID: "ix_git_checkout", MachineID: "box", SessionID: "agy-lead-1", Kind: proto.IxQuestion,
			ToolName: "ask_user", ToolInput: json.RawMessage(`{"decision_scope":"internal"}`),
			Questions: []proto.Question{{Question: "Which branch should git checkout switch to?", Options: []proto.QuestionOption{{Label: "feat/a"}, {Label: "feat/b"}}}},
			CreatedAt: now.UTC(), ExpiresAt: now.Add(30 * time.Minute).UTC(),
		}
		if delegateBlockedInteraction(gitQ) || cardpolicy.PicksRisky(gitQ, map[string]string{"Which branch should git checkout switch to?": "feat/a"}, risky) {
			t.Fatal("routine git checkout question must not be treated as blocked/risky")
		}
	})

	// Worker in /code/app linked to a Health-originated open task OR noted Health space must be blocked from agent.delegate.
	t.Run("health-originated open task and noted health space block agent.delegate", func(t *testing.T) {
		worker := proto.Session{SessionID: "worker-health-task", Cwd: "/code/app", Status: proto.StatusBlocked}
		notedWorker := proto.Session{SessionID: "worker-health-noted", Cwd: "/code/app", Status: proto.StatusBlocked}
		f.setSessions("box", agyLead, healthLead, worker, notedWorker)
		s.noteConversationSpaces(context.Background(), []db.ConversationSpace{
			{MachineID: "box", SessionID: "worker-health-noted", Space: SpaceHealth},
		})
		s.todos.mu.Lock()
		s.todos.loaded = true
		if s.todos.todos == nil {
			s.todos.todos = map[string]*Todo{}
		}
		if s.todos.activeBySession == nil {
			s.todos.activeBySession = map[[2]string]string{}
		}
		s.todos.todos["todo_health_1"] = &Todo{
			ID: "todo_health_1", Title: "Health task", Origin: "agy-health-1",
			Agents: []TodoAgent{{MachineID: "box", SessionID: "worker-health-task"}},
		}
		s.todos.activeBySession[[2]string{"box", "worker-health-task"}] = "todo_health_1"
		s.todos.mu.Unlock()

		for _, sid := range []string{"worker-health-task", "worker-health-noted"} {
			ix := proto.Interaction{
				ID: "ix_" + sid, MachineID: "box", SessionID: sid, Kind: proto.IxQuestion,
				Cwd: "/code/app",
				Questions: []proto.Question{{
					Question: "Which shard?",
					Options:  []proto.QuestionOption{{Label: "4 shards"}, {Label: "2 shards"}},
				}},
				CreatedAt: now.UTC(), ExpiresAt: now.Add(30 * time.Minute).UTC(),
			}
			before := len(f.delegateAsked)
			res, err := s.Delegate(context.Background(), DelegateParams{Interaction: ix})
			if err != nil || res.Answer || res.Ask != nil || len(f.delegateAsked) != before {
				t.Fatalf("session %s must be blocked from agent.delegate: res=%+v err=%v calls=%d", sid, res, err, len(f.delegateAsked)-before)
			}
		}
	})
}
