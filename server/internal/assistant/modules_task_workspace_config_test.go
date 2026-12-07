package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

func enableTaskWorkspaceConfig(t *testing.T, st Store) {
	t.Helper()
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), modulesKey, ModuleSwitch{Enabled: []string{taskWorkspaceID}}); err != nil {
		t.Fatal(err)
	}
}

func TestTaskWorkspaceRouteScopes(t *testing.T) {
	st := &memStore{}
	off := taskWorkspaceEnv(t, st)
	enableTaskWorkspaceConfig(t, st)
	on := taskWorkspaceEnv(t, st)
	compiled := taskWorkspaceCompiled()
	if compiled {
		t.Run("retired repository routes", func(t *testing.T) {
			registered := on.s.Routes()
			for _, pattern := range []string{
				"GET /repositories",
				"GET /repositories/{id}",
				"GET /repositories/providers",
				"POST /repositories/preview",
				"POST /repositories",
				"PUT /repositories/{id}",
				"DELETE /repositories/{id}",
				"POST /repositories/{id}/restore",
			} {
				method, suffix, _ := strings.Cut(pattern, " ")
				fullPattern := method + " " + taskWorkspacePrefix + suffix
				if slices.Contains(registered, fullPattern) || slices.Contains(assistantwire.Routes, fullPattern) {
					t.Errorf("%s is still registered", fullPattern)
				}
				path := taskWorkspacePrefix + strings.ReplaceAll(suffix, "{id}", "repo_example")
				if w := on.do(method, path+"?manager=assistant", "{}"); w.Code != http.StatusNotFound {
					t.Errorf("%s %s = %d %s, want 404", method, path, w.Code, w.Body)
				}
			}
		})
	}
	for _, pattern := range assistantwire.Routes {
		method, path, _ := strings.Cut(pattern, " ")
		suffix, ok := strings.CutPrefix(path, taskWorkspacePrefix)
		if !ok || slices.Contains([]string{"/board", "/history", "/health", "/capabilities"}, suffix) {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			path := strings.NewReplacer("{id}", "example", "{task_id}", "example").Replace(path)
			check := func(e *todoEnv, role, target, query string, want int) {
				t.Helper()
				r := httptest.NewRequest(method, path+query, strings.NewReader("{}"))
				r.Header.Set(RoleHeader, role)
				r.Header.Set(assistantwire.ManagerHeader, target)
				w := httptest.NewRecorder()
				e.s.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("role %s, target %s, query %s: %d %s, want %d", role, target, query, w.Code, w.Body, want)
				}
			}
			check(off, roleFull, "assistant", "", http.StatusNotFound)
			if !compiled {
				check(on, roleFull, "assistant", "", http.StatusNotFound)
				return
			}
			for _, role := range []string{roleExtension, "answer", "scoped"} {
				check(on, role, "assistant", "", http.StatusForbidden)
			}
			check(on, roleFull, "other", "", http.StatusForbidden)
			check(on, roleFull, "assistant", "?manager=other", http.StatusBadRequest)
			if method != http.MethodGet {
				check(on, roleFull, "", "", http.StatusBadRequest)
			}
		})
	}
}

