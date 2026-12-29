package direction

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

type events []assistantwire.LeaderChangedEvent

func (e *events) LeaderChanged(ev assistantwire.LeaderChangedEvent) { *e = append(*e, ev) }

func (o *Owner) syncFor(t *testing.T, leaders []string, machines map[string]string, told LeaderEvents) (changed, relabelled bool) {
	t.Helper()
	return o.Sync(t.Context(), o.now(), "main", leaders, machines, nil, func(id string) string { return "Title of " + id }, nil, true, told)
}

func TestSyncEndsOnlyTheLeadersThatLeft(t *testing.T) {
	o, _, _ := owned(t, map[string]*Direction{"stays": {MachineID: "a", By: ByUser}, "left": {MachineID: "a", By: ByUser}, "noted": {ConversationOnly: true}})
	var told events
	// "stays" is on a computer that cannot be named now: it is a leader all the same.
	if changed, relabelled := o.syncFor(t, []string{"main", "", "stays", "new"}, map[string]string{"new": "b"}, &told); !changed || !relabelled {
		t.Fatal("the first compare changed nothing")
	}
	all, _ := o.All(t.Context())
	if all["stays"].EndedAt != nil || all["left"].EndedAt == nil || all["noted"].EndedAt != nil || all["new"].MachineID != "b" {
		t.Fatalf("records: %+v", all)
	}
	if len(told) != 2 || told[0].ID != "new" || told[1].ID != "stays" {
		t.Fatalf("told: %+v", told)
	}
	if changed, relabelled := o.syncFor(t, []string{"stays", "new"}, nil, &told); changed || relabelled || len(told) != 2 {
		t.Fatalf("the same state again: %v %v %+v", changed, relabelled, told)
	}
}

func TestSyncLabelsLeaveOutTheMainConversation(t *testing.T) {
	o, _, _ := owned(t, map[string]*Direction{"lead": {By: ByUser}, "main": {By: ByUser, Name: "Before"}})
	o.syncFor(t, []string{"lead"}, nil, nil)
	if _, _, err := o.Rename(t.Context(), "main", "After", ByUser); err != nil {
		t.Fatal(err)
	}
	if _, relabelled := o.syncFor(t, []string{"lead"}, nil, nil); relabelled {
		t.Fatal("the main conversation's name relabelled the to-dos")
	}
}

func TestStopDropsThePendingCompareAndWaitsForARunningOne(t *testing.T) {
	o, _, _ := owned(t, nil)
	o.Soon(time.Hour, func() { t.Error("a dropped compare ran") })
	o.Soon(time.Hour, func() { t.Error("a second compare was scheduled") })
	o.Stop()
	ran, finish, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	o.Soon(0, func() { close(ran); <-finish })
	<-ran
	go func() { o.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop did not wait for the running compare")
	case <-time.After(20 * time.Millisecond):
	}
	close(finish)
	<-stopped
}

