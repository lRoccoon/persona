package turnresume

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestAnswerAgainCurrentShortCircuitAndPaths(t *testing.T) {
	t.Run("empty after is a no-op without calling deps", func(t *testing.T) {
		if err := AnswerAgainCurrent(context.Background(), nil, "s1", ""); err != nil {
			t.Fatalf("empty after with nil deps = %v, want nil", err)
		}
		hostile := newConcurrentGateDeps(sessionState{
			cause:         proto.StopUser,
			alive:         false,
			busy:          true,
			transcriptErr: errors.New("boom"),
			refreshErr:    errors.New("boom"),
		})
		if err := AnswerAgainCurrent(context.Background(), hostile, "s1", ""); err != nil {
			t.Fatalf("empty after with hostile deps = %v, want nil", err)
		}
		if hostile.totalCalls() != 0 {
			t.Fatalf("hostile deps called %d times for empty after, want 0", hostile.totalCalls())
		}
	})

	t.Run("nil deps with non-empty after returns operational error", func(t *testing.T) {
		err := AnswerAgainCurrent(context.Background(), nil, "s1", "tail-1")
		if err == nil {
			t.Fatal("expected error for nil deps")
		}
		if _, isRef := asRefusal(err); isRef {
			t.Fatalf("nil deps must not return refusal, got %v", err)
		}
	})

	t.Run("user stop and exit short-circuit before transcript and proc", func(t *testing.T) {
		f, _ := writeTranscriptFile(t,
			makeUserLine("u1", "hi"),
			makeAssistantLine("a1", "u1", "ok"),
		)
		items, _, _ := f.Page(0, 1)
		tailID := items[len(items)-1].ID
		for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit} {
			d := newConcurrentGateDeps(sessionState{cause: cause, alive: true, file: f})
			err := AnswerAgainCurrent(context.Background(), d, "sess-stop", tailID)
			ref, ok := asRefusal(err)
			if !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
				t.Fatalf("cause=%q err=%v, want refusal %q", cause, err, assistantwire.CodeAnswerAgainChanged)
			}
			if d.stopCauseCalls != 1 || d.transcriptCalls != 0 || d.refreshCalls != 0 || d.procStateCalls != 0 {
				t.Fatalf("cause=%q calls=(stop:%d transcript:%d refresh:%d proc:%d), want (1,0,0,0)",
					cause, d.stopCauseCalls, d.transcriptCalls, d.refreshCalls, d.procStateCalls)
			}
		}
	})

	t.Run("non-user stop causes allow matching tail on live idle process", func(t *testing.T) {
		f, _ := writeTranscriptFile(t,
			makeUserLine("u1", "hi"),
			makeAssistantLine("a1", "u1", "ok"),
		)
		items, _, _ := f.Page(0, 1)
		tailID := items[len(items)-1].ID
		causes := []proto.StopCause{
			proto.StopUnknown,
			proto.StopIdle,
			proto.StopTaskCompleted,
			proto.StopRestart,
			proto.StopResumeFailed,
			proto.StopCompactFailed,
			proto.StopUsageLimit,
			proto.StopTransientError,
			proto.StopTimeout,
			proto.StopCause("future_non_user"),
		}
		for _, cause := range causes {
			d := newConcurrentGateDeps(sessionState{cause: cause, alive: true, busy: false, file: f})
			if err := AnswerAgainCurrent(context.Background(), d, "sess-ok", tailID); err != nil {
				t.Fatalf("cause=%q err=%v, want nil", cause, err)
			}
			if d.stopCauseCalls != 1 || d.transcriptCalls != 1 || d.refreshCalls != 1 || d.procStateCalls != 1 {
				t.Fatalf("cause=%q unexpected call counts: stop=%d transcript=%d refresh=%d proc=%d",
					cause, d.stopCauseCalls, d.transcriptCalls, d.refreshCalls, d.procStateCalls)
			}
			for _, method := range []string{"StopCause", "Transcript", "Refresh", "ProcState"} {
				if ids := d.seenIDs[method]; len(ids) != 1 || ids[0] != "sess-ok" {
					t.Fatalf("method %s saw ids=%v, want [sess-ok]", method, ids)
				}
			}
		}
	})

	t.Run("transcript error and nil file refuse without calling refresh or proc", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			st   sessionState
		}{
			{"transcript error", sessionState{alive: true, transcriptErr: errors.New("missing")}},
			{"nil transcript file", sessionState{alive: true, file: nil}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := newConcurrentGateDeps(tc.st)
				err := AnswerAgainCurrent(context.Background(), d, "s1", "tail-1")
				ref, ok := asRefusal(err)
				if !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
					t.Fatalf("err=%v, want refusal %q", err, assistantwire.CodeAnswerAgainChanged)
				}
				if d.refreshCalls != 0 || d.procStateCalls != 0 {
					t.Fatalf("calls=(refresh:%d proc:%d), want (0,0)", d.refreshCalls, d.procStateCalls)
				}
			})
		}
	})

	t.Run("refresh error propagates raw error without calling proc", func(t *testing.T) {
		f, _ := writeTranscriptFile(t, makeUserLine("u1", "hi"))
		sentinel := errors.New("disk read failed")
		d := newConcurrentGateDeps(sessionState{alive: true, file: f, refreshErr: sentinel})
		err := AnswerAgainCurrent(context.Background(), d, "s1", "u1")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err=%v, want sentinel %v", err, sentinel)
		}
		if d.procStateCalls != 0 || d.refusalCalls != 0 {
			t.Fatalf("calls=(proc:%d refusal:%d), want (0,0)", d.procStateCalls, d.refusalCalls)
		}
	})

	t.Run("empty transcript and multi-block tail matching", func(t *testing.T) {
		emptyFile, _ := writeTranscriptFile(t)
		dEmpty := newConcurrentGateDeps(sessionState{alive: true, file: emptyFile})
		err := AnswerAgainCurrent(context.Background(), dEmpty, "s1", "any")
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("empty transcript err=%v, want refusal", err)
		}
		if dEmpty.procStateCalls != 0 {
			t.Fatalf("procStateCalls=%d on empty transcript, want 0", dEmpty.procStateCalls)
		}

		// Multi-block assistant line produces thinking + text items sharing one Seq.
		multiFile, _ := writeTranscriptFile(t,
			makeUserLine("u1", "explain"),
			makeAssistantMultiBlockLine("a1", "u1", "drafting", "final text"),
		)
		items, _, _ := multiFile.Page(0, 1)
		if len(items) < 2 {
			t.Fatalf("expected >=2 items on multi-block last line, got %d", len(items))
		}
		firstBlockID := items[0].ID
		lastBlockID := items[len(items)-1].ID
		if firstBlockID == lastBlockID {
			t.Fatalf("multi-block line produced identical IDs %q", firstBlockID)
		}

		// Matching an earlier item on the same last line must refuse.
		dEarly := newConcurrentGateDeps(sessionState{alive: true, file: multiFile})
		err = AnswerAgainCurrent(context.Background(), dEarly, "s1", firstBlockID)
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("earlier block on same line err=%v, want refusal", err)
		}
		if dEarly.procStateCalls != 0 {
			t.Fatalf("procStateCalls=%d on non-tail block, want 0", dEarly.procStateCalls)
		}

		// Matching the final item ID succeeds.
		dTail := newConcurrentGateDeps(sessionState{alive: true, file: multiFile})
		if err := AnswerAgainCurrent(context.Background(), dTail, "s1", lastBlockID); err != nil {
			t.Fatalf("final block err=%v, want nil", err)
		}
	})

	t.Run("refresh updates file before tail check", func(t *testing.T) {
		// Case A: transcript initially unrefreshed; Refresh loads the matching tail.
		pA := filepath.Join(t.TempDir(), "a.jsonl")
		fA := writeTranscriptPath(t, pA, []string{
			makeUserLine("u1", "hello"),
			makeAssistantLine("a1", "u1", "world"),
		}, false)
		// Read the expected tail ID from an independent handle.
		probe := transcript.NewFile(pA)
		if _, err := probe.Refresh(); err != nil {
			t.Fatal(err)
		}
		probeItems, _, _ := probe.Page(0, 1)
		tailA := probeItems[len(probeItems)-1].ID

		dA := newConcurrentGateDeps(sessionState{
			alive: true,
			file:  fA,
			refreshHook: func(_ string, f *transcript.File) error {
				_, err := f.Refresh()
				return err
			},
		})
		if err := AnswerAgainCurrent(context.Background(), dA, "sA", tailA); err != nil {
			t.Fatalf("unrefreshed file failed after Refresh: %v", err)
		}

		// Case B: disk file advances before Refresh; stale after must refuse.
		fB, pB := writeTranscriptFile(t,
			makeUserLine("u1", "first"),
			makeAssistantLine("a1", "u1", "reply1"),
		)
		itemsB, _, _ := fB.Page(0, 1)
		staleTail := itemsB[len(itemsB)-1].ID
		appendTranscriptLines(t, pB, makeUserLine("u2", "second"))

		dB := newConcurrentGateDeps(sessionState{
			alive: true,
			file:  fB,
			refreshHook: func(_ string, f *transcript.File) error {
				_, err := f.Refresh()
				return err
			},
		})
		err := AnswerAgainCurrent(context.Background(), dB, "sB", staleTail)
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("advanced transcript err=%v, want refusal", err)
		}
		if dB.procStateCalls != 0 {
			t.Fatalf("procStateCalls=%d after transcript advanced, want 0", dB.procStateCalls)
		}
	})

	t.Run("proc state matrix distinguishes dead process from busy refusal", func(t *testing.T) {
		f, _ := writeTranscriptFile(t,
			makeUserLine("u1", "hi"),
			makeAssistantLine("a1", "u1", "ok"),
		)
		items, _, _ := f.Page(0, 1)
		tailID := items[len(items)-1].ID

		cases := []struct {
			name          string
			alive         bool
			toolsDisabled bool
			busy          bool
			wantKind      string // "nil", "refusal", "unavailable"
		}{
			{"dead idle", false, false, false, "unavailable"},
			{"dead busy still reports unavailable", false, false, true, "unavailable"},
			{"dead toolsDisabled reports unavailable", false, true, false, "unavailable"},
			{"alive busy refuses changed", true, false, true, "refusal"},
			{"alive busy toolsDisabled refuses changed", true, true, true, "refusal"},
			{"alive idle allows", true, false, false, "nil"},
			{"alive idle toolsDisabled allows", true, true, false, "nil"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d := newConcurrentGateDeps(sessionState{
					alive:         tc.alive,
					toolsDisabled: tc.toolsDisabled,
					busy:          tc.busy,
					file:          f,
				})
				err := AnswerAgainCurrent(context.Background(), d, "s1", tailID)
				switch tc.wantKind {
				case "nil":
					if err != nil {
						t.Fatalf("err=%v, want nil", err)
					}
				case "refusal":
					ref, ok := asRefusal(err)
					if !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
						t.Fatalf("err=%v, want refusal %q", err, assistantwire.CodeAnswerAgainChanged)
					}
				case "unavailable":
					if err == nil {
						t.Fatal("expected unavailable error, got nil")
					}
					if _, ok := asRefusal(err); ok {
						t.Fatalf("dead process must return non-refusal error for manual retry, got refusal %v", err)
					}
					if !strings.Contains(err.Error(), "unavailable") {
						t.Fatalf("dead process error = %q, want unavailable mention", err.Error())
					}
				}
			})
		}
	})
}

