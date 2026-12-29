package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type workspaceSource struct {
	rows []kbwire.WorkspacePublication
	err  error
}

func (s workspaceSource) WorkspacePublications(context.Context) ([]kbwire.WorkspacePublication, error) {
	return s.rows, s.err
}

func mustWorkspaceID(t *testing.T, raw string) kbwire.WorkspaceID {
	t.Helper()
	id, err := kbwire.ParseWorkspaceID(raw)
	if err != nil {
		t.Fatalf("ParseWorkspaceID(%q): %v", raw, err)
	}
	return id
}

func mustProjectID(t *testing.T, raw string) kbwire.ProjectID {
	t.Helper()
	id, err := kbwire.ParseProjectID(raw)
	if err != nil {
		t.Fatalf("ParseProjectID(%q): %v", raw, err)
	}
	return id
}

func publication(t *testing.T, id string) kbwire.WorkspacePublication {
	t.Helper()
	return publicationForProject(t, id, "park")
}

func publicationForProject(t *testing.T, id, project string) kbwire.WorkspacePublication {
	t.Helper()
	b := kbwire.WorkspaceBinding{WorkspaceID: mustWorkspaceID(t, id), ProjectID: mustProjectID(t, project), BindingRevision: 3}
	return kbwire.WorkspacePublication{Binding: b, Published: b, Authorized: true, Brief: "Brief " + id,
		Decisions: []kbwire.WorkspaceDecision{{Text: "Take the trail", Status: "confirmed"}, {Text: "private proposal", Status: "proposed"}, {Text: "private previous", Status: "superseded"}},
		Artifacts: []kbwire.WorkspaceArtifact{{Summary: "Map", Public: true}, {Summary: "private draft"}}}
}

func TestWorkspaceProjectionFiltersAndOrders(t *testing.T) {
	first, last := publication(t, "east"), publication(t, "west")
	lake := mustProjectID(t, "lake")
	elsewhere := mustWorkspaceID(t, "elsewhere")
	rows := []kbwire.WorkspacePublication{last, first}
	for id, mutate := range map[string]func(*kbwire.WorkspacePublication){
		"unapproved": func(p *kbwire.WorkspacePublication) { p.Authorized = false },
		"rebound":    func(p *kbwire.WorkspacePublication) { p.Binding.ProjectID = lake },
		"wrong":      func(p *kbwire.WorkspacePublication) { p.Published.ProjectID = lake },
		"other":      func(p *kbwire.WorkspacePublication) { p.Binding.ProjectID = lake; p.Published = p.Binding },
		"stale":      func(p *kbwire.WorkspacePublication) { p.Published.BindingRevision-- },
		"missing":    func(p *kbwire.WorkspacePublication) { p.Binding.BindingRevision = 0; p.Published = p.Binding },
		"swapped":    func(p *kbwire.WorkspacePublication) { p.Published.WorkspaceID = elsewhere },
		"zero-ws": func(p *kbwire.WorkspacePublication) {
			p.Binding.WorkspaceID = kbwire.WorkspaceID{}
			p.Published = p.Binding
		},
		"empty": func(p *kbwire.WorkspacePublication) { p.Brief = " " },
	} {
		row := publication(t, id)
		mutate(&row)
		rows = append(rows, row)
	}
	rows = append(rows, publication(t, "duplicate"), publication(t, "duplicate"))
	src := workspaceSource{rows: rows}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			got := projectContext(t.Context(), src, "park")
			if len(got) != 2 || got[0].WorkspaceID.String() != "east" || got[1].WorkspaceID.String() != "west" ||
				!slices.Equal(got[0].Decisions, []string{"Take the trail"}) || !slices.Equal(got[1].Artifacts, []string{"Map"}) {
				t.Errorf("unexpected projection: %+v", got)
				return
			}
			got[0].Decisions[0] = "changed"
		})
	}
	wg.Wait()
	if rows[0].Binding != last.Binding || rows[1].Decisions[0].Text != "Take the trail" {
		t.Fatal("provider snapshot mutated")
	}
}

type countingWorkspaceSource struct {
	rows  []kbwire.WorkspacePublication
	calls int
}

func (s *countingWorkspaceSource) WorkspacePublications(context.Context) ([]kbwire.WorkspacePublication, error) {
	s.calls++
	return s.rows, nil
}

func TestWorkspaceProjectionCanonicalProjectIDs(t *testing.T) {
	for _, slug := range []string{"persona-2-0-发布", "team..archive"} {
		if kb.SafeID(slug) != slug {
			t.Fatalf("test slug %q is not SafeID-canonical (%q)", slug, kb.SafeID(slug))
		}
		src := workspaceSource{rows: []kbwire.WorkspacePublication{publicationForProject(t, "east", slug)}}
		got := projectContext(t.Context(), src, slug)
		if len(got) != 1 || got[0].ProjectID.String() != slug {
			t.Fatalf("slug %q projection = %+v", slug, got)
		}
	}
	src := &countingWorkspaceSource{rows: []kbwire.WorkspacePublication{publication(t, "east")}}
	for _, bad := range []string{"", " ", " park", "park ", "../park", "a/b", "."} {
		if got := projectContext(t.Context(), src, bad); len(got) != 0 {
			t.Fatalf("invalid project %q returned %+v", bad, got)
		}
	}
	if src.calls != 0 {
		t.Fatalf("invalid project IDs should not invoke provider, got %d calls", src.calls)
	}
}

