package livesnapshot

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/prompts"
)

// KeepMissed keeps the missed scheduled runs for the main conversation and clears them for every other
// conversation, without touching the cached snapshot's rows.
func TestKeepMissedMainConversationKeepsRuns(t *testing.T) {
	at := time.Date(2030, 1, 2, 9, 30, 0, 0, time.UTC)
	rows := []prompts.SnapshotMiss{
		{At: at, Label: "nightly sync", Why: "timeout"},
		{At: at.Add(time.Hour), Label: "mail digest", Skipped: true},
	}
	cached := prompts.Snapshot{Now: at, Missed: rows, MissedTotal: 4}
	got := KeepMissed(cached, true)
	if got.MissedTotal != 4 || !slices.Equal(got.Missed, rows) {
		t.Fatalf("main snapshot missed = %+v, total %d; want rows %+v, total 4", got.Missed, got.MissedTotal, rows)
	}
	if text := prompts.RenderSnapshot(got); !strings.Contains(text, "nightly sync") || !strings.Contains(text, "mail digest") {
		t.Fatalf("main snapshot lost missed runs:\n%s", text)
	}
	if direct := KeepMissed(Direct(cached, "", false), true); direct.MissedTotal != 4 || !slices.Equal(direct.Missed, rows) ||
		!strings.Contains(prompts.RenderSnapshotDirect(direct, ""), "nightly sync") {
		t.Fatalf("main direct snapshot missed = %+v, total %d", direct.Missed, direct.MissedTotal)
	}
	if len(cached.Missed) != 2 || cached.MissedTotal != 4 || cached.Missed[0].Label != "nightly sync" {
		t.Fatalf("cached snapshot changed: %+v", cached)
	}
}

func TestKeepMissedOtherConversationsDropRuns(t *testing.T) {
	at := time.Date(2030, 1, 2, 9, 30, 0, 0, time.UTC)
	rows := []prompts.SnapshotMiss{{At: at, Label: "nightly sync", Why: "timeout"}}
	owner := prompts.SnapshotOwner{Origin: "side", Supervisor: "lead"}
	cached := prompts.Snapshot{
		Now:         at,
		Tasks:       []prompts.SnapshotTask{{ID: "task_side", Title: "side work", Owner: owner}},
		OpenTodos:   []prompts.SnapshotOpenTodo{{ID: "task_side", Title: "side work", Owner: owner}},
		Missed:      rows,
		MissedTotal: 3,
	}
	cases := []struct {
		name   string
		build  func() prompts.Snapshot
		render func(prompts.Snapshot) string
	}{
		{"ordinary conversation", func() prompts.Snapshot { return KeepMissed(Scope(cached, "side"), false) }, prompts.RenderSnapshot},
		{"direction leader direct profile", func() prompts.Snapshot { return KeepMissed(Direct(cached, "lead", true), false) },
			func(s prompts.Snapshot) string { return prompts.RenderSnapshotDirect(s, "") }},
		{"direction leader standard profile", func() prompts.Snapshot { return KeepMissed(Scope(cached, "lead"), false) }, prompts.RenderSnapshot},
		{"background supervisor", func() prompts.Snapshot { return KeepMissed(Scope(Background(cached), ""), false) }, prompts.RenderSnapshot},
		{"scheduled task conversation", func() prompts.Snapshot {
			scheduled := cached
			scheduled.NoOverview = true
			return KeepMissed(Scope(scheduled, ""), false)
		}, prompts.RenderSnapshot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.build()
			if got.Missed != nil || got.MissedTotal != 0 {
				t.Fatalf("missed = %+v, total %d; want cleared", got.Missed, got.MissedTotal)
			}
			if text := tc.render(got); strings.Contains(text, "nightly sync") {
				t.Fatalf("rendered snapshot still mentions the missed run:\n%s", text)
			}
		})
	}
	if len(cached.Missed) != 1 || cached.MissedTotal != 3 || cached.Missed[0].Label != "nightly sync" || cached.Missed[0].Why != "timeout" {
		t.Fatalf("cached snapshot changed: %+v", cached)
	}
	if rows[0].Label != "nightly sync" || rows[0].Why != "timeout" {
		t.Fatalf("shared missed rows changed: %+v", rows)
	}
}

