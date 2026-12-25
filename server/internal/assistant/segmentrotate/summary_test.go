package segmentrotate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLogicalSummaryIsOneBoundedCall(t *testing.T) {
	timeout := time.Minute
	calls := 0
	out, err := WaitSummary(t.Context(), timeout, func(context.Context) (assistantwire.ModelCompleteResult, error) {
		calls++
		return assistantwire.ModelCompleteResult{Text: "fake summary"}, nil
	})
	if err != nil || calls != 1 || out.Text != "fake summary" {
		t.Fatalf("summary: %+v %v", out, err)
	}
	// A paused model is never waited out: the pause comes back after the one call.
	calls = 0
	_, err = WaitSummary(t.Context(), timeout, func(context.Context) (assistantwire.ModelCompleteResult, error) {
		calls++
		return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelPaused, Message: "fake quota pause", Data: json.RawMessage(`{"until":"2099-01-01T00:00:00Z"}`)}
	})
	var re *rpc.Error
	if calls != 1 || !errors.As(err, &re) || re.Code != assistantwire.CodeModelPaused {
		t.Fatalf("a paused model must end the wait after one call: calls=%d err=%v", calls, err)
	}
	// A call that never answers, and ignores its context, is given up at the timeout.
	timeout = 50 * time.Millisecond
	block := make(chan struct{})
	defer close(block)
	began := time.Now()
	_, err = WaitSummary(t.Context(), timeout, func(context.Context) (assistantwire.ModelCompleteResult, error) {
		<-block
		return assistantwire.ModelCompleteResult{}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 5*time.Second {
		t.Fatalf("a hung summary call must end at its timeout: %v after %s", err, time.Since(began))
	}
}

func TestRecoveryPointersReserveReceipts(t *testing.T) {
	var items []OpenTodoPointer
	for range 80 {
		items = append(items, NewOpenTodoPointer("todo", strings.Repeat("a", 100), "open", "", time.Time{}))
	}
	for _, set := range [][]OpenTodoPointer{nil, items} {
		got := FormatRecoveryPointers("en", set, "pending")
		if !strings.HasPrefix(got, "pending") || len(got) > OpenTodosMaxBytes || len(set) > 0 && !strings.Contains(got, "todo") {
			t.Fatal(got)
		}
	}
}

func summaryDraft() prompts.SegmentHandoff {
	return prompts.SegmentHandoff{Language: "en", Text: "next message", Recent: []prompts.HandoffTurn{{Role: "user", Text: "fake recent turn"}}}
}
func TestLogicalHandoffSummaryFallsBackAtOnce(t *testing.T) {
	timeout := 50 * time.Millisecond
	hang := make(chan struct{})
	defer close(hang)
	for _, tt := range []struct {
		name string
		run  func(context.Context) (assistantwire.ModelCompleteResult, error)
		want string
	}{
		{"paused", func(context.Context) (assistantwire.ModelCompleteResult, error) {
			return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelPaused, Message: "fake quota pause", Data: json.RawMessage(`{"until":"2099-01-01T00:00:00Z"}`)}
		}, "paused"},
		{"unavailable", func(context.Context) (assistantwire.ModelCompleteResult, error) {
			return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "fake: nothing to call"}
		}, "unavailable"},
		{"failed", func(context.Context) (assistantwire.ModelCompleteResult, error) {
			return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "fake upstream failure"}
		}, "fake upstream failure"},
		{"empty", func(context.Context) (assistantwire.ModelCompleteResult, error) {
			return assistantwire.ModelCompleteResult{Text: "  "}, nil
		}, "no summary"},
		{"slow", func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
			<-ctx.Done()
			return assistantwire.ModelCompleteResult{}, ctx.Err()
		}, "did not answer"},
		{"hung", func(context.Context) (assistantwire.ModelCompleteResult, error) {
			<-hang
			return assistantwire.ModelCompleteResult{}, nil
		}, "did not answer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32 // The callback can finish concurrently with the timeout fallback.
			began := time.Now()
			out := summaryDraft()
			source, fallback, err := Summarize(t.Context(), &out, timeout, "fake earlier summary", func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
				calls.Add(1)
				return tt.run(ctx)
			})
			if err != nil || calls.Load() != 1 || !strings.Contains(fallback, tt.want) {
				t.Fatalf("the switch must go on without the model after one call: calls=%d fallback=%q err=%v", calls.Load(), fallback, err)
			}
			if time.Since(began) > 5*time.Second {
				t.Fatalf("the fallback waited %s", time.Since(began))
			}
			if out.Summary != "fake earlier summary" || source != proto.HandoffSummaryPrevious || !out.Partial || len(out.Recent) != 1 || out.Recent[0].Text != "fake recent turn" {
				t.Fatalf("fallback handoff lost the recent turns, earlier summary, or source metadata: %+v", out)
			}
			if text := RenderSegment(out); !strings.Contains(text, "fake recent turn") || !strings.Contains(text, "Some history is unavailable.") {
				t.Fatalf("fallback handoff renders without the recent turns or the partial note: %q", text)
			}
		})
	}
	out := summaryDraft()
	source, fallback, err := Summarize(t.Context(), &out, timeout, "fake earlier summary", func(context.Context) (assistantwire.ModelCompleteResult, error) {
		return assistantwire.ModelCompleteResult{Text: "fake new summary"}, nil
	})
	if err != nil || fallback != "" || out.Summary != "fake new summary" || source != proto.HandoffSummaryModel || out.Partial {
		t.Fatalf("a summary in time is used: %+v %q %v", out, fallback, err)
	}
	// Only the end of the sweep's own context is an error.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, fallback, err = Summarize(ctx, &prompts.SegmentHandoff{}, timeout, "", func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
		return assistantwire.ModelCompleteResult{}, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || fallback != "" {
		t.Fatalf("a cancelled sweep must stop, not fall back: %q %v", fallback, err)
	}
}

