//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// northStarDB is an isolated database with the main conversation "main-chat" and the leader conversation "dot-chat".
func northStarDB(t *testing.T) (*Service, *db.DB, string) {
	t.Helper()
	return northStarDBOn(t, newMigratedDatabase(t, db.ManagerSet))
}

func northStarDBOn(t *testing.T, dsn string) (*Service, *db.DB, string) {
	t.Helper()
	database, err := db.Open(context.Background(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	s, _ := newQuietServiceOn(t, database)
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-chat", []string{"dot-chat"} })
	return s, database, dsn
}

func shanghai(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	mustDo(t, err)
	return loc
}

func TestNorthStarInterruptionsAndAvailability(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	loc := shanghai(t)
	midnight := time.Date(2026, 11, 11, 0, 0, 0, 0, loc)
	now := midnight.Add(15 * time.Hour)
	mustDo(t, database.PutSetting(ctx, northstar.RecordingStartKey, northstar.RecordingStart{At: midnight.Add(-time.Hour), Build: "b1"}))

	at := func(h int) time.Time { return midnight.Add(time.Duration(h) * time.Hour) }
	cards := []struct {
		ix                  proto.Interaction
		told, auto          time.Time
		todo                string
		wantCategory, kind  string
		wantCounted, routed bool
	}{
		{ix: proto.Interaction{ID: "ask", MachineID: "pc", SessionID: "main-chat", Kind: proto.IxQuestion, ToolName: "ask_user", CreatedAt: at(9)}, told: at(9)},
		{ix: proto.Interaction{ID: "worker-question", MachineID: "pc", SessionID: "worker", SessionTitle: "Fix the build", Kind: proto.IxQuestion, ToolName: "AskUserQuestion", CreatedAt: at(10)}, told: at(10), todo: "task-1"},
		{ix: proto.Interaction{ID: "tool", MachineID: "pc", SessionID: "loose", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: at(11)}, told: at(11)},
		{ix: proto.Interaction{ID: "standing", MachineID: "pc", SessionID: "worker", Kind: proto.IxPlan, CreatedAt: at(11)}, auto: at(11), todo: "task-1"},
		{ix: proto.Interaction{ID: "held", MachineID: "pc", SessionID: "worker", Kind: proto.IxQuestion, CreatedAt: at(12)}},
		{ix: proto.Interaction{ID: "escalated", MachineID: "pc", SessionID: "worker", Kind: proto.IxQuestion, CreatedAt: at(12)}, told: at(13), todo: "task-1"},
		{ix: proto.Interaction{ID: "probe", MachineID: "pc", SessionID: "probe", Kind: proto.IxPermission, Cwd: "/tmp/persona-live-1/agent", CreatedAt: at(12)}, told: at(12)},
		{ix: proto.Interaction{ID: "yesterday", MachineID: "pc", SessionID: "loose", Kind: proto.IxScreen, CreatedAt: at(-3)}, told: at(-3)},
	}
	for _, c := range cards {
		mustDo(t, database.InsertInteraction(ctx, c.ix))
		if !c.told.IsZero() {
			mustDo(t, database.MarkConfirmationNotified(ctx, c.ix.ID, c.ix.CreatedAt, c.told, c.todo))
		}
		if !c.auto.IsZero() {
			mustDo(t, database.MarkConfirmationAutoAuthorized(ctx, c.ix.ID, c.ix.CreatedAt, c.auto, c.todo, "grant"))
		}
	}
	events := []db.WorkEvent{
		{At: at(12), MachineID: "pc", SessionID: "worker", Kind: "ask_routed", Detail: map[string]any{"id": "held", "kind": "question"}},
		{At: at(12), MachineID: "pc", SessionID: "worker", Kind: "ask_routed", Detail: map[string]any{"id": "escalated", "kind": "question"}},
		{At: at(13), MachineID: "pc", SessionID: "worker", Kind: "ask_escalated", Detail: map[string]any{"todo": "task-1"}},
		{At: at(14), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.NotifyEventKind, Detail: map[string]any{}},
		{At: at(14), MachineID: "pc", SessionID: "probe", Kind: northstar.NotifyEventKind, Detail: map[string]any{"probe": true}},
		// notify_user calls no device took (#8138): listed apart, never interruptions.
		{At: at(14), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.NotifyEventKind, Detail: map[string]any{"missed": pushgrade.MissedNoDevice}},
		{At: at(15), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.NotifyEventKind, Detail: map[string]any{"missed": pushgrade.MissedNoDevice}},
		{At: at(15), MachineID: "pc", SessionID: "worker", Kind: northstar.NotifyEventKind, Detail: map[string]any{"todo": "task-1", "missed": pushgrade.MissedHubAway}},
		// Availability: the main conversation before the split (build b1), the leader conversation after it (b2).
		{At: at(8), MachineID: "pc", SessionID: "main-chat", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleMain, "outcome": northstar.OutcomeOK, "build": "b1"}},
		{At: at(9), MachineID: "pc", SessionID: "main-chat", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleMain, "outcome": northstar.OutcomeFailed, "reason": "conversation_not_found", "build": "b1"}},
		{At: at(10), MachineID: "pc", SessionID: "main-chat", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "resume", "origin": northstar.OriginManager, "role": northstar.RoleMain, "outcome": northstar.OutcomeFailed, "reason": "conversation_not_found", "build": "b1"}},
		{At: at(13), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "resume", "origin": northstar.OriginManager, "role": northstar.RoleDot, "outcome": northstar.OutcomeOK, "build": "b2"}},
		{At: at(14), MachineID: "pc", SessionID: "", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "start", "origin": northstar.OriginManager, "role": northstar.RoleMain, "outcome": northstar.OutcomeFailed, "reason": "timeout", "build": "b2"}},
		{At: at(14), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleDot, "outcome": northstar.OutcomeUnknown, "build": "b2"}},
		{At: at(-2), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.SendEventKind, Detail: map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleDot, "outcome": northstar.OutcomeFailed, "reason": "machine_offline", "build": "b1"}},
	}
	for _, e := range events {
		mustDo(t, database.AddWorkEvent(ctx, e))
	}

	ns, err := s.northStar().ReadWindow(ctx, midnight, now, at(12), loc, time.Time{})
	mustDo(t, err)
	in := ns.Interruptions
	if in.Total != 5 || in.Partial {
		t.Fatalf("interruptions total %d partial %v: %+v", in.Total, in.Partial, in)
	}
	got := map[string]int{}
	for c, v := range in.Categories {
		got[c] = v.Count
	}
	want := map[string]int{northstar.CategoryAskUser: 1, northstar.CategoryActionCard: 2, northstar.CategoryNotifyUser: 1, northstar.CategoryAuthorization: 1}
	for c, n := range want {
		if got[c] != n {
			t.Fatalf("category %s = %d, want %d (%v)", c, got[c], n, got)
		}
	}
	if in.Categories[northstar.CategoryAskUser].BySource[northstar.FromDot] != 1 || in.Categories[northstar.CategoryActionCard].BySource[northstar.FromTask] != 2 ||
		in.Categories[northstar.CategoryAuthorization].BySource[northstar.FromOtherSession] != 1 || in.Categories[northstar.CategoryNotifyUser].BySource[northstar.FromDot] != 1 {
		t.Fatalf("sources: %+v %+v %+v %+v", in.Categories[northstar.CategoryAskUser], in.Categories[northstar.CategoryActionCard], in.Categories[northstar.CategoryAuthorization], in.Categories[northstar.CategoryNotifyUser])
	}
	if in.Categories[northstar.CategoryAuthorization].ByKind[proto.IxPermission] != 1 || in.Categories[northstar.CategoryActionCard].ByKind[proto.IxQuestion] != 2 {
		t.Fatalf("kinds: %+v %+v", in.Categories[northstar.CategoryAuthorization], in.Categories[northstar.CategoryActionCard])
	}
	wantExcluded := northstar.InterruptExcluded{SupervisorRouted: 2, SupervisorHeld: 1, SupervisorEscalated: 1, AutoAuthorized: 1, Probe: 2,
		NotifyMissed: map[string]int{pushgrade.MissedNoDevice: 2, pushgrade.MissedHubAway: 1}, CallSkipped: map[string]int{}}
	if !reflect.DeepEqual(in.Excluded, wantExcluded) {
		t.Fatalf("excluded %+v, want %+v", in.Excluded, wantExcluded)
	}
	if len(in.Sources) == 0 || in.Sources[0].Count != 2 || in.Sources[0].TodoID != "task-1" || in.Sources[0].Title != "Fix the build" {
		t.Fatalf("source rows: %+v", in.Sources)
	}

	av := ns.Availability
	if av.Attempts != 6 || av.OK != 2 || av.Failed != 3 || av.Unknown != 1 || av.Rate == nil || northstar.Percent(*av.Rate) != "33.3%" {
		t.Fatalf("availability: %+v", av.Tally)
	}
	if len(av.Failures) != 2 || av.Failures[0] != (northstar.FailureReason{Reason: "conversation_not_found", Count: 2}) || av.Failures[1] != (northstar.FailureReason{Reason: "timeout", Count: 1}) {
		t.Fatalf("failure reasons: %+v", av.Failures)
	}
	if av.Split == nil || av.Split.Before.Attempts != 3 || av.Split.Before.OK != 1 || av.Split.After.Attempts != 3 || av.Split.After.OK != 1 {
		t.Fatalf("split: %+v", av.Split)
	}
	if av.ByBuild["b1"].Attempts != 3 || av.ByBuild["b2"].Attempts != 3 || av.ByOp["start"].Failed != 1 || av.ByRole[northstar.RoleDot].Attempts != 2 ||
		av.ByOrigin[northstar.OriginApp].Attempts != 3 {
		t.Fatalf("groups: build %+v op %+v role %+v origin %+v", av.ByBuild, av.ByOp, av.ByRole, av.ByOrigin)
	}
	if len(av.Gaps) != 0 || len(av.Conversations) != 2 {
		t.Fatalf("gaps %v conversations %v", av.Gaps, av.Conversations)
	}

	// The route answers the same, to a full device only.
	w := serve(s, "GET", "/api/v1/assistant/north-star?date=2026-11-11&tz=Asia/Shanghai&split="+url.QueryEscape(at(12).Format(time.RFC3339)), "")
	if w.Code != http.StatusOK {
		t.Fatalf("route: %d %s", w.Code, w.Body)
	}
	var routed northstar.Readout
	mustDo(t, json.Unmarshal(w.Body.Bytes(), &routed))
	if routed.Date != "2026-11-11" || routed.Interruptions.Total != 5 || routed.Availability.Attempts != 6 || routed.Availability.Split.After.Attempts != 3 {
		t.Fatalf("route body: %s", w.Body)
	}
	t.Logf("NORTH_STAR_ROUTE %s", w.Body)
	if w := serveAs(s, "answer", "GET", "/api/v1/assistant/north-star", ""); w.Code != http.StatusForbidden {
		t.Fatalf("limited role: %d", w.Code)
	}
	for _, q := range []string{"date=2026-13-01", "split=yesterday", "tz=Nowhere/City", "date=2999-01-01"} {
		if w := serve(s, "GET", "/api/v1/assistant/north-star?"+q, ""); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, w.Code)
		}
	}
}

