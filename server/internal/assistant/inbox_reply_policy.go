package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Server-side reply policy gates for Inbox owner drafts. The legacy Task 2 schema and the upstream compiled schema
// share the same fresh visibility boundary, but each interprets only its own explicit configuration fields.

// classifyReplyPolicyInput returns only a category. The server, not the model, maps it to a route. Independent review
// is a second invocation that must reach the same category without seeing the first answer. An owner edit includes the
// original conversation: words such as "yes, go ahead" derive their authority from that context, not from the edit alone.
func (s *Service) classifyReplyPolicyInput(ctx context.Context, inputCfg any, in prompts.InboxReplyPolicyInput) (string, error) {
	cfg := inboxsend.ReplyPolicyConfigOf(inputCfg)
	if cfg != nil && !inboxsend.IsLegacyReplyPolicyConfig(cfg) {
		data := record.NewReplyPolicySubject("reply-policy-test", in.Context)
		snap, err := s.classifyReplyPolicy(ctx, record.CompileReplyPolicy(cfg), data, in.ReplyText)
		if snap == nil {
			return "", err
		}
		return snap.Category, err
	}
	if cfg == nil {
		return "unknown", errors.New("missing reply policy config")
	}
	if !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return "unknown", errors.New("invalid reply policy config")
	}
	if strings.TrimSpace(in.Text) == "" {
		return "unknown", errors.New("empty reply policy input")
	}
	input := prompts.RenderInboxReplyPolicyInput(in)
	classify := func(system string) (string, error) {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		raw, err := s.inboxModelComplete(cctx, purposeTriage, prompts.RenderJSONOnly(system), input, 1024)
		if err != nil {
			return "", err
		}
		category, err := inboxsend.StrictReplyPolicyCategory(raw)
		if err != nil {
			return "", err
		}
		if !inboxsend.LegacyReplyPolicyCategories[category] {
			return "", errors.New("invalid reply policy category")
		}
		return category, nil
	}
	category, err := classify(prompts.RenderInboxReplyPolicy())
	if err != nil {
		return "unknown", err
	}
	if cfg.RequireIndependentReview {
		reviewed, err := classify(prompts.RenderInboxReplyPolicyReview())
		if err != nil {
			return "unknown", err
		}
		if reviewed != category {
			return "unknown", errors.New("reply policy review disagreed")
		}
	}
	return category, nil
}

func (s *Service) classifyReplyPolicyText(ctx context.Context, cfg *assistantwire.InboxReplyPolicyConfig, text string) (string, error) {
	return s.classifyReplyPolicyInput(ctx, cfg, prompts.InboxReplyPolicyInput{Text: text})
}

// classifyInboxReplyPolicies classifies actionable items before their queue pass under the legacy schema (the compiled
// schema classifies in gateReplyPolicyQueue). Failures are persisted as unknown / owner_only for this exact content and
// policy revision, so a model outage cannot turn into a draft on a later gate.
func (s *Service) classifyInboxReplyPolicies(ctx context.Context, input any) {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) || !cfg.Enabled || !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return
	}
	b := &s.inbox
	b.Hold()
	var todo []*InboxItem
	for _, it := range b.Held().Items() {
		if it.VisibilityExcluded || !it.Open() || !record.ReplyPolicyApplies(cfg, it) {
			continue
		}
		// Classification runs before escalation. TwinFirst can enqueue an already-tiered FYI item, and an existing
		// handling session can receive work outside TierAction; both need a snapshot before the queue pass.
		if it.Tier != TierAction && b.PolicyTwinLocked(it) != TwinFirst && !it.Handled() {
			continue
		}
		stale := it.ReplyClassifiedOf != record.ReplyPolicyContentVersion(it) || it.ReplyPolicyRev != cfg.Revision
		if record.ReplyRoute(it.ReplyCategory, cfg) == record.ReplyRouteOwnerDraft && cfg.RequireIndependentReview && !it.ReplyReviewed {
			stale = true
		}
		if stale {
			todo = append(todo, it)
		}
	}
	b.Release()
	for _, it := range todo {
		if err := s.classifyInboxReplyPolicyItem(ctx, cfg, it); err != nil {
			s.logf("inbox: reply policy classification for %s: %v", it.ID, err)
		}
	}
}

