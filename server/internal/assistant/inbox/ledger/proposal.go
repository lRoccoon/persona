package ledger

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ErrViewMoved: the item changed since the proposal was checked against it. Look at it and check again.
var ErrViewMoved = errors.New("the item changed under the proposal")

// Viewed is an item as a conversation that hands in something for it finds it. What the conversation wrote is judged
// outside the lock against this copy, and Take accepts it only while the item still is what was judged.
type Viewed struct {
	b      *Book
	it     *record.InboxItem
	copied record.InboxItem
	state  []byte
	from   *assistantwire.SessionRef
	review *assistantwire.InboxExternalReview
	filing bool
}

func (b *Book) viewLocked(it *record.InboxItem, from *assistantwire.SessionRef) *Viewed {
	return &Viewed{b: b, it: it, copied: inboxread.Clone(*it), state: record.StateOf(it), from: from, review: it.ExternalReview, filing: b.filing[it.ID] != nil}
}

// ViewFor finds the item conversation session answers: the named one, or with no id the one it processes. nil without
// an error means the conversation processes none. reviewing says it answers as a reviewer outside; the caller checks
// that. starting says a conversation is being started that may turn out to be this one: until it is known, neither a
// refusal nor a hand-off is final, for the item's own conversation goes before any hand-off to it.
func (b *Book) ViewFor(id, session string, reviewing bool) (v *Viewed, starting bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if id == "" {
		if it := record.OfAgentSession(b.items, session); it != nil {
			return b.viewLocked(it, nil), false, nil
		}
		return nil, session != "" && inboxreconcile.AnyInMap(b.items, (*record.InboxItem).AgentStarting), nil
	}
	it := b.items[id]
	if it != nil && (reviewing || it.ExternalReview != nil) {
		from := &assistantwire.SessionRef{SessionID: session}
		if it.ExternalReview != nil {
			from.MachineID = it.ExternalReview.MachineID
		}
		return b.viewLocked(it, from), false, nil
	}
	ref, refusal := record.HandedTo(it, id, session)
	starting = session != "" && (refusal != "" || ref != nil) && it.AgentStarting()
	if refusal != "" {
		return nil, starting, errors.New(refusal)
	}
	return b.viewLocked(it, ref), starting, nil
}

// Item is a copy of the item, the caller's own.
func (v *Viewed) Item() *record.InboxItem {
	it := inboxread.Clone(v.copied)
	return &it
}

// From is the conversation the item was handed to; nil for the one that processes it.
func (v *Viewed) From() *assistantwire.SessionRef { return v.from }

// SameParties reports whether o is the same item and conversation.
func (v *Viewed) SameParties(o *Viewed) bool {
	return v.it == o.it && (v.from == nil && o.from == nil || v.from != nil && o.from != nil && *v.from == *o.from)
}

func (v *Viewed) SameReview(o *Viewed) bool { return v.review == o.review }
func (v *Viewed) SameState(o *Viewed) bool  { return bytes.Equal(v.state, o.state) }

// Filing reports whether the item was being filed.
func (v *Viewed) Filing() bool { return v.filing }

// Hidden reports whether the item, or one merged into it, may not be read now.
func (v *Viewed) Hidden(visibility *assistantwire.InboxVisibilityConfig) bool {
	v.b.mu.Lock()
	defer v.b.mu.Unlock()
	return v.b.VisibilityWithMembersExcludedLocked(v.it, visibility)
}

// Proposal is what a conversation hands in for an item, judged.
type Proposal struct {
	turn                        string
	reported, reporter          string
	recap, title, summary, note string
	related                     []string
	ends                        bool
	g                           *record.InboxSuggestion
	outcome, chain              string
	rules                       ReplyRules
	decision                    *record.InboxReplyPolicySnapshot
	auto                        assistantwire.InboxAgentConfig
	loc                         *time.Location
	follow                      *assistantwire.InboxFollow
	reviewed                    bool
	sourceName                  string
	rev                         int
}

// NewProposal is what a turn says the item is about, with the items it is related to.
func NewProposal(turn, recap, title, summary string, related []string) Proposal {
	return Proposal{turn: turn, recap: recap, title: title, summary: summary, related: related}
}

// WithReport adds a step the user reported, told by the conversation named.
func (a Proposal) WithReport(text, by string) Proposal { a.reported, a.reporter = text, by; return a }

