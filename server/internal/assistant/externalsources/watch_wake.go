package externalsources

import (
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// WatchInCooldown reports whether watch is still within its configured cooldown window at now.
func WatchInCooldown(watch w.ExternalWatch, now time.Time) bool {
	return watch.CooldownSeconds > 0 && !watch.LastTriggeredAt.IsZero() &&
		now.Before(watch.LastTriggeredAt.Add(time.Duration(watch.CooldownSeconds)*time.Second))
}

// WatchWakeTarget returns the destination machine and session for a wake watch rule, and whether
// the rule explicitly targets a session (which must not fall back to opening a new conversation).
func WatchWakeTarget(watch w.ExternalWatch, fallbackMachine string) (machine, session string, explicit bool) {
	if watch.TargetSessionID != "" {
		machine = string(watch.TargetMachineID)
		session = string(watch.TargetSessionID)
		explicit = true
	} else {
		machine = string(watch.MachineID)
		session = string(watch.SessionID)
	}
	if machine == "" {
		machine = fallbackMachine
	}
	return machine, session, explicit
}

// WatchWakeSendParams returns the device RPC method and payload for delivering rendered wake text
// to an existing coding Agent session or assistant conversation.
func WatchWakeSendParams(session, rendered, key string, coding bool) (method string, params map[string]any) {
	params = map[string]any{
		"session_id":    session,
		"text":          rendered,
		"client_msg_id": key,
	}
	if coding {
		return w.DeviceSessionSendOnce, params
	}
	params["resume_only"] = true
	return w.DeviceAssistantSend, params
}

// ClassifyWatchWakeError decides how a failed send into an existing session settles:
// - handled=false allows falling back to a new conversation (never for explicit targets or coding sessions).
// - queueRelay=true queues the message for an assistant conversation paused on safetyrefusal.ErrWaits.
// - clearWake=true takes back the external watch wake mark this send put on session.
func ClassifyWatchWakeError(watchID w.ExternalWatchID, session string, explicit, coding, unknown bool, err error) (handled, queueRelay, clearWake bool, logMsg string, outErr error) {
	if err == nil {
		return true, false, false, "", nil
	}
	id := shortWatchID(session)
	if coding {
		if unknown {
			return true, false, false, fmt.Sprintf("inbox: external watch %s wake into %s uncertain: %v", watchID, id, err), nil
		}
		return true, false, false, fmt.Sprintf("inbox: external watch %s target session %s unavailable (%v); not opening a new conversation", watchID, id, err), err
	}
	switch {
	case errors.Is(err, safetyrefusal.ErrWaits):
		return true, true, true, "", nil
	case !schedule.TaskSourceDefinitelyUnsent(err, session):
		// A bare delivered:"none" is not enough: a deadline can carry it without proof that the node took nothing.
		if (errors.Is(err, rpc.ErrNotSent) || buswire.NotDispatched(err) || scheduledrun.IsBusyRefusal(err)) && !unknown {
			return true, false, true, "", err
		}
		// Ambiguous delivery after the hit was durably claimed: do not risk opening a duplicate conversation.
		return true, false, false, fmt.Sprintf("inbox: external watch %s wake into %s uncertain: %v", watchID, id, err), nil
	}
	if explicit {
		return true, false, true, fmt.Sprintf("inbox: external watch %s target session %s unavailable (%v); not opening a new conversation", watchID, id, err), err
	}
	return false, false, true, fmt.Sprintf("inbox: external watch %s originating chat %s unavailable (%v); opening a new conversation", watchID, id, err), nil
}

func shortWatchID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
