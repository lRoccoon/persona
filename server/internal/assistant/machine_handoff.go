package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	machineHandoffMaxAgents = 50
	machineHandoffWait      = 24 * time.Hour
	machineHandoffAttempt   = 8 * time.Minute
)

var machineHandoffRequestIDPattern = lazyre.New(`^[a-f0-9]{32}$`)

type machineHandoffStore interface {
	PendingMachineHandoffs(context.Context) ([]db.FeedRow, error)
	UpdateMachineHandoff(context.Context, string, json.RawMessage, json.RawMessage, time.Time) (bool, error)
}

var _ machineHandoffStore = (*db.DB)(nil)

func validMachineHandoff(a assistantwire.MachineHandoffRequest) bool {
	if !machineHandoffRequestIDPattern.MatchString(a.RequestID.String()) ||
		a.SourceMachineID == "" || a.TargetMachineID == "" || a.SourceMachineID == a.TargetMachineID ||
		len(a.SessionIds) == 0 || len(a.SessionIds) > machineHandoffMaxAgents {
		return false
	}
	seen := make(map[wireids.SessionID]bool, len(a.SessionIds))
	for _, id := range a.SessionIds {
		if id == "" || len(id) > 256 || strings.TrimSpace(string(id)) != string(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func sameMachineHandoff(a assistantwire.MachineHandoffRequest, job assistantwire.MachineHandoffJob) bool {
	return a.SourceMachineID == job.SourceMachineID && a.TargetMachineID == job.TargetMachineID &&
		slices.EqualFunc(a.SessionIds, job.Items, func(id wireids.SessionID, it assistantwire.MachineHandoffItem) bool {
			return id == it.SessionID
		})
}

func (s *Service) machineHandoffRoutes() {
	s.handle(assistantwire.MachineHandoffRoute, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var a assistantwire.MachineHandoffRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) || !validMachineHandoff(a) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-machine_handoff.invalid"))
			return
		}
		item, status, err := s.enqueueMachineHandoff(r.Context(), a)
		if err != nil {
			apierr.Write(w, status, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(item)
	})
}

func (s *Service) enqueueMachineHandoff(ctx context.Context, a assistantwire.MachineHandoffRequest) (FeedItem, int, error) {
	if _, ok := s.store().(machineHandoffStore); !ok {
		return FeedItem{}, http.StatusServiceUnavailable, i18n.Err("assistant-machine_handoff.unavailable")
	}
	id := assistantwire.MachineHandoffFeedKind + "_" + a.RequestID.String()
	if old, status, err := s.replayMachineHandoff(ctx, id, a); old != nil || err != nil {
		if err != nil {
			return FeedItem{}, status, err
		}
		return *old, 0, nil
	}
	var source, target Device
	for _, device := range s.devices(ctx) {
		switch device.ID {
		case string(a.SourceMachineID):
			source = device
		case string(a.TargetMachineID):
			target = device
		}
	}
	if source.ID == "" || target.ID == "" || s.sameMachine(source.ID, target.ID) || !target.Reachable {
		return FeedItem{}, http.StatusConflict, i18n.Err("assistant-machine_handoff.computers")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return FeedItem{}, http.StatusServiceUnavailable, errTodosUnavailable
	}
	job := assistantwire.MachineHandoffJob{
		SourceMachineID: a.SourceMachineID, TargetMachineID: a.TargetMachineID,
		SourceName: source.Name, TargetName: target.Name,
		Total: len(a.SessionIds), Items: make([]assistantwire.MachineHandoffItem, 0, len(a.SessionIds)),
	}
	for _, sid := range a.SessionIds {
		item := assistantwire.MachineHandoffItem{SessionID: sid, State: assistantwire.MachineHandoffItemStateQueued}
		if row, ok := s.decoratedSession(source.ID, string(sid)); ok {
			item.Title = row.Title
		}
		if todo, ok := s.openTodoOfAgent(source.ID, string(sid)); ok && machineHandoffOwnsAgent(todo, source.ID, string(sid)) {
			item.TodoID, item.Title = wireids.TodoID(todo.ID), cmp.Or(item.Title, todo.Title)
			if !source.Reachable {
				item.State = assistantwire.MachineHandoffItemStateWaitingForSource
			}
		} else {
			item.State, item.Reason = assistantwire.MachineHandoffItemStateFailed, assistantwire.MachineHandoffReasonAgentChanged
		}
		job.Items = append(job.Items, item)
	}
	countMachineHandoff(&job)
	main, err := s.handoffMain(ctx)
	if err != nil {
		s.logf("machine handoff: main conversation: %v", err)
		return FeedItem{}, http.StatusServiceUnavailable, i18n.Err("assistant-machine_handoff.main_unavailable")
	}
	item, fresh, err := s.appendFeedItem(ctx, id, true, main, assistantwire.MachineHandoffFeedKind, "", job, time.Now())
	if err != nil {
		s.logf("machine handoff: enqueue: %v", err)
		return FeedItem{}, http.StatusServiceUnavailable, i18n.Err("assistant-machine_handoff.unavailable")
	}
	if !fresh {
		old, status, err := s.replayMachineHandoff(ctx, id, a)
		if old == nil {
			return FeedItem{}, cmp.Or(status, http.StatusServiceUnavailable), cmp.Or(err, i18n.Err("assistant-machine_handoff.unavailable"))
		}
		item = *old
	}
	select {
	case s.machineHandoffWake <- struct{}{}:
	default:
	}
	return item, 0, nil
}

func (s *Service) replayMachineHandoff(ctx context.Context, id string, a assistantwire.MachineHandoffRequest) (*FeedItem, int, error) {
	item, err := s.feedItem(ctx, id)
	if err != nil {
		return nil, http.StatusServiceUnavailable, i18n.Err("assistant-machine_handoff.unavailable")
	}
	if item == nil {
		return nil, 0, nil
	}
	var job assistantwire.MachineHandoffJob
	if item.Kind != assistantwire.MachineHandoffFeedKind || json.Unmarshal(item.Body, &job) != nil || !sameMachineHandoff(a, job) {
		return nil, http.StatusConflict, i18n.Err("assistant-machine_handoff.request_changed")
	}
	return item, 0, nil
}

func (s *Service) handoffMain(ctx context.Context) (string, error) {
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	// Reserve the main chat on a fresh installation without sending a turn to its model.
	if _, err := s.startMainLocked(ctx, StartParams{}); err != nil {
		return "", err
	}
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	return "", errors.New("main conversation was not saved")
}

// The single-Agent handoff stops every active predecessor of a to-do. A batch selection authorizes moving only
// the Agent named by that row, so a missing, closed or newly shared binding requires a fresh choice.
func machineHandoffOwnsAgent(todo Todo, machine, session string) bool {
	if todo.DoneAt != nil {
		return false
	}
	found := false
	for _, agent := range todo.Agents {
		if !agent.active() {
			continue
		}
		if found || agent.MachineID != machine || agent.SessionID != session {
			return false
		}
		found = true
	}
	return found
}

func countMachineHandoff(job *assistantwire.MachineHandoffJob) {
	job.Moved, job.Failed, job.Unconfirmed = 0, 0, 0
	for _, item := range job.Items {
		switch item.State {
		case assistantwire.MachineHandoffItemStateMoved:
			job.Moved++
		case assistantwire.MachineHandoffItemStateFailed:
			job.Failed++
		case assistantwire.MachineHandoffItemStateUnconfirmed:
			job.Unconfirmed++
		}
	}
	job.State = assistantwire.MachineHandoffStatePending
	if job.Moved+job.Failed+job.Unconfirmed == job.Total {
		job.State = assistantwire.MachineHandoffStateFinished
	}
}

func (s *Service) machineHandoffsLoop(ctx context.Context) {
	st, ok := s.store().(machineHandoffStore)
	if !ok {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		rows, err := st.PendingMachineHandoffs(ctx)
		if err != nil {
			s.logf("machine handoff: load pending: %v", err)
		}
		for _, row := range rows {
			s.advanceMachineHandoff(ctx, st, row)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.machineHandoffWake:
		case <-ticker.C:
		}
	}
}

func (s *Service) advanceMachineHandoff(ctx context.Context, st machineHandoffStore, row db.FeedRow) {
	var job assistantwire.MachineHandoffJob
	if err := json.Unmarshal(row.Body, &job); err != nil {
		s.logf("machine handoff %s: read: %v", row.ID, err)
		return
	}
	sourceID := string(job.SourceMachineID)
	source, known := s.device(ctx, sourceID)
	for i := range job.Items {
		item := &job.Items[i]
		opID := fmt.Sprintf("%s-%d", row.ID, i)
		switch item.State {
		case assistantwire.MachineHandoffItemStateMoving:
			if time.Now().Before(item.AttemptUntil) {
				// An overlapping manager can still own this attempt. Do not start any successor from its row.
				return
			}
			h, err := s.getTodoContextHandoffByOp(ctx, string(item.TodoID), opID)
			if err != nil {
				s.logf("machine handoff %s: reconcile: %v", row.ID, err)
				return
			}
			finishMachineHandoffItem(item, h, "interrupted")
		case assistantwire.MachineHandoffItemStateQueued, assistantwire.MachineHandoffItemStateWaitingForSource:
			sourceUnavailable := !known || !source.Reachable
			if (sourceUnavailable || item.State == assistantwire.MachineHandoffItemStateWaitingForSource) && time.Since(row.At) >= machineHandoffWait {
				item.State, item.Reason = assistantwire.MachineHandoffItemStateFailed, assistantwire.MachineHandoffReasonSourceUnavailable
			} else if sourceUnavailable {
				if item.State == assistantwire.MachineHandoffItemStateQueued {
					item.State = assistantwire.MachineHandoffItemStateWaitingForSource
				} else {
					continue
				}
			} else {
				attempt, cancel := context.WithTimeout(ctx, machineHandoffAttempt)
				item.State, item.AttemptUntil = assistantwire.MachineHandoffItemStateMoving, time.Now().Add(machineHandoffAttempt+time.Minute).UTC()
				if !s.saveMachineHandoffStep(ctx, st, &row, &job) {
					cancel()
					return
				}
				h, _, code, err := s.executeOwnerTodoHandoff(ownerStart(attempt), string(item.TodoID), todoHandoffPostRequest{
					OperationID: opID, Machine: string(job.TargetMachineID),
					expectedSource: SessionRef{MachineID: sourceID, SessionID: string(item.SessionID)},
				})
				cancel()
				if err != nil {
					s.logf("machine handoff %s item %d: %v", row.ID, i, err)
				}
				finishMachineHandoffItem(item, h, code)
			}
		default:
			continue
		}
		if !s.saveMachineHandoffStep(ctx, st, &row, &job) {
			return
		}
	}
}

func finishMachineHandoffItem(item *assistantwire.MachineHandoffItem, h *TodoContextHandoff, code string) {
	item.AttemptUntil = time.Time{}
	if h != nil && h.DeliveryStatus == handoffDeliveryAccepted {
		item.State, item.TargetSessionID = assistantwire.MachineHandoffItemStateMoved, wireids.SessionID(h.TargetSession)
		return
	}
	if code == "prior_unconfirmed" || code == "interrupted" && h == nil ||
		h != nil && h.DeliveryStatus != handoffDeliveryRejected {
		item.State = assistantwire.MachineHandoffItemStateUnconfirmed
		return
	}
	item.State = assistantwire.MachineHandoffItemStateFailed
	switch code {
	case "source_changed", "todo_not_found":
		item.Reason = assistantwire.MachineHandoffReasonAgentChanged
	case "unresolved_approval", "handoff_in_progress", "handoff_blocked":
		item.Reason = assistantwire.MachineHandoffReasonAgentNeedsAttention
	case "workspace_not_quiescent":
		item.Reason = assistantwire.MachineHandoffReasonSourceUnavailable
	case "missing_workspace", "invalid_workspace", "workspace_unavailable":
		item.Reason = assistantwire.MachineHandoffReasonWorkspaceUnavailable
	case "machine_offline", "unknown_machine", "launcher_out_of_scope", "invalid_launcher", "launcher_unavailable", "readonly_unsupported", "unsupported_launch_modes", "launcher_unhealthy":
		item.Reason = assistantwire.MachineHandoffReasonTargetUnavailable
	default:
		item.Reason = assistantwire.MachineHandoffReasonStartFailed
	}
}

func (s *Service) saveMachineHandoffStep(ctx context.Context, st machineHandoffStore, row *db.FeedRow, job *assistantwire.MachineHandoffJob) bool {
	countMachineHandoff(job)
	next, err := json.Marshal(job)
	if err != nil {
		s.logf("machine handoff %s: encode: %v", row.ID, err)
		return false
	}
	ok, err := st.UpdateMachineHandoff(ctx, row.ID, row.Body, next, time.Now().UTC())
	if err != nil {
		s.logf("machine handoff %s: update: %v", row.ID, err)
		return false
	}
	if ok {
		row.Body = next
		s.broadcastFeedItem(ctx, row.Conversation, FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Body: next})
	}
	return ok
}
