package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestCodePrimaryDirectory(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")
	t.Setenv(compat.FoldAliasEnv, "")
	original := dialNode
	t.Cleanup(func() { dialNode = original })
	// Use the actual prompt descriptions and schemas to exercise the loading
	// policy across the full built-in definition inventory.
	var catalog []proto.Tool
	for _, name := range prompts.ToolNames() {
		if foldMetaNames[name] || codemode.IsMetaTool(name) {
			continue
		}
		d := prompts.Tool(name)
		catalog = append(catalog, proto.Tool{Name: name, Description: d.Description, InputSchema: d.InputSchema, Access: proto.ToolAccessRead})
	}
	reply := assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: catalog, CodeMode: true}}
	dialNode = func(context.Context, any) ([]byte, error) { return json.Marshal(reply) }
	load := func(t *testing.T) toolSnapshot {
		t.Helper()
		snap, err := fetchToolDirectory(t.Context(), toolSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	var full toolSnapshot
	for _, level := range []codemode.Level{codemode.LevelOff, codemode.LevelRead, codemode.LevelWrite} {
		reply.CodeMode, reply.CodeModeLevel = level.AllowsRead(), level
		snap := load(t)
		want := len(catalog)
		if level.AllowsRead() {
			want++
		}
		if len(snap.Tools) != want || snap.Fold != nil || snap.CodeModeLevel != level {
			t.Fatalf("%s changed normal directory: %d tools, want %d", level, len(snap.Tools), want)
		}
		if level == codemode.LevelRead {
			full = snap
		}
	}
	reply.CodeMode, reply.CodeModeLevel = true, codemode.LevelPrimary
	for _, tc := range []struct {
		name                    string
		folding, compact, alias bool
	}{
		{name: "load all"}, {name: "folded", folding: true}, {name: "compact", folding: true, compact: true}, {name: "alias", alias: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply.Folding, reply.SOTASurface, reply.SOTAScene = tc.folding, tc.compact, "main"
			if tc.alias {
				t.Setenv(compat.FoldAliasEnv, "1")
			}
			snap := load(t)
			if snap.Fold == nil || snap.SOTA != nil || snap.CodeModeLevel != codemode.LevelPrimary || len(snap.CodeCatalog) != len(catalog) || !hasAdvertisedTool(snap.Tools, codeExecTool) || !hasAdvertisedTool(snap.Tools, foldSearchTool) {
				t.Fatalf("primary lost its complete directory: %d/%d, fold=%v", len(snap.CodeCatalog), len(catalog), snap.Fold != nil)
			}
			for _, name := range []string{"kb_search", "kb_get"} {
				if !tc.alias && !hasAdvertisedTool(snap.Tools, name) {
					t.Fatalf("authorized %s was folded", name)
				}
			}
			for _, tool := range catalog {
				direct := !tc.alias && toolfold.CodePrimaryDirect(tool.Name)
				if got := hasAdvertisedTool(snap.Tools, tool.Name); got != direct {
					t.Fatalf("%s advertised=%v, want %v", tool.Name, got, direct)
				}
				if !direct {
					if _, ok := snap.Fold.byName[tool.Name]; !ok {
						t.Fatalf("%s missing from search index", tool.Name)
					}
				}
			}
			before, _ := json.Marshal(full.Tools)
			after, _ := json.Marshal(snap.Tools)
			if len(after)*2 >= len(before) {
				t.Fatalf("primary did not substantially reduce declarations: %d -> %d bytes", len(before), len(after))
			}
			t.Logf("tool declarations: %d -> %d tools, %d -> %d bytes", len(full.Tools), len(snap.Tools), len(before), len(after))
		})
	}
	t.Run("no knowledge access", func(t *testing.T) {
		reply.Tools = slices.DeleteFunc(slices.Clone(catalog), func(tool proto.Tool) bool {
			return tool.Name == "kb_search" || tool.Name == "kb_get"
		})
		snap := load(t)
		if snap.Fold == nil || snap.CodeModeLevel != codemode.LevelPrimary {
			t.Fatal("expected primary directory")
		}
		for _, name := range []string{"kb_search", "kb_get"} {
			inCode := slices.ContainsFunc(snap.CodeCatalog, func(tool codemode.ToolSpec) bool { return tool.Name() == name })
			if _, folded := snap.Fold.byName[name]; folded || inCode || hasAdvertisedTool(snap.Tools, name) {
				t.Fatalf("unauthorized %s was added to the session", name)
			}
		}
	})
}

