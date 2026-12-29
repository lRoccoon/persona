package watchstall

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWatchStallZeroAndNegativeTimeEdges(t *testing.T) {
	parkAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	lastChange := parkAt.Add(time.Hour)
	checkedLater := lastChange.Add(time.Nanosecond)
	failure := &assistantwire.TodoWaitWatchFailure{
		Code:    assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
		Message: "boom",
	}
	reading := func(checked, change time.Time, hash string, hit bool, fail *assistantwire.TodoWaitWatchFailure) db.ParkWatchObservation {
		return db.ParkWatchObservation{
			CheckedAt:    checked,
			LastChangeAt: change,
			Result:       proto.RoutineCheckResult{OutputHash: hash},
			Hit:          hit,
			Failure:      fail,
		}
	}
	repeated := reading(checkedLater, lastChange, "hash", false, nil)

	cases := []struct {
		name       string
		parkAt     time.Time
		obs        db.ParkWatchObservation
		maxWait    time.Duration
		stallAfter time.Duration
		now        time.Time
		wantKind   string
	}{
		{
			name: "now before park clock stays silent", parkAt: parkAt,
			obs:     reading(lastChange, lastChange, "hash", false, nil),
			maxWait: time.Hour, now: parkAt.Add(-time.Nanosecond),
		},
		{
			name: "zero park disables max_wait", parkAt: time.Time{},
			obs:     reading(lastChange, lastChange, "hash", false, nil),
			maxWait: time.Hour, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "zero now stays silent", parkAt: parkAt,
			obs: repeated, maxWait: time.Hour, stallAfter: time.Minute, now: time.Time{},
		},
		{
			name: "negative stallAfter disables unchanged", parkAt: parkAt,
			obs: repeated, stallAfter: -time.Minute, now: lastChange.Add(10 * time.Hour),
		},
		{
			name: "zero stallAfter disables unchanged", parkAt: parkAt,
			obs: repeated, stallAfter: 0, now: lastChange.Add(10 * time.Hour),
		},
		{
			name: "negative maxWait disables max_wait", parkAt: parkAt,
			obs:     reading(lastChange, lastChange, "hash", false, nil),
			maxWait: -time.Hour, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "zero lastChange skips unchanged", parkAt: parkAt,
			obs:        reading(parkAt.Add(time.Hour), time.Time{}, "hash", false, nil),
			stallAfter: time.Minute, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "zero checkedAt skips unchanged", parkAt: parkAt,
			obs:        reading(time.Time{}, lastChange, "hash", false, nil),
			stallAfter: time.Minute, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "failure skips unchanged", parkAt: parkAt,
			obs:        reading(checkedLater, lastChange, "hash", false, failure),
			stallAfter: time.Minute, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "failure still reaches max_wait", parkAt: parkAt,
			obs:     reading(checkedLater, lastChange, "hash", false, failure),
			maxWait: time.Hour, stallAfter: time.Minute, now: parkAt.Add(2 * time.Hour),
			wantKind: stallMaxWait,
		},
		{
			name: "hit skips both rules", parkAt: parkAt,
			obs:     reading(checkedLater, lastChange, "hash", true, nil),
			maxWait: time.Hour, stallAfter: time.Minute, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "equal checked and lastChange is not a repeat", parkAt: parkAt,
			obs:        reading(lastChange, lastChange, "hash", false, nil),
			stallAfter: time.Minute, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "checked before lastChange is not a repeat", parkAt: parkAt,
			obs:        reading(lastChange.Add(-time.Nanosecond), lastChange, "hash", false, nil),
			stallAfter: time.Minute, now: parkAt.Add(10 * time.Hour),
		},
		{
			name: "one nanosecond below unchanged bound", parkAt: parkAt,
			obs: repeated, stallAfter: 90 * time.Minute, now: lastChange.Add(90*time.Minute - time.Nanosecond),
		},
		{
			name: "unchanged fires at exact bound", parkAt: parkAt,
			obs: repeated, stallAfter: 90 * time.Minute, now: lastChange.Add(90 * time.Minute),
			wantKind: stallUnchanged,
		},
		{
			name: "one nanosecond below max_wait bound", parkAt: parkAt,
			obs:     reading(lastChange, lastChange, "hash", false, nil),
			maxWait: time.Hour, now: parkAt.Add(time.Hour - time.Nanosecond),
		},
		{
			name: "max_wait fires at exact bound", parkAt: parkAt,
			obs:     reading(lastChange, lastChange, "hash", false, nil),
			maxWait: time.Hour, now: parkAt.Add(time.Hour),
			wantKind: stallMaxWait,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := watchStall(tc.parkAt, tc.obs, tc.maxWait, tc.stallAfter, tc.now)
			if tc.wantKind == "" {
				if ok || got != (stallDecision{}) {
					t.Fatalf("got %+v ok=%v, want silent", got, ok)
				}
				return
			}
			if !ok || got.Kind != tc.wantKind {
				t.Fatalf("got %+v ok=%v, want kind %q", got, ok, tc.wantKind)
			}
			if tc.wantKind == stallMaxWait {
				if !got.Since.Equal(tc.parkAt) || got.Elapsed != tc.now.Sub(tc.parkAt) || got.Expected != tc.maxWait {
					t.Fatalf("max_wait fields = %+v", got)
				}
			} else if !got.Since.Equal(lastChange) || got.Elapsed != tc.now.Sub(lastChange) || got.Expected != tc.stallAfter {
				t.Fatalf("unchanged fields = %+v", got)
			}
		})
	}
}

