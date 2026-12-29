package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestVersionSkillAndTierNeutralWording(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("Manifest", raw); err != nil {
		t.Fatalf("manifest schema: %v", err)
	}
	var m struct {
		Version     string `json:"version"`
		Description string `json:"description"`
		Contributes struct {
			Skills []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Dir   string `json:"dir"`
			} `json:"skills"`
			Connectors []struct {
				AgentTools    []string `json:"agent_tools"`
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.2.0" {
		t.Fatalf("version = %q, want 0.2.0", m.Version)
	}
	for _, want := range []string{"聚焦", "Markdown", "筛选", "confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "pinboard" || skill.Dir != "skills/pinboard" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 1 ||
		m.Contributes.Connectors[0].ConfirmAlways[0] != "pinboard_add" {
		t.Fatalf("confirm_always must cover pinboard_add: %+v", m.Contributes.Connectors)
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "api.pinboard.in" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: pinboard") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"pinboard_focus", "pinboard_recent", "pinboard_all", "pinboard_tags", "pinboard_add",
		"untrusted", "confirm_always", "runtime", "hub", "modify remote",
		"tags", "query", "filter", "all", "unread", "private", "annotated", "pages", "limit",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	forbidden := []string{
		"Ask the user first",
		"needs explicit user confirmation",
		"must get consent",
		"explicit confirmation",
		"explicit user confirmation",
		"require explicit confirmation",
		"ask the user for confirmation",
		"confirmed on the user's phone",
		"confirm on the phone",
		"在手机上确认",
	}
	for _, text := range []string{skillText, m.Description} {
		for _, unwanted := range forbidden {
			if strings.Contains(strings.ToLower(text), strings.ToLower(unwanted)) {
				t.Fatalf("text keeps hardcoded approval wording %q", unwanted)
			}
		}
	}

	var addDesc string
	for _, item := range actionTools {
		if item.Name == "pinboard_add" {
			addDesc = item.Description
		}
	}
	if addDesc == "" {
		t.Fatal("pinboard_add missing from actionTools")
	}
	if !strings.Contains(addDesc, "confirm_always") || !strings.Contains(addDesc, "runtime") || !strings.Contains(addDesc, "hub") || !strings.Contains(addDesc, "modify remote") {
		t.Fatalf("pinboard_add description missing tier-neutral wording: %s", addDesc)
	}
	for _, unwanted := range forbidden {
		if strings.Contains(strings.ToLower(addDesc), strings.ToLower(unwanted)) {
			t.Fatalf("pinboard_add description keeps hardcoded approval wording %q: %s", unwanted, addDesc)
		}
	}

	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "pinboard_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("pinboard_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("pinboard_focus schema additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"filter", "tags", "query", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("pinboard_focus schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("pinboard_focus description suggests a write: %s", focus.Description)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"pinboard_focus", "focus filter", "Markdown bookmark brief", "skills/pinboard/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded bookmarks",
		"clear-focus-filter", "No new endpoints are used.",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	for _, unwanted := range forbidden {
		if strings.Contains(strings.ToLower(readmeText), strings.ToLower(unwanted)) {
			t.Fatalf("README keeps hardcoded approval wording %q", unwanted)
		}
	}
}
