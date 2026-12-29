package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDirectionFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		put(t, filepath.Join(dir, name), text)
	}
}

func runInit(t *testing.T, s store, dir, input string) initResult {
	t.Helper()
	v, err := s.run([]string{"init", dir}, strings.NewReader(input))
	check(t, err)
	res, ok := v.(initResult)
	if !ok {
		t.Fatalf("init result %T", v)
	}
	return res
}

func TestInitScaffoldsAndNeverOverwrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "walk")
	s := store(t.TempDir())
	res := runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk","project_id":"parks","project_name":"Parks"}`)
	if res.WorkspaceID != "walk" || res.Title != "Walk" || len(res.Created) != 5 {
		t.Fatal(res)
	}
	for _, name := range []string{directionFile, currentFile, decisionsFile, historyFile, indexFile, wipDir} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, directionFile))
	check(t, err)
	var meta pilotMeta
	check(t, json.Unmarshal(raw, &meta))
	if meta.Workspace != "walk" || meta.binding.Project != "parks" || meta.Revision != 1 {
		t.Fatal(meta)
	}

	// Customize the brief, then re-run init: existing files stay untouched.
	put(t, filepath.Join(dir, currentFile), "edited brief\n")
	res = runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk"}`)
	if len(res.Created) != 0 || len(res.Existing) != 5 {
		t.Fatal(res)
	}
	got, err := os.ReadFile(filepath.Join(dir, currentFile))
	check(t, err)
	if string(got) != "edited brief\n" {
		t.Fatalf("init overwrote CURRENT.md: %q", got)
	}

	// An init without stdin derives the ID from the directory name.
	other := filepath.Join(t.TempDir(), "my-direction")
	res = runInit(t, s, other, "")
	if res.WorkspaceID != "my-direction" {
		t.Fatal(res.WorkspaceID)
	}

	// A conflicting existing identity is refused.
	put(t, filepath.Join(dir, directionFile), `{"workspace_id":"other"}`)
	if _, err := s.run([]string{"init", dir}, strings.NewReader(`{"workspace_id":"walk"}`)); err == nil {
		t.Fatal("init adopted a different existing workspace id")
	}
}

func TestSyncIdempotentMergeAndImportCompatibility(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "walk")
	s := store(t.TempDir())
	runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk"}`)
	writeDirectionFiles(t, dir, map[string]string{
		currentFile: "First brief.\n",
		decisionsFile: `# Decisions
| id | decision | status | reason | supersedes_id |
| --- | --- | --- | --- | --- |
| route | River path | confirmed | Less traffic | |
`,
		indexFile: `| id | summary | source | status | date |
| --- | --- | --- | --- | --- |
| map | Trail map | brochure | ready | 2026-02-01 |
`,
	})
	first, err := s.syncDir(dir)
	check(t, err)
	if !first.Changed || first.Decisions != 1 || first.Artifacts != 1 {
		t.Fatal(first)
	}
	w := load(t, s, "walk")
	if w.Current != "First brief.\n" || w.find("route") == nil || w.Index[0].Source != "brochure" {
		t.Fatal(w)
	}

	dirPath, err := s.dir("walk")
	check(t, err)
	file := filepath.Join(dirPath, "workspace.json")
	before, err := os.Stat(file)
	check(t, err)
	second, err := s.syncDir(dir)
	check(t, err)
	if second.Changed {
		t.Fatalf("identical sync changed state: %+v", second)
	}
	after, err := os.Stat(file)
	check(t, err)
	if !os.SameFile(before, after) {
		t.Fatal("no-op sync rewrote workspace.json")
	}

	// In-place edits merge cleanly.
	writeDirectionFiles(t, dir, map[string]string{
		currentFile: "Second brief.\n",
		decisionsFile: `| id | decision | status | reason | supersedes_id |
| route | River path v2 | confirmed | Quieter | |
| plan | Plan the crossing | proposed | Pending | |
`,
		indexFile: `| id | summary | source | status | date |
| map | Trail map v2 | brochure | ready | 2026-02-02 |
| guide | Field guide | notes | imported | 2026-02-03 |
`,
	})
	third, err := s.syncDir(dir)
	check(t, err)
	if !third.Changed {
		t.Fatal("edit sync did not change state")
	}
	w = load(t, s, "walk")
	if w.Current != "Second brief.\n" || w.find("route").Text != "River path v2" || w.find("plan").Status != "proposed" ||
		len(w.Decisions) != 2 || len(w.Index) != 2 || w.Index[0].Summary != "Trail map v2" {
		t.Fatal(w)
	}
	// Sync is again a no-op on unchanged files.
	fourth, err := s.syncDir(dir)
	check(t, err)
	if fourth.Changed {
		t.Fatalf("second identical sync changed state: %+v", fourth)
	}

	// Import stays the one-shot importer: equivalent files are accepted
	// without a write, but later edits are refused as before.
	ids, err := s.importPilot(dir)
	check(t, err)
	if strings.Join(ids, ",") != "walk" {
		t.Fatal(ids)
	}
	put(t, filepath.Join(dir, currentFile), "Changed after import digest.\n")
	if _, err = s.importPilot(dir); err == nil {
		t.Fatal("import accepted modified files after sync")
	}
}

