package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/proto"
)

var agentWaitPoll = time.Second

type agentWaitTarget func(context.Context) (string, string, error)

func fixedWaitTarget(machine, session string) agentWaitTarget {
	return func(context.Context) (string, string, error) { return machine, session, nil }
}

type agentWaitResult struct {
	State       string `json:"state"`
	AgentState  string `json:"agent_state,omitempty"`
	InputID     string `json:"input_id"`
	Machine     string `json:"machine,omitempty"`
	Session     string `json:"session_id,omitempty"`
	Link        string `json:"link,omitempty"`
	Reply       string `json:"reply,omitempty"`
	Question    string `json:"question,omitempty"`
	Interaction string `json:"interaction_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

func (s *Service) waitAgentReply(ctx context.Context, receipt, inputID string, wait time.Duration, target agentWaitTarget) string {
	text, _ := s.waitAgentReplyWithOutcome(ctx, receipt, inputID, wait, target)
	return text
}

func (s *Service) waitAgentReplyWithOutcome(ctx context.Context, receipt, inputID string, wait time.Duration, target agentWaitTarget) (string, *agentWaitResult) {
	if wait <= 0 || inputID == "" {
		return receipt, nil
	}
	wctx, cancel := context.WithTimeout(ctx, min(wait, agentwait.MaxWait))
	defer cancel()
	result := agentWaitResult{State: "timeout", InputID: inputID}
	loggedListErr := false
	decided := false // the loop ended on an outcome, not on the deadline or cancellation
	ticker := time.NewTicker(agentWaitPoll)
	defer ticker.Stop()
	// pollOnce runs one bounded observation round against the node. It reports true when the
	// round settled a terminal outcome (completed reply, question, failure or unavailable read).
	pollOnce := func(pollCtx context.Context) bool {
		machine, session, failure := target(pollCtx)
		if failure != nil {
			result.State, result.Detail, decided = "failed", failure.Error(), pollCtx.Err() == nil
			return true
		}
		if machine == "" || session == "" {
			return false
		}
		result.Machine, result.Session = machine, session
		result.Link = sessionLink(s.webBase(pollCtx), machine, session, false)
		var page struct {
			Items []proto.Item `json:"items"`
		}
		// Read bounded recent exchanges, without folding away the input correlator.
		// If an older input has fallen outside this window, report unknown/timeout,
		// never substitute the most recent reply.
		err := s.call(pollCtx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 10, "lazy_images": true}, &page)
		if err != nil {
			result.State, result.Detail = "unavailable", "The dispatched input was not resent; read the agent before trying again."
			decided = pollCtx.Err() == nil
			return true
		}
		c, ok := s.session(pollCtx, machine, session)
		if ok {
			result.AgentState = c.Status
			if observed, found := agentWaitObservation(page.Items, inputID, c); found {
				observed.InputID, observed.Machine, observed.Session, observed.Link = inputID, machine, session, result.Link
				observed.AgentState = c.Status
				result, decided = observed, true
				return true
			}
			// Only this input's transcript line can open the question path. A question
			// from the previous turn must not satisfy a send still in the runtime queue.
			if at, found := agentWaitInput(page.Items, inputID); found {
				var pending struct {
					Interactions []proto.Interaction `json:"interactions"`
				}
				if err := s.call(pollCtx, DeviceAll, DeviceInteractionsList, map[string]any{}, &pending); err == nil {
					for _, ix := range pending.Interactions {
						if ix.SessionID == session && (ix.MachineID == "" || ix.MachineID == machine) &&
							(ix.Kind == proto.IxQuestion || ix.Kind == proto.IxElicitation) && !ix.Private &&
							!at.TS.IsZero() && !ix.CreatedAt.Before(at.TS) {
							result.State, result.Question, result.Interaction = "question", questionSummary(ix), ix.ID
							if result.Question == "" {
								result.Question = ix.Summary
							}
							break
						}
					}
					if result.State == "question" {
						decided = true
						return true
					}
				} else if !loggedListErr && pollCtx.Err() == nil {
					loggedListErr = true
					s.logf("assistant: agent_wait %s/%s: %s: %v", machine, session, DeviceInteractionsList, err)
				}
			}
		}
		return false
	}
	for {
		if wctx.Err() != nil {
			break
		}
		if pollOnce(wctx) {
			break
		}
		select {
		case <-wctx.Done():
		case <-ticker.C:
		}
	}
	// The last regular poll can read before the reply lands and the deadline then fires in
	// the final wait window. Give that arrival one fresh bounded read before declaring timeout,
	// so an already-arrived reply is returned (the observed wait_seconds=30 false timeout).
	if !decided && ctx.Err() == nil && wctx.Err() != nil {
		finalCtx, finalCancel := context.WithTimeout(context.WithoutCancel(ctx), agentwait.FinalReadBudget)
		defer finalCancel()
		pollOnce(finalCtx)
	}
	switch {
	case decided: // an outcome found before the deadline stands even when the deadline has passed by now
	case ctx.Err() != nil:
		result.State = "cancelled"
	case wctx.Err() != nil:
		result.State = "timeout"
	}
	raw, _ := json.Marshal(result)
	return receipt + "\n\nInline observation (normal supervision and task_review still apply):\n" + string(raw), &result
}

// agentWaitInput and agentWaitObservation are the root-facing wrappers around the pure
// correlation rules in internal/assistant/agentwait; the root wire result type stays here.
func agentWaitInput(items []proto.Item, inputID string) (proto.Item, bool) {
	return agentwait.FindInput(items, inputID)
}

func agentWaitObservation(items []proto.Item, inputID string, c proto.Session) (agentWaitResult, bool) {
	state, reply, detail, ok := agentwait.Observe(items, inputID, c)
	if !ok {
		return agentWaitResult{}, false
	}
	return agentWaitResult{State: state, Reply: reply, Detail: detail}, true
}
