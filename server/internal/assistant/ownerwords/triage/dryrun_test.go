package triage_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// day is the fixed window the dry run's tests read.
var day = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

// windowLines are four lines of a fixed window, as the backfill would keep them: two in a Persona conversation and
// two the owner's app sent an Agent.
func windowLines() []db.OwnerUtteranceRow {
	line := func(id int64, minutes int, session, rule, text string) db.OwnerUtteranceRow {
		return db.OwnerUtteranceRow{ID: id, At: day.Add(time.Duration(minutes) * time.Minute), Channel: db.UtteranceChannelPersona,
			MachineID: "mac-1", SessionID: session, ItemID: "item-" + text[:4], Text: text, Source: db.UtteranceSourceOwnerApp,
			Evidence: []byte(`{"rule":"` + rule + `"}`), TabTitle: "tab " + session, Directory: "/work/" + session,
			ConversationTitle: "Example conversation"}
	}
	return []db.OwnerUtteranceRow{
		line(1, 0, "chat-1", chat, "Is the login page fixed yet?"),
		line(2, 5, "agent-1", input, "Please write the release notes for 2.4."),
		line(3, 9, "agent-1", input, "Include the new export button too."),
		line(4, 12, "chat-1", chat, "Thanks!"),
	}
}

// dryStore is the window's database: one open task, the turns around the first line.
func dryStore() *ownerwordstest.Store {
	return &ownerwordstest.Store{
		Tasks: []db.TriageTask{{ID: "todo_login", Title: "Fix the login page", Notes: "Users are sent back to the start.",
			Project: "web", UpdatedAt: day.Add(-time.Hour), CreatedAt: day.Add(-72 * time.Hour), Sessions: []db.TriageTaskSession{{MachineID: "mac-1",
				SessionID: "agent-9", Title: "login fix", Dir: "/work/web"}}}},
		Turns: map[string][2][]db.SearchItemRow{"item-Is t": {{{Role: "assistant", Body: "I asked an Agent to look at the login page."}},
			{{Role: "assistant", Body: "It is being fixed."}, {Role: "user", Body: "Tell me when it is out."}}}},
		// how that conversation went on after its next message (#25154): shown because the owner wrote on
		Later: map[string][]db.SearchItemRow{"item-Is t": {{Role: "assistant", Body: "The fix is merged and deployed."},
			{Role: "user", Body: "Thanks."}, {Role: "assistant", Body: "You're welcome."}}},
	}
}

