package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func externalNode(kind, id string) assistantwire.ExternalRefNode {
	return inboxview.ExternalNode(kind, id)
}

func (b *inboxBook) setConnectorExternalPath(it *InboxItem, thing connector.InboxThing) {
	b.srcMu.RLock()
	via := b.vias[it.Source].connector
	b.srcMu.RUnlock()
	setInboxExternalPath(it, via, thing)
}

func setInboxExternalPath(it *InboxItem, via string, thing connector.InboxThing) {
	var mailAcc, mailBox, mailThread, larkFeed string
	var larkAcc int
	if it.Mail != nil {
		mailAcc, mailBox, mailThread = it.Mail.AccountID, it.Mail.Mailbox, it.Mail.Thread
	}
	if it.Lark != nil {
		larkFeed, larkAcc = it.Lark.FeedID, it.Lark.AccountID
	}
	it.ExternalPath = inboxview.BuildExternalPath(
		it.Source, via, inboxPostSource,
		it.Mail != nil, mailAcc, mailBox, mailThread,
		it.Lark != nil, larkFeed, larkAcc,
		thing,
	)
}

func githubExternalRef(thing connector.InboxThing) assistantwire.ExternalRef {
	return inboxview.GitHubRef(thing)
}

func inboxExternalTag(tags []connector.Tag, key string) string { return inboxview.ThingTag(tags, key) }

func inboxExternalEventIDs(it *InboxItem) []string {
	var mailMsgID, larkReplyTo, connURL string
	var mailGen uint32
	if it.Mail != nil {
		mailMsgID, mailGen = it.Mail.MessageID, it.Mail.Generation
	}
	if it.Lark != nil {
		larkReplyTo = it.Lark.ReplyTo
	}
	if it.Connector != nil {
		connURL = it.Connector.URL
	}
	return inboxview.ExternalEventIDs(it.ExternalPath, it.Last, mailMsgID, mailGen, larkReplyTo, connURL)
}

type entityReconCtx struct {
	visCfg          *assistantwire.InboxVisibilityConfig
	twinEnabled     bool
	ok              bool
	providerAllowed func(string) bool
}

func (s *Service) entityReconContext(ctx context.Context) entityReconCtx {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return entityReconCtx{}
	}
	return entityReconCtx{
		visCfg:          cfg.Visibility,
		twinEnabled:     cfg.Agent.Enabled,
		ok:              true,
		providerAllowed: func(src string) bool { return s.inboxVisibilityProviderAllowed(cfg.Visibility, src) },
	}
}

func (b *inboxBook) roundEntityRecon() entityReconCtx {
	if b.batch != nil {
		return b.batch.recon
	}
	return entityReconCtx{}
}

func (rc entityReconCtx) itemExcludedLocked(b *inboxBook, it *InboxItem) bool {
	if !rc.ok || it == nil || it.VisibilityExcluded {
		return true
	}
	return rc.providerAllowed == nil || !rc.providerAllowed(it.Source) || inboxVisibilityWithMembersExcludedLocked(b, it, rc.visCfg)
}

func extractItemTerminalState(it *InboxItem) (assistantwire.ExternalRef, assistantwire.ExternalEntityState, bool) {
	if it == nil || len(it.ExternalPath) == 0 {
		return assistantwire.ExternalRef{}, "", false
	}
	var threadState string
	var tags []connector.Tag
	if it.Connector != nil {
		threadState, tags = it.Connector.ThreadState, it.Connector.Tags
	}
	return inboxview.ExtractTerminalEntityState(it.ExternalPath, threadState, tags)
}

func entityMarkID(ref assistantwire.ExternalRef) assistantwire.TaskID {
	return assistantwire.TaskID("entity:" + inboxview.CanonicalEntityKey(ref))
}

func hasPendingSendAttempt(it *InboxItem) bool {
	return slices.ContainsFunc(it.SuggestionAttempts, func(a *InboxSuggestionAttempt) bool {
		return a != nil && (a.Status == suggestionSending || a.Status == suggestionUnknown)
	})
}

