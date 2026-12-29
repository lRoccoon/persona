package watchstall

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestHealthFirePrecedenceAndThresholdEdges(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	const after = 4 * time.Hour

	fire, reason, episode := HealthFire(now.Add(-5*time.Hour), now.Add(-30*time.Minute), now, true, false, after)
	if !fire || reason != ReasonNoProgress || !episode.Equal(now.Add(-5*time.Hour)) {
		t.Fatalf("recent park with old idle should fire no_progress on idle: fire=%v reason=%q episode=%s", fire, reason, episode)
	}
	fire, reason, episode = HealthFire(now.Add(-5*time.Hour), time.Time{}, now, true, false, after)
	if !fire || reason != ReasonNoProgress || !episode.Equal(now.Add(-5*time.Hour)) {
		t.Fatalf("parked with zero parkAt should fall back to idle: fire=%v reason=%q episode=%s", fire, reason, episode)
	}
	fire, reason, episode = HealthFire(now.Add(-5*time.Hour), now.Add(-10*time.Hour), now, false, false, after)
	if !fire || reason != ReasonNoProgress || !episode.Equal(now.Add(-5*time.Hour)) {
		t.Fatalf("unparked with old parkAt must ignore parkAt: fire=%v reason=%q episode=%s", fire, reason, episode)
	}
	fire, reason, episode = HealthFire(time.Time{}, now.Add(-5*time.Hour), now, true, false, after)
	if !fire || reason != ReasonLongPark || !episode.Equal(now.Add(-5*time.Hour)) {
		t.Fatalf("long park with zero idle: fire=%v reason=%q episode=%s", fire, reason, episode)
	}
	fire, reason, episode = HealthFire(now.Add(-10*time.Minute), now.Add(-5*time.Hour), now, true, false, after)
	if !fire || reason != ReasonLongPark || !episode.Equal(now.Add(-5*time.Hour)) {
		t.Fatalf("long park must outrank a fresh idle baseline: fire=%v reason=%q episode=%s", fire, reason, episode)
	}

	if fire, _, _ := HealthFire(now.Add(-time.Minute), now.Add(-after), now, true, false, after); !fire {
		t.Fatal("exact park threshold must fire")
	}
	if fire, _, _ := HealthFire(now.Add(-time.Minute), now.Add(-after+time.Nanosecond), now, true, false, after); fire {
		t.Fatal("park one nanosecond under threshold must stay silent")
	}
	if fire, _, _ := HealthFire(now.Add(-after), time.Time{}, now, false, false, after); !fire {
		t.Fatal("exact idle threshold must fire")
	}
	if fire, _, _ := HealthFire(now.Add(-after+time.Nanosecond), time.Time{}, now, false, false, after); fire {
		t.Fatal("idle one nanosecond under threshold must stay silent")
	}
	if fire, _, _ := HealthFire(now.Add(time.Hour), now.Add(time.Hour), now, true, false, after); fire {
		t.Fatal("future anchors must not fire")
	}
	if fire, _, _ := HealthFire(now, now, now, true, false, after); fire {
		t.Fatal("zero-age anchors must not fire")
	}

	for _, zeroAfter := range []time.Duration{0, -time.Hour} {
		f1, r1, e1 := HealthFire(now.Add(-5*time.Hour), time.Time{}, now, false, false, zeroAfter)
		f2, r2, e2 := HealthFire(now.Add(-5*time.Hour), time.Time{}, now, false, false, DefaultHealthAfter)
		if f1 != f2 || r1 != r2 || !e1.Equal(e2) {
			t.Fatalf("after=%s did not default: (%v,%q,%s) vs (%v,%q,%s)", zeroAfter, f1, r1, e1, f2, r2, e2)
		}
	}
	if fire, reason, episode := HealthFire(now.Add(-10*time.Hour), now.Add(-10*time.Hour), now, true, true, after); fire || reason != "" || !episode.IsZero() {
		t.Fatalf("terminal target must stay silent: %v/%q/%s", fire, reason, episode)
	}
	if fire, reason, episode := HealthFire(now.Add(-10*time.Hour), now.Add(-10*time.Hour), time.Time{}, true, false, after); fire || reason != "" || !episode.IsZero() {
		t.Fatalf("zero now must stay silent: %v/%q/%s", fire, reason, episode)
	}
}

