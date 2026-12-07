package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The node's private report of the lines written into its Agent sessions (#22405, step 3 of #22393;
// docs/design/proposals/owner-utterances.md "The node's private report").
//
// The node reads every user line its Agents' transcripts gain (Claude Code and Codex alike; the hooks keep sending no
// text, since the apps see their events) and hands them to its manager with what it knows of who sent it: the line's
// own marks, a Claude Code peer's session, the client_msg_id of Persona's send route, and, for a typed line with none
// of these, the session on the computer whose tool call carried its words just before (the node's one sender matcher,
// findSenders, #22324). It judges nothing: the manager does, with the owner_messages rule.
//
// Only the manager receives it. The devices never pass it on to the hub (devices/machine.go managerOnly): a manager
// that does not answer it refuses it. The node sends it only to a manager that names ManagerFeatureOwnerLines in
// node.configure's manager_features, and a manager names it, in a partial node.configure of its own, only to a node
// that announces nodeproto.OwnerLines. The manager's side judges each line with the owner_messages rule and keeps
// the owner's typed ones in the owner_utterances queue (ownerwords.Words.NodeLines, source.ReportedLine). The node keeps what was not taken (on disk,
// ~/.persona/owner-lines.json) and sends it again once a manager takes it.

// MethodOwnerLines: a node hands its manager a batch of user lines from its Agents' sessions.
const MethodOwnerLines = "agents.owner_lines"

// OwnerLinesMethod binds the report to the manager's answer.
var OwnerLinesMethod = buswire.Method[OwnerLinesRequest, OwnerLinesResponse]{Name: MethodOwnerLines}

// ManagerFeatureOwnerLines: in node.configure's manager_features, the manager takes MethodOwnerLines. A full
// configuration without it (an older manager, or one with nowhere to keep the lines yet) means the node reads and
// sends nothing.
const ManagerFeatureOwnerLines = "owner_lines_v1"

// Bounds both sides keep: the node never sends more, and the manager refuses a batch that breaks one.
const (
	OwnerLinesBatchMax = 50       // lines in one request
	OwnerLineTextMax   = 16 << 10 // bytes of one line's text (longer is clipped on the node)
)

// OwnerLinesRequest is one batch, oldest line first. The machine is the connection's, never named by the node.
type OwnerLinesRequest struct {
	Lines []OwnerLine `json:"lines"`
}

// OwnerLinesResponse: Taken is how many of the batch the manager kept (every line, or the request fails).
type OwnerLinesResponse struct {
	Taken int `json:"taken"`
}

// TranscriptItemID is a transcript line's item id as the node's transcript reader names it (proto.Item.ID: the
// line's uuid and the item's index, or "line<seq>#<index>" for a line with no id). With the machine and the session
// it is the line's idempotency key.
type TranscriptItemID string

// OwnerLine is one user line of an Agent session: where it was written, its words and what the node saw of its
// sender.
type OwnerLine struct {
	SessionID wireids.SessionID `json:"session_id"`
	Item      TranscriptItemID  `json:"item"`
	At        time.Time         `json:"at"`
	// Runtime is the Agent the session runs (proto.Session.Agent: claude, codex…).
	Runtime string `json:"runtime,omitempty"`
	// Workspace and Tab are the terminal host's labels for where the session runs (herdr's workspace and tab), when
	// it runs in one.
	Workspace string `json:"workspace,omitempty"`
	Tab       string `json:"tab,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Title     string `json:"title,omitempty"`
	// Text is the line's words with what looks like a secret masked on the node (transcript.MaskSecrets), at most
	// OwnerLineTextMax bytes.
	Text string `json:"text"`
	// Clipped: Text was longer and was cut.
	Clipped bool `json:"clipped,omitempty"`
	// TypedTurn: the transcript counts the line as a typed turn (transcript.UserInputPositions); a notice, a wake-up
	// or a supervision line is not one.
	TypedTurn bool `json:"typed_turn,omitempty"`
	// Marks are the marks the line itself carries about its sender.
	Marks []OwnerLineMark `json:"marks,omitempty"`
	// From is the sending session a Claude Code peer message names (proto.Item.From), with OwnerLineMarkPeer.
	From string `json:"from,omitempty"`
	// ClientMsgID is the id Persona's send route gave the message (proto.Item.ClientMsgID), with OwnerLineMarkSendRoute.
	ClientMsgID wireids.ClientMsgID `json:"client_msg_id,omitempty"`
	// Search says whether the node looked for the session that sent the line (a typed line with no mark of another
	// sender, long enough to tell one by) and whether it read every transcript it meant to; absent: not looked for.
	Search OwnerLineSearch `json:"search,omitempty"`
	// Sender is the session whose tool call carried the line's words in the lookback before it, as the node's matcher
	// found it (its Key is Item); nil when none was found or the line was not looked for.
	Sender *proto.SenderMatch `json:"sender,omitempty"`
}

// OwnerLineSearch is how the node's look for a line's sender ended. A value from a newer node that this build does
// not know stays as it came: Known is false for it.
type OwnerLineSearch string

const (
	// OwnerLineSearchComplete: every transcript was read; Sender is the one found, or nil for none.
	OwnerLineSearchComplete OwnerLineSearch = "complete"
	// OwnerLineSearchIncomplete: some transcript could not be read in the rounds the node waited (a line still being
	// written, an unreadable file, the deadline); a nil Sender proves nothing.
	OwnerLineSearchIncomplete OwnerLineSearch = "incomplete"
)

// Known says whether this build knows the value.
func (s OwnerLineSearch) Known() bool {
	return s == OwnerLineSearchComplete || s == OwnerLineSearchIncomplete
}

// OwnerLineMark is a mark a line carries about who sent it. A value from a newer node that this build does not know
// stays as it came: Known is false for it.
type OwnerLineMark string

const (
	OwnerLineMarkPeer         OwnerLineMark = "peer"         // a Claude Code message from another session (proto.Item.From)
	OwnerLineMarkEnvelope     OwnerLineMark = "envelope"     // a Persona message source: a relay, a notice, A2A, a meeting… (prompts.ItemSource, prompts.DeliveredSource)
	OwnerLineMarkInjected     OwnerLineMark = "injected"     // words Persona wrote for the model (prompts.ParseInjected)
	OwnerLineMarkNotification OwnerLineMark = "notification" // a background task reporting back (<task-notification>)
	OwnerLineMarkWake         OwnerLineMark = "wake"         // a scheduled wake-up (proto.Item.Wake)
	OwnerLineMarkSupervision  OwnerLineMark = "supervision"  // Persona's supervision speaking as the user (proto.Item.SupervisionUser)
	OwnerLineMarkBot          OwnerLineMark = "bot"          // a bot host's trigger or bot message (proto.Item.Botmux)
	OwnerLineMarkSendRoute    OwnerLineMark = "send_route"   // sent through Persona's message route (proto.Item.ClientMsgID)
	OwnerLineMarkQueued       OwnerLineMark = "queued"       // typed while a turn ran and queued (proto.Item.Queued)
)

// Known says whether this build knows the mark.
func (m OwnerLineMark) Known() bool {
	switch m {
	case OwnerLineMarkPeer, OwnerLineMarkEnvelope, OwnerLineMarkInjected, OwnerLineMarkNotification, OwnerLineMarkWake,
		OwnerLineMarkSupervision, OwnerLineMarkBot, OwnerLineMarkSendRoute, OwnerLineMarkQueued:
		return true
	}
	return false
}
