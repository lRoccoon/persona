package record

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// What the user's reply policy (inbox.reply_policy) says about one item: whether it covers the item, and whether a
// draft, a confirmation or a send still has the authorization it was given. Asking the classifier is the caller's.
// The legacy schema and the compiled one each interpret only their own configuration fields.

const (
	ReplyRouteOwnerDraft = "owner_draft"
	ReplyRouteBot        = "bot"
	ReplyRouteOwnerOnly  = "owner_only"
	ReplyRouteNoReply    = "no_reply"
)

// Default reply-policy category names mapped on the server when inbox.reply_policy.categories is omitted.
const (
	// Normal owner-draftable category.
	ReplyCategoryRoutineReply = "routine_reply"

	// Four owner-only categories: must never produce an AI owner draft or confirmed suggestion send.
	ReplyCategoryApprovalCommitment = "approval_commitment"
	ReplyCategorySensitivePersonal  = "sensitive_personal"
	ReplyCategoryExternalPublic     = "external_public"
	ReplyCategoryEscalationDecision = "escalation_decision"

	// Five bot categories: must never produce an AI owner draft or confirmed suggestion send.
	ReplyCategoryBotNotification = "bot_notification"
	ReplyCategorySystemAlert     = "system_alert"
	ReplyCategoryWorkflowNotice  = "workflow_notice"
	ReplyCategoryAutomatedDigest = "automated_digest"
	ReplyCategoryBotCommand      = "bot_command"

	// No-reply category.
	ReplyCategoryNoReply = "no_reply"
)

// Why a reply policy refuses. A missing or stale authorization never sends.
var (
	ErrCannotReply                = i18n.ErrEnglish("inbox-errors.cannot_reply")
	ErrReplyPolicyDenied          = ErrCannotReply
	ErrReplyPolicyBlocked         = i18n.ErrEnglish("inbox-errors.reply_policy_blocked")
	ErrReplyPolicyUnknownCategory = errors.New("unknown reply policy category")
	ErrReplyPolicyStaleSnapshot   = errors.New("stale reply policy snapshot")
	ErrReplyPolicyMissingSnapshot = errors.New("missing reply policy snapshot")
	errReplyPolicyInvalidRoute    = errors.New("invalid reply policy route")
)

// ReplyPolicySpec is the compiled, immutable server-side reply policy for one evaluation.
type ReplyPolicySpec struct {
	enabled                  bool
	revision                 string
	categories               map[string]string // normalized category -> raw route ("" marks conflicting duplicate keys invalid)
	names                    []string          // sorted category names offered to the classifier
	sources                  map[string]bool
	requireIndependentReview bool
	rules                    string
	timeout                  time.Duration
}

// Enabled reports whether a compiled policy is on.
func (p ReplyPolicySpec) Enabled() bool { return p.enabled }

// Revision is the policy's effective revision.
func (p ReplyPolicySpec) Revision() string { return p.revision }

// Scoped reports whether the policy names the sources it covers.
func (p ReplyPolicySpec) Scoped() bool { return len(p.sources) > 0 }

// Reviewed reports whether a second classification has to agree.
func (p ReplyPolicySpec) Reviewed() bool { return p.requireIndependentReview }

// Offered are the category names the classifier chooses from, and the user's rules for choosing.
func (p ReplyPolicySpec) Offered() (names []string, rules string) { return p.names, p.rules }

// Timeout is how long one classification may take.
func (p ReplyPolicySpec) Timeout() time.Duration { return p.timeout }

// FailedRoute is the route of an item that could not be classified: owner only, unless the policy routes "unknown".
func (p ReplyPolicySpec) FailedRoute() string {
	if route := p.categories["unknown"]; inboxsend.ValidReplyPolicyRoute(route) {
		return route
	}
	return assistantwire.ReplyRouteOwnerOnly
}

// ReplyPolicySubject is what the classifier is shown of an item, and the content version its answer holds for.
type ReplyPolicySubject struct {
	id, title, sender, source, kind, context, contentVersion string
	truncated, merged                                        bool
}

