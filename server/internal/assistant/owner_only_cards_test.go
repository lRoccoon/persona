//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

// auditFleetMem is fleetMem with the extensions' audit log.
type auditFleetMem struct {
	*fleetMem
	mu   sync.Mutex
	rows []auditRow
}
type auditRow struct {
	extension, action, actor string
	detail                   ownerOnlyAuditDetail
}

func (a *auditFleetMem) AddExtensionAudit(_ context.Context, id, action, actor string, detail json.RawMessage) error {
	var d ownerOnlyAuditDetail
	_ = json.Unmarshal(detail, &d)
	a.mu.Lock()
	a.rows = append(a.rows, auditRow{extension: id, action: action, actor: actor, detail: d})
	a.mu.Unlock()
	return nil
}
func (a *auditFleetMem) audits() []auditRow {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]auditRow(nil), a.rows...)
}
func withExtensionAudit(ft *fleetTest) *auditFleetMem {
	st := &auditFleetMem{fleetMem: ft.st}
	ft.s.setStore(func() Store { return st })
	return st
}
func postResolve(ft *fleetTest, id, body string, ext bool) *httptest.ResponseRecorder {
	if ext {
		return postResolveAs(ft, id, body, roleExtension)
	}
	return postResolveAs(ft, id, body, "")
}

// postResolveAs posts body as card id's answer from a caller of role ("" for a device; an extension's names itself).
func postResolveAs(ft *fleetTest, id, body, role string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+id+"/resolve", strings.NewReader(body))
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	if role == roleExtension {
		req.Header.Set(ExtensionHeader, "example-ext")
	}
	w := httptest.NewRecorder()
	ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, req)
	return w
}

