//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What a to-do's write that failed did with the owner's words (todo_write_outcome.go, #10465): the shared cases of
// spec/fixtures/todo-writes replayed against the conversation route and the asks route, the accept route's answer in
// doubt, and how each kind of error reads. All names and texts are made up.

// writeOutcomeCase is a case of spec/fixtures/todo-writes.
type writeOutcomeCase struct {
	Name  string
	Input struct {
		Route  string
		What   string
		Answer json.RawMessage
	}
	Expected struct {
		Status    int
		Code      string
		Delivered string
	}
}

func writeOutcomeCases(t *testing.T) []writeOutcomeCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "todo-writes", "outcomes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version int
		Cases   []writeOutcomeCase
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 1 || len(doc.Cases) == 0 {
		t.Fatalf("spec/fixtures/todo-writes/outcomes.json: version %d, %d cases, %v", doc.Version, len(doc.Cases), err)
	}
	seen := map[string]bool{}
	for _, c := range doc.Cases {
		if c.Name == "" || seen[c.Name] {
			t.Fatalf("case name %q is empty or not unique", c.Name)
		}
		seen[c.Name] = true
	}
	return doc.Cases
}

// writeFailStore is a database whose writes after a to-do's words went out can be made to fail: the conversation's
// routed item, or the decision the words answer (InsertTodoDecision answers so for a to-do deleted meanwhile); and
// whose deletion ledger can mark a session deleted once deletedAfter says so (the node took a send to it meanwhile).
type writeFailStore struct {
	*db.DB
	failRouted, failDecision atomic.Bool
	deletedAfter             atomic.Pointer[func(session string) bool]
}

func (s *writeFailStore) ConversationDeletion(ctx context.Context, machine, session string) (json.RawMessage, bool, error) {
	if after := s.deletedAfter.Load(); after != nil && (*after)(session) {
		raw, err := json.Marshal(deletedConversation{Machine: machine, ID: session, At: time.Now().UTC()})
		return raw, true, err
	}
	return s.DB.ConversationDeletion(ctx, machine, session)
}

func (s *writeFailStore) AppendFeed(ctx context.Context, r db.FeedRow) error {
	if s.failRouted.Load() && r.Kind == feedRouted {
		return errors.New("the feed could not be written")
	}
	return s.DB.AppendFeed(ctx, r)
}

func (s *writeFailStore) InsertTodoDecision(ctx context.Context, r db.TodoDecisionRow) (bool, error) {
	if s.failDecision.Load() {
		return false, db.ErrTodoNotFound
	}
	return s.DB.InsertTodoDecision(ctx, r)
}