// classifyInboxReplyPolicyForDraft gives an explicitly requested on-demand draft the same classification fence as a
// queue pass, including an open FYI item that has no TwinFirst rule or previous handling session.
func (s *Service) classifyInboxReplyPolicyForDraft(ctx context.Context, id string, cfg *assistantwire.InboxReplyPolicyConfig) error {
	b := &s.inbox
	b.Hold()
	it := b.Held().Items()[id]
	b.Release()
	if it == nil {
		return nil // draftReply returns the ordinary not-found error below.
	}
	return s.classifyInboxReplyPolicyItem(ctx, cfg, it)
}

// classifyInboxReplyPolicyItem classifies one current item under the legacy schema and persists the exact content/policy
// snapshot. Model failures become the durable unknown/owner_only result; only a failed persistence write is returned.
func (s *Service) classifyInboxReplyPolicyItem(ctx context.Context, input any, it *InboxItem) error {
	cfg := inboxsend.ReplyPolicyConfigOf(input)
	if !inboxsend.IsLegacyReplyPolicyConfig(cfg) || !cfg.Enabled || !inboxsend.ValidLegacyReplyPolicyConfig(cfg) {
		return nil
	}
	b := &s.inbox
	b.Hold()
	if it.VisibilityExcluded || !it.Open() || !record.ReplyPolicyApplies(cfg, it) || record.ReplyPolicyClassificationCurrent(it, cfg) {
		b.Release()
		return nil
	}
	version, text, truncated := record.ReplyPolicyContentVersion(it), it.Context, record.ReplyPolicyContextTruncated(it)
	// A slower earlier model response must not overwrite a newer classification of the same content. The serial is
	// process-local concurrency evidence; the durable category/content/revision snapshot remains the restart fence.
	serial := it.BeginReplyClassification()
	b.Release()
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr == nil && !allowed {
		return nil
	}
	category, err := "unknown", visibilityErr
	if visibilityErr == nil {
		if truncated {
			err = errors.New("merged reply context was truncated")
		} else {
			category, err = s.classifyReplyPolicyText(ctx, cfg, text)
		}
	}
	if err != nil {
		category = "unknown"
	}
	b.Hold()
	if !it.Open() || record.ReplyPolicyContentVersion(it) != version || !it.IsNewestClassification(serial) {
		b.Release()
		return nil
	}
	w := ledger.BeginWrite(it)
	it.ReplyCategory = category
	it.ReplyMode = record.ReplyRoute(category, cfg)
	it.ReplyClassifiedOf, it.ReplyPolicyRev = version, cfg.Revision
	it.ReplyReviewed = err == nil && cfg.RequireIndependentReview
	b.Settle(w)
	b.Release()
	if failed := s.saveWrites(ctx, []*ledger.Write{w}, "its reply policy classification"); failed[it.ID] {
		return errInboxNotPersisted
	}
	return nil
}

// vetoEditedReply rechecks owner-introduced text before confirmation can reserve a send. Unedited text already carries
// the item's trusted classification; an edited text must independently classify as an owner-draft route.
func (s *Service) vetoEditedReply(ctx context.Context, id string, in suggestionReq, cfg *assistantwire.InboxReplyPolicyConfig) error {
	if in.Action != suggestConfirm || in.Text == nil || strings.TrimSpace(*in.Text) == "" {
		return nil
	}
	text := strings.TrimSpace(*in.Text)
	conversation, edited := s.inbox.EditedReply(id, in.Version, text, cfg)
	if !edited {
		return nil
	}
	category, err := s.classifyReplyPolicyInput(ctx, cfg, prompts.InboxReplyPolicyInput{Text: text, Original: conversation, Edit: true})
	if err != nil || record.ReplyRoute(category, cfg) != record.ReplyRouteOwnerDraft {
		// This veto was required by the enabled policy under which classification just ran. A later disable can restore
		// legacy behavior for a new attempt, but it cannot retroactively turn this rejected edit into an authorized send.
		return record.ErrReplyPolicyDenied
	}
	return nil
}

