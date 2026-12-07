package node

import (
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
)

type assistantExitError struct {
	text     string
	kind     string
	rev      int64
	lastText string
	at       time.Time
}

const maxAssistantExitErrors = 256

func (n *Node) clearAssistantExitError(id string) {
	if n == nil || id == "" {
		return
	}
	n.mu.Lock()
	delete(n.exitErrors, id)
	n.mu.Unlock()
}

// recordAssistantExitError retains a redacted turn error when an assistant subprocess dies unexpectedly mid-turn
// before finishing its result, so the chat shows why the turn stopped instead of collapsing to "No response returned".
func (n *Node) recordAssistantExitError(id string, p *assistantProc, waitErr error) {
	if n == nil || p == nil || id == "" {
		return
	}
	if p.stderrDone != nil {
		select {
		case <-p.stderrDone:
		case <-time.After(200 * time.Millisecond):
		}
	}
	p.mu.Lock()
	wasBusy := p.busy
	turnErr, turnKind := p.turnError, p.turnErrorKind
	unreadErr := p.unreadErr
	stopReason := p.stopReason
	interrupted := p.turnInterrupted
	tail := append([]string(nil), p.stderrTail...)
	p.mu.Unlock()

	var text, kind string
	switch {
	case !wasBusy && turnErr != "" && p.cacheWarmTripped():
		// The result may have no corresponding transcript entry after the wedged proxy's CLI is recycled.
		text, kind = turnErr, turnKind
	case !wasBusy || turnErr != "" || unreadErr == nil && (p.stopped.Load() || stopReason != "" || interrupted):
		return
	case unreadErr != nil:
		text = "Assistant process stopped: unreadable output (" + redactCheck(unreadErr.Error()) + ")"
		kind = proto.TurnErrorUser
	case len(tail) > 0:
		rawTail := redactCheck(strings.Join(tail, " | "))
		text = "Assistant process exited unexpectedly: " + rawTail
		if assistantwire.AuthErrorText(rawTail) || assistantwire.ImageLimitErrorText(rawTail) ||
			assistantwire.ContextTooLongErrorText(rawTail) {
			kind = proto.TurnErrorUser
		}
	case waitErr != nil:
		text = "Assistant process exited unexpectedly (" + redactCheck(waitErr.Error()) + ")"
	default:
		text = "Assistant process exited unexpectedly before replying"
	}
	n.rememberAssistantExitError(id, text, kind, nil)
}

// retiring is the still-registered process whose result is being preserved before it stops.
func (n *Node) rememberAssistantExitError(id, text, kind string, retiring *assistantProc) {
	text = clipText(strings.TrimSpace(text), 400)
	if text == "" {
		return
	}

	var rev int64
	var lastText string
	if path := n.transcriptPath(id); path != "" {
		if st, err := os.Stat(path); err == nil {
			m := n.meta(path, st)
			rev, lastText = st.Size(), snippet(assistantAnswer(m))
		}
	}

	n.mu.Lock()
	// A newer process or recovery started while stderr drained: don't attach this stale exit error to it.
	if current := n.procs[id]; (current != nil && current != retiring) || n.recoveries[id] != nil {
		n.mu.Unlock()
		return
	}
	if n.exitErrors == nil {
		n.exitErrors = map[string]assistantExitError{}
	}
	n.exitErrors[id] = assistantExitError{
		text:     text,
		kind:     kind,
		rev:      rev,
		lastText: lastText,
		at:       time.Now(),
	}
	for len(n.exitErrors) > maxAssistantExitErrors {
		var oldestID string
		var oldestAt time.Time
		for k, v := range n.exitErrors {
			if oldestID == "" || v.at.Before(oldestAt) {
				oldestID, oldestAt = k, v.at
			}
		}
		if oldestID == "" {
			break
		}
		delete(n.exitErrors, oldestID)
	}
	n.mu.Unlock()
}

func (n *Node) decorateAssistantExitError(s *proto.Session) {
	if n == nil || s == nil || s.SessionID == "" {
		return
	}
	if s.Status == proto.StatusWorking {
		n.clearAssistantExitError(s.SessionID)
		return
	}
	n.mu.Lock()
	e, ok := n.exitErrors[s.SessionID]
	if ok && s.Rev > e.rev && s.LastText != "" && s.LastText != e.lastText {
		delete(n.exitErrors, s.SessionID)
		ok = false
	}
	n.mu.Unlock()
	if !ok || s.TurnError != "" {
		return
	}
	s.TurnError = e.text
	s.TurnErrorKind = e.kind
}

// The scheduler owns a strict task result after the node's bounded recovery. A generic Continue would run
// without the task's execution constraints. Keep the original failure text for the schedule and the user.
func classifyTaskTurnFailure(s *proto.Session) {
	if s.Status != proto.StatusIdle && s.Status != proto.StatusDone && s.Status != proto.StatusOffline {
		return
	}
	text := s.TurnError
	if text == "" && assistantwire.CutOff(s.LastText) {
		text = s.LastText
	}
	if text != "" && (s.TurnErrorKind == proto.TurnErrorTransient || s.TurnErrorKind == "" && modelretry.Temporary(text)) {
		s.TurnError, s.TurnErrorKind = text, proto.TurnErrorUser
	}
}

// claudeTurnFailure is how a Claude assistant turn failed, read off its stream-json result (#4669): its text (secrets,
// URLs and addresses taken out) and kind, "" when it did not fail. It failed when the result is flagged is_error with
// words in it, or when its whole answer is a model-service error line (assistantwire.ErrorOnlyText: "Invalid API key ·
// Fix external API key" can come as an ordinary result). An interrupt the user asked for is no failure, nor is an
// is_error result with no words (nothing to say what went wrong). kinds is what the transcript said of the turn
// (claudeResultKinds); its kind wins, else an auth, image-limit or context-overflow error is the user's to fix
// (TurnErrorUser, no automatic Continue or retry; #13045, #24951).
func claudeTurnFailure(isError bool, result string, kinds []string) (text, kind string) {
	r := strings.TrimSpace(result)
	if r == "" || interruptedResult(r) {
		return "", ""
	}
	if !isError && !assistantwire.ErrorOnlyText(r) {
		return "", ""
	}
	text = clipText(redactCheck(r), 400)
	if len(kinds) > 0 && kinds[0] != "" {
		return text, kinds[0]
	}
	if assistantwire.AuthErrorText(r) || assistantwire.ImageLimitErrorText(r) || assistantwire.ContextTooLongErrorText(r) {
		return text, proto.TurnErrorUser
	}
	return text, ""
}

// interruptedResult: a result that says the user (or Persona on their behalf) stopped the turn.
func interruptedResult(r string) bool {
	t := strings.ToLower(r)
	for _, w := range []string{"interrupted by user", "request was aborted", "aborted by user", "user aborted"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}
