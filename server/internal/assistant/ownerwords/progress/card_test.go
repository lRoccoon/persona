package progress_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/progress"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card with every section, in each of the owner's languages (#23000): its counts are the four the pinned card shows
// folded, in the order drawn and in the sections' colors, In progress not among them; each section has its icon and
// color; a decision's row is the question itself with its options under it; a stuck task says so in a Stuck badge in
// the caution tone and a new task in a New task badge, never in their rows' words. Each task's row is where its to-do
// view puts it, never where the run's word on it would (#23246): a task the run calls working that nobody works on, and
// a quiet one the run says waits on the owner, have none. A card no app has opened still needs the owner's look. The
// whole card is a golden per language (UPDATE_GOLDEN=1 rewrites them).
func TestTheCardInEachLanguage(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			_, v := everySection(t, lang)
			counts := map[i18n.Lang][]wire.ViewCount{
				i18n.En:     {{Label: "Your call", Count: 1, Color: "blue"}, {Label: "No reply", Count: 1, Color: "orange"}, {Label: "Done", Count: 1, Color: "green"}, {Label: "To sort", Count: 3, Color: "purple"}},
				i18n.ZhHans: {{Label: "等你拍板", Count: 1, Color: "blue"}, {Label: "没人回", Count: 1, Color: "orange"}, {Label: "做完了", Count: 1, Color: "green"}, {Label: "待归类", Count: 3, Color: "purple"}},
				i18n.Ja:     {{Label: "判断待ち", Count: 1, Color: "blue"}, {Label: "返事なし", Count: 1, Color: "orange"}, {Label: "完了", Count: 1, Color: "green"}, {Label: "振り分け待ち", Count: 3, Color: "purple"}},
			}[lang]
			if !slices.Equal(v.Counts, counts) {
				t.Errorf("counts %+v, want %+v", v.Counts, counts)
			}
			if keys := sectionKeys(v); !slices.Equal(keys, []string{"status", "decide", "unanswered", "done_for_review", "working", "confirm"}) || !v.NeedsLook {
				t.Fatalf("sections %v, needs_look %v", keys, v.NeedsLook)
			}
			for _, s := range v.Sections {
				for _, it := range s.Items {
					if it.Title == "Rename the settings page" || it.Title == "Tidy the build cache" {
						t.Errorf("a task its view puts in no section has a row in %s", s.Key)
					}
				}
			}
			looks := map[string][2]string{"decide": {"bell", "blue"}, "unanswered": {"chat", "orange"}, "done_for_review": {"check", "green"},
				"working": {"clock", "gray"}, "confirm": {"tag", "purple"}}
			for _, s := range v.Sections[1:] {
				if got := [2]string{s.Icon, s.IconColor}; got != looks[s.Key] {
					t.Errorf("section %s: icon and color %v, want %v", s.Key, got, looks[s.Key])
				}
			}
			decide := v.Sections[1].Items[0]
			if decide.Title != "Merge the login fix (PR #1234) now?" || !strings.Contains(decide.Subtitle, "Merge now / Wait for review") {
				t.Errorf("the decision's row: %q / %q", decide.Title, decide.Subtitle)
			}
			var stuck, fresh *wire.Component
			for i, it := range v.Sections[4].Items {
				if it.Title == "Make CI green again" {
					stuck = &v.Sections[4].Items[i]
				}
			}
			for i, it := range v.Sections[5].Items {
				if it.Title == "Write the release notes for 2.3" {
					fresh = &v.Sections[5].Items[i]
				}
			}
			if stuck == nil || stuck.Subtitle != "quarantine TestExportRetry or rewrite it" || stuck.Badge == nil || stuck.Badge.Tone != "caution" || stuck.Badge.Color != "" {
				t.Errorf("the stuck task's row: %+v", stuck)
			}
			if fresh == nil || fresh.Subtitle != "" || fresh.Badge == nil || fresh.Badge.Color != "purple" || fresh.Badge.Tone != "" {
				t.Errorf("the new task's row: %+v", fresh)
			}
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := wire.ParseAssistantView(raw); err != nil {
				t.Fatalf("the card does not hold: %v", err)
			}
			var back wire.View
			if err := json.Unmarshal(raw, &back); err != nil || !slices.Equal(back.Counts, v.Counts) {
				t.Errorf("the counts did not come back from the wire: %+v %v", back.Counts, err)
			}
			pretty, _ := json.MarshalIndent(v, "", "  ")
			path := filepath.Join("testdata", "cards", "progress_card."+string(lang)+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(pretty, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(pretty)+"\n" != string(want) {
				t.Errorf("%s differs (UPDATE_GOLDEN=1 rewrites it):\n%s", path, pretty)
			}
		})
	}
}

