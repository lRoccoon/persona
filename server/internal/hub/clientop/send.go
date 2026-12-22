package clientop

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// KeepableConflictCode reports whether a 409 send refusal should be handed to assistant.keep_undelivered so the
// owner's message is retained safely rather than dropped on the floor (busy, compacting, or Antigravity sign-in
// required; #10194, #33481).
func KeepableConflictCode(status int, code string) bool {
	if status != http.StatusConflict {
		return false
	}
	return code == assistantwire.CodeConversationBusy ||
		code == assistantwire.CodeConversationCompacting ||
		proto.IsAgySignInRefusal(code)
}

// KeepLauncher extracts the launcher name from a refused send's JSON error body, falling back to the kept message's
// own launcher param when present.
func KeepLauncher(errBody []byte, msg map[string]any) string {
	if len(errBody) > 0 {
		var detail struct {
			Launcher string `json:"launcher"`
		}
		if json.Unmarshal(errBody, &detail) == nil {
			if l := strings.TrimSpace(detail.Launcher); l != "" {
				return l
			}
		}
	}
	if l, _ := msg["launcher"].(string); strings.TrimSpace(l) != "" {
		return strings.TrimSpace(l)
	}
	return ""
}

// ParseBackgroundTasksBlocker decodes background-task blocker metadata from a 409 conversation_busy body.
func ParseBackgroundTasksBlocker(body []byte) (proto.UndeliveredBlocker, []proto.BlockingBackgroundTask, int) {
	if len(body) == 0 {
		return "", nil, 0
	}
	var detail struct {
		Reason               assistantwire.BusyReason       `json:"reason"`
		BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
		BackgroundTasksCount int                            `json:"background_tasks_count"`
	}
	if json.Unmarshal(body, &detail) != nil || detail.Reason != assistantwire.BusyReasonBackgroundTasks {
		return "", nil, 0
	}
	return proto.UndeliveredBlockerBackgroundTasks, detail.BackgroundTasks, max(detail.BackgroundTasksCount, len(detail.BackgroundTasks))
}

// switchSendWait is how long the hub waits for a message carrying out a launcher switch: the node's checks before the
// quit take at most a minute and the rest at most five (node/launcher_switch.go switchProbeWait, switchBudget); a
// switch to the other engine also builds its handoff before the quit and takes five and a half minutes after it
// (node/engine_switch.go engineSwitchBudget, #5054).
const switchSendWait = 8 * time.Minute

// SendWait is how long the hub waits for the node to take message p to session s (as listed; zero when not): 90
// seconds; 5 minutes for one that is starting or not running (a resume, node's claudeStartWait, #1396); switchSendWait
// for the user's message that carries out a switch to another launcher (apply_switch): it quits the agent and starts
// it again, and brings it back on its own launcher when that fails. Decided by the request, not the cached row, which
// may not show a switch picked a moment ago. A live terminal Claude send may resume on an updated provider too.
func SendWait(p map[string]any, s proto.Session) time.Duration {
	if apply, _ := p["apply_switch"].(bool); apply {
		return switchSendWait
	}
	if s.Starting || s.Status == proto.StatusOffline {
		return 5 * time.Minute
	}
	if s.CanRefreshTerminalLauncher() {
		return proto.LauncherRefreshSendWait
	}
	return 90 * time.Second
}

// SentSession is the session a delivered send's answer (status, body) names besides the one it went to: the thread a
// waiting Codex's first message began (node/codex_waiting_shim.go), which carries that row on from then on.
func SentSession(status int, body []byte) (proto.Session, bool) {
	var reply struct {
		Session *proto.Session `json:"session"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Session == nil || reply.Session.SessionID == "" {
		return proto.Session{}, false
	}
	return *reply.Session, true
}

// ConvergeSendResult classifies a buffered send response into its message send state,
// ensures timeout/unconfirmed failures carry delivered:"unknown", and reports whether
// the in-memory dedupe key can safely be forgotten (only when confirmed unreached).
func ConvergeSendResult(status int, body []byte) (proto.MessageSendStatus, []byte, bool) {
	var out struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &out)
	switch {
	case status == http.StatusOK:
		return proto.MessageSendDelivered, body, false
	case status == http.StatusAccepted && out.Delivered == "later":
		return proto.MessageSendKept, body, false
	case out.Delivered == "unknown":
		return proto.MessageSendUnknown, body, false
	case out.Delivered == "yes":
		return proto.MessageSendUnknown, body, false
	case out.Delivered == "none":
		return proto.MessageSendFailed, body, true
	case out.Delivered == "" && status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusRequestTimeout:
		return proto.MessageSendFailed, body, true
	default:
		return proto.MessageSendUnknown, ensureDeliveredUnknown(body), false
	}
}

func ensureDeliveredUnknown(body []byte) []byte {
	var obj map[string]any
	if len(body) > 0 && json.Unmarshal(body, &obj) == nil && obj != nil {
		if _, exists := obj["delivered"]; !exists {
			obj["delivered"] = "unknown"
			if b, err := json.Marshal(obj); err == nil {
				return append(b, '\n')
			}
		}
		return body
	}
	return []byte(`{"code":"delivery_unknown","delivered":"unknown","error":"delivery outcome unknown"}` + "\n")
}
