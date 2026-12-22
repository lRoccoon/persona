package assistant

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The inbox items of connectors (GitHub…): their things become items with one generic block the apps draw without
// knowing the source (docs/plans/plan-connectors.md "1 · 5. Inbox"). Feishu and mail keep their own blocks.

// InboxConnector is the wire shape kept in assistantwire.
type InboxConnector = assistantwire.InboxConnector

// settleConnector files the connector's open items its rules now leave out (made under older rules, a muted
// source…) as done, with why; nothing is deleted. The hub asks the connector (inbox.settle).
func (s *Service) settleConnector(ctx context.Context, id string) []*InboxItem {
	b := &s.inbox
	b.mu.Lock()
	var threads []string
	for _, it := range b.items {
		if it.Source == id && it.Connector != nil && it.open() {
			threads = append(threads, it.Connector.Thread)
		}
	}
	b.mu.Unlock()
	if len(threads) == 0 {
		return nil
	}
	var res struct {
		Over map[string]string `json:"over"`
	}
	if err := s.appCall(ctx, AppInbox, inboxSettle, map[string]any{"source": id, "threads": threads}, &res); err != nil {
		s.logf("inbox: %s: settle: %v", id, err)
		return nil
	}
	if len(res.Over) == 0 {
		return nil
	}
	now := time.Now()
	var changed []*InboxItem
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.settleRound()
	for _, it := range b.items {
		if it.Source != id || it.Connector == nil || !it.open() {
			continue
		}
		if why, ok := res.Over[it.Connector.Thread]; ok && !it.keepExternalDecision() {
			b.roundWrite(it)
			b.file(it, now, "read")
			it.Reason = why
			changed = append(changed, it)
		}
	}
	return changed
}

