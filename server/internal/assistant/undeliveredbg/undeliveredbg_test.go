package undeliveredbg

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestBackgroundTasksReasonAllLanguagesAndDurations(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		lang  i18n.Lang
		tasks []proto.BlockingBackgroundTask
		count int
		want  []string
	}{
		{
			lang:  i18n.En,
			tasks: []proto.BlockingBackgroundTask{{Description: "sleep 4200", StartedAt: now.Add(-12 * time.Minute)}},
			count: 1,
			want:  []string{"1 background task", "sleep 4200", "12 min", "when it ends"},
		},
		{
			lang:  i18n.ZhHans,
			tasks: []proto.BlockingBackgroundTask{{Description: "sleep 4200", StartedAt: now.Add(-12 * time.Minute)}},
			count: 1,
			want:  []string{"1 个后台任务", "sleep 4200", "12 分钟", "结束后自动发送"},
		},
		{
			lang:  i18n.Ja,
			tasks: []proto.BlockingBackgroundTask{{Description: "sleep 4200", StartedAt: now.Add(-12 * time.Minute)}},
			count: 1,
			want:  []string{"バックグラウンドタスク 1 件", "sleep 4200", "12分"},
		},
		{
			lang: i18n.En,
			tasks: []proto.BlockingBackgroundTask{
				{Description: "build", StartedAt: now.Add(-75 * time.Minute)},
				{Description: "tail logs", StartedAt: now.Add(-20 * time.Second)},
				{Description: "", StartedAt: now.Add(-2 * time.Hour)},
				{Description: "extra task"},
			},
			count: 4,
			want:  []string{"4 background tasks", "build, running 1 hr 15 min", "tail logs, running <1 min", "background task, running 2 hr", "+1 more"},
		},
		{
			lang:  i18n.En,
			tasks: nil,
			count: 2,
			want:  []string{"Waiting for 2 background tasks — will send when they end"},
		},
	}
	for _, tc := range cases {
		got := BackgroundTasksReason(tc.lang, tc.tasks, tc.count, now)
		for _, sub := range tc.want {
			if !strings.Contains(got, sub) {
				t.Errorf("lang=%s got=%q, want substring %q", tc.lang, got, sub)
			}
		}
	}
}

func TestErrBackgroundTasksAndStopUnsupported(t *testing.T) {
	started := time.Date(2026, 12, 7, 11, 45, 0, 0, time.UTC)
	raw, _ := json.Marshal(map[string]any{
		"reason":                 assistantwire.BusyReasonBackgroundTasks,
		"background_tasks_count": 2,
		"background_tasks":       []proto.BlockingBackgroundTask{{Description: "watch", StartedAt: started}},
	})
	blocker, tasks, count := ErrBackgroundTasks(&rpc.Error{Code: assistantwire.CodeConversationBusy, Data: raw})
	if blocker != proto.UndeliveredBlockerBackgroundTasks || count != 2 || len(tasks) != 1 || tasks[0].Description != "watch" || !tasks[0].StartedAt.Equal(started) {
		t.Fatalf("got (%q, %+v, %d)", blocker, tasks, count)
	}
	turnRaw, _ := json.Marshal(map[string]any{"reason": assistantwire.BusyReasonTurn})
	if b, _, _ := ErrBackgroundTasks(&rpc.Error{Code: assistantwire.CodeConversationBusy, Data: turnRaw}); b != "" {
		t.Fatalf("turn refusal decoded as blocker %q", b)
	}
	if !StopUnsupported(errors.New("unknown method assistant.stop_background_tasks")) {
		t.Fatal("expected unknown method to be StopUnsupported")
	}
	if StopUnsupported(&rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy"}) {
		t.Fatal("busy refusal must not be StopUnsupported")
	}
}

type fakeStopOps struct {
	beginMachine string
	beginStatus  int
	beginErr     error
	callRes      assistantwire.StopBackgroundTasksResult
	callErr      error
	finishErr    error
	ended        bool
	after        bool
	finishedWith []string
}

func (f *fakeStopOps) BeginStop(context.Context, string, string) (string, int, error) {
	return f.beginMachine, f.beginStatus, f.beginErr
}
func (f *fakeStopOps) EndStop(string) { f.ended = true }
func (f *fakeStopOps) CallStop(context.Context, string, assistantwire.StopBackgroundTasksParams) (assistantwire.StopBackgroundTasksResult, error) {
	return f.callRes, f.callErr
}
func (f *fakeStopOps) FinishStop(_ context.Context, _, _ string, stopped []string, _ time.Time) error {
	f.finishedWith = stopped
	return f.finishErr
}
func (f *fakeStopOps) AfterStop(context.Context) { f.after = true }
func (f *fakeStopOps) Logf(string, ...any)       {}

func TestHandleStopAndSend(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		ops := &fakeStopOps{beginMachine: "server", callRes: assistantwire.StopBackgroundTasksResult{StoppedTasks: []string{"sleep 4200"}}}
		rec := httptest.NewRecorder()
		HandleStopAndSend(rec, httptest.NewRequest(http.MethodPost, "/", nil), i18n.En, "conv1", "m1", ops)
		if rec.Code != http.StatusOK || !ops.after || len(ops.finishedWith) != 1 || ops.finishedWith[0] != "sleep 4200" {
			t.Fatalf("status=%d body=%s ops=%+v", rec.Code, rec.Body, ops)
		}
	})

	t.Run("older_node_returns_409_update_hint", func(t *testing.T) {
		ops := &fakeStopOps{beginMachine: "server", callErr: errors.New("unknown method assistant.stop_background_tasks")}
		rec := httptest.NewRecorder()
		HandleStopAndSend(rec, httptest.NewRequest(http.MethodPost, "/", nil), i18n.En, "conv1", "m1", ops)
		if rec.Code != http.StatusConflict || !ops.ended || !strings.Contains(rec.Body.String(), "Update Persona Link") {
			t.Fatalf("status=%d body=%s ended=%v", rec.Code, rec.Body, ops.ended)
		}
	})

	t.Run("begin_conflict_short_circuits", func(t *testing.T) {
		ops := &fakeStopOps{beginStatus: http.StatusConflict, beginErr: errors.New("not blocked")}
		rec := httptest.NewRecorder()
		HandleStopAndSend(rec, httptest.NewRequest(http.MethodPost, "/", nil), i18n.En, "conv1", "m1", ops)
		if rec.Code != http.StatusConflict || ops.ended || ops.after {
			t.Fatalf("status=%d ended=%v after=%v", rec.Code, ops.ended, ops.after)
		}
	})
}