func TestLogicalSummaryHasABoundedUTF8Page(t *testing.T) {
	calls := 0
	h := summaryDraft()
	_, fallback, err := Summarize(t.Context(), &h, time.Minute, "", func(context.Context) (assistantwire.ModelCompleteResult, error) {
		calls++
		return assistantwire.ModelCompleteResult{Text: strings.Repeat("界", 9000)}, nil
	})
	if err != nil || fallback != "" || calls != 1 {
		t.Fatalf("summary call: calls=%d fallback=%q err=%v", calls, fallback, err)
	}
	if len(h.Summary) > SummaryMaxBytes || !utf8.ValidString(h.Summary) || !h.Partial || !strings.HasSuffix(h.Summary, "…") {
		t.Fatalf("over-page summary was not bounded and marked partial: bytes=%d runes=%d partial=%v", len(h.Summary), utf8.RuneCountInString(h.Summary), h.Partial)
	}
}

func TestLogicalHandoffIncludesToolOutcomesAndPreviousExecution(t *testing.T) {
	items := []proto.Item{
		{ID: "1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Create a test to-do"},
		{ID: "2", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "todo_create", ToolInput: json.RawMessage(`{"title":"Switch check"}`)},
		{ID: "3", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolName: "todo_create", Text: `{"id":"todo_1234","status":"open"}`},
		{ID: "4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Created todo_1234.", Model: "model-alpha"},
	}

	var roles []string
	var texts []string
	for _, item := range items {
		turn, ok, partial := HandoffTurnFromItem(item)
		if !ok || partial {
			t.Fatalf("unexpected handoff turn for %+v: ok=%v partial=%v", item, ok, partial)
		}
		roles = append(roles, turn.Role)
		texts = append(texts, turn.Text)
	}
	if strings.Join(roles, ",") != "user,tool_use,tool_result,assistant" {
		t.Fatalf("handoff turn roles = %v", roles)
	}
	if !strings.Contains(texts[1], "todo_create") || !strings.Contains(texts[2], "todo_1234") {
		t.Fatalf("tool evidence missing from handoff turns: %v", texts)
	}

	launcher, model := "primary-launcher", LastAssistantModel(items)
	renderedZH := RenderSegment(prompts.SegmentHandoff{Language: "zh-Hans", FromLauncher: launcher, FromModel: model, Summary: "Created todo_1234.", Text: "Continue"})
	if !strings.Contains(renderedZH, "此前运行环境：启动器 primary-launcher，模型 model-alpha。") {
		t.Fatalf("zh-Hans handoff missing previous execution: %s", renderedZH)
	}
	renderedEN := RenderSegment(prompts.SegmentHandoff{Language: "en", FromLauncher: launcher, FromModel: model, Summary: "Created todo_1234.", Text: "Continue"})
	if !strings.Contains(renderedEN, "Previous execution: launcher primary-launcher, model model-alpha.") {
		t.Fatalf("en handoff missing previous execution: %s", renderedEN)
	}
	renderedJA := RenderSegment(prompts.SegmentHandoff{Language: "ja", FromLauncher: launcher, FromModel: model, Summary: "Created todo_1234.", Text: "Continue"})
	if !strings.Contains(renderedJA, "直前の実行環境：ランチャー primary-launcher、モデル model-alpha。") {
		t.Fatalf("ja handoff missing previous execution: %s", renderedJA)
	}
}

