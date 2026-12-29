package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestCodeExecGroupAndKeywords(t *testing.T) {
	if g := foldGroup(codeExecTool); g != "code" {
		t.Fatalf("code_exec group = %q, want code", g)
	}
	e := codeExecEntry()
	if e.Group() != "code" || e.Name() != "code_exec" {
		t.Fatalf("bad entry: %s/%s", e.Name(), e.Group())
	}
	// The localized triggers must recall the tool via the pure search ranking.
	for _, q := range []string{"跨项目聚合统计", "批量查询去重", "aggregate dedupe"} {
		got := toolfold.Search([]toolfold.Entry{e}, q, nil, 5)
		if len(got) != 1 || got[0].Name() != codeExecTool {
			t.Fatalf("query %q did not recall code_exec: %+v", q, got)
		}
	}
}

func TestCodeExecUsageInstructionSelectionRule(t *testing.T) {
	instruction := prompts.RenderCodeModeGuidance()
	for _, want := range []string{"code_exec", "3 or more", "1-2", "approval"} {
		if !strings.Contains(instruction, want) {
			t.Fatalf("usage instruction missing %q: %s", want, instruction)
		}
	}
}

func TestCodeExecToolDefinitionFromPrompt(t *testing.T) {
	def := codeExecToolDef()
	if def["name"] != codeExecTool {
		t.Fatalf("name = %v", def["name"])
	}
	desc, _ := def["description"].(string)
	if !strings.Contains(desc, "read-only") || !strings.Contains(desc, "code_exec") {
		t.Fatalf("description missing read-only boundary: %.200s", desc)
	}
	if _, ok := def["inputSchema"]; !ok {
		t.Fatal("input schema missing")
	}
}

