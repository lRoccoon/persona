package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// withClaudeVersion makes the claude version the tests' nodes ask for v until the test ends.
func withClaudeVersion(t *testing.T, v string) {
	t.Helper()
	claudeVersionOf = func(context.Context) string { return v }
	t.Cleanup(func() { claudeVersionOf = func(context.Context) string { return "" } })
}

// The node writes each set of hooks twice: in its settings file and as a plugin, the same hooks in both. The Agents'
// MessageDisplay is a plugin of its own (TestLiveRepliesPlugin).
func TestHooksPluginsCarryTheSettingsHooks(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: mkdir(t, filepath.Join(home, ".persona")), bin: "/x/personad"}
	if err := n.writeClaudeConfig(); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"claude", "assistant"} {
		plugin := filepath.Join(n.dir, kind+"-hooks")
		var manifest map[string]any
		b, err := os.ReadFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"))
		if err != nil || json.Unmarshal(b, &manifest) != nil || manifest["name"] != hooksPluginName {
			t.Fatalf("%s: manifest %s (%v)", kind, b, err)
		}
		v, _ := manifest["version"].(string)
		inPlugin, _ := readSettings(t, filepath.Join(plugin, "hooks", "hooks.json"))["hooks"].(map[string]any)
		inSettings := readSettings(t, filepath.Join(n.dir, kind+"-settings.json"))["hooks"]
		if inPlugin == nil || !reflect.DeepEqual(inPlugin, inSettings) {
			t.Errorf("%s: the plugin's hooks %v, the settings' %v", kind, inPlugin, inSettings)
		}
		raw, err := json.Marshal(inPlugin)
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(raw); v != "1.0.0-"+hex.EncodeToString(sum[:6]) {
			t.Errorf("%s: version %q, want the hooks' hash", kind, v)
		}
	}
	bash := func(kind string) (all, gated bool) {
		for _, m := range readSettings(t, filepath.Join(n.dir, kind+"-hooks", "hooks", "hooks.json"))["hooks"].(map[string]any)["PreToolUse"].([]any) {
			if matcher := m.(map[string]any)["matcher"]; matcher != "Bash" && matcher != "Bash|PowerShell" {
				continue
			}
			cmd, _ := m.(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
			gated = gated || strings.Contains(cmd, " "+nodeclient.GateWordsFlag+" ")
			all = all || !strings.Contains(cmd, " "+nodeclient.GateWordsFlag+" ")
		}
		return all, gated
	}
	agentsAll, agentsGated := bash("claude")
	assistantAll, assistantGated := bash("assistant")
	if !agentsAll || agentsGated || !assistantAll || assistantGated {
		t.Errorf("the Bash gates: agents every command %v / gated words only %v, assistant %v / %v", agentsAll, agentsGated, assistantAll, assistantGated)
	}
}

