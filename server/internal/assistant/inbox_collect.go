package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxage"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkRequestAccount sets a Feishu item's OLAccount for the lark.account the hub runs with now.
func (b *inboxBook) larkRequestAccount(it *InboxItem) {
	if it.Lark == nil {
		return
	}
	it.Lark.OLAccount = 0
	if a := larkItemAccount(it); a != b.larkDefault() {
		it.Lark.OLAccount = a
	}
}

// larkDefault is the lark.account the hub runs with now.
func (b *inboxBook) larkDefault() int { return max(int(b.larkAccount.Load()), 1) }

// larkItemAccount is the gateway account a Feishu item came from; zero in rows from before accounts were recorded
// is account 1.
func larkItemAccount(it *InboxItem) int {
	if it.Lark == nil {
		return 0
	}
	return max(it.Lark.AccountID, 1)
}

// InboxCollected is inbox.collected: what one collection of the hub read. It applies what changed; the items a
// plugin's connector starts enter the list once triaged (admitInbox, in the background): until then nothing lists,
// stores or works on them. A round older than the last one applied of the hub's run is dropped (it was held up on the
// way); while what the inbox keeps can't be read the round is refused (errInboxUnavailable: the hub hands it again).
func (s *Service) InboxCollected(ctx context.Context, r assistantwire.InboxRound) error {
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	b := &s.inbox
	b.HoldRounds()
	defer b.ReleaseRounds()
	if last, ok := b.TakeRound(r.Epoch, r.Seq); !ok {
		s.logf("inbox: round %d is older than %d, which was applied: dropped", r.Seq, last)
		return nil
	}
	cfg := s.inboxConfig(ctx)
	recon := s.entityReconContext(ctx)
	b.knowExtensions(cfg.Extensions)
	b.srcMu.Lock()
	for id, name := range r.Names {
		b.names[id] = name
	}
	for _, src := range r.Sources {
		b.names[src.ID] = src.Name
		b.builtin[src.ID] = !src.Extension
		if src.Extension {
			b.extensions[src.ID] = true
		}
		for kind, d := range src.Kinds {
			b.kinds[src.ID+"/"+kind] = d
		}
		if src.Via != "" {
			b.vias[src.ID] = inboxVia{connector: src.Via, source: src.ViaSource, chats: src.Chats}
		}
	}
	b.srcMu.Unlock()
	captureExternal := s.externalInboxDB() != nil
	b.Hold()
	b.externalCapture = captureExternal
	b.larkAccount.Store(int64(cfg.LarkAccount))
	batch := b.BeginRound(r.Replay)
	b.recon = recon
	if !r.Replay {
		for _, src := range r.Sources {
			if src.Off || src.ReadError != "" {
				continue
			}
			if src.Group {
				if !b.settleGrouped[src.ID] {
					if b.settleGrouped == nil {
						b.settleGrouped = map[string]bool{}
					}
					b.settleGrouped[src.ID] = true
					delete(b.settleNoGroup, src.ID)
				}
			} else {
				delete(b.settleGrouped, src.ID)
				if b.settleNoGroup == nil {
					b.settleNoGroup = map[string]bool{}
				}
				b.settleNoGroup[src.ID] = true
			}
		}
	}
	b.Release()
	var changed []*InboxItem
	// Mail (the hub's own), then the connectors in the order the hub has them.
	if r.Mail != nil {
		changed = append(changed, s.collectMail(ctx, r.Mail)...)
	}
	for _, src := range r.Sources {
		if src.ReadError != "" && len(src.Things) == 0 {
			continue // not read, and nothing held for it: what it had stays, and so does its held-back count
		}
		// A failed source may still carry what an earlier round read while the manager was away (the hub's held round,
		// mergeRounds): those things are applied; the failure is noted below either way.
		changed = append(changed, s.collectSource(ctx, src)...)
	}
	s.inbox.SyncRuleVisibility(ctx)
	b.Hold()
	readsChanged := false
	if !r.Replay {
		readsChanged = b.recordReads(r)
	}
	batch.SetSources(r.Names)
	if r.Replay {
		for _, src := range r.Sources {
			for _, thing := range src.Things {
				b.Each(func(it *InboxItem) {
					if it.Open() && it.Source == src.ID && it.Connector != nil && it.Connector.Thread == thing.Thread && it.HoldsLast(thing.Last) {
						batch.Select(it.ID)
					}
				})
			}
		}
	}
	// Done past ledger.ForgetAfter leaves memory; its row stays as history until purgeInboxHistory (below) deletes it.
	for id, it := range b.Held().Items() {
		if !r.Replay && it.DoneAt != nil && time.Since(*it.DoneAt) > ledger.ForgetAfter {
			b.Drop(id)
		}
	}
	now := time.Now()
	// The round's last step files and tiers what it changed: those writes are taken up again (RoundWrite), and the
	// mutes' filings join them. A row that fails is undone to what it holds, and the sources bring it again (#91).
	for _, it := range changed {
		b.RoundWrite(it)
	}
	b.RoundSilent()
	changed = append(changed, b.RoundMuted(b.ApplyMutesLocked(now, batch.Selection()))...)
	if !r.Replay {
		// Normal merge maintenance may change rows outside an explicit recovery's selection.
		changed = b.correlateReleases(changed, now)
		changed = b.FollowMerged(append(changed, b.ReleaseMembers()...), now)
	}
	// Settle alias-only writes before unlocking so rollback preserves owner actions during routing.
	// Rows also in changed can still be updated after routing and settle with the rest of the round.
	b.SettleSilent(changed)
	b.Release()
	s.prepareExternalInbox(ctx, changed)
	b.Hold()
	changed, todo := b.sortBatch(batch, changed, now)
	if !r.Replay && len(batch.Staged()) > 0 {
		var admitted []*InboxItem
		for _, it := range changed {
			if batch.Started(it.ID) {
				admitted = append(admitted, it)
			}
		}
		for _, x := range b.reconcileExternalEntityStateItemsLocked(admitted, nil, now, true, recon) {
			if !containsItem(changed, x) {
				changed = append(changed, x)
			}
		}
	}
	b.applyRuledPolicies(changed)
	silent, ws := b.RoundWrites(changed)
	var replayIDs []string
	var replayMoves []inboxMove
	for id := range batch.Selection() {
		if it := b.Held().Items()[id]; it != nil && it.Open() { // the mute pass may have filed a selected item
			replayIDs = append(replayIDs, id)
			replayMoves = append(replayMoves, inboxMove{id, it.Last})
		}
	}
	b.EndRound()
	b.recon = entityReconCtx{}
	b.Release()
	failed := b.SaveRound(ctx, changed, silent, ws, r.Replay)
	if r.Replay && len(failed) > 0 {
		return fmt.Errorf("Inbox replay could not save %d item(s); inspect retained items before retrying", len(failed))
	}
	if r.Replay {
		if len(replayIDs) > 0 {
			s.handoffLarkMentions(ctx, replayIDs...)
			s.handleRecoveredInbox(ctx, replayMoves)
		}
		// Recovery must not wake or maintain any unrelated Inbox item.
		return nil
	}
	// Provider details already fetched for these Inbox moves can refresh task-bound criterion evidence without a
	// model turn, an Agent delivery or another GitHub request. Do this only for newly collected events, not replay.
	saved := s.inbox.SavedItems(changed, failed)
	s.observeCriterionInboxEvents(ctx, saved)
	var oncallInputs []assistantwire.UrgentCallOncallInput
	var oncallCandidates []connectorwire.OncallSourceCandidate
	for _, it := range saved {
		if it == nil || it.Connector == nil {
			continue
		}
		if it.Connector.OncallCandidate != nil {
			oncallCandidates = append(oncallCandidates, *it.Connector.OncallCandidate)
		}
		if it.Connector.Oncall != nil {
			oncallInputs = append(oncallInputs, urgentcall.NewOncallInput(it.ID, it.Source, it.Title, it.Summary, it.Preview, it.Connector.Oncall,
				it.Connector.OwnerAssigned, it.Connector.Oncall.Mentioned,
				it.DoneAt != nil || it.Read || it.OwnerResponse != nil || it.SettledOf != ""))
		}
	}
	if len(oncallCandidates) > 0 {
		s.urgentcall().RecordOncallCandidates(ctx, oncallCandidates)
	}
	if len(oncallInputs) > 0 {
		s.urgentcall().ObserveOncallInbox(ctx, oncallInputs, now)
	}
	s.ageOutInboxNoise(ctx, now)
	s.handoffLarkMentions(ctx)
	b.PurgeHistory(ctx, now)
	if readsChanged && len(changed) == 0 {
		s.inboxChanged(ctx, nil) // nothing came in, but which sources could be read did (saveInbox tells otherwise)
	}
	if s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
	s.triageInbox(ctx)
	s.settleInbox(ctx) // "Needs you" events the owner answered in the source, or that were closed there (inbox_settle.go)
	s.translateInbox(ctx)
	s.admitInbox(ctx, batch, todo)
	b.Hold()
	followDue := slices.ContainsFunc(changed, func(it *InboxItem) bool {
		return it.Open() && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity &&
			(it.Follow.Due || it.Follow.CheckAt != nil && !it.Follow.CheckAt.After(now))
	})
	b.Release()
	if followDue {
		s.handInbox(ctx)
	}
	return nil
}

