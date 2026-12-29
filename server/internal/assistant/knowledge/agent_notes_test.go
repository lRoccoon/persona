package knowledge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentKnowledgePublicationSearch(t *testing.T) {
	c := newKBService(t, newFakeHub())
	archive := c.Dir()
	var typed, background bool
	call := func(t *testing.T, name string, args map[string]string) proto.ToolResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return c.AgentKnowledgeCall(t.Context(), name, raw, typed, background, nil)
	}
	resultText := func(result proto.ToolResult) string { return result.Content[0].Text }
	write := platformtest.ArchiveWriter(archive)

	const query = "synthesis"
	const project = "projects/other-project/agent-notes.md"
	const emptySearch = `{"paths":[],"truncated":false}`
	find := func(t *testing.T, args map[string]string) proto.ToolResult {
		return call(t, assistantwire.KBAgentSearch, args)
	}
	read := func(t *testing.T, path string) proto.ToolResult {
		return call(t, assistantwire.KBAgentRead, map[string]string{"path": path})
	}

	t.Run("private by default", func(t *testing.T) {
		const private = "synthesis private source"
		for _, path := range []string{
			"projects/other-project/summary.md", "projects/other-project/log.md",
			"projects/other-project/meta.json", "projects/other-project/memory.jsonl",
			"topics/release-practices/summary.md", "topics/release-practices/points.json",
			"projects/unshared/agent-notes.md.bak", "projects/.trash/agent-notes.md",
			"chats/source/agent-notes.md", "mail/source/agent-notes.md", "recordings/source/agent-notes.md",
			"people/source/agent-notes.md", "docs/source/agent-notes.md", "other/source/agent-notes.md",
		} {
			write(t, path, private)
			if !read(t, path).IsError {
				t.Errorf("read exposed %s", path)
			}
		}
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query}), emptySearch)
		for _, scope := range []string{"chats", "mail", "recordings", "people", "docs", "other"} {
			if !find(t, map[string]string{"query": query, "scope": scope}).IsError {
				t.Errorf("search accepted disallowed scope %s", scope)
			}
		}
	})

	t.Run("background opt-in and archive boundary", func(t *testing.T) {
		write(t, project, "# Synthetic synthesis")
		write(t, "projects/other-project/meta.json", `{"slug":"other-project"}`)
		write(t, "topics/release-practices/meta.json", `{"slug":"release-practices"}`)
		for _, path := range []string{"chats", "people", "mail", "recordings"} {
			write(t, path+"/fixture/summary.md", "synthesis private "+path)
		}
		write(t, "projects/linked/keep.md", "placeholder")
		if err := os.Symlink(filepath.Join(archive, "chats/fixture/summary.md"), filepath.Join(archive, "projects/linked/summary.md")); err != nil && runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		defer os.Remove(filepath.Join(archive, project))
		const legacy = `{"paths":["` + project + `"],"truncated":false}`
		typed, background = false, false
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query}), legacy)
		typed = true
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query}), `{"paths":["`+project+`"],"truncated":false,"results":[{"path":"`+project+`","kind":"rule"}]}`)
		typed, background = true, true
		out := find(t, map[string]string{"query": query})
		var result struct {
			Results []struct {
				Path      string
				Kind      string
				Text      string
				UpdatedAt string `json:"updated_at"`
				Note      string
			}
		}
		if out.IsError || json.Unmarshal([]byte(resultText(out)), &result) != nil || len(result.Results) != 3 {
			t.Fatalf("expected a rule and two summaries, got %s", resultText(out))
		}
		for i, path := range []string{project, "projects/other-project/summary.md", "topics/release-practices/summary.md"} {
			row := result.Results[i]
			if row.Path != path || i == 0 && row.Kind != "rule" ||
				i != 0 && (row.Kind != "background" || row.UpdatedAt == "" || row.Text != "synthesis private source" || row.Note == "") {
				t.Errorf("unexpected result %d: %+v", i, row)
			}
		}
		if !read(t, "topics/release-practices/summary.md").IsError {
			t.Fatal("background setting opened a direct summary read")
		}
		typed, background = false, false
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query}), legacy)
	})

	t.Run("read paths and revocation", func(t *testing.T) {
		projectNote := write(t, project, "# Example rule")
		for _, path := range []string{
			"projects/../chats/source/agent-notes.md", "projects/other-project/../other-project/agent-notes.md",
			"projects//other-project/agent-notes.md", `projects\other-project\agent-notes.md`,
			"/" + project, "projects/%2e%2e/agent-notes.md",
		} {
			if !read(t, path).IsError {
				t.Errorf("read accepted non-canonical path %q", path)
			}
		}

		if err := os.Remove(projectNote); err != nil {
			t.Fatal(err)
		}
		if !read(t, project).IsError {
			t.Error("removed note remained readable")
		}
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "scope": "projects"}), emptySearch)
	})

	t.Run("links do not publish source content", func(t *testing.T) {
		source := filepath.Join(archive, "recordings", "source", "agent-notes.md")
		noteDir := filepath.Join(archive, "projects", "linked-file")
		if err := os.Mkdir(noteDir, 0700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(noteDir, "agent-notes.md")
		if err := os.Link(source, link); err != nil {
			t.Fatal(err)
		}
		if !read(t, "projects/linked-file/agent-notes.md").IsError {
			t.Error("read followed a hard link to a recording")
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, link); err == nil {
			if !read(t, "projects/linked-file/agent-notes.md").IsError {
				t.Error("read followed a symlink to a recording")
			}
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		entry := filepath.Join(archive, "projects", "linked-directory")
		if err := os.Symlink(filepath.Dir(source), entry); err == nil {
			if !read(t, "projects/linked-directory/agent-notes.md").IsError {
				t.Error("read followed a linked directory to a recording")
			}
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "scope": "projects"}), emptySearch)
	})

	t.Run("note has a size bound", func(t *testing.T) {
		write(t, project, strings.Repeat(query, 16*1024))
		if !read(t, project).IsError {
			t.Error("oversized note was read")
		}
		platformtest.AssertToolText(t, find(t, map[string]string{"query": query, "scope": "projects"}), emptySearch)
	})
}