func TestWorkspaceProjectDetail(t *testing.T) {
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	if _, err := e.ApplyUser(kb.KindProject, "park", kb.UserUpdate{Update: kb.Update{Log: "Park"}}); err != nil {
		t.Fatal(err)
	}
	read := func(role string) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/kb/projects/park", nil)
		r.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		serveHTTP(s, w, r)
		if w.Code != 200 {
			t.Fatalf("detail %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	base := read("full")
	if strings.Contains(base, "workspace_context") {
		t.Fatal("absent provider emitted field")
	}
	src := workspaceSource{rows: []kbwire.WorkspacePublication{publication(t, "west"), publication(t, "east")}}
	s.BindExtensions(src)
	raw := read("full")
	var response struct {
		Detail kbwire.ProjectDetail `json:"detail"`
	}
	if err := json.Unmarshal([]byte(raw), &response); err != nil {
		t.Fatal(err)
	}
	if response.Detail.Detail == nil || response.Detail.ID != "park" {
		t.Fatal("missing historical project detail")
	}
	shared, err := json.Marshal(response.Detail.Detail)
	if err != nil || strings.Contains(string(shared), "workspace_context") {
		t.Fatalf("extension detail must omit workspace context: %v", err)
	}
	rows := response.Detail.WorkspaceContext
	if len(rows) != 2 || rows[0].WorkspaceID.String() != "east" || rows[1].Brief != "Brief west" || rows[0].BindingRevision != 3 || strings.Contains(raw, "private") || strings.Contains(raw, "authorized") {
		t.Fatalf("detail: %s", raw)
	}
	for _, role := range []string{"answer", roleExtension} {
		if strings.Contains(read(role), "workspace_context") {
			t.Fatalf("visible to %s", role)
		}
	}
	src.rows[0].Authorized = false
	src.rows[1].Binding.BindingRevision++
	if got := read("full"); got != base {
		t.Fatalf("revocation changed historical payload: %s", got)
	}
}

func TestWorkspaceKBGetBudgetAndHistory(t *testing.T) {
	e := newChatDayTestEngine(t)
	if _, err := e.ApplyUser(kb.KindProject, "park", kb.UserUpdate{Update: kb.Update{Log: "Park"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(kb.KindProject, "park", strings.Repeat("Historical summary. ", 5000)); err != nil {
		t.Fatal(err)
	}
	read := func(src WorkspaceProvider, section string, n, offset int) string {
		t.Helper()
		out, err := RenderKBGetTool(t.Context(), src, e, kb.KindProject, "park", section, "", "", "", nil, 0, n, offset, false, nil, time.UTC, i18n.En, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	west := publication(t, "west")
	west.Brief += strings.Repeat("🌳", 3000)
	src := workspaceSource{rows: []kbwire.WorkspacePublication{west, publication(t, "east")}}
	for _, n := range []int{0, 1024, 40000} {
		out := read(src, "", n, 0)
		if !strings.HasPrefix(out, "workspace_context:") || !utf8.ValidString(out) || len(out) > effectiveKBGetMaxBytes(n) || EstTokens(out) > GetMaxTokens ||
			strings.Count(out, "Confirmed: Take the trail") != 2 || strings.Count(out, "Artifact: Map") != 2 ||
			!strings.Contains(out, "Brief east") || !strings.Contains(out, "Brief west") || strings.Index(out, "Brief east") >= strings.Index(out, "Brief west") || strings.Contains(out, "private") {
			t.Fatalf("budget %d (%d bytes): %.600s", n, len(out), out)
		}
		if n == 0 && strings.Index(out, "summary.md:") <= strings.Index(out, "Brief west") {
			t.Fatal("historical summary should follow current state")
		}
		if read(src, "all", n, 0) != out {
			t.Fatal("all differs from default")
		}
	}
	compact := read(nil, "compact", 0, 0)
	for _, n := range []int{0, 1024, 40000} {
		out := read(src, "compact", n, 0)
		budget := effectiveKBGetMaxBytes(n)
		start := strings.Index(out, "Path: ")
		if !strings.HasPrefix(out, "workspace_context:\n") || start < 0 || start > min(budget/4, 2048) ||
			!utf8.ValidString(out) || len(out) > budget || EstTokens(out) > GetMaxTokens ||
			!strings.Contains(out[:start], "Brief east") || !strings.Contains(out[:start], "Confirmed: Take the trail") ||
			!strings.Contains(out[start:], "meta.json (compact)") || !strings.Contains(out[start:], "log.md (latest") ||
			!strings.Contains(out[start:], "Park") || strings.Contains(out, "private") {
			t.Fatalf("compact budget %d (%d bytes): %.1200s", n, len(out), out)
		}
		if n == 0 && out[start:] != compact {
			t.Fatal("prefix changed the compact body")
		}
	}
	if got := read(src, "summary", 0, 0); got != read(nil, "summary", 0, 0) || !strings.Contains(got, "Historical summary") {
		t.Fatal("summary changed")
	}
	if read(src, "", 1024, 350) != read(nil, "", 1024, 350) {
		t.Fatal("byte offset changed")
	}
	base := read(nil, "", 0, 0)
	for _, empty := range []workspaceSource{{}, {rows: src.rows, err: errors.New("unavailable")}, {rows: []kbwire.WorkspacePublication{{Brief: "private"}}}} {
		if got := read(empty, "compact", 0, 0); got != compact {
			t.Fatal("empty provider changed compact output")
		}
		if got := read(empty, "", 0, 0); got != base {
			t.Fatal("empty provider changed output")
		}
	}
}
