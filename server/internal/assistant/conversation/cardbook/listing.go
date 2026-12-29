package cardbook

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeList is a node's list of the Codex questions and approvals open on it. Its reads are made under Book's lock, so
// a card and its record are of one moment; they must not call Book.
type NodeList = nodeList

type nodeList struct {
	Machine  string
	Evidence bool
	Facts    []proto.CodexQuestionFact
	Cards    map[string]proto.Interaction
	Record   func(id string) (*db.InteractionRecord, error)
	Intent   func(rec *db.InteractionRecord, ix proto.Interaction) (intent *db.CodexQuestionIntent, skip bool)
	Answer   NodeAnswer
	KeepFor  time.Duration // how long an announced card is remembered
	AskAgain time.Duration // how long one that ended stays quiet when it is listed again
}

type Listed = listed

type listed struct {
	Settled  map[*Card]codexq.Outcome
	Changed  []*Card
	Screens  []*Card // terminal dialogs' cards the added ones stand for
	Gone     []*Card
	Rechecks []chan<- struct{}
	Added    []proto.Interaction
	Quiet    map[string]bool // added ones that rang before
	why      codexq.ReconcileOutcome
}

// GoneReason is why card id left the list, for the history.
func (l listed) GoneReason(id string) string { return l.why.GoneReason(id) }

// SyncListed brings the Codex cards in line with a node's list.
func (b *Book) SyncListed(l NodeList, now time.Time) Listed {
	b.mu.Lock()
	defer b.mu.Unlock()
	recs := codexq.ResolveCollisions(l.Machine, l.Cards, func(id string) (string, bool) {
		if c := b.cards[id]; c != nil {
			return c.ix.MachineID, true
		}
		return "", false
	}, l.Record)
	existing := make([]codexq.ExistingCard, 0, len(b.cards))
	for id, c := range b.cards {
		existing = append(existing, codexq.NewExistingCard(id, c.displayLocked(), c.codex, c.answerIntent, c.answerDelivery, c.nativeSourceUnknown, c.nativeTerminalOnly))
	}
	diff := codexq.ReconcileExisting(l.Machine, l.Evidence, l.Facts, existing, l.Cards, askround.SameDurableOccurrence)
	out := Listed{Settled: map[*Card]codexq.Outcome{}, why: diff}
	diff.EachSkipChange(func(id string, canSkip bool) {
		b.cards[id].nativeCanSkip = canSkip
		out.Changed = append(out.Changed, b.cards[id])
	})
	diff.EachCompleted(func(id string, end codexq.Outcome) { out.Settled[b.cards[id]] = end })
	diff.EachListing(func(id string, unlisted bool) { b.cards[id].nativeUnlisted = unlisted })
	diff.EachChanged(func(id string, sourceUnknown, terminalOnly, setTerminal bool) {
		c := b.cards[id]
		if setTerminal {
			c.nativeTerminalOnly = terminalOnly
		}
		c.nativeSourceUnknown = sourceUnknown
		out.Changed = append(out.Changed, c)
	})
	diff.EachRecheck(func(id string) { out.Rechecks = append(out.Rechecks, b.cards[id].answerRecheck) })
	for _, id := range diff.Gone() {
		c := b.cards[id]
		b.removeLocked(c)
		out.Gone = append(out.Gone, c)
	}
	for _, ix := range l.Cards {
		if codexq.ShouldSkipListed(ix, b.cards[ix.ID] != nil, b.codex.answered[ix.ID], func() bool { return b.ownsCallLocked(ix) }) {
			continue
		}
		intent, skip := l.Intent(recs[ix.ID], ix)
		if skip {
			continue
		}
		c := listedCard(ix, intent, l.Answer)
		if screencard.CoversScreen(c.ix, true) {
			for _, old := range b.cards {
				if old.ix.Kind == proto.IxScreen && old.ix.MachineID == ix.MachineID && old.ix.SessionID == ix.SessionID {
					b.removeLocked(old)
					out.Screens = append(out.Screens, old)
				}
			}
		}
		c.nativeHeard = codexq.FirstHeard(now, recs[ix.ID], ix, askround.SameDurableOccurrence)
		b.putLocked(c)
		out.Added = append(out.Added, c.displayLocked())
	}
	out.Quiet, b.codex.announced, b.codex.ended = codexq.TrackAnnounced(now, l.KeepFor, l.AskAgain, b.codex.announced, b.codex.ended,
		b.codex.answered, diff, out.Added, recs, askround.SameDurableOccurrence)
	return out
}