func TestAppendAgentNotesCarriesTheTaskProjectNote(t *testing.T) {
	c := newKBService(t, newFakeHub())
	for path, text := range map[string]string{
		"projects/billing/agent-notes.md": "# Billing\nRun the ledger fixtures.",
		"projects/other/agent-notes.md":   "# Other\nIndex-only content.",
	} {
		file := filepath.Join(c.Dir(), filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prompt := c.AppendAgentNotes(t.Context(), assistantwire.Device{ID: "box"}, "", "billing", nil, 8192, time.Second, "Check the build")
	if !strings.Contains(prompt, "Run the ledger fixtures.") || strings.Contains(prompt, "Index-only content.") ||
		!strings.Contains(prompt, "projects/other/agent-notes.md") || !strings.Contains(prompt, "persona_tools_search") {
		t.Fatalf("the task project's note was not carried in full:\n%s", prompt)
	}
	if prompt := c.AppendAgentNotes(t.Context(), assistantwire.Device{ID: "box"}, "", "", nil, 8192, time.Second, "Check the build"); strings.Contains(prompt, "Run the ledger fixtures.") {
		t.Fatalf("a task without a project carried the billing note:\n%s", prompt)
	}
}

func TestAgentKnowledgeMemoryScopes(t *testing.T) {
	c := newKBService(t, newFakeHub())
	write := platformtest.ArchiveWriter(c.Dir())
	write(t, "projects/demo/agent-notes.md", "Example rule")
	write(t, "projects/demo/meta.json", `{"slug":"demo"}`)
	write(t, "projects/demo/summary.md", "Example summary")
	calls := 0
	available := false
	search := func(_ context.Context, q string) ([]assistantwire.KBAgentMatch, string, bool) {
		calls++
		if !available {
			return nil, "unavailable", false
		}
		return []assistantwire.KBAgentMatch{{ID: "item", Kind: "memory", Text: "Example memory", Note: "Reference only"}}, "ok", false
	}
	call := func(scope string, m MemorySearch) string {
		raw, _ := json.Marshal(map[string]string{"query": "Example", "scope": scope})
		got := c.AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, raw, true, true, m)
		if got.IsError {
			t.Fatal(got)
		}
		return got.Content[0].Text
	}
	legacy := c.AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, json.RawMessage(`{"query":"Example"}`), false, false, search)
	platformtest.AssertToolText(t, legacy, `{"paths":["projects/demo/agent-notes.md"],"truncated":false,"memory_status":"unavailable"}`)
	base := call("", nil)
	degraded := call("", search)
	if strings.Replace(degraded, `"memory_status":"unavailable",`, "", 1) != base || degraded == base {
		t.Fatal(degraded)
	}
	available = true
	mixed := call("", search)
	if !(strings.Index(mixed, `"kind":"rule"`) >= 0 && strings.Index(mixed, `"kind":"rule"`) < strings.Index(mixed, `"kind":"memory"`) && strings.Index(mixed, `"kind":"memory"`) < strings.Index(mixed, `"kind":"background"`)) {
		t.Fatal(mixed)
	}
	if got := call("memory", search); !strings.Contains(got, `"memory_status":"ok"`) || strings.Contains(got, "projects/") {
		t.Fatal(got)
	}
	for _, scope := range []string{"projects", "topics"} {
		if strings.Contains(call(scope, search), "memory") {
			t.Fatal(scope)
		}
	}
	if got := c.AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, json.RawMessage(`{"scope":"memory","query":"Example"}`), true, true, nil); !got.IsError {
		t.Fatal(got)
	}
	for _, key := range []string{"project", "space", "visibility", "includeAssistantOnly"} {
		raw := json.RawMessage(`{"query":"example","` + key + `":"override"}`)
		if !c.AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, raw, true, true, search).IsError {
			t.Fatal(key)
		}
	}
	if calls != 4 {
		t.Fatalf("%d reads", calls)
	}
	raw, _ := json.Marshal(map[string]string{"query": strings.Repeat("Example ", 40), "scope": "memory"})
	if got := c.AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, raw, true, true, search); got.IsError || !strings.Contains(got.Content[0].Text, "Example memory") {
		t.Fatal("long memory query rejected")
	}

}
