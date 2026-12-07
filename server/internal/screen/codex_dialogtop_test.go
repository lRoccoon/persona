package screen

import (
	"strings"
	"testing"
)

// #3214: Codex draws no rule under the conversation, so dialogTop found no edge there and the whole screen was read as
// the dialog: an answer's numbered list became options (the hub's card offered the prose as buttons) and the
// recordings' DialogHead was the welcome box or an answer. Codex starts each row of the conversation at the left
// edge — the agent's and status rows with •, the user's with ›, events with ✔ ✗ ■ — and ends a turn with
// "Worked for 2s • 9:41 PM"; its dialogs are indented under them, with the cursor's › at the edge only on an option.
const codexAnswer = "• I'll do three things:\n  1. Fix the race in the watcher\n  2. Add a regression test\n  3. Push the branch"

func TestCodexAnswersNumberedListIsNotADialog(t *testing.T) {
	// A finished turn (the issue's screen), and the same with the input box under it as Codex draws it.
	for _, s := range []string{
		codexAnswer + "\n\n  Worked for 2s • 9:41 PM\n",
		"› plan it\n\n" + codexAnswer + "\n\n  Worked for 2s • 9:41 PM\n\n\n› Ask Codex to do anything\n\n  gpt-6-astra medium · ~/project\n",
	} {
		if d := ParseDialog(s); d != nil {
			t.Errorf("an answer read as a dialog: %q %+v\n%s", d.Question, d.Options, s)
		}
		if Choosing(s) {
			t.Errorf("Choosing on a finished answer:\n%s", s)
		}
		if h := DialogHead(s); h != "" {
			t.Errorf("DialogHead on a finished answer: %q", h)
		}
	}
}

func TestCodexDialogUnderANumberedAnswerHasOnlyItsOwnOptions(t *testing.T) {
	for _, name := range []string{"codex-0.163.0-exec-approval-120.txt", "codex-0.153.4-exec-approval-120.txt"} {
		approval := fixture(t, name)
		for _, swap := range []string{
			"• I’ll run the exact command with escalated permissions.", // a • row ("Running …") stays between
			"• Running curl -sI https://example.com | head -1",         // the list right above the dialog
		} {
			s := strings.Replace(approval, swap, codexAnswer, 1)
			if s == approval {
				t.Fatalf("%s no longer holds %q", name, swap)
			}
			d := ParseDialog(s)
			if d == nil || len(d.Options) != 3 || !strings.HasPrefix(d.Options[0].Label, "Yes, proceed") ||
				!strings.HasPrefix(d.Options[2].Label, "No, and tell Codex") {
				t.Fatalf("%s, %q swapped for a numbered answer: %+v", name, swap, d)
			}
			if strings.Contains(d.Question, "three things") {
				t.Errorf("%s: the question is the answer's: %q", name, d.Question)
			}
			if h := DialogHead(s); h != "Would you like to run the following command?" {
				t.Errorf("%s: DialogHead %q", name, h)
			}
		}
	}
}

// The recordings: the dialog starts under the conversation, not at the top of the screen; what is read off the
// question overlays is unchanged, and a screen without a dialog still has none.
func TestCodexRecordingsDialogTop(t *testing.T) {
	for _, c := range []struct{ name, first, head string }{
		{"codex-0.163.0-plan-question-120.txt", "Question 1/2 (2 unanswered)", "Which color should the banner be?"},
		{"codex-0.163.0-plan-question-2-120.txt", "", "How tall should it be?"},
		{"codex-0.153.4-plan-question-120.txt", "", "Which color should the banner be?"},
		{"codex-0.153.4-exec-approval-120.txt", "Would you like to run the following command?", "Would you like to run the following command?"},
		{"codex-0.163.0-exec-approval-120.txt", "Would you like to run the following command?", "Would you like to run the following command?"},
		{"codex-0.163.0-async-expanded-120.txt", "Which color should the banner be?", "Which color should the banner be?"},
	} {
		s := fixture(t, c.name)
		lines := strings.Split(s, "\n")
		top := dialogTop(lines)
		if top <= 1 {
			t.Errorf("%s: dialogTop %d (the whole screen)", c.name, top)
		}
		var first string
		for _, l := range lines[top:] {
			if t := strings.TrimSpace(l); t != "" {
				first = t
				break
			}
		}
		if c.first != "" && first != c.first {
			t.Errorf("%s: the dialog starts at %q", c.name, first)
		}
		if h := DialogHead(s); h != c.head {
			t.Errorf("%s: DialogHead %q, want %q", c.name, h, c.head)
		}
	}
	for _, name := range []string{"codex-0.163.0-empty-120.txt", "codex-0.153.4-empty-120.txt", "codex-0.163.0-plan-answered-120.txt",
		"codex-0.163.0-async-collapsed-120.txt", "codex-0.163.0-slash-popup-120.txt", "codex-0.153.4-draft-120.txt"} {
		if d := ParseDialog(fixture(t, name)); d != nil {
			t.Errorf("%s: a dialog %+v", name, d)
		}
	}
}

