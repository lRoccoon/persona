package decisionformat

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// TestSplitDecisionTextBoundaries covers sentence, clause, word, URL, version, and number boundaries.
func TestSplitDecisionTextBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		maxRunes int
		wantHead string
		wantRest string
	}{
		{
			name:     "short text unchanged",
			input:    "Enable Region-B daily schedule?",
			maxRunes: 120,
			wantHead: "Enable Region-B daily schedule?",
			wantRest: "",
		},
		{
			name:     "paragraph break split",
			input:    "Enable Region-B daily schedule?\n\nStage-1 backfill passed: 1,516 rows verified on build 1.0.0.29 with zero duplicates across service-alpha and service-beta.",
			maxRunes: 120,
			wantHead: "Enable Region-B daily schedule?",
			wantRest: "Stage-1 backfill passed: 1,516 rows verified on build 1.0.0.29 with zero duplicates across service-alpha and service-beta.",
		},
		{
			name:     "does not break inside version, thousands, or time",
			input:    "Build 1.0.0.29 verified 1,516 rows at 13:17. Next step is enabling cluster-b scheduled runs and auditing service-alpha metrics across every shard.",
			maxRunes: 120,
			wantHead: "Build 1.0.0.29 verified 1,516 rows at 13:17.",
			wantRest: "Next step is enabling cluster-b scheduled runs and auditing service-alpha metrics across every shard.",
		},
		{
			name:     "does not cut mid-word on English run-on",
			input:    "Approve enabling the Region-B automated daily schedule and submitting the 365-day read-only access request for service-alpha-controller now",
			maxRunes: 120,
			wantHead: "Approve enabling the Region-B automated daily schedule and submitting the 365-day read-only access request for…",
			wantRest: "Approve enabling the Region-B automated daily schedule and submitting the 365-day read-only access request for service-alpha-controller now",
		},
		{
			name:     "does not cut inside URL token",
			input:    "Confirm final approval and inspect the full diff at https://code.example.com/team/service-alpha/-/merge_requests/102 before rollout",
			maxRunes: 80,
			wantHead: "Confirm final approval and inspect the full diff at…",
			wantRest: "Confirm final approval and inspect the full diff at https://code.example.com/team/service-alpha/-/merge_requests/102 before rollout",
		},
		{
			name:     "CJK sentence boundary split",
			input:    "阶段一补跑已全部通过。具体明细：构建 1.0.0.29 在 cluster-b 回读 1,516/1,516 行零重复，零 tmp_* 残留，现待拍板是否开启每日定时日跑并提交只读权限申请。",
			maxRunes: 60,
			wantHead: "阶段一补跑已全部通过。",
			wantRest: "具体明细：构建 1.0.0.29 在 cluster-b 回读 1,516/1,516 行零重复，零 tmp_* 残留，现待拍板是否开启每日定时日跑并提交只读权限申请。",
		},
		{
			name:     "CJK directly before URL does not slice URL",
			input:    "看https://example.invalid/team/service-alpha/merge_requests/102确认是否发布",
			maxRunes: 20,
			wantHead: "看…",
			wantRest: "看https://example.invalid/team/service-alpha/merge_requests/102确认是否发布",
		},
		{
			name:     "CJK plus open paren before URL does not slice URL",
			input:    "看(https://example.invalid/team/service-alpha/merge_requests/102)确认是否发布",
			maxRunes: 20,
			wantHead: "看…",
			wantRest: "看(https://example.invalid/team/service-alpha/merge_requests/102)确认是否发布",
		},
		{
			name:     "URL directly before CJK keeps whole URL intact when it fits",
			input:    "请确认https://example.invalid/mr/102然后继续合并到主分支并通知团队",
			maxRunes: 34,
			wantHead: "请确认https://example.invalid/mr/102…",
			wantRest: "请确认https://example.invalid/mr/102然后继续合并到主分支并通知团队",
		},
		{
			name:     "URL directly before CJK cuts before URL when URL exceeds budget",
			input:    "请确认https://example.invalid/mr/102然后继续合并到主分支并通知团队",
			maxRunes: 25,
			wantHead: "请确认…",
			wantRest: "请确认https://example.invalid/mr/102然后继续合并到主分支并通知团队",
		},
		{
			name:     "numbered list markers are not treated as sentence endings",
			input:    "Pending items: 1. Alpha rollout 2. Beta checks 7. Gamma signoff before region-b deploy",
			maxRunes: 52,
			wantHead: "Pending items: 1. Alpha rollout 2. Beta checks…",
			wantRest: "Pending items: 1. Alpha rollout 2. Beta checks 7. Gamma signoff before region-b deploy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			head, rest := Split(tc.input, tc.maxRunes)
			if utf8.RuneCountInString(head) > tc.maxRunes {
				t.Errorf("head len=%d exceeds maxRunes=%d (%q)", utf8.RuneCountInString(head), tc.maxRunes, head)
			}
			if head != tc.wantHead {
				t.Errorf("head = %q, want %q", head, tc.wantHead)
			}
			if rest != tc.wantRest {
				t.Errorf("rest = %q, want %q", rest, tc.wantRest)
			}
			assertNoMidWordCut(t, tc.name, head, tc.input)
		})
	}

	t.Run("numbered list never leaves dangling marker without ellipsis", func(t *testing.T) {
		input := "Review checklist: 1. Alpha 2. Beta 3. Gamma 4. Delta 5. Epsilon 6. Zeta 7. Eta rollout gate"
		head, _ := Split(input, 75)
		if strings.HasSuffix(head, "7.") {
			t.Fatalf("numbered list marker treated as sentence end: %q", head)
		}
		assertNoMidWordCut(t, "numbered list", head, input)
	})

	t.Run("AppendDetail preserves paragraphs when capped", func(t *testing.T) {
		p1 := "First verification paragraph: build 1.0.0.29 passed all checks on cluster-b."
		p2 := strings.Repeat("Detailed verification metrics and checklist line. ", 60)
		got := AppendDetail(p1, p2)
		if utf8.RuneCountInString(got) > EvidenceMaxRunes {
			t.Errorf("capped detail runes = %d, want <= %d", utf8.RuneCountInString(got), EvidenceMaxRunes)
		}
		if !strings.HasPrefix(got, p1+"\n\n") {
			t.Errorf("expected paragraph break preserved after first paragraph, got prefix %q", string([]rune(got)[:min(120, len([]rune(got)))]))
		}
		assertNoMidWordCut(t, "capped detail", got, p1+"\n\n"+p2)
	})
}