func TestUnreadRecordsAreNeverWrittenOver(t *testing.T) {
	o, m, _ := owned(t, map[string]*Direction{"lead": {By: ByUser, Name: "Kept"}})
	m.fail("*", "")
	ctx, writes := t.Context(), m.writes
	edit := NewEdit("lead", "", true, false, always)
	_, _, promoted := o.Promote(ctx, "lead", "a", "", "")
	_, _, renamed := o.Rename(ctx, "lead", "New", ByUser)
	_, _, noted := o.SaveNotes(ctx, edit, "x", nil, nil)
	_, policy := o.SavePolicy(ctx, edit, assistantwire.AutoReviewPolicyOff, nil)
	for what, err := range map[string]error{"promote": promoted, "rename": renamed, "notes": noted, "policy": policy,
		"progress": o.SaveProgress(ctx, "lead", "", assistantwire.LeaderProgressSnapshot{}, false)} {
		if !errors.Is(err, ErrUnread) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if o.End(ctx, "lead") != nil || m.writes != writes || !m.logged("load assistant directions: store down") {
		t.Fatal("unread records were written over, or nothing was logged")
	}
	if _, _, loaded := o.Cached("lead"); loaded {
		t.Fatal("a failed read counts as loaded")
	}
	m.fail("", "")
	if d := o.Of("lead"); d == nil || d.Name != "Kept" || d.EndedAt != nil {
		t.Fatalf("after the store came back: %+v", d)
	}
}

func TestCachedNeverReadsTheStore(t *testing.T) {
	o, m, _ := owned(t, map[string]*Direction{"lead": {Name: "Kept"}})
	if _, _, loaded := o.Cached("lead"); loaded || m.reads != 0 {
		t.Fatal("Cached read the store")
	}
	o.Of("lead")
	if d, known, loaded := o.Cached("lead"); !loaded || !known || d.Name != "Kept" {
		t.Fatalf("cached: %+v", d)
	}
}

func TestAFailedSavePutsTheRecordBack(t *testing.T) {
	at := start.Add(-time.Hour)
	before := Direction{MachineID: "a", By: ByUser, Name: "Old", NameBy: ByUser, Notes: "Old", NotesAt: &at, NotesLastAt: &at,
		AutoReviewPolicy: assistantwire.AutoReviewPolicyOff, Progress: &assistantwire.LeaderProgressSnapshot{Reached: "old"}}
	o, m, _ := owned(t, map[string]*Direction{"lead": &before})
	want := o.Of("lead")
	m.fail("", "*")
	ctx := t.Context()
	for _, id := range []string{"lead", "fresh"} {
		edit := NewEdit(id, "a", id == "lead", false, always)
		_, _, notes := o.SaveNotes(ctx, edit, "New", nil, &prompts.DirectionNotes{Notes: "Old"})
		_, policy := o.SavePolicy(ctx, edit, assistantwire.AutoReviewPolicyOnDemand, nil)
		progress := o.SaveProgress(ctx, id, "a", assistantwire.LeaderProgressSnapshot{Reached: "new"}, true)
		if notes == nil || policy == nil || progress == nil {
			t.Fatalf("%s: a failed save was hidden: %v %v %v", id, notes, policy, progress)
		}
	}
	if changed, renamed, err := o.Rename(ctx, "lead", "New", ByAssistant); changed || renamed || err == nil {
		t.Fatalf("a failed rename: %v %v %v", changed, renamed, err)
	}
	if got := o.Of("lead"); !reflect.DeepEqual(got, want) || o.Of("fresh") != nil {
		t.Fatalf("not put back: %+v, want %+v", got, want)
	}
}

func TestRenameTellsANameFromWhoGaveIt(t *testing.T) {
	o, _, _ := owned(t, map[string]*Direction{"lead": {Name: "Ops", NameBy: ByAssistant}})
	for _, c := range []struct {
		name, by         string
		changed, renamed bool
	}{{"Ops", ByAssistant, false, false}, {"Ops", ByUser, true, false}, {"Core", ByUser, true, true}, {" ", ByUser, true, true}} {
		if changed, renamed, err := o.Rename(t.Context(), "lead", c.name, c.by); err != nil || changed != c.changed || renamed != c.renamed {
			t.Fatalf("%+v: %v %v %v", c, changed, renamed, err)
		}
	}
	if d := o.Of("lead"); d.Name != "" || d.NameBy != "" {
		t.Fatalf("cleared: %+v", d)
	}
}

func TestSnapshotsShareNothingWithTheRecords(t *testing.T) {
	o, _, _ := owned(t, map[string]*Direction{"lead": {Outside: &DirectionOutside{MachineID: "a", SessionID: "s"}, EndedAt: &start}})
	d := o.Of("lead")
	d.Outside.SessionID, *d.EndedAt = "other", time.Time{}
	if again := o.Of("lead"); again.Outside.SessionID != "s" || !again.EndedAt.Equal(start) {
		t.Fatalf("a caller changed the record: %+v", again)
	}
}

func TestABatchThatWroteTheRowIsReadAgain(t *testing.T) {
	o, m, _ := owned(t, map[string]*Direction{"lead": {Name: "Old"}, "noted": {Notes: "n", ConversationOnly: true}})
	o.Of("lead")
	write := func() error {
		return m.PutSetting(context.Background(), settings.DirectionsKey, map[string]*Direction{"lead": {Name: "New"}})
	}
	if err := o.GuardBatchWrite(map[string]any{"other": 1}, func() error { return nil }); err != nil || o.Of("lead").Name != "Old" {
		t.Fatal("a batch that left the row alone had it read again")
	}
	if err := o.GuardBatchWrite(map[string]any{settings.DirectionsKey: 1}, func() error { return errStore }); !errors.Is(err, errStore) {
		t.Fatal(err)
	}
	if err := o.GuardBatchWrite(map[string]any{settings.DirectionsKey: 1}, write); err != nil || o.Of("lead").Name != "New" || o.Of("noted") == nil {
		t.Fatalf("after the batch: %+v", o.Of("lead"))
	}
}

type outsideWriter struct {
	fenced func() error
	wrote  map[string]any
	err    error
}

func (w *outsideWriter) Fenced() error { return w.fenced() }
func (w *outsideWriter) Create(_ context.Context, _ string, _ db.OutsideDirection, values map[string]any) error {
	w.wrote = values
	return w.err
}

func TestAnOutsideAgentStandsForOneDirectionAndIsNotBeingClosed(t *testing.T) {
	o, _, _ := owned(t, map[string]*Direction{"dir_a": {Outside: &DirectionOutside{MachineID: "a", SessionID: "s"}}})
	ref := db.OutsideDirection{MachineID: "a", SessionID: "t"}
	create := func(id string, ref db.OutsideDirection, w *outsideWriter) error {
		return o.CreateOutside(t.Context(), id, "New", "p", start, ref, "profile", w)
	}
	free := func() error { return nil }
	// Closing an Agent sets its fence, then looks for a direction that stands for it: the fence has to be read where that
	// look waits, or both could miss each other and the Agent of a new direction be closed.
	held := &outsideWriter{fenced: func() error {
		if o.mu.TryLock() {
			o.mu.Unlock()
			t.Error("the fence was read outside the records' lock")
		}
		return errStore
	}}
	if err := create("dir_b", ref, held); !errors.Is(err, errStore) || held.wrote != nil {
		t.Fatalf("an Agent being closed: %v", err)
	}
	for id, r := range map[string]db.OutsideDirection{"dir_a": ref, "dir_b": {MachineID: "a", SessionID: "s"}} {
		if err := create(id, r, &outsideWriter{fenced: free}); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s %+v: %v", id, r, err)
		}
	}
	if err := create("dir_b", ref, &outsideWriter{fenced: free, err: errStore}); !errors.Is(err, errStore) || o.Of("dir_b") != nil {
		t.Fatalf("a direction that was not stored: %v %+v", err, o.Of("dir_b"))
	}
	w := &outsideWriter{fenced: free}
	if err := create("dir_b", ref, w); err != nil || w.wrote[settings.DirectionsKey] == nil || o.Of("dir_b").Outside.SessionID != "t" {
		t.Fatalf("created: %v %+v", err, o.Of("dir_b"))
	}
}

