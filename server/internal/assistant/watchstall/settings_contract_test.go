package watchstall

import (
	"strings"
	"testing"
	"time"
)

func settingsFromPointers(maxWait, stallAfter, escalate *int) Settings {
	return Settings{stored{
		WatchMaxWaitMinutes:       maxWait,
		WatchStallAfterMinutes:    stallAfter,
		WatchStallEscalateMinutes: escalate,
	}}
}

type testFataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func requirePanicContains(t testFataler, want string, fn func()) {
	t.Helper()
	defer func() {
		got := recover()
		if got == nil {
			t.Fatalf("expected panic containing %q, got none", want)
		}
		if msg, ok := got.(string); !ok || !strings.Contains(msg, want) {
			t.Fatalf("panic = %v, want containing %q", got, want)
		}
	}()
	fn()
}

func TestSettingsAccessorBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  *int
		want int
	}{
		{"nil", nil, 240},
		{"zero", intPtr(0), 0},
		{"one", intPtr(1), 1},
		{"max", intPtr(1440), 1440},
		{"over max", intPtr(1441), 240},
		{"negative one", intPtr(-1), 240},
		{"negative many", intPtr(-1440), 240},
	} {
		t.Run("max_wait_"+tc.name, func(t *testing.T) {
			if got := MaxWaitMinutes(Settings{stored{WatchMaxWaitMinutes: tc.raw}}); got != tc.want {
				t.Fatalf("MaxWaitMinutes = %d, want %d", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		raw  *int
		want int
	}{
		{"nil", nil, 90},
		{"zero", intPtr(0), 0},
		{"one", intPtr(1), 1},
		{"max", intPtr(1440), 1440},
		{"over max", intPtr(1441), 90},
		{"negative one", intPtr(-1), 90},
	} {
		t.Run("stall_after_"+tc.name, func(t *testing.T) {
			if got := StallAfterMinutes(Settings{stored{WatchStallAfterMinutes: tc.raw}}); got != tc.want {
				t.Fatalf("StallAfterMinutes = %d, want %d", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		raw  *int
		want time.Duration
	}{
		{"nil", nil, 30 * time.Minute},
		{"min", intPtr(1), time.Minute},
		{"max", intPtr(120), 120 * time.Minute},
		{"zero", intPtr(0), 30 * time.Minute},
		{"over max", intPtr(121), 30 * time.Minute},
		{"negative", intPtr(-1), 30 * time.Minute},
	} {
		t.Run("escalate_"+tc.name, func(t *testing.T) {
			cfg := Settings{stored{WatchStallEscalateMinutes: tc.raw}}
			if got := EscalateDuration(cfg); got != tc.want {
				t.Fatalf("EscalateDuration = %s, want %s", got, tc.want)
			}
			if got, want := EscalateMinutes(cfg), int(tc.want/time.Minute); got != want {
				t.Fatalf("EscalateMinutes = %d, want %d", got, want)
			}
		})
	}

	cfg := settingsFromPointers(intPtr(120), intPtr(30), intPtr(15))
	for name, want := range map[string]int{
		"watch_max_wait_minutes":       120,
		"watch_stall_after_minutes":    30,
		"watch_stall_escalate_minutes": 15,
	} {
		if got := IntValue(cfg, name); got != want {
			t.Fatalf("IntValue(%q) = %d, want %d", name, got, want)
		}
	}
	for name, want := range map[string][2]int{
		"watch_max_wait_minutes":       {0, MaxWaitMaxMinutes},
		"watch_stall_after_minutes":    {0, StallAfterMaxMinutes},
		"watch_stall_escalate_minutes": {EscalateMinMinutes, EscalateMaxMinutes},
	} {
		lo, hi := IntRange(name)
		if lo != want[0] || hi != want[1] {
			t.Fatalf("IntRange(%q) = (%d,%d), want %v", name, lo, hi, want)
		}
	}
	for _, name := range []string{"unknown_setting", "", "watch_max_wait"} {
		requirePanicContains(t, "no watch-stall number "+name, func() { IntValue(cfg, name) })
		requirePanicContains(t, "no watch-stall number "+name, func() { IntRange(name) })
	}
}

func TestValidateWriteBoundariesAndOrder(t *testing.T) {
	if msg := settingsFromPointers(nil, nil, nil).Invalid(); msg != "" {
		t.Fatalf("nil fields must validate, got %q", msg)
	}
	valid := []struct {
		max, stall, esc *int
	}{
		{intPtr(0), nil, nil},
		{intPtr(1440), nil, nil},
		{nil, intPtr(0), nil},
		{nil, intPtr(1440), nil},
		{nil, nil, intPtr(1)},
		{nil, nil, intPtr(120)},
		{intPtr(240), intPtr(90), intPtr(30)},
	}
	for i, tc := range valid {
		if msg := settingsFromPointers(tc.max, tc.stall, tc.esc).Invalid(); msg != "" {
			t.Fatalf("valid case %d rejected: %q", i, msg)
		}
	}
	const (
		maxMsg   = "watch_max_wait_minutes must be an integer from 0 to 1440"
		stallMsg = "watch_stall_after_minutes must be an integer from 0 to 1440"
		escMsg   = "watch_stall_escalate_minutes must be an integer from 1 to 120"
	)
	invalid := []struct {
		name            string
		max, stall, esc *int
		want            string
	}{
		{"max negative", intPtr(-1), nil, nil, maxMsg},
		{"max over", intPtr(1441), nil, nil, maxMsg},
		{"stall negative", nil, intPtr(-1), nil, stallMsg},
		{"stall over", nil, intPtr(1441), nil, stallMsg},
		{"esc zero", nil, nil, intPtr(0), escMsg},
		{"esc negative", nil, nil, intPtr(-1), escMsg},
		{"esc over", nil, nil, intPtr(121), escMsg},
		{"max wins over others", intPtr(2000), intPtr(2000), intPtr(200), maxMsg},
		{"stall wins over esc", nil, intPtr(2000), intPtr(200), stallMsg},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if got := settingsFromPointers(tc.max, tc.stall, tc.esc).Invalid(); got != tc.want {
				t.Fatalf("Invalid = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestApplyPatchContract(t *testing.T) {
	on := true
	dst := Settings{stored{
		WatchStallGuard:           &on,
		WatchMaxWaitMinutes:       intPtr(60),
		WatchStallEscalateMinutes: intPtr(5),
	}}
	ApplyPatch(&dst, nil)
	if dst.v.WatchStallGuard == nil || !*dst.v.WatchStallGuard || *dst.v.WatchMaxWaitMinutes != 60 ||
		dst.v.WatchStallAfterMinutes != nil || *dst.v.WatchStallEscalateMinutes != 5 {
		t.Fatalf("nil patch changed destination: %+v", dst)
	}

	emptyPatch := Settings{}
	ApplyPatch(&dst, &emptyPatch)
	if dst.v.WatchStallGuard == nil || !*dst.v.WatchStallGuard || *dst.v.WatchMaxWaitMinutes != 60 ||
		dst.v.WatchStallAfterMinutes != nil || *dst.v.WatchStallEscalateMinutes != 5 {
		t.Fatalf("empty patch changed destination: %+v", dst)
	}

	partial := Settings{stored{WatchStallAfterMinutes: intPtr(30)}}
	ApplyPatch(&dst, &partial)
	if dst.v.WatchStallAfterMinutes == nil || *dst.v.WatchStallAfterMinutes != 30 {
		t.Fatalf("partial patch did not set stall_after: %+v", dst)
	}
	if dst.v.WatchStallGuard == nil || !*dst.v.WatchStallGuard || *dst.v.WatchMaxWaitMinutes != 60 || *dst.v.WatchStallEscalateMinutes != 5 {
		t.Fatalf("partial patch disturbed other fields: %+v", dst)
	}
	if partial.v.WatchStallGuard != nil || partial.v.WatchMaxWaitMinutes != nil || partial.v.WatchStallEscalateMinutes != nil {
		t.Fatalf("ApplyPatch mutated the patch: %+v", partial)
	}

	off := false
	full := Settings{stored{
		WatchStallGuard:           &off,
		WatchMaxWaitMinutes:       intPtr(0),
		WatchStallAfterMinutes:    intPtr(0),
		WatchStallEscalateMinutes: intPtr(120),
	}}
	ApplyPatch(&dst, &full)
	want := View{WatchStallGuard: false, WatchMaxWaitMinutes: 0, WatchStallAfterMinutes: 0, WatchStallEscalateMinute: 120}
	if got := Projection(dst); got != want {
		t.Fatalf("Projection after full patch = %+v, want %+v", got, want)
	}
	ApplyPatch(&dst, &full)
	if got := Projection(dst); got != want {
		t.Fatalf("second full patch changed projection: %+v", got)
	}
}

func TestMaxWaitBeforeUntilAndEscalateAfterContract(t *testing.T) {
	for _, tc := range []struct {
		maxWaitS  int
		remaining time.Duration
		want      bool
	}{
		{0, -time.Hour, true},
		{-1, 0, true},
		{-5, time.Hour, true},
		{1, time.Second, false},
		{1, time.Second + time.Nanosecond, true},
		{3599, time.Hour, true},
		{3600, time.Hour, false},
		{3600, time.Hour + time.Nanosecond, true},
		{7200, time.Hour, false},
		{1, -time.Second, false},
	} {
		if got := MaxWaitBeforeUntil(tc.maxWaitS, tc.remaining); got != tc.want {
			t.Fatalf("MaxWaitBeforeUntil(%d,%s) = %v, want %v", tc.maxWaitS, tc.remaining, got, tc.want)
		}
	}
	if got, want := MaxWaitOverUntilMessage(7200, "2026-12-13T12:00:00Z"),
		"watch max_wait_s (7200 seconds) must be shorter than the park until (2026-12-13T12:00:00Z); the until deadline owns the final wake"; got != want {
		t.Fatalf("MaxWaitOverUntilMessage = %q, want %q", got, want)
	}
	fallback := 10 * time.Minute
	for _, tc := range []struct {
		override int
		fallback time.Duration
		want     time.Duration
	}{
		{0, fallback, fallback},
		{-5, fallback, fallback},
		{1, fallback, time.Second},
		{120, fallback, 120 * time.Second},
		{0, 0, 0},
		{-1, -time.Minute, -time.Minute},
	} {
		if got := EscalateAfter(tc.override, tc.fallback); got != tc.want {
			t.Fatalf("EscalateAfter(%d,%s) = %s, want %s", tc.override, tc.fallback, got, tc.want)
		}
	}
}
