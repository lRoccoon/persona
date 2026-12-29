package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type interactiveTurnInput struct {
	MainVersion string                 `json:"main_version,omitempty"`
	Start       *appConversationStart  `json:"start,omitempty"`
	Workspace   *db.ExtensionTurnInput `json:"workspace,omitempty"`
	Handoff     *queuedInboxHandoff    `json:"handoff,omitempty"`
	Lang        i18n.Lang              `json:"lang,omitempty"`
}

// interactiveTurnResult is the outcome stored for a queued turn and exposed on its receipt.
type interactiveTurnResult struct {
	Session      *proto.Session `json:"session,omitempty"`
	LauncherNote string         `json:"launcher_note,omitempty"`
	Error        map[string]any `json:"error,omitempty"`
}

type interactiveTurnReply struct {
	interactiveTurnResult
	ID     string      `json:"operation_id"`
	State  string      `json:"state"`
	Target *SessionRef `json:"target,omitempty"`
}

func (s *Service) admitInteractiveTurn(w http.ResponseWriter, r *http.Request, id string, input interactiveTurnInput) bool {
	st, ok := s.store().(startops.InteractiveStore)
	if !ok {
		return false
	}
	digestInput := input
	digestInput.Handoff = input.Handoff.WithoutReviewGeneration()
	startMain := input.Start != nil && input.Start.Start.Main
	if startMain {
		v, ok := s.savedSettings(r.Context())
		if !ok {
			apierr.Call(w, errAssistantSettingsUnread)
			return true
		}
		input.MainVersion = v.mainSelection().Version()
	}
	input.Lang = i18n.From(r.Context()).Or(i18n.FromRequest(r))
	turn, err := startops.NewTurn(id, input, digestInput, input.Handoff, startMain)
	if err != nil {
		apierr.Call(w, err)
		return true
	}
	startops.AdmitTurn(w, r, st, turn, s.interactiveTurnWake, s.interactiveTurnTiming, writeInteractiveTurn)
	return true
}

func (s *Service) readInteractiveTurn(w http.ResponseWriter, r *http.Request) {
	st, _ := s.store().(startops.InteractiveStore)
	startops.ReadTurn(w, r, st, writeInteractiveTurn)
}

func writeInteractiveTurn(w http.ResponseWriter, row *db.AssistantTurn, status int) {
	reply := interactiveTurnReply{ID: row.ID, State: row.State, Target: startops.TurnReceiptTarget(row)}
	_ = json.Unmarshal(row.Result, &reply.interactiveTurnResult)
	startops.WriteTurnJSON(w, status, reply)
}

func (s *Service) interactiveTurnsLoop(ctx context.Context) {
	startops.RunInteractiveTurns(ctx, func() startops.InteractiveStore {
		store, _ := s.store().(startops.InteractiveStore)
		return store
	}, s.interactiveTurnWake, s.runInteractiveTurn, s.logf)
}

func (s *Service) workspaceTurns() startops.WorkspaceTurns {
	store, _ := s.store().(startops.WorkspaceStore)
	return startops.NewWorkspaceTurns(store, func(ctx context.Context) (string, string) {
		return s.settings(ctx).MachineID, s.launcherNow(ctx)
	}, s.models().AssistantLaunchers, newGuestSessionID, s.interactiveTurnWake)
}

func (s *Service) runInteractiveTurn(ctx context.Context, st startops.InteractiveStore, row db.AssistantTurn) {
	var in interactiveTurnInput
	var result interactiveTurnResult
	state, delay := "done", time.Duration(0)
	if err := json.Unmarshal(row.Input, &in); err != nil {
		state, result = "failed", s.interactiveTurnError(ctx, in, err)
	} else {
		call, cancel := context.WithTimeout(i18n.With(ctx, in.Lang), startops.DefaultExecTimeout)
		state, result, delay = s.executeInteractiveTurn(call, row, in)
		cancel()
	}
	startops.SettleTurn(ctx, st, row, state, result, delay, s.logf)
}