func workspaceConfigJSON[T any](t *testing.T, e *todoEnv, method, path, body string) T {
	t.Helper()
	w := e.must(method, path, body)
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

func TestTaskWorkspaceConfigUsesTheExistingStoresPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("task-workspace is excluded from this build")
	}
	st := repositorystore.New(todoTestDB(t))
	enableTaskWorkspaceConfig(t, st)
	f := newFakeHub().withMachine()
	f.hello.KB = &KBSettings{}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t),
		KB: &knowledge.Options{Dir: t.TempDir()}, ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf)}))
	t.Cleanup(s.knowledge.End)
	e := &todoEnv{t: t, s: s, f: f}
	const target = "?manager=assistant"

	if _, err := kbEng(t, s).Apply(kb.KindProject, "release", kb.Update{Name: "Release", Kind: "long"}); err != nil {
		t.Fatal(err)
	}
	type directionReply struct {
		Direction modapi.WorkspaceDirection
	}
	const directions = taskWorkspacePrefix + "/directions"
	dir := workspaceConfigJSON[directionReply](t, e, "POST", directions+target, `{"name":"Release parity","project":"release"}`).Direction
	if !dir.External || dir.ID == "" || dir.Project != "release" {
		t.Fatalf("new direction = %+v", dir)
	}
	dirPath := directions + "/" + string(dir.ID)
	e.must("PUT", dirPath+"/name"+target, `{"name":"Release review"}`)
	notes := workspaceConfigJSON[modapi.WorkspaceDirectionNotes](t, e, "PUT", dirPath+"/notes"+target,
		`{"notes":"Check the evidence.","notes_at":null}`)
	if notes.NotesAt == nil || notes.Notes != "Check the evidence." {
		t.Fatalf("notes = %+v", notes)
	}
	if w := e.do("PUT", dirPath+"/notes"+target, `{"notes":"Stale edit","notes_at":null}`); w.Code != 409 || !strings.Contains(w.Body.String(), "Check the evidence.") {
		t.Fatalf("stale notes = %d %s", w.Code, w.Body)
	}
	j, err := json.Marshal(modapi.WorkspaceDirectionNotes{Notes: "Updated through compatibility.", NotesAt: notes.NotesAt})
	if err != nil {
		t.Fatal(err)
	}
	e.must("PUT", "/api/v1/assistant/directions/"+string(dir.ID)+"/notes", string(j))
	saved := workspaceConfigJSON[directionReply](t, e, "GET", dirPath+target, "").Direction
	if saved.Name != "Release review" || saved.Notes != "Updated through compatibility." {
		t.Fatalf("edited direction = %+v", saved)
	}
	j, err = json.Marshal(modapi.WorkspaceDirectionNotes{Notes: "", NotesAt: saved.NotesAt})
	if err != nil {
		t.Fatal(err)
	}
	if cleared := workspaceConfigJSON[modapi.WorkspaceDirectionNotes](t, e, "PUT", dirPath+"/notes"+target, string(j)); cleared.Notes != "" || cleared.NotesAt != nil {
		t.Fatalf("cleared notes = %+v", cleared)
	}
	if w := e.must("GET", "/api/v1/assistant/leaders", ""); !strings.Contains(w.Body.String(), string(dir.ID)) {
		t.Fatal("module direction is missing from the legacy list")
	}
	if w := e.must("POST", dirPath+"/end"+target, ""); !strings.Contains(w.Body.String(), `"ended":true`) {
		t.Fatalf("end direction = %s", w.Body)
	}

	const profiles = taskWorkspacePrefix + "/workspace-profiles" + target
	profile := workspaceConfigJSON[modapi.WorkspaceProfile](t, e, "PUT", profiles,
		`{"workspace_rules":{"branch_template":"release/{task-id}","base_directory":"{home}/projects"},"task_workspace_preference":"prefer-new"}`)
	if profile.EffectiveRules.BranchTemplate != "release/{task-id}" || profile.Preference != "prefer-new" {
		t.Fatalf("edited profile = %+v", profile)
	}
	const legacy = "/api/v1/assistant" + target
	e.must("PUT", legacy, `{"workspace_rules":{"branch_template":null},"task_workspace_preference":"prefer-existing"}`)
	restarted := taskWorkspaceEnv(t, st)
	profile = workspaceConfigJSON[modapi.WorkspaceProfile](t, restarted, "GET", profiles, "")
	if profile.Rules.BaseDirectory != "{home}/projects" || profile.Rules.BranchTemplate != "" ||
		profile.EffectiveRules.BranchTemplate != profile.SystemDefaults.BranchTemplate || profile.Preference != "prefer-existing" {
		t.Fatalf("compatibility profile after restart = %+v", profile)
	}
}

func TestTaskWorkspaceAttentionPrefsPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("task-workspace is excluded from this build")
	}
	database := todoTestDB(t)
	st := repositorystore.New(database)
	ctx := t.Context()
	if err := st.PutSetting(ctx, settingsKey, map[string]any{
		"tasks_kernel": true, "todos_v2_digest_window_minutes": 30,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Enabled: []string{taskWorkspaceID}}); err != nil {
		t.Fatal(err)
	}
	const prefs = taskWorkspacePrefix + "/attention-prefs?manager=assistant"
	const legacy = "/api/v1/assistant?manager=assistant"
	e := taskWorkspaceEnv(t, st)
	digest := func(e *todoEnv, method, path, body, field string, want int) {
		t.Helper()
		w := e.must(method, path, body)
		var out map[string]json.RawMessage
		var got int
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out[field], &got); err != nil || got != want {
			t.Fatalf("%s %s returned %s, want %s=%d (%v)", method, path, w.Body, field, want, err)
		}
	}
	readRow := func() (int, error) {
		var minutes int
		err := database.QueryRow(ctx, `SELECT digest_window_minutes FROM tw_attention_prefs WHERE singleton`).Scan(&minutes)
		return minutes, err
	}
	digest(e, "GET", prefs, "", "digest_window_minutes", 30)
	for _, body := range []string{`{}`, `{"digest_window_minutes":null}`, `{"digest_window_minutes":45}`,
		`{"digest_window_minutes":60,"manager":"other"}`, `{"digest_window_minutes":60}{}`} {
		if w := e.do("PUT", prefs, body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid preference %s: %d %s", body, w.Code, w.Body)
		}
	}
	if _, err := readRow(); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read and invalid writes must leave the table empty, got %v", err)
	}
	digest(e, "PUT", prefs, `{"digest_window_minutes":60}`, "digest_window_minutes", 60)
	if got, err := readRow(); err != nil || got != 60 {
		t.Fatalf("workspace preference row = %d, %v", got, err)
	}
	digest(e, "GET", legacy, "", "todos_v2_digest_window_minutes", 60)

	if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: []string{taskWorkspaceID}}); err != nil {
		t.Fatal(err)
	}
	off := taskWorkspaceEnv(t, st)
	if w := off.do("GET", prefs, ""); w.Code != http.StatusNotFound {
		t.Fatalf("module off: %d %s", w.Code, w.Body)
	}
	digest(off, "GET", legacy, "", "todos_v2_digest_window_minutes", 60)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	off.s.setTodosV2AttentionClock(func() time.Time { return now })
	level := func(session string) string {
		n := Notification{Kind: "todo", SessionID: session, Level: assistantwire.LevelP1}
		off.s.applyTodosV2PushAttention(ctx, &n)
		return n.Level
	}
	if got := level("burst"); got != assistantwire.LevelP1 {
		t.Fatalf("first routine notification = %v", got)
	}
	now = now.Add(45 * time.Minute)
	if got := level("burst"); got != assistantwire.LevelP2 {
		t.Fatalf("saved 60-minute window did not apply while the module was off: %v", got)
	}
	digest(off, "PUT", legacy, `{"todos_v2_digest_window_minutes":0,"todos_v2_quiet_hours":"23:00-01:00"}`,
		"todos_v2_digest_window_minutes", 0)
	if got, err := readRow(); err != nil || got != 0 {
		t.Fatalf("compatibility write must update the same row, got %d, %v", got, err)
	}
	if got := level("burst"); got != assistantwire.LevelP1 {
		t.Fatalf("setting the digest to zero left the gate active: %v", got)
	}
	var persisted Settings
	if _, err := st.Setting(ctx, settingsKey, &persisted); err != nil ||
		persisted.todosV2DigestWindowMinutes() != 30 || persisted.TodosV2QuietHours != "23:00-01:00" {
		t.Fatalf("digest write changed the legacy value or lost the other setting: %+v (%v)", persisted, err)
	}
}