func TestAnswerAgainCurrentConcurrentIsolationAndMovement(t *testing.T) {
	fOK, pOK := writeTranscriptFile(t,
		makeUserLine("u1", "ok"),
		makeAssistantLine("a1", "u1", "done"),
	)
	tailOK := func() string {
		items, _, _ := fOK.Page(0, 1)
		return items[len(items)-1].ID
	}()

	fOther, _ := writeTranscriptFile(t,
		makeUserLine("u2", "other"),
		makeAssistantLine("a2", "u2", "done2"),
	)
	tailOther := func() string {
		items, _, _ := fOther.Page(0, 1)
		return items[len(items)-1].ID
	}()

	d := newConcurrentGateDeps(sessionState{})
	d.setSession("sess-allow", sessionState{alive: true, file: fOK})
	d.setSession("sess-busy", sessionState{alive: true, busy: true, file: fOK})
	d.setSession("sess-stopped", sessionState{cause: proto.StopUser, alive: true, file: fOK})
	d.setSession("sess-dead", sessionState{alive: false, file: fOK})
	d.setSession("sess-stale", sessionState{alive: true, file: fOther})
	d.setSession("sess-empty-after", sessionState{cause: proto.StopExit, alive: false, busy: true})

	type job struct {
		id       string
		after    string
		wantKind string
	}
	jobs := []job{
		{"sess-allow", tailOK, "nil"},
		{"sess-busy", tailOK, "refusal"},
		{"sess-stopped", tailOK, "refusal"},
		{"sess-dead", tailOK, "unavailable"},
		{"sess-stale", tailOK, "refusal"},
		{"sess-stale", tailOther, "nil"},
		{"sess-empty-after", "", "nil"},
	}

	const workersPerJob = 6
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan string, len(jobs)*workersPerJob)

	for _, j := range jobs {
		for range workersPerJob {
			wg.Add(1)
			go func(j job) {
				defer wg.Done()
				<-start
				err := AnswerAgainCurrent(context.Background(), d, j.id, j.after)
				switch j.wantKind {
				case "nil":
					if err != nil {
						errCh <- fmt.Sprintf("session %s after=%q: got %v, want nil", j.id, j.after, err)
					}
				case "refusal":
					if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
						errCh <- fmt.Sprintf("session %s after=%q: got %v, want refusal", j.id, j.after, err)
					}
				case "unavailable":
					if err == nil {
						errCh <- fmt.Sprintf("session %s: got nil, want unavailable", j.id)
					} else if _, ok := asRefusal(err); ok {
						errCh <- fmt.Sprintf("session %s: got refusal %v, want non-refusal error", j.id, err)
					}
				}
			}(j)
		}
	}

	close(start)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}

	// Now advance fOK on disk and verify all concurrent callers using live Refresh observe movement.
	appendTranscriptLines(t, pOK, makeUserLine("u-next", "newer message"))
	d.setSession("sess-allow", sessionState{
		alive: true,
		file:  fOK,
		refreshHook: func(_ string, f *transcript.File) error {
			_, err := f.Refresh()
			return err
		},
	})
	start2 := make(chan struct{})
	errCh2 := make(chan string, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start2
			err := AnswerAgainCurrent(context.Background(), d, "sess-allow", tailOK)
			if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
				errCh2 <- fmt.Sprintf("post-move err=%v, want refusal", err)
			}
		}()
	}
	close(start2)
	wg.Wait()
	close(errCh2)
	for msg := range errCh2 {
		t.Error(msg)
	}
}