func TestEpisodeKeyAndMarkerKeyEdges(t *testing.T) {
	at := time.Date(2026, 12, 17, 16, 14, 32, 583625789, time.UTC)
	const wantKey = "health@2026-12-17T16:14:32.583625Z"
	if got := EpisodeKey(at); got != wantKey {
		t.Fatalf("EpisodeKey = %q, want %q", got, wantKey)
	}
	if got := EpisodeKey(at.In(time.FixedZone("UTC-5", -5*3600))); got != wantKey {
		t.Fatalf("EpisodeKey did not normalize zone: %q", got)
	}
	if got := EpisodeKey(at.Add(210 * time.Nanosecond)); got != wantKey {
		t.Fatalf("same microsecond changed key: %q want %q", got, wantKey)
	}
	if got := EpisodeKey(at.Add(211 * time.Nanosecond)); got != "health@2026-12-17T16:14:32.583626Z" {
		t.Fatalf("next microsecond key = %q", got)
	}
	if got := EpisodeKey(time.Time{}); got != "health@0001-01-01T00:00:00Z" {
		t.Fatalf("zero time key = %q", got)
	}

	key := MarkerKey("  todo_t  ", "\ttodo_s\n", at)
	wantMarker := "covered_by_health:todo_t:" + wantKey + ":source:todo_s"
	if key != wantMarker {
		t.Fatalf("MarkerKey = %q, want %q", key, wantMarker)
	}
	if got := EpisodeFromMarkerKey(key); got != wantKey {
		t.Fatalf("EpisodeFromMarkerKey = %q, want %q", got, wantKey)
	}
	if got := MarkerKey("", "", at); got != "covered_by_health::"+wantKey+":source:" {
		t.Fatalf("empty ids MarkerKey = %q", got)
	}
	if got := MarkerKey("todo_t", "todo_s1", at); got == MarkerKey("todo_t", "todo_s2", at) {
		t.Fatal("distinct sources must produce distinct marker keys")
	}
	if got := MarkerKey("todo_t1", "todo_s", at); got == MarkerKey("todo_t2", "todo_s", at) {
		t.Fatal("distinct targets must produce distinct marker keys")
	}

	terminal := TerminalMarkerKey(" t ", "done", " s ")
	if want := "covered_by: t :done:source: s "; terminal != want {
		t.Fatalf("TerminalMarkerKey = %q, want %q", terminal, want)
	}
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"empty", ""},
		{"terminal", TerminalMarkerKey("todo_t", "done", "todo_s")},
		{"health without episode", "covered_by_health:todo_t:source:todo_s"},
		{"legacy marker", "covered_by:todo_t:done:source:todo_s"},
	} {
		if got := EpisodeFromMarkerKey(tc.key); got != "" {
			t.Fatalf("%s key %q yielded episode %q", tc.name, tc.key, got)
		}
	}
}

