package cursor

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// OfflineRows projects the newest Cursor chats inside the recent window into offline sessions, skipping ids the live
// pane list already owns (seen). chats must be newest-first; the projection stops at the recent-day cutoff or the
// recent-row cap, matching the live list's window.
func OfflineRows(chats []cursorChat, seen map[string]bool, now time.Time) []proto.Session {
	var out []proto.Session
	since := now.Add(-time.Duration(cursorRecentDays) * 24 * time.Hour)
	for _, ch := range chats {
		if len(out) >= cursorRecentMax || ch.Modified.Before(since) {
			break // newest first
		}
		if seen[ch.ID] {
			continue
		}
		out = append(out, cursorRowAt(ch, now))
	}
	return out
}
