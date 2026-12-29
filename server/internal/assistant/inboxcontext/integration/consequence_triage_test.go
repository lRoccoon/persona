package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// A reminder with only a due date, then what missing it costs the owner, on the same matter: handed in by extensions
// without a rule tier, once as an item triage sorts on its own and once as a chat's messages grouping assigns. Both
// models are told the consequence criteria each time, a FYI is asked about again when the cost arrives, and the Inbox
// keeps the grade, with urgent only on Needs you.
//
// The model is a stub that answers by the message's words. This covers what the model is told and what is stored of its
// answer, not how a real model grades.
func TestInboxCarriesTheConsequenceCriteriaAndKeepsTheGrade(t *testing.T) {
	const (
		reminder = "@everyone Please verify your account by Friday."
		cost     = "Your account is still not verified. It is closed tonight and its data is deleted."
	)
	eventID := regexp.MustCompile(`"id":\s*"([^"]+)"`)
	var mu sync.Mutex
	told := map[string]string{} // the system prompt of the round's last call, by "triage" and "group"
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			System   string          `json:"system"`
			Messages json.RawMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked := strings.ReplaceAll(string(in.Messages), `\"`, `"`)
		// urgent on both: on a FYI answer it is the model's mistake.
		grade := `"tier":"fyi","summary":"a reminder","reason":"due date only","urgent":true`
		if strings.Contains(asked, cost) {
			grade = `"tier":"action","summary":"verify the account","reason":"account closes","urgent":true`
		}
		kind, answer := "triage", "{"+grade+"}"
		if strings.Contains(in.System, "assigning new messages in a conversation to events") {
			kind = "group"
			event, message := "new:1", "m1"
			if id := eventID.FindStringSubmatch(asked); id != nil {
				event = id[1]
			}
			if strings.Contains(asked, "(m2)") {
				message = "m2"
			}
			answer = fmt.Sprintf(`{"assign":[{"message":%q,"event":%q}],"events":[{"event":%q,"title":"Account check",%s}]}`, message, event, event, grade)
		}
		mu.Lock()
		told[kind] = in.System
		mu.Unlock()
		_ = json.NewEncoder(rw).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": answer}}})
	}))
	t.Cleanup(srv.Close) // before newAdmission's, so the service stops first
	a := newAdmission(t, "", w.InboxConfig{})
	key := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(key, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.hub.mu.Lock()
	a.hub.hello.Models = w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "synthetic-model"}}
	a.hub.mu.Unlock()

	now := time.Now()
	t.Cleanup(triagepace.SetClock(func() time.Time { return now }))
	round := func(message, text string) {
		t.Helper()
		mu.Lock()
		clear(told)
		mu.Unlock()
		thing := func(thread string) connector.InboxThing {
			return connector.InboxThing{Thread: thread, Kind: "notice", Title: "Account check", Sender: "Example service", Preview: text,
				Context: text, At: time.Now().Add(-time.Minute), Last: message}
		}
		batch := thing("chat")
		batch.Kind, batch.Context = "group", "10:05 Example service: "+text+" ("+message+")"
		batch.Group = &connector.ThingGroup{Batch: "batch-" + message, New: []string{message}}
		if err := a.svc.InboxCollected(t.Context(), w.InboxRound{Round: "poll", Sources: []w.InboxSource{
			{ID: admissionSource, Name: "Example", Extension: true, Things: []connector.InboxThing{thing("notice")}},
			{ID: "example-chat", Name: "Example Chat", Extension: true, Group: true, Things: []connector.InboxThing{batch}},
		}}); err != nil {
			t.Fatal(err)
		}
		assistant.WaitInbox(a.svc)
		mu.Lock()
		defer mu.Unlock()
		for _, kind := range []string{"triage", "group"} {
			for _, want := range []string{"2. The consequence falls on the user:", "a missed deadline that costs them something",
				"a due date alone, even today, is no consequence", "must be stopped at once"} {
				if !strings.Contains(told[kind], want) {
					t.Errorf("%s: the %s model was not told %q; it was told:\n%s", message, kind, want, told[kind])
				}
			}
		}
	}
	keeps := func(when, tier, reason string, urgent bool) {
		t.Helper()
		for _, thread := range []string{"notice", "chat"} {
			it := a.stored(thread)
			if it == nil {
				t.Fatalf("%s: %s did not come in; triage %+v", when, thread, a.status())
			}
			if it.Tier != tier || it.Reason != reason || it.Urgent != urgent {
				t.Errorf("%s: %s has tier %q reason %q urgent %v, want %q %q %v", when, thread, it.Tier, it.Reason, it.Urgent, tier, reason, urgent)
			}
		}
	}

	round("m1", reminder)
	keeps("a due date alone", record.TierFYI, "due date only", false)
	now = now.Add(time.Hour) // past the pause between two sorts of one item
	round("m2", cost)
	keeps("the cost arrived", record.TierAction, "account closes", true)
}
