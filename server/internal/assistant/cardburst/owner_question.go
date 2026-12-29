package cardburst

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerQuestionGate keeps one push per open owner question, independent of the
// pattern counts and cooldowns in Tracker.
type OwnerQuestionGate struct {
	now             func() time.Time
	isOwnerQuestion func(proto.Interaction) bool
	pending         func(string) bool

	mu    sync.Mutex
	rings map[string]ownerQuestionRing
}

// NewOwnerQuestionGate binds the gate to one assistant's clock, card classification and pending inventory.
func NewOwnerQuestionGate(now func() time.Time, isOwnerQuestion func(proto.Interaction) bool, pending func(string) bool) *OwnerQuestionGate {
	return &OwnerQuestionGate{now: now, isOwnerQuestion: isOwnerQuestion, pending: pending, rings: make(map[string]ownerQuestionRing)}
}

// ownerQuestionRingFor is how long a pushed owner-turn question still counts as that session's open ask after its
// card has left the pending map. A hook card that replaces the terminal dialog arrives in this window and must not
// ring again. A later, different question is not held back past it.
const ownerQuestionRingFor = 2 * time.Minute

// ownerQuestionRing is the owner question already pushed for one session.
type ownerQuestionRing struct {
	id      string
	toolUse string
	texts   []string
	at      time.Time
}

func ownerQuestionSessionKey(ix proto.Interaction) string {
	return ix.MachineID + "\x00" + ix.SessionID
}

// ownerAskRelation is how a new owner-turn card relates to the one already pushed for that session, a closed set with
// one constructor per value (docs/server/architecture.md "Closed sets and lifecycles"). It is comparable. The zero
// ownerAskRelation is ownerAskHold.
type ownerAskRelation struct{ relation uint8 }

// ownerAskHold is the same ask: do not ring.
func ownerAskHold() ownerAskRelation { return ownerAskRelation{} }

// ownerAskPush is a different ask: ring, and remember this card.
func ownerAskPush() ownerAskRelation { return ownerAskRelation{relation: 1} }

// ownerAskCheckLive is the same wording past the window: ring only if the remembered card is gone.
func ownerAskCheckLive() ownerAskRelation { return ownerAskRelation{relation: 2} }

// Take reports whether ix should ring. A replacement card takes over the
// original ask without extending its window or ringing a second time.
func (g *OwnerQuestionGate) Take(ix proto.Interaction) bool {
	if !g.isOwnerQuestion(ix) || ix.SessionID == "" {
		return true
	}
	key := ownerQuestionSessionKey(ix)
	for {
		now := g.now()
		g.mu.Lock()
		ring, ok := g.rings[key]
		relation := ownerAskPush()
		if ok {
			relation = ownerAskRelationOf(ring, ix, now)
		}
		if relation == ownerAskCheckLive() {
			// Never hold the gate across the cards' lock. A concurrent
			// replacement or cleanup invalidates this lookup.
			remembered := ring.id
			g.mu.Unlock()
			live := g.pending(remembered)
			g.mu.Lock()
			ring, ok = g.rings[key]
			if !ok || ring.id != remembered {
				g.mu.Unlock()
				continue
			}
			if !live {
				relation = ownerAskPush()
			}
		}
		push := relation == ownerAskPush()
		if push {
			g.rings[key] = newOwnerQuestionRing(ix, now)
		} else {
			g.rings[key] = ring.takenBy(ix)
		}
		g.mu.Unlock()
		return push
	}
}

func newOwnerQuestionRing(ix proto.Interaction, now time.Time) ownerQuestionRing {
	return ownerQuestionRing{id: ix.ID, toolUse: ix.ToolUseID, texts: questionTexts(ix), at: now}
}

// takenBy keeps the remembered wording and moves the ring onto ix, the card now open for that ask.
func (ring ownerQuestionRing) takenBy(ix proto.Interaction) ownerQuestionRing {
	ring.id = ix.ID
	if ix.ToolUseID != "" {
		ring.toolUse = ix.ToolUseID
	}
	return ring
}

// ownerAskRelationOf reports whether ring is the same ask as ix. Two different tool calls are different asks. The
// same wording within ownerQuestionRingFor is the same ask. Past that window the caller checks the pending map.
func ownerAskRelationOf(ring ownerQuestionRing, ix proto.Interaction, now time.Time) ownerAskRelation {
	if ring.toolUse != "" && ix.ToolUseID != "" && ring.toolUse != ix.ToolUseID {
		return ownerAskPush()
	}
	sameTool := ring.toolUse != "" && ring.toolUse == ix.ToolUseID
	if !sameTool && !questionTextsOverlap(ring.texts, questionTexts(ix)) {
		return ownerAskPush()
	}
	age := now.Sub(ring.at)
	if sameTool || (age >= 0 && age <= ownerQuestionRingFor) {
		return ownerAskHold()
	}
	return ownerAskCheckLive()
}

// Clear forgets an answered or expired question only if ix still owns it.
func (g *OwnerQuestionGate) Clear(ix proto.Interaction) {
	key := ownerQuestionSessionKey(ix)
	g.mu.Lock()
	defer g.mu.Unlock()
	if ring, ok := g.rings[key]; ok && ring.id == ix.ID {
		delete(g.rings, key)
	}
}