// The dry run sorts the window's lines as a round would, in arrival order, keeping the task a batch would open for the
// batches after; it writes nothing and prints the counts, the calls and what they spent, and one row a line.
func TestDryRunSortsAWindowWritingNothing(t *testing.T) {
	model, client := newModel(t, func(in prompts.OwnerWordsTriageInput) string {
		return rows(`{"id":"m1","outcome":"attach","task":"`+taskShown(in, "Fix the login page")+`","reason":"The login fix."}`,
			`{"id":"m2","outcome":"new","title":"Write the release notes","project":"web","lane":"s1","reason":"New work."}`,
			`{"id":"m3","outcome":"attach","task":"new:m2","reason":"More of the notes."}`,
			`{"id":"m4","outcome":"unsure","reason":"Too short to tell."}`)
	})
	st := dryStore()
	var out bytes.Buffer
	if err := triage.DryRun(t.Context(), st, client, i18n.En, windowLines(), &out, true, 1); err != nil {
		t.Fatal(err)
	}
	if len(st.Rows()) != 0 || len(st.Links()) != 0 || len(st.Tasks) != 1 {
		t.Fatalf("the dry run wrote: rows %d, links %d, tasks %d", len(st.Rows()), len(st.Links()), len(st.Tasks))
	}
	if len(model.calls()) != 1 {
		t.Fatalf("%d calls, want one batch", len(model.calls()))
	}
	text := out.String()
	for _, want := range []string{
		"triage of 4 lines (dry run: read-only, nothing written; prompt version 6; one batch after another)",
		"attached  opened  not a task  not sure  of those, answer did not hold  left unsorted\n2         1       0           1         0                              0",
		"model calls: 1, input tokens 1000 (cache read 0), output tokens 100",
		`"triage":"task:todo_login","title":"Fix the login page"`,
		`"triage":"unsure"`,
		`"triage":"suggest:Write the release notes","title":"Write the release notes"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the output lacks %q:\n%s", want, text)
		}
	}
	var joined bool
	for _, l := range strings.Split(text, "\n") {
		var r struct{ Line, Triage, Title string }
		if json.Unmarshal([]byte(l), &r) == nil && r.Line == "m3" {
			joined = r.Triage == "joins:2" && r.Title == "Write the release notes"
		}
	}
	if !joined {
		t.Errorf("the joining line does not join the suggested task:\n%s", text)
	}
}

// Later batches are offered the tasks an earlier batch would suggest.
func TestDryRunOffersLaterBatchesWhatEarlierOnesOpened(t *testing.T) {
	model, client := newModel(t, func(in prompts.OwnerWordsTriageInput) string {
		var out []string
		for _, l := range in.Lines {
			out = append(out, `{"id":"`+l.ID+`","outcome":"new","title":"Work `+l.ID+`","reason":"New."}`)
		}
		return rows(out...)
	})
	var lines []db.OwnerUtteranceRow
	for i := range 21 {
		lines = append(lines, db.OwnerUtteranceRow{ID: int64(i + 1), At: day.Add(time.Duration(i) * time.Minute),
			Channel: db.UtteranceChannelTerminal, MachineID: "mac-1", SessionID: "agent-1", ItemID: "i", Text: "Do a thing.",
			Source: db.UtteranceSourceOwnerTyped, Evidence: []byte(`{}`)})
	}
	if err := triage.DryRun(t.Context(), dryStore(), client, i18n.En, lines, &bytes.Buffer{}, false, 1); err != nil {
		t.Fatal(err)
	}
	calls := model.calls()
	if len(calls) != 2 || len(calls[1].in.Lines) != 1 {
		t.Fatalf("%d calls, want batches of 20 and 1", len(calls))
	}
	// the 20 tasks the first batch suggested (#25296), beside the database's one; a suggestion has no line on it yet,
	// so no session hint points at one
	second := calls[1].in
	if len(second.Tasks) != 21 || !slices.ContainsFunc(second.Tasks, func(x prompts.OwnerWordsTriageTask) bool {
		return x.Suggested && x.Title == "Work m20"
	}) {
		t.Errorf("the second batch saw %d tasks, want the 20 suggested before and the database's", len(second.Tasks))
	}
}

// With batches sorted at once, each sees only what the database holds: a later batch is not offered the tasks an
// earlier one would open, which the output says; the counts and rows still cover every line, in order.
func TestDryRunConcurrentBatchesSeeOnlyTheDatabase(t *testing.T) {
	model, client := newModel(t, func(in prompts.OwnerWordsTriageInput) string {
		var out []string
		for _, l := range in.Lines {
			out = append(out, `{"id":"`+l.ID+`","outcome":"new","title":"Work `+l.ID+`","reason":"New."}`)
		}
		return rows(out...)
	})
	var lines []db.OwnerUtteranceRow
	for i := range 45 {
		lines = append(lines, db.OwnerUtteranceRow{ID: int64(i + 1), At: day.Add(time.Duration(i) * time.Minute),
			Channel: db.UtteranceChannelTerminal, MachineID: "mac-1", SessionID: "agent-1", ItemID: "i", Text: "Do a thing.",
			Source: db.UtteranceSourceOwnerTyped, Evidence: []byte(`{}`)})
	}
	var out bytes.Buffer
	if err := triage.DryRun(t.Context(), dryStore(), client, i18n.En, lines, &out, true, 3); err != nil {
		t.Fatal(err)
	}
	calls := model.calls()
	if len(calls) != 3 {
		t.Fatalf("%d calls, want 3 batches", len(calls))
	}
	for _, c := range calls {
		if len(c.in.Tasks) != 1 || c.in.Lines[0].SessionHint != nil {
			t.Errorf("a batch saw %d tasks and hint %+v, want only the database's task and no hint", len(c.in.Tasks), c.in.Lines[0].SessionHint)
		}
	}
	text := out.String()
	if !strings.Contains(text, "3 batches at once: later batches do not see the tasks earlier ones would open") ||
		!strings.Contains(text, "model calls: 3,") || strings.Count(text, `"triage":"suggest:Work`) != 45 ||
		strings.Index(text, `"line":"m1"`) > strings.Index(text, `"line":"m45"`) {
		t.Errorf("the output:\n%s", text)
	}
}

// The prompt and the batch as the model reads them, in each of the owner's languages: the instructions stay English
// and only the language of the reasons and titles follows the owner's (UPDATE_GOLDEN=1 rewrites the goldens).
func TestPromptGolden(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			model, client := newModel(t, func(prompts.OwnerWordsTriageInput) string { return rows() })
			if err := triage.DryRun(t.Context(), dryStore(), client, lang, windowLines(), &bytes.Buffer{}, false, 1); err != nil {
				t.Fatal(err)
			}
			call := model.calls()[0]
			var user bytes.Buffer
			if err := json.Indent(&user, []byte(call.raw), "", "  "); err != nil {
				t.Fatal(err)
			}
			got := "system:\n" + call.system + "\n\nuser (indented here; sent compact):\n" + user.String() + "\n"
			path := filepath.Join("testdata", "prompts", "owner_words_triage."+string(lang)+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s differs (UPDATE_GOLDEN=1 rewrites it):\n%s", path, got)
			}
		})
	}
}