func (s *Service) ageOutInboxNoise(ctx context.Context, now time.Time) {
	// Folded noise gets the short 24-hour owner review window (#25965), not the
	// 7-day activity window used for older chats/mail history. Auto-filed rows
	// stay in the 90-day done history and remain undoable.
	cutoff := inboxage.NoiseCutoff(now)
	candidates := s.inbox.Inactive(cutoff)
	if len(candidates) == 0 {
		return
	}
	// To-do backlinks and task links may live outside the Inbox row.
	linked := map[string]bool{}
	if read := s.inboxTodoLinkReader(); read != nil {
		links, err := read(ctx, candidates)
		if err != nil {
			s.logf("inbox: read task links before aging out noise: %v", err)
			return
		}
		linked = inboxview.ActiveLinkedInboxItems(links)
	}
	candidates = slices.DeleteFunc(candidates, func(id string) bool { return linked[id] })
	s.inbox.FileInactive(ctx, candidates, cutoff, now)
}

// inboxMove identifies one activity even if ordinary polling advances its row.
type inboxMove struct{ id, last string }

// An explicit recovery may name an older request than the twin's normal age
// limit. Queue only the selected activities, retaining their actual source time
// and the user's existing twin enablement, policy and concurrency limits.
func (s *Service) handleRecoveredInbox(ctx context.Context, moves []inboxMove) {
	if len(moves) == 0 {
		return
	}
	go func() {
		ctx := context.WithoutCancel(ctx)
		b := &s.inbox
		// Built-in recoveries are already admitted, but unruled messages still
		// need normal triage before escalation. Do not run the global pass.
		b.triaging.Lock()
		var ready []inboxMove
		for _, move := range moves {
			b.Hold()
			it := b.Held().Items()[move.id]
			needsTriage := it != nil && it.Last == move.last && it.Open() && !it.HandlesNewMessages() &&
				it.TriagedAt != it.Last && it.Context != ""
			b.Release()
			if needsTriage {
				if w := s.triage(ctx, it, move.last); w != nil {
					s.saveWrites(ctx, []*ledger.Write{w}, "its recovered triage")
				}
			}
			b.Hold()
			it = b.Held().Items()[move.id]
			// Legacy queued records also need a saved model or rule tier before the start pass can take them.
			if it != nil && it.Last == move.last && it.Open() && (it.HandlesNewMessages() || it.Tiered()) {
				ready = append(ready, move)
			}
			b.Release()
		}
		b.triaging.Unlock()
		if len(ready) == 0 {
			return // An empty selection would make the helpers below operate globally.
		}
		inboxCfg := s.inboxConfig(ctx)
		cfg := inboxCfg.Agent
		if !cfg.Enabled {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, inboxAgentStartWait)
		defer cancel()
		policy := record.CompileReplyPolicy(inboxCfg.ReplyPolicy)
		s.gateReplyPolicyQueue(ctx, policy, time.Time{}, ready...)
		s.saveWrites(ctx, b.escalateWithPolicy(time.Time{}, time.Now(), policy, ready...), "the recovered items' escalation")
		if !b.handing.TryLock() {
			return // an ordinary pass, or the next round, can start the selected queued work
		}
		s.startInboxAgents(ctx, cfg, ready...)
		b.handing.Unlock()
		if b.handAgain.Load() {
			s.handInbox(ctx) // a normal event arrived while the recovery held the start lock
		}
	}()
}

