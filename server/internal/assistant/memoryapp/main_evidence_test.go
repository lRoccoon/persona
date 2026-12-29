package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLocalFactsPreserveOrder(t *testing.T) {
	rows := []Entry{{record: wire.MemoryEntry{ID: "a", Text: "pump 12345"}}, {record: wire.MemoryEntry{ID: "b", Text: "valve 123456"}}, {record: wire.MemoryEntry{ID: "c", Text: "pump 12345 schedule"}}}
	for _, tc := range []struct {
		q         string
		completed bool
		want      string
	}{
		{"pump schedule", true, ""}, {"pump schedule", false, "abc"}, {"pump schedule 12345", true, "ac"}, {"pump schedule 12345", false, "ac"},
	} {
		var got string
		for _, row := range LocalFacts(tc.q, append([]Entry(nil), rows...), tc.completed) {
			got += row.ID()
		}
		if got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
}

func TestDecisionListWordBoundaries(t *testing.T) {
	if !DecisionRelevant("Atlas supports Export、Import、Validate", "Atlas Import") {
		t.Fatal("joined separate command names")
	} // i18n-ignore
}

func TestOrderMainFactsKeepsEngineOrder(t *testing.T) {
	row := func(id, text string, inferred bool) Entry {
		w := wire.MemoryEntry{ID: id, Layer: "fact", Status: "active", SourceRef: "projects/example/summary.md", Text: text, Observation: inferred}
		if inferred {
			w.SourceRefs = []string{w.SourceRef}
		}
		e, ok, _ := FromWire(w)
		if !ok {
			t.Fatal("invalid fixture")
		}
		return e
	}
	engine := []Entry{row("a", "Turn the red lever.", true), row("b", "Pressure is 2 bar.", false), row("c", "Ask Rowan first.", true), row("a2", "turn the red lever", false)}
	local := []Entry{row("rule", "Drain the hose.", false), row("copy", "Pressure is 2 bar", false)}
	for _, tc := range []struct {
		engine, local []Entry
		want          string
	}{
		{engine, nil, "a b c"},
		{engine, local, "a b c rule"},
		{engine, []Entry{local[0], row("second", "Check the gauge.", false)}, "a b c rule second"},
		{engine[:1], local, "a rule copy"},
		{nil, local, "rule copy"},
		{nil, nil, ""},
	} {
		var got []string
		for _, e := range OrderMainFacts(tc.engine, tc.local) {
			got = append(got, e.ID())
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("got %v, want %q", got, tc.want)
		}
	}
}
