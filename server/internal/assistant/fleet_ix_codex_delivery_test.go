//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/codexq/codexqtest"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

type codexSkipStore struct{ *fleetOver } // a skip check's store (codexSkipBoot): it also keeps a queued answer
func codexSkipBoot(t *testing.T) func(*codexqtest.Node) codexqtest.SkipFleet {
	st := newFleetMem()
	return func(node *codexqtest.Node) codexqtest.SkipFleet {
		ft, _ := bubbleCardFleet(t)
		fleet := codexqtest.NewSkipFleet(ft.s.fleetHandler(http.NotFoundHandler()), ft.event, ft.s.pendingIx, ft.s.pendingInteractions, st, codexqtest.NewManager(ft.sessions, ft.s.noteAgentArchive, ft.s.NodeDetached, ft.s.pendingDisplayInteractions, ft.toldOf, ft.s.expireLoop, func(ctx context.Context) { ft.s.running.Store(&ctx) }))
		over := &fleetOver{fleetMem: st, finishOccurrence: fleet.Finish, insertInteraction: fleet.Save(st.InsertInteraction)}
		ft.s.setStore(func() Store { return codexSkipStore{over} })
		ft.d.mu.Lock()
		ft.d.machines["mac"].call = node.Call
		ft.d.mu.Unlock()
		fleet.Restore(node, func() { ft.s.restoreStoredInteractions(t.Context(), &restoreMem{st}) })
		return fleet
	}
}
func TestSkipNativeCodexQuestionSurvivesRelisting(t *testing.T) {
	codexqtest.CheckSkipLifecycle(t, codexSkipBoot)
}
func TestQueuedCodexQuestionSkip(t *testing.T)      { codexqtest.CheckQueuedSkip(t, codexSkipBoot) }
func TestCodexQuestionEndsWithSession(t *testing.T) { codexqtest.CheckSessionOver(t, codexSkipBoot) }
func (n *cardNode) sent() []map[string]any {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]map[string]any(nil), n.answers...)
}
func (m codexSkipStore) SaveCodexQuestionIntent(_ context.Context, ix proto.Interaction, intent *db.CodexQuestionIntent) error {
	return codexqtest.SaveIntent(&m.fmu, m.recs, m.status, ix, intent)
}
func TestTerminalCodexAnswerQueue(t *testing.T) {
	for _, finish := range []string{"confirmed", "session ended", "unconfirmed", "interrupt"} {
		t.Run(finish, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // retry timers use the bubble's clock
				ft, node := bubbleCardFleet(t)
				s := ft.s
				ix := codexqtest.QueuedQuestion("cxq_queue")
				node.err = &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"native_unavailable"}`)}
				listCodex(s, ix)
				h := s.fleetHandler(http.NotFoundHandler())
				codexqtest.CheckRepeatedSubmissions(t, h, ix.ID)
				waitForCondition(t, 4*time.Second, "the busy answer attempt", func() bool { return len(node.sent()) >= 1 })
				if current, ok := s.pendingIx(ix.ID); !ok || !current.AnswerState.IsQueued() || current.AnswerState.QueuedAt().IsZero() {
					t.Fatalf("question should remain pending: %+v", current)
				}
				listCodex(s) // the inventory withdrawal can race the answer receipt
				synctest.Wait()
				if current, ok := s.pendingIx(ix.ID); !ok || !current.AnswerState.IsQueued() || len(node.sent()) != 2 {
					t.Errorf("inventory withdrawal must recheck the queued question immediately: pending=%v attempts=%d", ok, len(node.sent()))
				}
				if finish == "interrupt" {
					node.mu.Lock()
					for range 2 {
						codexqtest.PostQueuedAnswer(t, h, ix.ID, "Red", "interrupt_and_deliver", http.StatusAccepted)
					}
					node.err = nil
					node.mu.Unlock()
				}
				node.mu.Lock()
				switch finish {
				case "confirmed":
					node.err = nil
				case "session ended":
					node.err = &rpc.Error{Code: proto.CodexAnswerGone}
				case "unconfirmed":
					node.err = &rpc.Error{Code: proto.AnswerUnconfirmed}
				}
				node.mu.Unlock()
				waitForCondition(t, 4*time.Second, "the queued answer delivery result", func() bool {
					current, ok := s.pendingIx(ix.ID)
					if finish == "unconfirmed" {
						return ok && current.AnswerState.IsUnconfirmed()
					}
					return !ok
				})
				if finish == "confirmed" {
					listCodex(s, ix)
					if _, ok := s.pendingIx(ix.ID); ok {
						t.Fatal("an in-flight inventory brought back a confirmed question")
					}
				}
				if finish == "unconfirmed" {
					if body := codexqtest.PostQueuedAnswer(t, h, ix.ID, "Green", "", http.StatusConflict); !strings.Contains(body, "unconfirmed") {
						t.Fatal(body)
					}
				}
				want := codexqtest.CheckQueueAttemptCount(t, len(node.sent()), finish)
				codexqtest.CheckQueuedAnswers(t, node.sent(), want)
			})
		})
	}
}

// keptIntents keeps every queued answer, as a database would.
type keptIntents struct{ cardbook.NativeStore }

func (keptIntents) SaveIntent(context.Context, proto.Interaction, *db.CodexQuestionIntent) error {
	return nil
}

func TestQueuedCodexAnswerRechecksFirstReconnectStop(t *testing.T) {
	s := &Service{}
	ix := codexqtest.QueuedQuestion("cxq_reconnect")
	ix.MachineID, ix.ToolUseID, ix.NativeQuestionIndices = "mac", "call", []int{0}
	p := cardbooktest.PendNode(&s.fleet.cards, ix, nil)
	queued := s.fleet.cards.Answer(t.Context(), ix.ID, proto.Resolution{Answers: map[string]string{"Color?": "Green"}},
		cardbook.NewAnswerer("", func(proto.Interaction) bool { return true }), cardSessions{s}, keptIntents{})
	if queued.Outcome() != cardbook.AnswerQueued || !queued.Deliver() {
		t.Fatalf("the answer was not queued: outcome %d, %v", queued.Outcome(), queued.Err())
	}
	_, recheck, _ := s.fleet.cards.QueueOf(p).Signals()
	before := map[string]turnPrev{ix.SessionID: {Status: proto.StatusWorking}}
	stopped := []proto.Session{{SessionID: ix.SessionID, Agent: ix.Agent, Status: proto.StatusDone}}
	s.fleetKeep(ix.MachineID, stopped, time.Now(), stopped, before, true)
	if kept := s.fleetPrevious(ix.MachineID)[ix.SessionID]; kept.Status != proto.StatusUnknown || len(recheck) != 1 {
		t.Fatalf("reconnect: kept %q, rechecks %d; want unknown and one recheck", kept.Status, len(recheck))
	}
}

func TestCodexRequeuedAnswerRestoresInterruptRecovery(t *testing.T) {
	for _, parked := range []string{screen.InputDraft, screen.DialogOpen} {
		t.Run(parked, func(t *testing.T) {
			ft, node := newCardFleet(t, false)
			s := ft.s
			ix := codexqtest.QueuedQuestion("cxq_retry")
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			listCodex(s, ix)
			h := s.fleetHandler(http.NotFoundHandler())
			post := func(action string) { codexqtest.PostQueuedAnswer(t, h, ix.ID, "Green", action, http.StatusAccepted) }
			post("")
			waitForCondition(t, 4*time.Second, "first busy probe", func() bool { return len(node.sent()) >= 1 })
			node.mu.Lock()
			node.err = &rpc.Error{Code: parked}
			post("interrupt_and_deliver")
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "parked interrupt", func() bool { current, ok := s.pendingIx(ix.ID); return ok && current.AnswerState.Code() == parked })
			node.mu.Lock()
			node.err = &rpc.Error{Code: proto.CodexAnswerBusy}
			node.mu.Unlock()
			before := len(node.sent())
			post("")
			waitForCondition(t, 4*time.Second, "replacement busy probe", func() bool { return len(node.sent()) > before })
			current, ok := s.pendingIx(ix.ID)
			if !ok || !current.CanInterruptAnswer {
				t.Fatalf("replacement lost interrupt recovery: %+v", current)
			}
			node.mu.Lock()
			node.err = nil
			post("interrupt_and_deliver")
			post("interrupt_and_deliver")
			node.mu.Unlock()
			waitForCondition(t, 4*time.Second, "replacement delivered", func() bool { _, ok := s.pendingIx(ix.ID); return !ok })
			codexqtest.CheckQueuedAnswers(t, node.sent(), 2)
		})
	}
}

func TestAttributedAnswerDelivery(t *testing.T) {
	dialog := &rpc.Error{Code: screen.DialogOpen, Data: json.RawMessage(`{"delivered":"none"}`)}
	for _, tc := range []struct {
		name  string
		first error
		want  int
	}{
		{"retry", dialog, 2}, {"timeout", context.DeadlineExceeded, 1}, {"unknown", &rpc.Error{Code: screen.DialogOpen, Data: json.RawMessage(`{"delivered":"unknown"}`)}, 1},
		{"other", &rpc.Error{Code: screen.InputDraft, Data: dialog.Data}, 1}, {"owner", nil, 0}, {"owner approval", nil, 0},
		{"queued", dialog, 2}, {"failed", nil, 0}, {"terminal", nil, 0}, {"native", nil, 1}, {"native permission", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft, node := bubbleCardFleet(t)
				ft.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusWorking})
				queued := tc.name == "queued" || tc.name == "failed"
				ix := proto.Interaction{ID: "cxq_receipt", MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex", CanQueueAnswer: queued, Questions: []proto.Question{{Question: "Color?"}}, ExpiresAt: time.Now().Add(time.Minute)}
				native := tc.name == "native" || tc.name == "native permission" || tc.name == "terminal"
				if native {
					ix.ToolName, ix.ToolUseID, ix.NativeQuestionIndices = "request_user_input_async", "call", []int{0}
				}
				r := proto.Resolution{Answers: map[string]string{"Color?": "Green"}}
				if tc.name == "owner approval" || tc.name == "native permission" {
					ix.Kind, ix.Questions = proto.IxPermission, nil
					r = proto.Resolution{Allow: new(true)}
				}
				var p *cardbook.Card
				if queued || native {
					p = cardbooktest.PendNode(&ft.s.fleet.cards, ix, ft.s.answerNodeCard)
				} else {
					p = pendCard(ft.s, cardbooktest.Card{Ix: ix})
				}
				ft.watchAttribution(ix.ID, tc.first, tc.want)
				if strings.HasPrefix(tc.name, "owner") {
					if err := ft.s.resolveApprovedAt(t.Context(), ix.ID, r, nil, nil); err != nil {
						t.Fatal(err)
					}
				} else {
					r.AnsweredBy, r.ReceiptMessage = proto.AnsweredByAssistant, "Delegated answer."
					switch tc.name {
					case "native", "terminal":
						by := db.EndedByAssistant
						if tc.name == "terminal" {
							by = db.EndedByTerminal
						}
						ft.s.settleNativeQuestion(p, codexq.Settled("resolved", by, &r))
						ft.s.finishCodexAnswer(p, r, db.EndedByAssistant, "")
					default:
						if tc.name == "failed" {
							node.err = &rpc.Error{Code: proto.CodexAnswerGone}
						}
						sent, err := ft.s.resolveAttributed(t.Context(), ix, r, false, true)
						if queued && !errors.Is(err, errCodexAnswerQueued) || !queued && (err != nil || sent != (tc.want == 2)) {
							t.Fatalf("sent=%t err=%v", sent, err)
						}
					}
				}
				if queued {
					time.Sleep(time.Second) // sleep-ok: advance the bubble clock through the retry.
				}
				synctest.Wait()
			})
		})
	}
}