func TestSyncPreservesPrivateRecordsAndRefreshesProjection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "walk")
	s := store(t.TempDir())
	runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk","project_id":"parks","project_name":"Parks"}`)
	writeDirectionFiles(t, dir, map[string]string{
		currentFile: "Shared brief v1.\n",
		decisionsFile: `| id | decision | status | reason | supersedes_id |
| route | River path | confirmed | Less traffic | |
`,
	})
	_, err := s.syncDir(dir)
	check(t, err)
	w := load(t, s, "walk")
	if w.Revision != 1 || w.Project != "parks" {
		t.Fatal(w.binding)
	}
	key := command(t, s, "publish", "walk", `{"project_id":"parks","binding_revision":1,"brief":"Shared brief v1.","decision_ids":["route"],"share_with_kb":true}`).(access)
	w = load(t, s, "walk")
	digestBefore := w.Projection.Digest

	// Store-only candidate and worker handoff survive sync.
	worker := command(t, s, "handoff", "walk", `{"scope":"crew","brief":"Crew task"}`).(access)
	check(t, s.update("walk", false, func(w *workspace) error {
		return w.submit(worker, candidate{ID: "idea", Kind: "draft", Text: "Private candidate"})
	}))

	writeDirectionFiles(t, dir, map[string]string{
		currentFile: "Shared brief v2.\n",
		decisionsFile: `| id | decision | status | reason | supersedes_id |
| route | River path v2 | confirmed | Quieter | |
`,
	})
	res, err := s.syncDir(dir)
	check(t, err)
	if !res.Changed || !res.ProjectionRefreshed {
		t.Fatalf("projection not refreshed: %+v", res)
	}
	w = load(t, s, "walk")
	if w.Projection == nil || w.Projection.Digest != digestBefore {
		t.Fatal("grant digest changed")
	}
	if w.Projection.KB == nil || *w.Projection.KB != w.publicationBinding() {
		t.Fatal("KB stamp changed")
	}
	view, err := w.read(key, true)
	check(t, err)
	if view.Brief != "Shared brief v2.\n" || len(view.Decisions) != 1 || view.Decisions[0].Text != "River path v2" {
		t.Fatal(view)
	}
	if len(w.Candidates) != 1 || len(w.Handoffs) != 1 {
		t.Fatal("private records lost")
	}
	ctx := context.Background()
	a := &app{store: s}
	raw, err := a.projectContext(ctx, json.RawMessage(`{"contribution":"`+projectionTool+`"}`))
	check(t, err)
	contextJSON := string(encoded(t, raw))
	if !strings.Contains(contextJSON, "Shared brief v2.") || !strings.Contains(contextJSON, "River path v2") ||
		strings.Contains(contextJSON, "Private candidate") {
		t.Fatal(contextJSON)
	}

	// Rebinding the project invalidates the projection and old grant.
	put(t, filepath.Join(dir, directionFile), `{"workspace_id":"walk","title":"Walk","project_id":"gardens"}`)
	_, err = s.syncDir(dir)
	check(t, err)
	w = load(t, s, "walk")
	if w.Project != "gardens" || w.Revision != 2 || w.Projection != nil {
		t.Fatal(w.binding, w.Projection)
	}
	if _, err = w.read(key, true); err == nil {
		t.Fatal("stale projection grant accepted after rebind")
	}
}

func TestSyncPersistsProjectionBriefRefreshWithoutCurrentChange(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "walk")
	s := store(t.TempDir())
	runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk","project_id":"parks","project_name":"Parks"}`)
	writeDirectionFiles(t, dir, map[string]string{
		currentFile: "Current brief.\n",
	})
	if _, err := s.syncDir(dir); err != nil {
		t.Fatal(err)
	}
	// A curated publish brief differs from the live CURRENT.md.
	command(t, s, "publish", "walk", `{"project_id":"parks","binding_revision":1,"brief":"Curated summary.","share_with_kb":true}`)
	w := load(t, s, "walk")
	if w.Projection == nil || w.Projection.Brief != "Curated summary." {
		t.Fatalf("publish did not store the curated brief: %+v", w.Projection)
	}

	// CURRENT.md already matches w.Current; only the stale projection brief
	// changes, but the refresh must still be persisted and reported.
	res, err := s.syncDir(dir)
	check(t, err)
	if !res.Changed || !res.ProjectionRefreshed {
		t.Fatalf("projection-only refresh not reported: %+v", res)
	}
	w = load(t, s, "walk")
	if w.Projection == nil || w.Projection.Brief != "Current brief.\n" {
		t.Fatalf("refreshed brief was not persisted: %+v", w.Projection)
	}

	// The refresh is idempotent and writes nothing on the next sync.
	again, err := s.syncDir(dir)
	check(t, err)
	if again.Changed || again.ProjectionRefreshed {
		t.Fatalf("refresh was not idempotent: %+v", again)
	}
}