func TestCodeExecAdvertisedAcrossAllDirectoryExits(t *testing.T) {
	sampleTools := []proto.Tool{
		{Name: "kb_search", Description: "Search knowledge", InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`), Access: proto.ToolAccessRead},
		{Name: "todo_list", Description: "List todos", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true, Access: proto.ToolAccessRead},
		{Name: "mail_send", Description: "Send mail", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true, Access: proto.ToolAccessWrite},
	}

	cases := []struct {
		name       string
		env        map[string]string
		reply      assistantwire.MCPLocalToolsReply
		wantAd     bool
		wantInFold bool
	}{
		{
			name: "non_fold_enabled",
			env:  map[string]string{"PERSONA_ASSISTANT": "1"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:    sampleTools,
				CodeMode: true,
			},
			wantAd: true,
		},
		{
			name: "fold_enabled",
			env:  map[string]string{"PERSONA_ASSISTANT": "1"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:    sampleTools,
				Folding:  true,
				CodeMode: true,
			},
			wantAd:     true,
			wantInFold: true,
		},
		{
			name: "compact_sota_enabled",
			env:  map[string]string{"PERSONA_ASSISTANT": "1"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:       sampleTools,
				Folding:     true,
				SOTASurface: true,
				SOTAScene:   "main",
				CodeMode:    true,
			},
			wantAd:     true,
			wantInFold: true,
		},
		{
			name: "alias_mode_enabled",
			env:  map[string]string{"PERSONA_ASSISTANT": "1", compat.FoldAliasEnv: "1"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:    sampleTools,
				Folding:  true,
				CodeMode: true,
			},
			wantAd:     true,
			wantInFold: true,
		},
		{
			name: "disabled_by_manager",
			env:  map[string]string{"PERSONA_ASSISTANT": "1"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:    sampleTools,
				Folding:  true,
				CodeMode: false,
			},
			wantAd: false,
		},
		{
			name: "guest_blocked_even_if_projected",
			env:  map[string]string{"PERSONA_ASSISTANT": "1", "PERSONA_GUEST": "1"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:    sampleTools,
				Folding:  true,
				CodeMode: true,
			},
			wantAd: false,
		},
		{
			name: "narrow_tool_set_blocked_even_if_projected",
			env:  map[string]string{"PERSONA_ASSISTANT": "1", "PERSONA_TOOL_SET": "supervise"},
			reply: assistantwire.MCPLocalToolsReply{
				Tools:    sampleTools,
				Folding:  true,
				CodeMode: true,
			},
			wantAd: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_ASSISTANT", tc.env["PERSONA_ASSISTANT"])
			t.Setenv("PERSONA_GUEST", tc.env["PERSONA_GUEST"])
			t.Setenv("PERSONA_TOOL_SET", tc.env["PERSONA_TOOL_SET"])
			t.Setenv(compat.FoldAliasEnv, tc.env[compat.FoldAliasEnv])

			origDial := dialNode
			t.Cleanup(func() { dialNode = origDial })
			dialNode = func(_ context.Context, _ any) ([]byte, error) {
				return json.Marshal(tc.reply)
			}

			snap, err := fetchToolDirectory(context.Background(), toolSnapshot{})
			if err != nil {
				t.Fatalf("fetchToolDirectory: %v", err)
			}
			gotAd := hasAdvertisedTool(snap.Tools, codeExecTool)
			if gotAd != tc.wantAd {
				t.Fatalf("advertised code_exec = %v, want %v (tools=%d)", gotAd, tc.wantAd, len(snap.Tools))
			}
			if snap.CodeMode != tc.wantAd {
				t.Fatalf("snap.CodeMode = %v, want %v", snap.CodeMode, tc.wantAd)
			}
			if tc.wantAd && len(snap.CodeCatalog) != len(sampleTools) {
				t.Fatalf("snap.CodeCatalog len = %d, want %d", len(snap.CodeCatalog), len(sampleTools))
			}
			if tc.wantInFold {
				if snap.Fold == nil {
					t.Fatalf("expected non-nil Fold state")
				}
				if _, ok := snap.Fold.byName[codeExecTool]; !ok {
					t.Fatalf("code_exec missing from Fold.byName")
				}
			}
		})
	}
}

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestCodeExecLocalRouteInvokeToolTelemetryAndLimits(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_SESSION_ID", "sess-code-exec-1")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")

	// Build a >60 KiB JSON payload (larger than guardToolResult's 48 KiB cap) to
	// verify invokeTool hands the raw JSON to the VM without head-tail truncation.
	largeItems := make([]map[string]any, 0, 180)
	for i := 0; i < 180; i++ {
		largeItems = append(largeItems, map[string]any{
			"id":      fmt.Sprintf("item_%03d", i),
			"project": fmt.Sprintf("proj_%d", i%3),
			"body":    strings.Repeat("x", 320),
		})
	}
	largeJSON, err := json.Marshal(map[string]any{"items": largeItems})
	if err != nil {
		t.Fatal(err)
	}
	if len(largeJSON) <= defaultMCPMaxResultBytes {
		t.Fatalf("test fixture must exceed guardToolResult cap (%d <= %d)", len(largeJSON), defaultMCPMaxResultBytes)
	}

	var (
		mu       sync.Mutex
		mcpCalls []map[string]any
		events   []codeExecSummary
	)

	origDial := dialNode
	origTelemetry := recordCodeExecTelemetry
	t.Cleanup(func() {
		dialNode = origDial
		recordCodeExecTelemetry = origTelemetry
	})
	recordCodeExecTelemetry = func(s codeExecSummary) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}

	toolsReply := assistantwire.MCPLocalToolsReply{
		Tools: []proto.Tool{
			{Name: "todo_list", Description: "List todos", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), Access: proto.ToolAccessRead},
			{Name: "kb_search", Description: "Search KB", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`), Access: proto.ToolAccessRead},
			{Name: "mail_send", Description: "Send mail", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), Access: proto.ToolAccessWrite},
		},
		Folding:  true,
		CodeMode: true,
	}

	dialNode = func(_ context.Context, req any) ([]byte, error) {
		m, _ := req.(map[string]any)
		switch m["kind"] {
		case "mcp.tools":
			return json.Marshal(toolsReply)
		case "mcp.call":
			cp := make(map[string]any, len(m))
			for k, v := range m {
				cp[k] = v
			}
			mu.Lock()
			mcpCalls = append(mcpCalls, cp)
			mu.Unlock()
			switch m["name"] {
			case "todo_list":
				return json.Marshal(proto.TextResult(string(largeJSON), false))
			case "kb_search":
				return json.Marshal(proto.TextResult(`{"hits":["doc-a","doc-b"]}`, false))
			default:
				return json.Marshal(proto.TextResult("unexpected tool", true))
			}
		default:
			return nil, fmt.Errorf("unexpected kind %v", m["kind"])
		}
	}

	// Send one tools/call for code_exec through Serve with _meta.conversationId.
	script := `
		const batch = await tools.parallel([
			{ name: "todo_list", args: {} },
			{ name: "kb_search", args: { q: "persona" } }
		]);
		const items = batch[0].data.items;
		const counts = {};
		for (const it of items) { counts[it.project] = (counts[it.project] || 0) + 1; }
		let writeBlocked = "";
		try {
			await tools.call("mail_send", {});
		} catch (e) {
			writeBlocked = e.code || String(e);
		}
		return { total: items.length, middleId: items[90].id, counts, hits: batch[1].data.hits.length, writeBlocked };
	`
	rpcReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "code_exec",
			"arguments": map[string]any{"code": script},
			"_meta":     map[string]any{"conversationId": "conv-outer-42"},
		},
	}
	line, _ := json.Marshal(rpcReq)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Serve(context.Background(), "test", inR, outW)
		_ = outW.Close()
	}()
	if _, err := inW.Write(append(line, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}
	replyLine, err := bufio.NewReader(outR).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}

	var rpcResp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(replyLine, &rpcResp); err != nil {
		t.Fatalf("unmarshal rpc response: %v (raw=%s)", err, string(replyLine))
	}
	if rpcResp.Error != nil {
		t.Fatalf("unexpected rpc error: %+v", rpcResp.Error)
	}
	if rpcResp.Result.IsError || len(rpcResp.Result.Content) == 0 {
		t.Fatalf("code_exec returned error: %+v", rpcResp.Result)
	}

	rawEnvelope := rpcResp.Result.Content[0].Text
	if len(rawEnvelope) > 8192 {
		t.Fatalf("envelope exceeded 8 KiB: %d bytes", len(rawEnvelope))
	}
	var env struct {
		OK     bool `json:"ok"`
		Result struct {
			Total        int            `json:"total"`
			MiddleID     string         `json:"middleId"`
			Counts       map[string]int `json:"counts"`
			Hits         int            `json:"hits"`
			WriteBlocked string         `json:"writeBlocked"`
		} `json:"result"`
		Stats struct {
			Calls int `json:"calls"`
		} `json:"stats"`
	}
	if err := json.Unmarshal([]byte(rawEnvelope), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v (raw=%s)", err, rawEnvelope)
	}
	if !env.OK {
		t.Fatalf("expected ok=true, got %s", rawEnvelope)
	}
	if env.Result.Total != 180 || env.Result.MiddleID != "item_090" || env.Result.Hits != 2 {
		t.Fatalf("unexpected aggregated result: %+v", env.Result)
	}
	if env.Result.WriteBlocked != "write_not_allowed" {
		t.Fatalf("write tool should be rejected with write_not_allowed, got %q", env.Result.WriteBlocked)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(mcpCalls) != 2 {
		t.Fatalf("expected exactly 2 real mcp.call RPCs (mail_send must not dial node), got %d", len(mcpCalls))
	}
	opIDs := map[string]bool{}
	calledNames := []string{}
	for _, c := range mcpCalls {
		name, _ := c["name"].(string)
		calledNames = append(calledNames, name)
		opID, _ := c["op_id"].(string)
		if !uuidV4Pattern.MatchString(opID) {
			t.Fatalf("sub-call %q op_id %q is not a valid UUIDv4", name, opID)
		}
		if opIDs[opID] {
			t.Fatalf("duplicate op_id %q across sub-calls", opID)
		}
		opIDs[opID] = true
		if c["mcp_conversation_id"] != "conv-outer-42" {
			t.Fatalf("sub-call %q mcp_conversation_id = %v, want conv-outer-42", name, c["mcp_conversation_id"])
		}
		if c["session_id"] != "sess-code-exec-1" || c["assistant"] != true || c["guest"] != false {
			t.Fatalf("sub-call %q lost session identity: %+v", name, c)
		}
	}
	slices.Sort(calledNames)
	if !slices.Equal(calledNames, []string{"kb_search", "todo_list"}) {
		t.Fatalf("calledNames = %v", calledNames)
	}

	if len(events) != 1 {
		t.Fatalf("expected 1 telemetry event, got %d", len(events))
	}
	ev := events[0]
	if ev.ScriptHash == "" || ev.Calls != 2 || ev.Errors != 1 || ev.Truncated || !ev.OK || ev.OutputBytes <= 0 || ev.OutputBytes > 8192 {
		t.Fatalf("unexpected telemetry summary: %+v", ev)
	}
}

