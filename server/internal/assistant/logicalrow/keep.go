package logicalrow

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// MaxExtraLogicalKeep bounds how many additional unarchived active logical conversations
// outside the explicit profile keep set are protected in node.configure keep_sessions.
const MaxExtraLogicalKeep = 64

// ResolveKeep maps explicit profile keep references through active logical conversation segments
// and appends up to MaxExtraLogicalKeep additional unarchived, non-deleted logical conversations
// ordered newest-first. Deleted logical conversations are omitted; references without a logical
// record are preserved as-is. Output order is deterministic so unchanged sets do not re-push
// node.configure keep_sessions.
func ResolveKeep(
	base []assistantwire.SessionRef,
	logical []db.LogicalConversation,
	isArchived func(sessionID string) bool,
	canonical func(machineID string) string,
) []assistantwire.SessionRef {
	if len(logical) == 0 {
		return base
	}
	canon := func(m string) string {
		if m != "" && canonical != nil {
			if c := canonical(m); c != "" {
				return c
			}
		}
		return m
	}

	byKey := make(map[[2]string]*db.LogicalConversation, len(logical)*2)
	for i := range logical {
		c := &logical[i]
		if c.MachineID == "" || c.SessionID == "" {
			continue
		}
		byKey[[2]string{c.MachineID, c.SessionID}] = c
		if cm := canon(c.MachineID); cm != c.MachineID {
			if _, exists := byKey[[2]string{cm, c.SessionID}]; !exists {
				byKey[[2]string{cm, c.SessionID}] = c
			}
		}
	}

	out := make([]assistantwire.SessionRef, 0, len(base))
	seen := make(map[[2]string]bool, len(base))
	add := func(machine, session string) {
		if machine == "" || session == "" {
			return
		}
		key := [2]string{machine, session}
		if seen[key] {
			return
		}
		seen[key] = true
		var ref assistantwire.SessionRef
		ref.MachineID = machine
		ref.SessionID = session
		out = append(out, ref)
	}

	for _, ref := range base {
		c := byKey[[2]string{ref.MachineID, ref.SessionID}]
		if c == nil {
			if cm := canon(ref.MachineID); cm != ref.MachineID {
				c = byKey[[2]string{cm, ref.SessionID}]
			}
		}
		if c == nil {
			add(ref.MachineID, ref.SessionID)
			continue
		}
		if c.Deleted {
			continue
		}
		if active, ok := c.Active(); ok && active.MachineID != "" && active.SessionID != "" {
			add(canon(active.MachineID), active.SessionID)
			continue
		}
		add(ref.MachineID, ref.SessionID)
	}

	var extra []*db.LogicalConversation
	for i := range logical {
		c := &logical[i]
		if c.Deleted || c.SessionID == "" {
			continue
		}
		if isArchived != nil && isArchived(c.SessionID) {
			continue
		}
		active, ok := c.Active()
		if !ok || active.MachineID == "" || active.SessionID == "" {
			continue
		}
		if seen[[2]string{canon(active.MachineID), active.SessionID}] {
			continue
		}
		extra = append(extra, c)
	}
	slices.SortFunc(extra, func(a, b *db.LogicalConversation) int {
		return cmp.Or(
			b.UpdatedAt.Compare(a.UpdatedAt),
			cmp.Compare(a.MachineID, b.MachineID),
			cmp.Compare(a.SessionID, b.SessionID),
		)
	})
	added := 0
	for _, c := range extra {
		if added >= MaxExtraLogicalKeep {
			break
		}
		active, ok := c.Active()
		if !ok {
			continue
		}
		machine := canon(active.MachineID)
		if seen[[2]string{machine, active.SessionID}] {
			continue
		}
		add(machine, active.SessionID)
		added++
	}
	return out
}
