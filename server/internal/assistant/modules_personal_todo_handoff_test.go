package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func personalTodoHandoffStore(t *testing.T) *repositorystore.Store {
	t.Helper()
	if !personalModuleCompiled() {
		t.Skip("personal-todos is excluded from this build")
	}
	st := repositorystore.New(todoTestDB(t))
	setPersonalModule(t, st, true, ModuleSwitch{Enabled: []string{personalModuleID}})
	return st
}

func TestPersonalTodoHandoffOffers(t *testing.T) {
	e := personalTodoEnv(t, personalTodoHandoffStore(t))
	d := newFleetDevs()
	d.add("server", "Studio")
	e.s.devs = d
	m, _ := e.s.fleetMachine("server")
	now := time.Now().UTC()
	rows := []proto.Session{
		{SessionID: "live-agent", Title: "Compare options", Status: proto.StatusWorking, UpdatedAt: now},
		{SessionID: "offline-agent", Status: proto.StatusOffline, UpdatedAt: now},
	}
	for i, id := range []string{"main", "supervisor", "planning", "research", "design", "notes"} {
		rows = append(rows, proto.Session{SessionID: id, Title: id, Cwd: m.AssistantCwd(),
			Status: proto.StatusIdle, UpdatedAt: now.Add(-time.Duration(i) * time.Minute)})
	}
	d.setSessions("server", rows)
	setSettings(t, e.s, func(cfg *Settings) {
		cfg.Main, cfg.MainMachineID, cfg.BackgroundSupervisor = "main", "server", "supervisor"
	})
	path := personalItems + "/" + e.create("Try the options").ID + "/handoff"
	asks := map[string]bool{}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, all := range []bool{false, true} {
			url, count, more := path, 3, 1
			if all {
				url, count, more = path+"?handoff_conversations=all", 4, 0
			}
			r := httptest.NewRequest(http.MethodGet, url, nil)
			r.Header.Set("Accept-Language", lang)
			w := httptest.NewRecorder()
			e.s.ServeHTTP(w, r)
			var out modapi.PersonalTodoHandoffOffers
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil ||
				out.Main == nil || *out.Main != (SessionRef{MachineID: "server", SessionID: "main"}) ||
				len(out.Targets) != 1 || out.Targets[0].SessionID != "live-agent" ||
				len(out.Presets) != 2 || out.Presets[0].Title == "" || out.Presets[1].Ask == "" ||
				len(out.Conversations) != count || out.MoreConversations == nil || *out.MoreConversations != more {
				t.Fatalf("offers for %s: %d %s", lang, w.Code, w.Body)
			}
			for i, conversation := range out.Conversations {
				if string(conversation.SessionID) != []string{"planning", "research", "design", "notes"}[i] {
					t.Fatalf("conversation %d: %+v", i, conversation)
				}
			}
			asks[out.Presets[0].Ask] = true
		}
	}
	if len(asks) != 3 {
		t.Fatalf("missing localized presets: %v", asks)
	}
}

