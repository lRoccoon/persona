package transcript

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const compactConversation = "11111111-2222-4333-8444-555555555555"

func TestAgyTranscriptMapsCompactToDividerNotices(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:00:00Z","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:00:05Z","content":"hello","input_tokens":4000,"cache_read_tokens":246000,"output_tokens":120}`,
		`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:15:00Z","content":"<USER_REQUEST>\n/compact\n</USER_REQUEST>","client_msg_id":"cmp-1"}`,
		`{"step_index":3,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-27T01:15:10Z","content":"# Resuming","input_tokens":3800,"cache_read_tokens":250200,"output_tokens":6000}`,
		`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:16:00Z","content":"<USER_REQUEST>\nnext\n</USER_REQUEST>"}`,
	}, "\n") + "\n"

	steps, _ := ParseSteps([]byte(raw), compactConversation)
	h := MapHistory(steps, time.Now(), nil)
	if h.Usage().Turns() != 2 {
		t.Fatalf("turns = %d, want 2 (/compact must not count as user turn)", h.Usage().Turns())
	}
	if len(h.Items()) != 5 {
		t.Fatalf("items count = %d, want 5: %+v", len(h.Items()), h.Items())
	}
	if h.Items()[2].Role != "system" || h.Items()[2].Kind != proto.KindNotice || h.Items()[2].Text != transcript.CompactNotice || h.Items()[2].ClientMsgID != "cmp-1" {
		t.Fatalf("item[2] = %+v, want CompactNotice", h.Items()[2])
	}
	if h.Items()[3].Role != "system" || h.Items()[3].Kind != proto.KindNotice || h.Items()[3].Text != transcript.CompactedNotice || h.Items()[3].Compact == nil || h.Items()[3].Compact.PreTokens != 254_000 {
		t.Fatalf("item[3] = %+v, want CompactedNotice with pre_tokens=254000", h.Items()[3])
	}
	usage := ExtractUsage(steps)
	if usage.Turns() != 2 || usage.Compactions() != 1 || usage.ContextTokens() != 0 {
		t.Fatalf("ExtractUsage = %+v", usage)
	}
}

func TestSummarizeAgyTurnPreservesLastTextAcrossStandaloneCompact(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:00:00Z","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:00:05Z","content":"Previous reply.","input_tokens":4000,"cache_read_tokens":246000,"output_tokens":120}`,
		`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:15:00Z","content":"<USER_REQUEST>\n/compact keep decisions\n</USER_REQUEST>"}`,
		`{"step_index":3,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-27T01:15:10Z","content":"# Resuming","input_tokens":3800,"cache_read_tokens":250200,"output_tokens":6000}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:15:15Z","content":"Context compaction completed.","input_tokens":1000,"cache_read_tokens":12000,"output_tokens":15}`,
	}, "\n") + "\n"
	steps, _ := ParseSteps([]byte(raw), compactConversation)
	ev := SummarizeTurn(steps)
	if ev.LastText() != "Previous reply." {
		t.Fatalf("lastText = %q, want %q after standalone /compact post-checkpoint reply", ev.LastText(), "Previous reply.")
	}

	// A subsequent user turn resumes normal lastText tracking.
	nextRaw := raw + strings.Join([]string{
		`{"step_index":5,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:16:00Z","content":"<USER_REQUEST>\nnext\n</USER_REQUEST>"}`,
		`{"step_index":6,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:16:05Z","content":"Next reply."}`,
	}, "\n") + "\n"
	nextSteps, _ := ParseSteps([]byte(nextRaw), compactConversation)
	if ev := SummarizeTurn(nextSteps); ev.LastText() != "Next reply." {
		t.Fatalf("lastText after next turn = %q, want %q", ev.LastText(), "Next reply.")
	}

	// Mid-turn auto-compaction (no /compact command and prior step was mid-work tool execution) still updates lastText.
	midTurnRaw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-27T01:00:00Z","content":"<USER_REQUEST>\ndo work\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:00:05Z","content":"Checking","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls"}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:00:06Z","content":"ok"}`,
		`{"step_index":3,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-27T01:00:10Z","content":"# Auto"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-27T01:00:15Z","content":"Done after auto-compact."}`,
	}, "\n") + "\n"
	midSteps, _ := ParseSteps([]byte(midTurnRaw), compactConversation)
	if ev := SummarizeTurn(midSteps); ev.LastText() != "Done after auto-compact." {
		t.Fatalf("mid-turn auto-compact lastText = %q, want %q", ev.LastText(), "Done after auto-compact.")
	}
}