func TestWorkerCodeExecExpandEventPagination(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")
	t.Setenv("PERSONA_SESSION_ID", "worker-event")
	t.Setenv("PERSONA_MCP_EXCLUDE_A2A", "")

	eventID := "event_" + strings.Repeat("a", 32)
	first := strings.Repeat("a", 3000)
	second := "tail-" + strings.Repeat("b", 100)
	tools := []proto.Tool{
		{Name: "expand_event", Access: proto.ToolAccessRead, InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"offset":{"type":"integer"}}}`)},
		{Name: "kb_search", Access: proto.ToolAccessRead},
		{Name: "todo_list", Access: proto.ToolAccessRead},
	}
	reply := assistantwire.MCPLocalToolsReply{
		MCPToolsReply: assistantwire.MCPToolsReply{Tools: tools, CodeMode: true, CodeModeLevel: codemode.LevelRead},
		Session:       "worker-event",
	}

	var (
		mu      sync.Mutex
		offsets []int
	)
	origDial := dialNode
	t.Cleanup(func() { dialNode = origDial })
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		m := req.(map[string]any)
		switch m["kind"] {
		case "mcp.tools":
			return json.Marshal(reply)
		case "mcp.call":
			mu.Lock()
			defer mu.Unlock()
			switch m["name"] {
			case "expand_event":
				var args struct {
					ID     string `json:"id"`
					Offset int    `json:"offset"`
				}
				if err := json.Unmarshal(m["args"].(json.RawMessage), &args); err != nil {
					return nil, err
				}
				if args.ID != eventID {
					return json.Marshal(proto.TextResult("wrong event id", true))
				}
				offsets = append(offsets, args.Offset)
				if args.Offset == 0 {
					return json.Marshal(proto.TextResult(fmt.Sprintf(`{"event_id":%q,"text":%q,"next_offset":%d}`, eventID, first, len(first)), false))
				}
				return json.Marshal(proto.TextResult(fmt.Sprintf(`{"event_id":%q,"text":%q}`, eventID, second), false))
			default:
				return json.Marshal(proto.TextResult("unexpected tool "+m["name"].(string), true))
			}
		default:
			return nil, fmt.Errorf("unexpected kind %v", m["kind"])
		}
	}

	// The catalog advertised to the script must list expand_event as a read tool.
	snap, err := fetchToolDirectory(context.Background(), toolSnapshot{})
	if err != nil {
		t.Fatalf("fetchToolDirectory: %v", err)
	}
	var catalogNames []string
	for _, spec := range snap.CodeCatalog {
		catalogNames = append(catalogNames, spec.Name())
	}
	if !slices.Contains(catalogNames, "expand_event") {
		t.Fatalf("expand_event missing from worker code catalog: %v", catalogNames)
	}

	script := `
		const id = "` + eventID + `";
		let offset = 0;
		let full = "";
		for (let i = 0; i < 10; i++) {
			const page = await tools.expand_event({ id, offset });
			full += page.text;
			if (!page.next_offset) break;
			offset = page.next_offset;
		}
		const listed = tools.list().some(x => x.name === "expand_event");
		return { bytes: full.length, tail: full.slice(-5), listed, names: tools.list().map(x => x.name) };
	`
	ans, rerr := handleCodeExecCall(context.Background(), json.RawMessage(mustCodeJSON(t, script)), "worker-event-outer")
	if rerr != nil {
		t.Fatalf("handleCodeExecCall rpc error: %+v", rerr)
	}
	content, _ := ans["content"].([]map[string]any)
	text, _ := content[0]["text"].(string)
	if isErr, _ := ans["isError"].(bool); isErr {
		t.Fatalf("code_exec failed: %s", text)
	}
	var envelope struct {
		Result struct {
			Bytes  int      `json:"bytes"`
			Tail   string   `json:"tail"`
			Listed bool     `json:"listed"`
			Names  []string `json:"names"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		t.Fatalf("unmarshal result: %v (raw=%s)", err, text)
	}
	out := envelope.Result
	if !out.Listed {
		t.Fatalf("tools.list() omitted expand_event: %v", out.Names)
	}
	if out.Bytes != len(first)+len(second) || out.Tail != second[len(second)-5:] {
		t.Fatalf("pagination did not reconstruct payload: %+v", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(offsets, []int{0, len(first)}) {
		t.Fatalf("pagination offsets = %v, want [0 %d]", offsets, len(first))
	}
}

func mustCodeJSON(t *testing.T, code string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestCodeExecOutputCapAndGuestRefusal(t *testing.T) {
	// Part 1: oversized script return is structurally capped to <= 8 KiB and telemetry records truncated=true.
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")

	var lastTelemetry codeExecSummary
	origDial := dialNode
	origTelemetry := recordCodeExecTelemetry
	t.Cleanup(func() {
		dialNode = origDial
		recordCodeExecTelemetry = origTelemetry
	})
	recordCodeExecTelemetry = func(s codeExecSummary) { lastTelemetry = s }
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		return json.Marshal(assistantwire.MCPLocalToolsReply{CodeMode: true})
	}

	ans, rerr := handleCodeExecCall(context.Background(), json.RawMessage(`{"code":"return { blob: 'a'.repeat(30000) };"}`), "conv-1")
	if rerr != nil {
		t.Fatalf("unexpected rpc error: %+v", rerr)
	}
	content, _ := ans["content"].([]map[string]any)
	text, _ := content[0]["text"].(string)
	if len(text) > 8192 {
		t.Fatalf("output exceeded 8 KiB cap: %d", len(text))
	}
	if !json.Valid([]byte(text)) {
		t.Fatalf("truncated output is not valid JSON: %s", text)
	}
	if !lastTelemetry.Truncated {
		t.Fatalf("expected telemetry truncated=true, got %+v", lastTelemetry)
	}

	// Part 2: guest session is refused locally without dialing node.
	t.Setenv("PERSONA_GUEST", "1")
	dialed := false
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		dialed = true
		return nil, nil
	}
	guestAns, guestErr := handleCodeExecCall(context.Background(), json.RawMessage(`{"code":"return 1;"}`), "conv-guest")
	if guestErr != nil {
		t.Fatalf("unexpected rpc error for guest: %+v", guestErr)
	}
	if dialed {
		t.Fatal("guest code_exec must be refused before dialing node")
	}
	if isErr, _ := guestAns["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for guest, got %+v", guestAns)
	}
}

