package extmgr

import (
	"encoding/json"
	"testing"
)

// H1 page layer (server/internal/extmgr/memory_sources.go memoryPageOf): the page's own fields must hold or the
// whole answer fails, but each entry is decoded on its own. An entry whose new applicability block has the wrong
// JSON type fails that entry's decode and is dropped alone; a valid sibling carrying the full triple survives with
// the blocks decoded into the generated wire types.
func TestMemoryPageOfApplicabilityPerEntryDrop(t *testing.T) {
	raw := json.RawMessage(`{
	  "entries": [
	    {"id":"qa-good","text":"qa: good entry with the full triple","status":"active","standing":true,
	     "where":{"mode":"limited","places":[{"kind":"project","id":"qa-project-a","name":"QA Project A"}],"excluded":[{"kind":"task","id":"qa-task-once"}]},
	     "who":{"mode":"limited","executors":["main","worker"]},
	     "when":{"mode":"limited","start":"2026-01-15","end":{"date":"2026-12-31"}}},
	    {"id":"qa-where-string","text":"qa: where is the wrong type","status":"active","where":"limited"},
	    {"id":"qa-who-mode-number","text":"qa: who.mode is the wrong type","status":"active","who":{"mode":7}},
	    {"id":"qa-when-end-array","text":"qa: when.end is the wrong type","status":"active","when":{"mode":"limited","end":[]}}
	  ],
	  "tagged": true,
	  "has_more": false
	}`)
	page, err := memoryPageOf(raw, memoryTestBounds().AnswerMost)
	if err != nil {
		t.Fatalf("a page with one bad entry per item must not fail the page: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("decoded %d entries %+v, want only qa-good", len(page.Entries), page.Entries)
	}
	w := page.Entries[0]
	if w.ID != "qa-good" {
		t.Fatalf("surviving entry = %q, want qa-good", w.ID)
	}
	if w.Where == nil || w.Where.Mode != "limited" || len(w.Where.Places) != 1 || w.Where.Places[0].Kind != "project" ||
		w.Where.Places[0].ID != "qa-project-a" || len(w.Where.Excluded) != 1 || w.Where.Excluded[0].Kind != "task" {
		t.Errorf("where block not decoded: %+v", w.Where)
	}
	if w.Who == nil || w.Who.Mode != "limited" || len(w.Who.Executors) != 2 || w.Who.Executors[0] != "main" {
		t.Errorf("who block not decoded: %+v", w.Who)
	}
	if w.When == nil || w.When.Mode != "limited" || w.When.Start != "2026-01-15" ||
		w.When.End == nil || w.When.End.Date != "2026-12-31" {
		t.Errorf("when block not decoded: %+v", w.When)
	}
}

// The page layer is lenient about enum strings: an unknown applicability mode decodes as a plain string and reaches
// the assistant's per-entry rule check, which drops that entry (covered in the assistant package). This pins the
// layering so a future strict page decode does not turn one bad enum into a whole-page failure.
func TestMemoryPageOfApplicabilityUnknownEnumReachesEntryCheck(t *testing.T) {
	raw := json.RawMessage(`{"entries":[
	  {"id":"qa-enum","text":"qa: unknown mode string","status":"active","where":{"mode":"future"}},
	  {"id":"qa-ok","text":"qa: plain sibling","status":"active"}
	],"tagged":true,"has_more":false}`)
	page, err := memoryPageOf(raw, memoryTestBounds().AnswerMost)
	if err != nil {
		t.Fatalf("page refused: %v", err)
	}
	if len(page.Entries) != 2 {
		t.Fatalf("page layer must keep both entries for the entry rule check, got %d", len(page.Entries))
	}
	if page.Entries[0].Where == nil || page.Entries[0].Where.Mode != "future" {
		t.Errorf("unknown enum should decode as a string for the entry check: %+v", page.Entries[0].Where)
	}
}
