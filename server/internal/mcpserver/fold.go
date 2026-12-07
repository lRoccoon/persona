package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

// ST2 protocol-layer MCP tool folding (#23568). When the manager's ST1 decision replies with folding:true,
// listToolsOnce advertises only the scene's non-deferred core tools (sorted by name, with the existing
// alwaysLoad hint) plus the two fixed meta-tools below. Every other permitted tool stays in an in-process search
// snapshot with its exact Portable schema; persona_tools_search reads that snapshot locally and persona_tool_call
// unpacks a validated inner call back into the original mcp.call chain, so every gate, approval, op_id and rewrite
// keeps working under the original tool name.

const (
	// foldSearchTool is the discovery meta-tool (prompt: prompts/mcp/fold/persona_tools_search.md).
	foldSearchTool = "persona_tools_search"
	// foldCallTool is the dispatch meta-tool (prompt: prompts/mcp/fold/persona_tool_call.md).
	foldCallTool = "persona_tool_call"
	// legacyAgyCallName is the Antigravity proxy's historical dispatch name, accepted as an input alias.
	legacyAgyCallName = "persona_call"
)

// foldAliasMode reports whether this process is the legacy alias MCP registration
// (the node injects compat.FoldAliasEnv=1 only on the alias entry, ST3c #23568).
// In alias mode tools/list advertises exactly the two meta-tools and every
// permitted tool is kept in the local fold snapshot, so the old namespace never
// duplicates the full catalog while search/call by original name still work.
func foldAliasMode() bool { return os.Getenv(compat.FoldAliasEnv) == "1" }

// foldMetaNames are the discovery/dispatch names that must never be reached through persona_tool_call (recursion
// guard) and are never part of the folded search set.
var foldMetaNames = map[string]bool{
	foldSearchTool:    true,
	foldCallTool:      true,
	workSearchName:    true,
	legacyAgyCallName: true,
}

// foldGroupVocabulary is the stable group vocabulary advertised in
// prompts/mcp/fold/persona_tools_search.md. foldGroup maps every folded tool name into one of these keys; the
// empty-query index renders exactly them, so the meta-tool description never names a concrete (and possibly
// extension-provided) tool.
var foldGroupVocabulary = []string{
	"agents", "tasks", "todo", "knowledge", "conversations", "schedule", "inbox", "mail", "lark", "github",
	"imessage", "files", "repositories", "resources", "a2a", "spaces", "phone", "health", "computer", "machines",
	"meeting", "subscriptions", "voice", "places", "decisions", "settings", "workspace", "dispatch", "orca",
	"assistant", "other",
}