func TestWatchStallPrecedenceTransitionAndKeyStability(t *testing.T) {
	parkAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	lastChange := parkAt.Add(30 * time.Minute)
	obs := db.ParkWatchObservation{
		CheckedAt:    lastChange.Add(time.Nanosecond),
		LastChangeAt: lastChange,
		Result:       proto.RoutineCheckResult{OutputHash: "abcdef0123456789"},
	}
	maxWait := time.Hour
	stallAfter := 90 * time.Minute

	if _, ok := watchStall(parkAt, obs, maxWait, stallAfter, parkAt.Add(maxWait-time.Nanosecond)); ok {
		t.Fatal("fired before max_wait bound")
	}
	first, ok := watchStall(parkAt, obs, maxWait, stallAfter, parkAt.Add(maxWait))
	if !ok || first.Kind != stallMaxWait {
		t.Fatalf("at max_wait bound: %+v ok=%v", first, ok)
	}
	second, ok := watchStall(parkAt, obs, maxWait, stallAfter, parkAt.Add(maxWait+30*time.Minute))
	if !ok || second.Kind != stallMaxWait || second.Key != first.Key || !second.Since.Equal(first.Since) {
		t.Fatalf("max_wait decision moved while unchanged was not due: first=%+v second=%+v", first, second)
	}
	if second.Elapsed <= first.Elapsed {
		t.Fatalf("max_wait elapsed did not advance: %s -> %s", first.Elapsed, second.Elapsed)
	}

	unchangedDeadline := lastChange.Add(stallAfter)
	if _, ok := watchStall(parkAt, obs, maxWait, stallAfter, unchangedDeadline.Add(-time.Nanosecond)); !ok {
		t.Fatal("expected max_wait one nanosecond before unchanged deadline")
	}
	third, ok := watchStall(parkAt, obs, maxWait, stallAfter, unchangedDeadline)
	if !ok || third.Kind != stallUnchanged {
		t.Fatalf("at unchanged deadline: %+v ok=%v", third, ok)
	}
	if want := "watch_stall@2026-12-18T10:00:00Z@abcdef012345"; third.Key != want {
		t.Fatalf("unchanged key = %q, want %q", third.Key, want)
	}
	if !third.Since.Equal(lastChange) || third.Elapsed != stallAfter || third.Expected != stallAfter {
		t.Fatalf("unchanged fields = %+v", third)
	}
	if third.Key == first.Key {
		t.Fatalf("unchanged and max_wait keys must be distinct, both %q", third.Key)
	}
	later, ok := watchStall(parkAt, obs, maxWait, stallAfter, parkAt.Add(5*time.Hour))
	if !ok || later.Kind != stallUnchanged || later.Key != third.Key || !later.Since.Equal(third.Since) {
		t.Fatalf("unchanged decision moved later: %+v", later)
	}
	if later.Elapsed <= third.Elapsed {
		t.Fatalf("unchanged elapsed did not advance: %s -> %s", third.Elapsed, later.Elapsed)
	}
}

