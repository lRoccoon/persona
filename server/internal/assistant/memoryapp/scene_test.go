package memoryapp

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMemorySceneIsolation(t *testing.T) {
	s := NewScene("team", "work", []string{"one", "two"}, "")
	for _, d := range []string{"life", "health", "future"} {
		if s.Includes(Entry{record: wire.MemoryEntry{Domain: d}}) {
			t.Fatal(d)
		}
	}
	if s.Includes(Entry{record: wire.MemoryEntry{Subjects: []string{"track:life"}}}) || s.Includes(Entry{record: wire.MemoryEntry{}}) || !s.Includes(Entry{record: wire.MemoryEntry{Domain: "general"}}) {
		t.Fatal("legacy or general")
	}
	if !s.Includes(Entry{record: wire.MemoryEntry{Subjects: []string{"SCOPE:PROJECT: Two "}}}) || s.Includes(Entry{record: wire.MemoryEntry{Subjects: []string{"scope:project:"}}}) {
		t.Fatal("legacy project normalization")
	}
	if s.Narrow("life", nil, "") || s.Narrow("work", nil, "three") || !s.Narrow("work", []string{"stance"}, "two") {
		t.Fatal("scope widening")
	}
	if s.Includes(Entry{record: wire.MemoryEntry{Layer: "fact"}}) || !s.Includes(Entry{record: wire.MemoryEntry{Layer: "stance", Domain: "work"}}) {
		t.Fatal("layers")
	}
}

func TestMemorySceneNarrowRecallUnspacedVsSpace(t *testing.T) {
	allQuery, ok := memrecall.ParseQuery("", "all", false, false)
	if !ok {
		t.Fatal("parse all query")
	}
	autoQuery, ok := memrecall.ParseQuery("deploy", "auto", false, false)
	if !ok {
		t.Fatal("parse auto query")
	}
	beta := Entry{record: wire.MemoryEntry{ID: "qa-beta", Text: "deploy beta", Subjects: []string{"scope:project:proj-beta"}, Status: "active"}}
	alpha := Entry{record: wire.MemoryEntry{ID: "qa-alpha", Text: "deploy alpha", Subjects: []string{"scope:project:proj-alpha"}, Status: "active"}}

	// Unspaced leader bound to proj-alpha: channel="all" without an explicit project clears default project scope.
	unspacedAll := NewScene("", "", []string{"proj-alpha"}, "")
	if !unspacedAll.NarrowRecall(allQuery, "") || !unspacedAll.Includes(beta) || !unspacedAll.Includes(alpha) {
		t.Fatal("unspaced channel=all must include cross-project entries")
	}
	// Unspaced leader with explicit project on channel="all" stays scoped to that project.
	unspacedExplicit := NewScene("", "", []string{"proj-alpha"}, "")
	if !unspacedExplicit.NarrowRecall(allQuery, "proj-alpha") || unspacedExplicit.Includes(beta) || !unspacedExplicit.Includes(alpha) {
		t.Fatal("unspaced channel=all with explicit project must exclude other projects")
	}
	// Unspaced leader with channel="auto" retains default project scope.
	unspacedAuto := NewScene("", "", []string{"proj-alpha"}, "")
	if !unspacedAuto.NarrowRecall(autoQuery, "proj-alpha") || unspacedAuto.Includes(beta) || !unspacedAuto.Includes(alpha) {
		t.Fatal("unspaced auto recall must keep bound project scope")
	}
	// Named space bound to proj-alpha: channel="all" must NEVER widen out of the space's bound projects or domain.
	spaced := NewScene("team", "work", []string{"proj-alpha"}, "track")
	if !spaced.NarrowRecall(allQuery, "") || spaced.Includes(beta) || !spaced.Includes(alpha) {
		t.Fatal("named space channel=all must preserve space project isolation")
	}
	if spaced.Includes(Entry{record: wire.MemoryEntry{ID: "p", Domain: "life", Text: "personal", Status: "active"}}) {
		t.Fatal("named space channel=all must preserve space domain isolation")
	}
}

func TestMemorySceneLimitedRequiresEvidence(t *testing.T) {
	p := CurrentPlace(SystemPersona, "team", "", "session")
	x := qaPlace(proto.AssistantEntryPlaceProject, "two")
	w := qaWhere("limited", []proto.AssistantEntryPlace{x}, nil)
	if !whereAllows(w, p, false) || Located(w, p, false, nil) || Located(w, p, true, nil) || !Located(w, p, false, []string{"one", "two"}) {
		t.Fatal("limited")
	}
	w.Excluded = []proto.AssistantEntryPlace{x}
	if Located(w, p, false, []string{"one", "two"}) {
		t.Fatal("excluded")
	}
}