// writeScene sets up what (spec/fixtures/todo-writes/README.md "Scenes") for a write on route, and posts it with
// answer: the manager's reply.
func writeScene(t *testing.T, route, what string, answer json.RawMessage) *httptest.ResponseRecorder {
	t.Helper()
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, st)
	path, body := "/api/v1/assistant/conversations/conv1/route", `{"todo_id":"`+todo.ID+`","text":"Book the earlier train"}`
	a := todo.Agents[0]
	if route == "message" { // its Agent works on it
		f.setSessions(a.MachineID, proto.Session{SessionID: a.SessionID, MachineID: a.MachineID, Cwd: a.Cwd, Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	}
	if route == "answer" {
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
			t.Fatal(err)
		}
		round := viewRound(t, s, todo.ID, askDecisionPrefix)
		if what == "round_over" {
			at, _ := time.Parse(timeKeyLayout, round)
			round = at.Add(-time.Hour).Format(timeKeyLayout) // an earlier round's, from a screen that is behind
		}
		id := todo.ID
		if what == "no_such_todo" {
			id = "todo_gone"
		}
		path, body = "/api/v1/todos/"+id+"/asks/"+askDecisionPrefix+round+"/answer", string(answer)
	}
	stopped := func() { // the task's Agent stops: the node lists it read-only
		f.setSessions(a.MachineID, proto.Session{SessionID: a.SessionID, MachineID: a.MachineID, Cwd: a.Cwd, Agent: "claude",
			Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: time.Now(),
			Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, ReadOnlyReason: "stopped"})
	}
	switch what {
	case "taken", "round_over", "no_such_todo":
	case "no_agent":
		f.setSessions(a.MachineID)
	case "not_this_conversation":
		path = "/api/v1/assistant/conversations/conv_other/route"
	case "refused":
		failSends(f, &rpc.Error{Code: "input_draft", Message: "the input box has a draft",
			Data: json.RawMessage(`{"delivered":"none","draft":"half a line"}`)})
	case "not_sent":
		failSends(f, rpc.NotSent(errors.New("the link closed before the request went out")))
	case "in_doubt":
		failSends(f, context.DeadlineExceeded)
	case "node_not_sure":
		failSends(f, &rpc.Error{Message: "typing stopped part way", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	case "start_in_doubt", "start_refused":
		stopped()
		f.mu.Lock()
		f.failStart = context.DeadlineExceeded
		if what == "start_refused" {
			f.failStart = rpc.NotSent(errors.New("launcher not found"))
		}
		f.mu.Unlock()
	case "typed_then_not_kept":
		st.failRouted.Store(true)
	case "start_then_not_kept":
		stopped()
		st.failRouted.Store(true)
	case "typed_then_gone":
		st.failDecision.Store(true)
	case "typed_then_deleted": // the Agent's conversation is marked deleted once the node has the message
		after := func(session string) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return session == a.SessionID && slices.ContainsFunc(f.agentSent, func(p map[string]any) bool { return p["session_id"] == session })
		}
		st.deletedAfter.Store(&after)
	default:
		t.Fatalf("no scene %q", what)
	}
	calls := func() (sends, starts int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.calls {
			switch c.Method {
			case DeviceSessionSend:
				sends++
			case DeviceSessionStart:
				starts++
			}
		}
		return sends, starts
	}
	sends, starts := calls()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
	s.waitWorkEvents() // do not let the next case's database truncate an event still in flight
	// The scene happened, not another refusal on the way: the manager called the node's send, or a new Agent's start,
	// or neither.
	nowSends, nowStarts := calls()
	start := what == "start_in_doubt" || what == "start_refused" || what == "start_then_not_kept"
	neither := slices.Contains([]string{"no_agent", "not_this_conversation", "round_over", "no_such_todo", "typed_then_gone"}, what)
	want := [2]bool{!start && !neither, start}
	if got := [2]bool{nowSends > sends, nowStarts > starts}; got != want {
		t.Fatalf("%s: sent %v, started %v; want sent %v, started %v: %d %s", what, got[0], got[1], want[0], want[1], rec.Code, rec.Body)
	}
	return rec
}

// Every case of spec/fixtures/todo-writes: the status, the code and what delivered says, and for words that may be
// with the Agent, that it is never retryable and its words say so in place of the refusal's (the refusal is the detail).
func TestTodoWriteOutcomeFixtures(t *testing.T) {
	for _, c := range writeOutcomeCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			rec := writeScene(t, c.Input.Route, c.Input.What, c.Input.Answer)
			var reply map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Fatalf("reply %d: %s", rec.Code, rec.Body)
			}
			got, _ := reply["delivered"].(string)
			if rec.Code != c.Expected.Status || got != c.Expected.Delivered || c.Expected.Code != "" && reply["code"] != c.Expected.Code {
				t.Fatalf("%d %s, want %d code %q delivered %q", rec.Code, rec.Body, c.Expected.Status, c.Expected.Code, c.Expected.Delivered)
			}
			if c.Expected.Code != codeSendInDoubt {
				return
			}
			keys := routeInDoubtKeys
			if c.Input.Route == "answer" {
				keys = answerInDoubtKeys
			}
			if reply["retryable"] != false || reply["error"] != i18n.T(i18n.En, keys[got]) || reply["detail"] == "" {
				t.Fatalf("in doubt: %s", rec.Body)
			}
		})
	}
}

