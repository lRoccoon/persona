package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The Inbox as the Lark workbench reads it (the lark module's workbench.go): the open list and one item a card's button names.

// workbenchInbox returns the open non-noise Inbox in workbench order and, when projectLimit != 0,
// single-batch projects read-time task status lines for the first projectLimit eligible items (<0: all).
func (s *Service) workbenchInbox(ctx context.Context, lang i18n.Lang, projectLimit int) []assistantwire.WorkbenchItem {
	if !s.inbox.loaded.Load() && s.inboxDB() != nil {
		if err := s.inboxReady(ctx); err != nil {
			s.logf("inbox: workbench load: %v", err)
			return nil
		}
	}
	var out []assistantwire.WorkbenchItem
	for _, it := range s.inboxList(true) {
		if it.DoneAt == nil && it.Tier != TierNoise {
			out = append(out, workbenchItemOf(it))
		}
	}
	inboxview.SortWorkbenchItems(out)
	limit := inboxview.WorkbenchProjectLimit(len(out), projectLimit)
	if limit == 0 {
		return out
	}
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		s.logf("inbox: workbench visibility settings: %v", err)
		return out
	}
	visCfg := fullCfg.Visibility
	providerAllowed := s.inboxVisibilityProviders(visCfg)
	var ids []string
	var hints inboxview.Hints
	b := &s.inbox
	b.mu.Lock()
	for i := range limit {
		if it := b.items[out[i].ID]; it != nil && !it.VisibilityExcluded && (providerAllowed == nil || providerAllowed[it.Source]) && !inboxVisibilityWithMembersExcludedLocked(b, it, visCfg) {
			ids = append(ids, it.ID)
			hints.Capture(it.ID, inboxViewItem(it))
		}
	}
	b.mu.Unlock()
	if len(ids) == 0 {
		return out
	}
	if lang == "" {
		lang = s.botLang(ctx)
	}
	if err := inboxview.ProjectWorkbenchStatusLines(ctx, lang, out[:limit], ids, hints, s.inboxTodoLinkReader(), inboxview.BindingsReader(s.store()), s.inboxTodoSummaries); err != nil {
		s.logf("inbox: workbench task status projection: %v", err)
	}
	return out
}

// workbenchItem is the item a card's button names, as listed, while it is open or done within inboxKeepDone (the list
// carries only the newest of those, inbox_list_done.go, so it is looked up by id rather than in a list).
func (s *Service) workbenchItem(id string) (InboxItem, bool) {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[id]
	if !ok || it.DoneAt != nil && it.DoneAt.Before(time.Now().Add(-inboxKeepDone)) {
		return InboxItem{}, false
	}
	return it.listed(), true
}

// draftWorkbenchReply is the Inbox action exposed through the registered Lark host. Generation, the test hook,
// and the reload stay together so the rendered text cannot borrow a replacement suggestion's version.
func (s *Service) draftWorkbenchReply(ctx context.Context, id, instruction string, expectedVersion int, strictVersion bool) (assistantwire.WorkbenchItem, string, error) {
	publishedVersion := 0
	text, err := s.draftReplyVersionMode(ctx, id, instruction, expectedVersion, strictVersion, &publishedVersion)
	if hook := s.inbox.workbenchDraftHook; hook != nil {
		hook()
	}
	live, liveOK := s.workbenchItem(id)
	if publishedVersion > 0 && err == nil {
		// Render only the exact text/version pair created by this generation. A replacement installed before this
		// reload must never lend its newer version to the older generated text.
		g := currentSuggestion(&live)
		if !liveOK || g == nil || g.Kind != SuggestReply || g.Version != publishedVersion || g.Text != text {
			err = errSuggestionStale
		}
	}
	cardItem := workbenchItemOf(live)
	if liveOK && publishedVersion == 0 && err == nil {
		// A transient result has no publication version and must not borrow a mirror installed while it generated.
		cardItem.ReplyVersion = 0
	}
	return cardItem, text, err
}
