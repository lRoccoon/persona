package ledger

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The user's rules decide what stays out (a mute) and how an item is handled (a policy). The matching and the tier
// application run under the items' lock; the add/remove operations persist the rule first and then re-judge the items.

// Tag order for policy specificity: sender beats chat beats repository. The values are the connector tags' wire values.
var policyTagRank = []string{"sender", "chat", "repo"}

// Twin values a policy gives the AI twin.
const (
	TwinFirst = "first"
	TwinNever = "never"
)

// DoneByMuted marks a filing a mute caused.
const DoneByMuted = "muted"

// MutedByLocked returns the mute that covers it, nil when none does. Extension-created mutes never cover an item the
// extension rule snapshot hides. The caller holds mu.
func (b *Book) MutedByLocked(it *record.InboxItem) *InboxMute {
	return inboxcontext.MatchMute(b.mutes, record.MutesOf(it), it.Source, it.MuteSkipsSender(),
		func(o record.MuteOption) (string, string) { return o.Tag, o.Value },
		func(m *InboxMute) (string, string, string, string) {
			return m.Source, m.Tag, m.Value, m.CreatedByExtension
		},
		func() bool { return b.extRuleAllowsLocked(it) })
}

// PolicyOfLocked returns the most specific policy covering it, nil when none does. The caller holds mu.
func (b *Book) PolicyOfLocked(it *record.InboxItem) *InboxPolicy {
	return inboxautoagent.SelectPolicy(b.policies, record.MutesOf(it), policyTagRank, it.Source,
		func(p *InboxPolicy) (string, string, string) {
			if p.CreatedByExtension != "" && !b.extRuleAllowsLocked(it) {
				return "", "", ""
			}
			return p.Source, p.Tag, p.Value
		},
		func(o record.MuteOption) (string, string) { return o.Tag, o.Value })
}

// PolicyTwinLocked is the twin treatment its policy gives it: a connector owner promise keeps it theirs. The caller
// holds mu.
func (b *Book) PolicyTwinLocked(it *record.InboxItem) string {
	if it.OwnerPromiseKeepsTwin() {
		return TwinNever
	}
	if p := b.PolicyOfLocked(it); p != nil {
		return p.Twin
	}
	return ""
}

// policyAutoAgentLocked is the auto-start treatment its policy gives it. The caller holds mu.
func (b *Book) policyAutoAgentLocked(it *record.InboxItem) string {
	if p := b.PolicyOfLocked(it); p != nil && b.PolicyTwinLocked(it) != TwinNever {
		return p.AutoAgent
	}
	return ""
}

// tierPolicyLocked is p when it sets a tier and may apply to the item. The caller holds mu.
func TierPolicyLocked(it *record.InboxItem, p *InboxPolicy) *InboxPolicy {
	if p == nil || p.Tier == "" || !it.PolicyTierApplies() {
		return nil
	}
	return p
}

// policyReasonText is the reason a policy name set its tier, in the book's language.
func (b *Book) policyReasonText(name string) string {
	return i18n.T(b.UserLang(), "assistant-inbox.by_policy", i18n.Args{"name": name})
}

// MutedReasonText is the reason a mute name closed an item, in the book's language.
func (b *Book) MutedReasonText(name string) string {
	return i18n.T(b.UserLang(), "assistant-inbox.muted", i18n.Args{"name": name})
}

// applyPolicyTierLocked gives a just sorted item the tier its policy sets. It says whether it changed the item. The
// caller holds mu.
func (b *Book) ApplyPolicyTierLocked(it *record.InboxItem) bool {
	p := TierPolicyLocked(it, b.PolicyOfLocked(it))
	if p == nil || it.Tier == p.Tier || it.ExternallyRouted() && (it.Urgent || it.OwnerOK()) {
		return false
	}
	it.Tier, it.Reason = p.Tier, b.policyReasonText(p.Name)
	if it.Tier != "action" {
		it.Urgent, it.ResponseTier = false, ""
	}
	return true
}

// NoteTierLocked records the tier chain entry when the text changed. The caller holds mu.
func (b *Book) NoteTierLocked(it *record.InboxItem) {
	if e, needs := it.TierChainNote(b.UserLang()); needs {
		b.ChainAdd(it, e)
	}
}