// assertNoMidWordCut fails when a line of text ends a Latin token at "…" that is not a whole token of source: a word,
// a version or a number cut in the middle. (The root package's copy also strips Lark card tags: Split's text has none.)
func assertNoMidWordCut(t *testing.T, label, text, source string) {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		idx := strings.Index(line, "…")
		if idx <= 0 {
			continue
		}
		runes := []rune(line[:idx])
		start := len(runes)
		for start > 0 && IsTokenRune(runes[start-1]) {
			start--
		}
		if tok := string(runes[start:]); start < len(runes) && !containsWholeToken(source, tok) {
			t.Errorf("%s appears mid-word truncated at %q in line %q", label, tok+"…", line)
		}
	}
}

// containsWholeToken says whether tok is in source, case aside, with no token rune right before or after it.
func containsWholeToken(source, tok string) bool {
	sr, tr := []rune(source), []rune(tok)
	for i := 0; i+len(tr) <= len(sr); i++ {
		match := true
		for j := range tr {
			if unicode.ToLower(sr[i+j]) != unicode.ToLower(tr[j]) {
				match = false
				break
			}
		}
		if match && (i == 0 || !IsTokenRune(sr[i-1])) && (i+len(tr) == len(sr) || !IsTokenRune(sr[i+len(tr)])) {
			return true
		}
	}
	return tok == ""
}
