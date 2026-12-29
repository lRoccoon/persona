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
	for _, want := range []string{"工作项", "聚焦", "Markdown", "简报", "筛选", "confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "monday" || skill.Dir != "skills/monday" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 ||
		m.Contributes.Connectors[0].ConfirmAlways[0] != "monday_create_item" || m.Contributes.Connectors[0].ConfirmAlways[1] != "monday_update_status" {
		t.Fatalf("confirm_always must cover the write tools: %+v", m.Contributes.Connectors)
	}
	if strings.Join(m.Permissions.Network, ",") != "api.monday.com" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: monday") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"monday_focus", "monday_boards", "monday_items", "monday_board", "monday_create_item", "monday_update_status",
		"untrusted", "confirm_always", "runtime", "hub", "modify remote",
		"board_id", "filter", "all", "recent", "stale", "days", "status", "query", "limit", "UTC",
		"Markdown", "clear-focus-filter",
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
		"手机上确认",
		"on your phone",
	}
	checkNoHardcodedApproval := func(name, text string) {
		t.Helper()
		for _, unwanted := range forbidden {
			if strings.Contains(strings.ToLower(text), strings.ToLower(unwanted)) {
				t.Fatalf("%s keeps hardcoded approval wording %q: %s", name, unwanted, text)
			}
		}
	}
	checkNoHardcodedApproval("SKILL.md", skillText)
	checkNoHardcodedApproval("manifest description", m.Description)

	for _, actionName := range []string{"monday_create_item", "monday_update_status"} {
		var desc string
		for _, item := range actionTools {
			if item.Name == actionName {
				desc = item.Description
			}
		}
		if desc == "" {
			t.Fatalf("%s action tool missing", actionName)
		}
		for _, want := range []string{"confirm_always", "runtime", "hub", "modify remote"} {
			if !strings.Contains(desc, want) {
				t.Fatalf("%s tool description missing tier-neutral wording %q: %s", actionName, want, desc)
			}
		}
		checkNoHardcodedApproval(actionName+" tool description", desc)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"monday_focus", "focus filter", "Markdown brief", "Markdown work item brief", "skills/monday/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded items",
		"UTC", "clear-focus-filter", "No new endpoints are used.",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	checkNoHardcodedApproval("README", readmeText)

	foundFocus := false
	for _, item := range readTools {
		if item.Name == "monday_focus" {
			foundFocus = true
			if got, _ := item.InputSchema["additionalProperties"].(bool); got {
				t.Fatalf("monday_focus schema allows additional properties")
			}
		}
	}
	if !foundFocus {
		t.Fatal("monday_focus not registered in readTools")
	}
}