// independentReplyPolicyReviewPrompt deliberately contains no first-classifier answer or category list. The second
// invocation sees the same evidence and must independently return the identical category.
const independentReplyPolicyReviewPrompt = "independent reply-policy review prompt"

// classifyReplyPolicy invokes the small-task classifier model to obtain a category name and maps it to a route
// strictly on the server. A model-supplied route field is rejected and never used. Errors, timeouts, unknown
// categories, and invalid routes fail closed.
func (s *Service) classifyReplyPolicy(ctx context.Context, policy record.ReplyPolicySpec, item record.ReplyPolicySubject, replyText string) (*InboxReplyPolicySnapshot, error) {
	now := time.Now().UTC()
	snap := &InboxReplyPolicySnapshot{
		ContentVersion: item.ContentVersion(),
		PolicyRevision: policy.Revision(),
		At:             now,
	}
	if !policy.Enabled() {
		return nil, nil
	}
	if item.Truncated() {
		// A partial input cannot authorize an owner draft. Persist a current, definitive owner-only result without
		// asking the model to infer the missing suffix.
		snap.Category, snap.Route, snap.Error = "unknown", policy.FailedRoute(), "reply context was truncated"
		return snap, fmt.Errorf("%w: reply context was truncated", record.ErrReplyPolicyBlocked)
	}
	categories, rules := policy.Offered()
	if len(categories) == 0 {
		snap.Error = "no categories configured"
		return snap, record.ErrReplyPolicyUnknownCategory
	}
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	system := prompts.RenderInboxReplyPolicy(prompts.InboxReplyPolicy{
		Language:   language,
		Owner:      inboxPromptOwner(hello),
		Categories: categories,
		Rules:      rules,
	})
	input := prompts.RenderInboxReplyPolicyInput(item.Input(language, replyText))
	cctx, cancel := context.WithTimeout(ctx, policy.Timeout())
	raw, err := s.inboxModelComplete(cctx, purposeTriage, prompts.RenderJSONOnly(system), input, 1024)
	timedOut := errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()
	fail := func(message string, cause error) (*InboxReplyPolicySnapshot, error) {
		// Persist a definitive non-draft route with the exact content/policy snapshot. Error remains non-empty so a
		// later queue pass may retry, but no current or restarted gate can interpret the response as authorization.
		snap.Category, snap.Route, snap.Error = "unknown", policy.FailedRoute(), message
		if cause != nil {
			return snap, fmt.Errorf("%w: %s: %v", record.ErrReplyPolicyBlocked, message, cause)
		}
		return snap, fmt.Errorf("%w: %s", record.ErrReplyPolicyBlocked, message)
	}
	if err != nil {
		if timedOut {
			return fail("classification timed out", nil)
		}
		return fail("classification failed", nil)
	}
	category, reason, err := inboxsend.StrictReplyPolicyClassifierOutput(raw)
	if err != nil {
		if category != "" {
			// A route-only schema violation still has a useful diagnostic category. Preserve its server-resolved route in
			// the durable failed attempt while Error keeps every authorization gate closed; all other malformed or
			// ambiguous responses retain the generic unknown/owner-only snapshot.
			normCat, route, resolveErr := policy.Resolve(category)
			if resolveErr == nil && category == normCat {
				snap.Category, snap.Route, snap.Reason = normCat, route, clip(oneLine(reason), 80)
				snap.Error = "invalid classifier JSON"
				return snap, fmt.Errorf("%w: invalid classifier JSON: %v", record.ErrReplyPolicyBlocked, err)
			}
		}
		return fail("invalid classifier JSON", err)
	}
	normCat, route, err := policy.Resolve(category)
	if err == nil && category != normCat {
		err = record.ErrReplyPolicyUnknownCategory
	}
	if err != nil {
		return fail("invalid classifier category", err)
	}
	snap.Category = normCat
	snap.Reason = clip(oneLine(reason), 80)
	snap.Route = route
	if policy.Reviewed() {
		reviewCtx, reviewCancel := context.WithTimeout(ctx, policy.Timeout())
		reviewRaw, reviewErr := s.inboxModelComplete(reviewCtx, purposeTriage,
			prompts.RenderJSONOnly(system), input, 1024)
		reviewCancel()
		if reviewErr != nil {
			return fail("independent review failed", nil)
		}
		reviewedCategory, _, parseErr := inboxsend.StrictReplyPolicyClassifierOutput(reviewRaw)
		if parseErr != nil {
			return fail("invalid independent review JSON", parseErr)
		}
		reviewedNorm, _, resolveErr := policy.Resolve(reviewedCategory)
		if resolveErr != nil || reviewedCategory != reviewedNorm {
			return fail("invalid independent review category", resolveErr)
		}
		if reviewedNorm != normCat {
			return fail("independent review disagreed", nil)
		}
		snap.Reviewed = true
	}
	return snap, nil
}