// applyPoliciesLocked gives the open sorted items the policies cover their tier. The writes are settled so a failed
// row gets its old tier back. The caller holds mu.
func (b *Book) applyPoliciesLocked(only map[string]bool) []*Write {
	var changed []*Write
	for _, it := range b.items {
		if only != nil && !only[it.ID] || !it.Open() || it.Tier == "" || it.Handled() {
			continue
		}
		if p := TierPolicyLocked(it, b.PolicyOfLocked(it)); p == nil || it.Tier == p.Tier {
			continue
		}
		w := BeginWrite(it)
		b.ApplyPolicyTierLocked(it)
		b.NoteTierLocked(it)
		b.Settle(w)
		changed = append(changed, w)
	}
	return changed
}

// fileMutedLocked keeps done_by=read for compatibility and records the mute as the cause. The caller holds mu.
func (b *Book) FileMutedLocked(it *record.InboxItem, at time.Time, name string) {
	it.Done(at, "read")
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: at.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_muted"), By: DoneByMuted})
	it.Reason = b.MutedReasonText(name)
}

// ApplyMutesLocked files the open items the mutes cover as done, saying which mute. The writes are settled so a failed
// filing reopens the item. The caller holds mu.
func (b *Book) ApplyMutesLocked(now time.Time, only map[string]bool) []*Write {
	if len(b.mutes) == 0 {
		return nil
	}
	var changed []*Write
	for _, it := range b.items {
		if only != nil && !only[it.ID] {
			continue
		}
		if !it.Open() {
			continue
		}
		if m := b.MutedByLocked(it); m != nil {
			w := BeginWrite(it)
			b.FileMutedLocked(it, now, m.Name)
			b.Settle(w)
			changed = append(changed, w)
		}
	}
	return changed
}

// MuteOptionFor returns the source and the mute option tag names an item offers, for one tag. The caller holds mu.
func (b *Book) muteOptionForLocked(itemID, tag string) (source string, opt record.MuteOption, foundItem, hasOption bool) {
	it, ok := b.items[itemID]
	if !ok {
		return "", record.MuteOption{}, false, false
	}
	opt, has := inboxcontext.FindMuteOption(record.MutesOf(it), tag, func(o record.MuteOption) string { return o.Tag })
	return it.Source, opt, true, has
}

// MuteOptionFor is muteOptionForLocked with the items' lock taken.
func (b *Book) MuteOptionFor(itemID, tag string) (string, record.MuteOption, bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.muteOptionForLocked(itemID, tag)
}

// SyncRuleVisibility resolves the extension-rule visibility snapshot from the flows and stores it. It runs after a
// rule change and at load.
func (b *Book) SyncRuleVisibility(ctx context.Context) {
	b.mu.Lock()
	hasExt := false
	for _, m := range b.mutes {
		if m.CreatedByExtension != "" {
			hasExt = true
			break
		}
	}
	if !hasExt {
		for _, p := range b.policies {
			if p.CreatedByExtension != "" {
				hasExt = true
				break
			}
		}
	}
	b.mu.Unlock()
	snap, ok := b.flows.RuleVisibility(ctx, hasExt)
	if !ok {
		return
	}
	b.mu.Lock()
	b.extRuleVis = snap
	b.mu.Unlock()
}

// AddMute adds a mute (the same target twice is one) and files what it covers. It persists the rule before judging the
// items; a failed item write leaves the rule kept and returns ErrNotPersisted so a retry is idempotent.
func (b *Book) AddMute(ctx context.Context, m InboxMute) (InboxMute, int, error) {
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	b.mu.Lock()
	next, resolved, persist := inboxcontext.UpsertMute(b.mutes, m,
		InboxMute.SameTarget,
		func(x InboxMute) string { return x.CreatedByExtension },
		func(x *InboxMute) { x.CreatedByExtension = "" },
		func(x *InboxMute) {
			if x.ID == "" {
				x.ID = fmt.Sprintf("m%d", b.core.Now().UnixNano())
			}
			if x.CreatedAt.IsZero() {
				x.CreatedAt = b.core.Now().UTC()
			}
		})
	b.mu.Unlock()
	if persist {
		if err := b.keepMutes(ctx, next); err != nil {
			return resolved, 0, err
		}
	}
	b.SyncRuleVisibility(ctx)
	b.mu.Lock()
	changed := b.ApplyMutesLocked(b.core.Now(), b.visibleIDSet(ctx)) // filed now, not when the rule was asked for
	b.mu.Unlock()
	failed := b.SaveWrites(ctx, changed, "its filing by a mute")
	if len(failed) > 0 {
		return resolved, 0, ErrNotPersisted
	}
	return resolved, len(changed), nil
}

