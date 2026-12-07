package source

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReportedLine is the source of a line a node reported from one of its Agents' sessions (assistantwire.OwnerLine,
// #22405), by the rule owner_messages reads such a line with (judgeOwnerLine, judgeOwnerSender), from what the node saw:
// the marks the line carries, whether the transcript counts it as a typed turn, the manager's own templates
// (personaTyped), and the session whose tool call carried its words before it (the node's matcher). Only a line none
// of them gives another sender, on a computer that read every transcript it looked in, is owner_typed: the owner
// typed it there. A line sent through Persona's route is persona_send (an app send is kept as owner_app by the
// owner-input record, never twice); one whose sender could not be looked for is unverified. why says what decided it;
// skip: nothing to judge (no words, a command).
func ReportedLine(l assistantwire.OwnerLine) (source, why string, skip bool) {
	words := strings.TrimSpace(l.Text)
	if words == "" || NotOwnerWords(words) {
		return "", "", true
	}
	for _, m := range l.Marks {
		switch m {
		case assistantwire.OwnerLineMarkPeer:
			return ownerSourceAgent, "a Claude Code message from another session (" + l.From + ")", false
		case assistantwire.OwnerLineMarkEnvelope:
			return ownerSourceRelay, "it carries a Persona message source (a relay, a notice, A2A, a meeting)", false
		case assistantwire.OwnerLineMarkInjected, assistantwire.OwnerLineMarkNotification, assistantwire.OwnerLineMarkWake,
			assistantwire.OwnerLineMarkSupervision:
			return ownerSourceSystem, "Persona or the runtime wrote it (" + string(m) + ")", false
		case assistantwire.OwnerLineMarkBot:
			return ownerSourceAgent, "a bot host's trigger or bot message", false
		}
		if !m.Known() {
			return ownerSourceUnverified, "a mark this build does not know (" + string(m) + ")", false
		}
	}
	if source, why, ok := personaTyped(words); ok {
		return source, why, false
	}
	switch {
	case !l.TypedTurn:
		return ownerSourceSystem, "the transcript does not count it as a typed turn (a notice, a wake-up or a supervision line)", false
	case l.ClientMsgID != "" || hasMark(l, assistantwire.OwnerLineMarkSendRoute):
		return ownerSourceRoute, "sent through Persona's message route (an app send is kept by the owner-input record)", false
	case l.Sender != nil:
		return ownerSourceAgent, "another session's tool call carried the same words before it arrived (" + l.Sender.Session + ")", false
	case l.Search != assistantwire.OwnerLineSearchComplete:
		return ownerSourceUnverified, "the computer could not read every transcript a sender could be in", false
	}
	return ownerSourceTyped, "no other sender found: typed at the computer", false
}

// OwnerTyped is owner_typed, the source the queue keeps of a reported line.
const OwnerTyped = ownerSourceTyped

func hasMark(l assistantwire.OwnerLine, m assistantwire.OwnerLineMark) bool {
	for _, x := range l.Marks {
		if x == m {
			return true
		}
	}
	return false
}
