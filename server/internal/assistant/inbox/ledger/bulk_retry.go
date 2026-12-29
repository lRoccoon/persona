package ledger

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// RetryRules say which failed items may be processed again: what the user may see and what their settings and policies
// allow now.
type RetryRules struct {
	reply     ReplyRules
	providers map[string]bool
	on        bool
}

// NewRetryRules is held to the settings: providers are the sources whose things may be read, on whether items are
// processed at all.
func NewRetryRules(policy *assistantwire.InboxReplyPolicyConfig, visibility *assistantwire.InboxVisibilityConfig, providers map[string]bool, on bool) RetryRules {
	return RetryRules{reply: NewReplyRules(policy, visibility), providers: providers, on: on}
}

// RetryCandidate is an item as it was when its retry was asked for.
type RetryCandidate struct {
	id, version string
	item        *record.InboxItem
	mark        uint64
	link        *record.InboxChainLink
	blocked     bool
}

func (c *RetryCandidate) ID() string { return c.id }

// Found reports whether there is an item the user may see, and Agent is the newest Agent on it, nil for none.
func (c *RetryCandidate) Found() bool                   { return c.item != nil }
func (c *RetryCandidate) Agent() *record.InboxChainLink { return c.link }

// Block keeps the item out: what it is about is kept from the user's Agents.
func (c *RetryCandidate) Block() { c.blocked = true }

func (b *Book) retryVisibleLocked(it *record.InboxItem, rules RetryRules) bool {
	return b.visibilityWithMembersAllowedLocked(it, rules.reply.visibility, rules.providers)
}

// RetryCandidates are the items to process again: the named ones, or with a filter every failed one it matches, by id.
// More than limit are not looked for: one too many says so.
func (b *Book) RetryCandidates(targets []inboxreconcile.BulkTarget, filter *inboxreconcile.BulkFilter, limit int, rules RetryRules) []*RetryCandidate {
	var batch []*RetryCandidate
	seen := map[string]bool{}
	b.mu.Lock()
	defer b.mu.Unlock()
	add := func(id, version string) {
		if seen[id] {
			return
		}
		seen[id] = true
		c := &RetryCandidate{id: id, version: version}
		if it := b.items[id]; it != nil && b.retryVisibleLocked(it, rules) {
			c.item, c.mark, c.link = it, b.mark[id], it.LatestAgentLink()
		} else if filter != nil {
			return
		}
		batch = append(batch, c)
	}
	if filter == nil {
		for _, t := range targets {
			if add(t.ID(), t.Version()); len(batch) > limit {
				break
			}
		}
		return batch
	}
	for id, it := range b.items {
		if it.Retryable() && filter.MatchItem(it.Open(), it.Connector != nil, it.Source, it.Account, it.Tier, it.Kind) {
			if add(id, record.VersionOf(it)); len(batch) > limit {
				break
			}
		}
	}
	slices.SortFunc(batch, func(x, y *RetryCandidate) int { return strings.Compare(x.id, y.id) })
	return batch
}

// Retried is what became of the items: the changed ones as the list shows them, the skipped ones each with why.
type Retried struct {
	changed           []record.InboxItem
	unchanged, failed []string
	skipped           [][2]string
}

func (r Retried) Changed() []record.InboxItem { return r.changed }
func (r Retried) Unchanged() []string         { return r.unchanged }
func (r Retried) Failed() []string            { return r.failed }
func (r Retried) Skipped() [][2]string        { return r.skipped }

// RetryMany has the candidates processed again, those that still are what they were. filtered says that they came from a
// filter: one that is gone is not reported then, and one with news after asOf is left out.
func (b *Book) RetryMany(ctx context.Context, batch []*RetryCandidate, filtered bool, asOf, now time.Time, rules RetryRules) (out Retried) {
	var writes []*Write
	var agents []*record.InboxAgent
	policy := record.CompileReplyPolicy(rules.reply.policy)
	skip := func(id, why string) { out.skipped = append(out.skipped, [2]string{id, why}) }
	b.mu.Lock()
	for _, c := range batch {
		id, it := c.id, c.item
		switch {
		case it == nil || c.blocked || !b.isCurrent(it) || !b.retryVisibleLocked(it, rules):
			if !filtered {
				skip(id, "missing")
			}
		case b.filingHoldsIDLocked(id) || ctx.Err() != nil:
			out.failed = append(out.failed, id)
		case !it.Retryable():
			out.unchanged = append(out.unchanged, id)
		case !b.sameMark(it, c.mark) || c.version != "" && c.version != record.VersionOf(it) || filtered && it.ArrivedAfter(asOf):
			skip(id, "changed")
		case !rules.on || b.PolicyTwinLocked(it) == TwinNever || policy.Enabled() && !record.ReplyPolicyAllowsQueue(it, policy):
			skip(id, "disabled")
		default:
			w := b.prepareRetryLocked(it, now)
			a := it.Agent
			if a.SessionID != "" {
				a.DeferRetry(now, it.Handling.State == record.HandlingLooking)
			}
			b.Settle(w)
			writes, agents = append(writes, w), append(agents, a)
		}
	}
	b.mu.Unlock()
	failed := b.SaveWrites(ctx, writes, "bulk handling retry")
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, w := range writes {
		agents[i].RetrySettled()
		it := w.Item()
		if failed[it.ID] || !b.isCurrent(it) || !b.retryVisibleLocked(it, rules) {
			out.failed = append(out.failed, it.ID)
			continue
		}
		out.changed = append(out.changed, it.Listed())
	}
	return out
}