// foldGroup assigns a deterministic navigation group to a folded tool name. It is a pure name classification for
// browsing only (never a sensitivity or permission decision); unknown and extension tools land in "other" or a
// stable prefix group.
func foldGroup(name string) string {
	switch {
	case strings.HasPrefix(name, "phone_") || strings.HasPrefix(name, "iphone_"):
		return "phone"
	case strings.HasPrefix(name, "mail_"):
		return "mail"
	case strings.HasPrefix(name, "larkcli_") || strings.HasPrefix(name, "lark"):
		return "lark"
	case strings.HasPrefix(name, "github_"):
		return "github"
	case strings.HasPrefix(name, "imessage_"):
		return "imessage"
	case strings.HasPrefix(name, "kb_"):
		return "knowledge"
	case strings.HasPrefix(name, "personal_todo_") || strings.HasPrefix(name, "todo_") || name == "concern_report":
		return "todo"
	case strings.HasPrefix(name, "task_"):
		return "tasks"
	case strings.HasPrefix(name, "workspace_"):
		return "workspace"
	case strings.HasPrefix(name, "conversation"):
		return "conversations"
	case strings.HasPrefix(name, "schedule_") || strings.HasSuffix(name, "_followup") ||
		name == "list_followups" || name == "cancel_followup":
		return "schedule"
	case strings.HasPrefix(name, "a2a_"):
		return "a2a"
	case strings.HasPrefix(name, "resource_"):
		return "resources"
	case strings.HasPrefix(name, "repository") || strings.HasPrefix(name, "todo_repository"):
		return "repositories"
	case strings.HasPrefix(name, "agent"):
		return "agents"
	case strings.HasPrefix(name, "dispatch_"):
		return "dispatch"
	case strings.HasPrefix(name, "meeting_"):
		return "meeting"
	case strings.HasPrefix(name, "subscription_") || name == "connector_inbox_things":
		return "subscriptions"
	case strings.HasPrefix(name, "inbox_") || name == "message_send":
		return "inbox"
	case strings.HasPrefix(name, "health_"):
		return "health"
	case strings.HasPrefix(name, "cloud_") || strings.HasPrefix(name, "machine"):
		return "machines"
	case strings.HasPrefix(name, "computer_") || strings.HasPrefix(name, "browser_") || name == "home_terminal_read":
		return "computer"
	case strings.HasPrefix(name, "space_"):
		return "spaces"
	case strings.HasPrefix(name, "orca_"):
		return "orca"
	case name == "list_places" || name == "save_place":
		return "places"
	case name == "decision_record" || name == "decisions_query" || name == "rulebook_read":
		return "decisions"
	case strings.HasPrefix(name, "secret_") || strings.HasPrefix(name, "model_") ||
		name == "persona_settings" || name == "launcher_import" || name == "skill_import" || name == "page" ||
		name == "owner_action_prepare" || name == "owner_messages" || name == "view_show" || name == "view_update" ||
		name == "view_get" || name == "urgent_call":
		return "settings"
	case name == "file_transfer" || name == "web_publish":
		return "files"
	case name == "report_to_supervisor" || name == "supervision_finish" || name == "interaction_answer" ||
		name == "ask_user" || name == "ask_user_withdraw" || name == "notify_user" || name == "ask_escalate" ||
		name == "bot_group_reply" || name == "expand_event":
		return "assistant"
	case name == "search_knowledge" || name == "list_agents" || name == "send_to_agent" ||
		name == "ask_persona" || name == "delegate_task":
		return "voice"
	default:
		return "other"
	}
}

// foldState is the per-list in-process search snapshot. It is rebuilt on every successful tools/list and never sent
// to a client; the advertised tool slice in toolSnapshot stays the small core+meta list.
type foldState struct {
	entries []toolfold.Entry
	byName  map[string]toolfold.Entry
	// core names are the non-deferred tools advertised directly in this snapshot; a meta call naming one is refused
	// so clients keep calling core tools by their own names (the client-side per-name rule is not bypassed).
	core map[string]bool
}

func newFoldState(entries []toolfold.Entry, core map[string]bool) *foldState {
	byName := make(map[string]toolfold.Entry, len(entries))
	for _, e := range entries {
		if _, exists := byName[e.Name()]; !exists {
			byName[e.Name()] = e // first occurrence wins; the reply is already visibility-filtered
		}
	}
	return &foldState{entries: entries, byName: byName, core: core}
}

// foldMetaTool builds one advertised meta-tool definition from its prompt file (the single source of the
// description and JSON schema), applying the same Portable cleaning and alwaysLoad hint as the relayed tools.
func foldMetaTool(name string) map[string]any {
	t := prompts.Tool(name)
	tool := map[string]any{
		"name":        t.Name,
		"description": t.Description,
		"inputSchema": toolschema.Portable(t.InputSchema),
	}
	if isAssistant() {
		tool["_meta"] = map[string]any{"anthropic/alwaysLoad": true}
	}
	return tool
}

// foldUsageInstruction is appended to initialize.instructions only when the live list reply engages folding.
const foldUsageInstruction = " This server advertises a small fixed core set plus two meta-tools: persona_tools_search and persona_tool_call. " +
	"To use any other Persona tool, call persona_tools_search with a query or exact names to obtain its full input schema, " +
	"then call persona_tool_call with the original tool name and arguments. Call the advertised core tools directly by name."

// foldInitProbeTimeout bounds the one discovery round trip initialize uses to learn whether folding is active. A
// slow or unreachable node must never delay initialize beyond it; the server then answers with the base instructions.
const foldInitProbeTimeout = 3 * time.Second

