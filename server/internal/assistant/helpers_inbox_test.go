package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/i18n"
)

// look is the book's ledger without its lock, for a test that runs alone or holds it.
func (b *inboxBook) look() ledger.Look { return ledgertest.Look(b.Book) }

func waitNeedsYouIdle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "the inbox count teller to finish", func() bool { return !s.inbox.look().Telling() })
}

// speak has b write for people in lang, whatever the user's language is.
func speak(b *inboxBook, lang i18n.Lang) { b.look().Speak(lang) }

// newHeldInbox is a book held for good, for a test that calls what runs under the hold and nothing that takes it.
func newHeldInbox() *inboxBook {
	b := newInbox()
	b.Hold()
	return b
}

// startInboxAgent starts the item's conversation with prompt, as the queue does once the item is being started.
func (s *Service) startInboxAgent(ctx context.Context, cfg InboxAgentConfig, it *InboxItem, prompt string) (machineID, sessionID string, err error) {
	settings := s.settings(ctx)
	target := s.models().InboxMachine(ctx, cfg.Machine, settings.MachineID, machineFallbacksOf(settings), s.machineLink)
	return s.startInboxAgentAuthorized(ctx, cfg, s.inbox.look().Reservation(it), prompt, target)
}

// itemOfAgent is the item the conversation processes, nil for none. Under b.mu.
func itemOfAgent(h *inboxHub, session string) *InboxItem {
	return record.OfAgentSession(h.Service.inbox.look().Items(), session)
}

// noteHandoff keeps a hand-off to the main conversation on it, as a confirmed one does. Under b.mu.
func (b *inboxBook) noteHandoff(it *InboxItem, to SessionRef, op string, now time.Time) {
	b.NoteHandoffLocked(it, to, op, taskapp.HandoffTargetChainText(b.UserLang(), true, ""), it.ExternalReviewGen, now)
}
