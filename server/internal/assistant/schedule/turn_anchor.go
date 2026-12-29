package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// turnAnchorWait bounds the transcript read a card waits for. A card without an anchor still has its time.
const turnAnchorWait = 3 * time.Second

// latestTurn is what one read of a conversation's latest turn says: who started it and, for a turn the owner started
// that is still answering, the items its cards follow. The zero latestTurn is an unknown turn without an anchor.
type latestTurn struct {
	prov    TurnProvenance
	opening string // the message that opened the turn
	input   string // the owner's newest message in it, the opening one or a follow-up it took in
}

type latestTurnCtxKey struct{}

type keptLatestTurn struct {
	machine, session string
	turn             latestTurn
}

// WithTurn reads the latest turn of session on machine once and keeps it on ctx, so the checks and the cards of the same
// request judge it by one read.
func (c *Component) WithTurn(ctx context.Context, machine, session string) (context.Context, TurnProvenance) {
	turn := c.latestTurn(ctx, machine, session)
	return context.WithValue(ctx, latestTurnCtxKey{}, keptLatestTurn{machine: machine, session: session, turn: turn}), turn.prov
}

// WithTurnAnchor anchors the cards a tool call of session writes to its own conversation after the owner's message the
// turn is answering (docs/protocol/protocol.md "Chat feed causal anchors"). The transcript is read when the first card
// needs it. A turn the owner did not start, and one the read cannot prove to be this call's, anchors nothing: such a
// card keeps its time alone.
func (c *Component) WithTurnAnchor(ctx context.Context, machine, session string) context.Context {
	return feedwindow.WithTurnLookup(ctx, session, func(ctx context.Context) (turnID, afterItemID string) {
		ctx, cancel := context.WithTimeout(ctx, turnAnchorWait)
		defer cancel()
		turn := c.latestTurn(ctx, machine, session)
		return turn.opening, turn.input
	})
}

func (c *Component) latestTurn(ctx context.Context, machine, session string) latestTurn {
	if session == "" {
		return latestTurn{}
	}
	if kept, ok := ctx.Value(latestTurnCtxKey{}).(keptLatestTurn); ok && kept.machine == machine && kept.session == session {
		return kept.turn
	}
	if c.roundUnderWay(machine, session) || c.CleanRoundSession(session) {
		return latestTurn{prov: TurnScheduled}
	}
	res, ok := c.readTurnOriginPage(ctx, machine, session)
	if !ok {
		return latestTurn{}
	}
	prov, inputs := turnPageProvenance(res)
	turn := latestTurn{prov: prov}
	if prov == TurnInteractive && callUnderWay(res.Items) {
		turn.opening, turn.input = inputs[0].ID, newestInput(inputs)
	}
	return turn
}

// callUnderWay reports whether the latest turn in items has a tool call still waiting for its result. A tool asking
// about its own turn is such a call: a read without one is behind, and its latest turn is an earlier one.
func callUnderWay(items []proto.Item) bool {
	answered := map[string]bool{}
	_, turn := splitLastTurn(items)
	for i := len(turn) - 1; i >= 0; i-- {
		switch it := turn[i]; it.Kind {
		case proto.KindToolResult:
			answered[it.ToolUseID] = true
		case proto.KindToolUse:
			if it.ToolUseID != "" && !answered[it.ToolUseID] {
				return true
			}
		}
	}
	return false
}

// newestInput is the owner's last message with words of their own among the items of an interactive turn, or the opening
// one. Clients draw a row for both. They draw none for a message taken back, or for one that only reports view errors.
func newestInput(turn []proto.Item) string {
	for i := len(turn) - 1; i > 0; i-- {
		if it := turn[i]; it.Role == "user" && it.Kind == proto.KindText && it.ToolUseID == "" && !it.Withdrawn && transcript.StripInjected(it.Text) != "" {
			return it.ID
		}
	}
	return turn[0].ID
}
