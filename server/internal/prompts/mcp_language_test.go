package prompts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// Recorded from the unlocalized upstream tool inventory, including task_plan
// ownership (#13362), agent_supervise leader adoption (#13357), default
// cross-machine/cross-harness A2A subagent launches (#14215), and the Agent
// presets an Agent starts another on (#14672). This covers the description
// and schema of every tool, not only a representative golden.
func TestMCPLegacyBytes(t *testing.T) {
	raw, err := os.ReadFile("testdata/mcp_legacy.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	// These tools were introduced after the legacy inventory was frozen.
	newTools := []string{"decision_record", "decisions_query", "space_state_update", "lark_image", "ask_user_withdraw", "conversations_switch", "health_strength", "file_transfer", "a2a_read", "page", "model_profile_capture", "model_profile_deactivate", "model_profile_clear", "model_probe", "launcher_import", "external_sources_read", "external_sources_write", "watch_source", "bot_group_reply", "todo_split", "todo_merge", "todo_external_run", "browser_fetch_download", "mail_move", "orca_bot_list", "orca_bot_read", "orca_bot_send", "agent_modes", "kb_agent_search", "kb_agent_read", "cloud_hosts", "cloud_host_action", "rulebook_read", "schedule_run_quiet", "owner_messages", "todo_visual", "home_terminal_read"}
	newTools = append(newTools, personalTodoTools...)
	newTools = append(newTools, taskKernelTools...)
	newTools = append(newTools, workspaceConfigTools...)
	newTools = append(newTools, workspaceOrchestrationTools...)
	newTools = append(newTools, workspaceGovernanceTools...)
	newTools = append(newTools, workspaceProgressTools...)
	newTools = append(newTools, "expand_event", "inbox_reconcile")
	// ST2 MCP protocol folding meta-tools (#23568): synthesized by personad mcp, their definitions live under
	// mcp/fold/ and are loaded like every other MCP prompt.
	newTools = append(newTools, "persona_tools_search", "persona_tool_call")
	for _, name := range newTools {
		if _, exists := expected[name]; exists {
			t.Fatalf("%s is not a legacy tool", name)
		}
	}
	if len(expected)+len(newTools) != len(mcpTools()) {
		t.Fatal("legacy inventory changed; classify new tools explicitly")
	}
	for name, want := range expected {
		for _, lang := range []string{"", "zh-Hans"} {
			tool := Tool(name, lang)
			digest := sha256.Sum256([]byte(tool.Description + "\x00" + string(tool.InputSchema)))
			if got := hex.EncodeToString(digest[:]); got != want {
				t.Errorf("%s/%s: legacy digest = %s, want %s", name, lang, got, want)
			}
		}
	}
}

func TestMCPScheduleRunQuietGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_schedule_run_quiet.json", "schedule_run_quiet")
}

func TestMCPExpandEventGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_expand_event.json", "expand_event")
}

func TestMCPHomeTerminalReadGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_home_terminal_read.json", "home_terminal_read")
}

func TestMCPWatchSourceGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_watch_source.json", "watch_source")
}

func TestMCPAgentKnowledgeGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_agent_knowledge.json", "kb_agent_search", "kb_agent_read")
}

var personalTodoTools = []string{"personal_todo_list", "personal_todo_create", "personal_todo_update", "personal_todo_complete", "personal_todo_delegate"}

func TestMCPPersonalTodoGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_personal_todos.json", personalTodoTools...)
}

var taskKernelTools = []string{
	"task_list", "task_get", "task_create", "task_update", "task_complete", "task_reopen", "task_delete",
	"task_gates", "task_links", "task_decisions", "task_external_run",
}

func TestMCPTaskKernelGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_task_kernel.json", taskKernelTools...)
}

var workspaceConfigTools = []string{"workspace_directions", "workspace_profiles", "workspace_attention_prefs"}

func TestMCPWorkspaceConfigGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_config.json", workspaceConfigTools...)
}

var workspaceOrchestrationTools = []string{
	"workspace_hierarchy_get", "workspace_hierarchy_set", "workspace_split", "workspace_merge",
	"workspace_write_conflicts", "workspace_merge_train",
}

func TestMCPWorkspaceOrchestrationGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_orchestration.json", workspaceOrchestrationTools...)
}

