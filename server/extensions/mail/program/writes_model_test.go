package program

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

const writesCacheCap = 256

func waitChannel(t testing.TB, ctx context.Context, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s: %v", label, ctx.Err())
	}
}

func waitGroupWithContext(t testing.TB, ctx context.Context, wg *sync.WaitGroup, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s: %v", label, ctx.Err())
	}
}

func wrapInFlightEntry[T any](t testing.TB, w *writes[T], reqID string, expectedFollowers int) (<-chan struct{}, func()) {
	t.Helper()
	if expectedFollowers <= 0 {
		t.Fatalf("expectedFollowers must be positive, got %d", expectedFollowers)
	}
	arrived := make(chan struct{}, expectedFollowers)
	w.mu.Lock()
	entry := w.requests[reqID]
	if entry == nil {
		w.mu.Unlock()
		t.Fatalf("missing in-flight entry for %q", reqID)
	}
	origRun := entry.run
	entry.run = func() (T, error) {
		arrived <- struct{}{}
		return origRun()
	}
	w.mu.Unlock()

	var restoreOnce sync.Once
	restore := func() {
		restoreOnce.Do(func() {
			w.mu.Lock()
			entry.run = origRun
			w.mu.Unlock()
		})
	}
	return arrived, restore
}

type fatalTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func assertWritesConflictError(t fatalTB, err error, label string) {
	t.Helper()
	if !errors.Is(err, ErrActionConflict) {
		t.Fatalf("%s: err = %#v, want ErrActionConflict", label, err)
	}
	var conflict *ActionConflictError
	if !errors.As(err, &conflict) || conflict.Code() != "conflict" {
		t.Fatalf("%s: err = %#v, want *ActionConflictError with code conflict", label, err)
	}
}

func formatSendArgsVariant(variant int, account, recipient, subject, text string) json.RawMessage {
	switch variant % 4 {
	case 0:
		return json.RawMessage(fmt.Sprintf(
			`{"account_id":%q,"to":[{"email":%q}],"subject":%q,"text":%q}`,
			account, recipient, subject, text))
	case 1:
		return json.RawMessage(fmt.Sprintf(
			"{\n  \"text\" : %q ,\n  \"subject\" : %q ,\n  \"to\" : [ { \"email\" : %q } ] ,\n  \"account_id\" : %q\n}",
			text, subject, recipient, account))
	case 2:
		return json.RawMessage(fmt.Sprintf(
			"\t{\"to\":[{\"email\":%q}],\"account_id\":%q,\"text\":%q,\"subject\":%q}\r\n",
			recipient, account, text, subject))
	default:
		// Use JSON \uXXXX escape in a key to verify canonical equivalence.
		return json.RawMessage(fmt.Sprintf(
			`{"\u0061ccount_id":%q,"subject":%q,"text":%q,"to":[{"\u0065mail":%q}]}`,
			account, subject, text, recipient))
	}
}

func formatMoveArgsVariant(variant int, account, mailbox string, uids []uint32, validity uint32, dest string) json.RawMessage {
	var uidParts []string
	for _, u := range uids {
		uidParts = append(uidParts, fmt.Sprintf("%d", u))
	}
	uidList := "[" + strings.Join(uidParts, ",") + "]"
	switch variant % 3 {
	case 0:
		return json.RawMessage(fmt.Sprintf(
			`{"account_id":%q,"mailbox":%q,"uids":%s,"uid_validity":%d,"to":%q}`,
			account, mailbox, uidList, validity, dest))
	case 1:
		return json.RawMessage(fmt.Sprintf(
			"{ \"to\" : %q , \"uid_validity\" : %d , \"uids\" : %s , \"mailbox\" : %q , \"account_id\" : %q }",
			dest, validity, uidList, mailbox, account))
	default:
		return json.RawMessage(fmt.Sprintf(
			`{"\u006d`+`ailbox":%q,"uids":%s,"to":%q,"account_id":%q,"uid_validity":%d}`,
			mailbox, uidList, dest, account, validity))
	}
}

func mustActionFingerprint(t fatalTB, p mailwire.Apply) string {
	t.Helper()
	fp, err := actionFingerprint(p)
	if err != nil {
		t.Fatalf("actionFingerprint(%+v): %v", p, err)
	}
	return fp
}