func TestHealthDeliveryEdges(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	oldEpisode := now.Add(-6 * time.Hour)
	stored := EpisodeKey(oldEpisode)

	if r, h, ok := HealthDelivery(ReasonLongPark, 5, stored, now.Add(-10*time.Hour), oldEpisode, true, false, time.Time{}); ok || r != "" || h != 0 {
		t.Fatalf("zero now must drop: %q/%d/%v", r, h, ok)
	}
	if r, h, ok := HealthDelivery(ReasonLongPark, 5, stored, now.Add(-10*time.Hour), oldEpisode, true, true, now); ok || r != "" || h != 0 {
		t.Fatalf("terminal target must drop: %q/%d/%v", r, h, ok)
	}
	if r, h, ok := HealthDelivery("", 99, "", now.Add(-8*time.Hour), time.Time{}, false, false, now); !ok || r != ReasonNoProgress || h != 8 {
		t.Fatalf("empty reason legacy delivery = %q/%d/%v", r, h, ok)
	}
	if r, h, ok := HealthDelivery(ReasonNoProgress, 1, "", now.Add(-8*time.Hour), time.Time{}, false, false, now); !ok || r != ReasonNoProgress || h != 8 {
		t.Fatalf("stored hours must not affect delivery: %q/%d/%v", r, h, ok)
	}
	for _, tc := range []struct {
		name    string
		idle    time.Time
		park    time.Time
		parked  bool
		wantH   int
		wantWhy string
	}{
		{"truncate 4h30m", now.Add(-4*time.Hour - 30*time.Minute), time.Time{}, false, 4, ReasonNoProgress},
		{"exact 4h", now.Add(-4 * time.Hour), time.Time{}, false, 4, ReasonNoProgress},
		{"4h59m", now.Add(-4*time.Hour - 59*time.Minute), time.Time{}, false, 4, ReasonNoProgress},
		{"long park 5h30m", now.Add(-10 * time.Minute), now.Add(-5*time.Hour - 30*time.Minute), true, 5, ReasonLongPark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h, ok := HealthDelivery(ReasonLongPark, 1, "", tc.idle, tc.park, tc.parked, false, now)
			if !ok || r != tc.wantWhy || h != tc.wantH {
				t.Fatalf("delivery = %q/%d/%v, want %q/%d/true", r, h, ok, tc.wantWhy, tc.wantH)
			}
		})
	}
	if _, _, ok := HealthDelivery(ReasonLongPark, 5, EpisodeKey(oldEpisode.Add(time.Microsecond)), now.Add(-10*time.Hour), oldEpisode, true, false, now); ok {
		t.Fatal("mismatched stored episode must drop")
	}
	if r, h, ok := HealthDelivery(ReasonLongPark, 5, stored, now.Add(-10*time.Hour), oldEpisode, true, false, now); !ok || r != ReasonLongPark || h != 6 {
		t.Fatalf("matching stored episode = %q/%d/%v", r, h, ok)
	}
	if _, _, ok := HealthDelivery(ReasonLongPark, 5, stored, now.Add(-20*time.Minute), time.Time{}, false, false, now); ok {
		t.Fatal("recovered fresh target must drop the stale episode")
	}
}