func TestAgyTranscriptTokenExtractionAndUsage(t *testing.T) {
	// Realistic agy JSONL: exclusive input_tokens + cache_read_tokens, optional cache_write_tokens,
	// in-place step completion (step 1 RUNNING -> DONE), nested usage fallback, checkpoint compaction,
	// and a subsequent reply after compaction.
	const fixture = "" +
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T10:00:00Z","content":"Inspect files"}` + "\n" +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-11-21T10:00:01Z","model":"gemini-4-neon-high","thinking":"Drafting","input_tokens":100,"output_tokens":50}` + "\n" +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:01Z","model":"gemini-4-neon-high","thinking":"Reading file first","content":"I will read it.","input_tokens":32396,"cache_read_tokens":0,"output_tokens":862,"tool_calls":[{"name":"read_file","args":{"Path":"/tmp/a.go"}}]}` + "\n" +
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-21T10:00:02Z","content":"package main"}` + "\n" +
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:03Z","model":"claude-opus-5-5-high","content":"All checked.","input_tokens":5727,"cache_read_tokens":32397,"cache_write_tokens":400,"cache_write_1h_tokens":100,"output_tokens":226}` + "\n" +
		`{"step_index":4,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-11-21T10:00:04Z","input_tokens":3201,"cache_read_tokens":509879,"output_tokens":4554}` + "\n" +
		`{"step_index":5,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T10:00:05Z","content":"Next question"}` + "\n" +
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:06Z","model":"gemini-4-neon-high","content":"Post-checkpoint answer.","usage":{"input_tokens":12000,"cache_read_input_tokens":3000,"cache_creation_input_tokens":500,"output_tokens":310,"model_context_window":1048576}}` + "\n"

	steps, _ := ParseSteps([]byte(fixture), compactConversation)
	history := MapHistory(steps, time.Time{}, nil)
	extracted := ExtractUsage(steps)

	// Step 1's RUNNING draft was replaced by DONE (output 862, not 50+862).
	// Checkpoint's output_tokens is system summarization, not assistant reply output.
	wantOutput := 862 + 226 + 310
	wantContext := 12000 + 3000 + 500
	if history.Usage().OutputTokens() != wantOutput || extracted.OutputTokens() != wantOutput {
		t.Fatalf("outputTokens = %d / %d, want %d", history.Usage().OutputTokens(), extracted.OutputTokens(), wantOutput)
	}
	if history.Usage().ContextTokens() != wantContext || extracted.ContextTokens() != wantContext {
		t.Fatalf("contextTokens = %d / %d, want %d", history.Usage().ContextTokens(), extracted.ContextTokens(), wantContext)
	}
	if history.Usage().ContextWindow() != 1_048_576 || extracted.ContextWindow() != 1_048_576 {
		t.Fatalf("contextWindow = %d / %d, want 1048576", history.Usage().ContextWindow(), extracted.ContextWindow())
	}
	if history.Usage().Compactions() != 1 || history.Usage().Turns() != 2 || history.Usage().Compacted() {
		t.Fatalf("compactions=%d turns=%d compacted=%v", history.Usage().Compactions(), history.Usage().Turns(), history.Usage().Compacted())
	}

	// Step 1 produced 3 items (thinking, text, tool_use): Usage must appear ONLY on the first item, Model on all 3.
	var step1Items []proto.Item
	var step3Item, step6Item proto.Item
	for _, it := range history.Items() {
		switch it.Seq {
		case 2:
			step1Items = append(step1Items, it)
		case 4:
			step3Item = it
		case 7:
			step6Item = it
		}
	}
	if len(step1Items) != 3 {
		t.Fatalf("step 1 items = %+v", step1Items)
	}
	wantStep1Usage := []proto.TokenUsage{{Model: "gemini-4-neon-high", Input: 32396, Output: 862}}
	if !reflect.DeepEqual(step1Items[0].Usage, wantStep1Usage) {
		t.Fatalf("step 1 first item usage = %+v, want %+v", step1Items[0].Usage, wantStep1Usage)
	}
	if step1Items[1].Usage != nil || step1Items[2].Usage != nil {
		t.Fatalf("step 1 secondary items must not duplicate usage: %+v, %+v", step1Items[1].Usage, step1Items[2].Usage)
	}
	for i, it := range step1Items {
		if it.Model != "gemini-4-neon-high" {
			t.Errorf("step 1 item %d model = %q, want gemini-4-neon-high", i, it.Model)
		}
	}

	wantStep3Usage := []proto.TokenUsage{{
		Model:        "claude-opus-5-5-high",
		Input:        5727,
		Output:       226,
		CacheRead:    32397,
		CacheWrite:   400,
		CacheWrite1h: 100,
	}}
	if !reflect.DeepEqual(step3Item.Usage, wantStep3Usage) || step3Item.Model != "claude-opus-5-5-high" {
		t.Fatalf("step 3 item = %+v, want usage %+v", step3Item, wantStep3Usage)
	}

	wantStep6Usage := []proto.TokenUsage{{
		Model:      "gemini-4-neon-high",
		Input:      12000,
		Output:     310,
		CacheRead:  3000,
		CacheWrite: 500,
	}}
	if !reflect.DeepEqual(step6Item.Usage, wantStep6Usage) {
		t.Fatalf("step 6 item usage = %+v, want %+v", step6Item.Usage, wantStep6Usage)
	}

	// FoldWork must aggregate a folded work run's usage into Fold.Usage without losing or duplicating tokens.
	const workOnly = "" +
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T10:00:00Z","content":"Inspect"}` + "\n" +
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:01Z","model":"gemini-4-neon-high","thinking":"Reading","input_tokens":32396,"output_tokens":862,"tool_calls":[{"name":"read_file","args":{"Path":"/tmp/a.go"}}]}` + "\n" +
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-21T10:00:02Z","content":"package main"}` + "\n" +
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T10:00:03Z","model":"gemini-4-neon-high","content":"Done."}` + "\n"
	workSteps, _ := ParseSteps([]byte(workOnly), compactConversation)
	folded := transcript.FoldWork(MapHistory(workSteps, time.Time{}, nil).Items())
	var foldUsage []proto.TokenUsage
	for _, it := range folded {
		if it.Kind == proto.KindFold && it.Fold != nil {
			foldUsage = append(foldUsage, it.Fold.Usage...)
		}
	}
	if !reflect.DeepEqual(foldUsage, wantStep1Usage) {
		t.Fatalf("folded work usage = %+v, want %+v", foldUsage, wantStep1Usage)
	}
}

