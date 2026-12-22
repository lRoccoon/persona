package sessionexec

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
	"pgregory.net/rapid"
)

// controllableExitBase is a sessionhost.Host whose inventory and List error
// are randomized per property case. It counts List calls so the second
// ExitHost.List must be a direct passthrough without another detach round.
type controllableExitBase struct {
	mu        sync.Mutex
	inventory map[sessionhost.ConvID]sessionhost.Hosted
	listErr   error
	listCalls atomic.Int32
}

func (b *controllableExitBase) Kind() sessionhost.Kind { return sessionhost.KindStdio }
func (b *controllableExitBase) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, nil
}
func (b *controllableExitBase) List(context.Context) ([]sessionhost.Hosted, error) {
	b.listCalls.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.listErr != nil {
		return nil, b.listErr
	}
	out := make([]sessionhost.Hosted, 0, len(b.inventory))
	for _, e := range b.inventory {
		out = append(out, e)
	}
	return out, nil
}
func (b *controllableExitBase) Attach(context.Context, sessionhost.Ref, sessionhost.Cursor) (sessionhost.Stream, error) {
	return nil, nil
}
func (b *controllableExitBase) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}
func (b *controllableExitBase) Probe(context.Context, sessionhost.Ref) (sessionhost.Health, error) {
	return sessionhost.Health{}, nil
}
func (b *controllableExitBase) Release(context.Context, sessionhost.Ref, string) error {
	return nil
}

type rapidRunnerSpec struct {
	conv        sessionhost.ConvID
	session     string
	detachOK    bool
	cursor      uint64
	encodeFail  bool
	inInventory bool
}