// applyConnector turns a connector's things into items, under b.mu: one open item per thread gathers its later
// moves until it is done; an exact-ID recovery retains its selected moves separately. A move after done starts
// a new item; a thing that is over closes its open item.
func (b *inboxBook) applyConnector(id, name string, things []connector.InboxThing, now time.Time) []*InboxItem {
	rc := b.roundEntityRecon()
	var changed, renamed []*InboxItem
	changed = append(changed, b.migrateReleaseThreads(id, things)...)
	scoped := b.batch != nil && b.batch.only != nil
	if name != "" && !scoped {
		// A connector renamed (a new localized name, say) renames its items too, not only the ones that move next.
		for _, it := range b.items {
			if it.Source == id && it.Connector != nil && it.AccountName != name {
				b.roundWrite(it)
				it.AccountName = name
				renamed = append(renamed, it)
			}
		}
	}
	type move struct{ thread, last string }
	selected := make(map[move]*InboxItem, len(things))
	recoveredOpen := map[string]*InboxItem{}
	for _, t := range things {
		selected[move{t.Thread, t.Last}] = nil
	}
	selectMove := func(it *InboxItem, last string) {
		key := move{it.Connector.Thread, last}
		if prior, ok := selected[key]; ok && (prior == nil || newerItem(it, prior)) {
			selected[key] = it
		}
	}
	b.each(func(it *InboxItem) {
		if it.Source != id || it.Connector == nil || (!scoped && !it.Connector.Replay) {
			return
		}
		thread := it.Connector.Thread
		selectMove(it, it.Last)
		if it.LastAlias != "" {
			selectMove(it, it.LastAlias)
		}
		if !scoped && it.DoneAt == nil {
			if prior := recoveredOpen[thread]; prior == nil || newerItem(it, prior) {
				recoveredOpen[thread] = it
			}
		}
	})
	index := b.threads(func(it *InboxItem) (string, bool) {
		if it.Source != id || it.Connector == nil {
			return "", false
		}
		if scoped {
			_, lastSelected := selected[move{it.Connector.Thread, it.Last}]
			_, aliasSelected := selected[move{it.Connector.Thread, it.LastAlias}]
			if lastSelected || it.LastAlias != "" && aliasSelected {
				return "", false // another selected move must not absorb this activity, even on a retry
			}
		}
		if it.Connector.Replay && it.DoneAt == nil {
			// An ordinary move must establish that it follows a recovered one before advancing it.
			return "", false
		}
		return it.Connector.Thread, true
	})
	for _, t := range things {
		// Explicit migration can re-present an already persisted move under a new thread. Keep its original member.
		migratedDuplicate := false
		if t.ReleaseEntity.Key() != "" {
			b.each(func(it *InboxItem) {
				if it.Source == id && it.Connector != nil && it.holdsLast(t.Last) && it.Connector.ReleaseEntity.Key() == t.ReleaseEntity.Key() && slices.Contains(t.ReleaseLegacyThreads, it.Connector.Thread) {
					migratedDuplicate = true
				}
			})
		}
		if migratedDuplicate {
			continue
		}
		open, done := index.openFor(t.Thread)
		if open != nil && inboxreconcile.CanAliasLast(t, open.Last, open.LastAlias, open.UpdatedAt, scoped,
			len(open.MergedFrom) != 0 || len(open.VisibilityContentRefs) != 0) {
			b.roundWrite(open)
			open.LastAlias = t.Last
			if r := b.batch; r != nil {
				if r.silent == nil {
					r.silent = map[*InboxItem]struct{}{}
				}
				r.silent[open] = struct{}{}
			}
		}
		if open == nil && done != nil && (t.ReleaseEntity.Key() != "" || done.Connector.ReleaseEntity.Key() != "") {
			open, done = done, nil
		}
		// Media enriches an exact saved move even when Done or a selected recovery
		// takes an early return below. Completion and unread/count state stay intact.
		for _, item := range []*InboxItem{open, done, selected[move{t.Thread, t.Last}]} {
			if item == nil || item.Connector == nil || !item.holdsLast(t.Last) || len(t.PreviewMedia) == 0 ||
				slices.Equal(item.Connector.PreviewMedia, t.PreviewMedia) {
				continue
			}
			b.roundWrite(item)
			item.Connector.PreviewMedia = slices.Clone(t.PreviewMedia)
			if !containsItem(changed, item) {
				changed = append(changed, item)
			}
		}
		if exact := selected[move{t.Thread, t.Last}]; exact != nil {
			if !exact.holdsLast(t.Last) {
				continue // ordinary activity already advanced this recovered row in the same batch
			}
			if exact.Connector.OwnerAssigned != t.OwnerAssigned || !slices.Equal(exact.Connector.Tags, t.Tags) ||
				scoped && exact.DoneAt == nil && !exact.Connector.Replay {
				b.roundWrite(exact)
				exact.Connector.OwnerAssigned, exact.Connector.Tags = t.OwnerAssigned, t.Tags
				if scoped && exact.DoneAt == nil {
					exact.Connector.Replay = true
				}
				if !containsItem(changed, exact) {
					changed = append(changed, exact)
				}
			}
			if exact.DoneAt != nil {
				continue // recovery must not reopen an already handled selected activity
			}
			open, done = exact, nil
		} else if scoped {
			open = nil // only the exact selected message may be changed; keep the completed-thread guard
		} else if recovered := recoveredOpen[t.Thread]; recovered != nil && recovered.DoneAt == nil &&
			recovered.Connector.Replay && t.At.After(recovered.UpdatedAt) &&
			(open == nil || newerItem(recovered, open)) &&
			(done == nil || (!done.holdsLast(t.Last) && t.At.After(done.UpdatedAt))) {
			open = recovered
		}
		// The script ran outside the book lock. A concurrent collection or an
		// owner reopening this move wins over every first-ingest verdict.
		command := id == inboxrun.SourceID && t.Kind == "command"
		if command && open != nil && open.holdsLast(t.Last) {
			continue
		}
		filtered := command && t.Done == connector.DoneRead && open == nil
		if t.Done != "" && !filtered {
			if open != nil {
				// The user's reply is evidence for the settle pass, not a filing (inbox_owner_response.go).
				if deferred, moved := b.deferOwnerReply(open, t, now); deferred {
					if moved && !containsItem(changed, open) {
						changed = append(changed, open)
					}
					continue
				}
			}
			if open != nil && b.settleThing(open, t, now) {
				if len(open.ExternalPath) == 0 {
					b.setConnectorExternalPath(open, t)
					rc.index.Note(open.ID)
				}
				index.note(open)
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			if !scoped {
				changed = b.applyConnectorTerminalEntityLocked(rc, id, open, done, t, now, changed)
			}
			continue
		}
		if open != nil {
			// A thing older than the item's newest move is an earlier move read again (a connector restarted, or
			// several notifications of one thread): not a new move, and it never winds the item back.
			if !open.holdsLast(t.Last) && (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) {
				prev := seenOf(open)
				b.roundWrite(open)
				open.Count += inboxview.MoveCount(t)
				fillConnectorItem(open, t)
				b.setConnectorExternalPath(open, t)
				rc.index.Note(open.ID)
				b.replaceContextKeepingMergedMembers(open, open.Context)
				index.note(open)
				// Capture against this move's read state. The read pass below applies its receipt.
				open.Read = t.Read
				b.noteReceived(open, prev, nil)
				if t.Tier != "" {
					b.noteTriaged(open)
				}
				if open.DoneAt == nil {
					open.Read = false
				}
				b.offerParent(open, thingParent(t))
				changed = append(changed, open)
			} else if t.Tier != "" && !open.keepExternalDecision() && (open.Tier != string(t.Tier) || open.Reason != t.Why) {
				// The rules decide this one now (an item tiered before, or under other options).
				b.roundWrite(open)
				setRuleTier(open, t)
				b.noteTriaged(open)
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			// The thread's picture is the conversation's now, not a move's: a new one (or a connector that began to send
			// one) shows on the open item at once. An older thing says nothing of it, as of the rest.
			if av := inboxview.ThingAvatar(t); open.Connector != nil && open.Connector.Avatar != av && (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) {
				b.roundWrite(open)
				open.Connector.Avatar = av
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			// An open move can also lose its media; positive projections were copied above.
			if open.Connector != nil && open.holdsLast(t.Last) && len(t.PreviewMedia) == 0 && len(open.Connector.PreviewMedia) > 0 {
				b.roundWrite(open)
				open.Connector.PreviewMedia = nil
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			// The user's reaction (or its absence) is evidence about the item's newest move only.
			if (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) && b.takeOwnerResponse(open, t) && !containsItem(changed, open) {
				changed = append(changed, open)
			}
			// Read elsewhere counts only for the item's newest move: an older thing read (a connector restarted after it
			// moved the item to a later step it was not notified of) says nothing of whether that step was seen.
			if t.Read && !open.Read && (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) {
				b.roundWrite(open)
				open.Read = true
				if open.canFileOnRead() {
					b.file(open, now, "read")
				}
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			continue
		}
		// Nothing open: only a move not yet seen, unread, recent, starts an item.
		if t.Read || now.Sub(t.At) > inboxWindow || done != nil && (done.holdsLast(t.Last) || !t.At.After(done.UpdatedAt)) {
			continue
		}
		itemID := connectorInboxItemID(id, t.Thread, t.Last)
		if b.has(itemID) {
			continue // this move started an item already (one handled since): adding it again would replace that item
		}
		it := &InboxItem{ID: itemID, Source: id, Account: id, AccountName: name, StartedAt: t.At, Count: inboxview.MoveCount(t)}
		fillConnectorItem(it, t)
		it.Connector.Replay = scoped
		if t.OwnerPromise != nil {
			it.Summary = t.Preview
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestTodo, Text: t.Preview, At: now.UTC()}
			it.SuggestSeq = 1
		}
		b.setConnectorExternalPath(it, t)
		initOwnerResponse(it, t.OwnerResponse) // judged once triage makes it Needs you
		b.noteReceived(it, inboxSeen{}, nil)
		if t.Tier != "" {
			b.noteTriaged(it)
		}
		if filtered {
			b.file(it, now, doneByManager)
		}
		b.offerParent(it, thingParent(t))
		b.add(id, it)
		rc.index.Note(it.ID)
		b.roundNew(it)
		index.note(it)
		if scoped {
			selected[move{t.Thread, t.Last}] = it
		}
		changed = append(changed, it)
	}
	for _, it := range renamed {
		if !containsItem(changed, it) {
			changed = append(changed, it)
		}
	}
	if !scoped {
		changed = b.reconcileExternalEntityStateItemsLocked(changed, nil, now, true, rc)
	}
	return b.correlateReleases(changed, now)
}

// A repeated source rule or read receipt must not undo a supervisor decision.
func (it *InboxItem) keepExternalDecision() bool {
	return it.externallyRouted() && (it.Urgent || it.ownerOK() || it.ExternalReview != nil || it.ExternalAsked != "" && it.TriagedAt == it.Last)
}

func (it *InboxItem) canFileOnRead() bool {
	return it.Tier != "" && it.Tier != TierAction && it.ExternalReview == nil && !(it.externallyRouted() && (it.ownerOK() || it.Urgent))
}

// holdsLast matches a connector's cursor against the current activity.
func (it *InboxItem) holdsLast(last string) bool {
	return inboxreconcile.HoldsLast(it.Last, it.LastAlias, last)
}

func (b *inboxBook) applyConnectorTerminalEntityLocked(rc entityReconCtx, id string, open, done *InboxItem, t connector.InboxThing, now time.Time, changed []*InboxItem) []*InboxItem {
	if !rc.ok {
		return changed
	}
	src := open
	if src == nil {
		src = done
	}
	var ti *InboxItem
	var path []assistantwire.ExternalRef
	if src != nil && len(src.ExternalPath) > 0 {
		path = src.ExternalPath
	} else {
		ti = inboxVisibilityThingItem(id, t)
		b.setConnectorExternalPath(ti, t)
		path = ti.ExternalPath
	}
	ref, state, ok := inboxview.ExtractTerminalEntityState(path, t.ThreadState, t.Tags)
	if !ok {
		return changed
	}
	markID := entityMarkID(ref)
	if open == nil && done != nil {
		if done.Connector != nil && strings.EqualFold(done.Connector.ThreadState, string(state)) ||
			done.Connector == nil && taskEventKey(done, string(markID)) == string(state) {
			return changed
		}
	}
	if src != nil {
		if rc.itemExcludedLocked(b, src) || b.mutedBy(src) != nil {
			return changed
		}
	} else {
		if ti == nil {
			ti = inboxVisibilityThingItem(id, t)
		}
		if rc.providerAllowed == nil || !rc.providerAllowed(id) || inboxVisibilityExcluded(ti, rc.visCfg) || b.mutedBy(ti) != nil {
			return changed
		}
	}
	var excludeIDs map[string]bool
	if src != nil {
		excludeIDs = map[string]bool{src.ID: true}
		if len(src.ExternalPath) == 0 {
			b.roundWrite(src)
			src.ExternalPath = path
			rc.index.Note(src.ID)
			if !containsItem(changed, src) {
				changed = append(changed, src)
			}
		}
		if src.Connector == nil && taskEventKey(src, string(markID)) != string(state) {
			b.roundWrite(src)
			setTaskEventKey(src, markID, string(state))
			if !containsItem(changed, src) {
				changed = append(changed, src)
			}
		} else if src.Connector != nil && !strings.EqualFold(src.Connector.ThreadState, string(state)) {
			b.roundWrite(src)
			src.Connector.ThreadState = string(state)
			if !containsItem(changed, src) {
				changed = append(changed, src)
			}
		}
		if b.captureTerminalExternalInbox(src, ref, state, t.Last) && !containsItem(changed, src) {
			changed = append(changed, src)
		}
	}
	extra, _ := b.reconcileExternalEntityStateLocked(excludeIDs, ref, state, now, true, rc, nil)
	for _, x := range extra {
		if !containsItem(changed, x) {
			changed = append(changed, x)
		}
	}
	return changed
}

func connectorInboxItemID(source, thread, last string) string {
	sum := sha1.Sum([]byte(thread + "\n" + last))
	return source + ":" + hex.EncodeToString(sum[:8])
}

// settleThing ends an open item a thing says is over: the user's own reply in the source is recorded as such (and the
// processing conversation, if one works on it, is told), anything else as filed. Under b.mu.
// A "replied" that is the reply Persona just sent for a confirmed suggestion is not the user's: the event stays open,
// waiting for the other side (false: nothing changed).
func (b *inboxBook) settleThing(open *InboxItem, t connector.InboxThing, now time.Time) bool {
	if t.Done == connector.DoneRead && open.keepExternalDecision() || t.Done == connector.DoneReplied && ownSend(open, t.Last) {
		return false
	}
	b.roundWrite(open)
	if t.ThreadState != "" && open.Connector != nil {
		open.Connector.ThreadState = t.ThreadState
		open.Connector.HeadOID = t.HeadOID
	}
	if t.Done == connector.DoneReplied {
		replyAt := now
		if t.OwnerResponse != nil && !t.OwnerResponse.At.IsZero() && !t.OwnerResponse.At.After(now) {
			replyAt = t.OwnerResponse.At
		}
		b.noteOwnerChatActive(open, replyAt, now)
		b.noteSelfReplied(open, now)
		open.done(now, t.Done)
		if replaceableReplyDraft(open, currentSuggestion(open)) {
			b.clearSupersededReplyDraft(open, "self_replied", true, now)
		} else {
			if open.Suggestion != nil && open.Suggestion.OnDemand && open.Agent != nil && open.Handling != nil {
				rememberRejectedReplyDraft(open, open.Suggestion.Text)
			}
			b.closeHandling(open, "self_replied", now) // told on the AI twin's next pass (deliverPending)
		}
	} else {
		b.file(open, now, t.Done)
		b.closeHandling(open, t.Done, now)
	}
	open.OwnerResponse = nil
	if t.Why != "" {
		open.Reason = t.Why
	}
	return true
}

func fillConnectorItem(it *InboxItem, t connector.InboxThing) {
	it.Kind, it.Title, it.Sender, it.Preview, it.Context = t.Kind, t.Title, t.Sender, t.Preview, t.Context
	it.UpdatedAt, it.Last, it.LastAlias, it.Rules = t.At, t.Last, "", t.Rules
	it.lastText, it.lastTextOf, it.lastMentioned = cleanExternalText(t.LastText, inboxLastTextMax), t.Last, t.Mentioned
	// A connector may use the existing document block while it is still a
	// generic connector source (lark-cli does this for read-only comments). The
	// generic connector block remains present for source/thread bookkeeping, but
	// clients render the document block first and can open its comment link.
	it.Doc = nil
	if t.Extra != nil && len(t.Extra.Doc) > 0 {
		_ = json.Unmarshal(t.Extra.Doc, &it.Doc)
	}
	it.Connector = inboxview.ConnectorRecord(t, it.Connector)
	if where := whereOf(t.Tags); where != "" {
		it.Where = where
	}
	if t.Tier != "" {
		setRuleTier(it, t)
	}
}

// setRuleTier gives an item the tier its connector's rules decided: triage leaves it alone (it is triaged at this
// move), the reason is the rule.
func setRuleTier(it *InboxItem, t connector.InboxThing) {
	it.Tier, it.Reason, it.TriagedAt, it.TriageRev = string(t.Tier), t.Why, it.Last, inboxTriageRev
	if it.Connector != nil {
		it.Connector.RuleTier = string(t.Tier)
	}
}

func containsItem(list []*InboxItem, it *InboxItem) bool { return slices.Contains(list, it) }

// replyConnectorItem sends the user's reply to a connector's item, to its thread through the connector (the hub's);
// the same text on an item already replied to went out already.
func (s *Service) replyConnectorItem(ctx context.Context, r inboxReplyReq) (already bool, err error) {
	c := r.item
	b := &s.inbox
	b.mu.Lock()
	sent := !suggestionSendOnly(ctx) && r.once.Repeated(r.text, r.live.DoneBy == "replied", r.live.open())
	b.mu.Unlock()
	if sent {
		return true, nil
	}
	if !c.Connector.CanReply {
		return false, errCannotReply
	}
	if kind := strings.TrimSpace(c.Kind); kind != "" {
		inThread := strings.Contains(c.Connector.Thread, ":thread:") || strings.Contains(c.Connector.Thread, ":handoff:")
		ctx = approvaldurable.WithInboxReplyScope(ctx, 0, kind, c.Last, inThread)
	}
	// A transport duplicate may be this manager's first delivered receipt.
	// Only the local repeat above can skip sent/waiting bookkeeping.
	if err = s.deliverInboxReply(ctx, r, func(ctx context.Context) error {
		_, err := s.connectorReply(ctx, c.Source, connector.InboxReply{Thread: c.Connector.Thread, ItemID: c.ID, Last: c.Last, Text: r.text, Mentions: r.mentions}, r.sendID)
		return err
	}); err != nil {
		return false, err
	}
	r.once.SetClientID(r.text)
	return false, nil
}

// migrateReleaseThreads is an explicit same-source migration, not a heuristic over titles or IDs. The original
// rows remain members (with their source threads and reply targets) and no receipt or notification ledger is reset.
func (b *inboxBook) migrateReleaseThreads(source string, things []connector.InboxThing) []*InboxItem {
	var changed []*InboxItem
	for _, t := range things {
		if t.ReleaseEntity.Key() == "" || len(t.ReleaseLegacyThreads) > 256 {
			continue
		}
		b.each(func(it *InboxItem) {
			if it.Source != source || it.Connector == nil {
				return
			}
			if it.Connector.Thread != t.Thread && !slices.Contains(t.ReleaseLegacyThreads, it.Connector.Thread) {
				return
			}
			key := it.Connector.ReleaseEntity.Key()
			if key != "" {
				return
			} // an established entity can never be reassigned
			b.roundWrite(it)
			it.Connector.ReleaseEntity = inboxview.ValidReleaseEntity(t.ReleaseEntity)
			changed = append(changed, it)
		})
	}
	return changed
}

// correlateReleases folds verified entities through the same membership and progress machinery as manual merges.
// An existing survivor keeps its identity; completed releases gather progress without reopening or notifying again.
func (b *inboxBook) correlateReleases(changed []*InboxItem, now time.Time) []*InboxItem {
	keys := map[string]bool{}
	for _, it := range changed {
		if it.Connector != nil && it.Connector.ReleaseEntity.Key() != "" {
			keys[it.Connector.ReleaseEntity.Key()] = true
		}
	}
	for key := range keys {
		var items []*InboxItem
		b.each(func(it *InboxItem) {
			if it.Connector != nil && it.Connector.ReleaseEntity.Key() == key && it.MergedInto == "" {
				items = append(items, it)
			}
		})
		if len(items) < 2 {
			continue
		}
		// A previously established aggregate or a completed row wins over new observations. Ties are deterministic.
		slices.SortFunc(items, func(a, c *InboxItem) int {
			var aNew, cNew bool
			if b.batch != nil {
				aWrite, cWrite := b.batch.writes[a.ID], b.batch.writes[c.ID]
				aNew, cNew = aWrite != nil && aWrite.prev == nil, cWrite != nil && cWrite.prev == nil
			}
			return inboxview.CompareReleaseSurvivor(len(a.MergedFrom) > 0, len(c.MergedFrom) > 0, a.DoneAt != nil, c.DoneAt != nil, aNew, cNew, a.StartedAt, c.StartedAt, a.ID, c.ID)
		})
		sv := items[0]
		read := sv.Read
		for _, it := range items {
			b.roundWrite(it)
		}
		sv, took := b.mergeReleaseMembers(items, now, sv)
		if sv.DoneAt != nil {
			sv.Read = read
		}
		// Newly merged moves are already in the combined chain; followMerged must not count them a second time.
		for _, it := range took {
			it.receivedInCollection = false
			if !containsItem(changed, it) {
				changed = append(changed, it)
			}
		}
		if !containsItem(changed, sv) {
			changed = append(changed, sv)
		}
	}
	return changed
}

// The blocks of inbox items a connector moving out of the hub hands over in its things' extra (connector.MigratableConnectors,
// docs/protocol/connector-protocol.md "Connectors migrated out of hub"): the apps draw a document item's rows and a feed post's notices from
// them, and a document item's status changes go back to the connector (inbox.reply's changes, through the hub).

type InboxDoc = assistantwire.InboxDoc

type DocRow = assistantwire.DocRow

type DocField = assistantwire.DocField

type DocStatus = assistantwire.DocStatus

type DocOption = assistantwire.DocOption

type DocReply = assistantwire.DocReply

type DocChange = assistantwire.DocChange

// KindMoment is the kind of a company-feed item (someone commented on, replied to or @ed the user there).
const KindMoment = "moment"

type InboxMoment = assistantwire.InboxMoment

// KindDoc is the kind of a document item (someone @ed or commented on the user in a document).
const KindDoc = "doc"

// docOffers: the change moves a row the item lists to one of its status column's values.
func docOffers(d InboxDoc, ch DocChange) bool {
	for _, r := range d.Rows {
		for _, st := range r.Status {
			if r.Ref == ch.Ref && st.Field == ch.Field {
				for _, o := range st.Options {
					if o.Name == ch.Value {
						return true
					}
				}
			}
		}
	}
	return false
}

var errNoDocRow = i18n.ErrEnglish("inbox-errors.no_doc_row")

// setDocStatus moves one row's status of a document item (the user's tap): the item's connector does it
// (inbox.reply's changes, through the hub) and reads the document again.
func (s *Service) setDocStatus(ctx context.Context, id string, ch DocChange) (InboxItem, error) {
	b := &s.inbox
	b.mu.Lock()
	it, ok := b.items[id]
	var d InboxDoc
	if ok && it.Doc != nil {
		d = *it.Doc
	}
	b.mu.Unlock()
	if !ok || d.NoticeID == "" {
		return InboxItem{}, errNoInboxItem
	}
	if it.Connector != nil || migratedThread(it) == "" {
		return InboxItem{}, errCannotReply
	}
	if !docOffers(d, ch) {
		return InboxItem{}, errNoDocRow
	}
	return s.migratedDocStatus(ctx, it, ch)
}

func inboxSourceFilter(q url.Values) (db.InboxSourceFilter, error) {
	filter := db.InboxSourceFilter{Source: strings.TrimSpace(q.Get("source")), SourceLabel: strings.TrimSpace(q.Get("source_label"))}
	return filter, assistantwire.CheckInboxSourceLabel(filter.SourceLabel)
}

func (s *Service) inboxSourceRoutes() {
	s.handle("GET /api/v1/inbox/sources", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		options, err := s.inboxSourceOptions(r.Context(), s.requestLang(r))
		if err != nil {
			s.logf("inbox: source options: %v", err)
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
			return
		}
		apierr.WriteJSON(w, assistantwire.InboxSourceOptions{SourceOptions: options})
	})
}

func (s *Service) inboxSourceOptions(ctx context.Context, lang i18n.Lang) ([]assistantwire.InboxSourceChoice, error) {
	seen := make(map[db.InboxSourceLabel]assistantwire.InboxSourceChoice)
	add := func(source, label string) {
		if source == "" {
			return
		}
		key := db.InboxSourceLabel{Source: source, Label: label}
		if _, ok := seen[key]; ok {
			return
		}
		option := assistantwire.InboxSourceChoice{Source: source, SourceLabel: label}
		switch {
		case label != "":
			option.Name = i18n.InboxSourceLabelName(lang, label)
		case source == inboxPostSource:
			option.Name = i18n.T(lang, "assistant-inbox_post.label")
		}
		seen[key] = option
	}
	cfg := s.inboxConfig(ctx)
	for _, option := range cfg.SourceOptions {
		seen[db.InboxSourceLabel{Source: option.Source}] = option
	}
	for _, source := range []string{inboxPostSource, "lark", "mail"} {
		add(source, "")
	}
	for _, source := range cfg.Extensions {
		add(source, "")
	}
	add(inboxPostSource, i18n.InboxScheduledSourceLabel)
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		add(it.Source, "")
		add(it.Source, it.SourceLabel)
	}
	s.inbox.mu.Unlock()
	if st := s.inboxDB(); st != nil {
		sources, err := st.StoredInboxSources(ctx)
		if err != nil {
			return nil, err
		}
		for _, source := range sources {
			add(source, "")
		}
		labels, err := st.StoredInboxSourceLabels(ctx)
		if err != nil {
			return nil, err
		}
		for _, label := range labels {
			add(label.Source, label.Label)
		}
	}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return nil, err
	}
	for _, task := range sc.Tasks {
		add(inboxPostSource, task.InboxSource)
	}
	sc.Mu.Unlock()
	return slices.SortedFunc(maps.Values(seen), assistantwire.CompareInboxSourceOptions), nil
}

func (s *Service) inboxPresence(r *http.Request) *assistantwire.InboxStoredSources {
	stored, known := s.inboxStoredSources(r.Context())
	if !known {
		return nil
	}
	return &stored
}

// inboxStoredSources reports every built-in source the manager retains, not only the sources in the bounded list.
// Memory covers changes not saved yet; the store also covers completed history memory no longer holds. A failed store
// read makes the answer unknown, never an empty archive, so clients keep their previous source entries visible.
func (s *Service) inboxStoredSources(ctx context.Context) (assistantwire.InboxStoredSources, bool) {
	b := &s.inbox
	b.mu.Lock()
	out, cached := b.listMemo.current.Sources(len(b.items))
	if !cached {
		for _, it := range b.items {
			inboxview.IncludeSource(&out, it.Source)
		}
	}
	b.mu.Unlock()
	if st := s.inboxDB(); st != nil {
		sources, err := st.StoredInboxSources(ctx)
		if err != nil {
			s.logf("inbox: stored sources: %v", err)
			return assistantwire.InboxStoredSources{}, false
		}
		for _, source := range sources {
			inboxview.IncludeSource(&out, source)
		}
	}
	return out, true
}
