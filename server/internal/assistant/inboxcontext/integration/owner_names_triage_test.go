package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// A group message that names somebody and says "it's you" reaches the triage and the grouping model with the names that
// are the owner's: none while nothing is configured, then the aliases the owner saved, without a restart.
func TestInboxModelsAreToldWhichNamesAreTheOwners(t *testing.T) {
	var mu sync.Mutex
	var systems []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			System string `json:"system"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		systems = append(systems, in.System)
		mu.Unlock()
		_ = json.NewEncoder(rw).Encode(map[string]any{"content": []map[string]any{{"type": "text",
			"text": `{"tier":"fyi","summary":"an example","reason":"an example"}`}}})
	}))
	t.Cleanup(srv.Close) // before newAdmission's, so the service stops first
	a := newAdmission(t, "", w.InboxConfig{})
	key := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(key, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.hub.mu.Lock()
	a.hub.hello.Owner = ""
	a.hub.hello.Models = w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "synthetic-model"}}
	a.hub.mu.Unlock()

	// asked are the system prompts of the two calls that grade: one item's, and one batch's of a chat.
	asked := func(round string) (triage, group string) {
		t.Helper()
		mu.Lock()
		systems = nil
		mu.Unlock()
		const text = "Bob: Casey, the ticket says it was closed by you. Please confirm."
		thing := func(thread string) connector.InboxThing {
			return connector.InboxThing{Thread: thread + round, Kind: "group", Title: "Example group", Sender: "Bob", Preview: text,
				Context: text, At: time.Now().Add(-time.Minute), Last: round}
		}
		batch := thing("batch")
		batch.Group = &connector.ThingGroup{Batch: "batch" + round, New: []string{"m1"}}
		batch.Context = "10:05 " + text + " (m1)"
		if err := a.svc.InboxCollected(t.Context(), w.InboxRound{Round: "poll", Sources: []w.InboxSource{
			{ID: admissionSource, Name: "Example", Extension: true, Things: []connector.InboxThing{thing("single")}},
			{ID: "example-chat", Name: "Example Chat", Extension: true, Group: true, Things: []connector.InboxThing{batch}},
		}}); err != nil {
			t.Fatal(err)
		}
		assistant.WaitInbox(a.svc)
		mu.Lock()
		defer mu.Unlock()
		for _, s := range systems {
			switch {
			case strings.Contains(s, "Judge this item:"):
				triage = s
			case strings.Contains(s, "assigning new messages in a conversation to events"):
				group = s
			}
		}
		if triage == "" || group == "" {
			t.Fatalf("round %s: the triage asked %v, the grouping %v, of %d calls", round, triage != "", group != "", len(systems))
		}
		return triage, group
	}

	const unknown, rule = "The user's name is not configured", "is addressed to whoever it names, @s or replies to"
	triage, group := asked("1")
	for _, s := range []string{triage, group} {
		if !strings.Contains(s, unknown) || !strings.Contains(s, rule) || strings.Contains(s, "addressed as") {
			t.Errorf("no name configured:\n%s", s)
		}
	}
	a.call(http.MethodPut, "/api/v1/assistant", `{"owner_aliases":["Alex","alex@example.com"]}`, nil)
	triage, group = asked("2")
	for _, s := range []string{triage, group} {
		if !strings.Contains(s, "The user's own names are only: Alex (") || !strings.Contains(s, rule) || strings.Contains(s, unknown) ||
			strings.Contains(s, "alex@example.com") {
			t.Errorf("an alias saved:\n%s", s)
		}
	}
}
