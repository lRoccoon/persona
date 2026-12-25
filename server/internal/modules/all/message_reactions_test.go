//go:build !persona_without_message_reactions && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestReactionModuleScopedDispatch(t *testing.T) {
	ctx := t.Context()
	mods := []modapi.Module{messageReactions{}}
	k := kernel.New(mods, nil, t.Logf)
	tools := toolscope.ModuleTools(ctx, k, false)
	if len(tools) != 1 || tools[0].Name != modapi.MessageReactTool {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	if slices.Contains(toolfold.LegacyCoreTools, tools[0].Name) || slices.Contains(toolfold.LegacyLeaderCoreTools, tools[0].Name) {
		t.Fatal("reaction tool must stay out of the fixed prefix")
	}
	raw := json.RawMessage(`{"op_id":"retry","expected_item_revision":7}`)
	writes := 0
	write := func(_ context.Context, mid, sid string, body json.RawMessage) (any, error) {
		writes++
		if mid != "host" || sid != "chat" || string(body) != string(raw) {
			t.Fatalf("unexpected caller or arguments: %q %q %s", mid, sid, body)
		}
		return struct{ Revision int }{8}, nil
	}
	run := func(ctx context.Context, machine, session string) error {
		out, err, handled := toolscope.RunModuleTool(ctx, k, nil, false, machine, session, modapi.MessageReactTool, raw, write)
		if !handled || err == nil && out != `{"Revision":8}` {
			t.Fatalf("dispatch returned %q, %v, %v", out, err, handled)
		}
		return err
	}
	bound, ok := toolscope.BindReaction(ctx, "host", "chat", toolfold.SceneMain, assistantwire.ToolRoleMain)
	if !ok || run(ctx, "host", "chat") == nil || run(bound, "other", "chat") == nil || run(bound, "host", "other") == nil || writes != 0 {
		t.Fatal("unverified or cross-session reaction allowed")
	}
	if err := run(bound, "host", "chat"); err != nil || writes != 1 {
		t.Fatalf("expected one write, got %d: %v", writes, err)
	}
	k = kernel.New(mods, func(id string) bool { return id == "message-reactions" }, t.Logf)
	if _, _, handled := toolscope.RunModuleTool(bound, k, nil, false, "host", "chat", modapi.MessageReactTool, raw, write); handled || writes != 1 || len(toolscope.ModuleTools(ctx, k, false)) != 0 {
		t.Fatal("disabled module was discoverable or accepted a write")
	}
}