func TestARecordedRoleIsTheOnlyOneRead(t *testing.T) {
	o, m, _ := owned(t, map[string]*Direction{"unset": {}, "unknown": {RoleInEffect: "future"}, "lead": {RoleInEffect: "leader"}})
	rows := map[string]string{}
	for _, id := range []string{"unset", "unknown", "lead", "side"} {
		rows[supervisionRoleKey("a", id)] = supervisionRoleWord(supervisionrole.RoleSide())
	}
	if err := m.PutSetting(t.Context(), supervisionRolesKey, rows); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]supervisionrole.Role{"lead": supervisionrole.RoleLeader(), "side": supervisionrole.RoleSide()} {
		if role, ok := o.WorkingRole(t.Context(), "a", id); !ok || role != want {
			t.Errorf("%s: %v %v", id, role, ok)
		}
	}
	// A record without a usable role keeps the complete policy: the supplement must not narrow it.
	for _, id := range []string{"unset", "unknown", "none"} {
		if role, ok := o.WorkingRole(t.Context(), "a", id); ok {
			t.Errorf("%s: %v", id, role)
		}
	}
}

func TestSupervisionRoleKeyIsJSONSafeAndUnambiguous(t *testing.T) {
	if key := supervisionRoleKey("server", "conv1"); key != "6:serverconv1" { // no NUL: PostgreSQL jsonb rejects it in a key
		t.Fatalf("key: %q", key)
	}
	if supervisionRoleKey("a", "bc") == supervisionRoleKey("ab", "c") {
		t.Fatal("machine and conversation ids have an ambiguous concatenation")
	}
}

