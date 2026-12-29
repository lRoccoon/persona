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
	if m.Version != "0.3.0" {
		t.Fatalf("version = %q, want 0.3.0", m.Version)
	}
	for _, want := range []string{"Markdown", "筛选", "只读", "confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "gitlab" || skill.Dir != "skills/gitlab" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 3 {
		t.Fatalf("confirm_always must cover all write tools: %+v", m.Contributes.Connectors)
	}
	confirm := map[string]bool{}
	for _, name := range m.Contributes.Connectors[0].ConfirmAlways {
		confirm[name] = true
	}
	for _, name := range []string{"gitlab_approve", "gitlab_unapprove", "gitlab_comment"} {
		if !confirm[name] {
			t.Fatalf("confirm_always missing %s: %+v", name, m.Contributes.Connectors[0].ConfirmAlways)
		}
	}
	if len(m.Permissions.Network) != 2 || m.Permissions.Network[0] != "gitlab.com" || m.Permissions.Network[1] != "config:instance_url" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: gitlab") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"gitlab_mr_focus", "gitlab_merge_requests", "gitlab_merge_request",
		"gitlab_approve", "gitlab_unapprove", "gitlab_comment",
		"untrusted", "confirm_always", "runtime", "hub", "modify remote",
		"scope", "project", "query", "filter", "all", "ready", "draft", "discussed", "stale",
		"pages", "days", "limit", "UTC",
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

	for _, name := range []string{"gitlab_approve", "gitlab_unapprove", "gitlab_comment"} {
		var desc string
		for _, item := range actionTools {
			if item.Name == name {
				desc = item.Description
			}
		}
		if desc == "" {
			t.Fatalf("%s missing from actionTools", name)
		}
		for _, want := range []string{"confirm_always", "runtime", "hub", "modify remote"} {
			if !strings.Contains(desc, want) {
				t.Fatalf("%s description missing tier-neutral wording %q: %s", name, want, desc)
			}
		}
		for _, unwanted := range forbidden {
			if strings.Contains(strings.ToLower(desc), strings.ToLower(unwanted)) {
				t.Fatalf("%s description keeps hardcoded approval wording %q: %s", name, unwanted, desc)
			}
		}
	}

	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "gitlab_mr_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("gitlab_mr_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("gitlab_mr_focus schema additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"scope", "project", "query", "filter", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("gitlab_mr_focus schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("gitlab_mr_focus description suggests a write: %s", focus.Description)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"gitlab_mr_focus", "focus filter", "Markdown merge request brief", "skills/gitlab/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded merge requests",
		"UTC", "clear-focus-filter", "No new endpoints are used.",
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