// The accept route answers words that may be with the Agent as the asks route does (502 send_in_doubt), never
// "nothing was changed"; a send that failed for a reason the hub cannot tell stays 502 accept_not_taken, saying
// delivered "none", and a node's refusal 423. Either way the decision still waits: the button works again. (A send
// that never went out is recorded for the supervisor instead: TestDecisionWithoutLiveAgentIsRecordedForSupervisor.)
func TestAcceptRouteSaysWhatItTyped(t *testing.T) {
	for _, c := range []struct {
		name     string
		fail     error
		option   string
		status   int
		code     string
		recorded bool
	}{
		{"the recommendation in doubt", context.DeadlineExceeded, "", http.StatusAccepted, "", true},
		{"an option in doubt", rpc.ErrClosed, "Kaede", http.StatusAccepted, "", true},
		{"the node not sure", &rpc.Error{Code: "peer_unconfirmed", Message: "the inbox read it",
			Data: json.RawMessage(`{"delivered":"unknown"}`)}, "Kaede", http.StatusAccepted, "", true},
		{"failed, nothing typed", errors.New("the link dropped"), "Kaede", http.StatusAccepted, "", true},
		{"refused by the node", &rpc.Error{Code: "dialog_open", Message: "a dialog is open"}, "", http.StatusLocked, "dialog_open", true},
		{"refused with a code it does not word", &rpc.Error{Code: "held_full", Message: "too many held"}, "Kaede",
			http.StatusLocked, "held_full", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, todo := newDecisionAnswerServiceOn(t, todoTestDB(t))
			waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
			if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
				t.Fatal(err)
			}
			failSends(f, c.fail)
			body := map[string]string{}
			if c.option != "" {
				body["option"] = c.option
			}
			rec := answerAsk(s, todo.ID, body)
			var reply map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != c.status {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body, c.status)
			}
			if c.code != "" && reply["code"] != c.code {
				t.Fatalf("code: %s", rec.Body)
			}
			if c.recorded {
				if reply["recorded"] == true {
					// 423 carries it explicitly; 202 is itself the recorded receipt.
				} else if c.status != http.StatusAccepted || reply["delivered"] != "pending" {
					t.Fatalf("not a recorded pending reply: %s", rec.Body)
				}
				if got := askOf(s, todo.ID); got == nil || got.AcceptedAt.IsZero() || got.Answer == nil {
					t.Fatalf("answer was not recorded: %+v", got)
				}
				if state := todoNow(s, todo.ID).Supervision.State; state == reviewNeedsUser {
					t.Fatal("supervision still needs_user")
				}
			}
			s.waitWorkEvents()
		})
	}
}

// How each kind of failure reads: yes once the words went out and what followed failed, whatever that was; unknown
// for a send or a start whose answer never came (a deadline or a dropped link, in its words only too) or that the node
// is not sure of; none for the rest, a send that never left, an offline computer and a node's refusal included.
func TestWriteDeliveredReadsEachKind(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{wordsSent{errors.New("the feed could not be written")}, "yes"},
		{wordsSent{db.ErrTodoNotFound}, "yes"},
		{wordsSent{context.DeadlineExceeded}, "yes"},
		// The node answered OK, then Service.call's own check or its decoding failed: the words are with the Agent.
		{afterNodeWrite(DeviceSessionSend, errors.New("the conversation was deleted meanwhile")), "yes"},
		{&uncertainTaskStart{cause: afterNodeWrite(DeviceSessionStart, errors.New("unexpected end of JSON input"))}, "yes"},
		{&uncertainTaskStart{cause: context.DeadlineExceeded}, "unknown"},      // a new Agent's start that never answered
		{beforeNodeWrite(DeviceSessionSend, context.DeadlineExceeded), "none"}, // its wait ran out before it went out
		{context.DeadlineExceeded, "unknown"},
		{context.Canceled, "unknown"},
		{rpc.ErrClosed, "unknown"},
		{&rpc.Error{Message: rpc.ErrClosed.Error()}, "unknown"},
		{&rpc.Error{Message: context.DeadlineExceeded.Error()}, "unknown"}, // a deadline past the bus: its words only
		{io.ErrUnexpectedEOF, "unknown"},
		{rpc.NotSent(rpc.ErrClosed), "none"},
		{fmt.Errorf("box: %w", apierr.ErrOffline), "none"},
		{&rpc.Error{Code: "peer_unconfirmed", Data: json.RawMessage(`{"delivered":"unknown"}`)}, "unknown"},
		{rpc.NotSent(context.DeadlineExceeded), "none"},
		{&rpc.Error{Code: "input_draft", Data: json.RawMessage(`{"delivered":"none"}`)}, "none"},
		{machineOffline("box"), "none"},
		{agentUnavailable("assistant-tasks.route_no_agent"), "none"},
		{i18n.Err("assistant-tasks.route_starting"), "none"},
		// A message that waited for a new Agent's start in doubt, and typed nothing itself (#11274).
		{i18n.Err("assistant-tasks.route_waited_unconfirmed"), "none"},
		{db.ErrTodoCompleted, "none"},
		{errAcceptStore, "none"},
		{fmt.Errorf("%w: %w", errAcceptStore, context.DeadlineExceeded), "none"}, // a save that timed out sent nothing
	} {
		if got := writeDelivered(c.err); got != c.want {
			t.Errorf("%v: %s, want %s", c.err, got, c.want)
		}
	}
}