func TestNorthStarBeforeRecordingIsUnknown(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	loc := shanghai(t)
	midnight := time.Date(2026, 11, 11, 0, 0, 0, 0, loc)
	now := midnight.Add(15 * time.Hour)
	// Cards without markers (raised before recording began) and the scheduled runs are all there is.
	for _, ix := range []proto.Interaction{
		{ID: "old-ask", MachineID: "pc", SessionID: "main-chat", Kind: proto.IxQuestion, ToolName: "ask_user", CreatedAt: midnight.Add(time.Hour)},
		{ID: "old-tool", MachineID: "pc", SessionID: "worker", Kind: proto.IxPermission, CreatedAt: midnight.Add(2 * time.Hour)},
		{ID: "old-probe", MachineID: "pc", SessionID: "probe", Kind: proto.IxScreen, Cwd: "/tmp/live", CreatedAt: midnight.Add(2 * time.Hour)},
	} {
		mustDo(t, database.InsertInteraction(ctx, ix))
	}
	mustDo(t, database.PutSetting(ctx, schedule.RunsKey, []map[string]any{
		{"at": midnight.Add(3 * time.Hour), "status": schedule.RunOK, "session_id": "dot-chat"},
		{"at": midnight.Add(4 * time.Hour), "status": schedule.RunFailed, "session_id": "dot-chat", "error": "No conversation found with session ID x"},
		{"at": midnight.Add(5 * time.Hour), "status": schedule.RunSkipped, "session_id": "dot-chat"},
		{"at": midnight.Add(5 * time.Hour), "status": schedule.RunOK, "session_id": "another-routine"},
	}))
	st := s.store().(northstar.ReadoutStore)
	extra := []northstar.SendAttempt{{At: midnight.Add(6 * time.Hour), SessionID: "main-chat", Role: northstar.RoleMain, Op: "resume", Origin: northstar.OriginAppOps, Outcome: northstar.OutcomeFailed, Reason: "conversation_not_found"}}
	ns, err := northstar.ReadQuery(ctx, st, northstar.ReadoutQuery{Since: midnight, Until: now, Loc: loc, Extra: extra})
	mustDo(t, err)
	if ns.RecordingSince != nil || !ns.Interruptions.Partial || ns.Interruptions.Total != 0 ||
		ns.Interruptions.Categories[northstar.CategoryAskUser].Unknown != 1 || ns.Interruptions.Categories[northstar.CategoryAuthorization].Unknown != 1 || ns.Interruptions.Categories[northstar.CategoryActionCard].Unknown != 0 {
		t.Fatalf("unmarked cards must stay unknown, never zero or guessed: %+v", ns.Interruptions)
	}
	av := ns.Availability
	if av.Attempts != 3 || av.OK != 1 || av.Failed != 2 || av.ByOrigin[northstar.OriginScheduledRun].Attempts != 2 || av.ByOrigin[northstar.OriginAppOps].Attempts != 1 ||
		av.Failures[0] != (northstar.FailureReason{Reason: "conversation_not_found", Count: 2}) || av.ByBuild["before_recording"].Attempts != 3 {
		t.Fatalf("baseline availability: %+v", av)
	}
	if strings.Join(av.Gaps, ",") != "manager_sends_before_recording" {
		t.Fatalf("gaps: %v", av.Gaps)
	}
	// A full run list that starts after the window's start lost the window's first runs: said, not hidden.
	full := make([]map[string]any, schedule.MaxRuns)
	for i := range full {
		full[i] = map[string]any{"at": midnight.Add(time.Duration(10+i) * time.Second), "status": schedule.RunOK, "session_id": "dot-chat"}
	}
	mustDo(t, database.PutSetting(ctx, schedule.RunsKey, full))
	cut, err := northstar.ReadQuery(ctx, st, northstar.ReadoutQuery{Since: midnight, Until: now, Loc: loc})
	mustDo(t, err)
	if strings.Join(cut.Availability.Gaps, ",") != "manager_sends_before_recording,app_sends_before_recording,scheduled_runs_truncated" {
		t.Fatalf("truncated runs: %v", cut.Availability.Gaps)
	}
	lines := northstar.TodayBrief(ns).Lines(i18n.Lang("en"))
	if lines[0] != "Interruptions today: unknown (not recorded yet); not comparable with yesterday" {
		t.Fatalf("unrecorded interruptions line: %q", lines[0])
	}
}