func TestMemorySceneSpeakerAndLegacy(t *testing.T) {
	w := wire.MemoryEntry{ID: "a", Text: "example", Status: "active", Subjects: []string{"topic"}}
	e, ok, _ := FromWire(w)
	if !ok || e.record.Topic != "topic" || e.Guarded("") != w.Text {
		t.Fatal(e)
	}
	no := false
	w.SpeakerVerified = &no
	e, ok, _ = FromWire(w)
	if !ok || !strings.Contains(e.Guarded(""), "来源未标说话人") || !strings.Contains(e.Guarded("English"), "Verify with the user") || !strings.Contains(e.Guarded("日本語"), "発言者") {
		t.Fatal(e.Guarded(""))
	}
	w.UpdatedAt = "bad"
	if _, ok, _ := FromWire(w); ok {
		t.Fatal("invalid date")
	}
}

func TestSceneRecallOverflowsStayReachable(t *testing.T) {
	no := false
	scene := NewScene("team", "work", []string{"demo"}, "").WithQuery("roadmap")
	req := scene.Request(true)
	if req.Space != "team" || req.Domain != "work" || req.Query != "roadmap" || len(req.Projects) != 1 || strings.Join(req.Layers, ",") != "domain_principle,stance" {
		t.Fatal(req)
	}
	pool, _, _, _ := BatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: "legacy", Status: "active", Text: "roadmap changed", Subjects: []string{"project:demo"}},
		{ID: "other", Status: "active", Text: "roadmap elsewhere", Subjects: []string{"scope:project:other"}},
		{ID: "hidden", Status: "active", Text: "roadmap personal", Domain: "health"},
		{ID: "core", Status: "active", Text: strings.Repeat("a", 3900), Standing: true},
	}}})
	live, ok, _ := FromWire(wire.MemoryEntry{ID: "stance", Status: "active", Text: "check assumptions", Layer: "stance", Domain: "work", Topic: "roadmap", SpeakerVerified: &no})
	if !ok {
		t.Fatal("invalid fixture")
	}
	var visible []Entry
	for _, e := range Combine([]Entry{live}, pool) {
		if scene.Includes(e) {
			visible = append(visible, e)
		}
	}
	text, items := scene.Dynamic(visible, "English", 2560, memrecall.NewTurnDedup(), strings.ToLower, func(Entry) string { return "" }, nil)
	if len(items) != 2 || strings.Contains(text, "elsewhere") || strings.Contains(text, "personal") || !strings.Contains(text, "Verify with the user") || !strings.Contains(text, "roadmap changed") {
		t.Fatal(text)
	}
	for _, lang := range []string{"English", "日本語", ""} {
		block, kept := Standing(scene.Entries(visible, lang), lang, 4096)
		if len(block) > 4096 || len(kept) == 0 {
			t.Fatal(len(block))
		}
	}
}

func TestStandingPinRechecksScopeAndSpeaker(t *testing.T) {
	no := false
	original, _, _ := FromWire(wire.MemoryEntry{ID: "rule", Status: "active", Standing: true, Domain: "work", Text: "first", SpeakerVerified: &no})
	var pins Pins
	pins.Open("machine", "session", "").Remember([]Entry{original}, []proto.AssistantEntry{original.Assistant("")})
	same, _, _ := FromWire(wire.MemoryEntry{ID: "rule", Status: "active", Standing: true, Domain: "work", Text: "first", SpeakerVerified: &no})
	got := pins.Open("machine", "session", "").Select([]Entry{same})
	if len(got) != 1 || got[0].record.Text != "first" || got[0].Guarded("en") == got[0].record.Text {
		t.Fatal(got)
	}
	changed, _, _ := FromWire(wire.MemoryEntry{ID: "rule", Status: "active", Standing: true, Domain: "work", Text: "next"})
	if got := pins.Open("machine", "session", "").Select([]Entry{changed}); len(got) != 1 || got[0].record.Text != "next" {
		t.Fatal(got)
	}
	changed.record.Domain = "health"
	pins.Reset("machine", "session")
	if got := pins.Open("machine", "session", "").Select([]Entry{changed}); len(got) != 1 || got[0].record.Text != "next" || got[0].domain() != "health" {
		t.Fatal(got)
	}
}

func TestStandingRejectsTaskOnly(t *testing.T) {
	w := qaWhere("limited", []proto.AssistantEntryPlace{qaPlace(proto.AssistantEntryPlaceTask, "a")}, nil)
	place := CurrentPlace(SystemPersona, "team", "", "a")
	if located(w, place, false, nil, true) || !Located(w, place, false, nil) {
		t.Fatal("task-only context")
	}
}

