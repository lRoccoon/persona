package node

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// A companion snapshot can advance for a delivery marker while retaining the previous words.
type agyPreview struct {
	text string
	at   time.Time
}

// nextAgyPreviews remembers when the text last changed, only for rows still in this snapshot.
func nextAgyPreviews(previous map[string]agyPreview, rows []proto.Session) map[string]agyPreview {
	current := make(map[string]agyPreview, len(rows))
	for i := range rows {
		row := &rows[i]
		if row.LastText == "" {
			continue
		}
		preview := agyPreview{row.LastText, row.UpdatedAt}
		if old := previous[row.SessionID]; old.text == preview.text && old.at.Before(preview.at) {
			preview.at = old.at
		}
		current[row.SessionID] = preview
	}
	return current
}

type agyTurnEvidence struct {
	inputDigest        string
	inputAt            time.Time
	inputSeq           int
	lastSeq            int
	replyAt            time.Time
	lastTextAt         time.Time
	finalSeq           int
	lastText           string
	turnError          string
	turnErrorKind      string
	turnErrorCode      string
	turnErrorResetsAt  *time.Time
	turnErrorAfterWork bool
	turnErrorResumes   bool
}

func classifyAgyTurnErrorKind(text string) string {
	switch {
	case modelretry.Temporary(text):
		return proto.TurnErrorTransient
	case assistantwire.AuthErrorText(text), assistantwire.ImageLimitErrorText(text),
		assistantwire.ContextTooLongErrorText(text):
		return proto.TurnErrorUser
	case modelretry.Permanent(text):
		lower := strings.ToLower(text)
		if strings.Contains(lower, "usage limit") || strings.Contains(lower, "usage_limit") ||
			strings.Contains(lower, "quota_exhausted") || strings.Contains(lower, "insufficient_quota") {
			return proto.TurnErrorUsageLimit
		}
		return proto.TurnErrorUser
	default:
		return ""
	}
}

// summarizeAgyTurn uses the same explicit inputs, visible assistant text, and trailing error steps as the pane history.
func summarizeAgyTurn(steps []agyStep) agyTurnEvidence {
	var input, reply, final, turnErrStep *agyStep
	var afterWork, turnErrAfterWork bool
	var out agyTurnEvidence
	for i := range steps {
		step := &steps[i]
		out.lastSeq = step.seq
		switch step.Type {
		case "USER_INPUT":
			// A system wake or a new input invalidates earlier terminal turn evidence.
			input, reply, final, turnErrStep = nil, nil, nil, nil
			afterWork, turnErrAfterWork = false, false
			if step.Source == "" || step.Source == "USER_EXPLICIT" {
				input = step
			}
		case "PLANNER_RESPONSE":
			final, turnErrStep, turnErrAfterWork = nil, nil, false
			if strings.TrimSpace(step.Content) != "" {
				reply = step
				afterWork = true
				if step.Status == "DONE" && len(step.ToolCalls) == 0 {
					final = step
				}
			}
			if len(step.ToolCalls) != 0 {
				afterWork = true
			}
		case "GENERIC":
			final = nil
			afterWork = true
		case "ERROR_MESSAGE":
			final = nil
			if isAgyCancelledErrorStep(*step) || isAgyInterruptedStep(*step) {
				continue
			}
			turnErrStep = step
			turnErrAfterWork = afterWork
		case "SYSTEM_MESSAGE", "CHECKPOINT":
			final = nil
		}
	}
	if reply != nil {
		out.lastText = snippet(agyAssistantText(reply.Content))
		out.lastTextAt, _ = time.Parse(time.RFC3339Nano, reply.CreatedAt)
		if edited, err := time.Parse(time.RFC3339Nano, reply.UpdatedAt); err == nil && edited.After(out.lastTextAt) {
			out.lastTextAt = edited
		}
	}
	if turnErrStep != nil {
		text := strings.TrimSpace(turnErrStep.Error)
		if text == "" {
			text = strings.TrimSpace(turnErrStep.Content)
		}
		if turnErrStep.TurnError != nil && strings.TrimSpace(turnErrStep.TurnError.TurnError) != "" {
			text = strings.TrimSpace(turnErrStep.TurnError.TurnError)
		}
		if text == "" {
			text = "Error"
		}
		out.turnError = text
		out.turnErrorAfterWork = turnErrAfterWork
		if turnErrStep.TurnError != nil {
			out.turnErrorKind = strings.TrimSpace(turnErrStep.TurnError.TurnErrorKind)
			out.turnErrorCode = strings.TrimSpace(turnErrStep.TurnError.TurnErrorCode)
			if turnErrStep.TurnError.TurnErrorAfterWork {
				out.turnErrorAfterWork = true
			}
			out.turnErrorResumes = turnErrStep.TurnError.TurnErrorResumes
			if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(turnErrStep.TurnError.TurnErrorResetsAt)); err == nil {
				out.turnErrorResetsAt = &ts
			}
		}
		if out.turnErrorKind == "" {
			out.turnErrorKind = classifyAgyTurnErrorKind(text)
		}
	}
	if input != nil && input.Index != nil {
		out.inputAt, _ = time.Parse(time.RFC3339Nano, input.CreatedAt)
		out.inputDigest = nodeclient.AgyPromptDigest(agyUserText(input.Content))
		out.inputSeq = input.seq
	}
	if final != nil && final.Index != nil && out.lastText != "" {
		out.replyAt, _ = time.Parse(time.RFC3339Nano, final.CreatedAt)
		out.finalSeq = final.seq
	}
	return out
}

// applyAgyTurnEvidence annotates the engine state for readers. The engine still supplies the control state.
func (n *Node) applyAgyTurnEvidence(s *proto.Session, conversation string, turn agyTurnEvidence) {
	if conversation == "" || n.agyConversation(s.SessionID, s.PaneID) != conversation {
		return
	}
	s.LastText = turn.lastText
	if s.Status != proto.StatusWorking && (turn.turnError != "" || turn.turnErrorKind != "") {
		if s.TurnError == "" {
			s.TurnError = turn.turnError
		}
		if s.TurnErrorKind == "" {
			s.TurnErrorKind = turn.turnErrorKind
		}
		if s.TurnErrorCode == "" {
			s.TurnErrorCode = turn.turnErrorCode
		}
		if s.TurnErrorResetsAt == nil && turn.turnErrorResetsAt != nil {
			t := *turn.turnErrorResetsAt
			s.TurnErrorResetsAt = &t
		}
		if !s.TurnErrorAfterWork {
			s.TurnErrorAfterWork = turn.turnErrorAfterWork
		}
		if !s.TurnErrorResumes {
			s.TurnErrorResumes = turn.turnErrorResumes
		}
	}
	n.mu.Lock()
	report := n.agyReports[s.PaneID]
	n.mu.Unlock()
	if report.conversation != conversation || turn.inputDigest == "" || report.promptDigest != turn.inputDigest ||
		turn.inputSeq == 0 || turn.inputAt.IsZero() || turn.inputAt.After(report.at) ||
		report.invocationSteps < turn.inputSeq || report.invocationSteps > turn.lastSeq {
		return
	}
	switch s.Status {
	case proto.StatusWorking:
		s.NativeTurnVerified = report.event == "PreInvocation" && turn.finalSeq <= report.invocationSteps
	case proto.StatusDone:
		s.NativeTurnVerified = report.event == "Stop" && report.settled && turn.finalSeq > report.invocationSteps &&
			!turn.replyAt.IsZero() && !turn.replyAt.After(report.at)
	}
}