func TestNorthStarRecording(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	s.build = "test-build"
	before := time.Now().Add(-time.Second)
	s.northStar().RecordingStarted(ctx)
	var since northstar.RecordingStart
	if ok, err := database.Setting(ctx, northstar.RecordingStartKey, &since); err != nil || !ok || since.Build != "test-build" || since.At.Before(before) {
		t.Fatalf("recording start: %v %v %+v", ok, err, since)
	}
	first := since.At
	s.build = "later-build"
	s.northStar().RecordingStarted(ctx) // a later build keeps when recording first began
	mustDo(t, func() error { _, err := database.Setting(ctx, northstar.RecordingStartKey, &since); return err }())
	if !since.At.Equal(first) || since.Build != "test-build" {
		t.Fatalf("recording start moved: %+v", since)
	}

	// The manager's own sends: a new main conversation that failed to start, a resume of the leader conversation, and a
	// conversation that is neither (not kept).
	s.northStar().RecordManagerSend("pc", map[string]any{"is_main": true, "text": "hi"}, nil, &rpc.Error{Code: "timeout", Message: "context deadline exceeded"})
	s.northStar().RecordManagerSend("pc", map[string]any{"session_id": "dot-chat"}, []byte(`{}`), nil)
	s.northStar().RecordManagerSend("pc", map[string]any{"session_id": "routine-chat"}, []byte(`{}`), nil)
	// An app's messages, as the hub tells them.
	s.ConversationSent(ctx, ConversationSent{MachineID: "pc", SessionID: "main-chat", Outcome: assistantwire.ConversationFailed, Code: "internal",
		Error: "claude exited: No conversation found with session ID: main-chat"})
	s.ConversationSent(ctx, ConversationSent{MachineID: "pc", SessionID: "main-chat", Outcome: assistantwire.ConversationUnknown})
	s.ConversationSent(ctx, ConversationSent{MachineID: "pc", SessionID: "worker", Outcome: assistantwire.ConversationDelivered})
	// notify_user from the leader conversation.
	if _, err := s.runTool(ctx, "pc", "dot-chat", "notify_user", json.RawMessage(`{"title":"Done","body":"PR merged"}`)); err != nil {
		t.Fatal(err)
	}
	s.waitWorkEvents()
	ns, err := s.northStar().ReadWindow(ctx, before, time.Now(), time.Time{}, time.UTC, time.Time{})
	mustDo(t, err)
	av := ns.Availability
	if av.Attempts != 4 || av.OK != 1 || av.Failed != 2 || av.Unknown != 1 || av.ByOp["start"].Failed != 1 || av.ByOrigin[northstar.OriginApp].Attempts != 2 ||
		av.ByBuild["later-build"].Attempts != 4 {
		t.Fatalf("recorded availability: %+v by op %+v origin %+v build %+v", av.Tally, av.ByOp, av.ByOrigin, av.ByBuild)
	}
	if len(av.Failures) != 2 || av.Failures[0] != (northstar.FailureReason{Reason: "conversation_not_found", Count: 1}) || av.Failures[1] != (northstar.FailureReason{Reason: "timeout", Count: 1}) {
		t.Fatalf("recorded reasons: %+v", av.Failures)
	}
	if n := ns.Interruptions.Categories[northstar.CategoryNotifyUser]; n.Count != 1 || n.BySource[northstar.FromDot] != 1 {
		t.Fatalf("notify_user: %+v", n)
	}
}