func TestWatchStallKeyMicrosecondTruncation(t *testing.T) {
	parkAt := time.Date(2026, 12, 18, 10, 0, 0, 123456789, time.UTC)
	obs := db.ParkWatchObservation{
		CheckedAt:    parkAt.Add(time.Hour),
		LastChangeAt: parkAt.Add(time.Hour),
		Result:       proto.RoutineCheckResult{OutputHash: "hash"},
	}
	d1, ok := watchStall(parkAt, obs, time.Minute, 0, parkAt.Add(time.Minute))
	if !ok || d1.Kind != stallMaxWait {
		t.Fatalf("expected max_wait decision: %+v ok=%v", d1, ok)
	}
	const wantMax = "watch_max_wait@2026-12-18T10:00:00.123456Z"
	if d1.Key != wantMax {
		t.Fatalf("key = %q, want %q", d1.Key, wantMax)
	}
	sameMicro := parkAt.Add(210 * time.Nanosecond)
	d2, ok := watchStall(sameMicro, obs, time.Minute, 0, sameMicro.Add(time.Minute))
	if !ok || d2.Key != wantMax {
		t.Fatalf("same microsecond key = %q, want %q", d2.Key, wantMax)
	}
	nextMicro := parkAt.Add(time.Millisecond)
	d3, ok := watchStall(nextMicro, obs, time.Minute, 0, nextMicro.Add(time.Minute))
	if !ok || d3.Key != "watch_max_wait@2026-12-18T10:00:00.124456Z" {
		t.Fatalf("next microsecond key = %q", d3.Key)
	}

	repeated := db.ParkWatchObservation{
		CheckedAt:    parkAt.Add(time.Hour + time.Nanosecond),
		LastChangeAt: parkAt.Add(time.Hour),
		Result:       proto.RoutineCheckResult{OutputHash: "  abcdef0123456789  "},
	}
	du, ok := watchStall(parkAt, repeated, 0, 90*time.Minute, parkAt.Add(time.Hour+90*time.Minute))
	if !ok || du.Kind != stallUnchanged {
		t.Fatalf("expected unchanged decision: %+v ok=%v", du, ok)
	}
	const wantUnchanged = "watch_stall@2026-12-18T10:00:00.123456Z@abcdef012345"
	if du.Key != wantUnchanged {
		t.Fatalf("unchanged key = %q, want %q", du.Key, wantUnchanged)
	}
}

func TestHashPrefixContract(t *testing.T) {
	cases := []struct {
		hash string
		want string
	}{
		{"", "nohash"},
		{" \t\n ", "nohash"},
		{"abc", "abc"},
		{" abc ", "abc"},
		{"123456789012", "123456789012"},
		{"1234567890123", "123456789012"},
		{"  1234567890123  ", "123456789012"},
		{"abc def", "abc def"},
	}
	for _, tc := range cases {
		if got := hashPrefix(tc.hash); got != tc.want {
			t.Fatalf("hashPrefix(%q)=%q want %q", tc.hash, got, tc.want)
		}
	}
}

