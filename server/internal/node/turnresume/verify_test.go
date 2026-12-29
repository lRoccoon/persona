package turnresume

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

type fakeDeps struct {
	cause       proto.StopCause
	alive       bool
	disabled    bool
	busy        bool
	slot        bool
	slotDone    chan struct{}
	slotFin     bool
	file        *transcript.File
	refreshErr  error
	echo        []proto.Item
	refusalCode string
	refusalErr  error
}

func (f *fakeDeps) StopCause(string) proto.StopCause { return f.cause }
func (f *fakeDeps) ProcState(string) (bool, bool, bool) {
	return f.alive, f.disabled, f.busy
}
func (f *fakeDeps) RunnerSlot(string) (<-chan struct{}, bool, bool) {
	return f.slotDone, f.slotFin, f.slot
}
func (f *fakeDeps) Transcript(string) (*transcript.File, error) { return f.file, nil }
func (f *fakeDeps) Refresh(string, *transcript.File) error      { return f.refreshErr }
func (f *fakeDeps) EchoTag(_ string, items []proto.Item) []proto.Item {
	if f.echo != nil {
		return f.echo
	}
	return items
}
func (f *fakeDeps) Refusal(code, _ string) error {
	f.refusalCode = code
	if f.refusalErr != nil {
		return f.refusalErr
	}
	return errors.New("changed:" + code)
}

func writeTranscript(t *testing.T, lines ...string) *transcript.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, []byte(joinLines(lines)), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	return f
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

func TestCurrentRefusesLiveProcessAndUserStop(t *testing.T) {
	req := &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t"}
	d := &fakeDeps{alive: true}
	if err := Current(context.Background(), d, "s", req); err == nil || d.refusalCode != assistantwire.CodeAnswerAgainChanged {
		t.Fatalf("live process err=%v code=%q", err, d.refusalCode)
	}
	d = &fakeDeps{cause: proto.StopUser}
	if err := Current(context.Background(), d, "s", req); err == nil {
		t.Fatal("user stop must refuse")
	}
}

func TestCurrentRefusesBusyRunner(t *testing.T) {
	req := &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t"}
	done := make(chan struct{})
	d := &fakeDeps{slot: true, slotFin: false, slotDone: done}
	if err := Current(context.Background(), d, "s", req); err == nil {
		t.Fatal("a live runner slot must refuse")
	}
}