// foldInstructions returns the base initialize instructions, appending the folding usage sentence when a fresh
// list reply carries folding:true. The probe is a single listToolsOnce (no retry loop, no watcher).
func foldInstructions(ctx context.Context, base string) string {
	probeCtx, cancel := context.WithTimeout(ctx, foldInitProbeTimeout)
	defer cancel()
	snap, err := listToolsOnce(probeCtx, toolSnapshot{})
	if err != nil || snap.Fold == nil {
		return base
	}
	return base + foldUsageInstruction
}

// foldSnapshot fetches a current list snapshot for a meta-tool call. Meta calls validate against the live permitted
// set, exactly as the legacy work-search path does; the 15 s bound matches the tools/list handler.
func foldSnapshot(ctx context.Context) (toolSnapshot, error) {
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return listTools(callCtx)
}

// foldRoute is the outcome of trying the ST2 meta-tool dispatch in tools/call.
type foldRoute struct {
	matched bool           // the request name is a fold meta-tool or accepted alias
	answer  map[string]any // a complete tool result (search output or a refusal)
	rpcErr  *rpcError      // a JSON-RPC invalid-params error (-32602)
	inner   string         // validated original tool name to continue the ordinary mcp.call chain
	args    json.RawMessage
	schema  []byte
	via     bool // mark the outgoing mcp.call envelope with via:"fold"
}

// routeFoldCall handles persona_tools_search / persona_tool_call and the work_tools_search / persona_call input
// aliases. A non-matching name returns matched:false so the ordinary chain (including the legacy work search) runs.
func routeFoldCall(ctx context.Context, name string, rawArgs json.RawMessage) foldRoute {
	switch name {
	case foldSearchTool:
		return foldSearchRoute(ctx, rawArgs, false)
	case workSearchName:
		// The legacy work_tools_search keeps its name-only behavior when the upstream did not fold; only in fold
		// mode is it routed to the schema-returning search.
		return foldSearchRoute(ctx, rawArgs, true)
	case foldCallTool, legacyAgyCallName:
		return foldCallRoute(ctx, name, rawArgs)
	default:
		return foldRoute{}
	}
}