func TestEvaluateUntilGuardAndNilObservationEdges(t *testing.T) {
	parkAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	watch := db.ParkWatchCondition{MaxWaitS: 3600}
	cfg := Settings{}
	now := parkAt.Add(2 * time.Hour)
	until := parkAt.Add(10 * time.Hour)

	got, ok := Evaluate(cfg, parkAt, until, watch, nil, now)
	if !ok || got.Cause != CauseMaxWait {
		t.Fatalf("expected max_wait before until: %+v ok=%v", got, ok)
	}
	zeroObs := db.ParkWatchObservation{}
	gotZero, okZero := Evaluate(cfg, parkAt, until, watch, &zeroObs, now)
	if !okZero || gotZero != got {
		t.Fatalf("nil and zero observations differ: nil=%+v/%v zero=%+v/%v", got, ok, gotZero, okZero)
	}
	if _, ok := Evaluate(cfg, parkAt, until, watch, nil, until); ok {
		t.Fatal("until boundary must suppress the stall guard")
	}
	if _, ok := Evaluate(cfg, parkAt, until, watch, nil, until.Add(time.Nanosecond)); ok {
		t.Fatal("after until must stay suppressed")
	}
	if got, ok := Evaluate(cfg, parkAt, time.Time{}, watch, nil, now); !ok || got.Cause != CauseMaxWait {
		t.Fatalf("zero until must not suppress: %+v ok=%v", got, ok)
	}

	off := false
	if _, ok := Evaluate(Settings{stored{WatchStallGuard: &off}}, parkAt, until, watch, nil, now); ok {
		t.Fatal("guard off must suppress every rule")
	}
	disabled := db.ParkWatchCondition{MaxWaitS: -1, StallAfterS: -1}
	if _, ok := Evaluate(cfg, parkAt, until, disabled, nil, parkAt.Add(100*time.Hour)); ok {
		t.Fatal("per-watch disabled bounds must stay silent")
	}
	if _, ok := Evaluate(Settings{stored{WatchMaxWaitMinutes: intPtr(0), WatchStallAfterMinutes: intPtr(0)}}, parkAt, until, db.ParkWatchCondition{}, nil, parkAt.Add(100*time.Hour)); ok {
		t.Fatal("setting zero defaults must disable both detectors")
	}
}

func TestEvaluateDetailFallbacksAndBounds(t *testing.T) {
	parkAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	checkedAt := parkAt.Add(30 * time.Minute)
	watch := db.ParkWatchCondition{MaxWaitS: 3600, StallAfterS: 3600}
	now := parkAt.Add(5 * time.Hour)

	longSummary := strings.Repeat("alpha beta\n", 40) + "tail"
	obs := &db.ParkWatchObservation{
		CheckedAt:    checkedAt,
		LastChangeAt: parkAt.Add(time.Hour),
		Result: proto.RoutineCheckResult{
			Summary: longSummary,
			Reason:  "ignored reason",
		},
	}
	got, ok := Evaluate(Settings{}, parkAt, time.Time{}, watch, obs, now)
	if !ok || got.Cause != CauseMaxWait {
		t.Fatalf("expected max_wait: %+v ok=%v", got, ok)
	}
	if strings.Contains(got.Detail, "\n") || strings.Contains(got.Detail, "\t") {
		t.Fatalf("detail is not single line: %q", got.Detail)
	}
	if len([]rune(got.Detail)) > 600 {
		t.Fatalf("detail length %d exceeds bound: %q", len([]rune(got.Detail)), got.Detail)
	}
	wantSummary := specClipOneLine(longSummary, 300)
	if !strings.Contains(got.Detail, " Latest reading: "+wantSummary) {
		t.Fatalf("detail missing clipped summary %q: %q", wantSummary, got.Detail)
	}
	if strings.Contains(got.Detail, "ignored reason") {
		t.Fatalf("detail used reason despite a summary: %q", got.Detail)
	}
	if !strings.Contains(got.Detail, " (checked "+checkedAt.Format(time.RFC3339)+").") {
		t.Fatalf("detail missing checked stamp: %q", got.Detail)
	}
	if !strings.Contains(got.Detail, "The watch has waited ") || !strings.Contains(got.Detail, "past its maximum wait of ") {
		t.Fatalf("max_wait detail wording changed: %q", got.Detail)
	}

	longReason := strings.Repeat("gamma\ndelta ", 40)
	obsSummaryBlank := &db.ParkWatchObservation{
		CheckedAt: checkedAt,
		Result:    proto.RoutineCheckResult{Summary: " \n\t ", Reason: longReason},
	}
	gotReason, ok := Evaluate(Settings{}, parkAt, time.Time{}, watch, obsSummaryBlank, now)
	if !ok {
		t.Fatal("expected max_wait decision")
	}
	wantReason := specClipOneLine(longReason, 200)
	if !strings.Contains(gotReason.Detail, " Latest reading: "+wantReason) {
		t.Fatalf("detail missing clipped reason %q: %q", wantReason, gotReason.Detail)
	}

	obsBlank := &db.ParkWatchObservation{CheckedAt: checkedAt, Result: proto.RoutineCheckResult{Summary: "  ", Reason: "\n"}}
	gotBlank, ok := Evaluate(Settings{}, parkAt, time.Time{}, watch, obsBlank, now)
	if !ok {
		t.Fatal("expected max_wait decision")
	}
	if strings.Contains(gotBlank.Detail, "Latest reading") {
		t.Fatalf("blank reading text must not render a reading: %q", gotBlank.Detail)
	}
	if !strings.Contains(gotBlank.Detail, " (checked "+checkedAt.Format(time.RFC3339)+").") {
		t.Fatalf("detail lost checked stamp for blank reading: %q", gotBlank.Detail)
	}

	gotNil, ok := Evaluate(Settings{}, parkAt, time.Time{}, watch, nil, now)
	if !ok {
		t.Fatal("expected max_wait decision without observation")
	}
	if strings.Contains(gotNil.Detail, "Latest reading") || strings.Contains(gotNil.Detail, "(checked ") {
		t.Fatalf("nil observation detail invented a reading: %q", gotNil.Detail)
	}

	unchangedObs := &db.ParkWatchObservation{
		CheckedAt:    parkAt.Add(time.Hour + time.Nanosecond),
		LastChangeAt: parkAt.Add(time.Hour),
		Result:       proto.RoutineCheckResult{OutputHash: "hash"},
	}
	unchangedWatch := db.ParkWatchCondition{StallAfterS: 3600, MaxWaitS: -1}
	gotUnchanged, ok := Evaluate(Settings{}, parkAt, time.Time{}, unchangedWatch, unchangedObs, parkAt.Add(3*time.Hour))
	if !ok || gotUnchanged.Cause != CauseUnchanged {
		t.Fatalf("expected unchanged decision: %+v ok=%v", gotUnchanged, ok)
	}
	if !strings.Contains(gotUnchanged.Detail, "The watch reading stayed unchanged for ") ||
		!strings.Contains(gotUnchanged.Detail, "(limit 1h0m0s)") {
		t.Fatalf("unchanged detail wording changed: %q", gotUnchanged.Detail)
	}
}

