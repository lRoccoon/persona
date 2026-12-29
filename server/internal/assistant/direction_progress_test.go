//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// A direction's name and the leader's own progress (#3679). All ids and names are placeholders.

// The name is told with leader.changed, once per change; the owner's PUT and the secretary's tool set it; clearing
// shows the fallback again; GET leaders lists it.
func TestDirectionNameIsToldOnce(t *testing.T) {
	e := directionEnv(t, &memStore{})
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv_main" })
	e.title("conv_lead_a", "1110 | 探索 | 你是「基建」这条线的主管（l")
	e.leaders("conv_lead_a")
	if got := e.changedNames(); len(got) != 1 || got[0].Name != "基建" {
		t.Fatalf("made: %+v", got)
	}

	putName := func(id, body, role string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/"+id+"/name", strings.NewReader(body))
		if role != "" {
			req.Header.Set(RoleHeader, role)
		}
		e.s.ServeHTTP(rec, req)
		return rec
	}
	if rec := putName("conv_lead_a", "{\"name\":\"\u57fa\u5efa\"}", ""); rec.Code != http.StatusOK {
		t.Fatalf("PUT name: %d %s", rec.Code, rec.Body)
	}
	if err := e.s.setDirectionName(context.Background(), "conv_lead_a", "", directionowner.ByUser); err != nil {
		t.Fatal(err)
	}
	if got := e.changedNames(); len(got) != 0 {
		t.Fatalf("the same name as the fallback was told again: %+v", got)
	}
	if rec := putName("conv_lead_a", "{\"name\":\"\u57fa\u5efa\u5e73\u53f0\u7ec4\"}", ""); rec.Code != http.StatusOK {
		t.Fatalf("PUT name: %d %s", rec.Code, rec.Body)
	}
	if got := e.changedNames(); len(got) != 1 || got[0].Name != "基建平台组" || got[0].Title != "1110 | 探索 | 你是「基建」这条线的主管（l" {
		t.Fatalf("named: %+v", got)
	}
	if got := e.changedNames(); len(got) != 0 {
		t.Fatalf("told again: %+v", got)
	}
	if rec := putName("conv_lead_a", `{"name":"x"}`, "readonly"); rec.Code != http.StatusForbidden {
		t.Fatalf("read-only PUT: %d", rec.Code)
	}
	if rec := putName("nope", `{"name":"x"}`, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown direction: %d", rec.Code)
	}

	// The secretary names it; a side conversation may not.
	if _, err := runJSON(t, e.s, "conv_other", "direction_name", map[string]any{"id": "conv_lead_a", "name": "Y"}); err == nil {
		t.Fatal("a side conversation named a direction")
	}
	if res, err := runJSON(t, e.s, "conv_main", "direction_name", map[string]any{"id": "conv_lead_a", "name": "基建平台"}); err != nil || !strings.Contains(res, "基建平台") {
		t.Fatalf("the secretary's name: %s %v", res, err)
	}
	if got := e.changedNames(); len(got) != 1 || got[0].Name != "基建平台" {
		t.Fatalf("renamed: %+v", got)
	}
	if d := e.s.directions().Of("conv_lead_a"); d.NameBy != directionowner.ByAssistant {
		t.Fatalf("by: %+v", d)
	}
	// Cleared: the fallback again.
	if _, err := runJSON(t, e.s, "conv_main", "direction_name", map[string]any{"id": "conv_lead_a", "name": ""}); err != nil {
		t.Fatal(err)
	}
	if got := e.changedNames(); len(got) != 1 || got[0].Name != "基建" {
		t.Fatalf("cleared: %+v", got)
	}

	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/leaders", nil))
	var out struct {
		Leaders []leaderView `json:"leaders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Leaders) != 1 || out.Leaders[0].Name != "基建" {
		t.Fatalf("listed: %s", rec.Body)
	}
}

// A leader reports its direction's progress: told as leader.report kind progress with its parts and links, kept as
// the latest on the direction; nobody else may, and an empty one is refused.
func TestLeaderProgress(t *testing.T) {
	e := directionEnv(t, &memStore{})
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv_main" })
	e.leaders("conv_lead_a")
	e.syncLeaders()
	if _, err := runJSON(t, e.s, "conv_main", "leader_progress", map[string]any{"reached": "x"}); err == nil {
		t.Fatal("the main conversation reported a direction's progress")
	}
	if _, err := runJSON(t, e.s, "conv_lead_a", "leader_progress", map[string]any{"links": []string{"https://example.com/pull/1"}}); err == nil {
		t.Fatal("an empty progress was taken")
	}
	res, err := runJSON(t, e.s, "conv_lead_a", "leader_progress", map[string]any{
		"reached": "侧栏分组上线并实测", "doing": "平板布局，卡在模拟器排队", "needs_you": "确认平板要不要双栏",
		"links": []string{"https://example.com/pull/7", "https://example.com/pull/7", " https://example.com/doc "}})
	if err != nil || !strings.Contains(res, "Reported as the supervisor") {
		t.Fatalf("progress: %s %v", res, err)
	}
	var got []assistantwire.LeaderReportEvent
	for _, ev := range e.told() {
		if ev.name == assistantwire.EventLeaderReport {
			var r assistantwire.LeaderReportEvent
			_ = json.Unmarshal(ev.raw, &r)
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("reports: %+v", got)
	}
	r := got[0]
	if r.Kind != assistantwire.LeaderProgress || r.Leader != "conv_lead_a" || r.Todo != "" || r.Reached != "侧栏分组上线并实测" ||
		r.Doing != "平板布局，卡在模拟器排队" || r.NeedsYou != "确认平板要不要双栏" || r.Link != "https://example.com/pull/7" ||
		!slices.Equal(r.Links, []string{"https://example.com/pull/7", "https://example.com/doc"}) || !strings.HasPrefix(r.ID, "lrep_") {
		t.Fatalf("report: %+v", r)
	}
	for _, want := range []string{"侧栏分组上线并实测", "卡在模拟器排队", "确认平板要不要双栏"} {
		if !strings.Contains(r.Text, want) {
			t.Fatalf("text lacks %q: %q", want, r.Text)
		}
	}
	if d := e.s.directions().Of("conv_lead_a"); d == nil || d.Progress == nil || d.Progress.Reached != "侧栏分组上线并实测" {
		t.Fatalf("kept: %+v", d)
	}
}

func TestUSM07SpaceProgress(t *testing.T) {
	e := directionEnv(t, &memStore{})
	s, ctx := e.s, t.Context()
	setSettings(t, s, func(v *Settings) { v.Main = "conv_main" })
	spaceSupervised(s, "space-alpha", "lead-space")
	if _, err := s.toolLeaderProgress(ctx, "lead-space", []byte(`{"doing":"review sample"}`)); err != nil {
		t.Fatal(err)
	}
	e.leaderTask("sample internal title", "lead-space")
	snapshot := func() string { return s.Context(ctx, ContextParams{SessionID: "conv_main"}).Text }
	if got := snapshot(); !strings.Contains(got, "space_slug=space-alpha") || !strings.Contains(got, "review sample") {
		t.Fatal(got)
	}
	dirs, _ := s.briefDirections(ctx, time.Now(), s.lang(ctx), "")
	if !slices.ContainsFunc(dirs, func(d prompts.BriefDirection) bool { return d.Scope == "space" && d.SpaceSlug == "space-alpha" }) {
		t.Fatal(dirs)
	}
	privateSpace(s, "space-alpha")
	if got := s.directionClearSnapshot(ctx, "server", "lead-space"); !strings.Contains(got, "sample internal title") {
		t.Fatal(got)
	}
	if got := s.contextSnapshot(ctx, "lead-space", false, nil); strings.Contains(got, "sample internal title") {
		t.Fatal("anonymous read exposed a private title")
	}
	if got, _ := s.contextSnapshotRev(ctx, "lead-space", false, false, false, false, "server", "lead-space", nil); !strings.Contains(got, "sample internal title") {
		t.Fatal(got)
	}
	if got := snapshot(); strings.Contains(got, "review sample") || strings.Contains(got, "sample internal title") || !strings.Contains(got, "scope=space") || !strings.Contains(got, "open=1") {
		t.Fatal(got)
	}
}

func TestLeaderProgressReportBroadcastsDirectionTree(t *testing.T) {
	st := &memStore{}
	e, ctx := directionEnv(t, st), t.Context()
	var mu sync.Mutex
	var scheduled []func()
	var unlockedOnSchedule bool
	var spaceSnapOnSchedule assistantwire.LeaderProgressSnapshot
	e.s.dtree.after = func(_ time.Duration, f func()) {
		mu.Lock()
		scheduled = append(scheduled, f)
		read := make(chan assistantwire.LeaderProgressSnapshot, 1)
		go func() {
			p, _ := e.s.directions().SpaceProgress(ctx, "space-alpha/lead-space")
			read <- p
		}()
		select {
		case spaceSnapOnSchedule = <-read:
			unlockedOnSchedule = true
		case <-time.After(2 * time.Second): // whoever scheduled still holds the reports' lock
			unlockedOnSchedule = false
		}
		mu.Unlock()
	}
	setSettings(t, e.s, func(v *Settings) { v.Main = treeMain })
	e.title("conv_lead_a", "1110 | Feature | Direction Alpha")
	e.leaders("conv_lead_a")
	spaceSupervised(e.s, "space-alpha", "lead-space")
	e.s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: e.s.settings(ctx).MachineID, SessionID: "lead-space", Space: "space-alpha"}})
	flush := func() int {
		mu.Lock()
		fns := scheduled
		scheduled = nil
		mu.Unlock()
		for _, fn := range fns {
			fn()
		}
		return len(fns)
	}
	readTree := func(query string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET tree%s: %d %s", query, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}

	e.s.directionTreeSync(ctx)
	e.s.waitSpaceBackfillScan()
	flush()
	baseEvents := e.directionsEvents()
	baseLegacy, baseModern := readTree(""), readTree("?conversation_homes=1")
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// Ordinary direction progress update broadcasts once without altering /directions/tree wire JSON.
	p1 := assistantwire.LeaderProgressSnapshot{Reached: "Phase 1 done", Doing: "Verifying metrics", Links: []string{"https://example.com/pull/10"}, At: t0}
	if _, err := e.s.leaderProgressReport(ctx, "conv_lead_a", p1); err != nil {
		t.Fatal(err)
	}
	if n := flush(); n != 1 || e.directionsEvents() != baseEvents+1 {
		t.Fatalf("ordinary progress: scheduled=%d events=%d, want 1 and %d", n, e.directionsEvents(), baseEvents+1)
	}
	if readTree("") != baseLegacy || readTree("?conversation_homes=1") != baseModern {
		t.Fatal("wire /directions/tree body changed on ordinary progress update")
	}
	if _, err := e.s.leaderProgressReport(ctx, "conv_lead_a", p1); err != nil {
		t.Fatal(err)
	}
	if flush(); e.directionsEvents() != baseEvents+1 {
		t.Fatalf("duplicate ordinary progress broadcast: got %d, want %d", e.directionsEvents(), baseEvents+1)
	}
	st.FailPuts(errors.New("write refused"))
	if _, err := e.s.leaderProgressReport(ctx, "conv_lead_a", assistantwire.LeaderProgressSnapshot{Reached: "Unsaved", At: t0.Add(time.Minute)}); err == nil {
		t.Fatal("expected ordinary progress save error")
	}
	if n := flush(); n != 0 || e.directionsEvents() != baseEvents+1 {
		t.Fatalf("failed ordinary save scheduled=%d events=%d", n, e.directionsEvents())
	}
	st.FailPuts(nil)

	// Space supervisor schedules after unlock and write, broadcasts once, and ignores duplicates and failed saves.
	sp1 := assistantwire.LeaderProgressSnapshot{Doing: "Triaging incidents", At: t0.Add(2 * time.Minute)}
	if _, err := e.s.leaderProgressReport(ctx, "lead-space", sp1); err != nil {
		t.Fatal(err)
	}
	if !unlockedOnSchedule || spaceSnapOnSchedule.Doing != sp1.Doing {
		t.Fatalf("space schedule ran locked or before write: unlocked=%v snap=%+v", unlockedOnSchedule, spaceSnapOnSchedule)
	}
	if n := flush(); n != 1 || e.directionsEvents() != baseEvents+2 {
		t.Fatalf("space progress: scheduled=%d events=%d, want 1 and %d", n, e.directionsEvents(), baseEvents+2)
	}
	if _, err := e.s.leaderProgressReport(ctx, "lead-space", sp1); err != nil {
		t.Fatal(err)
	}
	if flush(); e.directionsEvents() != baseEvents+2 {
		t.Fatalf("duplicate space progress broadcast: got %d, want %d", e.directionsEvents(), baseEvents+2)
	}
	st.FailPuts(errors.New("write refused"))
	if _, err := e.s.leaderProgressReport(ctx, "lead-space", assistantwire.LeaderProgressSnapshot{Doing: "Unsaved space", At: t0.Add(3 * time.Minute)}); err == nil {
		t.Fatal("expected space progress save error")
	}
	if n := flush(); n != 0 || e.directionsEvents() != baseEvents+2 {
		t.Fatalf("failed space save scheduled=%d events=%d", n, e.directionsEvents())
	}
	st.FailPuts(nil)
	if e.s.directionTreeSync(ctx); e.directionsEvents() != baseEvents+2 {
		t.Fatalf("sync after failed space save broadcast: got %d, want %d", e.directionsEvents(), baseEvents+2)
	}

	// Private space progress stays hidden on /directions/tree while broadcasting once per change.
	privateSpace(e.s, "space-alpha")
	e.s.directionTreeSoon()
	flush()
	privEvents, privLegacy, privModern := e.directionsEvents(), readTree(""), readTree("?conversation_homes=1")
	sp2 := assistantwire.LeaderProgressSnapshot{Doing: "Private milestone", At: t0.Add(4 * time.Minute)}
	if _, err := e.s.leaderProgressReport(ctx, "lead-space", sp2); err != nil {
		t.Fatal(err)
	}
	if flush(); e.directionsEvents() != privEvents+1 {
		t.Fatalf("private space progress broadcast: got %d, want %d", e.directionsEvents(), privEvents+1)
	}
	if gotM := readTree("?conversation_homes=1"); readTree("") != privLegacy || gotM != privModern || strings.Contains(gotM, sp2.Doing) {
		t.Fatalf("private space progress leaked or altered wire tree: %s", gotM)
	}
	if _, err := e.s.leaderProgressReport(ctx, "lead-space", sp2); err != nil {
		t.Fatal(err)
	}
	if flush(); e.directionsEvents() != privEvents+1 {
		t.Fatalf("duplicate private space progress broadcast: got %d, want %d", e.directionsEvents(), privEvents+1)
	}

	// Concurrent progress reports, tree syncs, and HTTP reads stay race-free.
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 8 {
			_, _ = e.s.leaderProgressReport(ctx, "conv_lead_a", assistantwire.LeaderProgressSnapshot{Reached: "step", At: t0.Add(time.Duration(10+i) * time.Second)})
		}
	})
	wg.Go(func() {
		for i := range 8 {
			_, _ = e.s.leaderProgressReport(ctx, "lead-space", assistantwire.LeaderProgressSnapshot{Doing: "step", At: t0.Add(time.Duration(20+i) * time.Second)})
		}
	})
	wg.Go(func() {
		for range 8 {
			e.s.directionTreeSync(ctx)
			_ = readTree("")
		}
	})
	wg.Wait()
	flush()
}