// ReplyPolicySubjectOf copies it for a classification outside the lock.
func ReplyPolicySubjectOf(it *InboxItem) ReplyPolicySubject {
	return ReplyPolicySubject{
		id: it.ID, title: it.Title, sender: it.Sender, source: it.Source, kind: it.Kind, context: it.Context,
		contentVersion: ReplyPolicyContentVersion(it), truncated: ReplyPolicyContextTruncated(it), merged: len(ReplyPolicySourceSet(it)) > 1,
	}
}

// NewReplyPolicySubject is text with no item behind it, to try a policy on.
func NewReplyPolicySubject(id, context string) ReplyPolicySubject {
	return ReplyPolicySubject{id: id, context: context, contentVersion: id}
}

// WithInstruction adds what the user told the draft to say.
func (s ReplyPolicySubject) WithInstruction(e *InboxChainEntry) ReplyPolicySubject {
	if e != nil {
		s.context += "\n\nOwner draft instruction:\n" + e.Detail
	}
	return s
}

func (s ReplyPolicySubject) ID() string             { return s.id }
func (s ReplyPolicySubject) ContentVersion() string { return s.contentVersion }

// Truncated reports whether part of the conversation is missing: a partial input cannot authorize a draft.
func (s ReplyPolicySubject) Truncated() bool { return s.truncated }

// Merged reports whether the item holds text of more than one source.
func (s ReplyPolicySubject) Merged() bool { return s.merged }

// Input is the classifier's input for replyText.
func (s ReplyPolicySubject) Input(language, replyText string) prompts.InboxReplyPolicyInput {
	return prompts.InboxReplyPolicyInput{Language: language, Title: s.title, Sender: s.sender, Source: s.source, Kind: s.kind,
		Context: s.context, ReplyText: strings.TrimSpace(replyText)}
}

// replyPolicyCovers selects sources explicitly, or every source when an enabled policy has no source list. A disabled
// or nil policy is the compatibility path: none of the gates changes existing behavior.
func replyPolicyCovers(input any, source string) bool {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if cfg == nil || !cfg.Enabled {
		return false
	}
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		policy := CompileReplyPolicy(cfg)
		if !policy.enabled {
			return false
		}
		if len(policy.sources) == 0 {
			return true
		}
		return policy.sources[strings.TrimSpace(source)]
	}
	if len(cfg.Sources) == 0 {
		return true
	}
	for _, candidate := range cfg.Sources {
		if candidate == source {
			return true
		}
	}
	return false
}

func ReplyPolicySourcesApply(input any, sources []string) bool {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		policy := CompileReplyPolicy(cfg)
		if !policy.enabled {
			return false
		}
		if len(policy.sources) == 0 {
			return true
		}
	}
	for _, source := range sources {
		if replyPolicyCovers(cfg, source) {
			return true
		}
	}
	return false
}

// ReplyPolicyApplies follows merged text, not just the survivor's current source. ReplyContentSources survives Undo
// because Undo does not remove the member text already copied into the survivor's context.
func ReplyPolicyApplies(input any, it *InboxItem) bool {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return CompileReplyPolicy(cfg).AppliesTo(it)
	}
	return it != nil && ReplyPolicySourcesApply(cfg, ReplyPolicySourceSet(it))
}

func ReplyRoute(category string, input any) string {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if cfg == nil || !cfg.Enabled {
		return ""
	}
	category = strings.TrimSpace(category)
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		_, route, err := CompileReplyPolicy(cfg).Resolve(category)
		if err != nil {
			return ReplyRouteOwnerOnly
		}
		return route
	}
	return inboxsend.LegacyReplyRouteFor(category, cfg)
}

// ReplyPolicyClassificationCurrent is the legacy schema's "classify again?" check. The compiled schema never asks it:
// its gates authorize through ReplyPolicySpec.allowsOwnerDraft, so a compiled configuration is never current here.
func ReplyPolicyClassificationCurrent(it *InboxItem, input any) bool {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return false
	}
	if it == nil {
		return false
	}
	if !ReplyPolicyApplies(cfg, it) {
		return true
	}
	if it.ReplyClassifiedOf == "" || it.ReplyClassifiedOf != ReplyPolicyContentVersion(it) || it.ReplyPolicyRev == "" || it.ReplyPolicyRev != cfg.Revision {
		return false
	}
	// A definitively non-draft result is already fail closed, including an unknown produced by a failed review. Only an
	// owner-draft route needs the independent review bit; turning that requirement on reclassifies an existing draft.
	if ReplyRoute(it.ReplyCategory, cfg) != ReplyRouteOwnerDraft {
		return true
	}
	return !cfg.RequireIndependentReview || it.ReplyReviewed
}