func TestRapidAnswerAgainCurrentMetamorphic(t *testing.T) {
	allCauses := []proto.StopCause{
		proto.StopUnknown,
		proto.StopUser,
		proto.StopIdle,
		proto.StopTaskCompleted,
		proto.StopRestart,
		proto.StopExit,
		proto.StopResumeFailed,
		proto.StopCompactFailed,
		proto.StopUsageLimit,
		proto.StopTransientError,
		proto.StopTimeout,
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "rapid.jsonl")

	classify := func(err error) string {
		if err == nil {
			return "allow"
		}
		if ref, ok := asRefusal(err); ok && ref.code == assistantwire.CodeAnswerAgainChanged {
			return "refusal"
		}
		return "error"
	}

	rapid.Check(t, func(rt *rapid.T) {
		turns := rapid.IntRange(1, 4).Draw(rt, "turns")
		lines := make([]string, 0, turns*2)
		for i := range turns {
			uID := fmt.Sprintf("u-%d", i)
			aID := fmt.Sprintf("a-%d", i)
			lines = append(lines, makeUserLine(uID, fmt.Sprintf("q-%d", i)))
			if rapid.Bool().Draw(rt, fmt.Sprintf("multi_%d", i)) {
				lines = append(lines, makeAssistantMultiBlockLine(aID, uID, "plan", fmt.Sprintf("ans-%d", i)))
			} else {
				lines = append(lines, makeAssistantLine(aID, uID, fmt.Sprintf("ans-%d", i)))
			}
		}
		f := writeTranscriptPath(t, path, lines, true)
		allItems, _, _ := f.Page(0, 100)
		if len(allItems) == 0 {
			rt.Fatal("generated transcript had zero items")
		}
		tailID := allItems[len(allItems)-1].ID
		earlyID := allItems[0].ID

		afterMode := rapid.SampledFrom([]string{"empty", "tail", "early", "unknown"}).Draw(rt, "afterMode")
		var after string
		switch afterMode {
		case "empty":
			after = ""
		case "tail":
			after = tailID
		case "early":
			after = earlyID
		case "unknown":
			after = "nonexistent-item-id"
		}

		cause := rapid.SampledFrom(allCauses).Draw(rt, "cause")
		alive := rapid.Bool().Draw(rt, "alive")
		busy := rapid.Bool().Draw(rt, "busy")

		// Invariant 1: toolsDisabled never changes AnswerAgainCurrent outcome.
		d0 := newConcurrentGateDeps(sessionState{cause: cause, alive: alive, toolsDisabled: false, busy: busy, file: f})
		d1 := newConcurrentGateDeps(sessionState{cause: cause, alive: alive, toolsDisabled: true, busy: busy, file: f})
		err0 := AnswerAgainCurrent(context.Background(), d0, "s", after)
		err1 := AnswerAgainCurrent(context.Background(), d1, "s", after)
		c0, c1 := classify(err0), classify(err1)
		if c0 != c1 {
			rt.Fatalf("toolsDisabled changed outcome: false->%s (%v), true->%s (%v)", c0, err0, c1, err1)
		}

		// Invariant 2: empty after always allows with zero dep calls.
		if after == "" {
			if c0 != "allow" || d0.totalCalls() != 0 {
				rt.Fatalf("empty after: class=%s calls=%d, want allow/0", c0, d0.totalCalls())
			}
			return
		}

		// Invariant 3: user stop short-circuits before transcript/refresh/proc.
		if cause.UserStopped() {
			if c0 != "refusal" || d0.transcriptCalls != 0 || d0.refreshCalls != 0 || d0.procStateCalls != 0 {
				rt.Fatalf("user stop failed short-circuit: class=%s calls=(t:%d r:%d p:%d)",
					c0, d0.transcriptCalls, d0.refreshCalls, d0.procStateCalls)
			}
			return
		}

		// Invariant 4: from any accepted state, metamorphic perturbations flip deterministically.
		if c0 == "allow" {
			// Setting StopUser or StopExit flips to refusal with zero transcript reads.
			dStop := newConcurrentGateDeps(sessionState{cause: proto.StopExit, alive: true, busy: false, file: f})
			if got := classify(AnswerAgainCurrent(context.Background(), dStop, "s", after)); got != "refusal" || dStop.transcriptCalls != 0 {
				rt.Fatalf("StopExit perturbation: class=%s transcriptCalls=%d", got, dStop.transcriptCalls)
			}
			// Setting busy=true flips to refusal.
			dBusy := newConcurrentGateDeps(sessionState{cause: cause, alive: true, busy: true, file: f})
			if got := classify(AnswerAgainCurrent(context.Background(), dBusy, "s", after)); got != "refusal" {
				rt.Fatalf("busy perturbation: class=%s, want refusal", got)
			}
			// Setting alive=false flips to non-refusal operational error.
			dDead := newConcurrentGateDeps(sessionState{cause: cause, alive: false, busy: false, file: f})
			if got := classify(AnswerAgainCurrent(context.Background(), dDead, "s", after)); got != "error" {
				rt.Fatalf("dead process perturbation: class=%s, want error", got)
			}
			// Appending a new transcript line invalidates tail into refusal.
			appendTranscriptLines(t, path, makeUserLine("u-extra", "follow-up"))
			dMoved := newConcurrentGateDeps(sessionState{
				cause: cause,
				alive: true,
				busy:  false,
				file:  f,
				refreshHook: func(_ string, tf *transcript.File) error {
					_, err := tf.Refresh()
					return err
				},
			})
			if got := classify(AnswerAgainCurrent(context.Background(), dMoved, "s", after)); got != "refusal" {
				rt.Fatalf("transcript append perturbation: class=%s, want refusal", got)
			}
		}
	})
}
