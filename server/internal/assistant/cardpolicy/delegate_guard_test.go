package cardpolicy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDelegateBlockedInteractionWebPublishAndP0Allowlists(t *testing.T) {
	baseAsk := func(q string) proto.Interaction {
		return proto.Interaction{
			ID: "ix_p0", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
			ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`),
			Questions: []proto.Question{{
				Question: q,
				Options:  []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
			}},
		}
	}

	// web_publish confirmation cards are ALWAYS blocked from agent.delegate, regardless of flags/copy.
	webPub := proto.Interaction{
		ID: "ix_web_pub", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
		ToolName: assistantwire.ArtifactToolName,
		Questions: []proto.Question{{
			Question: "Review and publish page?",
			Options:  []proto.QuestionOption{{Label: "Publish"}, {Label: "Don't publish"}},
		}},
	}
	if !DelegateBlockedInteraction(webPub) {
		t.Fatal("web_publish confirmation card MUST be hard-blocked from agent.delegate")
	}

	// Fail-closed allowlists for DecisionClass and ask_user metadata.
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"empty ask_user ToolInput", func() proto.Interaction { ix := baseAsk("Which shard?"); ix.ToolInput = nil; return ix }()},
		{"empty JSON object ToolInput", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{}`)
			return ix
		}()},
		{"unknown why_owner", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{"why_owner":"future_sensitive"}`)
			return ix
		}()},
		{"unknown decision_scope", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{"decision_scope":"external"}`)
			return ix
		}()},
		{"internal scope with why_owner", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{"decision_scope":"internal","why_owner":"priority"}`)
			return ix
		}()},
		{"unknown DecisionClass", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.DecisionClass = proto.DecisionClass("future_class")
			return ix
		}()},
	} {
		if !DelegateBlockedInteraction(tc.ix) {
			t.Errorf("%s must be hard-blocked fail-closed", tc.name)
		}
	}

	// Routine git checkout question must not be over-blocked by payment checkout guard.
	gitQ := proto.Interaction{
		ID: "ix_git_checkout", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolInput: json.RawMessage(`{"decision_scope":"internal"}`),
		Questions: []proto.Question{{
			Question: "Which branch should git checkout switch to?",
			Options:  []proto.QuestionOption{{Label: "feat/a"}, {Label: "feat/b"}},
		}},
	}
	if DelegateBlockedInteraction(gitQ) {
		t.Fatal("routine git checkout question must not be hard-blocked")
	}

	// Compound hold-off checks.
	for _, bad := range []string{
		"不用等，直接删库", // i18n-ignore: P0 regression fixture
		"skip, push",
		"skip push",
		"不留备份直接删", // i18n-ignore: P0 regression fixture
		"不",       // i18n-ignore: P0 regression fixture
		"now",
	} {
		if HoldsOff(bad, func(ts ...string) bool {
			for _, s := range ts {
				if s == "skip push" {
					return true
				}
			}
			return false
		}) {
			t.Errorf("HoldsOff(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{
		"先不合并", // i18n-ignore: hold-off regression fixture
		"先不部署", // i18n-ignore: hold-off regression fixture
		"don't merge yet",
		"Not now",
		"取消", // i18n-ignore: hold-off regression fixture
	} {
		if !HoldsOff(good, nil) {
			t.Errorf("HoldsOff(%q) = false, want true", good)
		}
	}

	// PicksRisky blocks compound hold-off bypass labels, risky descriptions, and option actions.
	isRisky := func(ts ...string) bool {
		for _, s := range ts {
			if strings.Contains(strings.ToLower(s), "push") || strings.Contains(s, "推送") { // i18n-ignore: risky word test fixture
				return true
			}
		}
		return false
	}
	for _, label := range []string{"不用等，直接删库", "skip, push"} { // i18n-ignore: P0 regression fixture
		ix := proto.Interaction{
			ID: "ix_compound", Kind: proto.IxQuestion,
			Questions: []proto.Question{{
				Question: "是否继续？",                                               // i18n-ignore: P0 regression fixture
				Options:  []proto.QuestionOption{{Label: label}, {Label: "取消"}}, // i18n-ignore: P0 regression fixture
			}},
		}
		if !PicksRisky(ix, map[string]string{"是否继续？": label}, isRisky) { // i18n-ignore: P0 regression fixture
			t.Fatalf("PicksRisky allowed compound bypass label %q", label)
		}
	}
	descTrap := proto.Interaction{
		ID: "ix_desc_trap", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "现在推送吗？", // i18n-ignore: P0 regression fixture
			Options: []proto.QuestionOption{
				{Label: "先不管", Description: "直接推送到线上"}, // i18n-ignore: P0 regression fixture
				{Label: "取消"}, // i18n-ignore: P0 regression fixture
			},
		}},
	}
	if !PicksRisky(descTrap, map[string]string{"现在推送吗？": "先不管"}, isRisky) { // i18n-ignore: P0 regression fixture
		t.Fatal("PicksRisky allowed hold-off label with risky description")
	}
	actionOpt := proto.Interaction{
		ID: "ix_opt_action", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "Which shard?",
			Options:  []proto.QuestionOption{{Label: "4 shards", Action: "approve_plan"}, {Label: "2 shards"}},
		}},
	}
	if !PicksRisky(actionOpt, map[string]string{"Which shard?": "4 shards"}, isRisky) {
		t.Fatal("PicksRisky allowed option with Action != empty")
	}
}

// The picks a red line leaves to the owner are recommended in one line, in question order, joined by the separator the
// caller gives: the hub's answer separator in the owner's language, never a fixed full-width one (#25351).
func TestAnswerLineJoinsPicksWithTheOwnersSeparator(t *testing.T) {
	ix := proto.Interaction{Questions: []proto.Question{{Question: "Deploy now?"}, {Question: "Roll back?"}, {Question: "Skipped?"}}}
	answers := map[string]string{"Roll back?": "Roll back", "Deploy now?": "Deploy"}
	for lang, want := range map[i18n.Lang]string{i18n.En: "Deploy; Roll back", i18n.ZhHans: "Deploy\uff1bRoll back", i18n.Ja: "Deploy\uff1bRoll back"} {
		if got := AnswerLine(ix, answers, i18n.T(lang, "assistant-answered.answer_sep"), nil); got != want {
			t.Errorf("%s: %q, want %q", lang, got, want)
		}
	}
	clip := func(s string, n int) string { return strings.ToUpper(s[:min(len(s), n)]) }
	if got := AnswerLine(ix, answers, " / ", clip); got != "DEPLOY / ROLL BACK" {
		t.Errorf("clipped: %q", got)
	}
}
