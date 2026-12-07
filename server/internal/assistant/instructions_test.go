package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestRefreshInstructions(t *testing.T) {
	f := healthHub()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	main, health := s.assistantRel(), s.healthRel()
	refresh := func(online bool, version string, want ...string) {
		t.Helper()
		f.mu.Lock()
		f.devices[0].Online, f.devices[0].Version = online, version
		f.mu.Unlock()
		before := len(f.prepared)
		reads := countDeviceCalls(f, DeviceAll, DeviceDevicesList)
		s.refreshInstructions(t.Context())
		var dirs []string
		for _, params := range f.prepared[before:] {
			dir, _ := params["dir"].(string)
			dirs = append(dirs, dir)
		}
		if added := countDeviceCalls(f, DeviceAll, DeviceDevicesList) - reads; !slices.Equal(dirs, want) || added != 1 {
			t.Fatalf("build %q: prepared %v, want %v, with %d inventory reads, want 1", version, dirs, want, added)
		}
	}
	refresh(false, "")
	refresh(true, "", main, health)
	refresh(true, "")
	for _, version := range []string{"v1", "v2"} { // First reported build, then an independent upgrade.
		refresh(true, version, main, health)
		for _, dir := range []string{main, health} {
			if got := s.prepared["server\x00"+dir].nodeVersion; got != version {
				t.Errorf("cached build for %s = %q, want %q", dir, got, version)
			}
		}
		refresh(true, version)
	}
	s.prepared["server\x00"+health] = preparedState{md: "old prompt", nodeVersion: "v2"}
	refresh(true, "v2", health)
	before := len(f.prepared)
	if _, err := s.prepare(t.Context(), "server"); err != nil || len(f.prepared) != before+1 {
		t.Fatalf("conversation prepare: %v, wrote %d directories", err, len(f.prepared)-before)
	}
	refresh(true, "v2")
}

// The assistant's own space asks for the extensions' instructions with the digest of the hub's own part, so their data
// instructions can ride along when it changes; the health space asks without one and never gets them in its CLAUDE.md.
func TestPluginInstructionsBaseDigest(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	f.devices[0].Online = true
	var asked []string
	f.answerApp(AppPlugins, PluginsAssistant, func(params json.RawMessage) (any, error) {
		var a struct {
			Base string `json:"base_digest"`
		}
		_ = json.Unmarshal(params, &a)
		asked = append(asked, a.Base)
		return map[string]any{"instructions": "\n\n<!-- plugin notes (data) -->\nExtension words.\n", "skills": nil}, nil
	})
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	s.refreshInstructions(ctx)
	if len(asked) != 2 || len(asked[0]) != 32 || asked[1] != "" {
		t.Fatalf("base digests asked with: %q", asked)
	}
	if len(f.prepared) != 2 {
		t.Fatalf("%v", f.prepared)
	}
	main, _ := f.prepared[0]["claude_md"].(string)
	health, _ := f.prepared[1]["claude_md"].(string)
	if !strings.HasSuffix(main, "Extension words.\n") || strings.Contains(health, "Extension words.") {
		t.Fatalf("main ends with the extension's part, health has none:\n%q\n%q", main[max(0, len(main)-80):], health)
	}
}

// skillsNode is the manager with one plugin skill and the assistant's machine it goes to. The manager sends a
// machine the skill's files once, and again after plugins.skills_need (extmgr extensionSkillsFor); the node keeps the
// files it gets and says which skills given without them it does not have (assistantskills.ApplyPlugins).
type skillsNode struct {
	digest   string           // the skill's digest on the hub now (an extension upgrade changes it)
	sent     string           // the digest whose files the manager last sent ("": none, or asked for again)
	has      string           // the digest whose files the node has ("": none)
	prepares []skillsPrepared // the node's assistant.prepare calls
}

// skillsPrepared is one assistant.prepare: its directory, and whether the skill came with its files.
type skillsPrepared struct {
	dir, settingsV2 string
	files           bool
}