func TestCodeExecKBSearchDefaults(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")
	orig := dialNode
	t.Cleanup(func() { dialNode = orig })
	const header = `{"semantic_results":[{"text":"Tuesday"}]}`
	const text = header + "\nArchive hit"
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		m := req.(map[string]any)
		if m["kind"] == "mcp.tools" {
			return json.Marshal(assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{
				CodeMode: true, Tools: []proto.Tool{{Name: "kb_search", Access: proto.ToolAccessRead}},
			}})
		}
		var args struct {
			Query, Format string
			Limit         int
		}
		if err := json.Unmarshal(m["args"].(json.RawMessage), &args); err != nil {
			return nil, err
		}
		if m["name"] != "kb_search" || args.Query != "delivery" || args.Limit != 2 {
			return nil, fmt.Errorf("unexpected search arguments")
		}
		if args.Format == "structured" {
			return json.Marshal(proto.TextResult(header, false))
		}
		return json.Marshal(proto.TextResult(text, false))
	}
	direct, _, err := invokeTool(t.Context(), toolInvokeParams{Name: "kb_search", Arguments: json.RawMessage(`{"query":"delivery","limit":2}`)})
	if err != nil || extractToolResultText(direct) != text {
		t.Fatalf("direct default changed: %v", err)
	}
	script := `
		const q = {query:"delivery", limit:2};
		const batch = [{tool:"kb_search", args:q}];
		for (const r of [tools.kb_search(q), tools.call("kb_search", q), await tools.async.kb_search(q),
			(await tools.parallel(batch))[0], (await tools.batch(batch))[0]]) {
			let d=r.data??r;
			if(typeof d==="string") try{d=JSON.parse(d)}catch(e){}
			if (d.semantic_results?.[0]?.text !== "Tuesday") throw Error("missing memory");
		}
		const text = tools.kb_search({...q, format:"text"});
		if (text !== args.expected) throw Error("explicit text changed");
		return "verified";`
	raw, _ := json.Marshal(map[string]any{"code": script, "args": map[string]string{"expected": text}})
	result, rpcErr := handleCodeExecCall(t.Context(), raw, "test")
	if rpcErr != nil || result["isError"] != false || !strings.Contains(fmt.Sprint(result["content"]), "verified") {
		t.Fatalf("code_exec: %v %v", rpcErr, result)
	}
}