// Markdown replies that combine numbered sections (`1. / 2. / 3.`) with `> ` blockquotes (including quoted numbered
// items `> 1. …` and blank `>` quote lines before `1. …`) above an idle TRAE CLI, Codex, or Claude Code composer must
// never read as an open terminal dialog, while real approvals, multi-select menus, notices, and trust prompts still do.
func TestMarkdownNumberedListAndBlockquoteAreNotADialog(t *testing.T) {
	const markdownReply = "1. Configuration check\n" +
		"   > Loaded default retry settings from config.yaml.\n" +
		"   >\n" +
		"1. Compatibility notes\n" +
		"   > 1. Legacy v1 endpoint remains disabled by default\n" +
		"   > 2. Existing v2 tokens validate without changes\n\n" +
		"2. Test verification\n" +
		"   > All unit suites passed cleanly.\n\n" +
		"3. Next steps\n" +
		"   > Press Enter to confirm in local smoke checks only when prompted."

	rule := strings.Repeat("─", 76)
	idleScreens := map[string]string{
		"traex idle with plain Worked for": "◆ Summary of findings:\n\n" + markdownReply + "\n\n" +
			"  Worked for 18s • 3:37 PM\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"traex idle with labeled Worked for rule": "◆ Summary of findings:\n\n" + markdownReply + "\n\n" +
			"── Worked for 18s " + strings.Repeat("─", 58) + "\n\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"traex idle with bare prompt": "◆ Summary of findings:\n\n" + markdownReply + "\n\n" +
			"── Worked for 18s " + strings.Repeat("─", 58) + "\n" + rule + "\n❯\n" +
			"  model · ~/demo · Context 12% left\n",
		"codex idle composer": "› 1. Summarize the release checks\n\n• Summary of findings:\n\n" + markdownReply + "\n\n" +
			"  Worked for 18s • 3:37 PM\n\n› Ask Codex to do anything\n\n" +
			"  model · ~/demo\n  ? for shortcuts\n",
		"claude idle boxed composer": "⏺ Summary of findings:\n\n" + markdownReply + "\n\n" +
			"✻ Worked for 18s\n" + rule + "\n❯ Summarize recent commits\n" + rule + "\n" +
			"  ⏵⏵ auto mode on (shift+tab to cycle)\n",
		"traex prompt directly below quoted key hint": markdownReply + "\n   > Press Enter to confirm or Esc to cancel.\n❯\n  model · ~/demo\n",
		"standalone markdown blockquote list":         "> 1. First quoted item\n> 2. Second quoted item\n",
		"standalone quoted key hint":                  "> Press Enter to confirm or Esc to cancel.\n",
	}
	for name, s := range idleScreens {
		t.Run("negative/"+name, func(t *testing.T) {
			if Choosing(s) {
				t.Errorf("Choosing(%s) = true, want false:\n%s", name, s)
			}
			if d := ParseDialog(s); d != nil {
				t.Errorf("ParseDialog(%s) = %+v, want nil", name, d)
			}
			if h := DialogHead(s); h != "" {
				t.Errorf("DialogHead(%s) = %q, want empty", name, h)
			}
			if cs := ReadCodex(s); cs.View == CodexDialog || cs.View == CodexApproval || cs.View == CodexQuestion {
				t.Errorf("ReadCodex(%s) view = %q, want non-dialog", name, cs.View)
			}
		})
	}

	// Real interactive dialogs below the same Markdown reply must still be detected accurately.
	traexApproval := "◆ Summary of findings:\n\n" + markdownReply + "\n\n" +
		"  Would you like to run the following command?\n\n" +
		"  Reason: Run package verification\n\n" +
		"  $ go test ./...\n\n" +
		"❯ 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for this command in this session (a)\n" +
		"  3. No, and tell TRAE CLI what to do differently (esc)\n\n" +
		"  Press enter to confirm or esc to cancel\n"
	if !Choosing(traexApproval) {
		t.Fatal("TRAE CLI approval should report Choosing = true")
	}
	if cs := ReadCodex(traexApproval); cs.View != CodexApproval || cs.Approval == nil || cs.Approval.Role(RoleCancel) == nil {
		t.Fatalf("TRAE CLI approval ReadCodex = %+v", cs)
	}
	if d := ParseDialog(traexApproval); d == nil || len(d.Options) != 3 || d.Cursor != "1" {
		t.Fatalf("TRAE CLI approval ParseDialog = %+v", d)
	}

	traexMulti := "  Select checks to run\n\n" +
		"❯ [ ] 1. Unit tests\n" +
		"  [x] 2. Lint checks\n\n" +
		"  Enter to select · Esc to cancel\n"
	if d := ParseDialog(traexMulti); d == nil || !d.Multi || len(d.Options) != 2 || d.Options[0].Checked || !d.Options[1].Checked || d.Cursor != "1" {
		t.Fatalf("TRAE CLI multi-select ParseDialog = %+v", d)
	}
}

