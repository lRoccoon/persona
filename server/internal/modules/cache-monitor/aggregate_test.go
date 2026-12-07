package cachemonitor

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestAggregateWindowsAndGaps(t *testing.T) {
	end := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	begin := end.Add(-7 * 24 * time.Hour)
	const cold = `{"input":50000,"output":200}`
	const warm = `{"input":4,"cacheRead":90,"cacheWrite":6,"cacheWrite1h":6,"output":120,"reasoning":10}`
	var records []tokenuse.Record
	for i, gap := range []time.Duration{time.Minute, 5 * time.Minute, 10 * time.Minute, time.Hour, time.Hour + time.Nanosecond} {
		session := fmt.Sprint(i)
		records = append(records,
			fixtureStep(t, begin.Add(-gap), "codex", session, "prior-"+session, "gpt-5.4", warm),
			fixtureStep(t, begin, "codex", session, "wake-"+session, "gpt-5.4", cold))
	}
	records = append(records,
		fixtureStep(t, end.Add(-time.Hour), "agy", "1", "first-agy", "gpt-5.4", cold),
		fixtureStep(t, end.Add(-time.Minute), "codex", "only", "warm", "gpt-5.4", warm),
		fixtureStep(t, end.Add(-time.Minute), "codex", "only", "warm", "gpt-5.4", warm),
		fixtureStep(t, end.Add(-time.Minute), "pi", "zero", "zero", "gpt-5.4", ""),
		fixtureStep(t, end, "pi", "ends", "ends", "gpt-5.4", warm))
	got := aggregate(records, end)
	for _, s := range got[:2] {
		if s.total.steps != 2 || s.total.cold != 0 || len(s.groups) != 2 || s.gaps[0].steps != 2 {
			t.Fatalf("short window: %+v", s)
		}
		if ratio, _ := s.groups[group{"codex", "gpt-5.4"}].hit(); ratio != .9 {
			t.Fatalf("hit %v, want 90 / (4 + 6 + 90)", ratio)
		}
	}
	s := got[2]
	if s.total.steps != 7 || s.total.cold != 5 || s.total.coldInput != 250_000 {
		t.Fatalf("7d totals: %+v", s.total)
	}
	for i, m := range s.gaps[1:] {
		if m.steps != 1 || m.cold != 1 {
			t.Errorf("gap %d: %+v", i+1, m)
		}
	}
}

func TestAgyInputIsAlreadyNetNew(t *testing.T) {
	parser := tokenuse.NewAgyParser()
	record, ok := parser.Line([]byte(`{"type":"PLANNER_RESPONSE","step_index":3,"created_at":"2026-01-02T02:59:00.123456789Z","status":"FINISHED","model":"gemini-2.5-pro","usage":{"input_tokens":25,"cache_read_tokens":70,"cache_write_tokens":5,"output_tokens":30}}`))
	if !ok || record.Time.Nanosecond() != 123456789 || record.Input != 25 || record.CacheRead != 70 || record.CacheWrite != 5 || record.Output != 30 {
		t.Fatalf("AGY step: %+v", record)
	}
	record.Session = "session"
	recent := aggregate([]tokenuse.Record{record}, record.Time.Add(time.Second))[0]
	if got, _ := recent.total.hit(); got != .7 {
		t.Fatalf("AGY hit = %v, want 70 / (25 + 5 + 70)", got)
	}
}

func TestColdWakeBoundary(t *testing.T) {
	now := time.Now()
	records := []tokenuse.Record{
		fixtureStep(t, now.Add(-4*time.Second), "pi", "s", "first", "gpt-5.4", `{"input":50000}`),
		fixtureStep(t, now.Add(-3*time.Second), "pi", "s", "smaller", "gpt-5.4", `{"input":49999}`),
		fixtureStep(t, now.Add(-2*time.Second), "pi", "s", "hit", "gpt-5.4", `{"input":50000,"cacheRead":1}`),
		fixtureStep(t, now.Add(-time.Second), "pi", "s", "cold", "gpt-5.4", `{"input":50000}`),
	}
	if got := aggregate(records, now)[0].total; got.cold != 1 || got.coldInput != coldInput {
		t.Fatalf("cold wake = %+v", got)
	}
}

func TestOutputOnlyDoesNotShowZeroHit(t *testing.T) {
	var m metrics
	m.add(fixtureStep(t, time.Now(), "pi", "s", "1", "gpt-5.4", `{"output":10}`).Tokens, false)
	if m.steps != 1 || percent(m) != "—" {
		t.Fatalf("output-only metric: %+v, %s", m, percent(m))
	}
}

func fixtureStep(t *testing.T, at time.Time, engine, session, key, model, usage string) tokenuse.Record {
	t.Helper()
	var r tokenuse.Record
	if usage != "" {
		line := fmt.Sprintf(`{"type":"message","id":%q,"timestamp":%q,"message":{"role":"assistant","model":%q,"usage":%s}}`,
			key, at.UTC().Format(time.RFC3339Nano), model, usage)
		var ok bool
		r, ok = tokenuse.PiParser(engine).Line([]byte(line))
		if !ok {
			t.Fatal("invalid synthetic usage fixture")
		}
	} else {
		r.Time, r.Agent = at, engine
	}
	r.Session, r.Key = session, key
	return r
}