func ReplyPolicySnapshotCurrent(it *InboxItem, input any) bool {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if it == nil || !ReplyPolicyApplies(cfg, it) {
		return true
	}
	if !ReplyPolicyClassificationCurrent(it, cfg) {
		return false
	}
	route := ReplyRoute(it.ReplyCategory, cfg)
	return route == ReplyRouteOwnerDraft && it.ReplyMode == route
}

// ReplyPolicyQueuePending leaves a not-yet-classified item queued without starting work. The next pass classifies it;
// only a current, definitively non-owner-draft route is released like TwinNever.
func ReplyPolicyQueuePending(it *InboxItem, cfg *assistantwire.InboxReplyPolicyConfig) bool {
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return false
	}
	return ReplyPolicyApplies(cfg, it) && inboxsend.ValidLegacyReplyPolicyConfig(cfg) && !ReplyPolicyClassificationCurrent(it, cfg)
}

func ReplyPolicyQueueBlocked(it *InboxItem, cfg *assistantwire.InboxReplyPolicyConfig) bool {
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return false
	}
	if !ReplyPolicyApplies(cfg, it) {
		return false
	}
	if !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return true
	}
	if !ReplyPolicyClassificationCurrent(it, cfg) {
		return false
	}
	route := ReplyRoute(it.ReplyCategory, cfg)
	return route != ReplyRouteOwnerDraft || it.ReplyMode != route
}

func ReplyPolicySuggestionGate(it *InboxItem, kind string, cfg *assistantwire.InboxReplyPolicyConfig) error {
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		policy := CompileReplyPolicy(cfg)
		if kind != SuggestReply && kind != SuggestAgent || !policy.AppliesTo(it) {
			return nil
		}
		return policy.AllowsOwnerDraft(it.ReplyPolicy, ReplyPolicyContentVersion(it))
	}
	if (kind != SuggestReply && kind != SuggestAgent) || !ReplyPolicyApplies(cfg, it) {
		return nil
	}
	if !ReplyPolicySnapshotCurrent(it, cfg) {
		return ErrReplyPolicyDenied
	}
	return nil
}

// ReplyPolicyActionGate binds both reply and Agent confirmations to the classification the owner saw. In particular,
// an Agent suggestion created before a policy was enabled, or before its category became restricted, cannot execute.
func ReplyPolicyActionGate(it *InboxItem, g *InboxSuggestion, cfg *assistantwire.InboxReplyPolicyConfig) error {
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		policy := CompileReplyPolicy(cfg)
		if g == nil || g.Kind != SuggestReply && g.Kind != SuggestAgent || !policy.AppliesTo(it) {
			return nil
		}
		return VerifyReplyPolicySuggestion(it, g, SuggestionAttempt(it, g.Version), policy)
	}
	if g == nil || g.Kind != SuggestReply && g.Kind != SuggestAgent || !ReplyPolicyApplies(cfg, it) {
		return nil
	}
	if !ReplyPolicySnapshotCurrent(it, cfg) || g.ReplyCategory != it.ReplyCategory || g.ReplyMode != it.ReplyMode ||
		g.ReplyClassifiedOf != it.ReplyClassifiedOf || g.ReplyPolicyRev != it.ReplyPolicyRev || g.ReplyReviewed != it.ReplyReviewed {
		return ErrReplyPolicyDenied
	}
	return nil
}

func ReplyPolicySendGate(it *InboxItem, g *InboxSuggestion, cfg *assistantwire.InboxReplyPolicyConfig) error {
	// Compiled suggestions are authorized by VerifyReplyPolicySuggestion / VerifyReplyPolicySendAttempt,
	// which preserve the durable-attempt error mapping. This early gate belongs only to the legacy field snapshot.
	if inboxsend.IsLegacyReplyPolicyConfig(cfg) && g != nil && g.Kind == SuggestReply && ReplyPolicyApplies(cfg, it) {
		return ReplyPolicyActionGate(it, g, cfg)
	}
	return nil
}