// TestRapidExitHostDetachSetMatchesSuccessfulDetach is the central ExitHost
// property: after one List, the detached map contains exactly the runners
// whose detach() reported ok, regardless of inventory presence or encode
// failure; every detach runs exactly once; and a second List is a base
// passthrough that never detaches again.
func TestRapidExitHostDetachSetMatchesSuccessfulDetach(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 6).Draw(t, "runnerCount")
		specs := make([]rapidRunnerSpec, 0, n)
		base := &controllableExitBase{inventory: map[sessionhost.ConvID]sessionhost.Hosted{}}

		for i := 0; i < n; i++ {
			// Unique conversation per tracked runner so the ConvID-keyed
			// detached/cursor maps correspond one-to-one with runners.
			conv := sessionhost.ConvID("c" + string(rune('1'+i)))
			spec := rapidRunnerSpec{
				conv:        conv,
				session:     "sess-" + string(rune('a'+i)),
				detachOK:    rapid.Bool().Draw(t, "detachOK"),
				cursor:      rapid.Uint64Range(1, 999).Draw(t, "cursor"),
				encodeFail:  rapid.Bool().Draw(t, "encodeFail"),
				inInventory: rapid.Bool().Draw(t, "inInventory"),
			}
			specs = append(specs, spec)
			if spec.inInventory {
				base.inventory[conv] = sessionhost.Hosted{Conv: conv, Runtime: "test"}
			}
		}
		base.listErr = func() error {
			if rapid.Bool().Draw(t, "listError") {
				return errors.New("inventory unavailable")
			}
			return nil
		}()

		inputs := handover.NewInSeqTracker()
		for _, s := range specs {
			if rapid.Bool().Draw(t, "restoreInSeq") {
				inputs.Restore(s.conv, rapid.Uint64Range(0, 50).Draw(t, "inSeq"))
			}
		}

		var detachCalls atomic.Int32
		var encodeCalls atomic.Int32
		var encodeMu sync.Mutex
		encodedCursors := map[sessionhost.ConvID]uint64{}

		h := NewExitHost(base, inputs, func() CompanionSnapshot {
			return func(map[sessionhost.ConvID]sessionhost.Hosted) ([]sessionhost.Hosted, []string) {
				return nil, nil
			}
		}, func(string, ...any) {})

		for _, s := range specs {
			spec := s
			h.Track(spec.session, spec.conv, "test-runtime",
				func() (uint64, bool) {
					detachCalls.Add(1)
					return spec.cursor, spec.detachOK
				},
				func(seq uint64) ([]byte, error) {
					encodeCalls.Add(1)
					encodeMu.Lock()
					encodedCursors[spec.conv] = seq
					encodeMu.Unlock()
					if spec.encodeFail {
						return nil, errors.New("encode failed")
					}
					return []byte("blob-" + string(spec.conv)), nil
				})
		}

		entries, err := h.List(context.Background())
		if err != nil {
			t.Fatalf("List returned error: %v", err)
		}

		// Every tracked runner's detach was invoked exactly once.
		if got := detachCalls.Load(); got != int32(n) {
			t.Fatalf("detach calls=%d want %d", got, n)
		}
		if got := base.listCalls.Load(); got != 1 {
			t.Fatalf("base List calls=%d want 1 after first List", got)
		}

		// detached map corresponds exactly to successful detach results.
		wantDetached := map[sessionhost.ConvID]string{}
		wantEncoded := map[sessionhost.ConvID]uint64{}
		wantEncodeCalls := 0
		wantEntries := 0
		for _, s := range specs {
			if !s.detachOK {
				if _, ok := h.detached[s.conv]; ok {
					t.Fatalf("failed-detach runner %s recorded in detached", s.conv)
				}
				continue
			}
			if got, ok := h.detached[s.conv]; !ok || got != s.session {
				t.Fatalf("detached[%s]=%q,%v want session %q", s.conv, got, ok, s.session)
			}
			wantDetached[s.conv] = s.session
			if s.inInventory && base.listErr == nil {
				wantEncodeCalls++
				if !s.encodeFail {
					wantEncoded[s.conv] = s.cursor
					wantEntries++
				}
			}
		}
		if len(h.detached) != len(wantDetached) {
			t.Fatalf("detached size=%d want %d", len(h.detached), len(wantDetached))
		}

		// Encoding is attempted for detached runners present in inventory; the
		// cursor passed to encode must be the detach cursor. Failed encodes
		// still count as encode calls but produce no entry/cursor.
		encodeMu.Lock()
		for conv, wantCursor := range wantEncoded {
			if got := encodedCursors[conv]; got != wantCursor {
				t.Fatalf("encode cursor for %s=%d want %d", conv, got, wantCursor)
			}
		}
		if len(encodedCursors) != wantEncodeCalls {
			t.Fatalf("encode calls covered %d runners, want %d", len(encodedCursors), wantEncodeCalls)
		}
		encodeMu.Unlock()

		// Entries are exactly the encoded handover entries (companions nil).
		if len(entries) != wantEntries {
			t.Fatalf("entries=%d want %d (listErr=%v)", len(entries), wantEntries, base.listErr)
		}
		for _, e := range entries {
			if _, ok := wantEncoded[e.Conv]; !ok {
				t.Fatalf("unexpected entry for %s", e.Conv)
			}
			if string(e.AdapterBlob) != "blob-"+string(e.Conv) {
				t.Fatalf("entry %s blob=%q", e.Conv, e.AdapterBlob)
			}
			if e.OutSeq != wantEncoded[e.Conv] {
				t.Fatalf("entry %s OutSeq=%d want %d", e.Conv, e.OutSeq, wantEncoded[e.Conv])
			}
			if e.InSeq != inputs.Written(e.Conv) {
				t.Fatalf("entry %s InSeq=%d tracker=%d", e.Conv, e.InSeq, inputs.Written(e.Conv))
			}
		}

		// A second List is a direct base passthrough: no new detach/encode,
		// and the base is consulted once more.
		second, err := h.List(context.Background())
		if err != nil {
			// The fake base may report a list error; the passthrough must
			// surface exactly that error.
			if !errors.Is(err, base.listErr) {
				t.Fatalf("second List err=%v want base error %v", err, base.listErr)
			}
		}
		if got := detachCalls.Load(); got != int32(n) {
			t.Fatalf("second List re-ran detach: calls=%d want %d", got, n)
		}
		if got := encodeCalls.Load(); got != int32(wantEncodeCalls) {
			t.Fatalf("second List re-ran encode: calls=%d want %d", got, wantEncodeCalls)
		}
		if got := base.listCalls.Load(); got != 2 {
			t.Fatalf("base List calls=%d want 2 (one per ExitHost.List)", got)
		}
		if base.listErr == nil && len(second) != len(base.inventory) {
			t.Fatalf("second passthrough returned %d entries, base inventory %d", len(second), len(base.inventory))
		}
	})
}

