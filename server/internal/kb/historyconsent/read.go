package historyconsent

import (
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Read is what the selection reads of one plan chat now: whether anything of it is stored, the whole chat or only
// the personal rules' messages (the owner's and the ones mentioning them), how many messages on each side of the
// owner's and of a mention anchor's, and how far back. It is the consent fingerprint's content: an approval records
// the Read the owner saw, and a later Read that is wider takes the approval back. The zero Read is the unread chat
// (nothing stored).
type Read struct {
	present        Flag
	whole          Flag
	personal       Flag
	mine           Flag
	mentions       Flag
	context        Count
	mentionContext Count
	// ignoreBotSenders records that the mentions rule excludes bot/agent senders at approval time.
	// The zero (off) means every reported mention sender counts, as in records written before the
	// field existed; turning the filter off again after an approval with it on is a widening.
	ignoreBotSenders Flag
	days             Days
}

// ReadBuilder builds a Read one part at a time. The zero ReadBuilder is a builder with every part at its zero;
// Build returns the zero Read, the valid "reads nothing" value.
type ReadBuilder struct{ readBuilder Read }

// NewReadBuilder starts a Read.
func NewReadBuilder() ReadBuilder { return ReadBuilder{} }

// Present sets whether some rule stores the chat's messages.
func (b ReadBuilder) Present(on Flag) ReadBuilder {
	c := b.readBuilder
	c.present = on
	return ReadBuilder{readBuilder: c}
}

// Whole sets whether the plain chat is stored whole.
func (b ReadBuilder) Whole(on Flag) ReadBuilder {
	c := b.readBuilder
	c.whole = on
	return ReadBuilder{readBuilder: c}
}

// Personal sets whether only the personal rules keep messages.
func (b ReadBuilder) Personal(on Flag) ReadBuilder {
	c := b.readBuilder
	c.personal = on
	return ReadBuilder{readBuilder: c}
}

// Mine sets whether the owner's own messages are kept.
func (b ReadBuilder) Mine(on Flag) ReadBuilder {
	c := b.readBuilder
	c.mine = on
	return ReadBuilder{readBuilder: c}
}

// Mentions sets whether messages mentioning the owner are kept.
func (b ReadBuilder) Mentions(on Flag) ReadBuilder {
	c := b.readBuilder
	c.mentions = on
	return ReadBuilder{readBuilder: c}
}

// Context sets how many messages are read on each side of the owner's.
func (b ReadBuilder) Context(n Count) ReadBuilder {
	c := b.readBuilder
	c.context = n
	return ReadBuilder{readBuilder: c}
}

// MentionContext sets how many messages are read on each side of one that mentions the owner (zero: the mentioned
// message alone).
func (b ReadBuilder) MentionContext(n Count) ReadBuilder {
	c := b.readBuilder
	c.mentionContext = n
	return ReadBuilder{readBuilder: c}
}

// IgnoreBotSenders sets whether the mentions rule excludes bot/agent senders. The zero flag (off) is the historical
// behavior: every reported mention counts.
func (b ReadBuilder) IgnoreBotSenders(on Flag) ReadBuilder {
	c := b.readBuilder
	c.ignoreBotSenders = on
	return ReadBuilder{readBuilder: c}
}

// Days sets how far back anything of the chat is stored.
func (b ReadBuilder) Days(d Days) ReadBuilder {
	c := b.readBuilder
	c.days = d
	return ReadBuilder{readBuilder: c}
}

// Build is the Read; every part is a value, so it always succeeds.
func (b ReadBuilder) Build() (out outcome.Of[Read, Fail]) { return out.Ok(b.readBuilder) }

// IsRead says whether anything of the chat is stored.
func (r Read) IsRead() bool { return r.present == FlagOn() }

// IsNone says nothing of the chat is stored.
func (r Read) IsNone() bool { return r.present == FlagOff() }

// IsWhole says whether the whole chat is read.
func (r Read) IsWhole() bool { return r.whole == FlagOn() }

// IsPersonal says whether only the personal rules read it.
func (r Read) IsPersonal() bool { return r.personal == FlagOn() }

// IsMine says the owner's messages are kept.
func (r Read) IsMine() bool { return r.mine == FlagOn() }

// HasMentions says mentioning messages are kept.
func (r Read) HasMentions() bool { return r.mentions == FlagOn() }

// Wider says p reads something q does not: a chat q left unread, a whole chat q read only around the owner's
// messages, a kind of personal message q did not look for, more around the owner's or a mention anchor's messages,
// bot/agent mention senders q excluded, or further back. It is the rule the approval and the durable state are
// compared with (the same rule kb.ReadPlan.Wider carries).
func (p Read) Wider(q Read) bool {
	switch {
	case !p.present.flag:
		return false
	case !q.present.flag || (p.whole.flag && !q.whole.flag):
		return true
	case q.whole.flag:
		return p.days.days > q.days.days
	}
	return p.mine.flag && !q.mine.flag ||
		p.mentions.flag && !q.mentions.flag ||
		p.mine.flag && p.context.count > q.context.count ||
		p.mentions.flag && p.mentionContext.count > q.mentionContext.count ||
		// q's approval excluded bot/agent mention senders and p reads them again: the mention anchor set grows.
		// The bit belongs to the mentions read only: a current Read with Mentions off (for example a mine-only
		// chat) must not widen on the flag. Enabling the filter (p on, q off) narrows; old records restore
		// the zero off.
		p.mentions.flag && !p.ignoreBotSenders.flag && q.ignoreBotSenders.flag ||
		p.days.days > q.days.days
}

// Covers says a stored plan q covers the current need p: the state's read is at least what the chat reads now. A
// nil stored plan is the caller's refusal (a state from before plans were kept covers nothing).
func (q Read) Covers(p Read) bool { return !p.Wider(q) }

// Capped applies the source's history back_days cap: an explicit positive cap shorter than the read's horizon cuts
// the horizon down; a zero cap leaves the selection's rules.
func (r Read) Capped(back Days) Read {
	if b := back.days; b > 0 && b < r.days.days {
		r.days = Days{days: b}
	}
	return r
}

// ReadVisitor is told every part of a Read, so an adapter can write the record without seeing the fields.
type ReadVisitor interface {
	VisitReadPresent(Flag)
	VisitReadWhole(Flag)
	VisitReadPersonal(Flag)
	VisitReadMine(Flag)
	VisitReadMentions(Flag)
	VisitReadContext(Count)
	VisitReadMentionContext(Count)
	VisitReadIgnoreBotSenders(Flag)
	VisitReadDays(Days)
}

// Accept tells v the read's parts.
func (r Read) Accept(v ReadVisitor) {
	v.VisitReadPresent(r.present)
	v.VisitReadWhole(r.whole)
	v.VisitReadPersonal(r.personal)
	v.VisitReadMine(r.mine)
	v.VisitReadMentions(r.mentions)
	v.VisitReadContext(r.context)
	v.VisitReadMentionContext(r.mentionContext)
	v.VisitReadIgnoreBotSenders(r.ignoreBotSenders)
	v.VisitReadDays(r.days)
}