// RemoveMutes deletes the mutes drop selects; what they covered stays done. The smaller set is persisted first, so a
// failure leaves the mutes in memory and a retry removes them cleanly.
func (b *Book) RemoveMutes(ctx context.Context, drop func(InboxMute) bool) error {
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	b.mu.Lock()
	next := deleteRules(b.mutes, drop)
	removed := len(next) != len(b.mutes)
	b.mu.Unlock()
	if !removed {
		return nil
	}
	return b.keepMutes(ctx, next)
}

// ListedMutes returns the mutes as copies; source names are filled by the caller through SourceName.
func (b *Book) ListedMutes() []InboxMute {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.mutes)
}

// SetPolicy adds or changes a policy and applies its tier to the open items. It persists before memory changes. kept says
// the policy itself is stored: what follows from it must happen even when an item's row failed (ErrNotPersisted).
func (b *Book) SetPolicy(ctx context.Context, p InboxPolicy) (saved InboxPolicy, applied int, kept bool, err error) {
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	now := b.core.Now().UTC()
	b.mu.Lock()
	next, resolved, found := inboxcontext.UpsertPolicy(b.policies, p,
		func(x InboxPolicy) bool { return x.ID != "" },
		func(x, in InboxPolicy) bool {
			return in.ID != "" && x.ID == in.ID || in.ID == "" && x.SameTarget(in)
		},
		func(x, in InboxPolicy) (InboxPolicy, bool) {
			x.Tier, x.Twin, x.AutoAgent, x.CreatedByExtension, x.UpdatedAt = in.Tier, in.Twin, in.AutoAgent, in.CreatedByExtension, now
			return x, x.Tier == "" && x.Twin == "" && x.AutoAgent == ""
		},
		func(x *InboxPolicy) {
			x.ID, x.CreatedAt, x.UpdatedAt = fmt.Sprintf("p%d", b.core.Now().UnixNano()), now, now
		})
	b.mu.Unlock()
	if !found {
		return resolved, 0, false, ErrNoPolicy
	}
	if err := b.keepPolicies(ctx, next); err != nil {
		return resolved, 0, false, err
	}
	b.SyncRuleVisibility(ctx)
	b.mu.Lock()
	changed := b.applyPoliciesLocked(b.visibleIDSet(ctx))
	b.mu.Unlock()
	failed := b.SaveWrites(ctx, changed, "its tier by a policy")
	if len(failed) > 0 {
		return resolved, 0, true, ErrNotPersisted
	}
	return resolved, len(changed), true, nil
}

// RemovePolicy deletes the policies drop selects. It reports whether any was removed.
func (b *Book) RemovePolicy(ctx context.Context, drop func(InboxPolicy) bool) (bool, error) {
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	b.mu.Lock()
	next := deleteRules(b.policies, drop)
	removed := len(next) != len(b.policies)
	b.mu.Unlock()
	if !removed {
		return false, nil
	}
	if err := b.keepPolicies(ctx, next); err != nil {
		return true, err
	}
	return true, nil
}

// PolicyPatchAllowed reports whether a policy id exists and, for an extension request, its rule is visible under the
// boundary snapshot. An owner request only needs the id to exist.
func (b *Book) PolicyPatchAllowed(id string, ext bool, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.policies {
		if p.ID != id {
			continue
		}
		return !ext || b.RuleVisibleLocked(p.Source, p.Tag, p.Value, cfg, allowed)
	}
	return false
}

// ListedPolicies returns the policies as copies.
func (b *Book) ListedPolicies() []InboxPolicy {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.policies)
}

func deleteRules[R any](rules []R, drop func(R) bool) []R {
	out := make([]R, 0, len(rules))
	for _, r := range rules {
		if !drop(r) {
			out = append(out, r)
		}
	}
	return out
}
