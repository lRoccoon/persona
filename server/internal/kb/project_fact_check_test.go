package kb

import (
	"os"
	"testing"
	"time"
)

func TestProjectFactReplacementRequiresLiveRevision(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	if err := s.PutSummary(KindProject, "orchard", "Current field map"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	in := NewAcceptedProjectMemoryInput("plan", "", at, "done", nil, nil)
	in.AddDecision("Water supply", "Use drip lines", "Reduce loss")
	if err := e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProjectFactCheck("orchard")("Use drip lines"); ok {
		t.Fatal("unpublished decision authorized by summary")
	}
	if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	d, _ := e.ProjectMemoryForDispatch("orchard", 0, 1, 0)
	if len(d.Decisions) != 1 {
		t.Fatal("missing decision")
	}
	if stamp, ok := s.ProjectFactCheck("orchard")("Use drip lines"); !ok || stamp.UTC().Format(time.RFC3339Nano) != d.Decisions[0].RecordedAt {
		t.Fatal("missing publication time", stamp)
	}
	if err := e.AppendProjectMemory("orchard", ProjectMemoryRecord{Type: ProjectMemoryDecision, Verification: ProjectMemoryAccepted, ID: "replacement", RecordedAt: at.Add(time.Hour).Format(time.RFC3339), Decision: "Use pump", SupersedesID: d.Decisions[0].ID}); err != nil {
		t.Fatal(err)
	}
	check := s.ProjectFactCheck("orchard")
	for _, text := range []string{"Use drip lines", "Water supply Use drip lines Reduce loss", "Old unverified paraphrase", "Use pump"} {
		if _, ok := check(text); ok {
			t.Errorf("unverified evidence %q", text)
		}
	}
	if _, ok := check("Current field map"); !ok {
		t.Fatal("independent summary lost")
	}
}

func TestProjectFactCheckMultipleHistoricalLogs(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	if err := e.AppendProjectMemory("orchard", ProjectMemoryRecord{ID: "old", Type: ProjectMemoryDecision, Decision: "Old pump", Verification: ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RetireProjectMemory("orchard", "old", "obsolete", ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	add := func(body string) {
		t.Helper()
		if _, err := e.ApplyUserWithRetain(KindProject, "orchard", UserUpdate{Update: Update{Log: body}}); err != nil {
			t.Fatal(err)
		}
	}
	add("First inspection")
	add("Second inspection")
	check := s.ProjectFactCheck("orchard")
	add("Later inspection")
	for _, body := range []string{"FIRST inspection", "Second inspection"} {
		if stamp, ok := check(body); !ok || stamp.IsZero() {
			t.Errorf("missing published log %s", body)
		}
	}
	for _, body := range []string{"Later inspection", "Old pump", "Unknown entry"} {
		if _, ok := check(body); ok {
			t.Errorf("unexpected snapshot match %s", body)
		}
	}
	if _, ok := s.ProjectFactCheck("orchard")("Later inspection"); !ok {
		t.Fatal("new snapshot lost log")
	}
}

func TestProjectFactRestorationRequiresPublication(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	for i, task := range []string{"initial", "restore"} {
		in := NewAcceptedProjectMemoryInput(task, "", time.Now(), "done", nil, nil)
		in.AddDecision("Water supply", "Use drip lines", "Reduce loss")
		if err := e.SettleAcceptedProjectMemory("orchard", in); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.ProjectFactCheck("orchard")("Use drip lines"); ok {
			t.Fatal("unpublished revision")
		}
		if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.ProjectFactCheck("orchard")("Use drip lines"); !ok {
			t.Fatal("published revision missing")
		}
		if i == 0 {
			d, _ := e.ProjectMemoryForDispatch("orchard", 0, 1, 0)
			if _, err := e.RetireProjectMemory("orchard", d.Decisions[0].ID, "obsolete", ProjectMemoryOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.ProjectFactCheck("orchard")("Use drip lines"); ok {
				t.Fatal("retired choice")
			}
		}
	}
	if _, ok := s.ProjectFactCheck("orchard")("Unverified water history"); ok {
		t.Fatal("restoration erased a retirement")
	}
}

func TestProjectFactUnreadableLedger(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	putMemoryProject(t, e, "orchard")
	s := e.Store
	path := s.Path(KindProject, "orchard", "memory.jsonl")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProjectFactCheck("orchard")("Water supply"); ok {
		t.Fatal("malformed ledger")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProjectFactCheck("orchard")("Water supply"); ok {
		t.Fatal("read failure")
	}
}

func TestProjectFactChangedPromotionStaysStrict(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	putMemoryProject(t, e, "orchard")
	if err := s.PutSummary(KindProject, "orchard", "Water sensors remain active. Use drip lines."); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	old := ProjectMemoryRecord{ID: "old", TodoID: "plan", Type: ProjectMemoryDecision, Verification: ProjectMemoryAgentReported, RecordedAt: stamp, Question: "Water supply", Decision: "Use drip lines", Reason: "Reduce loss"}
	next := old
	next.ID = "accepted:plan:" + stamp + "/promote/decision/1"
	next.Verification = ProjectMemoryAccepted
	next.SupersedesID = old.ID
	next.Decision = "Use sprinklers"
	for _, r := range []ProjectMemoryRecord{old, next} {
		if err := e.AppendProjectMemory("orchard", r); err != nil {
			t.Fatal(err)
		}
	}
	check := s.ProjectFactCheck("orchard")
	if _, ok := check("Water sensors remain active."); !ok {
		t.Fatal("lost independent evidence")
	}
	for _, text := range []string{"Use drip lines", "Water sensors remain active. Use drip lines.", "Drip irrigation saves water."} {
		if _, ok := check(text); ok {
			t.Fatal("obsolete or mixed evidence", text)
		}
	}
}