func (s *Service) executeInteractiveTurn(ctx context.Context, row db.AssistantTurn, in interactiveTurnInput) (string, interactiveTurnResult, time.Duration) {
	var result interactiveTurnResult
	if len(row.Result) != 0 {
		if err := json.Unmarshal(row.Result, &result); err != nil || result.Session == nil || !validSessionID(result.Session.SessionID) || result.Session.MachineID == "" || (in.Start == nil && in.Handoff == nil) {
			return "unknown", interactiveTurnResult{}, 0
		}
		if in.Start != nil {
			return "done", result, 0
		}
		started := time.Now()
		err := s.completeQueuedInboxHandoff(ctx, *in.Handoff, row.ID, result.Session)
		s.interactiveTurnTiming("record_handoff", result.Session.Launcher, started, err)
		if err == nil {
			return "done", result, 0
		}
		if errors.Is(err, errStaleInboxTurn) || errors.Is(err, record.ErrSuggestionStale) {
			return "failed", s.interactiveTurnError(ctx, in, err), 0
		}
		return "recording", result, 5 * time.Second // delivery is already confirmed, only retry the record
	}
	var err error
	switch {
	case in.Start != nil || in.Workspace != nil:
		if in.Workspace != nil {
			params, err := s.workspaceTurns().Prepare(ctx, *in.Workspace, row.ID)
			if err != nil {
				return "failed", s.interactiveTurnError(ctx, in, err), 0
			}
			in.Start = &appConversationStart{Start: params, Device: wireids.DeviceID(row.DeviceID)}
		} else {
			// This ID belongs only to the queue and the first transcript line.
			in.Start.Start.ClientMsgID = row.ID
			if in.Start.Start.Main { // an older row without a selection cannot replace the current main
				ctx = mainchat.WithVersion(ctx, in.MainVersion)
			}
		}
		call, attempt := startops.Track(ctx, nil)
		started, launchErr := s.launchAppConversation(call, *in.Start)
		if launchErr != nil {
			return attempt.TurnFailure(launchErr), s.interactiveTurnError(ctx, in, launchErr), 0
		}
		if in.Workspace != nil && (started.Session.MachineID != in.Workspace.Root.MachineID || started.Session.SessionID != in.Workspace.Root.SessionID) {
			return "unknown", s.interactiveTurnError(ctx, in, startops.ErrWorkspaceStartUnavailable), 0
		}
		result = interactiveTurnResult{Session: &started.Session, LauncherNote: started.LauncherNote}
	case in.Handoff != nil:
		result, err = s.deliverQueuedInboxHandoff(ctx, *in.Handoff, row.ID, wireids.DeviceID(row.DeviceID))
	default:
		err = errors.New("missing assistant turn input")
	}
	if err != nil {
		if startResultUnknown(err) || nodeMayHaveTaken(err) || relayInDoubt(err) {
			return "unknown", s.interactiveTurnError(ctx, in, err), 0
		}
		return "failed", s.interactiveTurnError(ctx, in, err), 0
	}
	if result.Session == nil || !validSessionID(result.Session.SessionID) || result.Session.MachineID == "" {
		return "unknown", interactiveTurnResult{}, 0
	}
	if in.Handoff != nil {
		return "recording", result, 0
	}
	return "done", result, 0
}

func (s *Service) interactiveTurnError(ctx context.Context, in interactiveTurnInput, err error) interactiveTurnResult {
	lang := in.Lang.Or(i18n.From(ctx))
	var handoffMachine, workspaceMachine, startMachine, name string
	if in.Handoff != nil && in.Handoff.Session != nil {
		handoffMachine = in.Handoff.Session.MachineID
	}
	if in.Workspace != nil {
		workspaceMachine = in.Workspace.Root.MachineID
	}
	if in.Start != nil {
		startMachine = in.Start.Start.MachineID
	}
	var cfg Settings
	if in.Start != nil || in.Handoff != nil {
		cfg = s.settings(ctx)
	}
	machineID := startops.TurnTargetMachine(in.Handoff != nil && in.Handoff.Main, in.Start != nil && in.Start.Start.Main,
		handoffMachine, workspaceMachine, startMachine, cfg.mainRouteMachine(), cfg.MachineID)
	// Fleet summaries can fall back to the computer's ID when it has no name.
	if m, ok := s.fleetMachine(machineID); ok && m.Name != m.ID && m.Name != machineID {
		name = m.Name
	}
	explicitStatus := 0
	if refused, ok := errors.AsType[*models.PickError](err); ok {
		explicitStatus, err = refused.Status, refused.Err
	} else if errors.Is(err, errStaleInboxTurn) || errors.Is(err, record.ErrSuggestionStale) {
		explicitStatus = http.StatusConflict
	}
	return interactiveTurnResult{Error: startops.TurnErrorBody(lang, name, explicitStatus, err)}
}

func (s *Service) interactiveTurnTiming(phase, launcher string, started time.Time, err error) {
	s.logf("assistant_turn_timing phase=%s launcher=%q elapsed_ms=%d ok=%t", phase, launcher, time.Since(started).Milliseconds(), err == nil)
}