// recordReads keeps which of a round's sources could not be read, under b.mu: a source read now (or off) is cleared,
// one that failed is marked, one the hub no longer has goes, the others keep theirs. The mail accounts are a mail
// round's (those it names as failed; a round without mail keeps them, and they go with mail itself). It says whether
// that changed.
func (b *inboxBook) recordReads(r assistantwire.InboxRound) bool {
	next, changed := inboxview.ReadErrorsAfterRound(b.readErrs, r)
	b.readErrs = next
	mailChanged := b.recordMailReads(r)
	return changed || mailChanged
}

// ---- the connectors' ----

// collectSource applies one connector's things: its batches go to be related to events (in the background), a
// migrated connector's things with extra keep the items' own blocks, the others become generic items; then the open
// items its rules now leave out are filed.
func (s *Service) collectSource(ctx context.Context, src assistantwire.InboxSource) []*InboxItem {
	b := &s.inbox
	b.ReadSource(src.ID, src.Name)
	if len(src.Things) == 0 && !src.Settles {
		return nil
	}
	// The conversations that wrote into a batch's chat as the user hear of it (chat_reply.go); the batch goes on as it is.
	s.tellChatWriters(ctx, src)
	// Follow-ups waiting for a reply in one of these chats look at it now (schedule_wake_on.go); the things go on as they are.
	s.schedule().NoteWakeOnThings(src)
	// State reports update their existing events; batches of new messages go to the model, not the list.
	things, changed := s.applyGroupStates(ctx, src, s.prepareOwnerPromises(ctx, src))
	things = s.relateBatches(ctx, src, things)
	var own []connector.InboxThing // a migrated connector's things that keep the inbox's own item shape
	if src.Migrated {
		generic := things[:0:0]
		for _, t := range things {
			if t.Extra.HasBlock() { // only rule_tier (GitHub's, #2830): a generic item like any connector's
				own = append(own, t)
			} else {
				generic = append(generic, t)
			}
		}
		things = generic
	}
	if !src.Counts {
		things = inboxview.WithoutCounts(things)
	}
	b.Hold()
	changed = append(changed, b.applyConnector(src.ID, src.Name, things, time.Now())...)
	changed = append(changed, b.applyMigrated(src.ID, own, time.Now())...)
	b.SettleRound()
	b.Release()
	if src.Settles {
		changed = append(changed, s.settleConnector(ctx, src.ID)...)
	}
	return changed
}