var workspaceGovernanceTools = []string{
	"workspace_decision_groups", "workspace_decisions_batch", "workspace_reorganize", "workspace_retitle", "workspace_task_trace",
}

func TestMCPWorkspaceGovernanceGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_governance.json", workspaceGovernanceTools...)
}

var workspaceProgressTools = []string{
	"workspace_progress", "workspace_progress_read", "workspace_progress_write", "workspace_progress_done",
}

func TestMCPWorkspaceProgressGoldens(t *testing.T) {
	checkMCPLanguageGolden(t, "testdata/mcp_workspace_progress.json", workspaceProgressTools...)
}

func checkMCPLanguageGolden(t *testing.T, path string, names ...string) {
	t.Helper()
	got := make(map[string]MCPTool)
	for _, name := range names {
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			got[name+"/"+lang] = Tool(name, lang)
		}
	}
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(want) {
		t.Fatalf("%s changed; rerun with UPDATE_GOLDEN=1 and review the diff", path)
	}
}

func withoutDescriptions(v any) any {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "description")
		for k, value := range x {
			x[k] = withoutDescriptions(value)
		}
	case []any:
		for i, value := range x {
			x[i] = withoutDescriptions(value)
		}
	}
	return v
}

func TestMCPSettingsV2Golden(t *testing.T) {
	type schema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		AdditionalProperties bool                       `json:"additionalProperties"`
	}
	added := make(map[string]map[string]json.RawMessage)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		legacy, enabled := Tool("persona_settings", lang), SettingsV2Tool(lang)
		var off, on schema
		if err := json.Unmarshal(legacy.InputSchema, &off); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(enabled.InputSchema, &on); err != nil {
			t.Fatal(err)
		}
		added[lang] = make(map[string]json.RawMessage)
		for _, name := range []string{"category", "query", "scope", "target"} {
			raw := on.Properties[name]
			if !strings.Contains(string(raw), `"type":"string"`) || (name != "scope" && strings.Contains(string(raw), `"enum"`)) {
				t.Fatalf("%s %s must be an open string: %s", lang, name, raw)
			}
			added[lang][name] = raw
			delete(on.Properties, name)
		}
		added[lang]["action"] = on.Properties["action"]
		withoutReset := strings.Replace(string(on.Properties["action"]), `,"reset"`, "", 1)
		if withoutReset == string(on.Properties["action"]) || withoutReset != string(off.Properties["action"]) {
			t.Fatalf("%s: unexpected change to the Settings v2 actions", lang)
		}
		on.Properties["action"] = off.Properties["action"]
		if enabled.Name != legacy.Name || enabled.Description == legacy.Description || !reflect.DeepEqual(on, off) {
			t.Fatalf("%s: changes outside the optional Settings v2 properties", lang)
		}
	}
	raw, err := json.MarshalIndent(added, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := "testdata/mcp_settings_v2.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || string(raw) != string(want) {
		t.Fatalf("%s changed (%v); rerun with UPDATE_GOLDEN=1 and review the diff", path, err)
	}
}

func TestMCPLanguagesKeepSchemasAndSourceContracts(t *testing.T) {
	for name := range mcpTools() {
		var original any
		if err := json.Unmarshal(Tool(name).InputSchema, &original); err != nil {
			t.Fatal(err)
		}
		for _, lang := range []string{"en", "ja"} {
			tool := Tool(name, lang)
			var localized any
			if err := json.Unmarshal(tool.InputSchema, &localized); err != nil {
				t.Fatalf("%s/%s: %v", name, lang, err)
			}
			if tool.Name != name || !reflect.DeepEqual(withoutDescriptions(localized), withoutDescriptions(original)) {
				t.Errorf("%s/%s: schema contract changed", name, lang)
			}
			if tool.Description == Tool(name).Description {
				t.Errorf("%s/%s has no language guidance", name, lang)
			}
		}
	}
	for _, lang := range []string{"en", "ja"} {
		for _, prefix := range []string{"状态：", "停止：", "回答："} {
			if !strings.Contains(Tool("delegate_task", lang).Description, prefix) {
				t.Errorf("%s lost %s", lang, prefix)
			}
		}
		for _, name := range []string{"task_plan", "task_scope", "agent_send", "agent_supervise", "task_review", "leader_progress"} {
			if strings.Contains(string(Tool(name, lang).InputSchema), "Chinese") {
				t.Errorf("%s/%s still requires Chinese output", name, lang)
			}
		}
	}
	for _, literal := range []string{"{{since}}", "{{since_date}}"} {
		if !strings.Contains(Tool("subscription_sources", "en").Description, literal) {
			t.Errorf("lost recipe literal %s", literal)
		}
	}
}