// TestWritesCacheDeterministicScenarios verifies all request-ID cache invariants
// unconditionally, independent of -short or -rapid.checks flags.
func TestWritesCacheDeterministicScenarios(t *testing.T) {
	t.Run("blank_and_whitespace_request_ids_rejected", func(t *testing.T) {
		var w writes[int]
		var calls atomic.Int32
		for _, badID := range []string{"", " ", "\t\r\n"} {
			v, err := w.do(badID, ToolSend, "fp", func() (int, error) {
				calls.Add(1)
				return 99, nil
			})
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != "unsupported" || v != 0 {
				t.Fatalf("do(%q) = (%d, %#v), want (0, unsupported)", badID, v, err)
			}
		}
		if calls.Load() != 0 || len(w.requests) != 0 || len(w.finished) != 0 {
			t.Fatalf("blank IDs mutated state: calls=%d requests=%d finished=%d", calls.Load(), len(w.requests), len(w.finished))
		}
	})

	t.Run("action_and_canonical_params_binding", func(t *testing.T) {
		var w writes[string]
		var calls atomic.Int32

		base := mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{
				Contribution: id,
				Name:         ToolSend,
				Args:         formatSendArgsVariant(0, "acc_1", "a@example.com", "Hi", "Body"),
				RequestID:    "req-bind-1",
			},
			Language: "en",
		}
		fp0 := mustActionFingerprint(t, base)
		got, err := w.do(base.RequestID, base.Name, fp0, func() (string, error) {
			calls.Add(1)
			return "sent-1", nil
		})
		if err != nil || got != "sent-1" || calls.Load() != 1 {
			t.Fatalf("first do = (%q, %v), calls=%d", got, err, calls.Load())
		}

		// Equivalent reformatted JSON and different Language must produce the same fingerprint and replay.
		for variant := 1; variant < 4; variant++ {
			equiv := base
			equiv.Args = formatSendArgsVariant(variant, "acc_1", "a@example.com", "Hi", "Body")
			equiv.Language = "ja"
			fpEquiv := mustActionFingerprint(t, equiv)
			if fpEquiv != fp0 {
				t.Fatalf("variant %d fingerprint %q != %q", variant, fpEquiv, fp0)
			}
			replay, err := w.do(equiv.RequestID, equiv.Name, fpEquiv, func() (string, error) {
				calls.Add(1)
				return "duplicate-run", nil
			})
			if err != nil || replay != "sent-1" || calls.Load() != 1 {
				t.Fatalf("variant %d replay = (%q, %v), calls=%d", variant, replay, err, calls.Load())
			}
		}

		// Different action, different recipient, flipped FilesApproved, or different Token must conflict.
		conflicts := []struct {
			name  string
			apply mailwire.Apply
		}{
			{
				name: "different_action",
				apply: mailwire.Apply{
					ConnectorDoParams: wire.ConnectorDoParams{
						Contribution: id,
						Name:         ToolMove,
						Args:         formatMoveArgsVariant(0, "acc_1", "INBOX", []uint32{1}, 7, "archive"),
						RequestID:    base.RequestID,
					},
				},
			},
			{
				name: "different_recipient",
				apply: mailwire.Apply{
					ConnectorDoParams: wire.ConnectorDoParams{
						Contribution: id,
						Name:         ToolSend,
						Args:         formatSendArgsVariant(0, "acc_1", "b@example.com", "Hi", "Body"),
						RequestID:    base.RequestID,
					},
				},
			},
			{
				name: "files_approved_flipped",
				apply: mailwire.Apply{
					ConnectorDoParams: base.ConnectorDoParams,
					FilesApproved:     true,
				},
			},
			{
				name: "token_changed",
				apply: mailwire.Apply{
					ConnectorDoParams: base.ConnectorDoParams,
					Token:             "tok-other",
				},
			},
		}
		for _, tc := range conflicts {
			fp := mustActionFingerprint(t, tc.apply)
			_, err := w.do(tc.apply.RequestID, tc.apply.Name, fp, func() (string, error) {
				calls.Add(1)
				return "bad", nil
			})
			assertWritesConflictError(t, err, tc.name)
		}
		if calls.Load() != 1 {
			t.Fatalf("conflict calls invoked run: calls=%d", calls.Load())
		}

		// Length-prefix framing prevents concatenation ambiguity between Name and Token.
		fpA := mustActionFingerprint(t, mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{Name: "ab", Args: json.RawMessage(`{"x":1}`)},
			Token:             "c",
		})
		fpB := mustActionFingerprint(t, mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{Name: "a", Args: json.RawMessage(`{"x":1}`)},
			Token:             "bc",
		})
		if fpA == fpB {
			t.Fatalf("length-prefixed fingerprint collision: %q == %q", fpA, fpB)
		}

		// Array element order in mail_move args must produce distinct fingerprints.
		fpMove1 := mustActionFingerprint(t, mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{
				Name: ToolMove,
				Args: formatMoveArgsVariant(0, "acc_1", "INBOX", []uint32{1, 2}, 9, "archive"),
			},
		})
		fpMove2 := mustActionFingerprint(t, mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{
				Name: ToolMove,
				Args: formatMoveArgsVariant(0, "acc_1", "INBOX", []uint32{2, 1}, 9, "archive"),
			},
		})
		if fpMove1 == fpMove2 {
			t.Fatalf("distinct move UID order collapsed to identical fingerprint: %q", fpMove1)
		}

		// Invalid strict JSON args fail actionFingerprint cleanly.
		for _, badArgs := range []string{``, `null`, `{"a":1,"a":2}`, `{"a":1}{}`} {
			_, err := actionFingerprint(mailwire.Apply{
				ConnectorDoParams: wire.ConnectorDoParams{Name: ToolSend, Args: json.RawMessage(badArgs)},
			})
			if err == nil {
				t.Fatalf("actionFingerprint accepted invalid args %q", badArgs)
			}
		}
	})

	t.Run("error_outcome_replayed_once", func(t *testing.T) {
		var w writes[string]
		var calls atomic.Int32
		wantErr := errors.New("uncertain send outcome")

		for attempt := range 3 {
			val, err := w.do("req-err-1", ToolSend, "fp-err", func() (string, error) {
				calls.Add(1)
				return "partial", wantErr
			})
			if val != "partial" || !errors.Is(err, wantErr) {
				t.Fatalf("attempt %d: got (%q, %v), want (partial, %v)", attempt, val, err, wantErr)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("error-outcome request executed %d times, want 1", calls.Load())
		}
		_, err := w.do("req-err-1", ToolSend, "fp-other", func() (string, error) {
			calls.Add(1)
			return "", nil
		})
		assertWritesConflictError(t, err, "error-outcome conflict")
		if calls.Load() != 1 {
			t.Fatalf("conflict executed run: calls=%d", calls.Load())
		}
	})

	t.Run("exact_capacity_256_eviction_and_compaction", func(t *testing.T) {
		var w writes[int]
		for i := range writesCacheCap {
			id := fmt.Sprintf("req-%d", i)
			v, err := w.do(id, ToolSend, fmt.Sprintf("fp-%d", i), func() (int, error) { return i, nil })
			if err != nil || v != i {
				t.Fatalf("insert %d: (%d, %v)", i, v, err)
			}
		}
		if len(w.finished) != writesCacheCap || len(w.requests) != writesCacheCap {
			t.Fatalf("at capacity: finished=%d requests=%d, want %d", len(w.finished), len(w.requests), writesCacheCap)
		}

		// 257th insert evicts req-0 while preserving req-1..req-256.
		if v, err := w.do("req-256", ToolSend, "fp-256", func() (int, error) { return 256, nil }); err != nil || v != 256 {
			t.Fatalf("insert 256: (%d, %v)", v, err)
		}
		if len(w.finished) != writesCacheCap || len(w.requests) != writesCacheCap {
			t.Fatalf("after 257th: finished=%d requests=%d", len(w.finished), len(w.requests))
		}
		if _, exists := w.requests["req-0"]; exists {
			t.Fatal("req-0 was not evicted on 257th completion")
		}
		if _, exists := w.requests["req-1"]; !exists {
			t.Fatal("req-1 was prematurely evicted")
		}

		// Evicted req-0 can now be reused with a new action and fingerprint.
		if v, err := w.do("req-0", ToolMove, "fp-new-0", func() (int, error) { return 9000, nil }); err != nil || v != 9000 {
			t.Fatalf("reused evicted req-0: (%d, %v)", v, err)
		}
		if _, exists := w.requests["req-1"]; exists {
			t.Fatal("req-1 was not evicted after req-0 reuse")
		}

		// Push far past 512 to exercise slice compaction cap(w.finished) <= 512.
		for i := 257; i < 900; i++ {
			id := fmt.Sprintf("req-%d", i)
			if _, err := w.do(id, ToolSend, fmt.Sprintf("fp-%d", i), func() (int, error) { return i, nil }); err != nil {
				t.Fatalf("insert %d: %v", i, err)
			}
			if cap(w.finished) > 512 {
				t.Fatalf("step %d: finished cap=%d exceeded 512", i, cap(w.finished))
			}
		}
		if len(w.finished) != writesCacheCap || len(w.requests) != writesCacheCap {
			t.Fatalf("after 900: finished=%d requests=%d", len(w.finished), len(w.requests))
		}
	})

	t.Run("inflight_coalesce_conflict_non_eviction_and_panic_cleanup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		var w writes[string]
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(release) })

		var wg sync.WaitGroup
		var leaderVal string
		var leaderErr error
		wg.Go(func() {
			leaderVal, leaderErr = w.do("req-live", ToolSend, "fp-live", func() (string, error) {
				calls.Add(1)
				close(started)
				select {
				case <-release:
					return "live-ok", nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
		})
		waitChannel(t, ctx, started, "in-flight leader start")

		// Conflicting calls while leader is in-flight must return conflict immediately before release.
		var conflictWG sync.WaitGroup
		var conflictActionErr, conflictParamsErr error
		conflictWG.Go(func() {
			_, conflictActionErr = w.do("req-live", ToolMove, "fp-live", func() (string, error) {
				calls.Add(1)
				return "bad", nil
			})
		})
		conflictWG.Go(func() {
			_, conflictParamsErr = w.do("req-live", ToolSend, "fp-other", func() (string, error) {
				calls.Add(1)
				return "bad", nil
			})
		})
		waitGroupWithContext(t, ctx, &conflictWG, "in-flight deterministic conflict callers")
		assertWritesConflictError(t, conflictActionErr, "in-flight action conflict")
		assertWritesConflictError(t, conflictParamsErr, "in-flight params conflict")

		// Complete 270 unrelated writes while req-live is still in-flight: req-live must NOT be evicted.
		for i := range 270 {
			otherID := fmt.Sprintf("other-%d", i)
			if _, err := w.do(otherID, ToolSend, fmt.Sprintf("fp-other-%d", i), func() (string, error) {
				return otherID, nil
			}); err != nil {
				t.Fatalf("unrelated %s failed: %v", otherID, err)
			}
		}

		// Launch matching concurrent followers and wait until every follower enters
		// the in-flight entry.run before releasing the leader.
		const followers = 4
		followerArrived, restoreEntry := wrapInFlightEntry(t, &w, "req-live", followers)
		defer restoreEntry()
		followerVals := make([]string, followers)
		followerErrs := make([]error, followers)
		for i := range followers {
			idx := i
			wg.Go(func() {
				followerVals[idx], followerErrs[idx] = w.do("req-live", ToolSend, "fp-live", func() (string, error) {
					calls.Add(1)
					return "follower-should-not-run", nil
				})
			})
		}
		for i := range followers {
			waitChannel(t, ctx, followerArrived, fmt.Sprintf("in-flight follower %d arrival", i))
		}
		restoreEntry()

		releaseOnce.Do(func() { close(release) })
		waitGroupWithContext(t, ctx, &wg, "in-flight leader and followers")

		if leaderErr != nil || leaderVal != "live-ok" {
			t.Fatalf("leader = (%q, %v), want (live-ok, nil)", leaderVal, leaderErr)
		}
		for i := range followers {
			if followerErrs[i] != nil || followerVals[i] != "live-ok" {
				t.Fatalf("follower %d = (%q, %v), want (live-ok, nil)", i, followerVals[i], followerErrs[i])
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("in-flight coalesced calls = %d, want 1", calls.Load())
		}

		// Panic during execution cleans up w.requests without entering w.finished,
		// allowing immediate retry with either identical or different action/fingerprint.
		finishedBefore := len(w.finished)
		var panicCaught bool
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicCaught = true
				}
			}()
			_, _ = w.do("req-boom", ToolSend, "fp-boom", func() (string, error) {
				panic("simulated write panic")
			})
		}()
		if !panicCaught {
			t.Fatal("expected panic to propagate")
		}
		w.mu.Lock()
		_, leaked := w.requests["req-boom"]
		finishedAfter := len(w.finished)
		w.mu.Unlock()
		if leaked {
			t.Fatal("panicked entry leaked in w.requests")
		}
		if finishedAfter != finishedBefore {
			t.Fatalf("panicked entry changed finished len from %d to %d", finishedBefore, finishedAfter)
		}
		recoveredVal, err := w.do("req-boom", ToolMove, "fp-boom-retry", func() (string, error) {
			return "recovered", nil
		})
		if err != nil || recoveredVal != "recovered" {
			t.Fatalf("retry after panic = (%q, %v), want (recovered, nil)", recoveredVal, err)
		}
	})
}

