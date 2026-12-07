//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestIdleAutoRotateSettingsAPI(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	request := func(method, body string, want int) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(body)))
		var view map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, body, rec.Code, rec.Body, want)
		}
		return view
	}
	check := func(view map[string]any, on bool, mins, turns, days int) {
		t.Helper()
		if view["idle_auto_rotate"] != on || view["idle_auto_rotate_minutes"] != float64(mins) ||
			view["idle_auto_rotate_turns"] != float64(turns) || view["idle_auto_rotate_days"] != float64(days) {
			t.Fatalf("rotation settings: %v %v %v %v", view["idle_auto_rotate"], view["idle_auto_rotate_minutes"], view["idle_auto_rotate_turns"], view["idle_auto_rotate_days"])
		}
	}
	check(request(http.MethodGet, "", 200), false, 240, 100, 7)
	for _, body := range []string{
		`{"idle_auto_rotate":"true"}`, `{"idle_auto_rotate":true,"idle_auto_rotate_minutes":0}`, `{"idle_auto_rotate_minutes":10081}`,
		`{"idle_auto_rotate_turns":0}`, `{"idle_auto_rotate_turns":10001}`, `{"idle_auto_rotate_turns":1.5}`,
		`{"idle_auto_rotate_days":0}`, `{"idle_auto_rotate_days":366}`,
	} {
		request(http.MethodPut, body, 400)
	}
	check(request(http.MethodGet, "", 200), false, 240, 100, 7)
	check(request(http.MethodPut, `{"idle_auto_rotate":true,"idle_auto_rotate_minutes":1,"idle_auto_rotate_turns":10000,"idle_auto_rotate_days":365}`, 200), true, 1, 10000, 365)
	check(request(http.MethodPut, `{"idle_auto_rotate":false}`, 200), false, 1, 10000, 365)
	check(request(http.MethodGet, "", 200), false, 1, 10000, 365)
}

func TestIdleAutoRotateSettingsTool(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale("en")
	s := newTestService(t, f)
	ctx := t.Context()
	tool := func(body string) proto.ToolResult {
		return s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(body), MachineID: "server", SessionID: "conv1"})
	}
	list := tool(`{"action":"list","query":"assistant.idle_auto_rotate"}`)
	for _, tc := range []struct{ key, before, value, invalid string }{
		{"idle_auto_rotate", "false", "true", "null"},
		{"idle_auto_rotate_minutes", "240", "180", "10081"},
		{"idle_auto_rotate_turns", "100", "200", "0"},
		{"idle_auto_rotate_days", "7", "14", "366"},
	} {
		key := "assistant." + tc.key
		if list.IsError || !strings.Contains(list.Content[0].Text, key+" [assistant] (") {
			t.Fatalf("%s missing from settings list", key)
		}
		get := fmt.Sprintf(`{"action":"get","key":%q}`, key)
		if out := tool(get); out.IsError || out.Content[0].Text != tc.before {
			t.Fatalf("initial value of %s: %+v", key, out)
		}
		set := fmt.Sprintf(`{"action":"set","key":%q,"value":%%s}`, key)
		if out := tool(fmt.Sprintf(set, tc.invalid)); !out.IsError || len(s.pendingQuestions()) != 0 {
			t.Fatalf("invalid value reached approval for %s: %+v", key, out)
		}
		result := make(chan proto.ToolResult, 1)
		go func() { result <- tool(fmt.Sprintf(set, tc.value)) }()
		card, ok := awaitCard(s)
		if !ok {
			t.Fatalf("approval not shown for %s", key)
		}
		before, after := tc.before, tc.value
		if tc.key == idleAutoRotateKey {
			before = i18n.T("en", "assistant-settings_tool.off")
			after = i18n.T("en", "assistant-settings_tool.on")
		}
		if want := idleRotationChangeText("en", tc.key, before, after); cardChange(card.Summary) != want {
			t.Errorf("approval text for %s = %q, want %q", key, cardChange(card.Summary), want)
		}
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
			t.Fatal(err)
		}
		if out := <-result; out.IsError {
			t.Fatalf("approved but failed: %+v", out)
		}
		if out := tool(get); out.IsError || out.Content[0].Text != tc.value {
			t.Fatalf("saved value of %s: %+v", key, out)
		}
	}
}

