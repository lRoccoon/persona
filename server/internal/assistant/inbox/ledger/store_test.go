package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A round's changed items reach a store that writes many at once in one write, not one write each.
func TestSaveInboxWritesOnceForMany(t *testing.T) {
	var items []*item
	for i := range 300 {
		items = append(items, &item{ID: fmt.Sprintf("example:%d", i), Source: "example", UpdatedAt: time.Now()})
	}
	b, _, st := loaded(t, items...)
	st.batch = nil
	b.Save(t.Context(), items)
	if !slices.Equal(st.batches, []int{300}) {
		t.Fatalf("batches = %v, want one of 300", st.batches)
	}
	for _, it := range items {
		if st.writes[it.ID] != 1 {
			t.Fatalf("%s written %d times", it.ID, st.writes[it.ID])
		}
	}
}

// When writing them at once fails, each is written on its own: one that fails does not keep the others out.
func TestSaveInboxFallsBackOneByOne(t *testing.T) {
	items := []*item{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	b, h, st := loaded(t, items...)
	st.put = func(_ context.Context, id string, _ []byte) error {
		if id == "b" {
			return errDown
		}
		return nil
	}
	if failed := b.Save(t.Context(), items); len(st.batches) != 1 || len(failed) != 1 || !failed["b"] {
		t.Fatalf("batches %v, failed %v", st.batches, failed)
	}
	if st.writes["a"] != 1 || st.has("b") || st.writes["c"] != 1 || !slices.Equal(h.changed, []string{"a", "c"}) {
		t.Fatalf("writes %v, announced %v", st.writes, h.changed)
	}
}

// A start read that breaks off midway takes in nothing (the rows decoded before it are dropped), and until one goes
// through nothing is written over what is stored. The next caller reads again.
func TestInboxLoadBrokenMidwayTakesNothing(t *testing.T) {
	st := newRowStore()
	st.rows["a"], st.rows["b"] = []byte(`{"id":"a","source":"example"}`), []byte(`{"id":"b","source":"example"}`)
	st.cut = 1
	b, h := newBook(t, st)
	if err := b.Ready(t.Context()); !errors.Is(err, ErrUnread) || b.Loaded() || len(b.items) != 0 {
		t.Fatalf("a read broken after one row: %v, loaded %v, %d items in memory", err, b.Loaded(), len(b.items))
	}
	b.Save(t.Context(), []*item{{ID: "a", Title: "from memory"}})
	if len(st.writes) != 0 || h.announced != 0 {
		t.Fatalf("saved over an unread store: %v, announced %d", st.writes, h.announced)
	}
	st.cut = 0
	if err := b.Ready(t.Context()); err != nil || !b.Loaded() || len(b.items) != 2 {
		t.Fatalf("the next read: %v, %d items", err, len(b.items))
	}
}

// The history is purged at the load and then at most once an hour, whatever the rounds ask.
func TestInboxHistoryIsPurgedHourly(t *testing.T) {
	st := newRowStore()
	b, h := newBook(t, st)
	h.now = time.Now()
	old := h.now.Add(-KeepHistory - time.Minute)
	keep := func() {
		if err := st.PutInboxItem(t.Context(), "old", []byte(`{"id":"old"}`), old, &old); err != nil {
			t.Fatal(err)
		}
	}
	keep()
	if err := b.Ready(t.Context()); err != nil || st.has("old") {
		t.Fatalf("the load kept an item past the history: %v", err)
	}
	keep()
	if b.PurgeHistory(t.Context(), h.now.Add(PurgeEvery-time.Second)); !st.has("old") {
		t.Fatal("purged again within the hour")
	}
	if b.PurgeHistory(t.Context(), h.now.Add(PurgeEvery)); st.has("old") {
		t.Fatal("not purged after an hour")
	}
}

// Two requests on one item reach the store in the order they changed it: an undo that queued behind the filing it takes
// back is what a restart reads.
func TestInboxPersistenceKeepsLatestState(t *testing.T) {
	it := &item{ID: "item", Source: "example", UpdatedAt: time.Now()}
	b, _, st := loaded(t, it)
	entered, release, second := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var first sync.Once
	st.put = func(context.Context, string, []byte) error {
		waited := false
		first.Do(func() { close(entered); <-release; waited = true })
		if !waited {
			close(second)
		}
		return nil
	}
	set := func(done bool) <-chan struct{} {
		w, err := b.StageDone("item", done, false, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		saved := make(chan struct{})
		go func() {
			defer close(saved)
			if failed := b.SaveFilings(context.Background(), []*Filing{w}); len(failed) != 0 {
				t.Errorf("filing failed: %v", failed)
			}
		}()
		return saved
	}
	filed := set(true)
	within(t, entered, "the first save did not reach the store")
	undone := set(false)
	select {
	case <-second:
		t.Error("the undo was written while the filing was")
	case <-time.After(100 * time.Millisecond): // it waits its turn
	}
	close(release)
	within(t, filed, "the filing did not finish")
	within(t, undone, "the undo did not finish")
	if row := st.row(t, "item"); !row.Open() || row.DoneBy != "" || st.done["item"] != nil {
		t.Fatalf("the completed save overwrote the undo: %+v", row)
	}
	st.put = nil
	again, _ := newBook(t, st)
	if err := again.Ready(t.Context()); err != nil || again.items["item"] == nil || !again.items["item"].Open() {
		t.Fatalf("the undo was lost after a restart: %v %+v", err, again.items["item"])
	}
}

// Deleting a source waits for the save under way: deleted first, the older snapshot would bring the row back.
func TestInboxForgetSerializesWithPersistence(t *testing.T) {
	it := &item{ID: "item", Source: "example", UpdatedAt: time.Now()}
	b, h, st := loaded(t, it)
	forgot, deleted := make(chan struct{}), make(chan struct{})
	st.drop = func(context.Context) error { close(deleted); return nil }
	st.put = func(context.Context, string, []byte) error {
		go func() {
			defer close(forgot)
			if n, err := b.ForgetSource(context.Background(), "example"); err != nil || n != 1 {
				t.Errorf("forget: %d %v", n, err)
			}
		}()
		select {
		case <-deleted:
			t.Error("the rows were deleted while an older save was still in progress")
		case <-time.After(100 * time.Millisecond):
		}
		return nil
	}
	b.Save(t.Context(), []*item{it})
	within(t, forgot, "the deletion did not finish")
	if st.has("item") || len(b.items) != 0 || !slices.Equal(h.forgotten, []string{"item"}) {
		t.Fatalf("the snapshot brought the item back: %v, the flows forgot %v", b.items, h.forgotten)
	}
	st.put = nil
	b.Save(t.Context(), []*item{it}) // the pointer a save queued before the deletion carries
	if st.has("item") {
		t.Fatal("a queued save brought a deleted item back")
	}
}

// The rows go before the items: a failed deletion keeps everything in place, and the retry finishes it.
func TestInboxForgetPersistsBeforeMemoryDelete(t *testing.T) {
	items := []*item{{ID: "a", Source: "example"}, {ID: "b", Source: "example"}, {ID: "c", Source: "other"}}
	b, _, st := loaded(t, items...)
	b.Save(t.Context(), items)
	st.drop = func(context.Context) error { return errDown }
	if n, err := b.ForgetSource(t.Context(), "example"); !errors.Is(err, errDown) || n != 0 || b.items["a"] != items[0] || !st.has("a") || !st.has("b") {
		t.Fatalf("forget with the store down: %d %v, %d items", n, err, len(b.items))
	}
	st.drop = nil
	if n, err := b.ForgetSource(t.Context(), "example"); err != nil || n != 2 || len(b.items) != 1 || st.has("a") || st.has("b") || !st.has("c") {
		t.Fatalf("the retry: %d %v, %d items", n, err, len(b.items))
	}
}

// Moving an item of the history back while its source's data is being deleted waits for the deletion and finds nothing:
// a row read before the deletion ended would come back to life in memory, and the next save would store it again.
func TestInboxHistoryDoesNotComeBackFromASourceBeingDeleted(t *testing.T) {
	st, old := newRowStore(), time.Now().Add(-20*24*time.Hour)
	raw, _ := json.Marshal(&item{ID: "example:old", Source: "example", UpdatedAt: old, DoneAt: &old, DoneBy: "user"})
	if err := st.PutInboxItem(t.Context(), "example:old", raw, old, &old); err != nil {
		t.Fatal(err)
	}
	b, _ := newBook(t, st)
	if err := b.Ready(t.Context()); err != nil || len(b.items) != 0 {
		t.Fatalf("load: %v, %d items", err, len(b.items))
	}
	restored := make(chan struct{})
	st.drop = func(ctx context.Context) error {
		go func() {
			defer close(restored)
			b.RestoreDone(context.WithoutCancel(ctx), []string{"example:old"})
		}()
		select {
		case <-restored:
			t.Error("the history was read back in the middle of the deletion")
		case <-time.After(100 * time.Millisecond): // it waits
		}
		return nil
	}
	if n, err := b.ForgetSource(t.Context(), "example"); err != nil || n != 1 {
		t.Fatalf("forget: %d %v", n, err)
	}
	within(t, restored, "the restore did not finish")
	if len(b.items) != 0 || st.has("example:old") {
		t.Fatalf("a deleted item came back: %v", b.items)
	}
}

// One teller counts at a time, off the save's way, and what changes meanwhile is counted once more after it.
func TestNeedsYouIsToldOnceMoreForWhatChangedMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, h, _ := loaded(t, &item{ID: "a"})
		synctest.Wait()
		h.counts = 0
		hold := make(chan struct{})
		h.count = func() { <-hold }
		for range 5 {
			b.TellNeedsYou() // never waits for the hub
		}
		synctest.Wait()
		if h.counts != 0 || !b.counting.telling {
			t.Fatalf("told %d times with the first held", h.counts)
		}
		close(hold)
		synctest.Wait()
		if h.counts != 2 || b.counting.telling {
			t.Fatalf("told %d times for five changes, want the first and the last", h.counts)
		}
	})
}