// WithoutOffer says the turn offers nothing new to confirm: it ends, and the item goes back to where it was.
func (a Proposal) WithoutOffer() Proposal { a.ends = true; return a }

// WithSuggestion offers g to the user, under the rules and with the judgement of its text. chain is the line on the
// item's history.
func (a Proposal) WithSuggestion(g *record.InboxSuggestion, outcome, chain string, rules ReplyRules, decision *record.InboxReplyPolicySnapshot) Proposal {
	a.g, a.outcome, a.chain, a.rules, a.decision = g, outcome, chain, rules, decision
	return a
}

// WithAutoStart has a suggested Agent start on its own when the settings say so.
func (a Proposal) WithAutoStart(cfg assistantwire.InboxAgentConfig, loc *time.Location) Proposal {
	a.auto, a.loc = cfg, loc
	return a
}

// WithFollow has the item wait for somebody else.
func (a Proposal) WithFollow(f *assistantwire.InboxFollow, loc *time.Location) Proposal {
	a.follow, a.loc = f, loc
	return a
}

// WithReview ends the item's review outside: note is the reviewer's, rev the revision of the criteria it was held to.
func (a Proposal) WithReview(note, sourceName string, rev int) Proposal {
	a.reviewed, a.note, a.sourceName, a.rev = true, note, sourceName, rev
	return a
}

// Proposed is what became of a proposal.
type Proposed struct {
	it      *record.InboxItem
	copied  record.InboxItem
	g       *record.InboxSuggestion
	version int
	trigger int
	ready   bool
	stops   bool
}

// Item is a copy of the item with the proposal, and Live the item itself, to name it to other operations.
func (d *Proposed) Item() *record.InboxItem { return &d.copied }
func (d *Proposed) Live() *record.InboxItem { return d.it }

// Offered is the new suggestion; nil when there is none, or the item keeps the same one it had.
func (d *Proposed) Offered() *record.InboxSuggestion { return d.g }

// Version is the item's newest suggestion's.
func (d *Proposed) Version() int { return d.version }

// Ready reports whether the user is told that the Agent started for version trigger is done.
func (d *Proposed) Ready() (trigger int, ready bool) { return d.trigger, d.ready }

// Stops reports whether the item's own conversation is to be told to stop.
func (d *Proposed) Stops() bool { return d.stops }

// Take puts the proposal on the item and stores it. When it cannot be stored the item is back where the turn found it and
// the error is ErrNotPersisted: the inbox must not promise what a restart would lose, and handing it in again works. An
// item that something else moved meanwhile keeps the proposal (that move's save writes the row). began is when the
// conversation handed it in.
func (v *Viewed) Take(ctx context.Context, a Proposal, began time.Time) (*Proposed, error) {
	b, it, now := v.b, v.it, v.b.core.Now().UTC()
	b.mu.Lock()
	if b.items[it.ID] != it || v.from != nil && b.filing[it.ID] != nil || it.ExternalReview != v.review || !bytes.Equal(record.StateOf(it), v.state) {
		b.mu.Unlock()
		return nil, ErrViewMoved
	}
	w := BeginWrite(it)
	d := &Proposed{it: it}
	if a.reported != "" && !inboxreconcile.IsDuplicateReported(it.Chain, func(e record.InboxChainEntry) (bool, string) { return e.Kind == record.ChainReported, e.Detail }, a.reported) {
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainReported, At: now,
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.reported", i18n.Args{"text": a.reported}), Detail: a.reported, Via: a.reporter})
	}
	it.Describe(a.recap, a.title, a.summary)
	for _, id := range a.related {
		record.Relate(it, b.items[strings.TrimSpace(id)])
	}
	if a.ends && v.from == nil {
		it.EndTurnUnanswered(now)
	}
	var timing *inboxreconcile.Timing
	if a.g != nil && it.Open() {
		timing = b.proposeLocked(v, a, d, now)
	}
	if a.follow != nil && it.Open() {
		b.followLocked(v, a, now)
	}
	if v.from == nil && it.Agent != nil {
		it.Agent.RecoveryAttempts, it.Agent.TurnRetries = 0, 0
	}
	if a.reviewed {
		it.FinishReview(a.g != nil && a.g.Kind == record.SuggestConclusion && !a.g.Handback, a.summary, a.recap, a.note, a.sourceName, a.rev)
		b.NoteTierLocked(it)
	}
	d.version = it.SuggestSeq
	b.Settle(w)
	d.copied = inboxread.Clone(*it)
	if d.g != nil {
		d.g = record.CopySuggestion(d.g)
	}
	b.mu.Unlock()
	receipt := timing.Writing(d.version, began)
	b.saveTimed(ctx, w, "its suggestion", receipt)
	receipt.Report(w.Undone(), b.core.Logf)
	if w.Undone() {
		return d, ErrNotPersisted
	}
	return d, nil
}