// One batch after another, the run stops at three failed model calls in a row and leaves the rest unsorted, and it
// prints each batch's time and result, so an unhealthy provider is not called batch after batch.
func TestDryRunStopsAfterThreeFailedCallsInARow(t *testing.T) {
	model, client := newModel(t, func(prompts.OwnerWordsTriageInput) string { return rows() })
	model.mu.Lock()
	model.failing = true
	model.mu.Unlock()
	var lines []db.OwnerUtteranceRow
	for i := range 100 {
		lines = append(lines, db.OwnerUtteranceRow{ID: int64(i + 1), At: day.Add(time.Duration(i) * time.Minute),
			Channel: db.UtteranceChannelTerminal, MachineID: "mac-1", SessionID: "agent-1", ItemID: "i", Text: "Do a thing.",
			Source: db.UtteranceSourceOwnerTyped, Evidence: []byte(`{}`)})
	}
	var out bytes.Buffer
	if err := triage.DryRun(t.Context(), dryStore(), client, i18n.En, lines, &out, false, 1); err != nil {
		t.Fatal(err)
	}
	report := out.String()
	if n := len(model.calls()); n < 3 || n > 3*4 || !strings.Contains(report, "stopped after 3 failed model calls in a row") ||
		!strings.Contains(report, "batch 3: 20 lines,") || strings.Contains(report, "batch 4:") || !strings.Contains(report, "failed model calls: 3") {
		t.Fatalf("%d calls, report:\n%s", n, report)
	}
}