// reconcileExternalEntityStateLocked supersedes stale open siblings and wakes matching external-entity waits. Under b.mu.
func (b *inboxBook) reconcileExternalEntityStateLocked(excludeIDs map[string]bool, ref assistantwire.ExternalRef, state assistantwire.ExternalEntityState, now time.Time, inRound bool, rc entityReconCtx, existing map[string]*inboxWrite) ([]*InboxItem, []*inboxWrite) {
	if !rc.ok {
		return nil, nil
	}
	markID := entityMarkID(ref)
	cands := make([]inboxview.EntityCandidate, 0, len(b.items))
	for _, it := range b.items {
		if it == nil || !it.open() {
			continue
		}
		sug := currentSuggestion(it)
		isExtFollow := it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity
		hasUnsentReply := sug != nil && sug.Kind == SuggestReply ||
			it.Suggestion != nil && it.Suggestion.Kind == SuggestReply && it.Suggestion.OnDemand ||
			it.Agent != nil && strings.TrimSpace(it.Agent.Draft) != "" ||
			hasPendingSendAttempt(it)
		activeHandling := sug != nil && (sug.Kind != SuggestConclusion || sug.Handback || isExtFollow) ||
			it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) ||
			it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == AgentRunning || it.Agent.State == AgentQueued) ||
			it.Follow != nil && !isExtFollow && (it.Follow.CheckAt != nil || it.Follow.Due || it.Handling != nil && it.Handling.State == HandlingWaiting)
		var fKind assistantwire.InboxFollowTargetKind
		var fRef string
		var fPending bool
		if it.Follow != nil {
			fKind, fRef = it.Follow.TargetKind, string(it.Follow.ExternalRef)
			fPending = it.Follow.CheckAt != nil && it.Follow.CheckAt.After(now) || it.Follow.CheckAt == nil && !it.Follow.Due
		}
		cands = append(cands, inboxview.NewEntityCandidate(
			it.ID, it.Kind, it.Tier, true, rc.itemExcludedLocked(b, it), mutedBy(b.mutes, it) != nil,
			hasUnsentReply, activeHandling, it.ExternalPath, fKind, fRef, fPending, taskEventKey(it, string(markID)) == string(state),
		))
	}
	plan := inboxview.PlanEntityStateReconciliation(excludeIDs, ref, state, cands)
	if plan.Empty() {
		return nil, nil
	}
	lang := b.userLang()
	var items []*InboxItem
	var writes []*inboxWrite
	record := func(target *InboxItem, mutate func()) {
		var w *inboxWrite
		reused := false
		if inRound {
			b.roundWrite(target)
		} else if existing != nil && existing[target.ID] != nil {
			w, reused = existing[target.ID], true
		} else {
			w = beginWrite(target)
			if existing != nil {
				existing[target.ID] = w
			}
		}
		mutate()
		if w != nil {
			b.settle(w)
			if !reused {
				writes = append(writes, w)
			}
		}
		items = append(items, target)
	}
	for _, id := range plan.SupersedeIDs() {
		target := b.items[id]
		if target == nil || !target.open() {
			continue
		}
		record(target, func() {
			if target.Connector != nil {
				target.Connector.ThreadState = string(state)
			}
			reason := inboxview.EntitySupersededReason(lang, state)
			target.Reason = reason
			target.done(now, "superseded")
			b.closeHandling(target, "superseded", now)
			b.chainAdd(target, InboxChainEntry{Kind: ChainDone, At: now.UTC(), By: "superseded", Text: inboxview.EntitySupersededChainText(lang), Detail: reason})
		})
	}
	for _, id := range plan.WakeIDs() {
		target := b.items[id]
		if target == nil || !target.open() || target.Follow == nil {
			continue
		}
		record(target, func() {
			setTaskEventKey(target, markID, string(state))
			text := inboxview.EntityTerminalChainText(lang, state)
			if n := len(target.Chain); n == 0 || target.Chain[n-1].Kind != ChainCheck || target.Chain[n-1].Text != text {
				b.chainAdd(target, InboxChainEntry{Kind: ChainCheck, At: now.UTC(), Via: ViaAssistant, Text: text, Detail: target.Follow.Next})
			}
			if rc.twinEnabled && target.Agent != nil && target.Agent.SessionID != "" && target.Agent.Of == target.Last &&
				target.Handling != nil && target.Handling.State == HandlingWaiting {
				nowUTC := now.UTC()
				target.Follow.CheckAt, target.Follow.Due = &nowUTC, false
			} else {
				target.Follow.CheckAt, target.Follow.Due = nil, true
				target.Tier = TierAction
				if target.Handling != nil {
					b.setHandling(target, HandlingDone, "", now)
				}
			}
		})
	}
	return items, writes
}

func (b *inboxBook) reconcileExternalEntityStateItemsLocked(changed []*InboxItem, excludeIDs map[string]bool, now time.Time, inRound bool, rc entityReconCtx) []*InboxItem {
	if !rc.ok {
		return changed
	}
	for _, it := range slices.Clone(changed) {
		if it == nil || b.items[it.ID] != it || rc.itemExcludedLocked(b, it) || mutedBy(b.mutes, it) != nil {
			continue
		}
		if ref, st, ok := extractItemTerminalState(it); ok {
			ex := excludeIDs
			if ex == nil {
				ex = map[string]bool{it.ID: true}
			}
			extra, _ := b.reconcileExternalEntityStateLocked(ex, ref, st, now, inRound, rc, nil)
			for _, x := range extra {
				if !slices.Contains(changed, x) {
					changed = append(changed, x)
				}
			}
		}
	}
	return changed
}

func (b *inboxBook) reconcileAdmittedExternalEntityStateLocked(in []*inboxWrite, rc entityReconCtx, now time.Time) []*inboxWrite {
	if !rc.ok || len(in) == 0 {
		return in
	}
	byID := make(map[string]*inboxWrite, len(in))
	for _, w := range in {
		byID[w.it.ID] = w
	}
	for _, w := range slices.Clone(in) {
		it := w.it
		if it == nil || !it.open() || b.items[it.ID] != it || rc.itemExcludedLocked(b, it) || mutedBy(b.mutes, it) != nil {
			continue
		}
		if ref, st, ok := extractItemTerminalState(it); ok {
			_, extra := b.reconcileExternalEntityStateLocked(map[string]bool{it.ID: true}, ref, st, now, false, rc, byID)
			in = append(in, extra...)
		}
	}
	return in
}

func (s *Service) reconcileItemExternalEntityState(ctx context.Context, it *InboxItem) {
	if it == nil {
		return
	}
	rc := s.entityReconContext(ctx)
	if !rc.ok {
		return
	}
	b := &s.inbox
	b.mu.Lock()
	var writes []*inboxWrite
	if b.items[it.ID] == it && !rc.itemExcludedLocked(b, it) && mutedBy(b.mutes, it) == nil {
		if ref, st, ok := extractItemTerminalState(it); ok {
			_, writes = b.reconcileExternalEntityStateLocked(map[string]bool{it.ID: true}, ref, st, time.Now(), false, rc, nil)
		}
	}
	b.mu.Unlock()
	if len(writes) > 0 {
		s.saveWrites(ctx, writes, "its external entity state")
		s.handInbox(ctx)
	}
}

func terminalEventID(state assistantwire.ExternalEntityState, cursor string, ref assistantwire.ExternalRef) string {
	return "entity-state:" + string(state) + ":" + cmp.Or(cursor, string(ref.Item.ID))
}
