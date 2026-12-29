package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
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
	index           *inboxview.EntityIndex[*InboxItem]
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

// Each pass under b.mu gets a private index. The collection releases the
// lock between sources, so the round's stored context must stay unindexed.
func (b *inboxBook) entityIndex() *inboxview.EntityIndex[*InboxItem] {
	return inboxview.NewEntityIndex(b.Held().Items(), func(it *InboxItem) ([]assistantwire.ExternalRef, *InboxFollow) {
		if it == nil || !it.Open() {
			return nil, nil
		}
		return it.ExternalPath, it.Follow
	})
}

func (b *inboxBook) roundEntityRecon() entityReconCtx {
	if r := b.Held().Round(); r != nil && b.recon.ok && !r.Scoped() {
		rc := b.recon
		rc.index = b.entityIndex()
		return rc
	}
	return entityReconCtx{}
}

func (rc entityReconCtx) itemExcludedLocked(b *inboxBook, it *InboxItem) bool {
	if !rc.ok || it == nil || it.VisibilityExcluded {
		return true
	}
	return rc.providerAllowed == nil || !rc.providerAllowed(it.Source) || b.VisibilityWithMembersExcludedLocked(it, rc.visCfg)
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
func (b *inboxBook) reconcileExternalEntityStateLocked(excludeIDs map[string]bool, ref assistantwire.ExternalRef, state assistantwire.ExternalEntityState, now time.Time, inRound bool, rc entityReconCtx, existing map[string]*ledger.Write) ([]*InboxItem, []*ledger.Write) {
	if !rc.ok {
		return nil, nil
	}
	markID := entityMarkID(ref)
	rows := b.Held().Items()
	if rc.index != nil {
		rows = rc.index.Candidates(ref)
	}
	cands := make([]inboxview.EntityCandidate, 0, len(rows))
	for _, it := range rows {
		if it == nil || !it.Open() {
			continue
		}
		sug := record.CurrentSuggestion(it)
		isExtFollow := it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity
		hasUnsentReply := sug != nil && sug.Kind == SuggestReply ||
			it.Suggestion != nil && it.Suggestion.Kind == SuggestReply && it.Suggestion.OnDemand ||
			it.Agent != nil && strings.TrimSpace(it.Agent.Draft) != "" ||
			hasPendingSendAttempt(it)
		activeHandling := sug != nil && (sug.Kind != SuggestConclusion || sug.Handback || isExtFollow) ||
			it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) ||
			it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == AgentRunning || it.Agent.State == AgentQueued) ||
			it.Follow != nil && !isExtFollow && (it.Follow.CheckAt != nil || it.Follow.Due || it.Handling != nil && it.Handling.State == HandlingWaiting)
		fKind, fRef, fPending := inboxview.EntityFollowState(it.Follow, now)
		cands = append(cands, inboxview.NewEntityCandidate(
			it.ID, it.Kind, it.Tier, true, rc.itemExcludedLocked(b, it), b.MutedByLocked(it) != nil,
			hasUnsentReply, activeHandling, it.ExternalPath, fKind, fRef, fPending, it.TaskEventMark(markID).Key == string(state),
		))
	}
	plan := inboxview.PlanEntityStateReconciliation(excludeIDs, ref, state, cands)
	if plan.Empty() {
		return nil, nil
	}
	lang := b.UserLang()
	var items []*InboxItem
	var writes []*ledger.Write
	record := func(target *InboxItem, mutate func()) {
		var w *ledger.Write
		reused := false
		if inRound {
			b.RoundWrite(target)
		} else if existing != nil && existing[target.ID] != nil {
			w, reused = existing[target.ID], true
		} else {
			w = ledger.BeginWrite(target)
			if existing != nil {
				existing[target.ID] = w
			}
		}
		mutate()
		if w != nil {
			b.Settle(w)
			if !reused {
				writes = append(writes, w)
			}
		}
		items = append(items, target)
	}
	for _, id := range plan.SupersedeIDs() {
		target := b.Held().Items()[id]
		if target == nil || !target.Open() {
			continue
		}
		record(target, func() {
			if target.Connector != nil {
				target.Connector.ThreadState = string(state)
			}
			reason := inboxview.EntitySupersededReason(lang, state)
			target.Reason = reason
			target.Done(now, "superseded")
			b.CloseHandling(target, "superseded", now)
			b.ChainAdd(target, InboxChainEntry{Kind: ChainDone, At: now.UTC(), By: "superseded", Text: inboxview.EntitySupersededChainText(lang), Detail: reason})
		})
	}
	for _, id := range plan.WakeIDs() {
		target := b.Held().Items()[id]
		if target == nil || !target.Open() || target.Follow == nil {
			continue
		}
		record(target, func() {
			target.MarkTaskEvent(markID, string(state))
			text := inboxview.EntityTerminalChainText(lang, state)
			if n := len(target.Chain); n == 0 || target.Chain[n-1].Kind != ChainCheck || target.Chain[n-1].Text != text {
				b.ChainAdd(target, InboxChainEntry{Kind: ChainCheck, At: now.UTC(), Via: ViaAssistant, Text: text, Detail: target.Follow.Next})
			}
			if rc.twinEnabled && target.Agent != nil && target.Agent.SessionID != "" && target.Agent.Of == target.Last &&
				target.Handling != nil && target.Handling.State == HandlingWaiting {
				nowUTC := now.UTC()
				target.Follow.CheckAt, target.Follow.Due = &nowUTC, false
			} else {
				target.Follow.CheckAt, target.Follow.Due = nil, true
				target.Tier = TierAction
				if target.Handling != nil {
					target.SetHandling(HandlingDone, "", now)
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
	if rc.index == nil && len(changed) > 1 {
		rc.index = b.entityIndex()
	}
	for _, it := range slices.Clone(changed) {
		if it == nil || b.Held().Items()[it.ID] != it || rc.itemExcludedLocked(b, it) || b.MutedByLocked(it) != nil {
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

func (b *inboxBook) reconcileAdmittedExternalEntityStateLocked(in []*ledger.Write, rc entityReconCtx, now time.Time) []*ledger.Write {
	if !rc.ok || len(in) == 0 {
		return in
	}
	if len(in) > 1 {
		rc.index = b.entityIndex()
	}
	byID := make(map[string]*ledger.Write, len(in))
	for _, w := range in {
		byID[w.Item().ID] = w
	}
	for _, w := range slices.Clone(in) {
		it := w.Item()
		if it == nil || !it.Open() || b.Held().Items()[it.ID] != it || rc.itemExcludedLocked(b, it) || b.MutedByLocked(it) != nil {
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
	b.Hold()
	var writes []*ledger.Write
	if b.Held().Items()[it.ID] == it && !rc.itemExcludedLocked(b, it) && b.MutedByLocked(it) == nil {
		if ref, st, ok := extractItemTerminalState(it); ok {
			_, writes = b.reconcileExternalEntityStateLocked(map[string]bool{it.ID: true}, ref, st, time.Now(), false, rc, nil)
		}
	}
	b.Release()
	if len(writes) > 0 {
		s.saveWrites(ctx, writes, "its external entity state")
		s.handInbox(ctx)
	}
}

func terminalEventID(state assistantwire.ExternalEntityState, cursor string, ref assistantwire.ExternalRef) string {
	return "entity-state:" + string(state) + ":" + cmp.Or(cursor, string(ref.Item.ID))
}