// AgentActionRefused reports whether the policy refuses what g hands to an Agent or back to its conversation.
func AgentActionRefused(it *InboxItem, g *InboxSuggestion, cfg *assistantwire.InboxReplyPolicyConfig) bool {
	if inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return ReplyPolicyActionGate(it, g, cfg) != nil
	}
	return VerifyReplyPolicySuggestion(it, g, nil, CompileReplyPolicy(cfg)) != nil
}

// LegacyReplyActionGate is ReplyPolicyActionGate under the legacy schema only: the compiled one records why it refuses.
func LegacyReplyActionGate(it *InboxItem, g *InboxSuggestion, cfg *assistantwire.InboxReplyPolicyConfig) error {
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return nil
	}
	return ReplyPolicyActionGate(it, g, cfg)
}

// MirroredLegacyReply identifies the AI draft exposed to old clients through agent.draft. A direct owner-authored reply
// without this mirror stays on the legacy /reply path; a reply that edits the mirrored draft is still an AI suggestion
// confirmation and must pass the same edit veto and snapshot authorization as the versioned suggestion API.
func MirroredLegacyReply(it *InboxItem) *InboxSuggestion {
	if it == nil || it.Agent == nil || it.Agent.State != AgentDrafted {
		return nil
	}
	g := CurrentSuggestion(it)
	if g == nil || g.Kind != SuggestReply || g.Handback || it.Agent.Draft == "" || it.Agent.Draft != g.Text || SuggestionAttempt(it, g.Version) != nil {
		return nil
	}
	return g
}

// ReplyInstructionForSuggestion returns the latest owner rewrite instruction not consumed by a later owner decision.
// Reported progress and other unrelated chain entries do not consume it. A published replacement carries the chain ID,
// but that ID authorizes only the identical generated text; every changed replacement needs its own classification.
func ReplyInstructionForSuggestion(it *InboxItem, proposedText string, input any) (*InboxChainEntry, bool) {
	if it == nil {
		return nil, false
	}
	instruction := it.ReplyInstruction
	if instruction == nil {
		instruction = ChainReplyInstruction(it.Chain)
	}
	if instruction == nil {
		return nil, false
	}
	g := CurrentSuggestion(it)
	needsClassification := instruction.ID == "" || g == nil || g.ReplyInstruction != instruction.ID || g.Text != proposedText
	if !needsClassification {
		switch policy := input.(type) {
		case ReplyPolicySpec:
			needsClassification = policy.AllowsOwnerDraft(g.ReplyPolicy, ReplyPolicyContentVersion(it)) != nil
		default:
			cfg := inboxsend.ReplyPolicyConfigOf(input)
			if inboxsend.IsLegacyReplyPolicyConfig(cfg) {
				needsClassification = ReplyPolicyActionGate(it, g, cfg) != nil
			} else {
				needsClassification = CompileReplyPolicy(cfg).AllowsOwnerDraft(g.ReplyPolicy, ReplyPolicyContentVersion(it)) != nil
			}
		}
	}
	return instruction, needsClassification
}

func SnapshotReplyPolicy(g *InboxSuggestion, it *InboxItem, input any) {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if g == nil || g.Kind != SuggestReply && g.Kind != SuggestAgent || !ReplyPolicyApplies(cfg, it) {
		return
	}
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		g.ReplyPolicy = CloneReplyPolicySnapshot(it.ReplyPolicy)
		return
	}
	g.ReplyCategory, g.ReplyMode = it.ReplyCategory, it.ReplyMode
	g.ReplyClassifiedOf, g.ReplyPolicyRev, g.ReplyReviewed = it.ReplyClassifiedOf, it.ReplyPolicyRev, it.ReplyReviewed
}

func CloneReplyPolicySnapshot(s *InboxReplyPolicySnapshot) *InboxReplyPolicySnapshot {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func SameReplyPolicyBinding(a, b *InboxReplyPolicySnapshot) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Category == b.Category &&
		a.Route == b.Route &&
		a.ContentVersion == b.ContentVersion &&
		a.PolicyRevision == b.PolicyRevision &&
		a.Reviewed == b.Reviewed
}