func (b *Book) ownsCallLocked(ix proto.Interaction) bool {
	for _, c := range b.cards {
		if c.answerIntent != nil && codexq.SameNativeCall(c.ix, ix) {
			return true
		}
	}
	return false
}

func listedCard(ix proto.Interaction, intent *db.CodexQuestionIntent, answer NodeAnswer) *Card {
	c := nodeCard(ix, answer)
	if proto.IsCommandInputCard(ix) {
		c.ix.ToolTitle = ix.ToolTitle // the manager's own words, unlike a title the node sent
		return c
	}
	if intent != nil {
		c.answerIntent, c.answerDelivery = intent, proto.QueueAnswer(intent.At).AfterAttempt(proto.AnswerUnconfirmed)
	}
	c.nativeSourceUnknown, c.ix.QuestionSourceUnavailable = ix.QuestionSourceUnavailable, false
	if ix.IsNativeCodexQuestion() {
		c.nativeTerminalOnly, c.ix.TerminalOnly = ix.TerminalOnly, false
	}
	return c
}

// NodeAnswer delivers answer r to card c at its node. listed is the card as the node asked it: what was decided about
// it since (NoteDecision) is not part of what it asks, by which a repeat of it is known.
type NodeAnswer = func(ctx context.Context, c *Card, listed proto.Interaction, r proto.Resolution) error

func nodeCard(ix proto.Interaction, answer NodeAnswer) *Card {
	ix.AlwaysHonored, ix.ToolTitle, ix.ToolNameTitle, ix.NoHandBack = nil, "", "", false
	c := &Card{ix: ix, codex: true, nativeCanSkip: ix.CanCancel}
	c.local = func(ctx context.Context, r proto.Resolution) error { return answer(ctx, c, ix, r) }
	return c
}

// NewNodeDraft is a card a node lists for a Codex terminal, read back after a restart.
func NewNodeDraft(ix proto.Interaction, answer NodeAnswer) *Draft {
	d := &Draft{}
	c := nodeCard(ix, func(ctx context.Context, _ *Card, listed proto.Interaction, r proto.Resolution) error {
		return answer(ctx, &d.card, listed, r)
	})
	d.card = *c
	return d
}

// NoteEnded records when Codex card c ended at its node, unless another card is pending under its ID.
func (b *Book) NoteEnded(c *Card, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur := b.cards[c.ix.ID]; cur == nil || askround.SameDurableOccurrence(cur.ix, c.ix) {
		if b.codex.ended == nil {
			b.codex.ended = map[string]time.Time{}
		}
		b.codex.ended[c.ix.ID] = at
	}
}

// Reopen puts c back, whose answer did not reach its node; false when another card is pending under its ID.
func (b *Book) Reopen(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cards[c.ix.ID] != nil {
		return false
	}
	b.putLocked(c)
	return true
}

// RecheckIdle has the queued answers of machine's sessions that just stopped tried again, and then keeps the list
// that shows it (keep), under one hold: an answer queued in between would miss the stop, and wait for the next one.
func (b *Book) RecheckIdle(machine string, before, now func(session string) string, keep func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if c.codex && c.answerDelivery.IsQueued() {
			codexq.RecheckOnIdle(c.answerRecheck, &c.ix, machine, before(c.ix.SessionID), now(c.ix.SessionID))
		}
	}
	keep()
}
