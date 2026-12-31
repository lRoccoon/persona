package permconfirm

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartReadonlyMode is the assistant.readonly_mode a task's own start follows. A plain task starts in the mode its card
// named, and so does the first stage of a pipeline that is read-only as a whole. No other read-only stage does (#46122).
func StartReadonlyMode(setting string, stage, approved bool, card *assistantwire.TaskPermissionPreview) string {
	if !stage || card != nil && card.Effective == proto.ModePlan {
		return setting
	}
	return FollowupReadonlyMode(setting, func() bool { return approved })
}

// FollowupReadonlyMode is the one for an Agent that goes on with read-only work: a replacement, a resumed session or a
// later pipeline stage. It is setting, unless the owner approved the work. On instructions alone Claude Code runs in
// full access, and Codex in its default mode, which would take the Agent past what the owner's card named.
func FollowupReadonlyMode(setting string, approved func() bool) string {
	if setting != permissions.ReadonlySandbox && approved() {
		return permissions.ReadonlySandbox
	}
	return setting
}

// InheritsPredecessorMode reports whether task_plan gives a task that goes on from an Agent on another launcher, model or
// computer that Agent's mode, source. A plan predecessor is always the read-only ceiling, even in prompt mode, where a
// read-only task that asked for a mode already has default instead. A bypass predecessor keeps bypass only when no
// explicit mode was requested and the target runs allow-all; every other read-only source stays narrowed.
func InheritsPredecessorMode(source, asked, requested string, readonly, allowAll bool) bool {
	if !readonly {
		return asked == ""
	}
	return source == proto.ModePlan || requested == "" && source == proto.ModeBypass && allowAll
}

// ReadonlyCeiling holds a read-only task to the same ceiling when only its start learns of the other launcher or role. It
// returns the mode the task starts in and whether the task is bound to it. Without the ceiling the task has the wider
// mode that instructions alone give a start of its own, which ContinuationPermissionAllowed refuses as an escalation. A
// mode the task is already bound to stays, for that check to judge.
func ReadonlyCeiling(predecessor, mode string, bound bool) (string, bool) {
	if bound || predecessor != proto.ModePlan || mode == proto.ModePlan {
		return mode, bound
	}
	return proto.ModePlan, true
}

// SameRoleLauncher is the launcher to compare with the predecessor's while the launcher of a read-only task that names only
// a role is not resolved yet: the predecessor's own if it has that role, so that the default launcher, which the role need
// not use, is not taken for a switch. The handoff compares again with what the role resolves to. It is empty for any other
// task.
func SameRoleLauncher(readonly bool, role, predecessorRole, predecessorLauncher string) string {
	if readonly && role != "" && role == predecessorRole {
		return predecessorLauncher
	}
	return ""
}

// PlacedContinuationMode is the mode for a task that takes over from an Agent in the mode predecessor, once the task has a
// computer and the launcher there has settled mode for it. Work that may write and asked for a mode by name has that one,
// for ContinuationPermissionAllowed to judge. Anything else goes on in no wider a mode than its predecessor's, and
// read-only work it narrows in none but plan or default. mode is empty for a launcher that takes none.
func PlacedContinuationMode(predecessor, mode string, asked *string, readonly bool) string {
	if mode != "" && !readonly && dispatchcap.ExplicitCallerPermission(asked) {
		return strings.TrimSpace(*asked)
	}
	predecessor = cmp.Or(predecessor, proto.ModeDefault)
	switch {
	case mode == "" || taskapp.PermissionRank(mode, readonly) <= taskapp.PermissionRank(predecessor, readonly):
		return mode
	case readonly && predecessor != proto.ModePlan:
		return proto.ModeDefault
	}
	return predecessor
}