func TestASCIINumberedPickerFooter(t *testing.T) {
	for _, footer := range []string{"Press Enter to continue", "enter submit", "esc quit", "Enter to confirm · Esc to cancel"} {
		t.Run(footer, func(t *testing.T) {
			s := "  Choose a profile\n\n    1. Default\n  > 2. Custom\n\n  " + footer + "\n" + strings.Repeat("\n", 40)
			d := ParseDialog(s)
			if d == nil || len(d.Options) != 2 || d.Cursor != "2" {
				t.Fatalf("ParseDialog = %+v", d)
			}
			if !Choosing(s) || ReadCodex(s).View != CodexDialog {
				t.Fatal("the picker must hold input in both readers")
			}
		})
	}
	for _, s := range []string{
		"> 1. Default\n  2. Custom",
		"> 1. Default\n  2. Custom\n> Press Enter to continue",
		"> 1. Default\n> 2. Custom\nenter submit",
		"> 1. Default\n  2. Custom\n❯\nesc quit",
		"Press Enter to continue",
	} {
		if Choosing(s) || ParseDialog(s) != nil || ReadCodex(s).View == CodexDialog {
			t.Errorf("unexpected dialog for %q", s)
		}
	}
}

func TestASCIICursorOnFirstOptionHasADialogHead(t *testing.T) {
	s := "  Choose a profile\r\n\r\n  \x1b[1m>\u00a01. Default\x1b[0m\n    2. Custom\n\n  Press Enter to continue"
	if d := ParseDialog(s); !Choosing(s) || d == nil || d.Cursor != "1" {
		t.Fatalf("colored ASCII picker = %+v", d)
	}
	if got := CodexDialogHead(s); got != "Choose a profile" {
		t.Fatalf("CodexDialogHead = %q", got)
	}
}

func TestReadCodexNumberedTraexDraft(t *testing.T) {
	const rule = "─────\n"
	for _, draft := range []string{"1.", "2. Continue the checklist"} {
		cs := ReadCodex(rule + "❯ " + draft + "\n")
		if cs.View != CodexComposer || cs.Draft != draft {
			t.Errorf("ReadCodex = %+v, want composer holding %q", cs, draft)
		}
	}
	for _, extra := range []string{"  2. Second choice", "  2. Other workspace · ~/demo", "  esc quit"} {
		if cs := ReadCodex(rule + "❯ 1. First choice\n" + extra); cs.View != CodexDialog {
			t.Errorf("ReadCodex with %q = %+v, want dialog", extra, cs)
		}
	}
}