// TestRapidExitHostResultPartition tracks the Result ownership partition over
// the same randomized detach/inventory/encode matrix. A written snapshot hands
// over exactly detached-and-cursored runners; everything else is reclaimed.
func TestRapidExitHostResultPartition(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := &controllableExitBase{inventory: map[sessionhost.ConvID]sessionhost.Hosted{}}
		n := rapid.IntRange(1, 5).Draw(t, "runnerCount")
		type spec struct {
			conv        sessionhost.ConvID
			session     string
			detachOK    bool
			encodeFail  bool
			inInventory bool
		}
		specs := make([]spec, 0, n)
		for i := 0; i < n; i++ {
			s := spec{
				conv:        sessionhost.ConvID("x" + string(rune('1'+i))),
				session:     "s-" + string(rune('p'+i)),
				detachOK:    rapid.Bool().Draw(t, "ok"),
				encodeFail:  rapid.Bool().Draw(t, "encFail"),
				inInventory: rapid.Bool().Draw(t, "inv"),
			}
			specs = append(specs, s)
			if s.inInventory {
				base.inventory[s.conv] = sessionhost.Hosted{Conv: s.conv}
			}
		}

		h := NewExitHost(base, handover.NewInSeqTracker(),
			func() CompanionSnapshot {
				return func(map[sessionhost.ConvID]sessionhost.Hosted) ([]sessionhost.Hosted, []string) { return nil, nil }
			},
			func(string, ...any) {})
		for _, s := range specs {
			s := s
			h.Track(s.session, s.conv, "rt",
				func() (uint64, bool) { return 1, s.detachOK },
				func(uint64) ([]byte, error) {
					if s.encodeFail {
						return nil, errors.New("boom")
					}
					return []byte("ok"), nil
				})
		}
		if _, err := h.List(context.Background()); err != nil {
			t.Fatal(err)
		}

		written := rapid.Bool().Draw(t, "written")
		outcomes := map[string]string{}
		reclaim := h.Result(written, outcomes)

		// Every detached runner is either handed_over (written + cursored) or
		// reclaimed by conv id. Failed-detach runners are not in detached and
		// not claimed by Result.
		reclaimSet := map[string]bool{}
		for _, c := range reclaim {
			reclaimSet[c] = true
		}
		for _, s := range specs {
			if !s.detachOK {
				if outcomes[s.session] == "handed_over" {
					t.Fatalf("failed detach %s marked handed_over", s.session)
				}
				continue
			}
			cursored := s.inInventory && !s.encodeFail
			if written && cursored {
				if outcomes[s.session] != "handed_over" {
					t.Fatalf("%s should be handed_over (written+cursored)", s.session)
				}
				if reclaimSet[string(s.conv)] {
					t.Fatalf("handed-over %s also reclaimed", s.conv)
				}
			} else {
				if outcomes[s.session] == "handed_over" {
					t.Fatalf("%s handed_over without cursor (written=%v cursored=%v)", s.session, written, cursored)
				}
				if !reclaimSet[string(s.conv)] {
					t.Fatalf("detached-but-not-cursored %s not reclaimed", s.conv)
				}
			}
		}
	})
}

// TestRapidExitHostInventoryMissingStillRecordsDetach pins the specific
// fail-safe from the brief: a runner whose detach succeeded but which is
// absent from the base inventory is still recorded in detached and therefore
// reclaimed by Result rather than leaked.
func TestRapidExitHostInventoryMissingStillRecordsDetach(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := &controllableExitBase{inventory: map[sessionhost.ConvID]sessionhost.Hosted{}}
		var detachCalls atomic.Int32
		h := NewExitHost(base, handover.NewInSeqTracker(),
			func() CompanionSnapshot {
				return func(map[sessionhost.ConvID]sessionhost.Hosted) ([]sessionhost.Hosted, []string) { return nil, nil }
			},
			func(string, ...any) {})
		conv := sessionhost.ConvID("ghost")
		h.Track("ghost-session", conv, "rt", func() (uint64, bool) {
			detachCalls.Add(1)
			return 7, true
		}, func(uint64) ([]byte, error) {
			t.Fatal("encode must not run for an inventory-missing runner")
			return nil, nil
		})

		entries, err := h.List(context.Background())
		if err != nil || len(entries) != 0 {
			t.Fatalf("entries=%d err=%v want empty", len(entries), err)
		}
		if detachCalls.Load() != 1 {
			t.Fatalf("detach calls=%d want 1", detachCalls.Load())
		}
		if got, ok := h.detached[conv]; !ok || got != "ghost-session" {
			t.Fatalf("detached[%s]=%q,%v want ghost-session", conv, got, ok)
		}
		if _, ok := h.cursors[conv]; ok {
			t.Fatal("inventory-missing runner must not gain a cursor")
		}
		reclaim := h.Result(true, map[string]string{})
		found := false
		for _, c := range reclaim {
			if c == string(conv) {
				found = true
			}
		}
		if !found {
			t.Fatalf("inventory-missing detached runner not reclaimed: %v", reclaim)
		}
	})
}