func TestScopeItemsPagesAndSorts(t *testing.T) {
	// Two plain owner text lines are enough to prove paging/order plumbing is
	// exercised; boundary qualification itself is covered in transcript tests.
	f := writeTranscript(t,
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}}`)
	items, _ := ScopeItems(f)
	if len(items) == 0 {
		t.Fatal("expected items from transcript")
	}
	for i := 1; i < len(items); i++ {
		if items[i-1].Seq > items[i].Seq {
			t.Fatal("items not sorted by seq")
		}
	}
}

func TestCurrentRestartNoticeCheckpoint(t *testing.T) {
	d := &fakeDeps{file: writeTranscript(t), cause: proto.StopRestart, echo: []proto.Item{
		{ID: "owner", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "o", Text: "Check logs"},
		{ID: "abort", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
	}}
	req := &Request{ownerID: "o", after: "abort", checkpoint: 2, claimToken: "t"}
	if err := Current(t.Context(), d, "s", req); err != nil {
		t.Fatal(err)
	}
	d.echo = append(d.echo, proto.Item{ID: "meta", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice})
	if err := Current(t.Context(), d, "s", req); err != nil {
		t.Fatalf("maintenance moved the restart checkpoint: %v", err)
	}
	for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit, proto.StopUnknown, proto.StopIdle} {
		d.cause = cause
		if Current(t.Context(), d, "s", req) == nil {
			t.Fatalf("accepted %v", cause)
		}
	}
	d.cause = proto.StopRestart
	req.checkpoint--
	if Current(t.Context(), d, "s", req) == nil {
		t.Fatal("accepted a moved checkpoint")
	}
}

func TestTurnResumeNilTranscriptAndFinishedNilDoneSlot(t *testing.T) {
	if items, more := ScopeItems(nil); items != nil || more {
		t.Fatalf("ScopeItems(nil) = (%v, %v), want (nil, false)", items, more)
	}

	req := &Request{ownerID: "o", after: "abort", checkpoint: 2, claimToken: "t"}
	// Nil transcript returned with nil error must refuse cleanly rather than panic.
	dNilFile := &fakeDeps{cause: proto.StopRestart, file: nil}
	if err := Current(context.Background(), dNilFile, "s", req); err == nil || dNilFile.refusalCode != assistantwire.CodeAnswerAgainChanged {
		t.Fatalf("Current with nil file = (%v, %q), want refusal", err, dNilFile.refusalCode)
	}
	if err := AnswerAgainCurrent(context.Background(), dNilFile, "s", "a1"); err == nil || dNilFile.refusalCode != assistantwire.CodeAnswerAgainChanged {
		t.Fatalf("AnswerAgainCurrent with nil file = (%v, %q), want refusal", err, dNilFile.refusalCode)
	}

	// A finished RunnerSlot with nil done channel must not stall for 2s or refuse.
	dFinNilDone := &fakeDeps{
		file:    writeTranscript(t),
		cause:   proto.StopRestart,
		slot:    true,
		slotFin: true,
		echo: []proto.Item{
			{ID: "owner", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "o", Text: "Check logs"},
			{ID: "abort", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
		},
	}
	start := time.Now()
	if err := Current(context.Background(), dFinNilDone, "s", req); err != nil {
		t.Fatalf("finished slot with nil done channel failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("finished slot with nil done channel stalled for %v", elapsed)
	}
}

func TestTurnResumeNilGuardsAndOwnerHashClone(t *testing.T) {
	var nilReq *Request
	if nilReq.OwnerID() != "" || nilReq.After() != "" || nilReq.Checkpoint() != 0 || nilReq.OwnerHash() != nil || nilReq.ClaimToken() != "" {
		t.Fatal("nil Request accessors must return zero values")
	}
	orig := []byte{1, 2, 3, 4}
	req := &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t", ownerHash: append([]byte(nil), orig...)}
	gotHash := req.OwnerHash()
	gotHash[0] = 99
	if !bytes.Equal(req.OwnerHash(), orig) {
		t.Fatalf("OwnerHash() exposed internal slice: got %v, want %v", req.OwnerHash(), orig)
	}

	if From(nil) != nil || AnswerAgainFrom(nil) != "" {
		t.Fatal("nil ctx lookup must return zero value")
	}
	if From(With(nil, req)) != req {
		t.Fatal("With(nil, req) must attach request")
	}
	if AnswerAgainFrom(WithAnswerAgain(nil, "a1")) != "a1" {
		t.Fatal("WithAnswerAgain(nil, a1) must attach after")
	}
	var dis, org bool
	ArmFlags(nil, &dis, &org)
	if dis || org {
		t.Fatal("ArmFlags(nil) must leave flags untouched")
	}
	if BeforeWriteHook(nil, nil, "s") != nil {
		t.Fatal("BeforeWriteHook(nil) must return nil")
	}
	if reason, deny := PreToolDeny(nil, "s"); reason != "" || deny {
		t.Fatalf("PreToolDeny(nil) = (%q, %v), want empty/false", reason, deny)
	}
	if err := Current(nil, nil, "s", req); err == nil {
		t.Fatal("Current(nil deps) must return error")
	}
	if err := AnswerAgainCurrent(nil, nil, "s", "a1"); err == nil {
		t.Fatal("AnswerAgainCurrent(nil deps) must return error")
	}
	if err := SendGate(nil, nil, "s"); err != nil {
		t.Fatalf("SendGate(nil ctx, nil deps) with no resume/after = %v, want nil", err)
	}
	if _, err := HandleSendRPC(nil, nil, assistantwire.DeviceAssistantResumeTurn, json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":1,"claim_token":"t"}`), "s", ""); err == nil {
		t.Fatal("HandleSendRPC(nil deps) must return error")
	}
}