func TestRolesMovedTakesOnlyAProvenBaseline(t *testing.T) {
	o, m, _ := owned(t, nil)
	side := supervisionRoleKey("a", "joined")
	if err := m.PutSetting(t.Context(), supervisionRolesKey, map[string]string{side: "side"}); err != nil {
		t.Fatal(err)
	}
	m.fail("", supervisionRolesKey)
	o.RolesMoved(t.Context(), []string{"kept"}, []string{"kept", "joined", "unproven"}, map[string]string{"joined": "a", "unproven": "a"})
	if d := o.Of("joined"); d == nil || d.RoleInEffect != "side" || o.Of("unproven") != nil || o.Of("kept") != nil {
		t.Fatalf("moved: %+v", d)
	}
	if !o.roles.dirty || !m.logged("move assistant supervision role onto its direction: store down") {
		t.Fatal("the role's own row was not saved, and nobody will save it")
	}
	m.fail("", "")
	o.roles.m[side] = "side"
	delete(o.m, "joined")
	if o.RolesMoved(t.Context(), nil, []string{"joined"}, map[string]string{"joined": "a"}); o.roles.dirty {
		t.Fatal("still marked unsaved after a save that took")
	}
}

func TestReportsAreToldOnce(t *testing.T) {
	o, m, _ := owned(t, nil)
	ctx, now := t.Context(), start.Add(time.Hour)
	if from, ok := o.ReportsFrom(ctx, now); !ok || !from.Equal(start) {
		t.Fatalf("from: %v %v", from, ok)
	}
	found := []LeaderReport{ReviewReport(assistantwire.LeaderReached, "old", start.Add(-time.Minute)), ReviewReport(assistantwire.LeaderReached, "t", start),
		StuckReport("t"), PlanReport("p", now), PlanReport("old", start.Add(-time.Minute))}
	m.fail("", leaderReportsKey)
	if told, err := o.TellReports(ctx, now, found); err == nil || told != nil || !m.logged("(not told: they would be told again)") {
		t.Fatalf("not saved, yet told: %v %v", told, err)
	}
	m.fail("", "")
	told, err := o.TellReports(ctx, now, found)
	if err != nil || len(told) != 3 || told[0].Task() != "t" || told[1].Kind() != assistantwire.LeaderStuck || told[2].Plan() != "p" {
		t.Fatalf("told: %+v %v", told, err)
	}
	again := New(core{m}, time.Now, time.AfterFunc) // after a restart
	if told, err := again.TellReports(ctx, now.Add(23*time.Hour), found); err != nil || len(told) != 0 {
		t.Fatalf("told again: %+v %v", told, err)
	}
	if told, _ := again.TellReports(ctx, now.Add(24*time.Hour), found); len(told) != 1 || told[0].Kind() != assistantwire.LeaderStuck {
		t.Fatalf("still stuck a day later: %+v", told)
	}
	m.fail(leaderReportsKey, "")
	if _, err := New(core{m}, time.Now, time.AfterFunc).TellReports(ctx, now, found); !errors.Is(err, ErrUnread) {
		t.Fatalf("an unread book: %v", err)
	}
}