func TestDryRunCutOffStillReportsTheBatchesThatFinished(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	_, client := newModel(t, func(prompts.OwnerWordsTriageInput) string {
		if calls.Add(1) == 2 {
			cancel() // the hub's timeout, in the second batch's call
		}
		return rows()
	})
	var lines []db.OwnerUtteranceRow
	for i := range 60 {
		lines = append(lines, db.OwnerUtteranceRow{ID: int64(i + 1), At: day.Add(time.Duration(i) * time.Minute),
			Channel: db.UtteranceChannelTerminal, MachineID: "mac-1", SessionID: "agent-1", ItemID: "i", Text: "Do a thing.",
			Source: db.UtteranceSourceOwnerTyped, Evidence: []byte(`{}`)})
	}
	var out bytes.Buffer
	err := triage.DryRun(ctx, dryStore(), client, i18n.En, lines, &out, true, 1)
	report := out.String()
	got := 0
	for _, l := range strings.Split(report, "\n") {
		got += boolInt(strings.HasPrefix(l, "{"))
	}
	if !errors.Is(err, context.Canceled) || !strings.Contains(report, "batch 1: 20 lines,") || strings.Contains(report, "batch 2:") ||
		!strings.Contains(report, "cut off (context canceled)") || !strings.Contains(report, "triage of 60 lines") ||
		!strings.Contains(report, "failed model calls: 0") || got != 20 {
		t.Fatalf("err %v, %d rows, report:\n%s", err, got, report)
	}
	if left := regexp.MustCompile(`(?m)^\d+\s+\d+\s+\d+\s+\d+\s+\d+\s+40$`); !left.MatchString(report) {
		t.Fatalf("the 40 lines of the cut batches are not counted as left:\n%s", report)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// A line whose answer did not hold keeps, in its row only, why and what the model wrote for it, for a hand check.
func TestDryRunRowsKeepTheAnswerThatDidNotHold(t *testing.T) {
	_, client := newModel(t, func(in prompts.OwnerWordsTriageInput) string {
		return rows(`{"id":"m1","outcome":"attach","task":"`+taskShown(in, "Fix the login page")+`","reason":"The login fix.","confidence":"high"}`,
			`{"id":"m2","outcome":"later","reason":"Not now."}`,
			`{"id":"m3","outcome":"unsure","reason":"Too short to tell."}`)
	})
	var out bytes.Buffer
	if err := triage.DryRun(t.Context(), dryStore(), client, i18n.En, windowLines(), &out, true, 1); err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		var r struct{ Line, Doubt, Answer string }
		if json.Unmarshal([]byte(l), &r) == nil && r.Line != "" {
			got[r.Line] = [2]string{r.Doubt, r.Answer}
		}
	}
	if got["m1"][0] != "invalid" || !strings.Contains(got["m1"][1], `"confidence":"high"`) ||
		got["m2"][0] != "invalid" || !strings.Contains(got["m2"][1], `"outcome":"later"`) ||
		got["m3"] != [2]string{} || got["m4"] != [2]string{"missing", ""} {
		t.Fatalf("rows: %q\n%s", got, out.String())
	}
}

// A join to another line's new task is read in the two spellings a model wrote it on a real hub, besides the prompt's
// "task":"new:m1": the line in a field of its own, and the line named in "task" without the prefix.
func TestDryRunReadsAJoinHoweverItIsSpelled(t *testing.T) {
	_, client := newModel(t, func(in prompts.OwnerWordsTriageInput) string {
		return rows(`{"id":"m1","outcome":"new","title":"Write the release notes","reason":"New work."}`,
			`{"id":"m2","outcome":"attach","new":"m1","reason":"More of the notes."}`,
			`{"id":"m3","outcome":"attach","task":"m1","reason":"Still the notes."}`,
			`{"id":"m4","outcome":"attach","task":"`+taskShown(in, "Fix the login page")+`","new":"m1","reason":"The login fix."}`)
	})
	var out bytes.Buffer
	if err := triage.DryRun(t.Context(), dryStore(), client, i18n.En, windowLines(), &out, true, 1); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		var r struct{ Line, Triage, Title string }
		if json.Unmarshal([]byte(l), &r) == nil && r.Line != "" {
			got[r.Line] = r.Triage + " " + r.Title
		}
	}
	// m1 suggests the task (#25296); the lines that join it keep m1's id
	if got["m1"] != "suggest:Write the release notes Write the release notes" || !strings.HasPrefix(got["m2"], "joins:") ||
		!strings.HasSuffix(got["m2"], " Write the release notes") || got["m3"] != got["m2"] || got["m4"] != "task:todo_login Fix the login page" {
		t.Fatalf("rows: %q\n%s", got, out.String())
	}
}
