package hub

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The owner's message to the main conversation while its runtime compacts (node: runtimeCompactingRefusal) goes
// through the real manager's assistant.send_params and assistant.keep_undelivered: the hub answers 202 delivered
// "later" with the kept message, never a plain 409 compacting refusal.
func TestSendDuringCompactionIsKeptByTheRealManager(t *testing.T) {
	h, n := quietRelayHub(t)
	n.mu.Lock()
	n.sendErr = func(map[string]any) error {
		return &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "对话仍在压缩中。", Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	n.mu.Unlock()
	const id = "00000000-0000-4000-8000-0000000000bb"
	w := postUserMessage(h, n.m, "main-0001", `{"text":"hello","client_msg_id":"`+id+`"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("answer: %d %s, want 202 delivered:later with the kept message", w.Code, w.Body)
	}
}