type writesModelEntry struct {
	action      string
	fingerprint string
	val         int
	errText     string
}

type writesModel struct {
	retained map[string]writesModelEntry
	finished []string
	nextVal  int
}

func newWritesModel() *writesModel {
	return &writesModel{retained: make(map[string]writesModelEntry)}
}

func (m *writesModel) recordFinish(id string, e writesModelEntry) {
	m.retained[id] = e
	m.finished = append(m.finished, id)
	if len(m.finished) > writesCacheCap {
		oldest := m.finished[0]
		m.finished = m.finished[1:]
		delete(m.retained, oldest)
	}
}

func assertWritesMatchesModel(t fatalTB, w *writes[int], m *writesModel, step string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.finished) != len(m.finished) {
		t.Fatalf("%s: finished len=%d, model=%d", step, len(w.finished), len(m.finished))
	}
	if len(w.finished) > writesCacheCap {
		t.Fatalf("%s: finished len=%d exceeds %d", step, len(w.finished), writesCacheCap)
	}
	if cap(w.finished) > 512 {
		t.Fatalf("%s: finished cap=%d exceeds 512", step, cap(w.finished))
	}
	if len(w.requests) != len(m.retained) {
		t.Fatalf("%s: requests len=%d, model=%d", step, len(w.requests), len(m.retained))
	}
	for i, wantID := range m.finished {
		if w.finished[i].id != wantID {
			t.Fatalf("%s: finished[%d].id = %q, want %q", step, i, w.finished[i].id, wantID)
		}
		entry, ok := w.requests[wantID]
		if !ok {
			t.Fatalf("%s: model retained id %q missing from w.requests", step, wantID)
		}
		want := m.retained[wantID]
		if entry.action != want.action || entry.fingerprint != want.fingerprint {
			t.Fatalf("%s: entry %q = (%q,%q), model=(%q,%q)", step, wantID, entry.action, entry.fingerprint, want.action, want.fingerprint)
		}
	}
}

