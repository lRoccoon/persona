package toolscope

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestReactionCallerAllowlist(t *testing.T) {
	for _, tc := range []struct {
		scene   toolfold.Scene
		role    assistantwire.ToolVisibilityRole
		allowed bool
	}{
		{toolfold.SceneMain, assistantwire.ToolRoleMain, true},
		{toolfold.SceneLeader, assistantwire.ToolRoleLeader, true},
		{toolfold.SceneOrdinary, assistantwire.ToolRoleOrdinary, true},
		{toolfold.SceneSpace, assistantwire.ToolRoleOrdinary, true},
		{toolfold.SceneGuest, assistantwire.ToolRoleOrdinary, false},
		{toolfold.SceneAgent, assistantwire.ToolRoleOrdinary, false},
		{toolfold.SceneAgentLeader, assistantwire.ToolRoleLeader, false},
		{toolfold.SceneBackground, assistantwire.ToolRoleBackground, false},
		{toolfold.SceneAside, assistantwire.ToolRoleMain, false},
		{toolfold.SceneOrdinary, assistantwire.ToolRoleRouter, false},
		{toolfold.SceneSpace, "", false},
		{toolfold.Scene{}, assistantwire.ToolRoleMain, false},
	} {
		for _, pair := range [][2]string{{"host", "chat"}, {"", "chat"}, {"host", ""}} {
			if _, ok := BindReaction(t.Context(), pair[0], pair[1], tc.scene, tc.role); ok != (tc.allowed && pair[0] != "" && pair[1] != "") {
				t.Errorf("scene %q role %q caller %v allowed = %t", tc.scene, tc.role, pair, ok)
			}
		}
	}
}