type inboxRunHost struct{ s *Service }

func (h inboxRunHost) Store() inboxrun.KV      { return h.s.Store() }
func (h inboxRunHost) Logf(f string, a ...any) { h.s.logf(f, a...) }
func (h inboxRunHost) ApplyRound(ctx context.Context, r assistantwire.InboxRound) error {
	return h.s.InboxCollected(ctx, r)
}
func (h inboxRunHost) Existing(ctx context.Context, ids []string) (map[string]bool, error) {
	if err := h.s.inboxReady(ctx); err != nil {
		return nil, err
	}
	b := &h.s.inbox
	found := b.ExistingIDs(ids)
	return inboxrun.IncludeHistory(ctx, h.s.inboxDB(), found)
}

func (s *Service) inboxRunSettings() []ownSetting {
	cfg := ownSetting{Setting: inboxrun.AutomationEntry(inboxrun.ConfigKey, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) { return inboxrun.ConfigJSON(ctx, s.Store()) },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			c, err := inboxrun.PrepareConfig(raw)
			if err != nil {
				return nil, err
			}
			return &ownChange{decisionClass: proto.DecisionInPerson, cardText: func(l i18n.Lang) string {
				return i18n.T(l, "assistant-settings_tool.inbox_run_change", i18n.Args{"summary": inboxrun.CardSummary(c)})
			}, apply: func(ctx context.Context) (string, error) {
				if err := inboxrun.SavePrepared(ctx, s.Store(), c); err != nil {
					return "", err
				}
				s.settingsChanged(ctx)
				return "Inbox automation registration saved.", nil
			}}, nil
		}}
	audit := ownSetting{Setting: inboxrun.AutomationEntry(inboxrun.AuditKey, []string{"get"}),
		get: func(ctx context.Context) (string, error) { return inboxrun.AuditJSON(ctx, s.Store(), 50) }}
	return []ownSetting{cfg, audit}
}

