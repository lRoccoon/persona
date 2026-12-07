package prompts

// CollabTurnNote is an annotation on the current revision of a group message.
type CollabTurnNote struct {
	ID   string
	Kind string
	By   string
	Text string
}

// CollabTurnLine is one message of a collaboration group as a member's turn shows it, with its source: the message id
// at its revision, and the run it belongs to.
type CollabTurnLine struct {
	ID       string
	Revision int
	RunID    string
	Sender   string
	Text     string
	Notes    []CollabTurnNote
}

// CollabTurn is the context pack handed to the member that holds a group turn (#18605).
type CollabTurn struct {
	GroupName   string
	Topic       string
	SpeakerName string
	Role        string
	RunID       string
	Round       int
	TurnID      string
	Agenda      []string
	Referenced  *CollabTurnLine
	Messages    []CollabTurnLine
	Evidence    []string
	Members     []string
}

// RenderCollabTurn is the prompt for one member's turn in a collaboration group.
func RenderCollabTurn(t CollabTurn) string { return render("agents/collab_turn", t) }