func TestCurrentShortCircuitAndErrorPropagation(t *testing.T) {
	validReq := &Request{ownerID: "o1", after: "abort-1", checkpoint: 2, claimToken: "tok-1"}
	f, _ := writeTranscriptFile(t, makeUserLine("u1", "check logs"))

	t.Run("invalid request short-circuits before StopCause", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			req  *Request
		}{
			{"nil req", nil},
			{"empty owner", &Request{after: "a", checkpoint: 1, claimToken: "t"}},
			{"empty after", &Request{ownerID: "o", checkpoint: 1, claimToken: "t"}},
			{"empty claim", &Request{ownerID: "o", after: "a", checkpoint: 1}},
			{"zero checkpoint", &Request{ownerID: "o", after: "a", checkpoint: 0, claimToken: "t"}},
			{"negative checkpoint", &Request{ownerID: "o", after: "a", checkpoint: -1, claimToken: "t"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := newConcurrentGateDeps(sessionState{cause: proto.StopRestart, file: f})
				err := Current(context.Background(), d, "s1", tc.req)
				if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
					t.Fatalf("err=%v, want refusal", err)
				}
				if d.stopCauseCalls != 0 || d.procStateCalls != 0 || d.runnerSlotCalls != 0 || d.transcriptCalls != 0 {
					t.Fatalf("invalid req should short-circuit before deps, calls=(stop:%d proc:%d slot:%d tr:%d)",
						d.stopCauseCalls, d.procStateCalls, d.runnerSlotCalls, d.transcriptCalls)
				}
			})
		}
	})

	t.Run("user stop and exit short-circuit before ProcState", func(t *testing.T) {
		for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit} {
			d := newConcurrentGateDeps(sessionState{cause: cause, alive: true, file: f})
			err := Current(context.Background(), d, "s1", validReq)
			if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
				t.Fatalf("cause=%q err=%v, want refusal", cause, err)
			}
			if d.procStateCalls != 0 || d.runnerSlotCalls != 0 || d.transcriptCalls != 0 {
				t.Fatalf("cause=%q should short-circuit before ProcState, calls=(proc:%d slot:%d tr:%d)",
					cause, d.procStateCalls, d.runnerSlotCalls, d.transcriptCalls)
			}
		}
	})

	t.Run("live process short-circuits before RunnerSlot and Transcript", func(t *testing.T) {
		d := newConcurrentGateDeps(sessionState{cause: proto.StopRestart, alive: true, file: f})
		err := Current(context.Background(), d, "s1", validReq)
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("err=%v, want refusal", err)
		}
		if d.runnerSlotCalls != 0 || d.transcriptCalls != 0 {
			t.Fatalf("live process should short-circuit, calls=(slot:%d tr:%d)", d.runnerSlotCalls, d.transcriptCalls)
		}
	})

	t.Run("transcript error refuses and refresh error propagates raw", func(t *testing.T) {
		dTrErr := newConcurrentGateDeps(sessionState{
			cause:         proto.StopRestart,
			transcriptErr: errors.New("not found"),
		})
		err := Current(context.Background(), dTrErr, "s1", validReq)
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("transcript error = %v, want refusal", err)
		}
		if dTrErr.refreshCalls != 0 || dTrErr.echoTagCalls != 0 {
			t.Fatalf("calls=(refresh:%d echo:%d), want (0,0)", dTrErr.refreshCalls, dTrErr.echoTagCalls)
		}

		sentinel := errors.New("refresh io failure")
		dRefErr := newConcurrentGateDeps(sessionState{
			cause:      proto.StopRestart,
			file:       f,
			refreshErr: sentinel,
		})
		err = Current(context.Background(), dRefErr, "s1", validReq)
		if !errors.Is(err, sentinel) {
			t.Fatalf("refresh error = %v, want sentinel %v", err, sentinel)
		}
		if dRefErr.echoTagCalls != 0 || dRefErr.refusalCalls != 0 {
			t.Fatalf("calls=(echo:%d refusal:%d), want (0,0)", dRefErr.echoTagCalls, dRefErr.refusalCalls)
		}
	})

	t.Run("EchoTag receives session id and tags owner message", func(t *testing.T) {
		var taggedID string
		d := newConcurrentGateDeps(sessionState{
			cause: proto.StopRestart,
			file:  f,
			echoHook: func(id string, _ []proto.Item) []proto.Item {
				taggedID = id
				return makeInterruptedTurnItems("o1", "check logs", "abort-1")
			},
		})
		if err := Current(context.Background(), d, "sess-echo", validReq); err != nil {
			t.Fatalf("Current with EchoTag hook failed: %v", err)
		}
		if taggedID != "sess-echo" {
			t.Fatalf("EchoTag received id=%q, want sess-echo", taggedID)
		}
	})
}

