package segmentrotate

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// WaitSummary makes the one bounded summary call: it never waits out a pause or retries, and it stops waiting
// at timeout even when run does not honour its context.
func WaitSummary(ctx context.Context, timeout time.Duration, run func(context.Context) (assistantwire.ModelCompleteResult, error)) (assistantwire.ModelCompleteResult, error) {
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type answer struct {
		out assistantwire.ModelCompleteResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := run(call)
		done <- answer{out, err}
	}()
	select {
	case a := <-done:
		return a.out, a.err
	case <-call.Done():
		return assistantwire.ModelCompleteResult{}, call.Err()
	}
}

// Summarize keeps the previous summary on a paused, failed or unresponsive
// model. Only cancellation of the switch itself stops the handoff.
func Summarize(ctx context.Context, h *prompts.SegmentHandoff, timeout time.Duration, previous string, run func(context.Context) (assistantwire.ModelCompleteResult, error)) (proto.HandoffSummarySource, string, error) {
	result, err := WaitSummary(ctx, timeout, run)
	if ctx.Err() != nil {
		return proto.HandoffSummaryNone, "", ctx.Err()
	}
	source := proto.HandoffSummaryModel
	fallback := ""
	summary := SanitizeText(result.Text)
	if err != nil || summary == "" {
		fallback = summaryFallback(result, err, timeout)
		h.Partial = true
		summary = SanitizeText(previous)
		source = proto.HandoffSummaryPrevious
		if summary == "" {
			source = proto.HandoffSummaryNone
		}
	}
	_, _, h.Summary, _, h.Partial = BoundHandoff("", "", summary, nil, h.Partial)
	return source, fallback, nil
}

// summaryFallback says, for the log, why a handoff went without a new summary. It is diagnostic only: it changes
// neither the output budget, the timeout nor the previous-summary fallback. A reply cut off at max_tokens with no
// text is reported as such instead of "no summary"; the caller's output breakdown (thinking vs answer tokens) is
// estimated from streamed blocks when the provider reports no separate counts, so it is not an exact vendor count.
func summaryFallback(result assistantwire.ModelCompleteResult, err error, timeout time.Duration) string {
	var re *rpc.Error
	switch {
	case err == nil && result.StopReason == "max_tokens":
		return "the model reached max_tokens before writing a summary"
	case err == nil:
		return "the model returned no summary"
	case errors.Is(err, context.DeadlineExceeded):
		return "the model did not answer within " + timeout.String()
	case errors.As(err, &re) && re.Code == assistantwire.CodeModelPaused:
		return "the knowledge-processing model is paused"
	case errors.As(err, &re) && re.Code == assistantwire.CodeModelUnavailable:
		return "the knowledge-processing model is unavailable"
	default:
		return "the summary call failed: " + SwitchErrorText(err)
	}
}

// SwitchErrorLimit caps the error kept on a switch, which a batch item may show as its reason.
const SwitchErrorLimit = 512

func SwitchErrorText(err error) string {
	text := err.Error()
	if len(text) > SwitchErrorLimit {
		text = strings.ToValidUTF8(text[:SwitchErrorLimit], "")
	}
	return text
}