func TestPlansForSourcesEdges(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	parkAt := now.Add(-5 * time.Hour)
	sources := []string{"s1", "s2", "s3"}

	plans := PlansForSources("t", parkAt, parkAt, now, true, false, sources, nil, 0)
	if len(plans) != 3 {
		t.Fatalf("plans = %d, want 3", len(plans))
	}
	for i, plan := range plans {
		if plan.SourceID() != sources[i] || plan.Reason() != ReasonLongPark || plan.Hours() != 5 ||
			plan.Key() != MarkerKey("t", sources[i], parkAt) {
			t.Fatalf("plan[%d] = %+v", i, plan)
		}
	}

	calls := 0
	allRecorded := PlansForSources("t", parkAt, parkAt, now, true, false, sources, func(string) bool {
		calls++
		return true
	}, 0)
	if len(allRecorded) != 0 || calls > len(sources) {
		t.Fatalf("all recorded plans=%d calls=%d", len(allRecorded), calls)
	}

	skipKey := MarkerKey("t", "s2", parkAt)
	calls = 0
	filtered := PlansForSources("t", parkAt, parkAt, now, true, false, sources, func(key string) bool {
		calls++
		return key == skipKey
	}, 0)
	if len(filtered) != 2 || filtered[0].SourceID() != "s1" || filtered[1].SourceID() != "s3" {
		t.Fatalf("filtered plans = %+v", filtered)
	}
	if calls > len(sources) {
		t.Fatalf("recorded calls = %d, want at most %d", calls, len(sources))
	}

	for _, tc := range []struct {
		name     string
		idle     time.Time
		park     time.Time
		now      time.Time
		parked   bool
		terminal bool
	}{
		{"terminal", parkAt, parkAt, now, true, true},
		{"zero now", parkAt, parkAt, time.Time{}, true, false},
		{"zero anchors", time.Time{}, time.Time{}, now, false, false},
		{"fresh", now.Add(-3 * time.Hour), time.Time{}, now, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got := PlansForSources("t", tc.idle, tc.park, tc.now, tc.parked, tc.terminal, sources,
				func(string) bool { calls++; return false }, DefaultHealthAfter)
			if len(got) != 0 || calls != 0 {
				t.Fatalf("plans=%+v calls=%d, want none and no recorded calls", got, calls)
			}
		})
	}

	noProgress := PlansForSources("t", parkAt, now.Add(-10*time.Hour), now, false, false, []string{"s1"}, nil, 0)
	if len(noProgress) != 1 || noProgress[0].Reason() != ReasonNoProgress ||
		noProgress[0].Key() != MarkerKey("t", "s1", parkAt) || noProgress[0].Hours() != 5 {
		t.Fatalf("no_progress plan = %+v", noProgress)
	}
	exact := PlansForSources("t", now.Add(-4*time.Hour), time.Time{}, now, false, false, []string{"s1"}, nil, 0)
	if len(exact) != 1 || exact[0].Hours() != 4 || exact[0].Reason() != ReasonNoProgress {
		t.Fatalf("exact threshold plan = %+v", exact)
	}
	if under := PlansForSources("t", now.Add(-4*time.Hour+time.Nanosecond), time.Time{}, now, false, false, []string{"s1"}, nil, 0); len(under) != 0 {
		t.Fatalf("under threshold plan = %+v", under)
	}
	custom := PlansForSources("t", now.Add(-90*time.Minute), time.Time{}, now, false, false, []string{"s1"}, nil, 90*time.Minute)
	if len(custom) != 1 || custom[0].Hours() != 1 {
		t.Fatalf("custom threshold plan = %+v", custom)
	}
}

