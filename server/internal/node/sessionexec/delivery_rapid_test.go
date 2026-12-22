package sessionexec

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// Property checks for Deliveries:
//   - Once executes a send at most once per client_msg_id once a result is
//     retained; a confirmed "delivered:none" refusal is forgotten and retried;
//   - OnceReplacing supersedes only the exact previous receipt it was given
//     and restores it on CodeEchoUnconfirmed;
//   - Replace swaps the current receipt without changing the immutable result
//     an earlier receipt holder already captured.

func rapidDeliveryErr(kind int) error {
	switch kind {
	case 0:
		return nil
	case 1:
		// Explicit refusal: nothing reached the runtime.
		return &rpc.Error{Code: "input_draft", Message: "nothing typed", Data: []byte(`{"delivered":"none"}`)}
	case 2:
		// Plain failure: Once converges it to delivered=unknown.
		return errors.New("socket closed mid-send")
	case 3:
		// Already an ambiguous unknown receipt.
		return Uncertain(errors.New("timeout awaiting echo"))
	case 4:
		return &rpc.Error{Code: proto.CodeEchoUnconfirmed, Message: "echo unconfirmed"}
	default:
		return errors.New("unexpected transport reset")
	}
}

func isConfirmedNone(err error) bool { return ConfirmedNotDelivered(err) }

// TestRapidOnceDedupeWithIndependentReference interleaves Once calls over a
// small id pool and checks each call against a white-box reference of whether
// a receipt is currently retained. Every retained receipt suppresses the send;
// a confirmed-none outcome removes the receipt so the next call sends again.
func TestRapidOnceDedupeWithIndependentReference(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Deliveries
		ids := []string{"m-1", "m-2", "m-3"}
		calls := map[string]*atomic.Int32{}
		for _, id := range ids {
			calls[id] = &atomic.Int32{}
		}

		for i := 0; i < rapid.IntRange(1, 100).Draw(t, "steps"); i++ {
			id := rapid.SampledFrom(append(append([]string{}, ids...), "")).Draw(t, "id")
			outcome := rapid.IntRange(0, 5).Draw(t, "outcome")
			before := d.sent[id] // white-box: no concurrency in this property
			beforeCalls := int32(0)
			if id != "" {
				beforeCalls = calls[id].Load()
			}

			got := d.Once(id, func() error {
				if id != "" {
					calls[id].Add(1)
				}
				return rapidDeliveryErr(outcome)
			})

			if id == "" {
				// Empty ids bypass dedupe entirely: the closure ran once.
				continue
			}
			counter := calls[id]
			if before != nil {
				if counter.Load() != beforeCalls {
					t.Fatalf("Once(%s) ran send despite retained receipt", id)
				}
				if got != before.err {
					t.Fatalf("Once(%s) returned %v, want immutable cached %v", id, got, before.err)
				}
				if d.sent[id] != before {
					t.Fatalf("Once(%s) replaced a retained receipt", id)
				}
				continue
			}

			// No receipt before this call: the send ran exactly once.
			if counter.Load() != beforeCalls+1 {
				t.Fatalf("Once(%s) send calls delta=%d want 1", id, counter.Load()-beforeCalls)
			}
			if isConfirmedNone(rapidDeliveryErr(outcome)) {
				if d.sent[id] != nil {
					t.Fatalf("delivered:none refusal retained for %s", id)
				}
			} else {
				r := d.sent[id]
				if r == nil {
					t.Fatalf("non-refusal outcome %d did not retain a receipt", outcome)
				}
				if got != r.err {
					t.Fatalf("Once(%s) result %v differs from receipt err %v", id, got, r.err)
				}
			}
		}
	})
}

// TestRapidOnceSuccessfulSendNeverRepeats is the headline idempotency property
// under random retry interleaving: after a successful first delivery, any
// number of later Once calls with a counting send must execute it once and
// observe the same nil result.
func TestRapidOnceSuccessfulSendNeverRepeats(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Deliveries
		var sends atomic.Int32
		id := rapid.SampledFrom([]string{"k", "k-2"}).Draw(t, "id")
		if err := d.Once(id, func() error { sends.Add(1); return nil }); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < rapid.IntRange(1, 40).Draw(t, "retries"); i++ {
			err := d.Once(id, func() error { sends.Add(1); return nil })
			if err != nil {
				t.Fatalf("retry %d: %v", i, err)
			}
		}
		if got := sends.Load(); got != 1 {
			t.Fatalf("successful send executed %d times, want 1", got)
		}
	})
}

