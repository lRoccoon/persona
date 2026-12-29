package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// An item that moves between the last look at it and the taking of a suggestion is looked at again. The suggestion goes on
// only while everything it was judged by is as it was: an instruction the user gave meanwhile was not.
func TestSuggestionOfAnItemThatMovedIsNotTakenOnOldGrounds(t *testing.T) {
	policy := func(revision string) *w.InboxReplyPolicyConfig {
		return &w.InboxReplyPolicyConfig{Enabled: true, Revision: revision, Sources: []string{"chatconn"}, UnknownMode: "owner_only",
			Routes: map[string]string{
				"personal_transaction": "owner_only", "security_compliance": "owner_only", "approval_permission": "owner_only",
				"decision_delegation": "owner_only", "technical_qa": "bot", "research": "bot", "alert_triage": "bot", "ppe_deploy": "bot",
				"mr_precheck": "bot", "no_reply": "no_reply", "ordinary_coordination": "owner_draft", "logistical_followup": "owner_draft",
				"acknowledgement": "owner_draft", "other_owner_reply": "owner_draft", "unknown": "owner_only",
			}}
	}
	folder := func(t *testing.T, f *movedFixture) { f.user(t, http.MethodPut, "/folder", `{"folder":"work"}`) }
	for name, tc := range map[string]struct {
		move func(*testing.T, *movedFixture)
		kept bool
	}{
		"an instruction of the user's": {func(t *testing.T, f *movedFixture) {
			f.user(t, http.MethodPost, "/suggestion", `{"version":1,"action":"instruct","text":"Say no instead"}`)
		}, false},
		"another reply policy": {func(t *testing.T, f *movedFixture) {
			f.hub.mu.Lock()
			f.hub.cfg.ReplyPolicy = policy("test-v2")
			f.hub.mu.Unlock()
			folder(t, f)
		}, false},
		"only its folder": {folder, true},
	} {
		t.Run(name, func(t *testing.T) {
			it := sampleAgentInboxItem(time.Now().UTC().Truncate(time.Minute))
			svc, _, st, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{ReplyPolicy: policy("test-v1")}, `{"category":"ordinary_coordination"}`, it)
			f := &movedFixture{svc: svc, hub: hub, item: it.ID}
			rec := callDraftAgentHTTP(svc, "full", it.ID, `{"instruction":"Answer","launcher":"claude"}`)
			var started struct {
				Session assistant.SessionRef `json:"session"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("draft-agent: %d %s", rec.Code, rec.Body)
			}
			suggest := func(text string) string {
				args, _ := json.Marshal(map[string]string{"item": it.ID, "kind": "reply", "text": text})
				out := svc.Tool(t.Context(), assistant.ToolCall{MachineID: started.Session.MachineID, SessionID: started.Session.SessionID, Name: "inbox_suggest", Arguments: args})
				if !out.IsError {
					return ""
				}
				return out.Content[0].Text
			}
			if refused := suggest("Friday works."); refused != "" {
				t.Fatalf("the first suggestion is refused: %s", refused)
			}
			var moved atomic.Bool
			hub.mu.Lock()
			hub.onHello = func() { // the suggestion's card reads the voice gate after the last look at the item
				if strings.Contains(string(debug.Stack()), "(*suggesting).card") && !moved.Swap(true) {
					tc.move(t, f)
				}
			}
			hub.mu.Unlock()
			refused := suggest("Friday morning works.")
			raw, _, err := st.InboxItem(t.Context(), it.ID)
			if err != nil || !moved.Load() {
				t.Fatalf("moved %v: %v", moved.Load(), err)
			}
			if kept := strings.Contains(string(raw), "Friday morning works."); kept != tc.kept || (refused == "") != tc.kept ||
				!tc.kept && !strings.Contains(refused, "superseded") {
				t.Fatalf("kept %v, want %v; refused with %q", kept, tc.kept, refused)
			}
		})
	}
}

type movedFixture struct {
	svc  *assistant.Service
	hub  *draftAgentTestHub
	item string
}

func (f *movedFixture) user(t *testing.T, method, path, body string) {
	req := httptest.NewRequest(method, "/api/v1/inbox/"+f.item+path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("%s %s = %d: %s", method, path, rec.Code, rec.Body)
	}
}
