// Package undeliveredbg holds the kept-message refusal parsing, background-task blocker wording,
// transcript landing checks, and stop-background-and-send HTTP handler shared by assistant undelivered queues.
//
//persona:layer application
package undeliveredbg

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const maxBackgroundListed = 3

// StopOps connects HandleStopAndSend to the assistant service's undelivered book and node RPC transport.
type StopOps interface {
	BeginStop(ctx context.Context, sid, mid string) (machine string, status int, err error)
	EndStop(sid string)
	CallStop(ctx context.Context, machine string, params assistantwire.StopBackgroundTasksParams) (assistantwire.StopBackgroundTasksResult, error)
	FinishStop(ctx context.Context, sid, mid string, stopped []string, now time.Time) error
	AfterStop(ctx context.Context)
	Logf(format string, args ...any)
}

// WakeWait reports whether a waiting kept message should wake on a session-list update and returns its updated
// (waitCompaction, waitBackground, nextAt, woke) state.
func WakeWait(waitIdle, waitBackground, waitCompaction, inDoubt bool, state, machine, rowStatus, rowMachine string, compacting, bgRunning bool, nextAt, now time.Time) (bool, bool, time.Time, bool) {
	if (waitIdle && rowStatus == proto.StatusWorking) || (waitBackground && (rowStatus == proto.StatusWorking || bgRunning)) || (waitCompaction && compacting) {
		return waitCompaction, waitBackground, nextAt, false
	}
	if state != proto.UndeliveredWaiting || inDoubt || machine != rowMachine {
		return waitCompaction, waitBackground, nextAt, false
	}
	if waitCompaction {
		if nextAt.After(now) {
			nextAt = now
		}
		return false, waitBackground, nextAt, true
	}
	if waitBackground {
		if nextAt.After(now) {
			nextAt = now
		}
		return waitCompaction, false, nextAt, true
	}
	if nextAt.After(now) {
		return waitCompaction, waitBackground, now, true
	}
	return waitCompaction, waitBackground, nextAt, false
}

// HandleHeldAction dispatches Retry or Delete on a held Agent message (#10661).
func HandleHeldAction(w http.ResponseWriter, r *http.Request, act func(context.Context, string, string) (bool, error), sid, mid string) bool {
	if act == nil || r.Header.Get(assistantwire.PersonHeader) != "1" {
		return false
	}
	found, err := act(r.Context(), sid, mid)
	switch {
	case !found:
		return false
	case err != nil:
		apierr.Call(w, err)
	default:
		apierr.WriteJSON(w, assistantwire.UndeliveredStopResult{OK: true})
	}
	return true
}

// FilterParams copies only the message fields kept for retry and enforces maxBytes.
func FilterParams(raw map[string]any, maxBytes int, badReqCode string) (map[string]any, error) {
	params := map[string]any{}
	for _, k := range []string{"text", "images", "launcher", "model", "effort", "client_msg_id", "public"} {
		if v, ok := raw[k]; ok {
			params[k] = v
		}
	}
	if b, err := json.Marshal(params); err != nil || len(b) > maxBytes {
		return nil, &rpc.Error{Code: badReqCode, Message: "the message is too big to keep"}
	}
	return params, nil
}

// Reason is the localized status line for a kept message's refusal code.
func Reason(lang i18n.Lang, code string) string {
	switch code {
	case "machine_offline", "node_closed":
		return i18n.T(lang, "assistant-undelivered.computer_away")
	case assistantwire.CodeConversationBusy:
		return i18n.T(lang, "assistant-undelivered.busy")
	case assistantwire.CodeConversationCompacting:
		return i18n.T(lang, "assistant-undelivered.compacting")
	default:
		return i18n.T(lang, "assistant-undelivered.not_started")
	}
}

func formatDuration(lang i18n.Lang, d time.Duration) string {
	if d < time.Minute {
		return i18n.T(lang, "assistant-undelivered.duration_under_minute")
	}
	mins := int(d / time.Minute)
	if mins < 60 {
		return i18n.T(lang, "assistant-undelivered.duration_minutes", i18n.Args{"count": mins})
	}
	hours, rem := mins/60, mins%60
	if rem == 0 {
		return i18n.T(lang, "assistant-undelivered.duration_hours", i18n.Args{"count": hours})
	}
	return i18n.T(lang, "assistant-undelivered.duration_hours_minutes", i18n.Args{"hours": hours, "minutes": rem})
}

