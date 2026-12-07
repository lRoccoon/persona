package source_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A line a node reported is the owner's typed words only when nothing gives it another sender and the node read every
// transcript a sender could be in (#25219): its marks, a turn the transcript does not count as typed, the send
// route, a session's earlier tool call, or a search left incomplete all say otherwise; a command is nothing.
func TestReportedLineSources(t *testing.T) {
	typed := assistantwire.OwnerLine{SessionID: "s1", Item: "i1", Text: "Rename the export button", TypedTurn: true,
		Search: assistantwire.OwnerLineSearchComplete}
	with := func(f func(*assistantwire.OwnerLine)) assistantwire.OwnerLine { l := typed; f(&l); return l }
	for _, c := range []struct {
		name string
		line assistantwire.OwnerLine
		want string
	}{
		{"typed, searched, no sender", typed, "owner_typed"},
		{"typed while a turn ran", with(func(l *assistantwire.OwnerLine) {
			l.Marks = []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkQueued}
		}), "owner_typed"},
		{"a peer's message", with(func(l *assistantwire.OwnerLine) {
			l.Marks = []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkPeer}
			l.From = "lead"
		}), "agent"},
		{"a relay", with(func(l *assistantwire.OwnerLine) {
			l.Marks = []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkEnvelope}
		}), "relay"},
		{"supervision", with(func(l *assistantwire.OwnerLine) {
			l.Marks = []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkSupervision}
		}), "system"},
		{"a bot", with(func(l *assistantwire.OwnerLine) {
			l.Marks = []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkBot}
		}), "agent"},
		{"a mark from a newer node", with(func(l *assistantwire.OwnerLine) { l.Marks = []assistantwire.OwnerLineMark{"future"} }), "unverified"},
		{"not a typed turn", with(func(l *assistantwire.OwnerLine) { l.TypedTurn = false }), "system"},
		{"the send route", with(func(l *assistantwire.OwnerLine) { l.ClientMsgID = "c-1" }), "persona_send"},
		{"another session typed it", with(func(l *assistantwire.OwnerLine) { l.Sender = &proto.SenderMatch{Session: "mac/lane-2", Tool: "Bash"} }), "agent"},
		{"search incomplete", with(func(l *assistantwire.OwnerLine) { l.Search = assistantwire.OwnerLineSearchIncomplete }), "unverified"},
		{"not looked for", with(func(l *assistantwire.OwnerLine) { l.Search = "" }), "unverified"},
	} {
		if got, why, skip := source.ReportedLine(c.line); skip || got != c.want || why == "" {
			t.Errorf("%s: %q (%q, skip %v), want %q", c.name, got, why, skip, c.want)
		}
	}
	for _, text := range []string{"", "   ", "/compact"} {
		if _, _, skip := source.ReportedLine(with(func(l *assistantwire.OwnerLine) { l.Text = text })); !skip {
			t.Errorf("%q is judged, want skipped", text)
		}
	}
}
