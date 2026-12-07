package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ToolName is the settings tool's identity in discovery and execution.
const ToolName = "persona_settings"

// DescribeFilteredTool adds list filters to the settings tool when Settings v2 is enabled.
func DescribeFilteredTool(tools []proto.Tool, lang string) {
	for i := range tools {
		if tools[i].Name == ToolName {
			d := prompts.SettingsV2Tool(lang)
			tools[i].Description, tools[i].InputSchema = d.Description, d.InputSchema
			return
		}
	}
}

// Tool lists the owner catalogs or gives an action to its owner. The manager applies its own actions, including
// exact-grant handling, before the remaining actions are handed to the hub's original tool route.
func Tool(ctx context.Context, h toolHost, call assistantwire.ToolCall, action string, runManaged func() (proto.ToolResult, bool)) proto.ToolResult {
	if result, handled := devicePrefsTool(ctx, h, call, action); handled {
		return result
	}
	if action != "" && action != "list" {
		if result, handled := runManaged(); handled {
			return result
		}
		return h.RunHubSetting(ctx, call)
	}
	if h.SettingsV2Enabled(ctx) {
		var filter assistantwire.SettingsFilter
		if err := json.Unmarshal(call.Arguments, &filter); err != nil {
			return proto.TextResult(fmt.Sprintf("invalid arguments: %v", err), true)
		}
		return listFilteredSettings(ctx, h, filter)
	}
	text, err := listSettings(ctx, h)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

// listSettings is action list: the assistant's settings and the hub's, by key.
func listSettings(ctx context.Context, h toolHost) (string, error) {
	own := slices.Collect(h.ManagerSettings(ctx))
	var res assistantwire.SettingsCatalog
	if err := h.AppCall(ctx, assistantwire.AppSettings, assistantwire.SettingsList, buswire.None{}, &res); err != nil {
		return "", err
	}
	// The manager supplies its module keys when loaded and hides them when
	// disabled, even if the hub returns an older copy of the catalog.
	all := slices.DeleteFunc(res.Settings, func(st assistantwire.Setting) bool { return h.SkipLegacySetting(st.Key) })
	all = append(all, own...)
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	var b strings.Builder
	b.WriteString("Settings you can read and (with the user's approval on the phone) change:\n")
	for _, st := range all {
		fmt.Fprintf(&b, "- %s (%s): %s. Actions: %s.", st.Key, st.Title, st.About, strings.Join(st.Actions, ", "))
		if st.Value != "" {
			fmt.Fprintf(&b, " Value: %s.", st.Value)
		}
		b.WriteByte('\n')
	}
	b.WriteString("Routines and follow-ups have their own tools (schedule_routine, schedule_followup); knowledge base tags are kb_update. " +
		"Not changeable here: tokens, pairing, devices, the machines the hub reaches, permission modes.")
	return b.String(), nil
}