func TestCurrentRunnerSlotSynchronizationAndCancel(t *testing.T) {
	req := &Request{ownerID: "o1", after: "abort-1", checkpoint: 2, claimToken: "tok-1"}
	f, _ := writeTranscriptFile(t, makeUserLine("u1", "check logs"))

	t.Run("unfinished slot refuses even with nil or already-closed done channel", func(t *testing.T) {
		closedDone := make(chan struct{})
		close(closedDone)
		for _, tc := range []struct {
			name string
			done chan struct{}
		}{
			{"nil done", nil},
			{"closed done", closedDone},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := newConcurrentGateDeps(sessionState{
					cause:        proto.StopRestart,
					slotPresent:  true,
					slotFinished: false,
					slotDone:     tc.done,
					file:         f,
					echo:         makeInterruptedTurnItems("o1", "check logs", "abort-1"),
				})
				err := Current(context.Background(), d, "s1", req)
				if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
					t.Fatalf("err=%v, want refusal", err)
				}
				if d.transcriptCalls != 0 {
					t.Fatalf("unfinished slot must refuse before Transcript, got %d", d.transcriptCalls)
				}
			})
		}
	})

	t.Run("finished slot with already-closed done channel proceeds immediately", func(t *testing.T) {
		done := make(chan struct{})
		close(done)
		d := newConcurrentGateDeps(sessionState{
			cause:        proto.StopRestart,
			slotPresent:  true,
			slotFinished: true,
			slotDone:     done,
			file:         f,
			echo:         makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		if err := Current(context.Background(), d, "s1", req); err != nil {
			t.Fatalf("already-closed finished slot failed: %v", err)
		}
	})

	t.Run("finished slot unblocks when done closes concurrently", func(t *testing.T) {
		done := make(chan struct{})
		entered := make(chan struct{})
		d := newConcurrentGateDeps(sessionState{
			cause:        proto.StopRestart,
			slotPresent:  true,
			slotFinished: true,
			slotDone:     done,
			file:         f,
			echo:         makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		d.onRunnerSlot = func(string) { close(entered) }

		errCh := make(chan error, 1)
		go func() {
			errCh <- Current(context.Background(), d, "s1", req)
		}()
		<-entered
		close(done)
		if err := <-errCh; err != nil {
			t.Fatalf("concurrently retiring slot failed: %v", err)
		}
	})

	t.Run("finished slot aborts promptly when context is canceled", func(t *testing.T) {
		// Pre-canceled context.
		preCanceled, preCancel := context.WithCancel(context.Background())
		preCancel()
		dPre := newConcurrentGateDeps(sessionState{
			cause:        proto.StopRestart,
			slotPresent:  true,
			slotFinished: true,
			slotDone:     make(chan struct{}),
			file:         f,
			echo:         makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		start := time.Now()
		err := Current(preCanceled, dPre, "s1", req)
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("pre-canceled slot stalled for %v", elapsed)
		}
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("pre-canceled slot err=%v, want refusal", err)
		}

		// Concurrently canceled context.
		ctx, cancel := context.WithCancel(context.Background())
		entered := make(chan struct{})
		dConc := newConcurrentGateDeps(sessionState{
			cause:        proto.StopRestart,
			slotPresent:  true,
			slotFinished: true,
			slotDone:     make(chan struct{}),
			file:         f,
			echo:         makeInterruptedTurnItems("o1", "check logs", "abort-1"),
		})
		dConc.onRunnerSlot = func(string) { close(entered) }

		start = time.Now()
		errCh := make(chan error, 1)
		go func() {
			errCh <- Current(ctx, dConc, "s1", req)
		}()
		<-entered
		cancel()
		err = <-errCh
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("concurrently canceled slot stalled for %v", elapsed)
		}
		if ref, ok := asRefusal(err); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
			t.Fatalf("concurrently canceled slot err=%v, want refusal", err)
		}
	})
}

func TestCurrentOwnerHashAndAfterMismatch(t *testing.T) {
	f, _ := writeTranscriptFile(t, makeUserLine("u1", "check disk space"))
	ownerText := "check disk space"
	sum := sha256.Sum256([]byte(ownerText))
	wrongSum := sha256.Sum256([]byte("different prompt"))

	// Items have empty ClientMsgID so matching depends strictly on ownerHash.
	hashOnlyItems := []proto.Item{
		{ID: "owner-h", Seq: 1, Role: "user", Kind: proto.KindText, Text: ownerText},
		{ID: "abort-h", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
	}

	d := newConcurrentGateDeps(sessionState{
		cause: proto.StopRestart,
		file:  f,
		echo:  hashOnlyItems,
	})
	reqMatch := &Request{ownerID: "unseen-client-id", after: "abort-h", checkpoint: 2, claimToken: "tok", ownerHash: sum[:]}
	if err := Current(context.Background(), d, "s1", reqMatch); err != nil {
		t.Fatalf("matching ownerHash failed: %v", err)
	}

	reqWrongHash := &Request{ownerID: "unseen-client-id", after: "abort-h", checkpoint: 2, claimToken: "tok", ownerHash: wrongSum[:]}
	if ref, ok := asRefusal(Current(context.Background(), d, "s1", reqWrongHash)); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
		t.Fatal("wrong ownerHash must refuse")
	}

	// Eligible boundary whose LastItemID differs from req.After() must still refuse.
	reqWrongAfter := &Request{ownerID: "unseen-client-id", after: "different-after", checkpoint: 2, claimToken: "tok", ownerHash: sum[:]}
	if ref, ok := asRefusal(Current(context.Background(), d, "s1", reqWrongAfter)); !ok || ref.code != assistantwire.CodeAnswerAgainChanged {
		t.Fatal("mismatched req.After() must refuse with CodeAnswerAgainChanged")
	}
}

func TestScopeItemsMultiPageCapAndMultiBlockOrder(t *testing.T) {
	t.Run("empty transcript", func(t *testing.T) {
		f, _ := writeTranscriptFile(t)
		items, more := ScopeItems(f)
		if len(items) != 0 || more {
			t.Fatalf("empty transcript ScopeItems = (%d items, %v), want (0, false)", len(items), more)
		}
	})

	t.Run("multi-page transcript within 6-page cap returns all turns without duplicates", func(t *testing.T) {
		const turns = 10
		lines := make([]string, 0, turns*2)
		for i := range turns {
			u := fmt.Sprintf("u-%02d", i)
			a := fmt.Sprintf("a-%02d", i)
			lines = append(lines, makeUserLine(u, fmt.Sprintf("prompt-%d", i)))
			if i%2 == 0 {
				lines = append(lines, makeAssistantMultiBlockLine(a, u, fmt.Sprintf("think-%d", i), fmt.Sprintf("reply-%d", i)))
			} else {
				lines = append(lines, makeAssistantLine(a, u, fmt.Sprintf("reply-%d", i)))
			}
		}
		f, _ := writeTranscriptFile(t, lines...)
		items, more := ScopeItems(f)
		if more {
			t.Fatalf("10-turn transcript fits in 6*3=18 turns, got hasMore=true")
		}
		// 10 user items + 5*(2 blocks) + 5*(1 block) = 25 items.
		if len(items) != 25 {
			t.Fatalf("len(items) = %d, want 25", len(items))
		}
		seen := map[string]bool{}
		for i, it := range items {
			if seen[it.ID] {
				t.Fatalf("duplicate item ID %q at index %d", it.ID, i)
			}
			seen[it.ID] = true
			if i > 0 && items[i-1].Seq > it.Seq {
				t.Fatalf("items not sorted: seq[%d]=%d > seq[%d]=%d", i-1, items[i-1].Seq, i, it.Seq)
			}
		}
		// Multi-block assistant lines share a Seq and must preserve thinking before text.
		foundMultiSeq := 0
		for i := 1; i < len(items); i++ {
			if items[i-1].Seq == items[i].Seq {
				foundMultiSeq++
				if items[i-1].Kind != proto.KindThinking || items[i].Kind != proto.KindText {
					t.Fatalf("intra-line order broken at seq=%d: (%s, %s)", items[i].Seq, items[i-1].Kind, items[i].Kind)
				}
			}
		}
		if foundMultiSeq != 5 {
			t.Fatalf("foundMultiSeq = %d, want 5", foundMultiSeq)
		}
	})

	t.Run("deep transcript beyond 6-page cap stops at 18 turns with hasMore=true", func(t *testing.T) {
		const turns = 22
		lines := make([]string, 0, turns*2)
		for i := range turns {
			u := fmt.Sprintf("u-%02d", i)
			a := fmt.Sprintf("a-%02d", i)
			lines = append(lines,
				makeUserLine(u, fmt.Sprintf("q-%d", i)),
				makeAssistantLine(a, u, fmt.Sprintf("r-%d", i)),
			)
		}
		f, _ := writeTranscriptFile(t, lines...)
		items, more := ScopeItems(f)
		if !more {
			t.Fatal("22-turn transcript exceeds 6*3=18 turn cap, want hasMore=true")
		}
		// 18 newest turns * 2 items/turn = 36 items.
		if len(items) != 36 {
			t.Fatalf("len(items) = %d, want 36", len(items))
		}
		if items[0].Text != "q-4" || items[len(items)-1].Text != "r-21" {
			t.Fatalf("window bounds = (%q .. %q), want (q-4 .. r-21)", items[0].Text, items[len(items)-1].Text)
		}
	})
}

func TestScopeItemsConcurrentReads(t *testing.T) {
	const turns = 12
	lines := make([]string, 0, turns*2)
	for i := range turns {
		u := fmt.Sprintf("u-%02d", i)
		a := fmt.Sprintf("a-%02d", i)
		lines = append(lines, makeUserLine(u, fmt.Sprintf("q-%d", i)), makeAssistantLine(a, u, fmt.Sprintf("r-%d", i)))
	}
	f, _ := writeTranscriptFile(t, lines...)
	wantItems, wantMore := ScopeItems(f)
	if len(wantItems) != turns*2 || wantMore {
		t.Fatalf("baseline ScopeItems = (%d, %v), want (%d, false)", len(wantItems), wantMore, turns*2)
	}

	const readers = 8
	start := make(chan struct{})
	errCh := make(chan string, readers)
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, more := ScopeItems(f)
			if more != wantMore || len(got) != len(wantItems) {
				errCh <- fmt.Sprintf("got (%d, %v), want (%d, %v)", len(got), more, len(wantItems), wantMore)
				return
			}
			for i := range wantItems {
				if got[i].ID != wantItems[i].ID || got[i].Seq != wantItems[i].Seq {
					errCh <- fmt.Sprintf("item[%d] = (%q,%d), want (%q,%d)", i, got[i].ID, got[i].Seq, wantItems[i].ID, wantItems[i].Seq)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
}

func TestRapidScopeItemsOrderAndUniqueness(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scope_rapid.jsonl")

	rapid.Check(t, func(rt *rapid.T) {
		turns := rapid.IntRange(0, 22).Draw(rt, "turns")
		lines := make([]string, 0, turns*2)
		expectedItems := 0
		windowStart := max(turns-18, 0)
		for i := range turns {
			u := fmt.Sprintf("u-%d", i)
			a := fmt.Sprintf("a-%d", i)
			lines = append(lines, makeUserLine(u, fmt.Sprintf("q-%d", i)))
			multi := rapid.Bool().Draw(rt, fmt.Sprintf("multi_%d", i))
			if multi {
				lines = append(lines, makeAssistantMultiBlockLine(a, u, "thought", fmt.Sprintf("r-%d", i)))
			} else {
				lines = append(lines, makeAssistantLine(a, u, fmt.Sprintf("r-%d", i)))
			}
			if i >= windowStart {
				expectedItems += 2
				if multi {
					expectedItems++
				}
			}
		}
		f := writeTranscriptPath(t, path, lines, true)
		items, more := ScopeItems(f)

		wantMore := turns > 18
		if more != wantMore {
			rt.Fatalf("turns=%d hasMore=%v, want %v", turns, more, wantMore)
		}
		if len(items) != expectedItems {
			rt.Fatalf("turns=%d len(items)=%d, want %d", turns, len(items), expectedItems)
		}
		seen := make(map[string]bool, len(items))
		for i, it := range items {
			key := it.ID
			if key == "" {
				key = fmt.Sprintf("%d:%s:%s", it.Seq, it.Kind, it.ToolUseID)
			}
			if seen[key] {
				rt.Fatalf("duplicate item key %q", key)
			}
			seen[key] = true
			if i > 0 && items[i-1].Seq > it.Seq {
				rt.Fatalf("unsorted seq: %d > %d", items[i-1].Seq, it.Seq)
			}
		}
	})
}
