package panes

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

const (
	agyConvA = "aaaaaaaa-1111-4222-8333-444444444444"
	agyConvB = "bbbbbbbb-1111-4222-8333-444444444444"
	agyConvC = "cccccccc-1111-4222-8333-444444444444"
)

// agyHost is the answer of the host kind that lists each pane of rows once, with the conversation it names for it.
func agyHost(kind string, rows map[string]string) HostAnswer {
	listed, agy := []host.Agent{}, []AgyRow{}
	for pane, conversation := range rows {
		listed, agy = append(listed, host.Agent{PaneID: pane}), append(agy, NewAgyRow(pane, conversation))
	}
	return NewHostAnswer(kind, 1, listed, agy, nil)
}

// agyBook has each pane listed once, live under "row-<pane>", with the conversation the host names for it.
func agyBook(rows map[string]string) *PaneBook {
	agents, agy := map[string]host.Agent{}, map[string]AgyRow{}
	for pane, conversation := range rows {
		agents["row-"+pane], agy["row-"+pane] = host.Agent{PaneID: pane}, NewAgyRow(pane, conversation)
	}
	b := SeededForTest(nil, agents, nil)
	b.edit().agyLive = agy
	b.edit().acceptAnswer(agyHost(host.Herdr, rows))
	return &b
}

