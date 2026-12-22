package sessionexec

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestOutputFiveHundredConcurrentPushesOrdered models the watch push path:
// each concurrent refresh claims the next transcript span under the resident
// per-session order and emits it in that same critical section. The wire
// sequence must be strictly increasing, contiguous and gap-free.
func TestOutputFiveHundredConcurrentPushesOrdered(t *testing.T) {
	const n = 500
	var d Directory
	out := d.Output()

	var mu sync.Mutex
	emitted := make([]uint64, 0, n)
	var next uint64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lock := out.Lock("session-1")
			lock.Lock()
			defer lock.Unlock()
			// Claim the next read position and emit the item atomically with it,
			// exactly as refreshLocked reads a span then pushes under pushLock.
			seq := next
			next++
			mu.Lock()
			emitted = append(emitted, seq)
			mu.Unlock()
			out.Items("session-1").Advance(seq + 1)
		}()
	}
	close(start)
	wg.Wait()

	if len(emitted) != n {
		t.Fatalf("emitted %d pushes, want %d", len(emitted), n)
	}
	for i, seq := range emitted {
		if seq != uint64(i) {
			t.Fatalf("push order broken at position %d: got seq %d, want %d (first divergence)", i, seq, i)
		}
	}
	if got := out.Items("session-1").Value(); got != n {
		t.Fatalf("item cursor = %d, want %d", got, n)
	}
}

// TestOutputSessionsDoNotSerializeEachOther proves the order is per session:
// one session's held lock never blocks another session's push.
func TestOutputSessionsAreIndependent(t *testing.T) {
	var d Directory
	out := d.Output()
	held := out.Lock("a")
	held.Lock()
	done := make(chan struct{})
	go func() {
		out.Lock("b").Lock()
		out.Lock("b").Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("session b waited on session a's lock")
	}
	held.Unlock()
}

// TestOutputGenerationFencingRejectsStaleLatePush is the W5-4 fail-closed
// guarantee: after a newer connection binds, a late push from the old
// generation is rejected and cannot move the cursor.
func TestOutputGenerationFencingRejectsStaleLatePush(t *testing.T) {
	ctx := context.Background()
	var d Directory
	out := d.Output()

	first := d.Connect(ctx)
	if first.Generation() != 1 {
		t.Fatalf("first generation = %d, want 1", first.Generation())
	}
	if err := out.CommitItems("s", 10, first); err != nil {
		t.Fatalf("current generation commit failed: %v", err)
	}
	if got := out.Items("s").Value(); got != 10 {
		t.Fatalf("cursor = %d, want 10", got)
	}

	// A replacement connection publishes generation 2 on the same Directory.
	second := d.Connect(ctx)
	if second.Generation() != 2 || !second.Current() || first.Current() {
		t.Fatal("generation replacement did not fence the old binding")
	}

	// The old generation's late push, even with a higher sequence, is rejected.
	if err := out.CommitItems("s", 999, first); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale commit error = %v, want ErrStaleGeneration", err)
	}
	if got := out.Items("s").Value(); got != 10 {
		t.Fatalf("stale push regressed/moved cursor to %d", got)
	}
	if got := out.Items("s").Generation(); got != 1 {
		t.Fatalf("cursor generation = %d, want 1 (stale advance must not record)", got)
	}

	// The new generation continues from the resident watermark.
	if err := out.CommitItems("s", 11, second); err != nil {
		t.Fatalf("new generation commit failed: %v", err)
	}
	if got := out.Items("s").Value(); got != 11 {
		t.Fatalf("cursor = %d, want 11", got)
	}
	if got := out.Items("s").Generation(); got != 2 {
		t.Fatalf("cursor generation = %d, want 2", got)
	}

	// A released binding is fenced too.
	if second.Release() {
		if err := out.CommitItems("s", 12, second); !errors.Is(err, ErrStaleGeneration) {
			t.Fatalf("released commit error = %v, want ErrStaleGeneration", err)
		}
	}
	// A nil binding (no connection) never commits through the fenced path.
	if err := out.CommitItems("s", 12, nil); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("nil commit error = %v, want ErrStaleGeneration", err)
	}
}

// TestOutputSharedLockSurvivesGenerationReplacement proves the resident order
// mutex is the same object across connection generations: a late old
// generation cannot enter a second, independent critical section.
func TestOutputSharedLockSurvivesGenerationReplacement(t *testing.T) {
	var d Directory
	out := d.Output()
	first := d.Connect(context.Background())
	oldMu := out.Lock("s")
	oldMu.Lock()

	replaced := d.Connect(context.Background())
	_ = replaced

	entered := make(chan struct{})
	go func() {
		out.Lock("s").Lock() // the new generation reaches the SAME resident lock
		out.Lock("s").Unlock()
		close(entered)
	}()
	select {
	case <-entered:
		t.Fatal("new generation overtook the old generation's held order")
	case <-time.After(50 * time.Millisecond):
	}
	oldMu.Unlock()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("new generation never acquired the shared order after release")
	}
	_ = first
}