// TestRapidOnceRefusedNoneAllowsRetry proves the explicit refusal is forgotten:
// a confirmed-none outcome leaves no receipt, so the next call sends again;
// every retained (success/ambiguous) outcome keeps suppressing later sends
// until a confirmed-none call forgets the key.
func TestRapidOnceRefusedNoneAllowsRetry(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Deliveries
		var sends atomic.Int32
		id := "refused"

		// Start from a clean key. Each iteration draws the outcome of the send
		// that runs only when no receipt is retained at entry.
		for i := 0; i < rapid.IntRange(1, 40).Draw(t, "rounds"); i++ {
			entryRetained := d.sent[id] != nil
			kind := rapid.IntRange(0, 5).Draw(t, "kind")
			err := d.Once(id, func() error {
				sends.Add(1)
				return rapidDeliveryErr(kind)
			})

			if entryRetained {
				// The cached receipt suppresses the send closure entirely and
				// the call returns the cached result unchanged.
				if d.sent[id] == nil || err != d.sent[id].err {
					t.Fatalf("cached call returned %v, receipt err %v", err, d.sent[id])
				}
				continue
			}

			// No receipt at entry: the closure ran once with the drawn outcome.
			if kind == 1 {
				if !isConfirmedNone(err) {
					t.Fatalf("none round converged to %v", err)
				}
				if d.sent[id] != nil {
					t.Fatal("none refusal was retained")
				}
				// The very next call must send again.
				again := d.Once(id, func() error { sends.Add(1); return nil })
				if again != nil {
					t.Fatalf("retry after none: %v", again)
				}
				if d.sent[id] == nil {
					t.Fatal("successful retry did not retain a receipt")
				}
			} else {
				if d.sent[id] == nil {
					t.Fatalf("non-none round (kind %d) was not retained", kind)
				}
				before := sends.Load()
				retry := d.Once(id, func() error { sends.Add(1); return nil })
				if sends.Load() != before {
					t.Fatalf("retry after retained kind %d re-ran send", kind)
				}
				if retry != err {
					t.Fatalf("retry result %v != cached %v", retry, err)
				}
			}
		}
		if sends.Load() < 1 {
			t.Fatal("no send executed")
		}
	})
}

// TestRapidOnceReplacingOnlySupersedesExactPrevious drives the echo-checked
// replacement state machine. The replacement runs only when the current
// receipt is exactly the drawn previous pointer; echo_unconfirmed restores
// that previous receipt, none clears the key, and other outcomes publish the
// new receipt.
func TestRapidOnceReplacingOnlySupersedesExactPrevious(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Deliveries
		id := "msg"

		// Establish an ambiguous retained attempt (plain error converges to unknown).
		first := errors.New("first attempt ambiguous")
		if err := d.Once(id, func() error { return first }); err == nil || !MaybeDelivered(err) {
			t.Fatalf("setup error=%v want delivered=unknown", err)
		}
		prev := d.sent[id]
		if prev == nil || !prev.doneIsClosed() {
			t.Fatal("setup receipt missing or in flight")
		}

		// A foreign previous pointer must not supersede the current receipt.
		foreign := &Receipt{done: make(chan struct{})}
		close(foreign.done)
		var foreignCalls atomic.Int32
		got := d.OnceReplacing(id, foreign, func() error {
			foreignCalls.Add(1)
			return nil
		})
		if foreignCalls.Load() != 0 {
			t.Fatal("OnceReplacing ran send for a non-matching previous receipt")
		}
		if got != prev.err {
			t.Fatalf("foreign previous returned %v want current %v", got, prev.err)
		}
		if d.sent[id] != prev {
			t.Fatal("foreign previous disturbed the current receipt")
		}

		// The exact previous receipt is replaceable; draw the recheck outcome.
		outcome := rapid.IntRange(0, 4).Draw(t, "recheckOutcome")
		var recheckCalls atomic.Int32
		recheckErr := rapidDeliveryErr(outcome)
		got = d.OnceReplacing(id, prev, func() error {
			recheckCalls.Add(1)
			return recheckErr
		})
		if recheckCalls.Load() != 1 {
			t.Fatalf("matching previous recheck calls=%d want 1", recheckCalls.Load())
		}

		switch outcome {
		case 4: // CodeEchoUnconfirmed: restore previous.
			echo, ok := got.(*rpc.Error)
			if !ok || echo.Code != proto.CodeEchoUnconfirmed {
				t.Fatalf("echo result=%v want echo_unconfirmed", got)
			}
			if d.sent[id] != prev {
				t.Fatal("echo_unconfirmed did not restore the previous receipt")
			}
			retry := d.Once(id, func() error { t.Fatal("replayed send after echo restore"); return nil })
			if retry != prev.err {
				t.Fatalf("post-echo retry=%v want previous err %v", retry, prev.err)
			}
		case 1: // confirmed none: forget, allow a fresh send.
			if d.sent[id] != nil {
				t.Fatal("confirmed-none recheck retained a receipt")
			}
			var retryCalls atomic.Int32
			if err := d.Once(id, func() error { retryCalls.Add(1); return nil }); err != nil {
				t.Fatal(err)
			}
			if retryCalls.Load() != 1 {
				t.Fatal("retry after none recheck did not run send")
			}
		default: // success / plain / already-unknown: new receipt is current.
			r := d.sent[id]
			if r == nil || r == prev {
				t.Fatalf("outcome %d did not publish a new receipt", outcome)
			}
			if got != r.err {
				t.Fatalf("recheck result %v != receipt err %v", got, r.err)
			}
			if outcome == 0 && r.err != nil {
				t.Fatal("successful recheck recorded an error")
			}
			retry := d.Once(id, func() error { t.Fatal("replayed send after replacement"); return nil })
			if retry != r.err {
				t.Fatalf("retry after replacement=%v want %v", retry, r.err)
			}
		}
	})
}

