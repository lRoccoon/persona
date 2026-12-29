package agentprefs

import (
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- hub-deleted sessions (#21216) ----

// SetHubDeleted stores the hub's session deletion notes (from Hello.DeletedSessions or fleet.deleted_sessions).
// Returns true when the stored map changed.
func (c *Component) SetHubDeleted(d assistantwire.DeletedSessions) bool {
	next := make(map[string]map[string]time.Time)
	for _, entry := range d.Sessions {
		mid, sid := string(entry.MachineID), string(entry.SessionID)
		if mid == "" || sid == "" {
			continue
		}
		if next[mid] == nil {
			next[mid] = map[string]time.Time{}
		}
		next[mid][sid] = entry.DeletedAt
	}
	c.deletedMu.Lock()
	defer c.deletedMu.Unlock()
	if hubDeletedEqual(c.hubDeleted, next) {
		return false
	}
	c.hubDeleted = next
	return true
}

func hubDeletedEqual(a, b map[string]map[string]time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	for mid, am := range a {
		bm, ok := b[mid]
		if !ok || !maps.EqualFunc(am, bm, time.Time.Equal) {
			return false
		}
	}
	return true
}

// hubDeletedAt returns the read-only deletion map for machine (nil when none).
func (c *Component) hubDeletedAt(machine string) map[string]time.Time {
	c.deletedMu.RLock()
	defer c.deletedMu.RUnlock()
	return c.hubDeleted[machine]
}

// SessionHiddenByHubDeletion reports whether row is currently hidden by a hub sessions.deleted note.
func (c *Component) SessionHiddenByHubDeletion(machine string, row proto.Session) bool {
	del := c.hubDeletedAt(machine)
	return len(del) > 0 && proto.SessionHiddenByDeletion(row, del)
}

// HubSessionHidden reports whether machine/sid is currently hidden by a hub sessions.deleted note.
// When listed is true, row's own activity determines whether newer updates revived it; when absent,
// any stored deletion note hides it until newer live activity arrives.
func (c *Component) HubSessionHidden(machine, sid string, row proto.Session, listed bool) bool {
	if machine == "" || sid == "" {
		return false
	}
	del := c.hubDeletedAt(machine)
	if len(del) == 0 {
		return false
	}
	if listed {
		return proto.SessionHiddenByDeletion(row, del)
	}
	_, ok := del[sid]
	return ok
}

// WithoutHubDeleted returns list with any rows currently hidden by hub deletion notes removed.
// Returns list itself without allocation when nothing is hidden.
func (c *Component) WithoutHubDeleted(machine string, list []proto.Session) []proto.Session {
	del := c.hubDeletedAt(machine)
	if len(del) == 0 {
		return list
	}
	for i := range list {
		if !proto.SessionHiddenByDeletion(list[i], del) {
			continue
		}
		out := make([]proto.Session, i, len(list)-1)
		copy(out, list[:i])
		for j := i + 1; j < len(list); j++ {
			if !proto.SessionHiddenByDeletion(list[j], del) {
				out = append(out, list[j])
			}
		}
		return out
	}
	return list
}

// FilterHubDeletedInPlace removes rows currently hidden by hub deletion notes in place, preserving list's backing array.
func (c *Component) FilterHubDeletedInPlace(machine string, list []proto.Session) []proto.Session {
	del := c.hubDeletedAt(machine)
	if len(del) == 0 {
		return list
	}
	n := 0
	for i := range list {
		if !proto.SessionHiddenByDeletion(list[i], del) {
			if n != i {
				list[n] = list[i]
			}
			n++
		}
	}
	return list[:n]
}

// AssistantConversation checks one live row or its archive fallback against both deletion ledgers.
// A failed live read cannot prove absence, so it must never authorize an older archive row.
func (c *Component) AssistantConversation(ctx context.Context, machine, id string,
	live func() (proto.Session, bool, error),
	archive func(context.Context, string, string) (proto.Session, bool, error),
	deletions func(context.Context, string, []proto.Session, bool) []proto.Session) bool {
	row, found, err := live()
	if err == nil && !found {
		row, found, err = archive(ctx, machine, id)
	}
	return err == nil && found && c.VisibleAssistant(ctx, machine, id, row, deletions)
}

// VisibleAssistant applies the same manager visibility rules to local and hub-provided rows.
func (c *Component) VisibleAssistant(ctx context.Context, machine, id string, row proto.Session,
	deletions func(context.Context, string, []proto.Session, bool) []proto.Session) bool {
	if id == "" || row.SessionID != id || c.SessionHiddenByHubDeletion(machine, row) {
		return false
	}
	rows := deletions(ctx, machine, []proto.Session{row}, false)
	return len(rows) == 1 && rows[0].Assistant
}