func TestNorthStarBriefingOpensWithIt(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	loc := shanghai(t)
	setSettings(t, s, func(v *Settings) { v.Timezone = "Asia/Shanghai" })
	midnight := time.Date(2026, 11, 11, 0, 0, 0, 0, loc)
	now := midnight.Add(9 * time.Hour)
	mustDo(t, database.PutSetting(ctx, northstar.RecordingStartKey, northstar.RecordingStart{At: midnight.Add(-48 * time.Hour), Build: "b1"}))
	ev := func(at time.Time, kind, session string, detail map[string]any) {
		mustDo(t, database.AddWorkEvent(ctx, db.WorkEvent{At: at, MachineID: "pc", SessionID: session, Kind: kind, Detail: detail}))
	}
	ok := map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleMain, "outcome": northstar.OutcomeOK}
	bad := map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleMain, "outcome": northstar.OutcomeFailed, "reason": "conversation_not_found"}
	// Yesterday until 09:00: three notifications, one of two resumes worked; after 09:00 yesterday does not count.
	for _, h := range []int{-20, -18, -16} {
		ev(midnight.Add(time.Duration(h)*time.Hour), northstar.NotifyEventKind, "dot-chat", nil)
	}
	ev(midnight.Add(-20*time.Hour), northstar.SendEventKind, "main-chat", ok)
	ev(midnight.Add(-19*time.Hour), northstar.SendEventKind, "main-chat", bad)
	ev(midnight.Add(-10*time.Hour), northstar.NotifyEventKind, "dot-chat", nil)
	// Today: one notification, three of four resumes worked.
	ev(midnight.Add(2*time.Hour), northstar.NotifyEventKind, "dot-chat", nil)
	for _, h := range []int{1, 2, 3} {
		ev(midnight.Add(time.Duration(h)*time.Hour), northstar.SendEventKind, "main-chat", ok)
	}
	ev(midnight.Add(4*time.Hour), northstar.SendEventKind, "main-chat", bad)

	if !s.briefingOn() {
		return
	}
	f := s.briefFactsAt(ctx, now, "")
	f.Lang = "en"
	f.NorthStarLines = s.northStar().BriefAt(ctx, now, s.location(ctx)).Lines(i18n.En)
	want := []string{
		"Interruptions today: 1 (0 questions · 0 cards to act on · 1 notifications · 0 authorization cards); yesterday by this time 3, -2",
		"Availability today (main and leader conversations): 75% (3 of 4 starts and resumes worked); yesterday by this time 50%, +25 pp",
		"Proactive direction updates in the last 24h: unknown (directions not recorded yet)",
		"Failures by reason: conversation not found 1",
		"Source: Persona's own records: cards and notifications that reached you (cards a supervisor took, standing authorizations and test probes excluded), and every start and resume of the main and leader conversations.",
	}
	if strings.Join(f.NorthStarLines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("north star lines:\n%s", strings.Join(f.NorthStarLines, "\n"))
	}
	f.ConfirmationLines = s.confirmationLines(i18n.En, s.briefConfirmationsAt(ctx, now, s.location(ctx)))
	card, plain, _ := s.briefCard(f, "Daily report", "")
	head := strings.Index(plain, "North star")
	if head < 0 || head > strings.Index(plain, want[0]) || strings.Index(plain, want[4]) > strings.Index(plain, "Today's confirmation cards") {
		t.Fatalf("the card does not open with the north star:\n%s", plain)
	}
	if !strings.Contains(card.JSON(), "75%") {
		t.Fatalf("card JSON lacks the rate: %s", card.JSON())
	}
	model := s.briefModelText(f)
	if !strings.HasPrefix(model[strings.Index(model, "\n")+1:], "- 北极星指标") || !strings.Contains(model, want[1]) {
		t.Fatalf("model facts do not open with the north star:\n%s", model)
	}
	body, err := json.Marshal(s.briefBodyOf(f, "Daily report"))
	mustDo(t, err)
	if !strings.Contains(string(body), `"north_star":{"lines":[`) || !strings.Contains(string(body), `"interruptions":1,"interruptions_yesterday":3`) ||
		!strings.Contains(string(body), `"availability":0.75,"availability_yesterday":0.5,"attempts":4,"ok":3`) {
		t.Fatalf("feed north star: %s", body)
	}
	t.Logf("NORTH_STAR_BRIEFING\n%s", plain)
}

