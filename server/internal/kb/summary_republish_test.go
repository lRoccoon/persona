package kb

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func republishEngine(t *testing.T, enabled bool) *Engine {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.RecordSourceEvents = func() bool { return enabled }
	return &Engine{Store: st}
}

func putRepublishProject(t *testing.T, e *Engine, slug, body string, mutate func(*Project)) {
	t.Helper()
	p := &Project{Slug: slug, Name: slug, Status: "active"}
	if mutate != nil {
		mutate(p)
	}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.Store.Dir, KindProject, slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRepublishProjectSummaryReusesCurrentBytesAndIsIdempotent(t *testing.T) {
	e := republishEngine(t, true)
	putRepublishProject(t, e, "atlas", "Engineering summary stays byte-identical.\n", nil)

	slug, status, err := e.RepublishProjectSummary("atlas")
	if err != nil || status != SummaryRepublished || slug != "atlas" {
		t.Fatalf("first republish: slug=%q status=%q err=%v", slug, status, err)
	}
	events, err := e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("want one receipt, got %d err=%v", len(events), err)
	}
	if got := string(events[0].SourceRefs[0].SourceID); got != "project:atlas" {
		t.Fatalf("source id = %q", got)
	}

	_, status, err = e.RepublishProjectSummary("atlas")
	if err != nil || status != SummaryRepublishExisting {
		t.Fatalf("repeat: status=%q err=%v", status, err)
	}
	events, _ = e.Store.SourceEventReceipts(0, 10)
	if len(events) != 1 {
		t.Fatalf("idempotent republish appended %d receipts", len(events))
	}

	p, ok, err := e.Store.ProjectStrict("atlas")
	if err != nil || !ok {
		t.Fatal(err)
	}
	for _, f := range p.LockedFields {
		if f == "summary" {
			t.Fatal("republish locked the summary field")
		}
	}
	if got := e.Store.Summary(KindProject, "atlas"); got != "Engineering summary stays byte-identical.\n" {
		t.Fatalf("summary changed: %q", got)
	}
}

func TestRepublishProjectSummaryRequiresOwnerPath(t *testing.T) {
	e := republishEngine(t, true)
	putRepublishProject(t, e, "atlas", "Notes.\n", nil)

	if _, err := e.ApplyUser(KindProject, "atlas", UserUpdate{RepublishSummary: true}); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("ApplyUser err = %v, want ErrNotOwner", err)
	}
	if _, err := e.ApplyUserWithRetain(KindProject, "atlas", UserUpdate{
		RepublishSummary: true, NotOwner: true,
	}); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("NotOwner err = %v, want ErrNotOwner", err)
	}
	if _, head, err := e.Store.SourceEventHead(); err != nil || head != 0 {
		t.Fatalf("rejected calls must not publish: head=%d err=%v", head, err)
	}
}

func TestRepublishProjectSummarySkipsIneligibleProjects(t *testing.T) {
	cases := map[string]func(*Project){
		"merged":         func(p *Project) { p.Status = "merged"; p.MergedInto = "other" },
		"ignored":        func(p *Project) { p.Status = "ignored" },
		"reference-only": func(p *Project) { p.Mode = referenceOnly },
		"local-only":     func(p *Project) { p.LocalOnly = true },
		"classified":     func(p *Project) { p.SensitiveCategories = []string{"finance"} },
	}
	for slug, mutate := range cases {
		t.Run(slug, func(t *testing.T) {
			e := republishEngine(t, true)
			putRepublishProject(t, e, slug, "Notes.\n", mutate)
			_, err := e.ApplyUserWithRetain(KindProject, slug, UserUpdate{RepublishSummary: true})
			if !errors.Is(err, ErrInvalidProjectSource) {
				t.Fatalf("err = %v, want ErrInvalidProjectSource", err)
			}
			if _, head, _ := e.Store.SourceEventHead(); head != 0 {
				t.Fatalf("ineligible project published receipt at %d", head)
			}
		})
	}
}

func TestRepublishProjectSummaryRejectsNonProjectKind(t *testing.T) {
	e := republishEngine(t, true)
	_, err := e.ApplyUserWithRetain(KindChat, "thread", UserUpdate{RepublishSummary: true})
	if err == nil || err.Error() != "republish_summary applies to projects" {
		t.Fatalf("err = %v", err)
	}
}

func TestRepublishProjectSummaryEmptyAndDisabledAreNotPublished(t *testing.T) {
	t.Run("empty summary", func(t *testing.T) {
		e := republishEngine(t, true)
		putRepublishProject(t, e, "empty", "   \n", nil)
		_, status, err := e.RepublishProjectSummary("empty")
		if err != nil || status != SummaryRepublishEmpty {
			t.Fatalf("status=%q err=%v", status, err)
		}
		if _, head, _ := e.Store.SourceEventHead(); head != 0 {
			t.Fatalf("empty summary published at %d", head)
		}
	})
	t.Run("events disabled", func(t *testing.T) {
		e := republishEngine(t, false)
		putRepublishProject(t, e, "off", "Notes.\n", nil)
		_, status, err := e.RepublishProjectSummary("off")
		if err != nil || status != SummaryRepublishDisabled {
			t.Fatalf("status=%q err=%v", status, err)
		}
		if _, head, _ := e.Store.SourceEventHead(); head != 0 {
			t.Fatalf("disabled events published at %d", head)
		}
	})
}

func TestRepublishProjectSummaryRechecksClassificationUnderLock(t *testing.T) {
	e := republishEngine(t, true)
	putRepublishProject(t, e, "atlas", "Notes.\n", nil)
	// A concurrent classification between name resolution and the locked re-read must reject publication.
	if err := e.Store.PutProject(&Project{
		Slug: "atlas", Name: "atlas", Status: "active",
		Tagging: Tagging{SensitiveCategories: []string{"finance"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Classification itself may append a withdrawal event (#46771); the republish call must not add a summary receipt.
	_, before, err := e.Store.SourceEventHead()
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = e.RepublishProjectSummary("atlas")
	if !errors.Is(err, ErrInvalidProjectSource) {
		t.Fatalf("err=%v, want ErrInvalidProjectSource", err)
	}
	if _, head, _ := e.Store.SourceEventHead(); head != before {
		t.Fatalf("republish published for classified project: head %d -> %d", before, head)
	}
}