// TestWritesCacheRapidModel drives writes[int] and actionFingerprint against an
// exact FIFO reference model across request sequences, canonical JSON variants,
// error replays, panics, and full-capacity eviction bursts.
func TestWritesCacheRapidModel(t *testing.T) {
	idPool := []string{
		"", "   ", "req-0", "req-1", "req-2", "req-3", "req-4", "req-5",
		"req-6", "req-7", "req-8", "req-9", "req-10", "req-11",
	}
	accounts := []string{"acc_a", "acc_b"}
	recipients := []string{"alice@example.com", "bob@example.com", "carol@example.com"}
	subjects := []string{"Update", "Plan", "Notice"}
	dests := []string{"archive", "trash", "junk", "inbox"}
	langs := []string{"", "en", "zh-Hans", "ja"}

	rapid.Check(t, func(rt *rapid.T) {
		var w writes[int]
		model := newWritesModel()
		burstSeq := 0
		steps := rapid.IntRange(12, 60).Draw(rt, "steps")

		for step := range steps {
			op := rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("op_%d", step))
			switch {
			case op == 0:
				// Panic on a guaranteed unretained ID must clean up without mutating the model.
				panicID := fmt.Sprintf("panic-%d-%d", step, rapid.IntRange(0, 1000).Draw(rt, fmt.Sprintf("pid_%d", step)))
				if _, retained := model.retained[panicID]; retained {
					continue
				}
				var caught bool
				func() {
					defer func() {
						if recover() != nil {
							caught = true
						}
					}()
					_, _ = w.do(panicID, ToolSend, "fp-panic", func() (int, error) {
						panic("model panic")
					})
				}()
				if !caught {
					rt.Fatalf("step %d: panic did not propagate for %q", step, panicID)
				}
				assertWritesMatchesModel(rt, &w, model, fmt.Sprintf("step %d panic", step))

			case op == 1 && burstSeq == 0:
				// Trigger one bounded capacity overflow burst (260 fresh IDs) to exercise
				// FIFO eviction and slice compaction inside the state machine.
				burstCount := writesCacheCap + rapid.IntRange(1, 16).Draw(rt, fmt.Sprintf("burst_%d", step))
				for i := range burstCount {
					burstSeq++
					reqID := fmt.Sprintf("burst-%d", burstSeq)
					apply := mailwire.Apply{
						ConnectorDoParams: wire.ConnectorDoParams{
							Contribution: id,
							Name:         ToolSend,
							Args:         formatSendArgsVariant(i, "acc_a", "alice@example.com", fmt.Sprintf("S%d", burstSeq), "body"),
							RequestID:    reqID,
						},
					}
					fp := mustActionFingerprint(rt, apply)
					model.nextVal++
					wantVal := model.nextVal
					var runs int
					got, err := w.do(reqID, apply.Name, fp, func() (int, error) {
						runs++
						return wantVal, nil
					})
					if err != nil || got != wantVal || runs != 1 {
						rt.Fatalf("burst %s: got=(%d,%v) runs=%d want=(%d,nil,1)", reqID, got, err, runs, wantVal)
					}
					model.recordFinish(reqID, writesModelEntry{action: apply.Name, fingerprint: fp, val: wantVal})
				}
				assertWritesMatchesModel(rt, &w, model, fmt.Sprintf("step %d burst", step))

			default:
				reqID := rapid.SampledFrom(idPool).Draw(rt, fmt.Sprintf("id_%d", step))
				var action, fp string

				// Half the time when reqID is retained, deliberately construct a semantically equivalent
				// reformatted request (different whitespace/key order/language) to exercise exact replay.
				existing, isRetained := model.retained[reqID]
				if isRetained && rapid.Bool().Draw(rt, fmt.Sprintf("exact_replay_%d", step)) {
					action = existing.action
					fp = existing.fingerprint
				} else {
					action = rapid.SampledFrom([]string{ToolSend, ToolMove}).Draw(rt, fmt.Sprintf("act_%d", step))
					acc := rapid.SampledFrom(accounts).Draw(rt, fmt.Sprintf("acc_%d", step))
					variant := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("var_%d", step))
					var args json.RawMessage
					if action == ToolSend {
						rcpt := rapid.SampledFrom(recipients).Draw(rt, fmt.Sprintf("rcpt_%d", step))
						subj := rapid.SampledFrom(subjects).Draw(rt, fmt.Sprintf("subj_%d", step))
						args = formatSendArgsVariant(variant, acc, rcpt, subj, "body")
					} else {
						uid1 := uint32(rapid.IntRange(1, 5).Draw(rt, fmt.Sprintf("u1_%d", step)))
						uid2 := uint32(rapid.IntRange(1, 5).Draw(rt, fmt.Sprintf("u2_%d", step)))
						val := uint32(rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("uv_%d", step)))
						dest := rapid.SampledFrom(dests).Draw(rt, fmt.Sprintf("dest_%d", step))
						args = formatMoveArgsVariant(variant, acc, "INBOX", []uint32{uid1, uid2}, val, dest)
					}
					apply := mailwire.Apply{
						ConnectorDoParams: wire.ConnectorDoParams{
							Contribution: id,
							Name:         action,
							Args:         args,
							RequestID:    reqID,
						},
						Token:         rapid.SampledFrom([]string{"", "tok-1", "tok-2"}).Draw(rt, fmt.Sprintf("tok_%d", step)),
						FilesApproved: rapid.Bool().Draw(rt, fmt.Sprintf("files_%d", step)),
						Language:      rapid.SampledFrom(langs).Draw(rt, fmt.Sprintf("lang_%d", step)),
					}
					fp = mustActionFingerprint(rt, apply)
				}

				failRun := rapid.Bool().Draw(rt, fmt.Sprintf("fail_%d", step))
				var runs int
				nextVal := model.nextVal + 1
				wantErrText := ""
				if failRun {
					wantErrText = fmt.Sprintf("err-%d", nextVal)
				}

				got, err := w.do(reqID, action, fp, func() (int, error) {
					runs++
					if failRun {
						return nextVal, errors.New(wantErrText)
					}
					return nextVal, nil
				})

				switch {
				case strings.TrimSpace(reqID) == "":
					var extErr *ext.Error
					if !errors.As(err, &extErr) || extErr.Code != "unsupported" || runs != 0 {
						rt.Fatalf("step %d blank ID: got=(%d,%#v) runs=%d", step, got, err, runs)
					}
				case isRetained && (existing.action != action || existing.fingerprint != fp):
					assertWritesConflictError(rt, err, fmt.Sprintf("step %d conflict %q", step, reqID))
					if runs != 0 {
						rt.Fatalf("step %d conflict executed run %d times", step, runs)
					}
				case isRetained:
					if runs != 0 {
						rt.Fatalf("step %d replay executed run %d times for %q", step, runs, reqID)
					}
					if got != existing.val {
						rt.Fatalf("step %d replay val=%d, want %d", step, got, existing.val)
					}
					gotErrText := ""
					if err != nil {
						gotErrText = err.Error()
					}
					if gotErrText != existing.errText {
						rt.Fatalf("step %d replay err=%q, want %q", step, gotErrText, existing.errText)
					}
				default:
					if runs != 1 {
						rt.Fatalf("step %d new execution ran %d times for %q", step, runs, reqID)
					}
					if got != nextVal {
						rt.Fatalf("step %d new val=%d, want %d", step, got, nextVal)
					}
					gotErrText := ""
					if err != nil {
						gotErrText = err.Error()
					}
					if gotErrText != wantErrText {
						rt.Fatalf("step %d new err=%q, want %q", step, gotErrText, wantErrText)
					}
					model.nextVal = nextVal
					model.recordFinish(reqID, writesModelEntry{
						action:      action,
						fingerprint: fp,
						val:         nextVal,
						errText:     wantErrText,
					})
				}
				assertWritesMatchesModel(rt, &w, model, fmt.Sprintf("step %d", step))
			}
		}
	})
}