func TestAgyReportAfterAnother(t *testing.T) {
	t0, t1 := time.Unix(100, 0), time.Unix(200, 0)
	running := AgyReport{conversation: agyConvA, path: "a", event: "PreInvocation", at: t0, promptDigest: "turn", invocationSteps: 7, toolReports: 2, loopbackAddr: "addr", pid: 42}
	report := func(conversation, event string) AgyReport { return NewAgyReport(conversation, "new", event, t1) }
	for name, tc := range map[string]struct {
		in, want AgyReport
		shows    bool
	}{
		"a tool lands": {report(agyConvA, agyToolLanded).WithTurn("tool", 99, true),
			AgyReport{conversation: agyConvA, path: "a", event: "PreInvocation", at: t1, promptDigest: "turn", invocationSteps: 7, toolReports: 3, loopbackAddr: "addr", pid: 42}, true},
		"the turn stops": {report(agyConvA, "Stop").WithTurn("turn", 0, true),
			AgyReport{conversation: agyConvA, path: "new", event: "Stop", at: t1, promptDigest: "turn", invocationSteps: 7, settled: true, toolReports: 2, loopbackAddr: "addr", pid: 42}, true},
		"another prompt stops": {report(agyConvA, "Stop").WithTurn("other", 5, true),
			AgyReport{conversation: agyConvA, path: "new", event: "Stop", at: t1, promptDigest: "other", loopbackAddr: "addr", pid: 42}, true},
		"the next step": {report(agyConvA, "PreInvocation").WithTurn("turn", 8, true).WithProcess("addr2", 43),
			AgyReport{conversation: agyConvA, path: "new", event: "PreInvocation", at: t1, promptDigest: "turn", invocationSteps: 8, loopbackAddr: "addr2", pid: 43}, true},
		"another conversation": {report(agyConvB, agyToolLanded).WithTurn("", 99, true),
			AgyReport{conversation: agyConvB, path: "new", event: agyToolLanded, at: t1}, true},
	} {
		if got := tc.in.after(running); got != tc.want || running.shows(got) != tc.shows {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
	quiet := running
	quiet.path, quiet.at, quiet.loopbackAddr, quiet.pid = "b", t1, "addr2", 43
	if running.shows(quiet) {
		t.Error("the endpoint and the time alone made a new list")
	}
}

// A clear between a hook's judgement and its report ends the judgement, although no report was there before or after.
func TestAgyReportIsJudgedAgainAfterAClear(t *testing.T) {
	b := agyBook(map[string]string{"w1:p1": ""})
	judged := NewAgyJudged(b.View().AgyReport("w1:p1").Conversation(), b.View().AgyClearedSet("w1:p1"))
	b.ClearAgyPane(&rowGrants{}, "w1:p1", "", agyConvA)
	late := NewAgyReport(agyConvA, "", "Stop", time.Unix(1, 0))
	if _, ok := b.NoteAgyReport("w1:p1", judged, late); ok {
		t.Error("the report of a conversation left behind meanwhile was taken")
	}
	if b.SeedAgyParent("w1:p1", judged, agyConvA, late) {
		t.Error("a conversation left behind meanwhile came back through its subagent")
	}
	if got := b.View().AgyReport("w1:p1"); got != (AgyReport{}) {
		t.Errorf("the pane reports %+v", got)
	}
	judged = NewAgyJudged("", b.View().AgyClearedSet("w1:p1"))
	if _, ok := b.NoteAgyReport("w1:p1", judged, NewAgyReport(agyConvB, "", "Stop", time.Unix(1, 0))); !ok {
		t.Error("the fresh conversation was refused")
	}
	if _, ok := b.NoteAgyReport("w1:p1", judged, NewAgyReport(agyConvC, "", "Stop", time.Unix(1, 0))); ok {
		t.Error("a report judged against an older one was taken")
	}
}

// What a look led to is taken only while the look holds.
func TestAgySettleAfterTheLook(t *testing.T) {
	const pane, id = "w1:p1", "row-w1:p1"
	for name, tc := range map[string]struct {
		meanwhile func(b *PaneBook)
		want      AgySettled
	}{
		"nothing": {func(*PaneBook) {}, AgyTaken},
		"another report": {func(b *PaneBook) {
			b.NoteAgyReport(pane, NewAgyJudged("", nil), NewAgyReport(agyConvC, "", "Stop", time.Unix(1, 0)))
		}, AgyStale},
		"left behind":         {func(b *PaneBook) { b.edit().clearAgy(pane, agyConvB) }, AgyLeft},
		"another left behind": {func(b *PaneBook) { b.edit().clearAgy(pane, agyConvC) }, AgyStale},
		"another pane's": {func(b *PaneBook) {
			b.edit().acceptAnswer(agyHost(host.Orca, map[string]string{"orca:t:l": agyConvB}))
		}, AgyContested},
	} {
		b := agyBook(map[string]string{pane: agyConvA})
		b.edit().bindAgy(pane, NewAgyBinding(agyConvC, false, AgyPair{}))
		look, known, ok := b.LookAgy(id, pane)
		if !ok || known != "" {
			t.Fatalf("%s: look known %q ok %v", name, known, ok)
		}
		tc.meanwhile(b)
		next := NewAgyBinding(agyConvB, true, look.Pair()) // the reported conversation is a subagent of this one
		if got := b.SettleAgy(id, pane, look, next); got != tc.want {
			t.Errorf("%s: settled as %v, want %v", name, got, tc.want)
		}
		want := AgyBinding{}
		switch tc.want {
		case AgyTaken:
			want = next
		case AgyStale:
			want = NewAgyBinding(agyConvC, false, AgyPair{})
		}
		if got := b.View().AgyBound(pane); got != want {
			t.Errorf("%s: bound to %+v, want %+v", name, got, want)
		}
	}
}

func TestAgyLookEndsABindingNothingSpeaksFor(t *testing.T) {
	const pane = "w1:p1"
	b := agyBook(map[string]string{pane: agyConvA})
	bound := NewAgyBinding(agyConvA, true, NewAgyPair(agyConvA, ""))
	b.edit().bindAgy(pane, bound)
	if _, known, ok := b.LookAgy("row-"+pane, pane); !ok || known != agyConvA {
		t.Fatalf("a binding for these very reports was looked up again: %q %v", known, ok)
	}
	if _, _, ok := b.LookAgy("", pane); ok || b.View().AgyBound(pane) != (AgyBinding{}) {
		t.Error("the binding of a pane no row speaks for stayed")
	}
}

func TestSweepAgy(t *testing.T) {
	const pane = "w1:p1"
	now := time.Unix(1000, 0)
	own := map[string]bool{pane: true}
	idle := map[string]bool{pane: false}
	listed := map[string]host.Agent{"r": {PaneID: pane}}
	for name, tc := range map[string]struct {
		rows                   map[string]host.Agent
		scan                   AgyScan
		hosts                  string // what the host still names raw
		bound, report, cleared bool
		boundTo, reported      string
		reportAge              time.Duration
	}{
		"the fresh conversation is known": {rows: listed, scan: NewAgyScan(map[string]AgyRow{"r": NewAgyRow(pane, agyConvB)}, own, nil, idle, now),
			boundTo: agyConvB, reported: agyConvB, bound: true, report: true},
		"the host still names the old one": {rows: listed, scan: NewAgyScan(map[string]AgyRow{"r": NewAgyRow(pane, agyConvB)}, own, nil, idle, now),
			hosts: agyConvA, boundTo: agyConvB, reported: agyConvB, bound: true, report: true, cleared: true},
		"the fresh conversation is not known": {rows: listed, scan: NewAgyScan(map[string]AgyRow{"r": NewAgyRow(pane, "")}, own, nil, idle, now),
			reported: agyConvB, report: true, cleared: true},
		"another agent": {rows: listed, scan: NewAgyScan(nil, nil, nil, idle, now),
			boundTo: agyConvB, reported: agyConvB},
		"gone":                                {scan: NewAgyScan(nil, nil, nil, idle, now), boundTo: agyConvB, reported: agyConvB, reportAge: AgyReportGrace + 1},
		"gone, just reported":                 {scan: NewAgyScan(nil, nil, nil, idle, now), boundTo: agyConvB, reported: agyConvB, reportAge: AgyReportGrace, report: true},
		"gone, restarting":                    {scan: NewAgyScan(nil, nil, nil, own, now), reported: agyConvB, report: true, cleared: true},
		"gone, cleared since the scan looked": {scan: NewAgyScan(nil, nil, nil, nil, now), reported: agyConvB, report: true, cleared: true},
		"its host did not answer":             {scan: NewAgyScan(nil, nil, map[string]bool{host.Orca: true}, idle, now), reported: agyConvB, report: true, cleared: true},
	} {
		b := &PaneBook{}
		b.edit().clearAgy(pane, agyConvA)
		b.edit().agyReports = map[string]AgyReport{pane: NewAgyReport(tc.reported, "", "Stop", now.Add(-tc.reportAge))}
		if tc.boundTo != "" {
			b.edit().bindAgy(pane, NewAgyBinding(tc.boundTo, true, AgyPair{}))
		}
		if tc.hosts != "" {
			b.edit().acceptAnswer(NewHostAnswer(host.Herdr, 1, nil, nil, map[string]string{pane: tc.hosts}))
		}
		b.CommitScan(&rowGrants{}, NewScanPlan(b.View(), 0, 0, tc.rows, nil, tc.scan))
		bound, report, cleared := b.View().AgyBound(pane) != (AgyBinding{}), b.View().AgyReport(pane) != (AgyReport{}), b.View().AgyCleared(pane, agyConvA)
		if bound != tc.bound || report != tc.report || cleared != tc.cleared {
			t.Errorf("%s: bound %v report %v cleared %v, want %v %v %v", name, bound, report, cleared, tc.bound, tc.report, tc.cleared)
		}
	}
}

// The host and the hook of a pane have to agree, and no other pane may be reported in either conversation: two reports of
// one pane that differ both count against the others.
func TestAgyReportsOfContestedPanes(t *testing.T) {
	p1, p2, p3 := "w1:p1", "w1:p2", "w1:p3"
	for name, tc := range map[string]struct{ rows, hooks, want map[string]string }{
		"the host alone":              {rows: map[string]string{p1: agyConvA}, want: map[string]string{p1: agyConvA}},
		"both agree":                  {rows: map[string]string{p1: agyConvA}, hooks: map[string]string{p1: agyConvA}, want: map[string]string{p1: agyConvA}},
		"both differ":                 {rows: map[string]string{p1: agyConvA}, hooks: map[string]string{p1: agyConvB}},
		"two panes in one":            {rows: map[string]string{p1: "", p2: ""}, hooks: map[string]string{p1: agyConvA, p2: agyConvA}},
		"the second has moved on":     {rows: map[string]string{p1: "", p2: ""}, hooks: map[string]string{p1: agyConvA, p2: agyConvB}, want: map[string]string{p1: agyConvA, p2: agyConvB}},
		"a pane that differs blocks":  {rows: map[string]string{p1: agyConvA, p2: agyConvA, p3: agyConvB}, hooks: map[string]string{p2: agyConvB}},
		"and frees the one it leaves": {rows: map[string]string{p1: agyConvA, p2: agyConvA, p3: agyConvB}, hooks: map[string]string{p2: agyConvA}, want: map[string]string{p3: agyConvB}},
	} {
		b := agyBook(tc.rows)
		for pane, conversation := range tc.hooks {
			b.NoteAgyReport(pane, NewAgyJudged("", nil), NewAgyReport(conversation, "", "PreInvocation", time.Unix(1, 0)))
		}
		for pane := range tc.rows {
			if pair, _ := b.View().AgyReportsOf("row-"+pane, pane); pair.Agreed() != tc.want[pane] {
				t.Errorf("%s: %s is in %q, want %q", name, pane, pair.Agreed(), tc.want[pane])
			}
		}
	}
}