// CompileReplyPolicy normalizes inbox.reply_policy and derives a deterministic effective policy revision.
// Disabled or zero-value configuration returns an inactive spec so existing behavior stays byte-for-byte identical.
func CompileReplyPolicy(input any) ReplyPolicySpec {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if cfg == nil || !cfg.Enabled || inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		return ReplyPolicySpec{}
	}
	rev, cats, names, sources, rules, timeout := inboxsend.CompileReplyPolicyFields(*cfg, DefaultReplyPolicyCategories(), 30*time.Second)
	return ReplyPolicySpec{
		enabled:                  true,
		revision:                 rev,
		categories:               cats,
		names:                    names,
		sources:                  sources,
		requireIndependentReview: cfg.RequireIndependentReview,
		rules:                    rules,
		timeout:                  timeout,
	}
}

func CompiledReplyPolicyPending(it *InboxItem, policy ReplyPolicySpec) bool {
	s := it.ReplyPolicy
	if s == nil {
		return inboxreconcile.CompiledReplyPolicyPending(policy.AppliesTo(it), false, "", "", "", "", "", false, false)
	}
	return inboxreconcile.CompiledReplyPolicyPending(policy.AppliesTo(it), true,
		s.ContentVersion, ReplyPolicyContentVersion(it), s.PolicyRevision, policy.revision, s.Error, policy.requireIndependentReview, s.Reviewed)
}

// ReplyPolicyAllowsQueue is Gate 1's enforcement check in escalateWithPolicy and startInboxAgents.
func ReplyPolicyAllowsQueue(it *InboxItem, policy ReplyPolicySpec) bool {
	if !policy.AppliesTo(it) {
		return true
	}
	return policy.AllowsOwnerDraft(it.ReplyPolicy, ReplyPolicyContentVersion(it)) == nil
}

// VerifyReplyPolicySuggestion checks that g has a valid, fresh, owner_draft reply-policy snapshot matching
// the item's current content version and the live policy revision.
func VerifyReplyPolicySuggestion(it *InboxItem, g *InboxSuggestion, a *InboxSuggestionAttempt, policy ReplyPolicySpec) error {
	if !policy.AppliesTo(it) {
		return nil
	}
	cv := ReplyPolicyContentVersion(it)
	if err := policy.AllowsOwnerDraft(g.ReplyPolicy, cv); err != nil {
		return err
	}
	if !SameReplyPolicyBinding(g.ReplyPolicy, it.ReplyPolicy) {
		return ErrReplyPolicyStaleSnapshot
	}
	if a != nil {
		attemptSnap := &InboxReplyPolicySnapshot{
			Category:       a.Category,
			Route:          a.Route,
			ContentVersion: a.ContentVersion,
			PolicyRevision: a.PolicyRevision,
			Reviewed:       a.Reviewed,
		}
		if err := policy.AllowsOwnerDraft(attemptSnap, cv); err != nil {
			return err
		}
	}
	return nil
}

// VerifyReplyPolicySendAttempt is the synchronous pre-dispatch recheck immediately before the sender call
// (and again under once.mu in replyInboxDoMode) to prevent stale policy revisions or content changes from sending.
func VerifyReplyPolicySendAttempt(it *InboxItem, a *InboxSuggestionAttempt, policy ReplyPolicySpec) error {
	if !policy.AppliesTo(it) {
		return nil
	}
	if a == nil {
		return ErrReplyPolicyMissingSnapshot
	}
	cv := ReplyPolicyContentVersion(it)
	attemptSnap := &InboxReplyPolicySnapshot{
		Category:       a.Category,
		Route:          a.Route,
		ContentVersion: a.ContentVersion,
		PolicyRevision: a.PolicyRevision,
		Reviewed:       a.Reviewed,
	}
	if err := policy.AllowsOwnerDraft(attemptSnap, cv); err != nil {
		return err
	}
	// The final-text veto may legitimately classify an edited reply differently from its original card. Bind the frozen
	// proposal to the item's authorization, while attemptSnap above independently authorizes the exact outgoing text.
	if a.Proposal == nil || !SameReplyPolicyBinding(a.Proposal.ReplyPolicy, it.ReplyPolicy) {
		return ErrReplyPolicyStaleSnapshot
	}
	return nil
}

