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
	if skill.ID != "bitbucket" || skill.Dir != "skills/bitbucket" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 ||
		m.Contributes.Connectors[0].ConfirmAlways[0] != "bitbucket_approve" || m.Contributes.Connectors[0].ConfirmAlways[1] != "bitbucket_unapprove" {
		t.Fatalf("confirm_always must cover bitbucket_approve and bitbucket_unapprove: %+v", m.Contributes.Connectors)
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "config:instance_url" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: bitbucket") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"bitbucket_focus", "bitbucket_prs", "bitbucket_pr", "bitbucket_approve", "bitbucket_unapprove",
		"untrusted", "confirm_always", "runtime", "hub", "modify remote",
		"project", "repo", "author", "reviewer", "query", "filter",
		"all", "needs_review", "approved", "needs_work", "pages", "limit",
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

	var approveDesc, unapproveDesc string
	for _, item := range actionTools {
		switch item.Name {
		case "bitbucket_approve":
			approveDesc = item.Description
		case "bitbucket_unapprove":
			unapproveDesc = item.Description
		}
	}
	if approveDesc == "" || unapproveDesc == "" {
		t.Fatal("bitbucket_approve or bitbucket_unapprove missing from actionTools")
	}
	for name, desc := range map[string]string{"bitbucket_approve": approveDesc, "bitbucket_unapprove": unapproveDesc} {
		if !strings.Contains(desc, "confirm_always") || !strings.Contains(desc, "runtime") || !strings.Contains(desc, "hub") || !strings.Contains(desc, "modify remote") {
			t.Fatalf("%s description missing tier-neutral wording: %s", name, desc)
		}
		for _, unwanted := range forbidden {
			if strings.Contains(strings.ToLower(desc), strings.ToLower(unwanted)) {
				t.Fatalf("%s description keeps hardcoded approval wording %q: %s", name, unwanted, desc)
			}
		}
	}

	var focus *tool
	for i := range readTools {
		if readTools[i].Name == "bitbucket_focus" {
			focus = &readTools[i]
		}
	}
	if focus == nil {
		t.Fatal("bitbucket_focus missing from readTools")
	}
	if focus.InputSchema["additionalProperties"] != false {
		t.Fatalf("bitbucket_focus schema additionalProperties = %v, want false", focus.InputSchema["additionalProperties"])
	}
	props, _ := focus.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"project", "repo", "author", "reviewer", "query", "filter", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("bitbucket_focus schema missing property %q", key)
		}
	}
	if strings.Contains(focus.Description, "confirm_always") || strings.Contains(focus.Description, "approval prompt") {
		t.Fatalf("bitbucket_focus description suggests a write: %s", focus.Description)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"bitbucket_focus", "focus filter", "Markdown review brief", "skills/bitbucket/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded pull requests",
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