func TestStandingSkipsOversizedRowsWhole(t *testing.T) {
	entries := []proto.AssistantEntry{{ID: "small", Text: "kept"}, {ID: "large", Text: strings.Repeat("a", 4096)}}
	block, kept := Standing(entries, "", 4096)
	if len(block) > 4096 || len(kept) != 1 || kept[0].ID != "small" {
		t.Fatal(len(block), len(kept))
	}
}

func TestMemoryRecoveryRetryKeepsSameVersion(t *testing.T) {
	var p Pins
	first := p.Open("host", "chat", "")
	recovered := p.Open("host", "chat", "revision")
	if first == recovered || recovered != p.Open("host", "chat", "revision") || recovered != p.Open("host", "chat", "") || recovered == p.Open("host", "chat", "next") {
		t.Fatal("unexpected checkpoint transition")
	}
}

func TestMemorySceneOwnsFilterAndSourceData(t *testing.T) {
	projects := []string{"demo"}
	layers := []string{"stance"}
	scene := NewScene("team", "work", projects, "track")
	if !scene.Narrow("work", layers, "") {
		t.Fatal("valid filters rejected")
	}
	projects[0] = "other"
	layers[0] = "fact"
	request := scene.Request(false)
	request.Projects[0] = "other"
	request.Layers[0] = "fact"
	verified := false
	w := wire.MemoryEntry{ID: "a", Status: "active", Text: "example", Domain: "work", Layer: "stance", Subjects: []string{"project:demo"}, SpeakerVerified: &verified}
	w.Where = &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "demo"}}}
	e, ok, _ := FromWire(w)
	projected := e.Assistant("en")
	projected.Tag[0] = "project:other"
	projected.Where.Places[0].ID = "other"
	if e.record.Subjects[0] != "project:demo" || e.where.Places[0].ID != "demo" {
		t.Fatal("projection changed cached scope")
	}
	w.Subjects[0] = "project:other"
	verified = true
	if !ok || !scene.Includes(e) || e.Guarded("en") == w.Text {
		t.Fatal("mutated scene or attribution")
	}
	if scene.Includes(Entry{record: w}) {
		t.Fatal("project filter changed")
	}
}

func TestMemoryPinEvictsLeastRecentlyUsed(t *testing.T) {
	var pins Pins
	main := pins.Open("box", "main", "")
	first := pins.Open("box", "first", "")
	for i := range 1100 {
		pins.Open("box", strconv.Itoa(i), "")
		if pins.Open("box", "main", "") != main {
			t.Fatal("active session evicted")
		}
	}
	if pins.Open("box", "first", "") == first {
		t.Fatal("idle session retained")
	}
}

func TestMemoryWorkRequiresEvidenceForLegacyEntries(t *testing.T) {
	s := NewScene("team", "work", []string{"alpha"}, "track")
	for _, tc := range []struct {
		row  wire.MemoryEntry
		want bool
	}{
		{wire.MemoryEntry{}, false},
		{wire.MemoryEntry{Layer: "interaction_rule"}, true},
		{wire.MemoryEntry{OriginSpace: "team"}, true},
		{wire.MemoryEntry{OriginSpace: "other"}, false},
		{wire.MemoryEntry{Subjects: []string{"track:work"}}, true},
		{wire.MemoryEntry{Subjects: []string{"track:life", "project:alpha"}}, false},
		{wire.MemoryEntry{Domain: "health", Layer: "interaction_rule"}, false},
		{wire.MemoryEntry{Domain: "life", OriginSpace: "team"}, false},
		{wire.MemoryEntry{Subjects: []string{"project:alpha"}}, true},
		{wire.MemoryEntry{Subjects: []string{"project:beta"}}, false},
	} {
		if s.Includes(Entry{record: tc.row}) != tc.want {
			t.Fatal(tc)
		}
	}
	for _, tc := range []struct {
		kind proto.AssistantEntryPlaceKind
		id   string
		want bool
	}{
		{proto.AssistantEntryPlaceSpace, "team", true}, {proto.AssistantEntryPlaceProject, "alpha", true},
		{proto.AssistantEntryPlaceSystem, SystemPersona, false}, {proto.AssistantEntryPlaceSpace, "other", false},
	} {
		w := qaWhere("limited", []proto.AssistantEntryPlace{qaPlace(tc.kind, tc.id)}, nil)
		if s.Includes(Entry{where: w}) != tc.want {
			t.Fatal(tc)
		}
	}
	unbound := NewScene("team", "work", nil, "track")
	if !unbound.Narrow("general", nil, "beta") || unbound.Includes(Entry{record: wire.MemoryEntry{Subjects: []string{"project:beta"}}}) {
		t.Fatal("tool filter widened the space")
	}
	invalid := NewScene("team", "", nil, "track")
	if invalid.Includes(Entry{record: wire.MemoryEntry{Domain: "life"}}) || invalid.Narrow("general", nil, "") {
		t.Fatal("invalid space failed open")
	}
}