func (s *Service) CreateAutomationCard(ctx context.Context, raw json.RawMessage) (string, error) {
	o, _, err := s.lookupManagedOwnSetting(ctx, inboxrun.ConfigKey)
	if err != nil {
		return "", err
	}
	ch, err := s.prepareOwnSettingAction(ctx, o, "set", raw)
	if err != nil {
		return "", err
	}
	l := s.lang(ctx)
	p := ch.card(l)
	card, op := s.buildOwnSettingCardOp(ctx, ToolCall{}, o, "set", raw, ch, l, p, ch.effectiveDigest(o.Key, "set", p), false, p, settingCardTitle(o, l), ch.decisionClass, inboxrun.CardPrefix+randomHex(8))
	return card.ID, s.publishDetachedPreparedCard(ctx, card, op, card.CreatedAt)
}
func (s *Service) AutomationCardOutcome(ctx context.Context, id string) (string, *proto.Resolution, error) {
	return s.fleetStore().InteractionOutcome(ctx, id)
}

type inboxReplayToolArgs struct {
	ChatID     string   `json:"chat_id"`
	Start      string   `json:"start"`
	End        string   `json:"end"`
	MessageIDs []string `json:"message_ids"`
	ReadOnly   bool     `json:"read_only,omitempty"`
}

func (s *Service) toolInboxReplay(ctx context.Context, args json.RawMessage) (string, error) {
	if err := s.inboxReady(ctx); err != nil {
		return "", err
	}
	if isOutwardReader(ctx) {
		return "", fmt.Errorf("Lark Inbox replay is unavailable in conversations that write to other people")
	}
	var in inboxReplayToolArgs
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return "", fmt.Errorf("arguments: expected one JSON object")
	}
	if err := inboxread.ValidateReplayArgs(in.ChatID, in.Start, in.End, in.MessageIDs); err != nil {
		return "", err
	}
	if !in.ReadOnly {
		req := assistantwire.InboxLarkReplay{ChatID: assistantwire.InboxReplayChatID(in.ChatID), Start: in.Start, End: in.End, MessageIDs: in.MessageIDs}
		if err := s.appCall(ctx, assistantwire.AppInbox, assistantwire.InboxCollect,
			assistantwire.InboxCollectRequest{LarkReplay: &req}, nil); err != nil {
			return "", err
		}
	}
	return s.inboxReplayItems(in.ChatID, in.MessageIDs)
}

func (s *Service) inboxReplayItems(chatID string, messageIDs []string) (string, error) {
	base := "larkcli:chat:" + chatID
	wanted := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		wanted[id] = struct{}{}
	}
	type result struct {
		Items []InboxItem `json:"items"`
	}
	out := result{Items: []InboxItem{}}
	b := &s.inbox
	b.Hold()
	for _, it := range b.Held().Items() {
		if it.Source != "larkcli" || it.Connector == nil {
			continue
		}
		if _, ok := wanted[inboxview.LarkReplayMessage(base, it.Connector.Thread, it.Last)]; !ok {
			continue
		}
		listed := it.Listed()
		listed.Context = it.Context
		out.Items = append(out.Items, listed)
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].ID < out.Items[j].ID })
	raw, err := json.Marshal(out)
	b.Release()
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// publishReviewConflict supplements missing forge notifications, without a second
// poller or delivery path. Each URL/head has its own durable receipt; recovery or
// another task observing the same head never creates another notification.
func (s *Service) publishReviewConflict(ctx context.Context, todoID string, status TodoPRStatus) error {
	if !inboxcontext.ReviewConflictPublishable(status.Own, status.State, status.Conflicts, status.HeadOID, status.BaseOID) {
		return nil
	}
	t, ok := s.todoNow(todoID)
	if !ok || !taskOpen(t) {
		return nil
	}
	excluded, err := s.stagePRExclusions(ctx, todoID)
	if err != nil || excluded[normalizePRKey(status.URL)] {
		return err
	}
	if !slices.ContainsFunc(append([]string{t.PRURL}, t.PRs...), func(u string) bool { return normalizePRKey(u) == normalizePRKey(status.URL) }) { // its own PR alone
		return nil
	}
	identity, link, err := repository.ParseTaskLink(status.URL)
	if err != nil || link.Kind != "pull_request" {
		return nil
	}
	at := status.CheckedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	thing := inboxcontext.ReviewConflict(s.lang(ctx), link.CanonicalURL, identity.Path, status.Title, status.HeadOID, status.BaseOID, at)
	_, err = s.publishSyntheticInbox(ctx, identity.Provider, "review_conflict", link.CanonicalURL+"\n"+status.HeadOID, thing)
	return err
}

