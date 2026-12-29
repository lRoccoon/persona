package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

func recencyEnv(t *testing.T) *todoEventEnv {
	t.Helper()
	e := directionEnv(t, &memStore{})
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv_main"; v.Timezone = "UTC" })
	e.leaders("conv_lead_a")
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv_main"; v.Timezone = "UTC" })
	e.syncLeaders()
	return e
}

// A direction with no leader_progress has no timestamp and renders the distinct "no summary yet" marker.
func TestBriefLeadersNeverWritten(t *testing.T) {
	e := recencyEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	got := e.s.briefLeaders(ctx, now)
	if len(got) != 1 {
		t.Fatalf("one current leader expected: %+v", got)
	}
	if got[0].UpdatedAt != "" || got[0].Stale {
		t.Fatalf("a direction without progress must carry no timestamp and not be stale: %+v", got[0])
	}
	out := prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, Leaders: got})
	if !strings.Contains(out, "暂无小结") {
		t.Fatalf("the never-written marker is missing:\n%s", out)
	}
	if strings.Contains(out, "还没写小结") {
		t.Fatalf("the old day-relative wording must be replaced:\n%s", out)
	}
}

// The previous evening's summary stays inside the rolling 24h window and now carries its timestamp.
func TestBriefLeadersEveningSummaryNextMorning(t *testing.T) {
	e := recencyEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	written := now.Add(-13*time.Hour - 40*time.Minute) // 19:20 read at 09:00 the next day

	if _, err := e.s.leaderProgressReport(ctx, "conv_lead_a",
		assistantwire.LeaderProgressSnapshot{Reached: "侧栏分组上线并实测", At: written}); err != nil {
		t.Fatal(err)
	}
	got := e.s.briefLeaders(ctx, now)
	wantStamp := written.Format("01-02 15:04") // settings force UTC
	if got[0].Stale || got[0].UpdatedAt != wantStamp || got[0].Reached != "侧栏分组上线并实测" {
		t.Fatalf("the evening summary must stay fresh with its stamp, got %+v want stamp %q", got[0], wantStamp)
	}
	out := prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, Leaders: got})
	if !strings.Contains(out, "主管最近小结（"+wantStamp+"）") {
		t.Fatalf("fresh summary line with timestamp %q missing:\n%s", wantStamp, out)
	}
}

// Past 24h the line becomes the stale marker with the last timestamp and no stale body, distinct from never written.
func TestBriefLeadersStaleSummary(t *testing.T) {
	e := recencyEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	written := now.Add(-25 * time.Hour)

	if _, err := e.s.leaderProgressReport(ctx, "conv_lead_a",
		assistantwire.LeaderProgressSnapshot{Reached: "old reached", Doing: "old doing", At: written}); err != nil {
		t.Fatal(err)
	}
	got := e.s.briefLeaders(ctx, now)
	wantStamp := written.Format("01-02 15:04")
	if !got[0].Stale || got[0].UpdatedAt != wantStamp {
		t.Fatalf("expected stale with stamp %q, got %+v", wantStamp, got[0])
	}
	if got[0].Reached != "" || got[0].Doing != "" || got[0].NeedsYou != "" {
		t.Fatalf("a stale body must not be presented as current: %+v", got[0])
	}
	out := prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, Leaders: got})
	if !strings.Contains(out, "已超过 24 小时未更新（上次 "+wantStamp+"）") {
		t.Fatalf("stale marker with last timestamp %q missing:\n%s", wantStamp, out)
	}
	if strings.Contains(out, "主管最近小结") {
		t.Fatalf("stale summary must not render as the latest/current one:\n%s", out)
	}
}

// Long parks and the longest stuck inactivity are aggregated with localized durations.
func TestBriefLeadersLongParkedAndStuckWait(t *testing.T) {
	e := recencyEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	parkOld := e.leaderTask("Waits on a vendor", "conv_lead_a")
	parkRecent := e.leaderTask("Recently parked", "conv_lead_a")
	stuckID := e.leaderTask("Stuck piece", "conv_lead_a")

	parkedAt := now.Add(-30 * time.Hour)
	recentAt := now.Add(-2 * time.Hour)
	stuckMove := now.Add(-50 * time.Hour)
	e.s.todos.mu.Lock()
	for id, at := range map[string]time.Time{parkOld: parkedAt, parkRecent: recentAt} {
		t := e.s.todos.todos[id]
		t.Supervision.State = reviewParked
		t.Supervision.Reviews = []TaskReview{{At: at, Verdict: reviewParked, WaitingOn: "vendor"}}
	}
	st := e.s.todos.todos[stuckID]
	st.CreatedAt = stuckMove
	st.UpdatedAt = stuckMove
	st.Supervision.UpdatedAt = stuckMove
	e.s.todos.mu.Unlock()

	e.worked(stuckID)                               // started, so it is a real stuck task; look == nil skips agent sessions for the duration clock
	tellStuck(t, e.s, now.Add(-time.Hour), stuckID) // reported within the day: counted exactly as before

	got := e.s.briefLeaders(ctx, now)
	if len(got) != 1 {
		t.Fatalf("one leader expected: %+v", got)
	}
	bl := got[0]
	if bl.Open != 3 {
		t.Fatalf("Open = %d, want 3: %+v", bl.Open, bl)
	}
	if bl.ParkedLong != 1 {
		t.Fatalf("ParkedLong = %d, want only the 30h park: %+v", bl.ParkedLong, bl)
	}
	if want := boardWait(e.s.lang(ctx), 30*time.Hour); bl.ParkedWait != want {
		t.Fatalf("ParkedWait = %q, want %q", bl.ParkedWait, want)
	}
	if bl.Stuck != 1 {
		t.Fatalf("Stuck = %d, want 1: %+v", bl.Stuck, bl)
	}
	if want := boardWait(e.s.lang(ctx), 50*time.Hour); bl.StuckWait != want {
		t.Fatalf("StuckWait = %q, want %q", bl.StuckWait, want)
	}
	out := prompts.RenderBriefFacts(prompts.BriefFacts{Hours: 12, Leaders: got})
	for _, want := range []string{"卡住 1 件（最久 " + bl.StuckWait, "长期外部搁置 1 件（最久 " + bl.ParkedWait} {
		if !strings.Contains(out, want) {
			t.Fatalf("rendered line missing %q:\n%s", want, out)
		}
	}
}