func TestInitValidatesStableWorkspaceIDFirst(t *testing.T) {
	s := store(t.TempDir())
	dir := filepath.Join(t.TempDir(), "walk")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	// Distinct stable and legacy workspace identifiers in one file.
	put(t, filepath.Join(dir, directionFile), `{"stable_workspace_id":"stable-id","workspace_id":"legacy-id","title":"Walk"}`)
	res := runInit(t, s, dir, `{"workspace_id":"stable-id","title":"Walk"}`)
	if res.WorkspaceID != "stable-id" {
		t.Fatal(res)
	}

	other := filepath.Join(t.TempDir(), "walk2")
	if err := os.MkdirAll(other, 0755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(other, directionFile), `{"stable_workspace_id":"stable-id","workspace_id":"legacy-id"}`)
	if _, err := s.run([]string{"init", other}, strings.NewReader(`{"workspace_id":"legacy-id"}`)); err == nil {
		t.Fatal("init accepted the legacy workspace_id while stable_workspace_id differs")
	}
}

func TestSyncAncestorProjectsMappingWithNestedDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "team", "walk")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	s := store(t.TempDir())
	runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk"}`)
	// The mapping lives above the direction directory; its folder value and
	// the parsePilot lookup both use slash paths (filepath.ToSlash).
	put(t, filepath.Join(root, "projects.json"), `[
  {"stable_workspace_id":"walk","project_id":"parks","project_name":"Parks","folder":"team/walk"}
]`)
	writeDirectionFiles(t, dir, map[string]string{
		currentFile: "Nested brief.\n",
	})
	res, err := s.syncDir(dir)
	check(t, err)
	if !res.Changed || res.WorkspaceID != "walk" {
		t.Fatalf("nested sync result: %+v", res)
	}
	w := load(t, s, "walk")
	if w.Project != "parks" || w.Name != "Parks" || w.Revision != 1 {
		t.Fatalf("ancestor mapping was not applied: %+v", w.binding)
	}
}

func TestWipIsNeverIngestedOrLeaked(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "walk")
	s := store(t.TempDir())
	runInit(t, s, dir, `{"workspace_id":"walk","title":"Walk","project_id":"parks"}`)
	marker := "WIP-SECRET-marker"
	writeDirectionFiles(t, dir, map[string]string{
		currentFile:          "Real brief.\n",
		"wip/notes.txt":      marker,
		"wip/CURRENT.md":     marker,
		"wip/direction.json": `{"workspace_id":"wip-evil","title":"Scratch"}`,
		"wip/task/script.sh": "# " + marker + "\n",
	})
	_, err := s.syncDir(dir)
	check(t, err)
	w := load(t, s, "walk")
	if strings.Contains(w.Current, marker) || w.find("wip-evil") != nil {
		t.Fatal("wip content ingested")
	}
	ids, err := s.importPilot(dir)
	check(t, err)
	if strings.Join(ids, ",") != "walk" {
		t.Fatalf("import ingested wip direction: %v", ids)
	}

	// Publish and gather every outward view.
	handoff := command(t, s, "handoff", "walk", `{"scope":"crew","brief":"Handoff brief"}`).(access)
	key := command(t, s, "publish", "walk", `{"project_id":"parks","binding_revision":1,"brief":"Public brief","share_with_kb":true}`).(access)
	w = load(t, s, "walk")
	readBrief, err := w.read(handoff, false)
	check(t, err)
	readProjection, err := w.read(key, true)
	check(t, err)
	a := &app{store: s}
	contextRaw, err := a.projectContext(context.Background(), json.RawMessage(`{"contribution":"`+projectionTool+`"}`))
	check(t, err)
	peers, err := a.projectPeers(context.Background(), "parks", "")
	check(t, err)

	for name, blob := range map[string]string{
		"handoff":    string(encoded(t, readBrief)),
		"projection": string(encoded(t, readProjection)),
		"context":    string(encoded(t, contextRaw)),
		"peers":      string(encoded(t, peers)),
	} {
		if strings.Contains(blob, marker) || strings.Contains(blob, dir) || strings.Contains(blob, "wip/") {
			t.Fatalf("%s leaked wip/path data: %s", name, blob)
		}
	}
}
