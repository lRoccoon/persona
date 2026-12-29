package supervisequeue

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Decision describes the current owner decision when a supervision digest is delivered.
type Decision struct {
	askedAt time.Time
	pending bool
	posted  bool
	held    bool
}

func NewDecision(askedAt time.Time, pending bool, messageID string, held bool) Decision {
	return Decision{askedAt: askedAt, pending: pending, posted: messageID != "", held: held}
}

// NeedsMain matches the queued escalation to the same pending, cardless decision.
// Older relays have only a queue timestamp. A newer decision supersedes their snapshot.
func (d Decision) NeedsMain(askedAt, queuedAt time.Time, held bool) bool {
	if !d.pending || d.posted || d.held != held {
		return false
	}
	if !askedAt.IsZero() {
		return d.askedAt.Equal(askedAt)
	}
	return queuedAt.IsZero() || !d.askedAt.After(queuedAt)
}

type heldAsk struct {
	ix       proto.Interaction
	step     int
	reminded bool
}

// HeldAsks collects live cards under the cards' lock for rendering after unlock.
type HeldAsks []heldAsk

func (list *HeldAsks) Add(ix proto.Interaction, step int, reminded, pending bool, now time.Time) {
	if pending && now.Before(ix.ExpiresAt) {
		*list = append(*list, heldAsk{ix, step, reminded})
	}
}

func (list HeldAsks) Render(machineName func(string) string, notice func(proto.Interaction) string) []prompts.SuperviseAsk {
	ordered := slices.Clone(list)
	slices.SortFunc(ordered, func(a, b heldAsk) int {
		if c := a.ix.CreatedAt.Compare(b.ix.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ix.ID, b.ix.ID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ix.MachineID, b.ix.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.ix.SessionID, b.ix.SessionID)
	})
	out := make([]prompts.SuperviseAsk, 0, len(ordered))
	for _, h := range ordered {
		machine, session := machineName(h.ix.MachineID), textfmt.Short(h.ix.SessionID)
		if h.ix.Agent == "codex" { // Native UUIDs may share a short prefix with their parent.
			machine, session = h.ix.MachineID, h.ix.SessionID
		}
		out = append(out, prompts.SuperviseAsk{ID: h.ix.ID, Kind: h.ix.Kind, Machine: machine, Session: session,
			Text: notice(h.ix), Raised: h.step > 0, Reminded: h.reminded})
	}
	return out
}

// WaitingCards renders one line per live card. Including its ID distinguishes repeated
// questions with identical wording in the supervision delivery fingerprint.
func WaitingCards(views []fleetstate.ActiveCardView, now time.Time, linked func(string, string) bool, notice func(proto.Interaction) string) string {
	var lines []string
	for _, v := range views {
		if v.Claimed() || v.Expired() || v.GraceEnded() || v.PreparedTerminal() || !linked(v.MachineID(), v.SessionID()) {
			continue
		}
		ix := v.Display()
		if !ix.ExpiresAt.IsZero() && !now.Before(ix.ExpiresAt) {
			continue
		}
		lines = append(lines, "interaction_id="+ix.ID+" "+textfmt.OneLine(notice(ix)+cardpolicy.AlertedNote(ix)))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}
