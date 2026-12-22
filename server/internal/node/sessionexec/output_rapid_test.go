package sessionexec

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Property checks for the Output authority: the Items and Runner cursor lanes
// are independent, strictly monotonic watermarks; a fresh runner lineage
// starts a new lane at zero; generation fencing is fail-closed and never moves
// the applied cursor; and Order labels every holder with its generation.

func rapidDrawUint64(t *rapid.T, name string, max uint64) uint64 {
	return rapid.Uint64Range(0, max).Draw(t, name)
}

// TestRapidCursorLanesAreMonotonicAndIndependent interleaves arbitrary
// (including duplicate and backwards) advances on the two cursor lanes of one
// session and on a second session. Each lane must equal its own independent
// high-water reference and never report a backwards move.
func TestRapidCursorLanesAreMonotonicAndIndependent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var out Output
		sessionA := rapid.SampledFrom([]string{"s-a", "s-b"}).Draw(t, "sessionA")
		sessionB := "s-other"
		itemsA := out.Items(sessionA)
		itemsB := out.Items(sessionB)
		runnerA := out.AttachRunner(sessionA)
		runnerB := out.AttachRunner(sessionB)

		var refItemsA, refItemsB, refRunnerA, refRunnerB uint64
		steps := rapid.IntRange(1, 80).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			target := rapid.IntRange(0, 3).Draw(t, "lane")
			seq := rapidDrawUint64(t, "seq", 60)
			switch target {
			case 0:
				moved := itemsA.Advance(seq)
				want := seq > refItemsA
				if moved != want {
					t.Fatalf("itemsA Advance(%d)=%v want %v (ref=%d)", seq, moved, want, refItemsA)
				}
				if want {
					refItemsA = seq
				}
			case 1:
				moved := itemsB.Advance(seq)
				want := seq > refItemsB
				if moved != want {
					t.Fatalf("itemsB Advance(%d)=%v want %v (ref=%d)", seq, moved, want, refItemsB)
				}
				if want {
					refItemsB = seq
				}
			case 2:
				moved := runnerA.Advance(seq)
				want := seq > refRunnerA
				if moved != want {
					t.Fatalf("runnerA Advance(%d)=%v want %v (ref=%d)", seq, moved, want, refRunnerA)
				}
				if want {
					refRunnerA = seq
				}
			default:
				moved := runnerB.Advance(seq)
				want := seq > refRunnerB
				if moved != want {
					t.Fatalf("runnerB Advance(%d)=%v want %v (ref=%d)", seq, moved, want, refRunnerB)
				}
				if want {
					refRunnerB = seq
				}
			}
			if got := itemsA.Value(); got != refItemsA {
				t.Fatalf("itemsA value=%d want %d", got, refItemsA)
			}
			if got := itemsB.Value(); got != refItemsB {
				t.Fatalf("itemsB value=%d want %d", got, refItemsB)
			}
			if got := runnerA.Value(); got != refRunnerA {
				t.Fatalf("runnerA value=%d want %d", got, refRunnerA)
			}
			if got := runnerB.Value(); got != refRunnerB {
				t.Fatalf("runnerB value=%d want %d", got, refRunnerB)
			}
		}
	})
}

// TestRapidAttachRunnerLineageStartsFreshLane proves that attaching a new
// runner lineage publishes a different cursor starting at zero while the old
// lineage's cursor keeps its own immutable high-water mark.
func TestRapidAttachRunnerLineageStartsFreshLane(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var out Output
		sid := rapid.SampledFrom([]string{"conv-1", "conv-2"}).Draw(t, "session")
		old := out.AttachRunner(sid)
		var oldMax uint64
		for i := 0; i < rapid.IntRange(1, 40).Draw(t, "seedSteps"); i++ {
			seq := rapidDrawUint64(t, "seedSeq", 50)
			if old.Advance(seq) && seq > oldMax {
				oldMax = seq
			}
		}
		if got := old.Value(); got != oldMax {
			t.Fatalf("old lineage cursor=%d want %d", got, oldMax)
		}

		newCursor := out.AttachRunner(sid)
		if newCursor == old {
			t.Fatal("AttachRunner reused the previous lineage cursor")
		}
		if got := out.Runner(sid); got != newCursor {
			t.Fatal("Runner did not publish the new lineage cursor")
		}
		if got := newCursor.Value(); got != 0 {
			t.Fatalf("new lineage starts at %d, want 0", got)
		}

		// The new lane moves independently of the frozen old lane.
		var refNew uint64
		for i := 0; i < rapid.IntRange(1, 20).Draw(t, "newSteps"); i++ {
			seq := rapidDrawUint64(t, "newSeq", 30)
			if newCursor.Advance(seq) && seq > refNew {
				refNew = seq
			}
		}
		if got := old.Value(); got != oldMax {
			t.Fatalf("old lineage cursor changed to %d after re-attach, want %d", got, oldMax)
		}
		if got := newCursor.Value(); got != refNew {
			t.Fatalf("new lineage cursor=%d want its own reference %d", got, refNew)
		}

		// A third lineage resets again and does not inherit the second's mark.
		third := out.AttachRunner(sid)
		if third == newCursor || third == old {
			t.Fatal("third lineage reused a prior cursor pointer")
		}
		if got := third.Value(); got != 0 {
			t.Fatalf("third lineage cursor=%d want 0", got)
		}
		if got := newCursor.Value(); got != refNew {
			t.Fatalf("second lineage mutated by third attach: %d want %d", got, refNew)
		}
	})
}