// The conversation route answering a decision (asked_at) records the decision before sending (#24952), so a decision
// insert failure sends nothing; an in-doubt write error on that route still words its doubt as an answer's.
func TestConversationRouteAnswerInDoubtSaysAnAnswer(t *testing.T) {
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, st)
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
		t.Fatal(err)
	}
	round, sent := viewRound(t, s, todo.ID, askDecisionPrefix), len(sentToAgent(f))
	st.failDecision.Store(true)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/assistant/conversations/conv1/route",
		strings.NewReader(`{"todo_id":"`+todo.ID+`","text":"Ryokan Hanami, please","asked_at":"`+round+`"}`)))
	s.waitWorkEvents()
	var reply map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || rec.Code != http.StatusConflict || reply["code"] != "conflict" ||
		reply["delivered"] != "none" || len(sentToAgent(f)) != sent {
		t.Fatalf("failed decision record sent or returned wrong status: %d %s (sends=%d)", rec.Code, rec.Body, len(sentToAgent(f))-sent)
	}
	inDoubt := httptest.NewRecorder()
	writeRouteError(inDoubt, wordsSent{db.ErrTodoNotFound}, answerInDoubtKeys)
	reply = nil
	if json.Unmarshal(inDoubt.Body.Bytes(), &reply) != nil || inDoubt.Code != http.StatusConflict || reply["code"] != codeSendInDoubt ||
		reply["delivered"] != "yes" || reply["error"] != i18n.T(i18n.En, answerInDoubtKeys["yes"]) {
		t.Fatalf("answer doubt wording: %d %s", inDoubt.Code, inDoubt.Body)
	}
}

// The Lark card and OK reply record an uncertain answer and say delivery is unconfirmed, rather than claiming the
// answer was not taken. Repeating the same round replays its receipt.
func TestLarkSaysTheRecommendationMayHaveArrived(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, _, notes := conclusionService(t, false)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "Which ryokan?", "recommend": "Ryokan Hanami"})
	a := askOf(s, todo.ID)
	failSends(f, context.DeadlineExceeded)
	pending := i18n.T(s.botLang(ctx), "assistant-reports.decision_chosen_pending_delivery", i18n.Args{"option": "Ryokan Hanami"})
	press := &botcard.CardAction{}
	press.Action.Value = map[string]any{"a": "accept", "id": todo.ID}
	if r := s.larkModule().Action(ctx, press, ""); r == nil || r.Toast == nil || r.Toast.Type != "success" || r.Toast.Content != pending {
		t.Fatalf("the Lark button: %+v, toast=%+v, want %q", r, r.Toast, pending)
	}
	s.acceptReply(ctx, "om_ok", "OK", false, a.MessageID)
	if n := notes(); len(n) == 0 || n[len(n)-1] != i18n.T(s.botLang(ctx), "assistant-feishu_cards.already_handled") {
		t.Fatalf("the repeated reply: %q", n)
	}
	if got := askOf(s, todo.ID); got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("answer not recorded: %+v", got)
	}
}