func foldSearchRoute(ctx context.Context, rawArgs json.RawMessage, alias bool) foldRoute {
	snap, err := foldSnapshot(ctx)
	st := (*foldState)(nil)
	if err == nil {
		st = snap.Fold
	}
	if st == nil {
		if alias {
			return foldRoute{} // folding inactive: let searchWorkTools handle work_tools_search as before
		}
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			foldSearchTool+" is unavailable because tool folding is not active for this session.", true))}
	}
	var in struct {
		Query string   `json:"query"`
		Names []string `json:"names"`
		Limit int      `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &in); err != nil {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: "persona_tools_search: invalid arguments: " + err.Error()}}
	}
	return foldRoute{matched: true, answer: renderFoldSearch(st, in.Query, in.Names, in.Limit)}
}

func foldCallRoute(ctx context.Context, metaName string, rawArgs json.RawMessage) foldRoute {
	// Syntactic validation first, before any node round trip: the meta envelope is {name, arguments}.
	var env struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawArgs, &env); err != nil {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: "persona_tool_call: invalid arguments: " + err.Error()}}
	}
	inner := strings.TrimSpace(env.Name)
	if inner == "" && metaName != legacyAgyCallName {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: "persona_tool_call: name is required"}}
	}
	innerArgs := bytes.TrimSpace(env.Arguments)
	if len(innerArgs) == 0 || bytes.Equal(innerArgs, []byte("null")) {
		innerArgs = json.RawMessage(`{}`) // absent/null arguments mean an empty object, as checkCallParams does
	} else if innerArgs[0] != '{' {
		return foldRoute{matched: true, rpcErr: &rpcError{Code: -32602, Message: "persona_tool_call: arguments must be a JSON object"}}
	}
	snap, err := foldSnapshot(ctx)
	st := (*foldState)(nil)
	if err == nil {
		st = snap.Fold
	}
	if st == nil {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			"Tool folding is not active for this session, so "+metaName+" cannot dispatch a folded tool; call the original tool by name.", true))}
	}
	if inner == "" {
		return foldRoute{matched: true, answer: renderFoldSearch(st, "", nil, 0)}
	}
	// ④ No meta-tool recursion.
	if foldMetaNames[inner] {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			inner+" is a discovery or dispatch meta-tool and cannot be invoked through persona_tool_call; call it directly.", true))}
	}
	// ⑤ Direct core tools must be called by their own names (preserves the client's per-name rules and cards).
	if st.core[inner] {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			inner+" is a core tool advertised directly in tools/list; call "+inner+" directly instead of through persona_tool_call.", true))}
	}
	// ③ The inner name must be in this session's permitted folded set.
	entry, ok := st.byName[inner]
	if !ok {
		return foldRoute{matched: true, answer: toolResult(proto.TextResult(
			"Unknown folded tool "+inner+": it is not in this session's permitted folding set. Use persona_tools_search to discover available tools.", true))}
	}
	return foldRoute{matched: true, inner: inner, args: innerArgs, schema: entry.Schema(), via: true}
}

// appendFoldParams adds a bounded signature to unclassified tool errors. Many
// handlers return argument validation as plain text with no structured code.
func appendFoldParams(res *proto.ToolResult, rawSchema []byte) {
	if !res.IsError || res.ErrorKind != "" || len(rawSchema) == 0 {
		return
	}
	var schema struct {
		Properties map[string]json.RawMessage
		Required   []string
	}
	if json.Unmarshal(rawSchema, &schema) != nil {
		return
	}
	required := make(map[string]bool, len(schema.Required))
	var params []string
	for _, name := range schema.Required {
		if !required[name] {
			required[name] = true
			params = append(params, name+"*")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(schema.Properties)) {
		if !required[name] {
			params = append(params, name)
		}
	}
	if len(params) == 0 {
		return
	}
	hint := "params: "
	for i, param := range params {
		if len(hint)+len(param) > 240 {
			hint += "..."
			break
		}
		hint += param
		if i+1 < len(params) {
			hint += ", "
		}
	}
	for i := len(res.Content) - 1; i >= 0; i-- {
		if res.Content[i].Type == "text" {
			res.Content[i].Text += "\n" + hint
			return
		}
	}
}

// renderFoldSearch produces the persona_tools_search tool result. An empty query with no names returns the bounded
// group index; otherwise it returns the ranked tools with their exact Portable schemas and a "more" hint.
func renderFoldSearch(st *foldState, query string, names []string, limit int) map[string]any {
	q := strings.TrimSpace(query)
	if len(names) == 0 && q == "" {
		// Deterministic group -> names index, bounded to GroupIndexMaxBytes by the library (whole groups drop last).
		return toolResult(proto.TextResult(string(toolfold.EncodeGroupIndex(st.entries, toolfold.GroupIndexMaxBytes)), false))
	}
	hits := toolfold.Search(st.entries, query, names, limit)
	tools := make([]map[string]any, 0, len(hits))
	for _, e := range hits {
		// Entry.Schema is plain []byte; wrap it as json.RawMessage so the schema is emitted as a JSON object,
		// not a base64 string (the same Portable bytes the direct list advertises).
		tools = append(tools, map[string]any{
			"name":        e.Name(),
			"description": e.Description(),
			"inputSchema": json.RawMessage(e.Schema()),
		})
	}
	more := 0
	if len(names) == 0 {
		more = max(0, toolfold.MatchCount(st.entries, query)-len(hits))
	}
	return toolResult(proto.TextResult(encodeFoldSearchReply(tools, more), false))
}

// encodeFoldSearchReply marshals the {"tools":[…],"more":n} text and trims trailing entries if the framing ever
// exceeds SearchResultMaxBytes (the Search truncation already targets this budget; this is the exact transport guard).
func encodeFoldSearchReply(tools []map[string]any, more int) string {
	for len(tools) > 0 {
		raw, err := json.Marshal(map[string]any{"tools": tools, "more": more})
		if err == nil && len(raw) <= toolfold.SearchResultMaxBytes {
			return string(raw)
		}
		tools = tools[:len(tools)-1]
	}
	raw, _ := json.Marshal(map[string]any{"tools": []any{}, "more": more})
	return string(raw)
}