// TestRapidCommitItemsGenerationFence is the core fail-closed state machine:
// arbitrary reconnects, releases and commits with current, stale and nil
// bindings. A non-current binding must always get ErrStaleGeneration and must
// leave both the applied value and its generation label untouched; a current
// binding may move the watermark only forward and records its generation.
func TestRapidCommitItemsGenerationFence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Directory
		out := d.Output()
		ctx := context.Background()
		sid := "fenced"

		bindings := []*Binding[context.Context]{d.Connect(ctx)}
		var applied, appliedGen uint64

		steps := rapid.IntRange(1, 120).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			switch rapid.IntRange(0, 4).Draw(t, "op") {
			case 0:
				bindings = append(bindings, d.Connect(ctx))
			case 1:
				// Release the current binding.
				if cur := d.connection.Snapshot(); cur != nil {
					cur.Release()
				}
			case 2, 3, 4:
				var b *Binding[context.Context]
				choice := rapid.IntRange(0, 3).Draw(t, "bindingChoice")
				switch choice {
				case 0:
					b = d.connection.Snapshot()
				case 1:
					b = nil
				case 2:
					b = bindings[rapid.IntRange(0, len(bindings)-1).Draw(t, "oldBinding")]
				default:
					b = bindings[len(bindings)-1]
				}
				seq := rapidDrawUint64(t, "seq", applied+20)
				err := out.CommitItems(sid, seq, b)

				current := b != nil && b.Current()
				switch {
				case current:
					if err != nil {
						t.Fatalf("current gen %d commit seq %d: %v", b.Generation(), seq, err)
					}
					if seq > applied {
						applied = seq
						appliedGen = b.Generation()
					}
				default:
					if !errors.Is(err, ErrStaleGeneration) {
						t.Fatalf("stale/nil commit b=%v seq=%d err=%v want ErrStaleGeneration", b, seq, err)
					}
				}
				if got := out.Items(sid).Value(); got != applied {
					t.Fatalf("cursor moved to %d after commit (seq=%d current=%v), want %d",
						got, seq, current, applied)
				}
				if got := out.Items(sid).Generation(); got != appliedGen {
					t.Fatalf("cursor generation=%d want %d", got, appliedGen)
				}
			}
		}
	})
}

// TestRapidConnectionGenerationStrictlyIncreases interleaves binds and
// releases across ConnectionRef instances and directories. Every published
// generation is strictly greater than the previous one, including after a
// release placeholder.
func TestRapidConnectionGenerationStrictlyIncreases(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var ref ConnectionRef[context.Context]
		want := uint64(0)
		var last *Binding[context.Context]
		for i := 0; i < rapid.IntRange(1, 60).Draw(t, "binds"); i++ {
			if rapid.Bool().Draw(t, "releaseBeforeBind") && last != nil {
				last.Release()
			}
			b := ref.Bind(context.Background())
			if b.Generation() <= want {
				t.Fatalf("generation %d not strictly above %d", b.Generation(), want)
			}
			want = b.Generation()
			if !b.Current() || ref.Snapshot() != b {
				t.Fatal("fresh bind is not the current binding")
			}
			last = b
		}

		// Directory.Connect publishes through the same invariant.
		var d Directory
		prev := uint64(0)
		for i := 0; i < rapid.IntRange(1, 30).Draw(t, "directoryBinds"); i++ {
			b := d.Connect(context.Background())
			if b.Generation() <= prev || d.Generation() != b.Generation() {
				t.Fatalf("directory generation %d after %d", b.Generation(), prev)
			}
			prev = b.Generation()
			if rapid.Bool().Draw(t, "release") {
				b.Release()
				if d.Generation() != 0 {
					t.Fatal("released binding still reports a generation through Snapshot")
				}
			}
		}
	})
}

// orderSM is a sequential reference model for Order's labelled acquisition
// API. The model tracks whether the mutex is held and the label of its holder;
// every action asserts the exact label contract.
type orderSM struct {
	o     Order
	held  bool
	label uint64
}