func TestAgyTranscriptCheckpointResetsContextAndRewindExcludesAbandoned(t *testing.T) {
	// Compaction at the tail leaves ContextTokens == 0 until the next reply.
	const compacted = "" +
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T10:00:00Z","content":"hi"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T10:00:01Z","model":"claude-opus-5-5-high","content":"done","input_tokens":50000,"cache_read_tokens":450000,"output_tokens":300}` + "\n" +
		`{"step_index":2,"type":"CHECKPOINT","created_at":"2026-11-21T10:00:02Z","input_tokens":3000,"cache_read_tokens":500000,"output_tokens":4000}` + "\n"
	steps, _ := ParseSteps([]byte(compacted), compactConversation)
	u := ExtractUsage(steps)
	if u.ContextTokens() != 0 || !u.Compacted() || u.OutputTokens() != 300 || u.Compactions() != 1 {
		t.Fatalf("after checkpoint: %+v", u)
	}

	// Rewind drops abandoned step 2 and replaces step 1.
	const rewound = "" +
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T10:00:00Z","content":"hi"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T10:00:01Z","model":"gemini-4-neon-high","content":"old","input_tokens":40000,"output_tokens":900}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T10:00:02Z","model":"gemini-4-neon-high","content":"abandoned","input_tokens":60000,"output_tokens":1200}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T10:01:01Z","model":"gemini-4-neon-high","content":"replacement","input_tokens":15000,"cache_read_tokens":2000,"output_tokens":120}` + "\n"
	steps, _ = ParseSteps([]byte(rewound), compactConversation)
	u = ExtractUsage(steps)
	if u.ContextTokens() != 17000 || u.OutputTokens() != 120 {
		t.Fatalf("after rewind: context=%d output=%d, want 17000 / 120", u.ContextTokens(), u.OutputTokens())
	}

	// Missing, zero, negative, and synthetic-model fields degrade honestly.
	const missing = "" +
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-21T10:00:00Z","content":"hi"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T10:00:01Z","model":"<synthetic>","content":"plain"}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-11-21T10:00:02Z","content":"neg","input_tokens":-10,"output_tokens":-5,"cache_read_tokens":-1}` + "\n"
	steps, _ = ParseSteps([]byte(missing), compactConversation)
	h := MapHistory(steps, time.Time{}, nil)
	if h.Usage().HasUsage() || h.Usage().ContextTokens() != 0 || h.Usage().OutputTokens() != 0 || h.Usage().Model() != "" {
		t.Fatalf("missing/negative usage should stay zero: %+v", h.Usage())
	}
	for _, it := range h.Items() {
		if it.Usage != nil || it.Model != "" {
			t.Fatalf("unexpected usage or model on degraded item: %+v", it)
		}
	}
}