func (s *Service) publishDeploymentSkip(ctx context.Context, f assistantwire.DeploymentFailure, now time.Time) (string, error) {
	identityKey, thing, err := inboxcontext.DeploymentSkip(f, now, s.lang(ctx))
	if err != nil {
		return "", err
	}
	added, err := s.publishSyntheticInbox(ctx, inboxPostSource, inboxcontext.DeploymentSkipKind, identityKey, thing)
	if err != nil {
		return "", err
	}
	if added {
		return "inbox_recorded", nil
	}
	return "inbox_duplicate", nil
}

func (s *Service) publishSyntheticInbox(ctx context.Context, source, kind, identity string, thing connector.InboxThing) (bool, error) {
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	b := &s.inbox
	b.HoldRounds()
	defer b.ReleaseRounds()
	key := fmt.Sprintf("inbox.%s.%x", kind, sha256.Sum256([]byte(identity)))
	st := s.store()
	if st == nil {
		return false, fmt.Errorf("synthetic Inbox item requires persistent storage")
	}
	var receipt time.Time
	if _, err := st.Setting(ctx, key, &receipt); err != nil {
		return false, err
	}
	forward := s.inboxTodoForwardOn(ctx)
	if !receipt.IsZero() {
		if forward {
			s.forwardInboxSoon(ctx)
		}
		return false, nil
	}
	b.srcMu.RLock()
	name := b.names[source]
	b.srcMu.RUnlock()
	s.inbox.SyncRuleVisibility(ctx)
	b.Hold()
	b.externalCapture = s.externalInboxDB() != nil
	// This already-tiered activity skips model admission, including on an extension.
	batch := b.BeginRound(true)
	changed := b.applyConnector(source, name, []connector.InboxThing{thing}, thing.At)
	// Keep the ordinary mute and rollback rules, scoped to this new activity.
	for _, it := range changed {
		batch.Select(it.ID)
	}
	changed = append(changed, b.RoundMuted(b.ApplyMutesLocked(thing.At, batch.Selection()))...)
	b.Release()
	// Resolve scoped-source admission just like an ordinary collection. Until
	// this finishes, externalChecking deliberately excludes legacy forwarding.
	s.prepareExternalInbox(ctx, changed)
	b.Hold()
	changed, _ = b.sortBatch(batch, changed, thing.At)
	b.SettleRound()
	writes := b.RoundSaved(changed)
	b.EndRound()
	b.Release()
	if failed := s.inbox.SaveUndo(ctx, changed, s.inbox.UndoWrites(writes, "synthetic Inbox item")); len(failed) != 0 {
		return false, fmt.Errorf("synthetic Inbox item could not be saved")
	}
	s.observeCriterionInboxEvents(ctx, changed)
	if err := st.PutSetting(ctx, key, thing.At); err != nil {
		return false, err
	}
	s.logf("inbox: synthesized %s %s item=%s forwarding=%t", kind, thing.URL, connectorInboxItemID(source, thing.Thread, thing.Last), forward)
	if forward {
		s.forwardInboxSoon(ctx)
	}
	return true, nil
}

// translateJob is one mail target language whose translation may be stale. Its fields snapshot the item version and
// mail coordinates so the pass can recheck the live item before and after the model call.
type translateJob struct {
	id, source, target, account, mailbox, last string
	updatedAt                                  time.Time
	generation, uid                            uint32
}

func (j translateJob) sameMailVersion(it *InboxItem) bool {
	return it != nil && it.Open() && it.Source == j.source && it.Last == j.last && it.BodyOf == j.last && it.UpdatedAt.Equal(j.updatedAt) && it.Mail != nil && it.Mail.AccountID == j.account && it.Mail.Mailbox == j.mailbox && it.Mail.Generation == j.generation && len(it.Mail.UIDs) > 0 && it.Mail.UIDs[len(it.Mail.UIDs)-1] == j.uid
}

