// Package logicalrow puts a logical conversation's identity on its projected session row: which machine and chat
// the row names, where the conversation runs now, its activity time and its revision, and a placeholder row's time
// when only its last-seen time is known. Pure functions over the row; the assistant's fleet and logical devices call
// them (#24323).
//
//persona:layer library
package logicalrow

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// activityFloorYear is the earliest year a real activity timestamp can have. Native runtimes serialize
// an unset Go time as year 0001; V8's legacy Date.parse turns the space-separated form
// "0001-01-01 00:00:00+00:00" into 2001-01-01. Every activity projection and the clients treat
// pre-2000 values as epoch garbage (logicalActivityTracker, ApplySeenFallback, the web shortTime filter).
const activityFloorYear = 2000

// ApplyIdentity applies logical conversation identity, persisted activity timestamp,
// cross-machine execution target, and epoch revision onto a projected session row.
func ApplyIdentity(row *proto.Session, found bool, c *db.LogicalConversation, activeMachine, canonicalActive string, sameMachine bool) {
	if !found {
		*row = proto.Session{Status: proto.StatusOffline, Assistant: true, LogicalPlaceholder: true, UpdatedAt: c.UpdatedAt}
	} else {
		row.UpdatedAt = mergeActivityTime(row.UpdatedAt, c.UpdatedAt)
	}
	row.MachineID, row.SessionID = c.MachineID, c.SessionID
	if activeMachine != "" && !sameMachine {
		row.SetExecutionMachineID(wireids.MachineID(cmp.Or(canonicalActive, activeMachine)))
	} else {
		row.SetExecutionMachineID("")
	}
	if c.Epoch > 1 {
		row.Rev = c.Revision
	}
}

// mergeActivityTime picks the logical conversation's projected last-activity time from the live
// physical segment report and the persisted logical activity time. The persisted time is the newest
// real activity observed across every segment (db.logicalActivityTracker, which already drops
// pre-2000 payload and fallback times). A live report that is zero, a pre-2000 sentinel, or older
// than that history must never rewind the logical conversation: this happens when an old node or a
// 0-step prepared segment reports a native Go zero time that V8 mis-parses as 2001-01-01, which
// otherwise drags a conversation whose real activity is days ago back to the year 2001 in every
// list and tool output. The newest trustworthy timestamp wins, so genuinely newer live activity
// (for example a running turn whose report precedes persisted items) is still kept.
func mergeActivityTime(live, persisted time.Time) time.Time {
	if isTrustworthyActivity(live) && (persisted.IsZero() || !live.Before(persisted)) {
		return live
	}
	return persisted
}

// isTrustworthyActivity reports whether t can be a real activity timestamp: non-zero and at or after
// the year-2000 sanity floor shared by every activity projection.
func isTrustworthyActivity(t time.Time) bool {
	return !t.IsZero() && t.Year() >= activityFloorYear
}

// ApplySeenFallback fills an offline logical placeholder's zero UpdatedAt from a real
// post-2000 SeenAt timestamp so migrated placeholders do not serialize Go's zero time.
func ApplySeenFallback(row *proto.Session) {
	if row.LogicalPlaceholder && row.UpdatedAt.IsZero() && !row.SeenAt.IsZero() && row.SeenAt.Year() >= activityFloorYear {
		row.UpdatedAt = row.SeenAt
	}
}