// proposeLocked makes the proposal's suggestion the item's. The caller holds mu.
func (b *Book) proposeLocked(v *Viewed, a Proposal, d *Proposed, now time.Time) *inboxreconcile.Timing {
	it, g := v.it, a.g
	it.BindProposal(g, v.from, a.decision, a.rules.policy, now)
	if g.Kind == record.SuggestAgent && b.PolicyTwinLocked(it) != TwinNever {
		last := ""
		if it.Agent != nil {
			last = it.Agent.AutoStartOf
		}
		g.AutoStartAt, g.AutoStartPaused = inboxautoagent.PlanScheduleForTier(a.auto, b.policyAutoAgentLocked(it), it.ResponseTier,
			g.Kind, g.Handback, v.from != nil, it.Open(), it.Last, last, now, a.loc)
	}
	if it.SamePendingReply(g) {
		// The reply and its authority/target are unchanged. Keep its card/version and any failed or uncertain attempt,
		// while still saving this call's independently supplied recap/title/relationship updates.
		it.KeepLinks(g.Links)
		return nil
	}
	if it.Follow != nil && inboxreconcile.ShouldClearFollowOnSuggest(v.from == nil, g.Kind, a.outcome, g.Handback, it.Follow.TargetKind) {
		it.Follow = nil
	}
	it.SuggestSeq++
	timing := it.Timing().ForWrite(it.Last, a.turn, it.SuggestSeq, v.from == nil)
	it.Suggestion, d.g = g, g
	if v.from == nil {
		d.trigger, d.ready = it.ReadyFor(inboxautoagent.ShouldNotifyOnSuggestion(g.Kind, a.outcome, g.Handback))
	}
	it.InheritReplyUncertainty(g, g.Text)
	link := &record.InboxChainLink{Type: record.LinkSession}
	if v.from == nil {
		it.Agent.Wake, it.Agent.Back = false, ""
		it.SetHandling(record.HandlingDone, "", now)
		link.MachineID, link.SessionID = it.Agent.MachineID, it.Agent.SessionID
	} else {
		it.ClearDraft()
		link.MachineID, link.SessionID = v.from.MachineID, v.from.SessionID
	}
	if g.Kind != record.SuggestConclusion {
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainHandling, At: now, Text: a.chain, Detail: textfmt.Clip(g.Text, 600), Link: link})
		return timing
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainConcluded, At: now, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.concluded"), Detail: g.Text})
	if a.outcome != "done" || a.reviewed && g.Handback {
		it.Tier = record.TierFYI
		return timing
	}
	it.Suggestion = nil
	b.File(it, now, record.DoneByManager)
	if v.from != nil {
		d.stops = b.CloseHandling(it, "read", now) // a processing conversation still on it stops
	} else {
		record.ClearClosedAgent(it.Agent)
	}
	return timing
}

// followLocked has the item wait for somebody else. The caller holds mu.
func (b *Book) followLocked(v *Viewed, a Proposal, now time.Time) {
	it := v.it
	if v.from == nil && a.g == nil && it.Suggestion != nil && inboxreconcile.ShouldClearSuggestionOnFollow(it.Suggestion.Kind, it.Suggestion.Handback) {
		it.Suggestion = nil
	}
	if g := record.LegacySuggestion(it); g != nil {
		it.SuggestSeq = max(it.SuggestSeq, 1)
		it.Suggestion = g
	}
	keepAgent := v.from == nil && it.Handling != nil && it.Handling.State == record.HandlingAgent
	b.WaitForOtherSideLocked(it, a.follow, record.ViaAssistant, now, a.loc, true)
	if keepAgent {
		// The follow is this turn's outcome, but the current Agent still owns the matter until it stops.
		it.Agent.Back = record.HandlingWaiting
		it.SetHandling(record.HandlingAgent, "", now)
	}
}
