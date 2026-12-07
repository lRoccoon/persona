package assistant

import (
	"context"
	"time"
)

// What the Inbox tells a scheduled briefing's preflight (schedule_briefing_preflight.go) and web_publish origin checks,
// read under the book's own lock so callers outside the Inbox never reach s.inbox directly.

// inboxBookLoaded says whether what the database keeps has been read into the Inbox yet.
func (s *Service) inboxBookLoaded() bool { return s.inbox.loaded.Load() }

// inboxHasBriefingUpdates says whether the Inbox has something a briefing would report: an open, shown item past the
// noise tier that needs action, or that changed since since.
func (s *Service) inboxHasBriefingUpdates(since time.Time) bool {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	for _, it := range s.inbox.items {
		if it.open() && !it.VisibilityExcluded && it.Tier != TierNoise &&
			(it.Tier == TierAction || !it.UpdatedAt.Before(since)) {
			return true
		}
	}
	return false
}

// inboxSessionLinked reports whether (machine, session) is linked to any Inbox item; fails closed on error.
func (s *Service) inboxSessionLinked(ctx context.Context, machine, session string, assistant bool) (bool, error) {
	if session == "" {
		return false, nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	same := func(m string) bool { return machine == "" || m == "" || s.sameMachine(m, machine) }
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	for _, it := range s.inbox.items {
		if it == nil {
			continue
		}
		if (it.Agent != nil && it.Agent.SessionID == session && same(it.Agent.MachineID)) ||
			(it.Handling != nil && it.Handling.SessionID == session && same(it.Handling.MachineID)) {
			return true, nil
		}
		for _, e := range it.Chain {
			if (e.Kind == ChainAgent || e.Kind == ChainAgentStopped) && e.Link != nil && e.Link.SessionID == session && same(e.Link.MachineID) {
				return true, nil
			}
		}
		for _, ho := range it.Handoffs {
			if !assistant && ho.SessionID == session && same(ho.MachineID) {
				return true, nil
			}
		}
	}
	return false, nil
}