func TestUnicodePickerImmediatelyBelowHistoryHoldsInput(t *testing.T) {
	s := "• Done\n❯ 1. Continue\n  2. Cancel"
	if !Choosing(s) || ReadCodex(s).View != CodexDialog {
		t.Fatal("a Unicode picker immediately below history must hold input")
	}
}

func TestReadTraexComposer(t *testing.T) {
	const rule = "────────────────────────────\n"
	const title = "──────────────────── Task ─\n"
	const model = "  model · ~/project · Context 28% left\n"
	const mode = "  ☢ Full Access (shift+tab to cycle) · "
	const footer = model + mode + "? for shortcuts · ← for agents\n"
	const prompt = "\x1b[0m\x1b[1m\x1b[38;2;166;227;161m❯\x1b[0m "
	for _, tc := range []struct {
		name, text, draft string
		working           bool
	}{
		{"solid dim placeholder", rule + prompt + "\x1b[2mImplement {feature}\x1b[0m\n" + rule + footer, "", false},
		{"labeled dim placeholder", title + prompt + "\x1b[2mImprove documentation in @filename\x1b[0m\n" + rule + footer, "", false},
		{"bright placeholder words", title + prompt + "Implement {feature}\n" + rule + footer, "Implement {feature}", false},
		{"plain placeholder words", rule + "❯ Summarize recent commits\n" + rule + footer, "Summarize recent commits", false},
		{"plain bare", title + "❯\n" + rule + footer, "", false},
		{"multiline", title + prompt + "first\n\n  second\n" + rule + footer, "first\n\nsecond", false},
		{"numbered boxed", rule + "❯ 1. Keep this\n" + rule + footer, "1. Keep this", false},
		{"numbered multiline", title + "❯ 1. First line\n  keep the rest\n" + rule + footer, "1. First line\nkeep the rest", false},
		{"unruled blank first line", title + "❯\n\n  keep this paragraph", "\nkeep this paragraph", false},
		{"queue", rule + "❯\n" + rule + mode + "tab to queue message\n", "", true},
		{"interrupt", rule + "❯\n" + rule + mode + "esc to interrupt\n", "", true},
		{"agents", title + prompt + "\n" + rule + mode + "← for agents\n", "", false},
		{"without rules", "• Done\n" + prompt + "\x1b[2mSummarize recent commits\x1b[0m\n" + footer, "", false},
		{"unindented status", rule + "❯ 1. Keep this\nmodel · ~/project", "1. Keep this", false},
		{"without bottom rule", rule + "❯\n" + model, "", false},
		{"without rules with draft", "❯ keep\n  both lines\n" + footer, "keep\nboth lines", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ReadCodex(tc.text)
			if s.View != CodexComposer || s.Draft != tc.draft || s.Working != tc.working {
				t.Fatalf("view %q, draft %q, working %t; want composer, %q, %t", s.View, s.Draft, s.Working, tc.draft, tc.working)
			}
		})
	}
}

func TestTraexDialogCursorIsNotAComposer(t *testing.T) {
	for _, text := range []string{
		"────────────\n❯ 1. First\n  2. Second",
		"────────────\n❯ 1. Workspace\n  Select the default profile",
		"• Done\n❯ 1. Continue\n  2. Cancel",
		"────────────\n❯ 1. First\n  2. Second\n────────────\n  model · ~/project",
		"────────────\n❯ Accept\n  Cancel\n  ↑/↓ Navigate · enter Confirm",
		"  Select checks\n❯ [ ] 1. Unit tests\n  [x] 2. Lint\n  Enter to select · Esc to cancel",
	} {
		if s := ReadCodex(text); s.View != CodexDialog {
			t.Errorf("view %q for %q, want dialog", s.View, text)
		}
	}
}