// With a claude that loads plugins, hooks come from the plugin; older/unknown versions keep hooks in --settings.
func TestClaudeStartSettings(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	n := &Node{home: home, dir: mkdir(t, filepath.Join(home, ".persona")), bin: "/x/personad"}
	if err := n.writeClaudeConfig(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".claude/settings.work.json"), `{"env":{"ANTHROPIC_AUTH_TOKEN":"tok","ANTHROPIC_BASE_URL":"https://gw.example.com"}}`)
	withLauncherSettings(t, map[string]string{"work": "~/.claude/settings.work.json"})
	n.setManaged([]proto.ManagedLauncher{{Name: "m", BaseURL: "https://managed.example.com", Model: "m1", APIKey: "k"}, {Name: "mycc", Local: true, Args: []string{"--settings=~/.claude/settings.work.json"}}}) // its own --settings
	ctx, merged := context.Background(), func(name string) string { return filepath.Join(n.dir, "launcher-settings", name) }
	for _, kind := range []string{"claude", "assistant"} {
		ours, plugin := filepath.Join(n.dir, kind+"-settings.json"), filepath.Join(n.dir, kind+"-hooks")
		n.claudeV = claudeVersionCache{}
		for _, v := range []string{"", "2.0.9"} { // unknown first: a known version is kept over ""
			n.claudeV.set(v)
			if s, h := n.claudeStartSettings(ctx, "claude", kind, cwd); s != ours || h != "" {
				t.Errorf("%s claude %q: --settings %q --plugin-dir %q", kind, v, s, h)
			}
			if s, h := n.claudeStartSettings(ctx, "work", kind, cwd); s != merged("work-"+kind+"-settings.json") || h != "" {
				t.Errorf("%s alias %q: --settings %q --plugin-dir %q", kind, v, s, h)
			}
			if s, h := n.claudeStartSettings(ctx, "m", kind, cwd); s != merged("m-"+kind+"-settings.json") || h != "" || len(hookCommands(t, readSettings(t, s), "Stop")) != 1 {
				t.Errorf("%s managed %q: --settings %q --plugin-dir %q", kind, v, s, h)
			}
			if s, _ := n.claudeStartSettings(ctx, "mycc", kind, cwd); s != merged("mycc-"+kind+"-settings.json") || len(hookCommands(t, readSettings(t, s), "Stop")) != 1 || readSettings(t, s)["env"] == nil {
				t.Errorf("%s local %q: --settings %q does not merge its own with ours", kind, v, s)
			}
		}
		n.claudeV.set("2.1.318")
		for _, launcher := range []string{"claude", "work", "a_function"} {
			if s, h := n.claudeStartSettings(ctx, launcher, kind, cwd); s != "" || h != plugin {
				t.Errorf("%s %s: --settings %q --plugin-dir %q, want none and %s", kind, launcher, s, h, plugin)
			}
		}
		s, h := n.claudeStartSettings(ctx, "m", kind, cwd)
		if h != plugin || s != merged("m-env-settings.json") {
			t.Fatalf("%s managed: --settings %q --plugin-dir %q", kind, s, h)
		}
		got := readSettings(t, s)
		if env, _ := got["env"].(map[string]any); env["ANTHROPIC_BASE_URL"] != "https://managed.example.com" || env["ANTHROPIC_API_KEY"] != "k" {
			t.Errorf("%s managed: the gateway is missing: %v", kind, got)
		}
		if _, ok := got["hooks"]; ok {
			t.Errorf("%s managed: hooks in --settings beside the plugin would run twice: %v", kind, got)
		}
	}
	if err := os.RemoveAll(filepath.Join(n.dir, "claude-hooks")); err != nil { // the version is still 2.1.318
		t.Fatal(err)
	}
	if s, h := n.claudeStartSettings(ctx, "claude", "claude", cwd); s != filepath.Join(n.dir, "claude-settings.json") || h != "" {
		t.Errorf("no plugin written: --settings %q --plugin-dir %q", s, h)
	}
}

func TestClaudePluginWorktreeStartSettingsWithHooksPlugin(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), bin: "personad"}
	if err := n.writeClaudeConfig(); err != nil {
		t.Fatal(err)
	}
	n.claudeV.set("2.1.318")
	n.setManaged([]proto.ManagedLauncher{
		{Name: "gateway", BaseURL: "https://gateway.example.com"},
		{Name: "gateway-plugin-worktree", BaseURL: "https://other.example.com"}, {Name: "mycc", Local: true},
	})
	withLauncherSettings(t, map[string]string{"work": "project-settings.json"})
	ctx := context.Background()
	cwd := mkdir(t, filepath.Join(n.dir, program.DirName, "plugin", "worktree"))
	writeFile(t, filepath.Join(cwd, "project-settings.json"), `{"model":"custom-model"}`)
	repo := mkdir(t, filepath.Join(home, "project"))
	wantExcludes := pluginWorktreeHomeExcludes(t, home)

	shared, _ := n.claudeStartSettings(ctx, "gateway", "claude", repo)
	if filepath.Base(shared) != "gateway-env-settings.json" {
		t.Fatalf("normal workspace settings = %q", shared)
	}
	if got := excludesOf(readSettings(t, shared)); len(got) != 0 {
		t.Fatalf("normal workspace excludes = %v", got)
	}
	before, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := n.claudeStartSettings(ctx, "gateway-plugin-worktree", "claude", repo)
	otherBefore, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		launcher, kind string
		hasSettings    bool
	}{
		{"claude", "claude", true},
		{"", "claude", true},
		{"gateway", "claude", true},
		{"work", "claude", false},
		{"a_function", "claude", false},
		{"mycc", "claude", false}, // its script may pass --settings of its own, as a shell launcher may
		{"claude", "assistant", false},
		{"gateway", "assistant", true},
	} {
		t.Run(tc.kind+"/"+tc.launcher, func(t *testing.T) {
			s, h := n.claudeStartSettings(ctx, tc.launcher, tc.kind, cwd)
			if (s != "") != tc.hasSettings || h != n.hooksPlugin(tc.kind) {
				t.Fatalf("settings %q, hooks %q, want settings present = %v and hooks %q", s, h, tc.hasSettings, n.hooksPlugin(tc.kind))
			}
			if s == "" {
				return
			}
			settings := readSettings(t, s)
			if _, ok := settings["hooks"]; ok {
				t.Error("hooks in --settings would also run from the plugin")
			}
			got := excludesOf(settings)
			if tc.kind == "claude" {
				if s == shared || s == other || filepath.Dir(s) != filepath.Dir(shared) {
					t.Errorf("worktree settings %q should have a separate generated path beside %q", s, shared)
				}
				for _, path := range wantExcludes {
					if !slices.Contains(got, path) {
						t.Errorf("missing exclusion %q", path)
					}
				}
			} else if s != shared || len(got) != 0 {
				t.Errorf("assistant settings %q, excludes %v, want %q and no exclusions", s, got, shared)
			}
			if tc.launcher == "gateway" {
				env, _ := settings["env"].(map[string]any)
				if env["ANTHROPIC_BASE_URL"] != "https://gateway.example.com" {
					t.Error("managed settings lost the gateway")
				}
			} else if len(settings) != 1 {
				t.Errorf("plain Claude settings have extra keys: %v", settings)
			}
		})
	}
	after, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("plugin worktree start rewrote the shared managed settings")
	}
	otherAfter, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	if string(otherAfter) != string(otherBefore) {
		t.Fatal("plugin worktree start rewrote another launcher's shared settings")
	}
}