func newSkillsNode(f *fakeHub, digest string) *skillsNode {
	n := &skillsNode{digest: digest}
	f.answerApp(AppPlugins, PluginsAssistant, func(json.RawMessage) (any, error) {
		skill := map[string]any{"name": "notes", "plugin": "ext", "digest": n.digest}
		if n.sent != n.digest {
			n.sent = n.digest
			skill["files"] = map[string][]byte{"SKILL.md": []byte("notes " + n.digest)}
		}
		return map[string]any{"instructions": "", "skills": []any{skill}}, nil
	})
	f.answerApp(AppPlugins, PluginsSkillsNeed, func(params json.RawMessage) (any, error) {
		var a struct {
			Names []string `json:"names"`
		}
		_ = json.Unmarshal(params, &a)
		if slices.Contains(a.Names, "notes") {
			n.sent = ""
		}
		return map[string]any{}, nil
	})
	f.answerNode(DeviceAssistantPrepare, func(_ string, params json.RawMessage) (any, error) {
		var a struct {
			Dir        string          `json:"dir"`
			SettingsV2 json.RawMessage `json:"settings_v2"`
			Skills     []struct {
				Name   string            `json:"name"`
				Digest string            `json:"digest"`
				Files  map[string][]byte `json:"files"`
			} `json:"plugin_skills"`
		}
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, err
		}
		p, need := skillsPrepared{dir: a.Dir, settingsV2: string(a.SettingsV2)}, []string{}
		for _, sk := range a.Skills {
			switch {
			case sk.Files != nil:
				n.has, p.files = sk.Digest, true
			case sk.Digest != n.has:
				need = append(need, sk.Name)
			}
		}
		n.prepares = append(n.prepares, p)
		return map[string]any{"cwd": "/home/me/" + a.Dir, "plugin_skills_need": need}, nil
	})
	return n
}

// A plugin upgrade or Labs toggle refreshes skills in both directories even if their instructions stay the same.
func TestRefreshInstructionsSkillChanged(t *testing.T) {
	f := healthHub()
	f.devices[0].Online = true
	n := newSkillsNode(f, "v1")
	s := newTestService(t, f)
	mainDir, healthDir := s.assistantRel(), s.healthRel()
	for _, step := range []struct {
		digest, flag string
		preference   uint8
		files        bool
	}{
		{"v1", "true", labsUnset, true}, {"v2", "true", labsUnset, true},
		{"v2", "", labsOff, false}, {"v2", "true", labsOn, false},
	} {
		setSettings(t, s, func(v *Settings) { v.MachineID, v.SettingsV2.state = "server", step.preference })
		n.digest, n.prepares = step.digest, nil
		s.refreshInstructions(t.Context())
		s.refreshInstructions(t.Context())
		if want := []skillsPrepared{{mainDir, step.flag, step.files}, {healthDir, step.flag, false}}; !slices.Equal(n.prepares, want) || n.has != step.digest {
			t.Fatalf("refresh with %+v: prepares %v (want %v), node has %q", step, n.prepares, want, n.has)
		}
	}
}

// A plugin skill the node says it does not have (plugin_skills_need) comes with the next refresh, whichever space's
// directory found it missing, and that directory is prepared again once the files are there. The files sent again
// used to be dropped by the next refresh too, as nothing in the CLAUDE.md had changed.
func TestRefreshInstructionsSkillsNeed(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	f.devices[0].Online = true
	n := newSkillsNode(f, "v1")
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	mainDir, healthDir := s.assistantRel(), s.healthRel()
	s.refreshInstructions(ctx)

	for _, c := range []struct {
		space string
		want  []skillsPrepared // the conversation's start, then the refresh's
	}{
		{"", []skillsPrepared{{mainDir, "true", false}, {mainDir, "true", true}}},
		{SpaceHealth, []skillsPrepared{{healthDir, "true", false}, {mainDir, "true", true}, {healthDir, "true", false}}},
	} {
		n.has = "" // the machine lost its plugin skills (a new data directory)
		from := len(n.prepares)
		// A conversation starts in the space, and the node says it lacks the skill.
		if _, err := s.prepareSpace(ctx, "server", c.space); err != nil {
			t.Fatal(err)
		}
		s.refreshInstructions(ctx)
		if got := n.prepares[from:]; !slices.Equal(got, c.want) || n.has != "v1" {
			t.Fatalf("space %q: %v, the node has %q", c.space, got, n.has)
		}
	}
}