// The card follows the tasks' to-do views between runs, and whether it still needs the owner's look is one answer on
// every device (#23246): an app opening the card clears it; the loop's tick draws the card again only while an app is
// online, only when what it shows changed and only from reads that held. A decision answered elsewhere (its task no longer needs the owner) leaves
// the card and asks nothing more of them; a row that came onto the card since an app opened it needs their look again.
func TestTheCardFollowsTheTasksViews(t *testing.T) {
	w, v := everySection(t, i18n.En)
	if !v.NeedsLook {
		t.Fatal("a card no app opened does not need the owner's look")
	}
	if _, err := w.p.Finish(t.Context(), call(w.started()), ""); err != nil {
		t.Fatal(err)
	}
	w.waitFor("the run's end", func() bool { return len(w.host.Archived()) == 1 })
	key := w.host.Cards()[0]
	open := func() {
		t.Helper()
		serve, ours := w.p.Apply("main-1", key, wire.ViewActionInput{Action: "opened", ClientMsgID: "c1"})
		rec := httptest.NewRecorder()
		if serve(rec, httptest.NewRequest(http.MethodPost, "/", nil)); !ours || rec.Code != http.StatusOK {
			t.Fatalf("opened: %v %d %s", ours, rec.Code, rec.Body)
		}
	}
	titles := func(v wire.View) map[string]string {
		out := map[string]string{}
		for _, s := range v.Sections {
			for _, it := range s.Items {
				out[it.Title] = s.Key
			}
		}
		return out
	}
	refreshed := func() bool {
		t.Helper()
		before := len(w.host.Steps())
		progress.Refresh(w.p)
		return len(w.host.Steps()) > before
	}
	open()
	if v := w.card(); v.NeedsLook || len(v.Counts) != 4 {
		t.Fatalf("the opened card: needs_look %v, counts %+v", v.NeedsLook, v.Counts)
	}

	// The owner answers the login decision on the To-dos list: its task works again.
	w.view("todo_login", assistantwire.TodoListSectionWorking)
	if refreshed() {
		t.Error("the card was drawn again with no app of the owner's online")
	}
	w.p.Presence(time.Now().UTC(), modapi.OwnerPresenceOnline)
	if !refreshed() {
		t.Fatal("the card was not drawn again once its task moved")
	}
	v = w.card()
	if at := titles(v); at["Merge the login fix (PR #1234) now?"] != "" || at["Fix the login redirect"] != "working" || v.NeedsLook ||
		len(v.Counts) != 3 || v.Counts[0].Label != "No reply" {
		t.Fatalf("after the decision was answered elsewhere: rows %v, counts %+v, needs_look %v", at, v.Counts, v.NeedsLook)
	}
	if refreshed() {
		t.Error("the card was drawn again with nothing changed")
	}

	// Work nobody had picked up is finished: a new Done row the owner has not seen. While the views cannot be read the
	// card stays as it is, rather than losing its task rows for a tick.
	w.view("todo_idle", assistantwire.TodoListSectionJustFinished)
	w.host.FailViews(errors.New("the to-dos cannot be read"))
	if refreshed() {
		t.Error("the card was drawn again from a read that failed")
	}
	w.host.FailViews(nil)
	if !refreshed() || titles(w.card())["Rename the settings page"] != "done_for_review" || !w.card().NeedsLook {
		t.Fatalf("a row new since the card was opened: %v, needs_look %v", titles(w.card()), w.card().NeedsLook)
	}
	open()
	if w.card().NeedsLook {
		t.Fatal("the card still needs a look once opened again")
	}
}

