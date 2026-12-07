package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The transports that reach a group's members (collab.Executor): a Persona conversation through the assistant's
// conversation_send / conversation_read tools, a coding Agent through A2A (a2a_send, a2a_get, a2a_cancel), and a
// personal Agent from an agent source through the Agents service. A personal Agent that has not negotiated structured
// replies and non-impersonating sends never reaches its transport: the engine leaves a relay draft that the owner
// forwards by hand (postCollabRelay).

const defaultCollabPollInterval = time.Second

func (h *Manager) newCollabTransport() collab.TurnTransport {
	poll := h.collab.pollInterval
	if poll <= 0 {
		poll = defaultCollabPollInterval
	}
	return collab.NewEndpointMux(
		&collabConversationTransport{h: h, poll: poll},
		&collabA2ATransport{h: h, poll: poll, tasks: map[collabwire.GroupTurnID]string{}},
		&collabEnsembleTransport{h: h, poll: poll},
	)
}

// collabToolCall runs one of the assistant's tools as the group's orchestrator.
func (h *Manager) collabToolCall(ctx context.Context, name string, args any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	var res proto.ToolResult
	if err := h.callAssistant(ctx, assistantwire.MethodTool, assistantwire.ToolCall{Name: name, Arguments: raw}, &res); err != nil {
		return "", err
	}
	text := toolResultText(res)
	if res.IsError {
		if text == "" {
			text = name + " failed"
		}
		return "", errors.New(text)
	}
	return text, nil
}