// TestOutputRunnerAndWatchCursorsStayContinuousAcrossGenerations verifies the
// two cursor lanes live in one resident Output and keep advancing without
// regression across connection replacements; the runner lane survives the
// reconnect because its runner lineage persists.
func TestOutputRunnerAndWatchCursorsStayContinuousAcrossGenerations(t *testing.T) {
	var d Directory
	out := d.Output()

	// Watch (transcript item) lane on generation 1.
	g1 := d.Connect(context.Background())
	if err := out.CommitItems("conv-7", 100, g1); err != nil {
		t.Fatal(err)
	}
	// Runner event lane for the same conversation, seeded at its adopted base.
	runner := out.AttachRunner("conv-7")
	runner.Advance(4)
	for _, seq := range []uint64{5, 6, 7} {
		runner.Advance(seq)
	}
	if got := out.Runner("conv-7").Value(); got != 7 {
		t.Fatalf("runner cursor = %d, want 7", got)
	}

	// Reconnect: generation 2. The runner process and its cursor persist.
	g2 := d.Connect(context.Background())
	if out.Runner("conv-7") != runner {
		t.Fatal("runner cursor was replaced by a hub reconnect")
	}
	runner.Advance(8)
	if err := out.CommitItems("conv-7", 101, g2); err != nil {
		t.Fatal(err)
	}
	// Old generation cannot move either lane's fenced item cursor.
	if err := out.CommitItems("conv-7", 999, g1); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("old gen commit = %v, want fence", err)
	}

	if got := out.Items("conv-7").Value(); got != 101 {
		t.Fatalf("watch cursor = %d, want 101", got)
	}
	if got := runner.Value(); got != 8 {
		t.Fatalf("runner cursor = %d, want 8", got)
	}
	// Cursors are monotonic: a duplicate/lower sequence is ignored.
	if runner.Advance(3) {
		t.Fatal("runner cursor moved backwards")
	}
	if got := runner.Value(); got != 8 {
		t.Fatalf("runner cursor regressed to %d", got)
	}
}

// TestOutputNewRunnerLineageResetsCursor documents that a fresh runner process
// lineage starts its event sequence over and therefore gets a fresh lane.
func TestOutputNewRunnerLineageResetsCursor(t *testing.T) {
	var d Directory
	out := d.Output()
	first := out.AttachRunner("c")
	first.Advance(50)
	second := out.AttachRunner("c")
	if second == first {
		t.Fatal("a new runner lineage reused the prior cursor")
	}
	if got := out.Runner("c").Value(); got != 0 {
		t.Fatalf("new lineage cursor = %d, want 0", got)
	}
	second.Advance(1)
	if got := out.Runner("c").Value(); got != 1 {
		t.Fatalf("new lineage cursor = %d, want 1", got)
	}
}

// TestOutputConcurrentReconnectHeartbeatTakeover hammers generation rebinds,
// fenced commits, lock acquisition and runner attachment concurrently. It must
// finish without deadlock and report no DATA RACE under -race.
func TestOutputConcurrentReconnectHeartbeatTakeover(t *testing.T) {
	var d Directory
	out := d.Output()
	ctx := context.Background()

	const sessions = 8
	const iterations = 200

	var wg sync.WaitGroup
	// Reconnect generations.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				b := d.Connect(ctx)
				_ = b
			}
		}()
	}
	// Heartbeat-style fenced commits on the current snapshot.
	for s := 0; s < sessions; s++ {
		id := fmt.Sprintf("s-%d", s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				b := d.Connect(ctx) // every heartbeat may observe/replace a gen
				_ = out.CommitItems(id, uint64(i+1), b)
				_ = d.Generation()
			}
		}()
	}
	// Concurrent ordered pushes per session.
	for s := 0; s < sessions; s++ {
		id := fmt.Sprintf("p-%d", s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				mu := out.Lock(id)
				mu.Lock()
				_ = out.Items(id).Advance(uint64(i + 1))
				mu.Unlock()
			}
		}()
	}
	// Runner takeover: attach fresh lineages and publish cursors.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			c := out.AttachRunner("runner-hammer")
			c.Advance(uint64(i + 1))
			_ = out.Runner("runner-hammer")
		}
	}()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("concurrent reconnect/heartbeat/takeover deadlocked")
	}
}

// TestOrderTryLockScopedByGeneration proves the resident order labels its
// holder's ConnectionRef generation. A failed TryLock can then tell a
// same-generation refresh (safe to coalesce) from a replaced generation's late
// catch-up (which must not be treated as the new owner's own read).
func TestOrderTryLockScopedByGeneration(t *testing.T) {
	var d Directory
	out := d.Output()
	const sid = "owner-scoped"

	old := out.LockFor(sid, 1)
	old.Lock()
	if got := old.OwnerGeneration(); got != 1 {
		t.Fatalf("holder label = %d, want 1", got)
	}

	cur := out.LockFor(sid, 2)
	if cur.TryLock() {
		cur.Unlock()
		t.Fatal("new-generation TryLock succeeded while the old generation holds the order")
	}
	if got := cur.OwnerGeneration(); got != 1 {
		t.Fatalf("held owner = %d, want stale generation 1", got)
	}

	same := out.LockFor(sid, 1)
	if same.TryLock() {
		same.Unlock()
		t.Fatal("same-generation TryLock succeeded while the holder is active")
	}
	if got := same.OwnerGeneration(); got != 1 {
		t.Fatalf("same-generation owner = %d, want 1", got)
	}

	old.Unlock()
	if !cur.TryLock() {
		t.Fatal("TryLock failed after the old holder released")
	}
	if got := cur.OwnerGeneration(); got != 2 {
		t.Fatalf("new holder label = %d, want 2", got)
	}
	cur.Unlock()
	if got := out.Lock(sid).OwnerGeneration(); got != 0 {
		t.Fatalf("owner label after unlock = %d, want 0", got)
	}
}