func TestMemorySceneSemanticAndLocalMatching(t *testing.T) {
	for _, tc := range []struct {
		q, body, topic string
		semantic, want bool
	}{
		{"roadmap", "check assumptions", "", true, true},
		{"roadmap", "check assumptions", "", false, false},
		{"这个问题怎么处理", "需要处理一个问题", "", false, false}, // i18n-ignore
		{"这个问题怎么处理", "这个问题怎么处理", "", false, false}, // i18n-ignore
		{"申请预算", "预算", "", false, false},           // i18n-ignore
		{"申请预算", "申请预算", "", false, true},          // i18n-ignore
		{"申请预算", "example", "预算", false, true},     // i18n-ignore
		{"怎么处理", "example", "处理", false, false},    // i18n-ignore
		{"LT", "verify LT", "", false, true}, {"Q1", "verify Q1", "", false, true},
		{"PR", "example", "PR", false, true}, {"AI", "example", "AI", false, true},
		{"MAIL", "verify AI", "", false, false}, {"ai", "verify AI", "", false, false},
	} {
		s := NewScene("team", "work", nil, "track").WithQuery(tc.q)
		e := Entry{record: wire.MemoryEntry{ID: "sample", Text: tc.body, Topic: tc.topic, Layer: "stance", Domain: "work"}}.AtSource("source", true, tc.semantic)
		d := memrecall.NewTurnDedup()
		render := func(limit int) int {
			_, rows := s.Dynamic([]Entry{e}, "English", limit, d, strings.ToLower, func(Entry) string { return "" }, nil)
			return len(rows)
		}
		if render(1) != 0 || (render(2560) == 1) != tc.want || render(2560) != 0 {
			t.Fatal(tc)
		}
	}
}

func TestMainFactsCarryEveryEntryOnce(t *testing.T) {
	var entries []Entry
	for i, text := range []string{strings.Repeat("x", 4000), "warehouse delivery today", "warehouse delivery today", "warehouse delivery later", "warehouse delivery tomorrow", "warehouse delivery next week"} {
		entries = append(entries, Entry{record: wire.MemoryEntry{ID: strconv.Itoa(i), Status: "active", Layer: "fact", Text: text}}.AtSource("source", true, true))
	}
	if !entries[1].AutoFact() || entries[1].AtSource("source", true, false).AutoFact() {
		t.Fatal("query evidence")
	}
	d := memrecall.NewTurnDedup()
	text, sent, shown := MainFactsWithInjections(entries, "English", d, strings.ToLower)
	if len(sent) != 5 || len(shown) != len(sent) || strings.Count(text, "today") != 1 || !strings.Contains(text, "xxx") || !strings.Contains(text, "next week") {
		t.Fatalf("sent %d, shown %d", len(sent), len(shown))
	}
	if text, _ := MainFacts(entries, "English", d, strings.ToLower); text != "" {
		t.Fatal("repeated fact")
	}
}

func TestAutoFactPolicy(t *testing.T) {
	fact := Entry{sceneMatched: true, record: wire.MemoryEntry{Layer: "fact", Status: "active"}}
	for _, change := range []func(*Entry){
		func(e *Entry) { e.record.Subjects = []string{"track:health"} },
		func(e *Entry) { e.record.Standing = true },
		func(e *Entry) { e.where = &proto.AssistantEntryWhere{} },
		func(e *Entry) { e.record.Layer = "stance" },
	} {
		e := fact
		change(&e)
		if e.AutoFact() {
			t.Fatal("ineligible automatic fact")
		}
	}
}

func TestOwnerProjectAutoFact(t *testing.T) {
	place := proto.AssistantEntryPlace{Kind: proto.AssistantEntryPlaceProject, ID: "atlas"}
	e := Entry{sceneMatched: true, record: wire.MemoryEntry{Layer: "fact", Status: "active"}, where: &proto.AssistantEntryWhere{Mode: proto.AssistantEntryApplicabilityLimited, Places: []proto.AssistantEntryPlace{place}}}
	if !e.AutoFact() || e.WorkerFact("beta") || e.WorkerFact("") {
		t.Fatal("owner or worker grant")
	}
	e.record.OriginSpace = "guest-a"
	if e.AutoFact() {
		t.Fatal("foreign space")
	}
	e.record.OriginSpace = ""
	e.where.Excluded = []proto.AssistantEntryPlace{place}
	if e.AutoFact() || e.WorkerFact("atlas") {
		t.Fatal("excluded project")
	}
}