// A herdr start with a claude that loads plugins: the managed launcher's env is its only --settings, then Persona's
// skills and hooks plugins, and the live replies plugin (on unless the machine's setting is off).
func TestHerdrStartManagedWithHooksPlugin(t *testing.T) {
	withClaudeVersion(t, "2.1.318")
	n, f, home := herdrNode(t)
	if err := n.writeClaudeConfig(); err != nil {
		t.Fatal(err)
	}
	if _, err := request(t, n, "launchers.managed", map[string]any{"launchers": []any{
		map[string]any{"name": "work_gw", "base_url": "https://gateway.example.com", "model": "m"}}}); err != nil {
		t.Fatal(err)
	}
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	startHerdr(f, "w1:p2", proto.StatusIdle)
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.screenSteps("w1:p2", isKeys(), screenFixture(t, "claude-2.1.312-empty-162.txt"))
	if _, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": cwd, "launcher": "work_gw", "async": true}); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, f, "pane.send_input", 1)
	dir := personaDir(home)
	// A managed launcher's start gets a private per-start settings file: its gateway env and the model this start
	// runs, not the shared "<launcher>-env-settings.json" (#17035). A per-start alias must change neither the
	// launcher's file nor another conversation's start.
	settings, err := filepath.Glob(filepath.Join(dir, "launcher-settings", "model-aliases-*.json"))
	if err != nil || len(settings) != 1 {
		t.Fatalf("per-start settings %v, %v; want one model-aliases file", settings, err)
	}
	if info, err := os.Stat(settings[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the per-start settings must be private: %v", err)
	}
	s := readSettings(t, settings[0])
	env, _ := s["env"].(map[string]any)
	if env["ANTHROPIC_BASE_URL"] != "https://gateway.example.com" || env["ANTHROPIC_MODEL"] != "m" || s["model"] != "m" {
		t.Fatalf("the launcher's gateway and model are missing: %v", s)
	}
	// Managed Claude launchers targeting a custom gateway without a classifier server default to default permissions.
	want := inAgentEnv(dir, "HERDR_AGENT=claude /tmp/persona-test/personad launch work_gw --session-id "+startID+
		" --permission-mode default"+
		" --settings "+shellQuote(settings[0])+
		" --mcp-config "+shellQuote(filepath.Join(dir, "mcp.json"))+
		" --allowedTools "+shellQuote(pluginToolsRule(dir))+
		" --model m"+
		" --plugin-dir "+shellQuote(assistantskills.PluginPath(filepath.Join(dir, "agent-plugin")))+
		" --plugin-dir "+shellQuote(filepath.Join(dir, "claude-hooks"))+
		" --plugin-dir "+shellQuote(filepath.Join(dir, "claude-live-replies")), shellQuote) + " --strict-mcp-config"
	if typed := f.trace("pane.send_input"); !slices.Contains(typed, call("pane.send_input", map[string]any{"pane_id": "w1:p2", "keys": []string{"Enter"}, "text": want})) {
		t.Errorf("typed %v, want %s", typed, want)
	}
}