type failingNorthStarStore struct{ Store }

func (failingNorthStarStore) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("unavailable")
}
func (failingNorthStarStore) NorthStarCards(context.Context, time.Time, time.Time) ([]db.NorthStarCard, error) {
	return nil, errors.New("unavailable")
}
func (failingNorthStarStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return nil, errors.New("unavailable")
}

func TestNorthStarUnreadableIsUnknown(t *testing.T) {
	s := newFleetTest(t).s
	noDirectionsTimers(s)
	base := s.store()
	s.setStore(func() Store { return failingNorthStarStore{Store: base} })
	b := s.northStar().BriefAt(context.Background(), time.Now(), time.UTC)
	if !b.Unknown || strings.Join(b.Lines(i18n.Lang("en")), "") != "North star: today's numbers could not be read; they are unknown." {
		t.Fatalf("a read failure became numbers: %+v", b)
	}
	if body := b.Body(nil); body.Interruptions != nil || body.Availability != nil || len(body.Lines) != 0 {
		t.Fatalf("unknown body: %+v", body)
	}
}

func TestGoldenNorthStarBriefFacts(t *testing.T) {
	golden(t, "routine_facts.north_star", prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, NorthStar: []string{
		"Interruptions today: 1 (0 questions · 0 cards to act on · 1 notifications · 0 authorization cards); yesterday by this time 3, -2",
		"Availability today (main and leader conversations): 75% (3 of 4 starts and resumes worked); yesterday by this time 50%, +25 pp",
	}}))
}

func TestNorthStarCommandReadsReadOnly(t *testing.T) {
	ctx := context.Background()
	s, _, dsn := northStarDB(t)
	setSettings(t, s, func(v *Settings) { v.Timezone = "Asia/Shanghai" })
	loc := shanghai(t)
	hubURL := newMigratedDatabase(t, db.HubSet)
	hubDB, err := db.Open(ctx, hubURL, db.HubSet)
	mustDo(t, err)
	t.Cleanup(hubDB.Close)
	// The hub's records of three app messages: one to the main conversation that failed to resume, one that went
	// through to the leader conversation, and one to an Agent (not read).
	ops := []struct{ id, path, state, body string }{
		{"00000000-0000-0000-0000-000000000001", "/api/v1/sessions/pc/main-chat/messages", "unknown", `{"code":"internal","detail":"claude exited: No conversation found with session ID: main-chat"}`},
		{"00000000-0000-0000-0000-000000000002", "/api/v1/sessions/pc/dot-chat/messages", "done", `{}`},
		{"00000000-0000-0000-0000-000000000003", "/api/v1/sessions/pc/worker/messages", "failed", `{"code":"offline"}`},
	}
	var latestMessageAt time.Time
	for _, op := range ops {
		target, _ := json.Marshal(map[string]string{"path": op.path, "query": ""})
		stored, _, err := hubDB.BeginClientOp(ctx, db.ClientOp{ID: op.id, DeviceID: "phone", Kind: "message", Target: target, Digest: "d"})
		mustDo(t, err)
		if stored.CreatedAt.After(latestMessageAt) {
			latestMessageAt = stored.CreatedAt
		}
		result, _ := json.Marshal(map[string]any{"status": 200, "body": []byte(op.body)})
		mustDo(t, hubDB.FinishClientOp(ctx, op.id, op.state, result))
	}
	ro, err := db.AttachReadOnly(ctx, dsn, db.ManagerSet)
	mustDo(t, err)
	t.Cleanup(ro.Close)
	roHub, err := db.AttachReadOnly(ctx, hubURL, db.HubSet)
	mustDo(t, err)
	t.Cleanup(roHub.Close)
	if err := ro.PutSetting(ctx, "north-star-write-probe", 1); !refusedAsReadOnly(err) {
		t.Fatalf("the command's connection could write: %v", err)
	}
	// Postgres timestamps the messages on its own clock, which may be ahead of the test host's. The command only
	// counts records up to its supplied time, so wait until all fixture messages are inside that window.
	waitFor(t, "the command clock to reach the hub message timestamps", func() bool {
		return !time.Now().Before(latestMessageAt)
	})
	ns, err := northstar.CommandDay(ctx, ro, roHub, "", "", "", time.Now())
	mustDo(t, err)
	if ns.TimeZone != loc.String() || ns.RecordingSince != nil {
		t.Fatalf("zone %s since %v", ns.TimeZone, ns.RecordingSince)
	}
	av := ns.Availability
	if av.Attempts != 2 || av.OK != 1 || av.Failed != 1 || av.ByOrigin[northstar.OriginAppOps].Attempts != 2 || av.Failures[0] != (northstar.FailureReason{Reason: "conversation_not_found", Count: 1}) {
		t.Fatalf("hub app messages: %+v %+v", av.Tally, av.Failures)
	}
	if _, err := northstar.CommandDay(ctx, ro, roHub, "tomorrow", "", "", time.Now()); err == nil {
		t.Fatal("a bad date was read")
	}
}