func newOrderSM() *orderSM { return &orderSM{} }

func (m *orderSM) LockAs(t *rapid.T) {
	gen := rapid.Uint64Range(1, 9).Draw(t, "gen")
	if m.held {
		t.Skip("order already held")
	}
	m.o.LockAs(gen)
	m.held, m.label = true, gen
	if got := m.o.OwnerGeneration(); got != gen {
		t.Fatalf("LockAs(%d) label=%d", gen, got)
	}
}

func (m *orderSM) TryLockAsFree(t *rapid.T) {
	gen := rapid.Uint64Range(1, 9).Draw(t, "gen")
	if m.held {
		ok := m.o.TryLockAs(gen)
		if ok {
			t.Fatalf("TryLockAs(%d) succeeded while held by %d", gen, m.label)
		}
		if got := m.o.OwnerGeneration(); got != m.label {
			t.Fatalf("failed TryLockAs changed label to %d (holder %d)", got, m.label)
		}
		return
	}
	if !m.o.TryLockAs(gen) {
		t.Fatalf("TryLockAs(%d) failed on a free order", gen)
	}
	m.held, m.label = true, gen
	if got := m.o.OwnerGeneration(); got != gen {
		t.Fatalf("TryLockAs free label=%d want %d", got, gen)
	}
}

func (m *orderSM) LockUnlabelled(t *rapid.T) {
	if m.held {
		t.Skip("order already held")
	}
	m.o.Lock()
	m.held, m.label = true, 0
	if got := m.o.OwnerGeneration(); got != 0 {
		t.Fatalf("unlabelled Lock left label=%d", got)
	}
}

func (m *orderSM) TryLockUnlabelled(t *rapid.T) {
	if m.held {
		if m.o.TryLock() {
			t.Fatal("unlabelled TryLock succeeded while held")
		}
		if got := m.o.OwnerGeneration(); got != m.label {
			t.Fatalf("unlabelled failed TryLock changed label to %d", got)
		}
		return
	}
	if !m.o.TryLock() {
		t.Fatal("unlabelled TryLock failed on a free order")
	}
	m.held, m.label = true, 0
}

func (m *orderSM) Unlock(t *rapid.T) {
	if !m.held {
		t.Skip("order not held")
	}
	m.o.Unlock()
	m.held, m.label = false, 0
	if got := m.o.OwnerGeneration(); got != 0 {
		t.Fatalf("Unlock left owner label=%d", got)
	}
	if m.o.TryLockAs(7) {
		m.o.Unlock()
	} else {
		t.Fatal("order did not become acquirable after Unlock")
	}
}

func (m *orderSM) Check(t *rapid.T) {
	if m.held && m.o.OwnerGeneration() != m.label {
		t.Fatalf("owner label drifted: live=%d model=%d", m.o.OwnerGeneration(), m.label)
	}
	if !m.held && m.o.OwnerGeneration() != 0 {
		t.Fatalf("free order carries label %d", m.o.OwnerGeneration())
	}
}

func TestRapidOrderLabelStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sm := newOrderSM()
		t.Repeat(rapid.StateMachineActions(sm))
	})
}

// TestRapidOrderLabelsAreObservedUnderContention hammers labelled locks from
// many generations. The mutex must serialize all acquisitions and a released
// order must always read back zero; this mainly exercises the atomic label
// under -race and must never deadlock.
func TestRapidOrderLabelsAreObservedUnderContention(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var o Order
		const gens = 6
		const iterations = 40
		var wg sync.WaitGroup
		var active, maxActive atomic.Int32
		var violations atomic.Int32
		start := make(chan struct{})
		for g := uint64(1); g <= gens; g++ {
			wg.Add(1)
			go func(gen uint64) {
				defer wg.Done()
				<-start
				for i := 0; i < iterations; i++ {
					o.LockAs(gen)
					cur := active.Add(1)
					for {
						old := maxActive.Load()
						if cur <= old || maxActive.CompareAndSwap(old, cur) {
							break
						}
					}
					if cur > 1 {
						violations.Add(1)
					}
					active.Add(-1)
					if got := o.OwnerGeneration(); got != gen {
						violations.Add(1)
					}
					o.Unlock()
				}
			}(g)
		}
		close(start)
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("contended Order deadlocked")
		}
		if violations.Load() != 0 {
			t.Fatalf("Order label/serialization violations: %d", violations.Load())
		}
		if maxActive.Load() != 1 {
			t.Fatalf("max concurrent holders=%d want 1", maxActive.Load())
		}
		if got := o.OwnerGeneration(); got != 0 {
			t.Fatalf("final label=%d want 0", got)
		}
	})
}