// toolResultText is a tool result's text blocks, joined.
func toolResultText(res proto.ToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t := strings.TrimSpace(c.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// ---- Persona conversations ----

type collabConversationTransport struct {
	h    *Manager
	poll time.Duration
}

func (t *collabConversationTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	id := strings.TrimSpace(string(req.Member.Binding.ConversationID))
	if id == "" {
		return collabwire.TurnDispatchOutput{}, errors.New("this member has no conversation")
	}
	if _, err := t.h.collabToolCall(ctx, "conversation_send", map[string]any{"id": id, "text": req.Prompt}); err != nil {
		return collabwire.TurnDispatchOutput{}, err
	}
	// The answer is what the conversation says after the prompt, which names the turn; it is taken once it has
	// stopped changing between two reads.
	marker := string(req.Permit.TurnID)
	var last string
	tick := time.NewTicker(t.poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return collabwire.TurnDispatchOutput{}, ctx.Err()
		case <-tick.C:
		}
		transcript, err := t.h.collabToolCall(ctx, "conversation_read", map[string]any{"id": id, "turns": 2})
		if err != nil {
			continue
		}
		reply := agentReplyAfter(transcript, marker)
		if reply != "" && reply == last {
			return collabwire.TurnDispatchOutput{Text: reply}, nil
		}
		last = reply
	}
}

// agentReplyAfter is the Agent's text in a conversation_read transcript after the paragraph that contains marker.
func agentReplyAfter(transcript, marker string) string {
	paras := strings.Split(transcript, "\n\n")
	start := -1
	for i, p := range paras {
		if strings.Contains(p, marker) {
			start = i
		}
	}
	if start < 0 {
		return ""
	}
	var out []string
	for _, p := range paras[start+1:] {
		p = strings.TrimSpace(p)
		head, body, ok := strings.Cut(p, ": ")
		if !ok || !strings.HasPrefix(head, "Agent") {
			continue
		}
		if body = strings.TrimSpace(body); body != "" {
			out = append(out, body)
		}
	}
	return strings.Join(out, "\n\n")
}

// ---- coding Agents over A2A ----

type collabA2ATransport struct {
	h    *Manager
	poll time.Duration

	mu    sync.Mutex
	tasks map[collabwire.GroupTurnID]string // turn → A2A task
}

// a2aTaskView is what a2a_send and a2a_get answer, as far as a turn needs it.
type a2aTaskView struct {
	TaskID string `json:"task_id"`
	State  string `json:"state"`
	Events []struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"events"`
}

func (t *collabA2ATransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	ref := req.Member.Binding.AgentRef
	if ref == nil || strings.TrimSpace(string(ref.Machine)) == "" || strings.TrimSpace(string(ref.Session)) == "" {
		return collabwire.TurnDispatchOutput{}, errors.New("this member has no Agent session")
	}
	p := req.Permit
	text, err := t.h.collabToolCall(ctx, "a2a_send", map[string]any{
		"machine_id": string(ref.Machine),
		"session_id": string(ref.Session),
		// One message per turn and epoch: a retry of the same turn is the same message.
		"message_id": fmt.Sprintf("collab-%s-%d-%s", p.RunID, p.Epoch, p.TurnID),
		"context_id": fmt.Sprintf("collab-%s-%s", p.GroupID, p.RunID),
		"text":       req.Prompt,
	})
	if err != nil {
		return collabwire.TurnDispatchOutput{}, err
	}
	var task a2aTaskView
	if json.Unmarshal([]byte(text), &task) != nil || task.TaskID == "" {
		return collabwire.TurnDispatchOutput{}, fmt.Errorf("a2a_send answered something unexpected")
	}
	t.mu.Lock()
	t.tasks[p.TurnID] = task.TaskID
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.tasks, p.TurnID)
		t.mu.Unlock()
	}()
	tick := time.NewTicker(t.poll)
	defer tick.Stop()
	for {
		if reply, done, err := a2aTurnAnswer(task); done || err != nil {
			return collabwire.TurnDispatchOutput{Text: reply}, err
		}
		select {
		case <-ctx.Done():
			// A last look: an answer already on its way is still filed (as a late reply after a takeover).
			peek, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if text, err := t.h.collabToolCall(peek, "a2a_get", map[string]any{"task_id": task.TaskID}); err == nil {
				var last a2aTaskView
				if json.Unmarshal([]byte(text), &last) == nil {
					if reply, _, _ := a2aTurnAnswer(last); reply != "" {
						return collabwire.TurnDispatchOutput{Text: reply}, nil
					}
				}
			}
			return collabwire.TurnDispatchOutput{}, ctx.Err()
		case <-tick.C:
		}
		text, err := t.h.collabToolCall(ctx, "a2a_get", map[string]any{"task_id": task.TaskID})
		if err != nil {
			continue
		}
		var next a2aTaskView
		if json.Unmarshal([]byte(text), &next) == nil && next.TaskID != "" {
			task = next
		}
	}
}

func (t *collabA2ATransport) CancelTurn(ctx context.Context, _ collabwire.GroupMember, permit collabwire.TurnPermit) error {
	t.mu.Lock()
	id := t.tasks[permit.TurnID]
	t.mu.Unlock()
	if id == "" {
		return nil
	}
	_, err := t.h.collabToolCall(ctx, "a2a_cancel", map[string]any{"task_id": id})
	return err
}

// a2aTurnAnswer reads a task: the target's latest report (any event that is not the sender's own message) once the
// task is done or waits for input. A task that failed or was cancelled with no report is an error.
func a2aTurnAnswer(task a2aTaskView) (reply string, done bool, err error) {
	for i := len(task.Events) - 1; i >= 0; i-- {
		if ev := task.Events[i]; ev.Kind != "message" && strings.TrimSpace(ev.Text) != "" {
			reply = strings.TrimSpace(ev.Text)
			break
		}
	}
	switch task.State {
	case "completed", "input_required":
		return reply, reply != "", nil
	case "failed":
		if reply == "" {
			reply = "the Agent's task failed"
		}
		return "", false, errors.New(reply)
	case "canceled":
		if reply != "" {
			return reply, true, nil
		}
		return "", false, context.Canceled
	}
	return "", false, nil
}

// ---- personal Agents with safe sends ----

type collabEnsembleTransport struct {
	h    *Manager
	poll time.Duration
}

func (t *collabEnsembleTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	if t.h.agents == nil {
		return collabwire.TurnDispatchOutput{}, errors.New("no personal Agents are connected")
	}
	id := strings.TrimSpace(string(req.Member.Binding.ConversationID))
	if id == "" {
		return collabwire.TurnDispatchOutput{}, errors.New("this member has no Agent session")
	}
	var after int64
	if page, err := t.h.agents.Messages(ctx, id, "", 10); err == nil && page != nil {
		for _, m := range page.Messages {
			after = max(after, m.Position)
		}
	}
	if _, err := t.h.agents.Send(ctx, id, agents.NewClientID(), req.Prompt, "collab"); err != nil {
		return collabwire.TurnDispatchOutput{}, err
	}
	tick := time.NewTicker(t.poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return collabwire.TurnDispatchOutput{}, ctx.Err()
		case <-tick.C:
		}
		page, err := t.h.agents.Messages(ctx, id, "", 10)
		if err != nil || page == nil {
			continue
		}
		for i := len(page.Messages) - 1; i >= 0; i-- {
			m := page.Messages[i]
			if m.Position <= after || m.Role != "assistant" {
				continue
			}
			if text := agentMessageText(m); text != "" {
				return collabwire.TurnDispatchOutput{Text: text}, nil
			}
		}
	}
}

func agentMessageText(m agents.Message) string {
	var parts []string
	for _, b := range m.Blocks {
		if t := strings.TrimSpace(b.Text); t != "" && (b.Type == "" || b.Type == "text") {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}