// Only a daily report (Task.Report, set with schedule_routine's report) opens with the north star: a plain daily task
// in the same leader conversation, such as a reminder, does not (#4622 review).
func TestNorthStarOpensOnlyADailyReport(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	now := time.Now()
	mustDo(t, database.PutSetting(ctx, northstar.RecordingStartKey, northstar.RecordingStart{At: now.Add(-72 * time.Hour)}))
	mustDo(t, database.AddWorkEvent(ctx, db.WorkEvent{At: now.Add(-time.Minute), MachineID: "pc", SessionID: "dot-chat", Kind: northstar.SendEventKind,
		Detail: map[string]any{"op": "resume", "origin": northstar.OriginManager, "role": northstar.RoleDot, "outcome": northstar.OutcomeOK}}))
	reminder := schedule.Task{ID: "fu_reminder", Title: "Stand up", Repeat: schedule.RepeatDaily, Time: "10:00", SessionID: "dot-chat", Prompt: "Remind me to stand up."}
	if got := s.runFacts(ctx, reminder, now); got != "" {
		t.Fatalf("a daily reminder in a leader conversation got the north star:\n%s", got)
	}
	attestScheduleOwner(t, s, "pc", "dot-chat")
	out, err := s.runTool(ctx, "pc", "dot-chat", "schedule_routine", json.RawMessage(`{"title":"Dot daily report","prompt":"Write today's report.","time":"18:00","report":true,"user_requested":true}`))
	mustDo(t, err)
	var report schedule.Task
	for _, x := range s.schedule().TasksView(ctx, nil) {
		if x.Title == "Dot daily report" {
			report = x
		}
	}
	if !report.Report {
		t.Fatalf("schedule_routine report:true did not mark it (%s): %+v", out, report)
	}
	if _, err := s.runTool(ctx, "pc", "dot-chat", "schedule_routine", json.RawMessage(`{"id":"`+report.ID+`","time":"18:30","user_requested":true}`)); err != nil {
		t.Fatal(err)
	}
	if kept, _ := s.schedule().TaskView(ctx, report.ID); !kept.Report {
		t.Fatal("a change that left report out cleared it")
	}
	facts := s.runFacts(ctx, report, now)
	if !strings.HasPrefix(facts, "Persona 算好的北极星指标") || !strings.Contains(facts, "\n- ") || !strings.Contains(facts, "100%") {
		t.Fatalf("daily report facts:\n%s", facts)
	}
	report.FactsText = facts
	prompt := schedule.TaskPrompt(report, now, now, time.UTC, false, false, false)
	if i, j := strings.Index(prompt, "北极星指标"), strings.Index(prompt, "Write today's report."); i < 0 || i > j {
		t.Fatalf("the report does not open with the north star:\n%s", prompt)
	}
}

// A day recording began in the middle of is not comparable with a fully recorded one: the change reads "not
// comparable", never a number (#4622 review: "yesterday 100%, -4.6 pp" from two differently counted days).
func TestNorthStarChangeAgainstAPartlyRecordedDayIsNotComparable(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	loc := shanghai(t)
	midnight := time.Date(2026, 11, 11, 0, 0, 0, 0, loc)
	now := midnight.Add(15 * time.Hour)
	mustDo(t, database.PutSetting(ctx, northstar.RecordingStartKey, northstar.RecordingStart{At: midnight.Add(-14 * time.Hour), Build: "b1"})) // yesterday 10:00
	ev := func(at time.Time, kind string, detail map[string]any) {
		mustDo(t, database.AddWorkEvent(ctx, db.WorkEvent{At: at, MachineID: "pc", SessionID: "main-chat", Kind: kind, Detail: detail}))
	}
	ok := map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleMain, "outcome": northstar.OutcomeOK}
	bad := map[string]any{"op": "resume", "origin": northstar.OriginApp, "role": northstar.RoleMain, "outcome": northstar.OutcomeFailed, "reason": "conversation_not_found"}
	ev(midnight.Add(-12*time.Hour), northstar.SendEventKind, ok) // yesterday 12:00, after recording began
	ev(midnight.Add(-11*time.Hour), northstar.NotifyEventKind, map[string]any{})
	ev(midnight.Add(2*time.Hour), northstar.SendEventKind, ok)
	ev(midnight.Add(3*time.Hour), northstar.SendEventKind, bad)
	b := s.northStar().BriefAt(ctx, now, loc)
	if !b.YesterdayOK || !b.Yesterday.Interruptions.Partial {
		t.Fatalf("yesterday should read, partly: %+v", b.Yesterday)
	}
	lines := b.Lines(i18n.Lang("en"))
	want := []string{
		"Interruptions today: 0 (0 questions · 0 cards to act on · 0 notifications · 0 authorization cards); not comparable with yesterday",
		"Availability today (main and leader conversations): 50% (1 of 2 starts and resumes worked); not comparable with yesterday",
	}
	if strings.Join(lines[:2], "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s", strings.Join(lines, "\n"))
	}
	if zh := b.Lines(i18n.ZhHans); !strings.HasSuffix(zh[1], "与昨天无法比较") {
		t.Fatalf("zh-Hans: %q", zh[1])
	}
}