func (s *Service) translateJobAllowed(ctx context.Context, j translateJob) (bool, error) {
	s.inbox.Hold()
	it := s.inbox.Held().Items()[j.id]
	current := j.sameMailVersion(it) && !it.VisibilityExcluded
	s.inbox.Release()
	if !current {
		return false, nil
	}
	return s.inboxVisibilityModelAllowed(ctx, it)
}

// translateInbox translates what needs it, in the background, one pass at a time.
func (s *Service) translateInbox(ctx context.Context) {
	// Like triageInbox: the pass outlives the caller, since a pull to refresh answers before it is done.
	ctx = context.WithoutCancel(ctx)
	b := &s.inbox
	if v, _ := s.settingsLastGood(ctx); !inboxTranslateEnabledOf(v) || !b.translating.TryLock() {
		return
	}
	go func() {
		defer b.translating.Unlock()
		cfg, err := s.fetchInboxConfig(ctx, assistantwire.InboxConfigParams{Cached: true, Translate: true})
		if err != nil || len(cfg.Translate) == 0 {
			return
		}
		fingerprint, err := s.inboxtranslate().Fingerprint(ctx)
		if err != nil {
			return
		}
		b.Hold()
		var jobs []translateJob
		for _, it := range b.Held().Items() {
			if it.Mail == nil || len(it.Mail.UIDs) == 0 {
				continue
			}
			m := it.Mail
			for _, t := range cfg.Translate {
				if inboxtranslate.MailPassCandidate(true, it.Open(), len(m.UIDs), it.BodyOf == it.Last,
					it.Translations[t], it.Last, fingerprint, it.Title+"\n"+it.Preview, t) {
					jobs = append(jobs, translateJob{id: it.ID, source: it.Source, target: t, account: m.AccountID, mailbox: m.Mailbox, last: it.Last, updatedAt: it.UpdatedAt, generation: m.Generation, uid: m.UIDs[len(m.UIDs)-1]})
				}
			}
		}
		b.Release()
		sort.Slice(jobs, func(i, j int) bool { return jobs[i].updatedAt.After(jobs[j].updatedAt) }) // newest first
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			if v, _ := s.settingsLastGood(ctx); !inboxTranslateEnabledOf(v) {
				return
			}
			if allowed, err := s.translateJobAllowed(ctx, j); err != nil {
				s.logf("inbox: translate %s: chat visibility: %v", j.id, err)
				return
			} else if !allowed {
				continue
			}
			t, err := s.inboxtranslate().MailFresh(ctx, assistantwire.InboxMailRef{AccountID: j.account, UID: j.uid, Mailbox: j.mailbox}, j.target, fingerprint)
			if err != nil {
				if paused, _ := modelPaused(err); paused || models.IsPurposeDisabled(err) {
					return
				}
				s.logf("inbox: translate %s into %s: %v", j.id, j.target, err)
				continue
			}
			if b.trHook != nil {
				b.trHook()
			}
			if v, _ := s.settingsLastGood(ctx); !inboxTranslateEnabledOf(v) {
				return
			}
			if allowed, err := s.translateJobAllowed(ctx, j); err != nil {
				s.logf("inbox: translate %s: chat visibility: %v", j.id, err)
				return
			} else if !allowed {
				continue
			}
			b.Hold()
			cur := b.Held().Items()[j.id]
			if !j.sameMailVersion(cur) || cur.VisibilityExcluded {
				b.Release()
				continue
			}
			w := ledger.BeginWrite(cur)
			if cur.Translations == nil {
				cur.Translations = map[string]*InboxTranslation{}
			}
			cur.Translations[j.target] = &InboxTranslation{Subject: t.Subject, Preview: clip(oneLine(t.Text), 200), Text: t.Text,
				Clipped: t.Clipped, Of: j.last, ModelFingerprint: t.ModelFingerprint}
			b.Settle(w)
			b.Release()
			// Undone (#4981), the item holds what its row does: the next pass makes this one again, from the cache.
			s.saveWrites(ctx, []*ledger.Write{w}, "its translation")
		}
	}()
}