// The owner's answer is settled before delivery. A failed/uncertain send therefore neither revives the deadline default
// nor leaves the decision open; the durable receipt can be retried without a second decision row.
func TestOwnerOKInDoubtTakesNoDefaultAtTheDeadline(t *testing.T) {
	for _, fail := range []error{context.DeadlineExceeded, errors.New("the link dropped")} {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "Which ryokan?", "recommend": "Ryokan Hanami",
			"deadline": "2h", "reversible": true})
		failSends(f, fail)
		result, err := s.acceptTry(context.Background(), todo.ID, "")
		if !result.taken || err != nil || result.delivery != "pending" {
			t.Fatalf("recorded answer: %+v %v", result, err)
		}
		failSends(f, nil)
		before := len(sentToAgent(f))
		pastDeadline(t, s, todo.ID)
		s.sweepDecisionDeadlines(time.Now())
		if got := len(sentToAgent(f)) - before; got != 0 {
			t.Fatalf("deadline resent a settled answer: %d", got)
		}
	}
}

// The decision and supervision settle before the Agent send returns. An uncertain delivery leaves a pending receipt,
// not an open owner question; repeating the same round resumes delivery and keeps the same stable message id.
func TestAcceptRecommendationSettlesBeforeDeliveryAndRetriesTheReceipt(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	reviewTask(t, s, todo.ID, ryokanDecision())

	inFlight := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.beforeSend = func() {
		close(inFlight)
		<-release
	}
	f.failSend = context.DeadlineExceeded
	f.mu.Unlock()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- answerAsk(s, todo.ID, map[string]string{}) }()
	<-inFlight
	if a := askOf(s, todo.ID); a == nil || a.AcceptedAt.IsZero() || a.Answer == nil {
		close(release)
		t.Fatalf("answer not committed while send is in flight: %+v", a)
	}
	if state := todoNow(s, todo.ID).Supervision.State; state == reviewNeedsUser {
		close(release)
		t.Fatalf("supervision still needs_user while send is in flight")
	}
	close(release)
	rec := <-done
	if rec.Code != http.StatusAccepted {
		t.Fatalf("pending receipt: %d %s", rec.Code, rec.Body)
	}
	if got := listedAsk(t, s, todo.ID); got != nil {
		t.Fatalf("answered ask still listed: %+v", got)
	}
	failSends(f, nil)
	retry := answerAsk(s, todo.ID, map[string]string{})
	if retry.Code != http.StatusOK {
		t.Fatalf("retry after cleared failure failed: %d %s", retry.Code, retry.Body)
	}
	if a := askOf(s, todo.ID); a == nil || a.Answer.Delivery != decisionAnswerSent {
		t.Fatalf("delivery not confirmed: %+v", a)
	}
	s.waitWorkEvents()
}

