package mcpdiscoverytest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// DiscoverChat uses the node's query for an assistant conversation. A side
// chat carries tool_set "aside" even before the hub learns its origin.
func DiscoverChat(t *testing.T, request func(context.Context, string, string, json.RawMessage) (any, bool, error), machine, session string, side bool) assistantwire.MCPToolsReply {
	t.Helper()
	query := map[string]any{"assistant": true, "session_id": session}
	if side {
		query["tool_set"] = "aside"
	}
	b, err := json.Marshal(query)
	if err != nil {
		t.Fatal(err)
	}
	return Request(t, t.Context(), request, machine, string(b))
}

// AdvertisedTools is what personad mcp puts in tools/list from a reply (mcpserver toolSnapshot): with folding the
// eager core, otherwise every tool, each with the marks the node reads (defer_loading, pinned, work guide).
func AdvertisedTools(t *testing.T, reply assistantwire.MCPToolsReply) []byte {
	t.Helper()
	tools := reply.Tools
	if reply.Folding {
		tools = slices.DeleteFunc(slices.Clone(tools), func(tool proto.Tool) bool { return tool.DeferLoading })
	}
	b, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func EagerNames(reply assistantwire.MCPToolsReply) []string {
	var out []string
	for _, tool := range reply.Tools {
		if !reply.Folding || !tool.DeferLoading {
			out = append(out, tool.Name)
		}
	}
	return out
}