func idleRotationFixture(t *testing.T, s *Service, f *fakeHub, now time.Time) proto.Session {
	t.Helper()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID = "conv1", "server"
		v.IdleAutoRotate = new(true)
	})
	row := proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, Rev: 42, UpdatedAt: now.Add(-4 * time.Hour)}
	row.SetStartedAt(now.Add(-2 * 24 * time.Hour))
	f.answerNode(DeviceAssistantHandoff, func(string, json.RawMessage) (any, error) {
		return json.RawMessage(`{"summary":"Keep the project plan","recent":[{"role":"user","text":"Review the draft"}]}`), nil
	})
	f.setSessions("server", row)
	return row
}

func TestMainAutoRotateGates(t *testing.T) {
	for _, tc := range []struct {
		name         string
		turns        int
		firstItemAge time.Duration
		setup        func(*testing.T, *Service, *proto.Session, time.Time)
		want         bool
	}{
		{name: "exact idle and turn limits", turns: 100, want: true},
		{name: "exact age limit", setup: func(_ *testing.T, _ *Service, row *proto.Session, now time.Time) {
			row.SetStartedAt(now.Add(-7 * 24 * time.Hour))
		}, want: true},
		{name: "history supplies age when the runtime omits the start date", firstItemAge: 7 * 24 * time.Hour, setup: func(_ *testing.T, _ *Service, row *proto.Session, _ time.Time) {
			row.SetStartedAt(time.Time{})
		}, want: true},
		{name: "below both volume and age", turns: 99},
		{name: "disabled", turns: 100, setup: func(t *testing.T, s *Service, _ *proto.Session, _ time.Time) {
			setSettings(t, s, func(v *Settings) { v.IdleAutoRotate = nil })
		}},
		{name: "one second short", turns: 100, setup: func(_ *testing.T, _ *Service, row *proto.Session, _ time.Time) {
			row.UpdatedAt = row.UpdatedAt.Add(time.Second)
		}},
		{name: "working", turns: 100, setup: func(_ *testing.T, _ *Service, row *proto.Session, _ time.Time) { row.Status = proto.StatusWorking }},
		{name: "compacting without a turn", turns: 100, setup: func(_ *testing.T, _ *Service, row *proto.Session, _ time.Time) {
			row.Compaction = &proto.Compaction{State: proto.CompactionRunning}
		}},
		{name: "queued input", turns: 100, setup: func(_ *testing.T, _ *Service, row *proto.Session, _ time.Time) { row.Queued = []string{"Keep this"} }},
		{name: "accepted input before node update", turns: 100, setup: func(_ *testing.T, s *Service, row *proto.Session, _ time.Time) {
			s.noteMainAutoCompactInput(row.MachineID, row.SessionID)
		}},
		{name: "ask_user before node update", turns: 100, setup: func(_ *testing.T, s *Service, row *proto.Session, _ time.Time) {
			s.questions.mu.Lock()
			s.questions.m = map[string]*question{"ask": {ix: proto.Interaction{ID: "ask", Kind: proto.IxQuestion, MachineID: row.MachineID, SessionID: row.SessionID, ToolName: "ask_user"}}}
			s.questions.mu.Unlock()
		}},
		{name: "folded approval before node update", turns: 100, setup: func(_ *testing.T, s *Service, row *proto.Session, _ time.Time) {
			// Pending cards take their folded target from the last complete inventory, not the raw card.
			s.fleet.foldMu.Lock()
			child := proto.Session{SessionID: "side", ParentSessionID: row.SessionID}
			child.SetParentMachineID(row.MachineID)
			s.fleet.folds = fleetinventory.FoldFleet(map[string][]proto.Session{
				row.MachineID: {{SessionID: row.SessionID}}, "side-machine": {child},
			}, nil)
			s.fleet.foldMu.Unlock()
			s.fleet.mu.Lock()
			s.fleet.interactions = map[string]*pending{
				"approval": {ix: proto.Interaction{ID: "approval", Kind: proto.IxPermission, MachineID: "side-machine", SessionID: "side"}},
			}
			s.fleet.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTest(t)
			ft.d.add("server", "Server")
			now := time.Now().UTC().Truncate(time.Second)
			row := idleRotationFixture(t, ft.s, ft.f, now)
			if tc.setup != nil {
				tc.setup(t, ft.s, &row, now)
			}
			ft.f.setSessions("server", row)
			ft.d.setSessions("server", []proto.Session{row})
			ft.f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
				if tc.firstItemAge > 0 && strings.Contains(string(raw), `"through_seq":8`) {
					return map[string]any{"items": []proto.Item{{Seq: 1, TS: now.Add(-tc.firstItemAge)}}}, nil
				}
				return proto.UserInputIndex{Total: tc.turns}, nil
			})
			old, err := ft.s.rotateMainIfIdle(t.Context(), now, &mainRotationHistory{})
			if err != nil || (old == "conv1") != tc.want || ft.s.isArchived("conv1") != tc.want {
				t.Fatalf("rotation = %q, archived = %v, err = %v, want rotated %v", old, ft.s.isArchived("conv1"), err, tc.want)
			}
			if !tc.want && ft.s.settings(t.Context()).Main != "conv1" {
				t.Fatal("guarded main chat changed")
			}
		})
	}
}