// BackgroundTasksReason formats the hub-produced queued reason shown on kept messages
// (including on older mobile apps that only render UndeliveredMessage.Error), naming each
// blocking background task and how long it has been running.
func BackgroundTasksReason(lang i18n.Lang, tasks []proto.BlockingBackgroundTask, count int, now time.Time) string {
	total := max(count, len(tasks))
	if total <= 0 {
		return i18n.T(lang, "assistant-undelivered.busy")
	}
	if len(tasks) == 0 {
		return i18n.T(lang, "assistant-undelivered.background_tasks_no_desc", i18n.Args{"count": total})
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sep := i18n.T(lang, "assistant-undelivered.background_tasks_sep")
	limit := min(len(tasks), maxBackgroundListed)
	parts := make([]string, 0, limit+1)
	for _, t := range tasks[:limit] {
		desc := strings.TrimSpace(t.Description)
		if desc == "" {
			desc = i18n.T(lang, "assistant-undelivered.background_task_unnamed")
		}
		if !t.StartedAt.IsZero() {
			desc = i18n.T(lang, "assistant-undelivered.background_task_running", i18n.Args{
				"task":     desc,
				"duration": formatDuration(lang, max(now.Sub(t.StartedAt), 0)),
			})
		}
		parts = append(parts, desc)
	}
	if extra := total - limit; extra > 0 {
		parts = append(parts, i18n.T(lang, "assistant-undelivered.background_tasks_more", i18n.Args{"count": extra}))
	}
	return i18n.T(lang, "assistant-undelivered.background_tasks", i18n.Args{
		"count": total,
		"tasks": strings.Join(parts, sep),
	})
}

// SeenState encodes a session row's status, compaction, and background-task presence for change detection.
func SeenState(status string, compacting, bgRunning bool) string {
	state := status
	if compacting {
		state += "\x00compacting"
	}
	if bgRunning {
		state += "\x00bg"
	}
	return state
}

// ErrCode extracts the RPC error code from err, or "".
func ErrCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// ErrReason extracts the flat "reason" string from an RPC error's JSON data, or "".
func ErrReason(err error) string {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return ""
	}
	var data struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(re.Data, &data) != nil {
		return ""
	}
	return data.Reason
}

// ErrBackgroundTasks decodes a background-task-only busy refusal's blocker metadata.
func ErrBackgroundTasks(err error) (proto.UndeliveredBlocker, []proto.BlockingBackgroundTask, int) {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return "", nil, 0
	}
	var data struct {
		Reason               assistantwire.BusyReason       `json:"reason"`
		BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
		BackgroundTasksCount int                            `json:"background_tasks_count"`
	}
	if json.Unmarshal(re.Data, &data) != nil || data.Reason != assistantwire.BusyReasonBackgroundTasks {
		return "", nil, 0
	}
	return proto.UndeliveredBlockerBackgroundTasks, data.BackgroundTasks, max(data.BackgroundTasksCount, len(data.BackgroundTasks))
}

// Gone reports whether the target conversation will never accept the message (#17176).
func Gone(err error, codeNotFound, codeBadRequest string) bool {
	code := ErrCode(err)
	return code == "conversation_deleted" || code == codeNotFound || code == codeBadRequest || strings.Contains(err.Error(), "is gone")
}

// GoneMessage returns the localized failure text when Gone(err) is true.
func GoneMessage(lang i18n.Lang, err error) string {
	if ErrReason(err) == proto.NotFoundSessionUnreadable {
		return i18n.T(lang, "assistant-undelivered.unreadable")
	}
	return i18n.T(lang, "assistant-undelivered.gone")
}

// StopUnsupported reports whether err indicates an older node lacking assistant.stop_background_tasks.
func StopUnsupported(err error) bool {
	if err == nil {
		return false
	}
	code := ErrCode(err)
	if code == "unknown_method" || code == "method_not_found" || code == "unsupported" {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "unknown method")
}

// MessageLanded checks whether a kept message already appears in recent transcript items.
func MessageLanded(items []proto.Item, msgID, text string, tried time.Time, slack time.Duration, words func(string) string) bool {
	want := words(text)
	for _, it := range items {
		if it.Role != "user" {
			continue
		}
		if it.ClientMsgID == msgID {
			return true
		}
		if want != "" && it.ClientMsgID == "" && !it.TS.IsZero() && !it.TS.Before(tried.Add(-slack)) && strings.Contains(words(it.Text), want) {
			return true
		}
	}
	return false
}