// Held hands the items out only while they are held.
func TestHeldNeedsAHold(t *testing.T) {
	b, _, _ := loaded(t, &item{ID: "a"})
	b.Hold()
	if b.mu.TryLock() || b.Held().Items()["a"] == nil {
		t.Fatal("the items were not held")
	}
	b.Release()
	defer func() {
		if recover() == nil {
			t.Fatal("the items were handed out without a hold")
		}
	}()
	b.Held()
}

// While a purge of what is stored is unfinished nobody reads the items, read before or not. The deletion itself goes on.
func TestAnUnfinishedPurgeKeepsReadersOut(t *testing.T) {
	b, _, st := loaded(t, &item{ID: "a", Source: "example", UpdatedAt: time.Now()})
	b.Save(t.Context(), []*item{b.items["a"]})
	purge := func(done bool) {
		if err := st.PutSetting(t.Context(), assistantwire.PurgeLedgerSetting, assistantwire.PurgeLedger{Intents: map[assistantwire.PurgeID]assistantwire.PurgeIntent{
			"purge": {Tombstone: assistantwire.PurgeTombstone{Selector: assistantwire.PurgeSelector{Source: "example", IncludeInbox: true}}, InboxDone: done}}}); err != nil {
			t.Fatal(err)
		}
	}
	purge(false)
	fresh, _ := newBook(t, st)
	for name, b := range map[string]*Book{"read before": b, "not read yet": fresh} {
		if err := b.Ready(t.Context()); !errors.Is(err, ErrUnread) {
			t.Errorf("%s: a reader during the purge got %v", name, err)
		}
	}
	if err := fresh.ReadyForPurge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := fresh.ForgetSource(t.Context(), "example"); err != nil || n != 1 || st.has("a") {
		t.Errorf("the purge deleted %d: %v", n, err)
	}
	purge(true)
	if err := b.Ready(t.Context()); err != nil {
		t.Errorf("a reader after the purge got %v", err)
	}
}

// An item a collection has started but not let in yet is already there for whoever would add it again or list it.
func TestReadsCountWhatTheRunningRoundStarted(t *testing.T) {
	b, _, _ := loaded(t, &item{ID: "root"})
	r := b.BeginRound(false)
	b.Hold()
	r.Stage(&item{ID: "staged", Parent: &record.InboxParent{Kind: ParentInbox, ID: "root"}}, "source")
	b.Release()
	if got := b.ExistingIDs([]string{"root", "staged", "other"}); !got["root"] || !got["staged"] || got["other"] {
		t.Fatalf("existing = %v", got)
	}
	tree, err := b.Tree(ParentInbox, "root")
	if err != nil || len(tree.Children()) != 1 || tree.Children()[0].ID != "staged" {
		t.Fatalf("children = %+v, %v", tree.Children(), err)
	}
}