// Decision relays attach a deterministic client_msg_id per ask round and answer text, reconcile unknown delivery errors
// when session.echo_status reports EchoSeen, and skip probing on clear delivered="none" refusals.
func TestDecisionRelaySendsStableClientMsgIDAndReconcilesEchoSeen(t *testing.T) {
	t.Run("stable_client_msg_id_across_retries", func(t *testing.T) {
		for _, mode := range []string{"recommended_accept", "alternative_option"} {
			t.Run(mode, func(t *testing.T) {
				s, f, todo, _, _ := conclusionService(t, false)
				waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
				reviewTask(t, s, todo.ID, ryokanDecision())

				var sentIDs []string
				failNext := true
				f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
					var p struct {
						ClientMsgID string `json:"client_msg_id"`
					}
					_ = json.Unmarshal(raw, &p)
					sentIDs = append(sentIDs, p.ClientMsgID)
					if failNext {
						failNext = false
						return nil, context.DeadlineExceeded
					}
					return map[string]any{"ok": true}, nil
				})

				round := viewRound(t, s, todo.ID, askDecisionPrefix)
				send := func() *httptest.ResponseRecorder {
					if mode == "recommended_accept" {
						return answerAsk(s, todo.ID, map[string]string{"asked_at": round})
					}
					rec := httptest.NewRecorder()
					s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/asks/"+askDecisionPrefix+round+"/answer",
						strings.NewReader(`{"option":"Kaede"}`)))
					return rec
				}

				if rec := send(); rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
					t.Fatalf("first attempt should record pending: %d %s", rec.Code, rec.Body)
				} else {
					var body struct {
						Delivered string `json:"delivered"`
					}
					_ = json.Unmarshal(rec.Body.Bytes(), &body)
					if body.Delivered != "pending" {
						t.Fatalf("first attempt did not report pending: %d %s", rec.Code, rec.Body)
					}
				}
				if rec := send(); rec.Code != http.StatusOK {
					t.Fatalf("retry attempt: %d %s", rec.Code, rec.Body)
				}
				if len(sentIDs) != 2 || !strings.HasPrefix(sentIDs[0], "task-decision:") ||
					!strings.Contains(sentIDs[0], ":s1:") || sentIDs[0] != sentIDs[1] {
					t.Fatalf("client_msg_ids = %q, want two identical session-scoped task-decision IDs", sentIDs)
				}
				s.waitWorkEvents()
			})
		}
	})

	t.Run("echo_seen_reconciles_ambiguous_send", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		reviewTask(t, s, todo.ID, ryokanDecision())
		failSends(f, context.DeadlineExceeded)

		var echoCalls atomic.Int32
		f.answerNode(proto.MethodSessionEchoStatus, func(_ string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if string(p.SessionID) != todo.Agents[0].SessionID || !strings.HasPrefix(string(p.ClientMsgID), "task-decision:") {
				return nil, fmt.Errorf("unexpected echo params: %+v", p)
			}
			echoCalls.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})

		rec := answerAsk(s, todo.ID, map[string]string{})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected EchoSeen reconciliation to succeed, got %d %s", rec.Code, rec.Body)
		}
		if echoCalls.Load() != 1 {
			t.Fatalf("echoCalls = %d, want 1", echoCalls.Load())
		}
		if got := listedAsk(t, s, todo.ID); got != nil {
			t.Fatalf("ask still open after EchoSeen reconciliation: %+v", got)
		}
		if a := askOf(s, todo.ID); a == nil || a.AcceptedAt.IsZero() {
			t.Fatalf("ask not accepted after EchoSeen reconciliation: %+v", a)
		}
		if state := todoNow(s, todo.ID).Supervision.State; state == reviewNeedsUser {
			t.Fatalf("supervision still needs_user after EchoSeen reconciliation")
		}
		s.waitWorkEvents()
	})

	t.Run("refusal_skips_echo_probe", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		reviewTask(t, s, todo.ID, ryokanDecision())
		failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})

		var echoCalls atomic.Int32
		f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			echoCalls.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})

		rec := answerAsk(s, todo.ID, map[string]string{})
		if rec.Code != http.StatusLocked {
			t.Fatalf("expected 423 dialog_open, got %d %s", rec.Code, rec.Body)
		}
		if echoCalls.Load() != 0 {
			t.Fatalf("echoCalls = %d on delivered=none refusal, want 0", echoCalls.Load())
		}
		if a := askOf(s, todo.ID); a == nil || a.AcceptedAt.IsZero() || a.Answer == nil {
			t.Fatalf("dialog_open refusal rolled back the recorded answer: %+v", a)
		}
		s.waitWorkEvents()
	})

	t.Run("echo_unknown_keeps_send_in_doubt_and_deadline_handled", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		reviewTask(t, s, todo.ID, map[string]any{"verdict": "needs_user", "reason": "Which ryokan?", "recommend": "Ryokan Hanami",
			"deadline": "2h", "reversible": true})
		failSends(f, context.DeadlineExceeded)
		f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			return proto.SessionEchoStatus{State: proto.EchoUnknown}, nil
		})

		rec := answerAsk(s, todo.ID, map[string]string{})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected a recorded pending receipt, got %d %s", rec.Code, rec.Body)
		}
		a := askOf(s, todo.ID)
		if a == nil || a.AcceptedAt.IsZero() || a.Answer == nil || a.Answer.Delivery != decisionAnswerPending {
			t.Fatalf("unexpected ask state after EchoUnknown: %+v", a)
		}
		s.waitWorkEvents()
	})

	t.Run("free_text_route_db_reconciles_echo_seen", func(t *testing.T) {
		st := todoTestDB(t)
		s, f, todo := newDecisionAnswerServiceOn(t, st)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
			t.Fatal(err)
		}
		failSends(f, context.DeadlineExceeded)
		f.answerNode(proto.MethodSessionEchoStatus, func(_ string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if !strings.HasPrefix(string(p.ClientMsgID), "task-decision:") {
				return nil, fmt.Errorf("unexpected client_msg_id %q", p.ClientMsgID)
			}
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})

		round := viewRound(t, s, todo.ID, askDecisionPrefix)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/route",
			strings.NewReader(`{"todo_id":"`+todo.ID+`","text":"Book Ryokan Hanami cleanly","asked_at":"`+round+`"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("free-text route EchoSeen failed: %d %s", rec.Code, rec.Body)
		}
		if listedAsk(t, s, todo.ID) != nil {
			t.Fatal("ask still listed after free-text EchoSeen reconciliation")
		}
		s.waitWorkEvents()
	})

	t.Run("switched_session_gets_distinct_client_msg_id", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
		reviewTask(t, s, todo.ID, ryokanDecision())
		if err := s.linkTodoAgent(context.Background(), todo.ID, "box", "s2", "Backup", "/code/app", "claude"); err != nil {
			t.Fatal(err)
		}

		type sendAttempt struct {
			sessionID   string
			clientMsgID string
		}
		var attempts []sendAttempt
		failNext := true
		f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				SessionID   string `json:"session_id"`
				ClientMsgID string `json:"client_msg_id"`
			}
			_ = json.Unmarshal(raw, &p)
			attempts = append(attempts, sendAttempt{sessionID: p.SessionID, clientMsgID: p.ClientMsgID})
			if failNext {
				failNext = false
				return nil, context.DeadlineExceeded
			}
			return map[string]any{"ok": true}, nil
		})

		round := viewRound(t, s, todo.ID, askDecisionPrefix)
		if rec := answerAsk(s, todo.ID, map[string]string{"asked_at": round}); rec.Code != http.StatusAccepted {
			t.Fatalf("first attempt to s1: %d %s", rec.Code, rec.Body)
		}
		f.setSessions("box", proto.Session{
			SessionID: "s2", MachineID: "box", Cwd: "/code/app", Agent: "claude",
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
			Capabilities: &proto.SessionCapabilities{Send: true, Read: true},
		})
		if rec := answerAsk(s, todo.ID, map[string]string{"asked_at": round}); rec.Code != http.StatusOK {
			t.Fatalf("retry attempt to s2: %d %s", rec.Code, rec.Body)
		}
		if len(attempts) != 2 {
			t.Fatalf("attempts = %+v, want 2", attempts)
		}
		if attempts[0].sessionID != "s1" || attempts[1].sessionID != "s2" {
			t.Fatalf("target sessions = %+v, want s1 then s2", attempts)
		}
		if attempts[0].clientMsgID == attempts[1].clientMsgID ||
			!strings.Contains(attempts[0].clientMsgID, ":s1:") ||
			!strings.Contains(attempts[1].clientMsgID, ":s2:") {
			t.Fatalf("client_msg_ids across session switch = %+v, want distinct session-scoped IDs", attempts)
		}
		if got := listedAsk(t, s, todo.ID); got != nil {
			t.Fatalf("ask still open after s2 delivery: %+v", got)
		}
		s.waitWorkEvents()
	})
}