func always() bool { return true }

// Whether a conversation without a record gets one is decided under the records' lock: a seat it lost while the edit
// waited no longer counts. One that has a record is not asked about.
func TestAFirstRecordIsDecidedUnderTheLock(t *testing.T) {
	o, m, _ := owned(t, map[string]*Direction{"known": {ConversationOnly: true}})
	o.Of("known")
	seated, asked := true, 0
	mayCreate := func() bool {
		asked++
		if o.mu.TryLock() {
			o.mu.Unlock()
			t.Error("the seat was looked up without the records' lock")
		}
		return seated
	}
	for what, write := range map[string]func(id string) error{
		"notes": func(id string) error {
			_, _, err := o.SaveNotes(t.Context(), NewEdit(id, "a", false, false, mayCreate), "Note", nil, nil)
			return err
		},
		"policy": func(id string) error {
			_, err := o.SavePolicy(t.Context(), NewEdit(id, "a", false, false, mayCreate), assistantwire.AutoReviewPolicyOff, nil)
			return err
		},
	} {
		done, writes := make(chan error, 1), m.writes
		seated, asked = true, 0
		o.mu.Lock()
		go func() { done <- write("fresh") }()
		seated = false
		o.mu.Unlock()
		if err := <-done; !errors.Is(err, ErrNoDirection) || asked != 1 || m.writes != writes || o.Of("fresh") != nil {
			t.Errorf("%s after the seat was lost: %v, asked %d times, record %+v", what, err, asked, o.Of("fresh"))
		}
		if err := write("known"); err != nil || asked != 1 {
			t.Errorf("%s on a record that is there: %v, asked %d times", what, err, asked)
		}
	}
}

// A compare takes one time, from before its lookups, for every record it makes or ends.
func TestSyncUsesTheTimeItIsGiven(t *testing.T) {
	o, _, c := owned(t, map[string]*Direction{"left": {By: ByUser, At: start}})
	at := start.Add(time.Minute)
	c.add(time.Hour)
	o.Sync(t.Context(), at, "main", []string{"new"}, nil, nil, func(string) string { return "" }, nil, true, nil)
	if made, left := o.Of("new"), o.Of("left"); !made.At.Equal(at) || left.EndedAt == nil || !left.EndedAt.Equal(at) {
		t.Fatalf("made %+v, left %+v, want both at %v", made, left, at)
	}
}

// A promotion dates from before it waited for the records: an owner's edit made during the wait is newer.
func TestAPromotionDatesFromBeforeItWaits(t *testing.T) {
	o, _, c := owned(t, map[string]*Direction{"again": {By: ByUser, At: start.Add(-time.Hour), EndedAt: new(start.Add(-time.Minute))}})
	o.Of("again")
	read := make(chan struct{}, 1)
	o.now = func() time.Time { read <- struct{}{}; return c.now() }
	for _, id := range []string{"fresh", "again"} {
		at, done := c.now(), make(chan Direction, 1)
		o.mu.Lock()
		go func() { d, _, _ := o.Promote(t.Context(), id, "a", "", ""); done <- d }()
		select {
		case <-read:
		case <-time.After(2 * time.Second):
			t.Errorf("%s: the time was not read before the wait", id)
		}
		c.add(time.Hour)
		o.mu.Unlock()
		if d := <-done; !d.At.Equal(at) {
			t.Errorf("%s: promoted at %v, want %v", id, d.At, at)
		}
	}
}
