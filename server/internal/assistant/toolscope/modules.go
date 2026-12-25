package toolscope

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/wireids"
)

type reactionGrant struct{}

// ReactionAllowed reports whether an assistant conversation with the given
// folding scene and visibility role may use message reactions.
func ReactionAllowed(scene toolfold.Scene, role assistantwire.ToolVisibilityRole) bool {
	switch role {
	case assistantwire.ToolRoleMain, assistantwire.ToolRoleLeader, assistantwire.ToolRoleOrdinary:
		switch scene {
		case toolfold.SceneMain, toolfold.SceneLeader, toolfold.SceneOrdinary, toolfold.SceneSpace:
			return true
		}
	}
	return false
}

// BindReaction is checked before a side chat can acquire its parent's identity.
// The scene alone is insufficient: unknown and router roles can look ordinary.
func BindReaction(ctx context.Context, machine, session string, scene toolfold.Scene, role assistantwire.ToolVisibilityRole) (context.Context, bool) {
	if machine == "" || session == "" || !ReactionAllowed(scene, role) {
		return ctx, false
	}
	bound := platform.WithToolCaller(ctx, machine, session)
	return context.WithValue(bound, reactionGrant{}, true), true
}

// ReactionEligibility evaluates whether an assistant conversation may use
// message reactions across HTTP routes, carry/wake delivery, and MCP tool calls.
type ReactionEligibility = reactionEligibility

type reactionEligibility struct {
	Visitor        func(context.Context, string, string) string
	Aside          func(context.Context, string, string, string) (string, bool, error)
	InboxModel     func(context.Context, string, string, string) bool
	Guest          func(context.Context, string, string) ([]string, bool, error)
	IsRoom         func(string) bool
	Session        func(context.Context, string, string) (proto.Session, bool)
	MeetingRoomCwd func(string) bool
	VisibilityRole func(context.Context, string, string) (assistantwire.ToolVisibilityRole, bool)
	FoldingScene   func(context.Context, string, string, bool, bool, []proto.Tool) toolfold.Scene
}

func (e reactionEligibility) Allowed(ctx context.Context, machine, session, origin string) (toolfold.Scene, assistantwire.ToolVisibilityRole, bool) {
	if machine == "" || session == "" || origin == "aside" || origin == "inbox" || origin == "meeting" {
		return toolfold.Scene{}, "", false
	}
	if extwire.IsWebBundleReviewSession(session) || e.Visitor(ctx, machine, session) != "" {
		return toolfold.Scene{}, "", false
	}
	if _, aside, err := e.Aside(ctx, machine, session, origin); err != nil || aside {
		return toolfold.Scene{}, "", false
	}
	if e.InboxModel(ctx, machine, session, origin) {
		return toolfold.Scene{}, "", false
	}
	if _, guest, err := e.Guest(ctx, machine, session); err != nil || guest || e.IsRoom(session) {
		return toolfold.Scene{}, "", false
	}
	if row, ok := e.Session(ctx, machine, session); ok {
		if row.Origin == "meeting" || row.Origin == "aside" || row.Origin == "inbox" || e.MeetingRoomCwd(row.Cwd) {
			return toolfold.Scene{}, "", false
		}
	}
	role, known := e.VisibilityRole(ctx, machine, session)
	if !known {
		return toolfold.Scene{}, "", false
	}
	scene := e.FoldingScene(ctx, machine, session, true, false, nil)
	if !ReactionAllowed(scene, role) {
		return toolfold.Scene{}, "", false
	}
	return scene, role, true
}

func (e reactionEligibility) BindTool(ctx context.Context, machine, session, origin string, assistant, fromAside bool) (context.Context, bool) {
	if !assistant || fromAside {
		return ctx, false
	}
	scene, role, ok := e.Allowed(ctx, machine, session, origin)
	if !ok {
		return ctx, false
	}
	return BindReaction(ctx, machine, session, scene, role)
}

// ModuleTools returns the loaded modules' definitions. Unavailable tools are absent.
func ModuleTools(ctx context.Context, k *kernel.Kernel, legacy bool) []proto.Tool {
	var out []proto.Tool
	for _, tool := range k.MCPTools() {
		if !healthhost.LegacyToolAvailable(tool.Name, legacy) || tool.Available != nil && !tool.Available(ctx) {
			continue
		}
		out = append(out, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: json.RawMessage(tool.InputSchema)})
	}
	return out
}

type reactionWriter func(context.Context, string, string, json.RawMessage) (any, error)

// RunModuleTool binds a write capability only to the original, authorized
// logical conversation. Module code cannot retarget the write or edit its body.
func RunModuleTool(ctx context.Context, k *kernel.Kernel, publishing *webpublishadapt.Port, legacy bool, machine, self, name string, args json.RawMessage, react reactionWriter) (string, error, bool) {
	if webpublishadapt.IsTool(name) {
		if _, ok := publishing.Tool(ctx, name); !ok {
			return "", nil, false
		}
		tooltelemetry.RecognizeTool(ctx, name)
		out, err := publishing.Call(ctx, machine, self, name, args)
		return out, err, true
	}
	tool, ok := k.MCPTool(name)
	if !healthhost.LegacyToolAvailable(name, legacy) || !ok || (tool.Available != nil && !tool.Available(ctx)) {
		return "", nil, false
	}
	tooltelemetry.RecognizeTool(ctx, name)
	call := modapi.ToolCall{Machine: wireids.MachineID(machine), Session: wireids.SessionID(self), Args: modapi.ToolArgs(args)}
	if name == modapi.MessageReactTool {
		mid, sid := platform.ToolCallerFromContext(ctx)
		if ctx.Value(reactionGrant{}) != true || mid != machine || sid != self {
			return "", errors.New("message reaction requires the calling conversation"), true
		}
		body := append(json.RawMessage(nil), args...)
		call.React = func() (modapi.ToolResult, error) {
			result, err := react(ctx, mid, sid, body)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			raw, err := json.Marshal(result)
			return modapi.ToolText(string(raw)), err
		}
	}
	res, err := tool.Run(ctx, call)
	return res.Text, err, true
}