func TestWorkerCodeExecReadOnly(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")
	t.Setenv("PERSONA_SESSION_ID", "worker")
	t.Setenv(compat.FoldAliasEnv, "")
	original := dialNode
	t.Cleanup(func() { dialNode = original })
	tools := []proto.Tool{{Name: "kb_search", Access: proto.ToolAccessRead}, {Name: "todo_list", Access: proto.ToolAccessRead},
		{Name: "a2a_get", Access: proto.ToolAccessRead}, {Name: "mail_send", Access: proto.ToolAccessWrite}, {Name: "owner_action_prepare", Access: proto.ToolAccessWrite}}
	reply := assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: tools, CodeMode: true, CodeModeLevel: codemode.LevelRead}, Session: "worker"}
	var called []string
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		m := req.(map[string]any)
		if m["kind"] == "mcp.tools" {
			return json.Marshal(reply)
		}
		if m["assistant"] != false || m["session_id"] != "worker" || m["mcp_conversation_id"] != "worker-outer" {
			t.Fatalf("worker identity changed: %+v", m)
		}
		called = append(called, m["name"].(string))
		return json.Marshal(proto.TextResult(`{"ok":true}`, false))
	}
	for _, tc := range []struct {
		name  string
		level codemode.Level
		count int
		want  bool
	}{
		{"read", codemode.LevelRead, len(tools), true}, {"two", codemode.LevelRead, 2, false},
		{"legacy bool", "", len(tools), false}, {"write projection", codemode.LevelWrite, len(tools), false}, {"primary projection", codemode.LevelPrimary, len(tools), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply.CodeModeLevel, reply.Tools = tc.level, tools[:tc.count]
			snap, err := fetchToolDirectory(t.Context(), toolSnapshot{})
			if err != nil || snap.CodeMode != tc.want || hasAdvertisedTool(snap.Tools, codeExecTool) != tc.want {
				t.Fatalf("worker advertisement: %v, %v", snap.CodeMode, err)
			}
			if tc.want && (snap.CodeModeLevel != codemode.LevelRead || len(snap.CodeCatalog) != 3) {
				t.Fatalf("worker catalog is not read-only: %+v", snap.CodeCatalog)
			}
		})
	}
	reply.CodeModeLevel, reply.Tools = codemode.LevelRead, tools
	t.Setenv("PERSONA_MCP_EXCLUDE_A2A", "1")
	if snap, err := fetchToolDirectory(t.Context(), toolSnapshot{}); err != nil || snap.CodeMode {
		t.Fatalf("local exclusion still allowed a two-read worker: %v", err)
	}
	t.Setenv("PERSONA_MCP_EXCLUDE_A2A", "")
	args, _ := json.Marshal(map[string]string{"code": `
		const read = await tools.call("kb_search", {});
		for (const name of ["mail_send", "owner_action_prepare", "code_exec", "ungranted_read"]) {
		  try { await tools.call(name, {}); } catch (e) {}
		  try { await tools.requestWrite(name, {}, "test"); } catch (e) {}
		}
		return read;`})
	result, err := handleCodeExecCall(t.Context(), args, "worker-outer")
	if err != nil || result["isError"] != false || !slices.Equal(called, []string{"kb_search"}) {
		t.Fatalf("worker script: calls=%v result=%v error=%v", called, result, err)
	}
}