func TestKeepMissedNilAndEmptyRuns(t *testing.T) {
	for _, tc := range []struct {
		name   string
		missed []prompts.SnapshotMiss
		total  int
	}{
		{"nil rows", nil, 0},
		{"empty rows", []prompts.SnapshotMiss{}, 0},
		{"empty rows with total", []prompts.SnapshotMiss{}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := KeepMissed(prompts.Snapshot{Missed: tc.missed, MissedTotal: tc.total}, true)
			if kept.MissedTotal != tc.total || (tc.missed == nil) != (kept.Missed == nil) || len(kept.Missed) != 0 {
				t.Fatalf("main snapshot missed = %#v, total %d; want %#v, total %d", kept.Missed, kept.MissedTotal, tc.missed, tc.total)
			}
			dropped := KeepMissed(prompts.Snapshot{Missed: tc.missed, MissedTotal: tc.total}, false)
			if dropped.Missed != nil || dropped.MissedTotal != 0 {
				t.Fatalf("other snapshot missed = %#v, total %d; want nil and 0", dropped.Missed, dropped.MissedTotal)
			}
		})
	}
}

// The briefing reads missed runs on its own (today.go), so clearing a side conversation's snapshot leaves the cached
// snapshot and an independently read briefing snapshot readable.
func TestKeepMissedLeavesBriefingReadable(t *testing.T) {
	at := time.Date(2030, 1, 2, 9, 30, 0, 0, time.UTC)
	cached := prompts.Snapshot{Now: at, Missed: []prompts.SnapshotMiss{{At: at, Label: "nightly sync", Why: "timeout"}}, MissedTotal: 1}
	briefing := cached
	side := KeepMissed(Scope(cached, "side"), false)
	if side.Missed != nil || side.MissedTotal != 0 {
		t.Fatalf("side snapshot missed = %+v, total %d; want cleared", side.Missed, side.MissedTotal)
	}
	if len(cached.Missed) != 1 || cached.MissedTotal != 1 {
		t.Fatalf("cached snapshot lost its missed runs: %+v", cached)
	}
	if text := prompts.RenderSnapshot(briefing); !strings.Contains(text, "nightly sync") {
		t.Fatalf("briefing snapshot lost its missed run:\n%s", text)
	}
}

func TestKeepMissedRapidMainOnly(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "rows")
		total := rapid.IntRange(0, 9).Draw(rt, "total")
		if total < n {
			total = n
		}
		main := rapid.Bool().Draw(rt, "main")
		scoped := rapid.Bool().Draw(rt, "scoped")
		background := rapid.Bool().Draw(rt, "background")
		at := time.Date(2030, 1, 2, 9, 30, 0, 0, time.UTC)
		rows := make([]prompts.SnapshotMiss, n)
		for i := range rows {
			rows[i] = prompts.SnapshotMiss{
				At:      at.Add(time.Duration(i) * time.Hour),
				Label:   fmt.Sprintf("missed-%d", i),
				Why:     fmt.Sprintf("reason-%d", i),
				Skipped: i%2 == 0,
			}
		}
		owner := prompts.SnapshotOwner{Origin: "side", Supervisor: "lead"}
		cached := prompts.Snapshot{
			Now:         at,
			Tasks:       []prompts.SnapshotTask{{ID: "task_side", Owner: owner}},
			OpenTodos:   []prompts.SnapshotOpenTodo{{ID: "task_side", Owner: owner}},
			Missed:      rows,
			MissedTotal: total,
		}
		var got prompts.Snapshot
		var text string
		switch {
		case main:
			got = KeepMissed(Scope(cached, ""), true)
			text = prompts.RenderSnapshot(got)
		case scoped:
			got = KeepMissed(Scope(cached, "side"), false)
			text = prompts.RenderSnapshot(got)
		case background:
			got = KeepMissed(Scope(Background(cached), ""), false)
			text = prompts.RenderSnapshot(got)
		default:
			got = KeepMissed(Direct(cached, "lead", true), false)
			text = prompts.RenderSnapshotDirect(got, "")
		}
		if main {
			if got.MissedTotal != total || !slices.Equal(got.Missed, rows) {
				rt.Fatalf("main snapshot missed = %+v, total %d; want %+v, total %d", got.Missed, got.MissedTotal, rows, total)
			}
			for i := range rows {
				if !strings.Contains(text, rows[i].Label) {
					rt.Fatalf("main snapshot missing %q:\n%s", rows[i].Label, text)
				}
			}
		} else {
			if got.Missed != nil || got.MissedTotal != 0 {
				rt.Fatalf("other snapshot missed = %+v, total %d; want cleared", got.Missed, got.MissedTotal)
			}
			for i := range rows {
				if strings.Contains(text, rows[i].Label) {
					rt.Fatalf("other snapshot mentions %q:\n%s", rows[i].Label, text)
				}
			}
		}
		if len(cached.Missed) != n || cached.MissedTotal != total || !slices.Equal(cached.Missed, rows) {
			rt.Fatalf("cached snapshot changed: %+v", cached)
		}
		for i := range rows {
			if rows[i].Label != fmt.Sprintf("missed-%d", i) || rows[i].Why != fmt.Sprintf("reason-%d", i) {
				rt.Fatalf("shared rows changed: %+v", rows)
			}
		}
	})
}