func TestMCPLocalizationPreservesAuthoredToolsAndAliases(t *testing.T) {
	for _, name := range []string{"task_plan", "unknown_tool"} {
		authored := MCPTool{Name: name, Description: "An extension's own definition", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)}
		if got := LocalizeTool(authored, "ja"); !reflect.DeepEqual(got, authored) {
			t.Fatal("rewrote authored tool")
		}
	}
	changedSchema := Tool("task_plan")
	changedSchema.InputSchema = json.RawMessage(`{"type":"object","properties":{"external_only":{"type":"string"}}}`)
	if got := LocalizeTool(changedSchema, "ja"); !reflect.DeepEqual(got, changedSchema) {
		t.Fatal("rewrote a source-specific schema")
	}
	leader := Tool("leader_task_plan")
	leader.Name = "task_plan"
	got := LocalizeTool(leader, "ja")
	if got.Name != "task_plan" || got.Description != Tool("leader_task_plan", "ja").Description {
		t.Fatal("lost restricted leader definition")
	}
	if again := LocalizeTool(got, "en"); again.Description != Tool("leader_task_plan", "en").Description {
		t.Fatal("failed language change")
	}
	raw := Tool("task_plan", "en")
	raw.InputSchema[0] = 'X'
	if Tool("task_plan", "en").InputSchema[0] != '{' {
		t.Fatal("caller mutated cached schema")
	}
}

func TestMCPTaskReviewSchemaGuidesWakeOn(t *testing.T) {
	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		tool := Tool("task_review", lang)
		if !strings.Contains(tool.Description, "evidence.wake_on") {
			t.Errorf("task_review/%s description lacks evidence.wake_on guidance: %q", lang, tool.Description)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
				Properties  map[string]struct {
					Required   []string                  `json:"required"`
					Properties map[string]map[string]any `json:"properties"`
				} `json:"properties"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("task_review/%s schema: %v", lang, err)
		}
		ev := schema.Properties["evidence"]
		wakeOn, ok := ev.Properties["wake_on"]
		if !ok {
			t.Fatalf("task_review/%s missing evidence.wake_on schema", lang)
		}
		if !reflect.DeepEqual(wakeOn.Required, []string{"source", "chat"}) {
			t.Errorf("task_review/%s wake_on required = %v, want [source chat]", lang, wakeOn.Required)
		}
		for _, field := range []string{"source", "chat", "thread", "from"} {
			if _, exists := wakeOn.Properties[field]; !exists {
				t.Errorf("task_review/%s wake_on missing property %s", lang, field)
			}
		}
		if got, want := wakeOn.Properties["source"]["enum"], []any{"lark", "larkx", "larkcli"}; !reflect.DeepEqual(got, want) {
			t.Errorf("task_review/%s wake_on.source enum = %v, want %v", lang, got, want)
		}
		if !strings.Contains(ev.Description, "wake_on") || !strings.Contains(schema.Properties["waiting_on"].Description, "wake_on") {
			t.Errorf("task_review/%s waiting_on/evidence descriptions lack wake_on guidance", lang)
		}

		fu := Tool("schedule_followup", lang)
		var fuSchema struct {
			Properties map[string]struct {
				Required   []string                  `json:"required"`
				Properties map[string]map[string]any `json:"properties"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(fu.InputSchema, &fuSchema); err != nil {
			t.Fatalf("schedule_followup/%s schema: %v", lang, err)
		}
		fuWake := fuSchema.Properties["wake_on"]
		if !reflect.DeepEqual(fuWake.Required, []string{"source", "chat"}) {
			t.Errorf("schedule_followup/%s wake_on required = %v, want [source chat]", lang, fuWake.Required)
		}
		if got, want := fuWake.Properties["source"]["enum"], []any{"lark", "larkx", "larkcli"}; !reflect.DeepEqual(got, want) {
			t.Errorf("schedule_followup/%s wake_on.source enum = %v, want %v", lang, got, want)
		}
	}
}