func TestMainAutoRotateCarriesSummaryTasksAndGrants(t *testing.T) {
	ctx := t.Context()
	st := &grantTestStore{fleetMem: newFleetMem()}
	s, f := newQuietServiceOn(t, st)
	now := time.Now().UTC().Truncate(time.Second)
	row := idleRotationFixture(t, s, f, now)
	row.SetStartedAt(now.Add(-8 * 24 * time.Hour))
	f.setSessions("server", row)
	task, err := s.newTodo(ctx, "Review the draft", "", row.SessionID, "", true)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, task.ID, row.SessionID, []string{"Review finished"}, 30)
	if err := st.AllowAlways(ctx, row.SessionID, "Read", []string{"tool:Read"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.rotateMainIfIdle(ctx, now, &mainRotationHistory{})
	if err != nil || old != row.SessionID || !s.isArchived(old) || s.settings(ctx).Main != "" {
		t.Fatalf("rotation: %q, %v, active main = %q", old, err, s.settings(ctx).Main)
	}
	if _, _, err := s.newMain(ctx, true, old); rotationErrorCode(err) != "main_changed" {
		t.Fatalf("stale manual replacement: %v", err)
	}
	sess, err := s.start(ctx, StartParams{Main: true, Text: "Continue reviewing"})
	if err != nil || sess.SessionID == "" || sess.SessionID == old {
		t.Fatalf("new main: %q %v", sess.SessionID, err)
	}
	startText, _ := f.lastSend(t)["text"].(string)
	for _, want := range []string{"Keep the project plan", "Review the draft", "Continue reviewing"} {
		if !strings.Contains(startText, want) {
			t.Errorf("new main start missed %q: %q", want, startText)
		}
	}
	if got := todoNow(s, task.ID); got.Origin != sess.SessionID || got.Supervision == nil || got.Supervision.Supervisor != sess.SessionID {
		t.Errorf("open task kept the old supervisor: %+v", got.Supervision)
	}
	if ok, err := st.AlwaysAllowed(ctx, sess.SessionID, []string{"tool:Read"}); err != nil || !ok {
		t.Errorf("remembered grant missing: %v %v", ok, err)
	}
	if from := s.view(ctx, false).MainRotatedFrom; from == nil || from.SessionID != old || from.MachineID != "server" {
		t.Fatalf("archive link missing from new main: %+v", from)
	}
	if _, err := s.clearMain(ctx, sess.SessionID); err != nil || s.view(ctx, false).MainRotatedFrom != nil || s.loadHandoff(ctx).From != "" {
		t.Fatalf("manual clear kept automatic rotation context: %v", err)
	}
}

func TestMainAutoRotateYieldsToInputDuringHistoryRead(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	now := time.Now().UTC().Truncate(time.Second)
	row := idleRotationFixture(t, s, f, now)
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return proto.UserInputIndex{Total: 100}, nil })
	read, finishRead := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.readHooks.beforeCall = func(p DeviceCall) {
		if strings.Contains(string(p.Params), `"user_inputs":true`) {
			close(read)
			<-finishRead
		}
	}
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := s.rotateMainIfIdle(ctx, now, &mainRotationHistory{}); result <- err }()
	select {
	case <-read:
	case <-ctx.Done():
		close(finishRead)
		t.Fatal("rotation did not read the input index")
	}
	params, err := s.SendParams(ctx, SendParams{MachineID: row.MachineID, SessionID: row.SessionID, Params: map[string]any{"text": "A new message"}})
	close(finishRead)
	if err != nil || params["text"] != "A new message" {
		t.Fatalf("concurrent input was not admitted: %v %v", params, err)
	}
	if err := <-result; rotationErrorCode(err) != "busy" || s.settings(ctx).Main != row.SessionID || s.isArchived(row.SessionID) {
		t.Fatalf("rotation did not yield: %v", err)
	}
}

