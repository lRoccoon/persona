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
	if skill.ID != "youtrack" || skill.Dir != "skills/youtrack" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 1 || m.Contributes.Connectors[0].ConfirmAlways[0] != "youtrack_create_issue" {
		t.Fatalf("confirm_always must cover the write tool: %+v", m.Contributes.Connectors)
	}
	if strings.Join(m.Permissions.Network, ",") != "config:instance_url" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: youtrack") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"youtrack_focus", "youtrack_issues", "youtrack_issue", "youtrack_projects", "youtrack_create_issue",
		"untrusted", "confirm_always", "runtime", "hub", "modify remote",
		"project", "query", "filter", "all", "recent", "discussed", "pages", "days", "limit", "UTC",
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

	var createDesc string
	for _, item := range actionTools {
		if item.Name == "youtrack_create_issue" {
			createDesc = item.Description
		}
	}
	if createDesc == "" {
		t.Fatal("youtrack_create_issue action tool missing")
	}
	for _, want := range []string{"confirm_always", "runtime", "hub", "modify remote"} {
		if !strings.Contains(createDesc, want) {
			t.Fatalf("create tool description missing tier-neutral wording %q: %s", want, createDesc)
		}
	}
	checkNoHardcodedApproval("create tool description", createDesc)

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"youtrack_focus", "focus filter", "Markdown issue brief", "skills/youtrack/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded issues",
		"UTC", "clear-focus-filter", "No new endpoints are used.",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	checkNoHardcodedApproval("README", readmeText)

	foundFocus := false
	for _, item := range readTools {
		if item.Name == "youtrack_focus" {
			foundFocus = true
			if got, _ := item.InputSchema["additionalProperties"].(bool); got {
				t.Fatalf("youtrack_focus schema allows additional properties")
			}
		}
	}
	if !foundFocus {
		t.Fatal("youtrack_focus not registered in readTools")
	}
}