func TestForwardLogicalHandoffAcrossMachines(t *testing.T) {
	prev := json.RawMessage(`{"summary":"Earlier work","transcript_path":"/example/session.jsonl","older":[{"native_session_id":"prior","transcript_path":"/example/prior.jsonl"},{"native_session_id":"old","transcript_path":"/example/old.jsonl"}],"prepared_supervision":"keep"}`)
	for _, target := range []string{"local", "other"} {
		raw, err := ForwardHandoff(prev, "local", target)
		var got struct {
			Summary             string
			TranscriptPath      string `json:"transcript_path"`
			PreparedSupervision string `json:"prepared_supervision"`
		}
		if err != nil || json.Unmarshal(raw, &got) != nil || got.Summary != "Earlier work" || got.PreparedSupervision != "keep" || (got.TranscriptPath != "") != (target == "local") ||
			!strings.Contains(string(raw), "prior") || !strings.Contains(string(raw), "old") ||
			strings.Count(string(raw), "transcript_path") != map[string]int{"local": 3, "other": 0}[target] {
			t.Fatalf("forward to %s: %s, %v", target, raw, err)
		}
	}
}

// A reply cut off at max_tokens before any answer text says why, so the log and the switch show that the model ran
// out of output room rather than that it wrote nothing. The previous summary is kept either way.
func TestLogicalHandoffSummaryReportsMaxTokensTruncation(t *testing.T) {
	out := summaryDraft()
	source, fallback, err := Summarize(t.Context(), &out, time.Minute, "fake earlier summary", func(context.Context) (assistantwire.ModelCompleteResult, error) {
		return assistantwire.ModelCompleteResult{Text: "", StopReason: "max_tokens", Usage: assistantwire.ModelUsage{OutputTokens: 2048, Requests: 1}}, nil
	})
	if err != nil || !strings.Contains(fallback, "max_tokens") {
		t.Fatalf("truncated summary fallback = %q, err=%v", fallback, err)
	}
	if source != proto.HandoffSummaryPrevious || out.Summary != "fake earlier summary" || !out.Partial {
		t.Fatalf("truncated summary did not keep the previous summary: %+v source=%s", out, source)
	}
	// A cut-off reply that still carried text is a summary: the truncation only matters when no text came.
	out = summaryDraft()
	source, fallback, err = Summarize(t.Context(), &out, time.Minute, "fake earlier summary", func(context.Context) (assistantwire.ModelCompleteResult, error) {
		return assistantwire.ModelCompleteResult{Text: "partial summary", StopReason: "max_tokens"}, nil
	})
	if err != nil || fallback != "" || source != proto.HandoffSummaryModel || out.Summary != "partial summary" {
		t.Fatalf("truncated but non-empty summary was dropped: %+v %q %v", out, fallback, err)
	}
}

func TestLastAssistantModelSkipsSupervisionTurns(t *testing.T) {
	supHeader := prompts.MessageSourceText("check worker status", &proto.MessageSource{Kind: proto.SourceSupervision})
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Build the report"},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Working on it", Model: "gemini-4-neon-xhigh"},
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "check", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Seq: 3, Role: "user", Kind: proto.KindImage},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Checked", Model: "gemini-helium-high"},
		{Seq: 5, Role: "user", Kind: proto.KindText, Text: supHeader},
		{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Promoted", Model: "gemini-helium-high", SupervisionUser: true},
	}
	if got := LastAssistantModel(items); got != "gemini-4-neon-xhigh" {
		t.Fatalf("LastAssistantModel = %q, want gemini-4-neon-xhigh", got)
	}
	if !LastTurnWasSupervision(items) {
		t.Fatal("expected LastTurnWasSupervision=true for trailing supervision turn")
	}

	// Supervision-only history returns empty model.
	onlySup := items[2:]
	if got := LastAssistantModel(onlySup); got != "" || !LastTurnWasSupervision(onlySup) {
		t.Fatalf("supervision-only history: model=%q lastSup=%v", got, LastTurnWasSupervision(onlySup))
	}

	// A subsequent ordinary turn restores LastAssistantModel and clears LastTurnWasSupervision.
	withLater := append(items,
		proto.Item{Seq: 7, Role: "user", Kind: proto.KindText, Text: "Thanks, continue"},
		proto.Item{Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Continuing", Model: "gemini-4-carbon-high"},
	)
	if got := LastAssistantModel(withLater); got != "gemini-4-carbon-high" {
		t.Fatalf("after ordinary turn: LastAssistantModel = %q, want gemini-4-carbon-high", got)
	}
	if LastTurnWasSupervision(withLater) {
		t.Fatal("expected LastTurnWasSupervision=false after ordinary turn")
	}
}