type idleRotationTestStore struct {
	*memStore
	beforeCommit func(context.Context) error
}

func (st *idleRotationTestStore) PutSettings(ctx context.Context, values map[string]any) error {
	if _, rotating := values[mainHandoffKey]; rotating {
		if err := st.beforeCommit(ctx); err != nil {
			return err
		}
	}
	return st.memStore.PutSettings(ctx, values)
}

func TestMainAutoRotateCommitRefusesInputWithNoDelivery(t *testing.T) {
	committing, resume := make(chan struct{}), make(chan struct{})
	writeErr := errors.New("rotation transaction failed")
	st := &idleRotationTestStore{memStore: &memStore{}, beforeCommit: func(ctx context.Context) error {
		close(committing)
		select {
		case <-resume:
			return writeErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	now := time.Now().UTC().Truncate(time.Second)
	row := idleRotationFixture(t, s, f, now)
	row.SetStartedAt(now.Add(-8 * 24 * time.Hour))
	f.setSessions("server", row)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := s.rotateMainIfIdle(ctx, now, &mainRotationHistory{}); result <- err }()
	select {
	case <-committing:
	case <-ctx.Done():
		t.Fatal("rotation did not enter the commit")
	}
	message := SendParams{MachineID: row.MachineID, SessionID: row.SessionID, Params: map[string]any{"text": "Retry me"}}
	_, err := s.SendParams(ctx, message)
	close(resume)
	if rec := httptest.NewRecorder(); err == nil {
		t.Error("input crossed the rotation commit")
	} else {
		apierr.Call(rec, err)
		if rec.Code != http.StatusConflict || rotationErrorCode(err) != "busy" || nodeDelivered(err) != "none" {
			t.Errorf("input refusal = %d %s", rec.Code, rec.Body)
		}
	}
	if err := <-result; !errors.Is(err, writeErr) || s.settings(ctx).Main != row.SessionID || s.isArchived(row.SessionID) || s.loadHandoff(ctx).From != "" {
		t.Fatalf("failed transaction left a partial rotation: %v", err)
	}
	if p, err := s.SendParams(ctx, message); err != nil || p["text"] != "Retry me" {
		t.Fatalf("the same input could not be sent after the failure: %v %v", p, err)
	}
}

func rotationErrorCode(err error) string {
	var refusal *rpc.Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}