// OwnerOnlyReplyPolicyCategories returns the four default owner-only categories.
func OwnerOnlyReplyPolicyCategories() []string {
	return []string{
		ReplyCategoryApprovalCommitment,
		ReplyCategorySensitivePersonal,
		ReplyCategoryExternalPublic,
		ReplyCategoryEscalationDecision,
	}
}

// BotReplyPolicyCategories returns the five default bot categories.
func BotReplyPolicyCategories() []string {
	return []string{
		ReplyCategoryBotNotification,
		ReplyCategorySystemAlert,
		ReplyCategoryWorkflowNotice,
		ReplyCategoryAutomatedDigest,
		ReplyCategoryBotCommand,
	}
}

// DefaultReplyPolicyCategories returns a copy of the built-in server-side category-to-route table.
func DefaultReplyPolicyCategories() map[string]string {
	return map[string]string{
		ReplyCategoryRoutineReply:       assistantwire.ReplyRouteOwnerDraft,
		ReplyCategoryApprovalCommitment: assistantwire.ReplyRouteOwnerOnly,
		ReplyCategorySensitivePersonal:  assistantwire.ReplyRouteOwnerOnly,
		ReplyCategoryExternalPublic:     assistantwire.ReplyRouteOwnerOnly,
		ReplyCategoryEscalationDecision: assistantwire.ReplyRouteOwnerOnly,
		ReplyCategoryBotNotification:    assistantwire.ReplyRouteBot,
		ReplyCategorySystemAlert:        assistantwire.ReplyRouteBot,
		ReplyCategoryWorkflowNotice:     assistantwire.ReplyRouteBot,
		ReplyCategoryAutomatedDigest:    assistantwire.ReplyRouteBot,
		ReplyCategoryBotCommand:         assistantwire.ReplyRouteBot,
		ReplyCategoryNoReply:            assistantwire.ReplyRouteNoReply,
	}
}

// Resolve maps a classifier-produced category name to a validated server route.
// Unknown categories and invalid routes always fail closed.
func (p ReplyPolicySpec) Resolve(category string) (normCat, route string, err error) {
	normCat = strings.ToLower(strings.TrimSpace(category))
	if normCat == "" {
		return "", "", ErrReplyPolicyUnknownCategory
	}
	raw, ok := p.categories[normCat]
	if !ok {
		return normCat, "", ErrReplyPolicyUnknownCategory
	}
	if !inboxsend.ValidReplyPolicyRoute(raw) {
		return normCat, "", errReplyPolicyInvalidRoute
	}
	return normCat, raw, nil
}

func (p ReplyPolicySpec) AppliesTo(it *InboxItem) bool {
	if !p.enabled || it == nil {
		return false
	}
	if len(p.sources) == 0 {
		return true
	}
	for _, source := range ReplyPolicySourceSet(it) {
		if p.sources[source] {
			return true
		}
	}
	return false
}

// AllowsOwnerDraft checks whether snap authorizes owner-draft handling for the given content version
// under the live policy. Every missing, errored, stale, unknown, invalid, or non-owner_draft state fails closed.
func (p ReplyPolicySpec) AllowsOwnerDraft(snap *InboxReplyPolicySnapshot, contentVersion string) error {
	if !p.enabled {
		return nil
	}
	if snap == nil {
		return ErrReplyPolicyMissingSnapshot
	}
	if snap.Error != "" {
		return fmt.Errorf("%w: %s", ErrReplyPolicyBlocked, snap.Error)
	}
	if contentVersion == "" || snap.ContentVersion != contentVersion || snap.PolicyRevision != p.revision {
		return ErrReplyPolicyStaleSnapshot
	}
	normCat, route, err := p.Resolve(snap.Category)
	if err != nil {
		return err
	}
	if snap.Category != normCat || snap.Route != route || route != assistantwire.ReplyRouteOwnerDraft {
		return fmt.Errorf("%w: category %q routes to %q", ErrReplyPolicyBlocked, normCat, route)
	}
	if p.requireIndependentReview && !snap.Reviewed {
		return fmt.Errorf("%w: independent review is required", ErrReplyPolicyMissingSnapshot)
	}
	return nil
}
