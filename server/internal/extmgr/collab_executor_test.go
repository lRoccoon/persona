package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// @codex is reached over A2A; the owner pauses while it works; its answer still arrives and lands in the collapsed
// returned-after-takeover area, and the next member it names (@verifier) is never woken.
func TestCollabA2APauseQuarantinesLateReply(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	h.collab.pollInterval = 10 * time.Millisecond
	t.Cleanup(h.stopCollab)
	tok := deviceToken("phone-collab-e2e", roleFull)

	sent := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var calls []string
	cancelled := false
	h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodTool {
			return json.RawMessage(`{}`), nil
		}
		var tc assistantwire.ToolCall
		if err := json.Unmarshal(raw, &tc); err != nil {
			return nil, err
		}
		var args map[string]any
		_ = json.Unmarshal(tc.Arguments, &args)
		mu.Lock()
		calls = append(calls, tc.Name)
		wasCancelled := cancelled
		mu.Unlock()
		answer := func(text string) (json.RawMessage, error) { return json.Marshal(proto.TextResult(text, false)) }
		switch tc.Name {
		case "a2a_send":
			if args["machine_id"] != "mac-1" || args["session_id"] != "sess-codex" || !strings.Contains(args["text"].(string), "implement") {
				t.Errorf("a2a_send args = %v", args)
			}
			once.Do(func() { close(sent) })
			return answer(`{"task_id":"task-1","state":"working","events":[{"kind":"message","text":"prompt"}]}`)
		case "a2a_cancel":
			mu.Lock()
			cancelled = true
			mu.Unlock()
			return answer(`{"task_id":"task-1","state":"canceled","events":[]}`)
		case "a2a_get":
			if wasCancelled {
				return answer(`{"task_id":"task-1","state":"completed","events":[{"kind":"message","text":"prompt"},{"kind":"status","state":"completed","text":"@verifier late Codex patch ready"}]}`)
			}
			return answer(`{"task_id":"task-1","state":"working","events":[{"kind":"message","text":"prompt"}]}`)
		case "conversation_send", "conversation_read":
			t.Errorf("the verifier was reached after the pause: %s %v", tc.Name, args)
		}
		return answer("{}")
	}

	mux := h.routes()
	if code, out := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("turn on: %d %v", code, out)
	}
	code, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"Relay","members":[
		{"participant_id":"codex","display_name":"Codex","kind":"coding_agent","role":"member",
		 "binding":{"endpoint_kind":"coding_a2a","agent_ref":{"machine":"mac-1","session":"sess-codex"}}},
		{"participant_id":"verifier","display_name":"Verifier","kind":"persona_agent","role":"reviewer",
		 "binding":{"endpoint_kind":"persona_conversation","conversation_id":"conv-verifier"}}]}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	groupID := created["group"].(map[string]any)["id"].(string)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/messaging/collab/conversations/"+groupID+"/messages", tok,
		`{"client_id":"c-1","text":"@codex implement the feature, then @verifier run the tests"}`); code != http.StatusOK {
		t.Fatalf("send: %d %v", code, out)
	}
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("codex was never reached over A2A")
	}
	_, detail := call(t, mux, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, "")
	run, _ := detail["active_run"].(map[string]any)
	if run == nil {
		t.Fatalf("no active run: %v", detail)
	}
	epoch := detail["group"].(map[string]any)["epoch"].(float64)
	if code, out := call(t, mux, http.MethodPost, "/api/v1/collab/groups/"+groupID+"/runs/"+run["id"].(string)+"/pause", tok, `{"reason":"hold on"}`); code != http.StatusOK {
		t.Fatalf("pause: %d %v", code, out)
	}
	h.collab.executor.Wait()

	mu.Lock()
	gotCancel := cancelled
	mu.Unlock()
	if !gotCancel {
		t.Fatal("pausing did not cancel codex's A2A task")
	}
	_, after := call(t, mux, http.MethodGet, "/api/v1/collab/groups/"+groupID, tok, "")
	if got := after["group"].(map[string]any)["epoch"].(float64); got != epoch+1 {
		t.Fatalf("epoch %v → %v, want +1", epoch, got)
	}
	found := false
	for _, raw := range after["messages"].([]any) {
		m := raw.(map[string]any)
		if m["sender_id"] == "codex" {
			if m["returned_after_takeover"] != true || !strings.Contains(m["text"].(string), "late Codex patch") {
				t.Fatalf("codex's late answer = %v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("codex's late answer was dropped: %v", after["messages"])
	}
	if _, ok := after["budget"].(map[string]any); !ok {
		t.Fatalf("detail has no budget: %v", after)
	}
}

func TestA2ATurnAnswerAndTranscriptReply(t *testing.T) {
	var task a2aTaskView
	_ = json.Unmarshal([]byte(`{"task_id":"t","state":"working","events":[{"kind":"message","text":"hi"}]}`), &task)
	if r, done, err := a2aTurnAnswer(task); r != "" || done || err != nil {
		t.Fatalf("working = %q %v %v", r, done, err)
	}
	_ = json.Unmarshal([]byte(`{"task_id":"t","state":"failed","events":[{"kind":"message","text":"hi"},{"kind":"status","text":"disk full"}]}`), &task)
	if _, _, err := a2aTurnAnswer(task); err == nil || err.Error() != "disk full" {
		t.Fatalf("failed = %v", err)
	}
	tr := "Conversation\n\nUser: earlier\n\nMessage from Persona: you hold turn turn_000004 in group\n\nAgent: first part\n\n→ Bash ls\nAgent: ignored tool line\n\nAgent: second part\n\n"
	if got := agentReplyAfter(tr, "turn_000004"); got != "first part\n\nsecond part" {
		t.Fatalf("reply = %q", got)
	}
	if got := agentReplyAfter(tr, "turn_000009"); got != "" {
		t.Fatalf("reply for an unknown turn = %q", got)
	}
}