func TestScopedResolveOfOwnerOnlyQuestions(t *testing.T) {
	now, no := time.Now().UTC(), false
	for _, tc := range []struct {
		name, settle string
		edit         func(*proto.Interaction)
	}{
		{"money question (the /choose shape)", `{"answers":{"Renew the plan?":"Yes"}}`, func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionMoney }},
		{"in-person question", `{"answers":{"Renew the plan?":"Yes"}}`, func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionInPerson }},
		{"question its asker cannot undo", `{"answers":{"Renew the plan?":"Yes"}}`, func(ix *proto.Interaction) { ix.DecisionClass, ix.Reversible = proto.DecisionDirection, &no }},
		{"form question", `{"answers":{"Renew the plan?":"Yes"},"values":{"card":"4242"}}`, func(ix *proto.Interaction) { ix.Fields = []proto.Field{{Key: "card", Label: "Card number"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTest(t)
			audit, answered := withExtensionAudit(ft), make(chan proto.Resolution, 1)
			ix := proto.Interaction{ID: "ix_scoped", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxQuestion,
				Questions: []proto.Question{{Question: "Renew the plan?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
				CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
			tc.edit(&ix)
			go func() { r, _ := ft.s.waitInteraction(context.Background(), ix); answered <- r }()
			ft.waitPending(1)
			w := postResolveAs(ft, ix.ID, tc.settle, roleScoped)
			var body struct{ Code, Reason string }
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != http.StatusForbidden || body.Code != proto.CodeOwnerOnlyCard {
				t.Fatalf("scoped settle: %d %s", w.Code, w.Body)
			}
			if _, pending := ft.s.pendingIx(ix.ID); !pending || len(audit.audits()) != 0 {
				t.Fatalf("refused answer ended card or audited scoped credential: %+v", audit.audits())
			}
			if w := postResolveAs(ft, ix.ID, `{"dismiss":true}`, roleScoped); w.Code != http.StatusOK {
				t.Fatalf("scoped dismiss: %d %s", w.Code, w.Body)
			}
			if r := recvWithin(t, answered, 5*time.Second, "the dismiss did not reach the waiter"); r.UserAllowed() || len(r.Answers) > 0 {
				t.Fatalf("the dismiss arrived as %+v", r)
			}
		})
	}
}

// An outward send is allowed one at a time: an "Always" for it is refused as not permitted, not as a failed call, and the
// card stays.
func TestAlwaysForAnOutwardSendIsForbidden(t *testing.T) {
	ft := newFleetTest(t)
	pendCard(ft.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_send", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "collab_send"}})
	if w := postResolveAs(ft, "ix_send", `{"allow":true,"always":true}`, ""); w.Code != http.StatusForbidden || !ft.s.fleet.cards.Has("ix_send") {
		t.Fatalf("answered %d %s, pending %v: want 403 and the card kept", w.Code, w.Body, ft.s.fleet.cards.Has("ix_send"))
	}
}

func TestExtensionAlwaysMakesNoStandingGrant(t *testing.T) {
	ft := newFleetTest(t)
	s, ordinary, ownerOnly := ft.s, alwaysIx("ix_ls", "conv", "tool:Bash"), alwaysIx("ix_rm", "conv", "tool:Bash")
	ordinary.Summary, ownerOnly.Summary = "ls", "delete the old branch"
	if card := ownerOnlyCardOf(ownerOnly); card != ownerOnlyApproval() {
		t.Fatalf("fixture is not owner-only: %+v", card)
	}
	heard := map[string]chan proto.Resolution{ordinary.ID: make(chan proto.Resolution, 1), ownerOnly.ID: make(chan proto.Resolution, 1)}
	for _, ix := range []proto.Interaction{ownerOnly, ordinary} {
		go func() { r, _ := s.nodeInteraction(context.Background(), ix); heard[ix.ID] <- r }()
		ft.waitPending(map[string]int{ownerOnly.ID: 1, ordinary.ID: 2}[ix.ID])
	}
	if w := postResolve(ft, ordinary.ID, `{"allow":true,"always":true}`, true); w.Code != http.StatusOK {
		t.Fatalf("extension allow always: %d %s", w.Code, w.Body)
	}
	if r := recvWithin(t, heard[ordinary.ID], 5*time.Second, "the ordinary card was not answered"); !r.UserAllowed() || r.Always {
		t.Fatalf("the ordinary card's hook heard %+v, want a one-time allow", r)
	}
	if p := ft.waitPending(1); p[0].ID != ownerOnly.ID {
		t.Fatalf("pending %+v", p)
	}
	select {
	case r := <-heard[ownerOnly.ID]:
		t.Fatalf("the owner-only card was answered without the owner: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	if _, ok := s.alwaysAllowed(context.Background(), alwaysIx("ix_later", "conv", "tool:Bash")); ok {
		t.Fatal("an extension's Always was kept as a standing grant")
	}
}

func TestOpenForAnswerSkipsTakenCards(t *testing.T) {
	ft, now := newFleetTest(t), time.Now().UTC()
	ix := proto.Interaction{ID: "ix_money", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxQuestion,
		DecisionClass: proto.DecisionMoney, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Questions: []proto.Question{{Question: "Renew the plan?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
	go func() { _, _ = ft.s.waitInteraction(context.Background(), ix) }()
	ft.waitPending(1)
	if _, open := ft.s.fleet.cards.ForAnswer(ix.ID); !open {
		t.Fatal("a waiting card is not open for an answer")
	}
	if _, open := ft.s.fleet.cards.ForAnswer("ix_unknown"); open {
		t.Fatal("an unknown card is open for an answer")
	}
	yes := proto.Resolution{Answers: map[string]string{"Renew the plan?": "Yes"}}

	card := claimAnswer(t, ft.s, ix.ID, yes, true)
	if _, open := ft.s.fleet.cards.ForAnswer(ix.ID); open {
		t.Fatal("being recorded: still open for an answer")
	}
	ft.s.fleet.cards.Saved(card, errors.New("not recorded"))
	if _, open := ft.s.fleet.cards.ForAnswer(ix.ID); !open {
		t.Fatal("a card whose answer could not be recorded is not open again")
	}

	claimAnswer(t, ft.s, ix.ID, yes, false)
	if _, open := ft.s.fleet.cards.ForAnswer(ix.ID); open {
		t.Fatal("claimed: still open for an answer")
	}
	if w := postResolve(ft, ix.ID, `{"answers":{"Renew the plan?":"Yes"}}`, true); w.Code == http.StatusForbidden {
		t.Fatalf("an answer to a claimed card was refused as owner-only: %s", w.Body)
	}

	queued := ix // a Codex question, whose answer waits until Codex takes it
	queued.ID, queued.Agent, queued.CanQueueAnswer = "ix_money_queued", "codex", true
	ft.s.fleet.cards.Register(cardbook.NewNodeDraft(queued, ft.s.answerNodeCard), nil)
	if _, open := ft.s.fleet.cards.ForAnswer(queued.ID); !open {
		t.Fatal("a listed question is not open for an answer")
	}
	got := ft.s.fleet.cards.Answer(devicewire.WithOwnerAnswer(context.Background()), queued.ID, yes, cardbook.NewAnswerer("", cardbooktest.Any), cardSessions{ft.s}, nativeCardStore{ft.s})
	if got.Outcome() != cardbook.AnswerQueued || !got.Deliver() {
		t.Fatalf("the answer was not queued: %v, %v", got.Outcome(), got.Err())
	}
	if _, open := ft.s.fleet.cards.ForAnswer(queued.ID); open {
		t.Fatal("queued: still open for an answer")
	}
}

func TestExtensionResolveOfOwnerOnlyCards(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, settle, decline, reason string
		ix                            proto.Interaction
	}{
		{"form", `{"allow":true,"values":{"user":"me"}}`, `{"allow":false}`, "form_or_secret", proto.Interaction{ID: "ix_form", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "persona_settings", Summary: "Connect mail", Fields: []proto.Field{{Key: "user", Label: "User"}}}},
		{"owner action proposal", `{"allow":true}`, `{"allow":false}`, "owner_action", proto.Interaction{ID: "ix_owner", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Run", OwnerProposal: true, ApprovalBatchID: "batch1"}},
		{"extension page confirmation", `{"allow":true}`, `{"dismiss":true}`, "extension_page", proto.Interaction{ID: "ix_page", SessionID: "page1", Kind: proto.IxPermission, ToolName: extmgr.UIConfirmTool, Summary: "Archive all?", DecisionClass: proto.DecisionInPerson}},
		{"money question (the /choose shape)", `{"answers":{"Renew the plan?":"Yes"}}`, `{"dismiss":true}`, "decision_class", proto.Interaction{ID: "ix_money", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxQuestion, DecisionClass: proto.DecisionMoney, Questions: []proto.Question{{Question: "Renew the plan?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}},
		{"irreversible permission", `{"allow":true}`, `{"allow":false,"message":"not now"}`, "decision_class", proto.Interaction{ID: "ix_irrev", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "archive_agent", Summary: "Archive", DecisionClass: proto.DecisionIrreversible}},
		{"permission that sends as the owner", `{"allow":true}`, `{"allow":false}`, "owner_approval", proto.Interaction{ID: "ix_send", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "gmail_send", Summary: "Send the reply"}},
		{"plan that deletes", `{"approve":true}`, `{"approve":false,"feedback":"keep them"}`, "owner_approval", proto.Interaction{ID: "ix_plan", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: "Delete the old records"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft, ix, answered := newFleetTest(t), tc.ix, make(chan proto.Resolution, 1)
			audit := withExtensionAudit(ft)
			ix.CreatedAt, ix.ExpiresAt = now, now.Add(time.Hour)
			go func() { r, _ := ft.s.waitInteraction(context.Background(), ix); answered <- r }()
			ft.waitPending(1)
			w := postResolve(ft, ix.ID, tc.settle, true)
			var body struct{ Code, Reason, Error string }
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != http.StatusForbidden || body.Code != proto.CodeOwnerOnlyCard || body.Reason != tc.reason || body.Error == "" {
				t.Fatalf("extension settle: %d %s", w.Code, w.Body)
			}
			if _, pending := ft.s.pendingIx(ix.ID); !pending || len(answered) != 0 {
				t.Fatalf("refused answer ended card or reached waiter (pending=%v answered=%d)", pending, len(answered))
			}
			if rows := audit.audits(); len(rows) != 1 || rows[0].extension != "example-ext" || rows[0].action != ownerOnlyCardAudit ||
				rows[0].actor != "extension:example-ext" || rows[0].detail.InteractionID != ix.ID || rows[0].detail.Reason != tc.reason || rows[0].detail.Route != "resolve" {
				t.Fatalf("audit: %+v", rows)
			}
			if w := postResolve(ft, ix.ID, tc.decline, true); w.Code != http.StatusOK {
				t.Fatalf("extension decline: %d %s", w.Code, w.Body)
			}
			if r := recvWithin(t, answered, 5*time.Second, "the decline did not reach the waiter"); r.UserAllowed() || len(r.Answers) > 0 {
				t.Fatalf("the decline arrived as %+v", r)
			}
			waitUntil(t, func() bool {
				ft.st.fmu.Lock()
				defer ft.st.fmu.Unlock()
				return ft.st.endedBy[ix.ID] == db.EndedByExtension
			})
		})
	}
}

func TestOwnerOnlyCardsDeviceAndOrdinaryAnswersUnchanged(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, body string
		ix         proto.Interaction
		ext        bool
	}{
		{"device allows an irreversible permission", `{"allow":true}`, proto.Interaction{ID: "ix_irrev", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "archive_agent", Summary: "Archive", DecisionClass: proto.DecisionIrreversible}, false},
		{"device answers a money question", `{"answers":{"Renew the plan?":"Yes"}}`, proto.Interaction{ID: "ix_money", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxQuestion, DecisionClass: proto.DecisionMoney, Questions: []proto.Question{{Question: "Renew the plan?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}, false},
		{"device fills a form", `{"allow":true,"values":{"user":"me"}}`, proto.Interaction{ID: "ix_form", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, ToolName: "persona_settings", Summary: "Connect mail", Fields: []proto.Field{{Key: "user", Label: "User"}}}, false},
		{"extension allows an ordinary permission", `{"allow":true}`, proto.Interaction{ID: "ix_bash", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", Summary: "Run the tests"}, true},
		{"extension answers an ordinary question", `{"answers":{"Which branch?":"main"}}`, proto.Interaction{ID: "ix_q", MachineID: "mac", SessionID: "s1", Cwd: "/code/app", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}}}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTest(t)
			audit, ix, answered := withExtensionAudit(ft), tc.ix, make(chan proto.Resolution, 1)
			ix.CreatedAt, ix.ExpiresAt = now, now.Add(time.Hour)
			go func() { r, _ := ft.s.waitInteraction(context.Background(), ix); answered <- r }()
			ft.waitPending(1)
			if w := postResolve(ft, ix.ID, tc.body, tc.ext); w.Code != http.StatusOK {
				t.Fatalf("answer: %d %s", w.Code, w.Body)
			}
			if r := recvWithin(t, answered, 5*time.Second, "the answer did not reach the waiter"); (!r.UserAllowed() && len(r.Answers) == 0) || len(audit.audits()) != 0 {
				t.Fatalf("answer=%+v audits=%+v", r, audit.audits())
			}
		})
	}
}

func TestExtensionReanswerOfOwnerOnlyCard(t *testing.T) {
	df := newDelegateFleet(t, func(DelegateParams) (DelegateResult, error) { return DelegateResult{}, nil })
	audit, ix := withExtensionAudit(df.fleetTest), delegateQuestion("ix_money_re")
	ix.Cwd, ix.DecisionClass = "/code/app", proto.DecisionMoney
	res := &proto.Resolution{Answers: map[string]string{"用哪个分支？": "feat/x"}, AnsweredBy: proto.AnsweredByAssistant}
	df.st.fmu.Lock()
	df.st.recs = append(df.st.recs, db.InteractionRecord{Interaction: ix, Status: "resolved", Resolution: res})
	df.st.status[ix.ID], df.st.res[ix.ID] = "resolved", res
	df.st.fmu.Unlock()
	post := func(ext bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/reanswer", strings.NewReader(`{"answers":{"用哪个分支？":"main"}}`))
		if ext {
			req.Header.Set(RoleHeader, roleExtension)
			req.Header.Set(ExtensionHeader, "example-ext")
		}
		w := httptest.NewRecorder()
		df.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, req)
		return w
	}
	w := post(true)
	var body struct{ Code, Reason string }
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusForbidden || body.Code != proto.CodeOwnerOnlyCard || body.Reason != "decision_class" || len(df.f.sentToAgents()) != 0 {
		t.Fatalf("extension reanswer: %d %s sent=%q", w.Code, w.Body, df.f.sentToAgents())
	}
	if rows := audit.audits(); len(rows) != 1 || rows[0].detail.Route != "reanswer" || rows[0].detail.Reason != "decision_class" {
		t.Fatalf("audit: %+v", rows)
	}
	if w := post(false); w.Code != http.StatusOK || len(df.f.sentToAgents()) != 1 {
		t.Fatalf("device reanswer: %d %s sent=%q", w.Code, w.Body, df.f.sentToAgents())
	}
}