// The failures the hub never sends are failures too: an app's message the manager refused (SendParams) and a send whose
// launcher is out of the computer's scope (#4622 review).
func TestNorthStarRecordsSendsRefusedBeforeTheyRan(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	b := &BusHub{svc: s, helloed: make(chan struct{})}
	close(b.helloed) // the hub's hello is answered: the request does not wait helloWait for it
	if _, err := b.request(ctx, assistantwire.MethodSendParams, json.RawMessage(`{"machine_id":"server","session_id":"main-chat","params":{"text":"hi","model":"not a model id!"}}`)); err == nil {
		t.Fatal("a bad model was taken")
	}
	s.waitWorkEvents()
	events, err := database.WorkEventsBetween(ctx, time.Now().Add(-time.Minute), time.Now().Add(time.Minute), []string{northstar.SendEventKind})
	mustDo(t, err)
	if len(events) != 1 || events[0].SessionID != "main-chat" || events[0].Detail["outcome"] != northstar.OutcomeFailed || events[0].Detail["origin"] != northstar.OriginApp ||
		events[0].Detail["reason"] != CodeBadRequest {
		t.Fatalf("refused app message: %+v", events)
	}

	sc, _ := scopeService(t)
	setSettings(t, sc, func(v *Settings) { v.Main, v.MachineID = "main-chat", "mac" })
	addProvider(t, sc, `{"name":"box","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-box-000000","share":"selected","scope_machines":["server"]}`)
	if err := sc.call(ctx, "mac", DeviceAssistantSend, map[string]any{"session_id": "main-chat", "launcher": "box", "text": "hi"}, nil); codeOf(err) != proto.CodeLauncherOutOfScope {
		t.Fatalf("send on mac: %v", err)
	}
	sc.waitWorkEvents()
	var got []db.WorkEvent
	for _, e := range testEvents(sc) {
		if e.Kind == northstar.SendEventKind {
			got = append(got, e)
		}
	}
	if len(got) != 1 || got[0].Detail["role"] != northstar.RoleMain || got[0].Detail["outcome"] != northstar.OutcomeFailed || got[0].Detail["reason"] != proto.CodeLauncherOutOfScope {
		t.Fatalf("out-of-scope send: %+v", got)
	}
}

// A start that failed is kept under the id it asked for: a leader conversation's failed start is not dropped.
func TestNorthStarKeepsAFailedStartUnderItsNewID(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	s.northStar().RecordManagerSend("pc", map[string]any{"new_session_id": "dot-chat", "text": "hi", "is_main": false}, nil, &rpc.Error{Code: "timeout", Message: "timed out"})
	s.waitWorkEvents()
	events, err := database.WorkEventsBetween(ctx, time.Now().Add(-time.Minute), time.Now().Add(time.Minute), []string{northstar.SendEventKind})
	mustDo(t, err)
	if len(events) != 1 || events[0].SessionID != "dot-chat" || events[0].Detail["op"] != "start" || events[0].Detail["role"] != northstar.RoleDot ||
		events[0].Detail["reason"] != "timeout" {
		t.Fatalf("failed leader start: %+v", events)
	}
}

// When the start of recording could not be saved at startup, the first record saves it: the readout never stays
// "not recorded" while records are kept.
func TestNorthStarRecordingStartIsSavedByTheFirstRecord(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	s.build = "b9"
	base := s.store()
	s.setStore(func() Store { return failingNorthStarStore{Store: base} })
	s.northStar().RecordingStarted(ctx) // the database could not be read at startup
	s.setStore(func() Store { return base })
	before := time.Now()
	if _, err := s.runTool(ctx, "pc", "dot-chat", "notify_user", json.RawMessage(`{"title":"Done","body":"PR merged"}`)); err != nil {
		t.Fatal(err)
	}
	s.waitWorkEvents()
	ns, err := s.northStar().ReadWindow(ctx, before.Add(-time.Second), time.Now(), time.Time{}, time.UTC, time.Time{})
	mustDo(t, err)
	if ns.RecordingSince == nil || ns.RecordingSince.Before(before.Add(-time.Second)) || ns.RecordingBuild != "b9" {
		t.Fatalf("recording start: %v %q", ns.RecordingSince, ns.RecordingBuild)
	}
	if n := ns.Interruptions.Categories[northstar.CategoryNotifyUser].Count; n != 1 {
		t.Fatalf("notify_user: %d", n)
	}
	var v northstar.RecordingStart
	if ok, err := database.Setting(ctx, northstar.RecordingStartKey, &v); err != nil || !ok {
		t.Fatalf("saved: %v %v", ok, err)
	}
}

// The route's 403 is the common "no permission" text, not another feature's.
func TestNorthStarForbiddenSaysNoPermission(t *testing.T) {
	s, _, _ := northStarDB(t)
	w := serveAs(s, "answer", "GET", "/api/v1/assistant/north-star", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("limited role: %d", w.Code)
	}
	for _, l := range i18n.Langs {
		if strings.Contains(w.Body.String(), i18n.T(l, "assistant-standing_authorizations.full_access")) {
			t.Fatalf("403 borrows the standing authorizations text: %s", w.Body)
		}
		if strings.Contains(w.Body.String(), i18n.T(l, "http-status.forbidden")) {
			return
		}
	}
	t.Fatalf("403 body: %s", w.Body)
}

// Yesterday's comparable period ends at the same wall-clock time as now, also across a daylight saving change.
func TestNorthStarYesterdayEndsAtTheSameClockTime(t *testing.T) {
	ctx := context.Background()
	s, _, _ := northStarDB(t)
	ny, err := time.LoadLocation("America/New_York")
	mustDo(t, err)
	// 2026-03-08 had 23 hours there (clocks went from 02:00 to 03:00).
	now := time.Date(2026, 3, 9, 10, 0, 0, 0, ny)
	b := s.northStar().BriefAt(ctx, now, ny)
	if want := time.Date(2026, 3, 8, 0, 0, 0, 0, ny); !b.Yesterday.Since.Equal(want) {
		t.Fatalf("yesterday since %v, want %v", b.Yesterday.Since, want)
	}
	if want := time.Date(2026, 3, 8, 10, 0, 0, 0, ny); !b.Yesterday.Until.Equal(want) {
		t.Fatalf("yesterday until %v, want %v", b.Yesterday.Until.In(ny), want)
	}
	// And the day after the clocks went back (2026-11-01 had 25 hours).
	now = time.Date(2026, 11, 2, 1, 30, 0, 0, ny)
	b = s.northStar().BriefAt(ctx, now, ny)
	if want := time.Date(2026, 11, 1, 1, 30, 0, 0, ny); !b.Yesterday.Until.Equal(want) {
		t.Fatalf("yesterday until %v, want %v", b.Yesterday.Until.In(ny), want)
	}
}