// ---- Gate 1: Queue gate (before AI handling) ----

// replyPolicyVisibilityFailSnapshot builds a durable fail-closed snapshot when visibility authorization cannot be read.
func replyPolicyVisibilityFailSnapshot(policy record.ReplyPolicySpec, contentVersion string, err error) *InboxReplyPolicySnapshot {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg == "" {
		msg = "visibility configuration unavailable"
	}
	return &InboxReplyPolicySnapshot{
		ContentVersion: contentVersion,
		PolicyRevision: policy.Revision(),
		At:             time.Now().UTC(),
		Category:       "unknown",
		Route:          assistantwire.ReplyRouteOwnerOnly,
		Error:          msg,
	}
}

// gateReplyPolicyQueue classifies open items eligible for AI handling (and already-queued items without a session)
// whose reply-policy snapshot is missing, errored, or stale for the current content version or policy revision.
// Called before escalateWithPolicy and startInboxAgents in handPass.
func (s *Service) gateReplyPolicyQueue(ctx context.Context, policy record.ReplyPolicySpec, since time.Time, only ...inboxMove) {
	if !policy.Enabled() {
		return
	}
	type queueItem struct {
		it   *InboxItem
		data record.ReplyPolicySubject
	}
	b := &s.inbox
	b.Hold()
	var todo []queueItem
	for _, it := range b.Held().Items() {
		if len(only) > 0 && !slices.Contains(only, inboxMove{it.ID, it.Last}) {
			continue
		}
		if !b.needsReplyPolicyQueueCheckLocked(it, policy, since) {
			continue
		}
		todo = append(todo, queueItem{it: it, data: record.ReplyPolicySubjectOf(it)})
	}
	b.Release()
	if len(todo) == 0 {
		return
	}
	var writes []*ledger.Write
	for _, entry := range todo {
		allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, entry.it)
		if visibilityErr == nil && !allowed {
			continue
		}
		var snap *InboxReplyPolicySnapshot
		if visibilityErr != nil {
			snap = replyPolicyVisibilityFailSnapshot(policy, entry.data.ContentVersion(), visibilityErr)
		} else {
			snap, _ = s.classifyReplyPolicy(ctx, policy, entry.data, "")
		}
		if ctx.Err() != nil {
			return
		}
		b.Hold()
		it := b.Held().Items()[entry.data.ID()]
		if it != nil && !it.VisibilityExcluded && it.Open() && record.ReplyPolicyContentVersion(it) == entry.data.ContentVersion() {
			w := ledger.BeginWrite(it)
			it.ReplyPolicy = snap
			b.Settle(w)
			writes = append(writes, w)
		}
		b.Release()
	}
	s.saveWrites(ctx, writes, "its reply policy classification")
}

