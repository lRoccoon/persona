package assistant

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Policies (docs/assistant/inbox.md "Policies", #5747): the user says, for a chat, a sender or a repository, how its items are
// handled: the tier they get (always Needs you, FYI, noise) and what the AI twin does with them (takes them first, never
// touches them). A policy matches what a mute matches (record.MutesOf: the same tags, read off the item, the same for every
// source) and is decided here, in code, not by a model: the tier is set after triage (the model's or the rules'), so
// the summary and the title stay; the twin's part is read when the inbox escalates and queues. A mute wins over a
// policy (the item is filed); among policies the most specific tag wins (sender, then chat, then repository).

// What a policy does with the AI twin.
const (
	TwinFirst = "first" // escalated even when not Needs you, and started before the others
	TwinNever = "never" // never escalated: the item stays the user's
)

//go:fix inline
type InboxPolicy = ledger.InboxPolicy

// setPolicy adds a policy or, when one for the same target is there (set by id or by target), changes its tier and
// twin to p's; a policy that then sets neither is removed. It persists before memory changes (a failed save changes
// nothing, a retry is idempotent), applies the tiers to the open items and returns the policy and how many it changed.
// When some of those items' rows fail, they keep their old tier and it returns errInboxNotPersisted: the policy stays
// kept, and setting it again (the same target, idempotent) applies it to them.
func (s *Service) setPolicy(ctx context.Context, p InboxPolicy) (InboxPolicy, int, error) {
	saved, applied, kept, err := s.inbox.SetPolicy(ctx, p)
	if !kept {
		return saved, 0, err
	}
	reconcileInboxAutoStarts(ctx, s)
	if saved.Twin == TwinFirst {
		s.handInbox(ctx) // what it covers may be the twin's now; the kept policy's twin part holds either way
	}
	return saved, applied, err
}

// removePolicy takes policies drop says yes to away; the items keep the tier they gave them (the next triage decides again).
func (s *Service) removePolicy(ctx context.Context, drop func(InboxPolicy) bool) (bool, error) {
	removed, err := s.inbox.RemovePolicy(ctx, drop)
	if err != nil {
		return removed, err
	}
	if removed {
		reconcileInboxAutoStarts(ctx, s)
	}
	return removed, nil
}

// listedPolicies are the policies with their source's name.
func (s *Service) listedPolicies() []InboxPolicy {
	policies := s.inbox.ListedPolicies()
	for i := range policies {
		policies[i].SourceName = s.inbox.sourceName(policies[i].Source)
	}
	return policies
}

var errNoPolicyOption = i18n.ErrEnglish("inbox-errors.cannot_policy")

// errNoPolicy is the ledger's same sentinel so errors.Is matches across the root and the ledger.
var errNoPolicy = ledger.ErrNoPolicy

func validatePolicyFields(tier, twin, autoAgent string) error {
	if key := inboxautoagent.ValidatePolicyFields(tier, twin, autoAgent); key != "" {
		return i18n.ErrEnglish(key)
	}
	return nil
}

func (s *Service) inboxPolicyRoutes() {
	savePolicy := func(ctx context.Context, p InboxPolicy) (any, error) {
		saved, applied, err := s.setPolicy(ctx, p)
		if err != nil {
			return nil, err
		}
		saved.SourceName, saved.CreatedByExtension = s.inbox.sourceName(saved.Source), inboxcontext.ShownCreator(ctx, saved.CreatedByExtension)
		return map[string]any{"policy": saved, "applied": applied}, nil
	}
	s.handle("GET /api/v1/inbox/policies", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleList(inboxVisGate(s), w, r, "policies", s.listedPolicies, s.inbox.VisibleGroupChats,
			func(p *InboxPolicy) (string, string, string) { return p.Source, p.Tag, p.Value },
			func(p *InboxPolicy) *string { return &p.CreatedByExtension })
	})
	s.handle("POST /api/v1/inbox/policies", func(w http.ResponseWriter, r *http.Request) {
		type policyIn struct {
			ItemID    string `json:"item_id"`
			Tag       string `json:"tag"`
			Tier      string `json:"tier"`
			Twin      string `json:"twin"`
			AutoAgent string `json:"auto_agent"`
		}
		inboxcontext.ServeInboxItemRule(inboxVisGate(s), w, r,
			func(in policyIn) string { return in.ItemID },
			func(in policyIn) error { return validatePolicyFields(in.Tier, in.Twin, in.AutoAgent) },
			func(in policyIn) (string, MuteOption, bool, bool) {
				return s.inbox.MuteOptionFor(in.ItemID, in.Tag)
			},
			func(opt MuteOption) string { return opt.Tag }, errNoPolicyOption,
			func(ctx context.Context, in policyIn, src string, opt MuteOption) (any, error) {
				return savePolicy(ctx, InboxPolicy{
					Source: src, Tag: opt.Tag, Value: opt.Value, Name: opt.Name,
					Tier: in.Tier, Twin: in.Twin, AutoAgent: in.AutoAgent,
					CreatedByExtension: inboxcontext.RuleCreator(ctx),
				})
			})
	})
	s.handle("PATCH /api/v1/inbox/policies/{id}", func(w http.ResponseWriter, r *http.Request) {
		type patchIn struct {
			Tier      string `json:"tier"`
			Twin      string `json:"twin"`
			AutoAgent string `json:"auto_agent"`
		}
		inboxcontext.ServeInboxPolicyPatch(inboxVisGate(s), w, r,
			func(in patchIn) error { return validatePolicyFields(in.Tier, in.Twin, in.AutoAgent) },
			func(id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) bool {
				return s.inbox.PolicyPatchAllowed(id, ext, visCfg, allowed)
			},
			errNoPolicy,
			func(ctx context.Context, id string, in patchIn) (any, error) {
				return savePolicy(ctx, InboxPolicy{ID: id, Tier: in.Tier, Twin: in.Twin, AutoAgent: in.AutoAgent, CreatedByExtension: inboxcontext.RuleCreator(ctx)})
			})
	})
	s.handle("DELETE /api/v1/inbox/policies/{id}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleDelete(inboxVisGate(s), w, r,
			func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) error {
				_, err := s.removePolicy(ctx, func(p InboxPolicy) bool {
					return p.ID == id && (!ext || s.inbox.RuleVisibleLocked(p.Source, p.Tag, p.Value, visCfg, allowed))
				})
				return err
			})
	})
}

// applyRuledPolicies gives the round's items its rules triaged (a connector's tier, no model to wait for) their
// policy's tier; the ones the model sorts get it when it answers. Under b.mu.
func (b *inboxBook) applyRuledPolicies(items []*InboxItem) {
	for _, it := range items {
		if it.Open() && it.Tier != "" && it.Tiered() && !it.Handled() {
			b.RoundWrite(it)
			b.ApplyPolicyTierLocked(it)
		}
	}
}