// CheckStopEligible validates whether a kept message can accept stop-background-and-send, returning the HTTP error if not.
func CheckStopEligible(lang i18n.Lang, sending, found, signedOut, blocked bool) (int, error) {
	switch {
	case sending:
		return http.StatusConflict, errors.New(i18n.T(lang, "assistant-undelivered.sending_now"))
	case !found:
		return http.StatusNotFound, errors.New("no such message")
	case signedOut:
		return http.StatusConflict, i18n.Err("undelivered.signed_out")
	case !blocked:
		return http.StatusConflict, errors.New(i18n.T(lang, "assistant-undelivered.not_background_blocked"))
	default:
		return 0, nil
	}
}

// HandleStopAndSend executes POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/stop-background-and-send.
func HandleStopAndSend(w http.ResponseWriter, r *http.Request, lang i18n.Lang, sid, mid string, ops StopOps) {
	machine, status, err := ops.BeginStop(r.Context(), sid, mid)
	if err != nil {
		apierr.Write(w, status, err)
		return
	}
	released := false
	defer func() {
		if !released {
			ops.EndStop(sid)
		}
	}()
	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	stopRes, err := ops.CallStop(callCtx, machine, assistantwire.StopBackgroundTasksParams{
		Session: wireids.SessionID(sid),
		Lang:    string(lang),
	})
	if err != nil {
		if StopUnsupported(err) {
			apierr.Write(w, http.StatusConflict, errors.New(i18n.T(lang, "assistant-undelivered.stop_background_unsupported")))
			return
		}
		apierr.Call(w, err)
		return
	}
	saveErr := ops.FinishStop(context.WithoutCancel(r.Context()), sid, mid, stopRes.StoppedTasks, time.Now().UTC())
	released = true
	if saveErr != nil {
		ops.Logf("undelivered: stop-background-and-send for %s is not saved: %v", sid, saveErr)
		apierr.Write(w, http.StatusInternalServerError, errors.New(i18n.T(lang, "assistant-undelivered.not_saved")))
		return
	}
	ops.AfterStop(context.WithoutCancel(r.Context()))
	apierr.WriteJSON(w, assistantwire.UndeliveredStopResult{OK: true, StoppedTasks: len(stopRes.StoppedTasks)})
}

// HandleRetry serves POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry.
func HandleRetry(w http.ResponseWriter, r *http.Request, lang i18n.Lang, sid, mid string, retry func(context.Context, string, string) (found, signedOut bool, err error), fallback func() bool, after func(context.Context), logf func(string, ...any)) {
	found, signedOut, err := retry(r.Context(), sid, mid)
	if signedOut {
		apierr.Write(w, http.StatusConflict, i18n.Err("undelivered.signed_out"))
		return
	}
	if !found {
		if fallback() {
			return
		}
		apierr.Write(w, http.StatusNotFound, errors.New("no such message"))
		return
	}
	if err != nil {
		logf("undelivered: Retry of a kept message to %s is not saved: %v", sid, err)
		apierr.Write(w, http.StatusInternalServerError, errors.New(i18n.T(lang, "assistant-undelivered.not_saved")))
		return
	}
	after(context.WithoutCancel(r.Context()))
	apierr.WriteJSON(w, assistantwire.UndeliveredStopResult{OK: true})
}

// HandleDelete serves DELETE /api/v1/assistant/conversations/{id}/undelivered/{msg}.
func HandleDelete(w http.ResponseWriter, r *http.Request, lang i18n.Lang, sid, mid string, sending func(string) bool, drop func(string, string) (string, bool), fallback func() bool, after func(context.Context, string)) {
	if sending(sid) {
		apierr.Write(w, http.StatusConflict, errors.New(i18n.T(lang, "assistant-undelivered.sending_now")))
		return
	}
	machine, dropped := drop(sid, mid)
	if !dropped {
		if fallback() {
			return
		}
		apierr.Write(w, http.StatusNotFound, errors.New("no such message"))
		return
	}
	after(context.WithoutCancel(r.Context()), machine)
	apierr.WriteJSON(w, assistantwire.UndeliveredStopResult{OK: true})
}
