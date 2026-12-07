package assistant

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// publishReviewConflict supplements missing forge notifications, without a second
// poller or delivery path. Each URL/head has its own durable receipt; recovery or
// another task observing the same head never creates another notification.
func (s *Service) publishReviewConflict(ctx context.Context, todoID string, status TodoPRStatus) error {
	if !reviewConflictPublishable(status) {
		return nil
	}
	t, ok := s.todoNow(todoID)
	if !ok || !taskOpen(t) {
		return nil
	}
	excluded, err := s.stagePRExclusions(ctx, todoID)
	if err != nil {
		return err
	}
	if excluded[normalizePRKey(status.URL)] {
		return nil
	}
	bound := false
	for _, u := range polledPRs(t) {
		if normalizePRKey(u) == normalizePRKey(status.URL) {
			bound = true
			break
		}
	}
	if !bound {
		return nil
	}
	identity, link, err := repository.ParseTaskLink(status.URL)
	if err != nil || link.Kind != "pull_request" {
		return nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	b := &s.inbox
	b.running.Lock()
	defer b.running.Unlock()
	key := fmt.Sprintf("inbox.review_conflict.%x", sha256.Sum256([]byte(link.CanonicalURL+"\n"+status.HeadOID)))
	st := s.store()
	if st == nil {
		return fmt.Errorf("conflict notification requires persistent storage")
	}
	var receipt time.Time
	if _, err := st.Setting(ctx, key, &receipt); err != nil {
		return err
	}
	if !receipt.IsZero() {
		// Publication is durable, but its asynchronous forwarding kick is not.
		// Re-observation resumes pending rows after restart; the persisted
		// forwarding receipt still prevents duplicate accepted deliveries.
		if s.inboxTodoForwardOn(ctx) {
			s.forwardInboxSoon(ctx)
		}
		return nil
	}
	source := identity.Provider
	b.srcMu.RLock()
	name := b.names[source]
	b.srcMu.RUnlock()
	lang := s.lang(ctx)
	at := status.CheckedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	// The base is the tip observed by the forge, not a claim about which single
	// commit caused the conflict. Both commits are evidence for the Agent to verify.
	body := i18n.T(lang, "assistant-review_conflict.body", i18n.Args{"url": link.CanonicalURL, "head": status.HeadOID, "base": status.BaseOID})
	thing := connector.InboxThing{Thread: "review-conflict:" + link.CanonicalURL + "@" + status.HeadOID,
		Kind: "review_conflict", Label: i18n.T(lang, "assistant-review_conflict.label"),
		Title: status.Title, Sender: i18n.T(lang, "assistant-review_conflict.sender"),
		Preview: body, Context: body, At: at, Last: status.HeadOID, URL: link.CanonicalURL,
		Tags:        []connector.Tag{{Key: connector.TagRepo, Value: strings.ToLower(identity.Path), Name: identity.Path}, {Key: connector.TagSender, Value: "persona-review-monitor", Name: i18n.T(lang, "assistant-review_conflict.sender")}},
		ThreadState: "open", HeadOID: connectorwire.ConnectorCommitOID(status.HeadOID), Tier: connector.TierAction, Why: i18n.T(lang, "assistant-review_conflict.reason")}
	b.mu.Lock()
	b.externalCapture = s.externalInboxDB() != nil
	b.batch = newInboxBatch()
	// This hub-generated, already-tiered activity is admitted immediately even
	// when the forge connector is an extension. Never strand it in batch.items.
	b.batch.only = map[string]bool{}
	changed := b.applyConnector(source, name, []connector.InboxThing{thing}, at)
	// Keep the ordinary mute and rollback rules, scoped to this new activity.
	for _, it := range changed {
		b.batch.only[it.ID] = true
	}
	changed = append(changed, b.roundMuted(b.applyMutes(at, b.batch.only))...)
	b.mu.Unlock()
	// Resolve scoped-source admission just like an ordinary collection. Until
	// this finishes, externalChecking deliberately excludes legacy forwarding.
	s.prepareExternalInbox(ctx, changed)
	b.mu.Lock()
	b.settleRound()
	writes := b.roundSaved(changed)
	b.batch = nil
	b.mu.Unlock()
	if failed := s.saveInboxUndo(ctx, changed, s.undoWrites(writes, "synthetic review conflict")); len(failed) != 0 {
		return fmt.Errorf("conflict notification could not be saved")
	}
	s.observeCriterionInboxEvents(ctx, changed)
	if err := st.PutSetting(ctx, key, at); err != nil {
		return err
	}
	forward := s.inboxTodoForwardOn(ctx)
	s.logf("inbox: synthesized review conflict %s head=%s base=%s item=%s forwarding=%t", link.CanonicalURL, status.HeadOID, status.BaseOID, connectorInboxItemID(source, thing.Thread, thing.Last), forward)
	if forward {
		s.forwardInboxSoon(ctx)
	}
	return nil
}

func reviewConflictPublishable(status TodoPRStatus) bool {
	return status.Own && status.State == "open" && status.Conflicts && status.HeadOID != "" && status.BaseOID != ""
}