// needsReplyPolicyQueueCheckLocked reports whether it is an escalation or queued-start candidate that needs a fresh
// reply-policy classification. Caller holds b.mu.
func (b *inboxBook) needsReplyPolicyQueueCheckLocked(it *InboxItem, policy record.ReplyPolicySpec, since time.Time) bool {
	if it.VisibilityExcluded || !policy.AppliesTo(it) || !it.Open() || it.Context == "" {
		return false
	}
	if it.ReplyPolicy != nil && it.ReplyPolicy.Error == "" && !record.CompiledReplyPolicyPending(it, policy) {
		return false // already has a non-error classification for this exact content and policy revision
	}
	if record.ReplyPolicyContextTruncated(it) {
		// Even an already-handled row must retain a durable fail-closed result for its incomplete merged input.
		return true
	}
	a := it.Agent
	// Already queued without a session: must be classified before startInboxAgents decides whether to start or release.
	if a != nil && a.State == AgentQueued && a.SessionID == "" && !a.SavingRetry() {
		return true
	}
	if a != nil && (a.Of == it.Last && !a.InterruptedByDisable || a.SavingRetry()) {
		return false
	}
	twin := b.PolicyTwinLocked(it)
	if !it.HandlesNewMessages() &&
		(!it.Tiered() || twin == TwinNever || !it.Handled() && it.Tier != TierAction && twin != TwinFirst) {
		return false
	}
	if (a == nil || a.Of == "" && a.StartedAt == nil && a.SessionID == "") && !it.UpdatedAt.After(since) {
		return false
	}
	return true
}

// ---- Gate 2: Suggestion gate (when accepting an owner reply suggestion) ----

// gateReplyPolicySuggestion enforces inbox.reply_policy before accepting a reply suggestion (inbox_suggest /
// inbox_draft). Fails closed on any non-owner_draft category, unknown category, invalid route, classification
// failure/timeout, or stale snapshot.
func (s *Service) gateReplyPolicySuggestion(ctx context.Context, policy record.ReplyPolicySpec, item record.ReplyPolicySubject, existing *InboxReplyPolicySnapshot, replyText string) (*InboxReplyPolicySnapshot, error) {
	if !policy.Enabled() {
		return nil, nil
	}
	if existing == nil && policy.Scoped() && item.Merged() {
		// A policy that newly applies through retained member text needs an item classification first; a generated-text
		// response must not silently double as authorization for content whose source scope just changed.
		return nil, record.ErrReplyPolicyMissingSnapshot
	}
	// If the incoming item already has a fresh non-error classification that disallows owner drafts, fail closed at once.
	if existing != nil && existing.Error == "" &&
		existing.ContentVersion == item.ContentVersion() && existing.PolicyRevision == policy.Revision() {
		if err := policy.AllowsOwnerDraft(existing, item.ContentVersion()); err != nil {
			return existing, err
		}
	}
	// Always classify the item together with the proposed reply text under the live policy so neither an unchecked
	// incoming item (e.g. handed-off or pre-policy session) nor an unsafe proposed reply can create an owner draft.
	snap, err := s.classifyReplyPolicy(ctx, policy, item, replyText)
	if err != nil {
		return snap, err
	}
	if err := policy.AllowsOwnerDraft(snap, item.ContentVersion()); err != nil {
		return snap, err
	}
	return snap, nil
}

func replyPolicySuggestionErr(snap *InboxReplyPolicySnapshot, err error) error {
	if snap != nil && snap.Route != "" && snap.Route != assistantwire.ReplyRouteOwnerDraft {
		return errSuggestion{fmt.Sprintf("reply policy routed category %q to %q; an owner reply suggestion is not allowed", snap.Category, snap.Route)}
	}
	if err != nil {
		return errSuggestion{fmt.Sprintf("reply policy blocked this owner reply suggestion: %v", err)}
	}
	return errSuggestion{"reply policy blocked this owner reply suggestion"}
}

// ---- Gate 3: Send gate (immediately before the confirmed sender call) ----

// gateReplyPolicySend performs Gate 3's final-text veto immediately before confirmation proceeds to sending.
// It classifies the actual final text (original or owner-edited) under the live policy and fails closed on any
// non-owner_draft route, unknown category, invalid route, error, or timeout.
func (s *Service) gateReplyPolicySend(ctx context.Context, policy record.ReplyPolicySpec, item record.ReplyPolicySubject, finalText string) (*InboxReplyPolicySnapshot, error) {
	if !policy.Enabled() {
		return nil, nil
	}
	snap, err := s.classifyReplyPolicy(ctx, policy, item, finalText)
	if err != nil {
		return snap, err
	}
	if err := policy.AllowsOwnerDraft(snap, item.ContentVersion()); err != nil {
		return snap, err
	}
	return snap, nil
}