// TestWritesCacheConcurrentInterleavingProperties exercises bounded seeded concurrent
// interleavings across in-flight coalescing, immediate mismatch conflict, panic recovery,
// and overlapping eviction waves with context-bounded synchronization throughout.
func TestWritesCacheConcurrentInterleavingProperties(t *testing.T) {
	seeds := []uint64{
		0x101, 0x202, 0x303, 0x404,
		0x505, 0x606, 0x707, 0x808,
		0x909, 0xa0a, 0xb0b, 0xc0c,
	}

	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%x", seed), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
			var w writes[int]

			// Phase 1: In-flight leader + matching followers (reformatted equivalent args) +
			// immediate conflicting callers + unrelated completions while leader is blocked.
			leaderID := fmt.Sprintf("lead-%x", seed)
			baseApply := mailwire.Apply{
				ConnectorDoParams: wire.ConnectorDoParams{
					Contribution: id,
					Name:         ToolSend,
					Args:         formatSendArgsVariant(0, "acc_1", "alice@example.com", "Seed", "Body"),
					RequestID:    leaderID,
				},
			}
			leaderFP := mustActionFingerprint(t, baseApply)
			returnErr := rng.IntN(2) == 1
			wantVal := int(seed&0xfff) + 1
			wantErrText := ""
			if returnErr {
				wantErrText = fmt.Sprintf("uncertain-%x", seed)
			}

			var leaderExecs atomic.Int32
			started := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })

			var wg sync.WaitGroup
			var leaderGot int
			var leaderErr error
			wg.Go(func() {
				leaderGot, leaderErr = w.do(leaderID, ToolSend, leaderFP, func() (int, error) {
					leaderExecs.Add(1)
					close(started)
					select {
					case <-release:
						if returnErr {
							return wantVal, errors.New(wantErrText)
						}
						return wantVal, nil
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				})
			})
			waitChannel(t, ctx, started, "leader start")

			// Spawn concurrent conflicting callers while leader is in-flight; all must
			// return ActionConflictError before release is closed.
			conflictCount := 2 + rng.IntN(4)
			var conflictWG sync.WaitGroup
			conflictErrs := make([]error, conflictCount)
			for i := range conflictCount {
				idx := i
				var cApply mailwire.Apply
				switch idx % 3 {
				case 0:
					cApply = mailwire.Apply{
						ConnectorDoParams: wire.ConnectorDoParams{
							Contribution: id,
							Name:         ToolMove,
							Args:         formatMoveArgsVariant(idx, "acc_1", "INBOX", []uint32{1}, 1, "archive"),
							RequestID:    leaderID,
						},
					}
				case 1:
					cApply = mailwire.Apply{
						ConnectorDoParams: wire.ConnectorDoParams{
							Contribution: id,
							Name:         ToolSend,
							Args:         formatSendArgsVariant(idx, "acc_1", "bob@example.com", "Seed", "Body"),
							RequestID:    leaderID,
						},
					}
				default:
					cApply = baseApply
					cApply.FilesApproved = true
				}
				cFP := mustActionFingerprint(t, cApply)
				conflictWG.Go(func() {
					_, conflictErrs[idx] = w.do(leaderID, cApply.Name, cFP, func() (int, error) {
						leaderExecs.Add(1)
						return -1, nil
					})
				})
			}
			waitGroupWithContext(t, ctx, &conflictWG, "in-flight conflict callers")
			for i, cerr := range conflictErrs {
				assertWritesConflictError(t, cerr, fmt.Sprintf("conflict worker %d", i))
			}

			// Spawn matching followers with canonical-equivalent JSON variants and wait
			// until every follower enters the in-flight entry.run before releasing leader.
			followerCount := 3 + rng.IntN(4)
			followerArrived, restoreEntry := wrapInFlightEntry(t, &w, leaderID, followerCount)
			defer restoreEntry()
			followerVals := make([]int, followerCount)
			followerErrs := make([]error, followerCount)
			for i := range followerCount {
				idx := i
				fApply := baseApply
				fApply.Args = formatSendArgsVariant(idx+1, "acc_1", "alice@example.com", "Seed", "Body")
				fApply.Language = "zh-Hans"
				fFP := mustActionFingerprint(t, fApply)
				if fFP != leaderFP {
					t.Fatalf("equivalent follower %d fp mismatch", idx)
				}
				wg.Go(func() {
					followerVals[idx], followerErrs[idx] = w.do(leaderID, ToolSend, fFP, func() (int, error) {
						leaderExecs.Add(1)
						return -2, nil
					})
				})
			}

			// Complete a burst of unrelated requests before releasing leader.
			unrelatedCount := 40 + rng.IntN(40)
			if seed == seeds[0] {
				unrelatedCount = writesCacheCap + 10
			}
			for i := range unrelatedCount {
				uid := fmt.Sprintf("u-%x-%d", seed, i)
				if _, err := w.do(uid, ToolSend, fmt.Sprintf("fp-u-%d", i), func() (int, error) { return i, nil }); err != nil {
					t.Fatalf("unrelated %s err: %v", uid, err)
				}
			}

			for i := range followerCount {
				waitChannel(t, ctx, followerArrived, fmt.Sprintf("in-flight follower %d arrival", i))
			}
			restoreEntry()

			releaseOnce.Do(func() { close(release) })
			waitGroupWithContext(t, ctx, &wg, "leader and followers")

			if leaderExecs.Load() != 1 {
				t.Fatalf("leader executed %d times, want 1", leaderExecs.Load())
			}
			checkOutcome := func(label string, v int, err error) {
				if v != wantVal {
					t.Fatalf("%s val=%d, want %d", label, v, wantVal)
				}
				if returnErr {
					if err == nil || err.Error() != wantErrText {
						t.Fatalf("%s err=%v, want %q", label, err, wantErrText)
					}
				} else if err != nil {
					t.Fatalf("%s unexpected err=%v", label, err)
				}
			}
			checkOutcome("leader", leaderGot, leaderErr)
			for i := range followerCount {
				checkOutcome(fmt.Sprintf("follower %d", i), followerVals[i], followerErrs[i])
			}

			// Post-completion replay still returns the exact same outcome with zero extra executions.
			postVal, postErr := w.do(leaderID, ToolSend, leaderFP, func() (int, error) {
				leaderExecs.Add(1)
				return -3, nil
			})
			checkOutcome("post-replay", postVal, postErr)
			if leaderExecs.Load() != 1 {
				t.Fatalf("post-replay executed run: execs=%d", leaderExecs.Load())
			}

			// Phase 2: In-flight panic cleanup with concurrent matching follower, conflict, and recovery wave.
			panicID := fmt.Sprintf("panic-%x", seed)
			panicStarted := make(chan struct{})
			panicRelease := make(chan struct{})
			var panicRelOnce sync.Once
			defer panicRelOnce.Do(func() { close(panicRelease) })

			var panicWG sync.WaitGroup
			var leaderPanicked atomic.Bool
			var followerPanicked atomic.Bool
			var followerRecovered atomic.Bool
			panicWG.Go(func() {
				defer func() {
					if recover() != nil {
						leaderPanicked.Store(true)
					}
				}()
				_, _ = w.do(panicID, ToolSend, "fp-p1", func() (int, error) {
					close(panicStarted)
					select {
					case <-panicRelease:
						panic("concurrent write panic")
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				})
			})
			waitChannel(t, ctx, panicStarted, "panic leader start")

			// Conflict while panic leader is in-flight returns conflict immediately.
			var panicConflictWG sync.WaitGroup
			var pConflictErr error
			panicConflictWG.Go(func() {
				_, pConflictErr = w.do(panicID, ToolMove, "fp-p2", func() (int, error) { return -9, nil })
			})
			waitGroupWithContext(t, ctx, &panicConflictWG, "in-flight panic conflict caller")
			assertWritesConflictError(t, pConflictErr, "in-flight panic conflict")

			// Launch a matching concurrent follower while leader is in-flight.
			// Depending on scheduling, the follower either coalesces into the panicking
			// OnceValues call (and propagates panic without deadlocking) or arrives
			// after panic cleanup and succeeds cleanly.
			panicWG.Go(func() {
				defer func() {
					if recover() != nil {
						followerPanicked.Store(true)
					}
				}()
				v, err := w.do(panicID, ToolSend, "fp-p1", func() (int, error) {
					return 555, nil
				})
				if err == nil && v == 555 {
					followerRecovered.Store(true)
				}
			})

			// Release panic and wait for leader and follower.
			panicRelOnce.Do(func() { close(panicRelease) })
			waitGroupWithContext(t, ctx, &panicWG, "panic leader and follower")
			if !leaderPanicked.Load() {
				t.Fatal("panic leader did not panic")
			}
			if !followerPanicked.Load() && !followerRecovered.Load() {
				t.Fatal("panic follower neither propagated panic nor cleanly recovered")
			}

			// Concurrent retry wave after panic must never see poisoned state and must execute at most once.
			if !followerRecovered.Load() {
				var retryExecs atomic.Int32
				const retryWorkers = 4
				retryVals := make([]int, retryWorkers)
				retryErrs := make([]error, retryWorkers)
				var retryWG sync.WaitGroup
				for i := range retryWorkers {
					idx := i
					retryWG.Go(func() {
						retryVals[idx], retryErrs[idx] = w.do(panicID, ToolMove, "fp-p-recovered", func() (int, error) {
							retryExecs.Add(1)
							return 777, nil
						})
					})
				}
				waitGroupWithContext(t, ctx, &retryWG, "post-panic retry wave")
				if retryExecs.Load() != 1 {
					t.Fatalf("post-panic retry wave executed %d times, want 1", retryExecs.Load())
				}
				for i := range retryWorkers {
					if retryErrs[i] != nil || retryVals[i] != 777 {
						t.Fatalf("retry worker %d = (%d, %v), want (777, nil)", i, retryVals[i], retryErrs[i])
					}
				}
			}

			// Phase 3: Two bounded concurrent waves (200 + 120 = 320 > 256 IDs).
			// Because each wave adds fewer than 256 IDs, no ID in a wave can be evicted
			// before its wave finishes, so every ID across both waves must execute
			// strictly once while wave 2 evicts the oldest 64 IDs from wave 1.
			var wave writes[int]
			const (
				wave1Count = 200
				wave2Count = 120
				totalIDs   = wave1Count + wave2Count
				dupsPerID  = 3
			)
			type waveOutcome struct {
				action string
				val    int
				err    error
			}
			expectedOutcomes := make(map[string]waveOutcome, totalIDs)
			execCounts := make([]atomic.Int32, totalIDs)
			runWave := func(label string, start, end int) {
				count := end - start
				results := make([][dupsPerID]int, count)
				errs := make([][dupsPerID]error, count)
				conflictVals := make([]int, count)
				conflictErrs := make([]error, count)
				const batchSize = 16
				for batchStart := 0; batchStart < count; batchStart += batchSize {
					batchEnd := min(batchStart+batchSize, count)
					var waveWG sync.WaitGroup
					for offset := batchStart; offset < batchEnd; offset++ {
						idIdx := start + offset
						reqID := fmt.Sprintf("w-%x-%d", seed, idIdx)
						reqApply := mailwire.Apply{
							ConnectorDoParams: wire.ConnectorDoParams{
								Contribution: id,
								Name:         ToolSend,
								Args:         formatSendArgsVariant(0, "acc_1", "alice@example.com", fmt.Sprintf("W%d", idIdx), "body"),
								RequestID:    reqID,
							},
						}
						fp := mustActionFingerprint(t, reqApply)
						for dup := range dupsPerID {
							o, idx, d := offset, idIdx, dup
							dApply := reqApply
							dApply.Args = formatSendArgsVariant(d, "acc_1", "alice@example.com", fmt.Sprintf("W%d", idx), "body")
							dFP := mustActionFingerprint(t, dApply)
							waveWG.Go(func() {
								results[o][d], errs[o][d] = wave.do(reqID, ToolSend, dFP, func() (int, error) {
									execCounts[idx].Add(1)
									return idx * 10, nil
								})
							})
						}
						o, idx := offset, idIdx
						waveWG.Go(func() {
							conflictVals[o], conflictErrs[o] = wave.do(reqID, ToolMove, fp, func() (int, error) {
								return -(idx + 1), nil
							})
						})
					}
					waitGroupWithContext(t, ctx, &waveWG, fmt.Sprintf("%s batch %d", label, batchStart))
				}
				for offset := range count {
					idIdx := start + offset
					reqID := fmt.Sprintf("w-%x-%d", seed, idIdx)
					// Either matching calls won first (execCounts==1, conflict got ActionConflictError),
					// or the ToolMove goroutine won first (execCounts==0, matching calls got ActionConflictError).
					if conflictErrs[offset] == nil {
						if c := execCounts[idIdx].Load(); c != 0 {
							t.Fatalf("%s id %d: ToolMove won yet ToolSend ran %d times", label, idIdx, c)
						}
						wantMoveVal := -(idIdx + 1)
						if conflictVals[offset] != wantMoveVal {
							t.Fatalf("%s id %d ToolMove val = %d, want %d", label, idIdx, conflictVals[offset], wantMoveVal)
						}
						for d := range dupsPerID {
							assertWritesConflictError(t, errs[offset][d], fmt.Sprintf("%s id %d dup %d", label, idIdx, d))
						}
						expectedOutcomes[reqID] = waveOutcome{action: ToolMove, val: wantMoveVal, err: nil}
					} else {
						assertWritesConflictError(t, conflictErrs[offset], fmt.Sprintf("%s id %d conflict", label, idIdx))
						if c := execCounts[idIdx].Load(); c != 1 {
							t.Fatalf("%s id %d executed %d times, want 1", label, idIdx, c)
						}
						wantSendVal := idIdx * 10
						for d := range dupsPerID {
							if errs[offset][d] != nil || results[offset][d] != wantSendVal {
								t.Fatalf("%s id %d dup %d = (%d, %v), want (%d, nil)", label, idIdx, d, results[offset][d], errs[offset][d], wantSendVal)
							}
						}
						expectedOutcomes[reqID] = waveOutcome{action: ToolSend, val: wantSendVal, err: nil}
					}
				}
			}

			runWave("wave1", 0, wave1Count)
			runWave("wave2", wave1Count, totalIDs)

			wave.mu.Lock()
			finLen := len(wave.finished)
			finCap := cap(wave.finished)
			reqLen := len(wave.requests)
			retainedSnapshot := append([]finishedWrite[int](nil), wave.finished...)
			wave.mu.Unlock()

			if finLen != writesCacheCap || reqLen != writesCacheCap {
				t.Fatalf("after eviction wave: finished=%d requests=%d, want %d", finLen, reqLen, writesCacheCap)
			}
			if finCap > 512 {
				t.Fatalf("after eviction wave: cap(finished)=%d > 512", finCap)
			}
			// Every retained entry replays its exact cached value with zero additional executions
			// and rejects conflicts.
			for _, fw := range retainedSnapshot {
				want, ok := expectedOutcomes[fw.id]
				if !ok {
					t.Fatalf("retained %q missing from wave expected outcomes", fw.id)
				}
				if fw.entry.action != want.action {
					t.Fatalf("retained %q action = %q, want %q", fw.id, fw.entry.action, want.action)
				}
				var extraRuns atomic.Int32
				got, err := wave.do(fw.id, fw.entry.action, fw.entry.fingerprint, func() (int, error) {
					extraRuns.Add(1)
					return -999999, errors.New("unexpected replay execution")
				})
				if err != want.err || got != want.val || extraRuns.Load() != 0 {
					t.Fatalf("retained %q replay = (%d, %v), extraRuns=%d, want (%d, %v, 0)", fw.id, got, err, extraRuns.Load(), want.val, want.err)
				}
				otherAction := ToolMove
				if fw.entry.action == ToolMove {
					otherAction = ToolSend
				}
				_, conflictErr := wave.do(fw.id, otherAction, fw.entry.fingerprint, func() (int, error) {
					extraRuns.Add(1)
					return -999999, errors.New("unexpected conflict execution")
				})
				assertWritesConflictError(t, conflictErr, "retained conflict "+fw.id)
				if extraRuns.Load() != 0 {
					t.Fatalf("retained %q conflict ran callback", fw.id)
				}
			}
		})
	}
}