func TestPersonalTodoHandoffDeliveryAndRecords(t *testing.T) {
	st := personalTodoHandoffStore(t)
	e := personalTodoEnv(t, st)
	setSettings(t, e.s, func(cfg *Settings) { cfg.Main, cfg.MainMachineID = "main-one", "server" })
	item := personalRequest[personalItemResponse](t, e, "POST", personalItems, `{
		"title":"Order a parcel","section":"Errands","due_date":"2026-12-16","notes":"Bring the receipt",
		"checklist":[{"id":"find","title":"Find the shop"},{"id":"pay","title":"Pay","done":true}]
	}`, 201).Item
	url := personalItems + "/" + string(item.ID)
	post := func(body string) modapi.PersonalTodoHandoffResult {
		t.Helper()
		return personalRequest[modapi.PersonalTodoHandoffResult](t, e, "POST", url+"/handoff", body, 200)
	}
	main := SessionRef{MachineID: "server", SessionID: "main-one"}
	first := post(`{"text":"Compare pickup options","client_id":"pickup-once"}`)
	if first.Reused || first.Session != main || len(first.Item.Handoffs) != 1 || first.Item.Handoffs[0].Kind != modapi.PersonalTodoHandoffMain {
		t.Fatalf("first send: %+v", first)
	}
	if dup := post(`{"text":"A different draft","client_id":"pickup-once"}`); !dup.Reused || dup.Session != main || len(dup.Item.Handoffs) != 1 {
		t.Fatalf("same client ID: %+v", dup)
	}
	sent := sendOnces(e.f)
	if len(sent) != 1 || sent[0]["session_id"] != main.SessionID || sent[0]["client_msg_id"] == "" {
		t.Fatalf("sent to Main: %+v", sent)
	}
	message, _ := sent[0]["text"].(string)
	for _, want := range []string{`"personal_todo_id": "` + string(item.ID) + `"`, `"title": "Order a parcel"`,
		`"section": "Errands"`, `"due_date": "2026-12-16"`, `"notes": "Bring the receipt"`,
		`"open_checklist":`, `"completed_checklist":`, "Find the shop", "Pay", "</persona-context>\nCompare pickup options"} {
		if !strings.Contains(message, want) {
			t.Errorf("message missing %q: %s", want, message)
		}
	}

	const derived = `{"text":"  Find the nearest pickup point  "}`
	if post(derived).Reused || !post(`{"text":"Find the nearest pickup point"}`).Reused || len(sendOnces(e.f)) != 2 {
		t.Fatal("the derived client ID did not deduplicate")
	}
	// Record an Agent and a conversation, including a target that may not have appeared in discovery yet.
	const agent = `{"session":{"machine_id":"studio","session_id":"agent-new"},"kind":"agent","title":"Compare shops"}`
	a := post(agent)
	if a.Reused || a.Session.SessionID != "agent-new" || len(a.Item.Handoffs) != 3 ||
		a.Item.Handoffs[2].Kind != modapi.PersonalTodoHandoffAgent || a.Item.Handoffs[2].Title != "Compare shops" || a.Item.Handoffs[2].At.IsZero() {
		t.Fatalf("recorded Agent: %+v", a)
	}
	if dup := post(agent); !dup.Reused || dup.Session != a.Session || len(dup.Item.Handoffs) != 3 {
		t.Fatalf("derived Agent replay: %+v", dup)
	}
	for i := 1; i <= ledger.HandoffsMax; i++ {
		body := fmt.Sprintf(`{"session":{"machine_id":"server","session_id":"conv-%d"},"kind":"conversation","title":"New conversation","client_id":"record-%d"}`, i, i)
		if result := post(body); result.Reused {
			t.Fatalf("new conversation record %d reused: %+v", i, result)
		}
	}
	if calls := sendOnces(e.f); len(calls) != 2 {
		t.Fatalf("record-only POST also sent a message: %+v", calls)
	}
	e.f.mu.Lock()
	starts := len(e.f.sends)
	e.f.mu.Unlock()
	if starts != 0 {
		t.Fatal("record-only POST opened a conversation")
	}
	if got := e.get(string(item.ID)); got.DoneAt != nil || len(got.Agents) != 0 {
		t.Fatalf("hand-off changed the legacy row: %+v", got)
	}

	e = personalTodoEnv(t, st)
	setSettings(t, e.s, func(cfg *Settings) { cfg.Main, cfg.MainMachineID = "main-two", "server" })
	retry := post(`{"text":"Compare pickup options","client_id":"pickup-once"}`)
	if !retry.Reused || retry.Session != main || len(retry.Item.Handoffs) != ledger.HandoffsMax ||
		retry.Item.Handoffs[0].SessionID != "conv-1" || retry.Item.Handoffs[ledger.HandoffsMax-1].SessionID != "conv-5" ||
		retry.Item.Section != "Errands" || len(retry.Item.Checklist) != 2 || !retry.Item.DoneAt.IsZero() || len(retry.Item.LinkedTasks) != 0 {
		t.Fatalf("replayed first hand-off after expiry from the history and a main rotation: %+v", retry)
	}
	if retryAgent := post(agent); !retryAgent.Reused || retryAgent.Session != a.Session || !slices.Equal(retryAgent.Item.Handoffs, retry.Item.Handoffs) {
		t.Fatalf("replay of the evicted Agent receipt: %+v", retryAgent)
	}
	if len(sendOnces(e.f)) != 0 {
		t.Fatal("replay sent to the new Main")
	}
}