func TestEntryRenderingAndRoutingEdges(t *testing.T) {
	doneWhen := []string{"one", "two"}
	done := DoneEntry("English", "todo_src", "Source", "todo_tgt", "Target", "done", doneWhen, "https://example.test/src", true)
	if done.ID != "todo_src" || done.Title != "Source" || done.Kind != Kind ||
		!slices.Equal(done.DoneWhen, doneWhen) || done.Link != "https://example.test/src" ||
		!done.Quiet || done.Minutes != 0 || done.CoveredByDone == "" {
		t.Fatalf("DoneEntry fields = %+v", done)
	}
	doneNil := DoneEntry("English", "s", "S", "t", "T", "done", nil, "", false)
	if len(doneNil.DoneWhen) != 0 || doneNil.Quiet {
		t.Fatalf("DoneEntry nil doneWhen = %+v", doneNil)
	}

	health := HealthEntry("English", "todo_src", "Source", "todo_tgt", "Target", ReasonNoProgress, 3, doneWhen, "https://example.test/src", true)
	if health.ID != "todo_src" || health.Title != "Source" || health.Kind != Kind ||
		!slices.Equal(health.DoneWhen, doneWhen) || health.Link != "https://example.test/src" ||
		!health.Quiet || health.Minutes != 180 || health.CoveredByDone == "" {
		t.Fatalf("HealthEntry fields = %+v", health)
	}
	if got := HealthEntry("English", "s", "S", "t", "T", ReasonLongPark, 1, nil, "", false); got.Minutes != 60 {
		t.Fatalf("HealthEntry minutes for 1 hour = %d", got.Minutes)
	}

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", "", 0, "",
		now, time.Time{}, false, true, "cancelled", doneWhen, "u", true, time.Time{}); !ok || retry ||
		!reflect.DeepEqual(e, DoneEntry("English", "s", "S", "t", "T", "cancelled", doneWhen, "u", true)) {
		t.Fatalf("terminal wake with zero now: %+v ok=%v retry=%v", e, ok, retry)
	}
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", "", 0, "",
		now, time.Time{}, false, false, "done", doneWhen, "u", false, now); ok || !retry ||
		!reflect.DeepEqual(e, prompts.SuperviseEntry{}) {
		t.Fatalf("terminal wake before terminal: %+v ok=%v retry=%v", e, ok, retry)
	}
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", ReasonLongPark, 7, EpisodeKey(now.Add(-6*time.Hour)),
		now.Add(-10*time.Hour), now.Add(-6*time.Hour), true, true, "done", doneWhen, "u", false, now); ok || retry ||
		!reflect.DeepEqual(e, prompts.SuperviseEntry{}) {
		t.Fatalf("health wake after terminal: %+v ok=%v retry=%v", e, ok, retry)
	}
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", ReasonLongPark, 7, EpisodeKey(now.Add(-6*time.Hour)),
		now.Add(-10*time.Hour), now.Add(-6*time.Hour), true, false, "done", doneWhen, "u", false, time.Time{}); ok || retry ||
		!reflect.DeepEqual(e, prompts.SuperviseEntry{}) {
		t.Fatalf("health wake with zero now: %+v ok=%v retry=%v", e, ok, retry)
	}
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", ReasonLongPark, 7, EpisodeKey(now.Add(-8*time.Hour)),
		now.Add(-10*time.Hour), now.Add(-6*time.Hour), true, false, "done", doneWhen, "u", false, now); ok || retry ||
		!reflect.DeepEqual(e, prompts.SuperviseEntry{}) {
		t.Fatalf("health wake with mismatched episode: %+v ok=%v retry=%v", e, ok, retry)
	}
	e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", ReasonNoProgress, 99, "",
		now.Add(-8*time.Hour), time.Time{}, false, false, "done", doneWhen, "u", false, now)
	want := HealthEntry("English", "s", "S", "t", "T", ReasonNoProgress, 8, doneWhen, "u", false)
	if !ok || retry || !reflect.DeepEqual(e, want) {
		t.Fatalf("legacy health wake = %+v ok=%v retry=%v, want %+v", e, ok, retry, want)
	}
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", ReasonNoProgress, 99, EpisodeKey(now.Add(-6*time.Hour)),
		now.Add(-6*time.Hour), time.Time{}, false, false, "done", doneWhen, "u", false, now); !ok || retry || e.Minutes != 6*60 {
		t.Fatalf("matching episode health wake = %+v ok=%v retry=%v", e, ok, retry)
	}
	if e, ok, retry := EntryForSignal("English", "s", "S", "t", "T", ReasonNoProgress, 99, "",
		now.Add(-20*time.Minute), time.Time{}, false, false, "done", doneWhen, "u", false, now); ok || retry ||
		!reflect.DeepEqual(e, prompts.SuperviseEntry{}) {
		t.Fatalf("fresh target health wake = %+v ok=%v retry=%v", e, ok, retry)
	}
}