func TestEvaluateWatchGateEdgesAndCauseClassification(t *testing.T) {
	parkAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	now := parkAt.Add(5 * time.Hour)
	until := parkAt.Add(10 * time.Hour)
	watch := db.ParkWatchCondition{MaxWaitS: 3600}
	for _, tc := range []struct {
		name    string
		stopped bool
		kind    string
		watch   *db.ParkWatchCondition
	}{
		{"stopped", true, "watch", &watch},
		{"http kind", false, "http", &watch},
		{"wrong case", false, "Watch", &watch},
		{"leading space", false, " watch", &watch},
		{"empty kind", false, "", &watch},
		{"nil watch", false, "watch", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := EvaluateWatch(Settings{}, tc.stopped, tc.kind, tc.watch, nil, parkAt, until, now); ok {
				t.Fatalf("gate admitted %+v", got)
			}
		})
	}
	want, wantOK := Evaluate(Settings{}, parkAt, until, watch, nil, now)
	got, ok := EvaluateWatch(Settings{}, false, "watch", &watch, nil, parkAt, until, now)
	if ok != wantOK || got != want {
		t.Fatalf("EvaluateWatch=%+v/%v want %+v/%v", got, ok, want, wantOK)
	}
	if !IsCause(CauseMaxWait) || !IsCause(CauseUnchanged) {
		t.Fatal("known causes must be classified as watch-stall causes")
	}
	for _, other := range []string{"", "watch_stall", "watch_max_wait ", "max_wait", "unchanged"} {
		if IsCause(other) {
			t.Fatalf("unexpected cause classification for %q", other)
		}
	}
}