func TestGoldenNorthStarRunFacts(t *testing.T) {
	golden(t, "north_star_facts", prompts.RenderNorthStarFacts([]string{
		"Interruptions today: 1 (0 questions · 0 cards to act on · 1 notifications · 0 authorization cards); yesterday by this time 3, -2",
		"Availability today (main and leader conversations): 75% (3 of 4 starts and resumes worked); yesterday by this time 50%, +25 pp",
	}))
}

// refusedAsReadOnly: err is Postgres refusing a write in a read-only transaction (SQLSTATE 25006,
// read_only_sql_transaction), told by its code because the message is in the server's language.
func refusedAsReadOnly(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "25006"
}

// TestNorthStarProactiveSyncReadAndOmission loads the gauge from real settings and proves a zero SyncAt omits it.
func TestNorthStarProactiveSyncReadAndOmission(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	loc := shanghai(t)
	asOf := time.Date(2026, 11, 11, 15, 0, 0, 0, loc)
	mustDo(t, database.PutSetting(ctx, settings.DirectionsKey, map[string]*directionowner.Direction{
		"dot-chat": {Progress: &assistantwire.LeaderProgressSnapshot{Reached: "shipped it", NeedsYou: "approve", At: asOf.Add(-2 * time.Hour)}},
	}))
	mustDo(t, database.PutSetting(ctx, "assistant.leader_reports", map[string]any{"stuck": map[string]time.Time{
		"fresh": asOf.Add(-time.Hour), "old": asOf.Add(-48 * time.Hour),
	}}))
	st := s.store().(northstar.ReadoutStore)
	ns, err := northstar.ReadQuery(ctx, st, northstar.ReadoutQuery{Since: dayStart(asOf), Until: asOf, Loc: loc, SyncAt: asOf})
	mustDo(t, err)
	ps := ns.ProactiveSync
	if ps == nil {
		t.Fatal("a non-zero SyncAt must fill ProactiveSync")
	}
	if ps.Unknown || ps.Directions != 1 || ps.Covered != 1 || ps.NeedsYou != 1 || ps.StuckReported24h != 1 {
		t.Fatalf("proactive sync = %+v", ps)
	}
	if ps.Rate == nil || *ps.Rate != 1 {
		t.Fatalf("rate = %v, want 1", ps.Rate)
	}

	omitted, err := northstar.ReadQuery(ctx, st, northstar.ReadoutQuery{Since: dayStart(asOf), Until: asOf, Loc: loc})
	mustDo(t, err)
	if omitted.ProactiveSync != nil {
		t.Fatalf("zero SyncAt must omit ProactiveSync, got %+v", omitted.ProactiveSync)
	}
}

// A fresh database registers a leader but never wrote assistant.directions: unknown, null rate, non-nil rows.
func TestNorthStarProactiveSyncUnknownSetting(t *testing.T) {
	ctx := context.Background()
	s, _, _ := northStarDB(t)
	st := s.store().(northstar.ReadoutStore)
	ns, err := northstar.ReadQuery(ctx, st, northstar.ReadoutQuery{Since: time.Now().Add(-time.Hour), Until: time.Now(), Loc: time.UTC, SyncAt: time.Now()})
	mustDo(t, err)
	if ns.ProactiveSync == nil || !ns.ProactiveSync.Unknown || ns.ProactiveSync.Rate != nil {
		t.Fatalf("want unknown with nil rate, got %+v", ns.ProactiveSync)
	}
}

// TestNorthStarProactiveSyncRoute checks the additive route field: default today carries it, a past date omits it.
func TestNorthStarProactiveSyncRoute(t *testing.T) {
	ctx := context.Background()
	s, database, _ := northStarDB(t)
	mustDo(t, database.PutSetting(ctx, settings.DirectionsKey, map[string]*directionowner.Direction{
		"dot-chat": {Progress: &assistantwire.LeaderProgressSnapshot{NeedsYou: "approve", At: time.Now().Add(-time.Hour)}},
	}))
	w := serve(s, "GET", "/api/v1/assistant/north-star?tz=UTC", "")
	if w.Code != 200 {
		t.Fatalf("today route: %d %s", w.Code, w.Body.String())
	}
	var today northstar.Readout
	mustDo(t, json.Unmarshal(w.Body.Bytes(), &today))
	if today.ProactiveSync == nil || today.ProactiveSync.Rate == nil || *today.ProactiveSync.Rate != 1 {
		t.Fatalf("default today must carry a covered proactive_sync: %s", w.Body.String())
	}

	past := serve(s, "GET", "/api/v1/assistant/north-star?date=2020-01-01&tz=UTC", "")
	if past.Code != 200 {
		t.Fatalf("history route: %d %s", past.Code, past.Body.String())
	}
	var old northstar.Readout
	mustDo(t, json.Unmarshal(past.Body.Bytes(), &old))
	if old.ProactiveSync != nil {
		t.Fatalf("a past date must omit proactive_sync: %s", past.Body.String())
	}

	if forbidden := serveAs(s, "answer", "GET", "/api/v1/assistant/north-star", ""); forbidden.Code != 403 {
		t.Fatalf("limited role: %d", forbidden.Code)
	}
}

// TestBriefNorthStarOmitsSyncYesterday is the M13 guard: only today's current-state gauge is filled.
func TestBriefNorthStarOmitsSyncYesterday(t *testing.T) {
	s, _, _ := northStarDB(t)
	loc := shanghai(t)
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, loc)
	b := s.northStar().BriefAt(context.Background(), now, loc)
	if b.Today.ProactiveSync == nil {
		t.Fatal("today should carry the current proactive-sync gauge")
	}
	if b.Yesterday.ProactiveSync != nil {
		t.Fatalf("yesterday must omit the current-state gauge: %+v", b.Yesterday.ProactiveSync)
	}
}