func TestAgeHoursEdges(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		idle time.Time
		want int
	}{
		{"future", now.Add(time.Hour), 1},
		{"zero age", now, 1},
		{"59m59.999999999s", now.Add(-time.Hour + time.Nanosecond), 1},
		{"exact hour", now.Add(-time.Hour), 1},
		{"hour plus ns", now.Add(-time.Hour - time.Nanosecond), 1},
		{"just under two hours", now.Add(-2*time.Hour + time.Nanosecond), 1},
		{"exact two hours", now.Add(-2 * time.Hour), 2},
		{"23h59m", now.Add(-23*time.Hour - 59*time.Minute), 23},
		{"exact 24h", now.Add(-24 * time.Hour), 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgeHours(tc.idle, now); got != tc.want {
				t.Fatalf("AgeHours = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestContinuousParkStartEdges(t *testing.T) {
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if got := ContinuousParkStart(nil); !got.IsZero() {
		t.Fatalf("nil chain = %s, want zero", got)
	}
	if got := ContinuousParkStart([]ParkStep{}); !got.IsZero() {
		t.Fatalf("empty chain = %s, want zero", got)
	}
	if got := ContinuousParkStart([]ParkStep{NewParkStep(base, true)}); !got.Equal(base) {
		t.Fatalf("single parked = %s, want %s", got, base)
	}
	if got := ContinuousParkStart([]ParkStep{NewParkStep(base, false)}); !got.IsZero() {
		t.Fatalf("single unparked = %s, want zero", got)
	}
	allParked := []ParkStep{
		NewParkStep(base.Add(-3*time.Hour), true),
		NewParkStep(base.Add(-2*time.Hour), true),
		NewParkStep(base.Add(-time.Hour), true),
	}
	if got := ContinuousParkStart(allParked); !got.Equal(base.Add(-3 * time.Hour)) {
		t.Fatalf("all parked start = %s, want oldest", got)
	}
	multipleBreaks := []ParkStep{
		NewParkStep(base.Add(-5*time.Hour), true),
		NewParkStep(base.Add(-4*time.Hour), false),
		NewParkStep(base.Add(-3*time.Hour), true),
		NewParkStep(base.Add(-2*time.Hour), false),
		NewParkStep(base.Add(-time.Hour), true),
		NewParkStep(base, true),
	}
	if got := ContinuousParkStart(multipleBreaks); !got.Equal(base.Add(-time.Hour)) {
		t.Fatalf("last run start = %s, want %s", got, base.Add(-time.Hour))
	}
	sameInstant := []ParkStep{
		NewParkStep(base, false),
		NewParkStep(base, true),
		NewParkStep(base, true),
	}
	if got := ContinuousParkStart(sameInstant); !got.Equal(base) {
		t.Fatalf("same instant run = %s, want %s", got, base)
	}
}

func TestParkAnswerQuotesTitleAndCountsRefs(t *testing.T) {
	title := "Landing \"v2\"\nline"
	text := ParkAnswer("todo_src", "todo_tgt", title)
	if strings.Count(text, "todo_src") != 1 {
		t.Fatalf("source id count = %d in %q", strings.Count(text, "todo_src"), text)
	}
	if strings.Count(text, "todo_tgt") != 3 {
		t.Fatalf("target id count = %d in %q", strings.Count(text, "todo_tgt"), text)
	}
	if !strings.Contains(text, strconv.Quote(title)) {
		t.Fatalf("title was not Go-quoted: %q", text)
	}
	if SourceGone(false, true) {
		t.Fatal("open source with failedStart must not be gone")
	}
}

func TestPlanAccessorsAndTerminalOutcomeEdges(t *testing.T) {
	p := NewPlan("todo_src", "covered_by_health:t:health@x:source:todo_src", ReasonLongPark, 7)
	if p.SourceID() != "todo_src" || p.Key() != "covered_by_health:t:health@x:source:todo_src" ||
		p.Reason() != ReasonLongPark || p.Hours() != 7 {
		t.Fatalf("Plan accessors = %q/%q/%q/%d", p.SourceID(), p.Key(), p.Reason(), p.Hours())
	}
	if got := TerminalOutcome(true, false); got != "cancelled" {
		t.Fatalf("cancelled without failed start = %q", got)
	}
	if got := TerminalOutcome(false, false); got != "done" {
		t.Fatalf("plain terminal = %q", got)
	}
	if got := TerminalOutcome(false, true); got != "start_failed" {
		t.Fatalf("failed start = %q", got)
	}
}