// TestRapidReplaceKeepsOldReceiptImmutable verifies Replace installs a new
// receipt while every holder of the old receipt keeps observing its original
// result.
func TestRapidReplaceKeepsOldReceiptImmutable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Deliveries
		id := rapid.SampledFrom([]string{"r1", "r2"}).Draw(t, "id")
		// The initial receipt must be retained: a confirmed-none outcome is
		// forgotten by Once, so draw only retaining outcomes for the setup.
		oldKind := rapid.SampledFrom([]int{0, 2, 3, 4, 5}).Draw(t, "oldOutcome")
		oldErr := rapidDeliveryErr(oldKind)
		if err := d.Once(id, func() error { return oldErr }); err != nil && oldErr == nil {
			t.Fatalf("setup: %v", err)
		}
		old := d.sent[id]
		if old == nil {
			t.Fatal("initial receipt missing")
		}
		wantOld := old.err

		newErr := rapidDeliveryErr(rapid.IntRange(0, 5).Draw(t, "newOutcome"))
		d.Replace(id, newErr)
		current := d.sent[id]
		if current == old {
			t.Fatal("Replace did not install a new receipt")
		}
		if current.err != newErr {
			t.Fatalf("new receipt err=%v want %v", current.err, newErr)
		}
		if old.err != wantOld {
			t.Fatalf("old receipt mutated: %v -> %v", wantOld, old.err)
		}
		select {
		case <-old.done:
		default:
			t.Fatal("old receipt done channel not closed")
		}

		// A late Once follows the new receipt, not the captured old one.
		got := d.Once(id, func() error { t.Fatal("send ran after Replace"); return nil })
		if got != current.err {
			t.Fatalf("Once after Replace=%v want new err %v", got, current.err)
		}
		if old.err != wantOld {
			t.Fatal("old receipt changed after the late Once")
		}
	})
}

// TestRapidConcurrentOnceRunsSendExactlyOnce hammers one id from many
// goroutines against a send that blocks until released. All callers must share
// the single in-flight outcome and the send closure runs once.
func TestRapidConcurrentOnceRunsSendExactlyOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var d Deliveries
		const n = 12
		started := make(chan struct{})
		var startOnce sync.Once
		release := make(chan struct{})
		var sends atomic.Int32
		// Only retaining outcomes are used here: a confirmed-none outcome
		// deliberately forgets the receipt, so callers arriving after the
		// leader finishes are contractually allowed to send again. Retained
		// outcomes (success / ambiguous / echo) must coalesce every caller.
		outcome := rapid.SampledFrom([]int{0, 2, 3, 4}).Draw(t, "outcome")
		send := func() error {
			sends.Add(1)
			startOnce.Do(func() { close(started) })
			<-release
			return rapidDeliveryErr(outcome)
		}

		var wg sync.WaitGroup
		errs := make([]error, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				errs[i] = d.Once("shared", send)
			}(i)
		}
		<-started
		close(release)
		wg.Wait()

		if got := sends.Load(); got != 1 {
			t.Fatalf("concurrent Once ran send %d times want 1", got)
		}
		for i, err := range errs {
			if err != errs[0] {
				t.Fatalf("caller %d got %v, first got %v", i, err, errs[0])
			}
		}
	})
}

// doneIsClosed reports whether the receipt's completion channel is closed.
func (r *Receipt) doneIsClosed() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}