// everySection is the card of a run that left something in each section, drawn in lang while the run is still on (its
// status line says how many tasks it reads, never a time), with its world: a decision on the login task and one of its
// lines with no answer, the docs done, CI stuck, and a task the triage opened and a line it was unsure of, both to sort;
// and two tasks the run's word would misplace, one it calls working that nobody works on and a quiet one it says waits
// on the owner. Each task's to-do view: login Needs you, docs Just finished, CI Waiting, the rest To do or quiet.
func everySection(t *testing.T, lang i18n.Lang) (*world, wire.View) {
	t.Helper()
	w := newWorld(t)
	w.base.SetHello(assistantwire.Hello{Locale: string(lang)})
	lines := w.task("todo_login", "Fix the login redirect", []string{"agent-1"}, "fix the redirect", "and add a test for the redirect")
	w.task("todo_docs", "Write the API docs", nil)
	w.task("todo_ci", "Make CI green again", nil)
	w.task("todo_idle", "Rename the settings page", nil)
	w.task("todo_quiet", "Tidy the build cache", nil)
	w.st.Quiet = map[string]bool{"todo_quiet": true}
	opened := w.task("todo_notes", "Write the release notes for 2.3", nil, "write the release notes for 2.3")
	w.st.Link(opened[0], "todo_notes", true, time.Now())
	unsure := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona, MachineID: "mac-hub", SessionID: "main-1",
		ItemID: "u1", Text: "the logout too?", Source: db.UtteranceSourceOwnerApp})
	w.st.SetTriage(unsure, "unsure")
	// a new task the triage suggested, with a second line about it: on the confirm page, a task only once added (#25296)
	suggests := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona, MachineID: "mac-hub", SessionID: "main-1",
		ItemID: "s1", Text: "book a dentist for next week", Source: db.UtteranceSourceOwnerApp})
	w.st.SetTriage(suggests, "suggest:Book a dentist appointment")
	joins := w.st.Put(db.OwnerUtteranceRow{At: time.Now().UTC(), Channel: db.UtteranceChannelPersona, MachineID: "mac-hub", SessionID: "main-1",
		ItemID: "s2", Text: "a morning slot", Source: db.UtteranceSourceOwnerApp})
	w.st.SetTriage(joins, "joins:"+strconv.FormatInt(suggests, 10))
	at := time.Now().UTC()
	for task, p := range map[string]db.TaskProgressRow{
		"todo_docs":  {Summary: "Done; waits for you to read docs/api/export.md.", State: db.ProgressDoneForReview, At: at},
		"todo_ci":    {Summary: "One flaky test left.", State: db.ProgressStuck, On: "quarantine TestExportRetry or rewrite it", At: at},
		"todo_idle":  {Summary: "Started on it.", State: db.ProgressWorking, At: at},
		"todo_quiet": {Summary: "Asks which cache to keep.", State: db.ProgressWaitingOnYou, On: "which cache to keep", At: at},
	} {
		if err := w.st.WriteProgress(t.Context(), db.ProgressWrite{TaskID: task, Progress: &p}); err != nil {
			t.Fatal(err)
		}
	}
	for id, section := range map[string]assistantwire.TodoListSection{"todo_login": assistantwire.TodoListSectionNeedsYou,
		"todo_docs": assistantwire.TodoListSectionJustFinished, "todo_ci": assistantwire.TodoListSectionWaiting,
		"todo_notes": assistantwire.TodoListSectionTodo, "todo_idle": assistantwire.TodoListSectionTodo, "todo_quiet": assistantwire.TodoListSectionNeedsYou} {
		w.view(id, section)
	}
	w.sessions("agent-1")
	w.transcript("agent-1",
		proto.Item{ID: "todo_login-0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "fix the redirect"},
		proto.Item{ID: "a1", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Fixed the redirect. Merge it now, or wait for review?"})
	w.readingModel(`{"lines":[],"task":{"digest":"fixed, asks to merge","suggested_state":"waiting_on_you"}}`)
	w.run(2 * time.Hour)
	if _, err := w.p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := w.started()
	read, err := w.p.Read(t.Context(), call(s), modapi.OwnerWordsProgressRead{Task: "todo_login"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Write(t.Context(), call(s), modapi.OwnerWordsProgressWrite{Task: "todo_login", Read: strings.Fields(strings.TrimPrefix(read, "Read token: "))[0],
		Responses: []modapi.OwnerWordsResponse{
			{Utterance: modapi.OwnerUtteranceID(itoa(lines[0])), Summary: "Fixed the redirect.", Kind: "answered"},
			{Utterance: modapi.OwnerUtteranceID(itoa(lines[1])), Summary: "No test added yet; the Agent did not take it up.", Kind: "no_answer"}},
		Progress:  &modapi.OwnerWordsTaskProgress{Summary: "Fixed; asks whether to merge.", State: "waiting_on_you", On: "merge or wait"},
		Decisions: []modapi.OwnerWordsDecision{{Question: "Merge the login fix (PR #1234) now?", Options: []string{"Merge now", "Wait for review"}}}}); err != nil {
		t.Fatal(err)
	}
	return w, w.card()
}
