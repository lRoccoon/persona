package sidebar

import "github.com/nwverse/persona/server/internal/proto"

// TreeAgentHidden reports whether a to-do's linked Agent session should be omitted from the
// direction tree because it was archived or deleted on the hub.
//
// When the session is present in the machine's current session map (listed == true), its live row
// is authoritative so an unarchived session or a deleted session revived by newer activity reappears
// immediately. When absent, durable archive or hub-deletion records hide it, while an unarchived,
// undeleted session on an offline computer stays visible.
func TreeAgentHidden(row proto.Session, listed, archivedSnap, hubHidden bool) bool {
	if hubHidden {
		return true
	}
	if listed {
		return row.Archived || row.IsDeleted()
	}
	return archivedSnap
}

// AnyTreeNode reports whether any node in nodes or its descendants satisfies match.
func AnyTreeNode[N any](nodes []N, children func(N) []N, match func(N) bool) bool {
	for _, n := range nodes {
		if match(n) || AnyTreeNode(children(n), children, match) {
			return true
		}
	}
	return false
}