func TestPersonalTodoHandoffStartsMainOnce(t *testing.T) {
	e := personalTodoEnv(t, personalTodoHandoffStore(t))
	path := personalItems + "/" + e.create("Check the delivery").ID + "/handoff"
	offers := personalRequest[modapi.PersonalTodoHandoffOffers](t, e, "GET", path, "", 200)
	if offers.Main != nil {
		t.Fatalf("no main was configured: %+v", offers)
	}

	var replies [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range replies {
		wg.Go(func() { replies[i] = e.do("POST", path, `{"text":"Check the delivery","client_id":"delivery-once"}`) })
	}
	wg.Wait()
	var first, second modapi.PersonalTodoHandoffResult
	for i, result := range []*modapi.PersonalTodoHandoffResult{&first, &second} {
		if replies[i].Code != 200 || json.Unmarshal(replies[i].Body.Bytes(), result) != nil {
			t.Fatalf("reply %d: %d %s", i, replies[i].Code, replies[i].Body)
		}
	}
	if first.Session.SessionID == "" || first.Session != second.Session || first.Reused == second.Reused ||
		len(first.Item.Handoffs) != 1 || len(second.Item.Handoffs) != 1 {
		t.Fatalf("concurrent hand-offs: %+v and %+v", first, second)
	}
	if sends := sendOnces(e.f); len(sends) != 1 || sends[0]["session_id"] != first.Session.SessionID {
		t.Fatalf("the new Main did not get one message: %+v", sends)
	}
	e.f.mu.Lock()
	starts := slices.Clone(e.f.sends)
	e.f.mu.Unlock()
	if len(starts) != 1 || starts[0]["is_main"] != true || starts[0]["text"] != "" {
		t.Fatalf("cold Main did not open once before delivery: %+v", starts)
	}
	if e.s.settings(t.Context()).Main != first.Session.SessionID {
		t.Fatal("the new conversation was not saved as Main")
	}
}

type personalHandoffReceiptFailure struct{}

func (personalHandoffReceiptFailure) RecordPersonalTodoHandoff(context.Context, string, string, time.Time, int) (bool, error) {
	return false, errors.New("receipt write failed")
}

func TestPersonalTodoHandoffRetryKeepsItsDestination(t *testing.T) {
	st := personalTodoHandoffStore(t)
	first := personalTodoEnv(t, overrideRepos(st, personalHandoffReceiptFailure{}))
	setSettings(t, first.s, func(cfg *Settings) { cfg.Main, cfg.MainMachineID = "old-main", "server" })
	id := first.create("A legacy item without details").ID
	path := personalItems + "/" + id + "/handoff"
	const body = `{"text":"Make a plan","client_id":"once"}`
	if w := first.do("POST", path, body); w.Code != 500 {
		t.Fatalf("expected receipt write failure: %d %s", w.Code, w.Body)
	}
	sends := sendOnces(first.f)
	if len(sends) != 1 || sends[0]["session_id"] != "old-main" {
		t.Fatalf("initial send: %+v", sends)
	}

	retry := personalTodoEnv(t, st)
	setSettings(t, retry.s, func(cfg *Settings) { cfg.Main, cfg.MainMachineID = "new-main", "server" })
	out := personalRequest[modapi.PersonalTodoHandoffResult](t, retry, "POST", path, body, 200)
	if !out.Reused || out.Session.SessionID != "old-main" || len(out.Item.Handoffs) != 1 || out.Item.ID != modapi.PersonalTodoID(id) {
		t.Fatalf("recovered hand-off: %+v", out)
	}
	resent := sendOnces(retry.f)
	if len(resent) != 1 || resent[0]["session_id"] != "old-main" || resent[0]["client_msg_id"] != sends[0]["client_msg_id"] {
		t.Fatalf("recovery changed the send_once key or route: %+v then %+v", sends, resent)
	}
}

func TestPersonalTodoHandoffRejectsInvalidInput(t *testing.T) {
	if !personalModuleCompiled() {
		t.Skip("personal-todos is excluded from this build")
	}
	st := &memStore{}
	setPersonalModule(t, st, true, ModuleSwitch{Enabled: []string{personalModuleID}})
	e := personalTodoEnv(t, st)
	path := personalItems + "/" + e.create("Keep this note").ID + "/handoff"
	for _, body := range []string{
		`{}`, `{"text":" "}`,
		`{"session":{"machine_id":"server"},"kind":"conversation"}`,
		`{"session":{"machine_id":"server","session_id":"chat"},"kind":"main"}`,
		`{"session":{"machine_id":"server","session_id":"chat"},"kind":"conversation","text":"Send it twice"}`,
	} {
		if w := e.do("POST", path, body); w.Code != 400 {
			t.Errorf("invalid %s: %d %s", body, w.Code, w.Body)
		}
	}
}
