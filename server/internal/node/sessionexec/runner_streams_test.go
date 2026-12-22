package sessionexec

import (
	"testing"
	"time"
)

// The applied cursor never passes an event a line reader has not come back from, on either stream.
func TestRunnerStreamsCursor(t *testing.T) {
	s := NewRunnerStreams(4)
	out, errs := s.Reader(RunnerStdout), s.Reader(RunnerStderr)
	if s.Cursor() != 4 {
		t.Fatal("base cursor")
	}
	done := make(chan error, 1)
	go func() { done <- s.Hand(RunnerStdout, 5, []byte("five\n")) }()
	buf := make([]byte, 64)
	if n, err := out.Read(buf); err != nil || string(buf[:n]) != "five\n" {
		t.Fatal(n, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.Cursor() != 4 {
		t.Fatalf("cursor past an event still being handled: %d", s.Cursor())
	}
	go func() { done <- s.Hand(RunnerStderr, 6, []byte("six\n")) }()
	if n, err := errs.Read(buf); err != nil || string(buf[:n]) != "six\n" {
		t.Fatal(n, err)
	}
	<-done
	if s.Cursor() != 4 {
		t.Fatalf("stderr moved the cursor past stdout's event: %d", s.Cursor())
	}
	go func() { _, _ = out.Read(buf) }() // stdout's reader comes back
	waitCursor(t, s, 5)
	s.Settle(time.Now().Add(50 * time.Millisecond))
	if s.Cursor() != 5 {
		t.Fatalf("cursor %d", s.Cursor())
	}
	s.Halt()
	if err := s.Hand(RunnerStdout, 7, []byte("seven\n")); err == nil {
		t.Fatal("handed over after the halt")
	}
	if s.Cursor() != 5 {
		t.Fatal("a halted event counted")
	}
}

// TestRunnerStreamsPublishesResidentCursor proves the precise in-flight-aware
// cursor is published to the shared resident Cursor lane, so the runner handoff
// value and the session-watch authority are one continuity truth.
func TestRunnerStreamsPublishesResidentCursor(t *testing.T) {
	var d Directory
	cur := d.Output().AttachRunner("conv")
	s := NewRunnerStreams(4)
	s.BindCursor(cur)
	if cur.Value() != 4 {
		t.Fatalf("seeded lane = %d, want 4", cur.Value())
	}
	out := s.Reader(RunnerStdout)
	done := make(chan error, 1)
	go func() { done <- s.Hand(RunnerStdout, 5, []byte("five\n")) }()
	buf := make([]byte, 64)
	if _, err := out.Read(buf); err != nil {
		t.Fatal(err)
	}
	<-done
	// Event still held: the lane must stay at the applied base 4.
	s.Cursor()
	if cur.Value() != 4 {
		t.Fatalf("lane advanced past an in-flight event: %d", cur.Value())
	}
	go func() { _, _ = out.Read(buf) }()
	waitCursor(t, s, 5)
	if got := s.Cursor(); got != 5 { // publish the applied value to the lane
		t.Fatalf("cursor %d", got)
	}
	if cur.Value() != 5 {
		t.Fatalf("published lane = %d, want 5", cur.Value())
	}
	if got := d.Output().Runner("conv"); got != cur {
		t.Fatal("Output.Runner did not return the attached lane")
	}
}

// waitCursor blocks until the in-flight-aware cursor reaches want. It waits on
// the streams' own condition (the reader broadcasts when it comes back for
// more), so it needs no polling sleep; time.After bounds a regression.
func waitCursor(t *testing.T, s *RunnerStreams, want uint64) {
	t.Helper()
	reached := make(chan struct{})
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for s.cursorLocked() < want {
			s.cond.Wait()
		}
		close(reached)
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for cursor %d (got %d)", want, s.Cursor())
	}
}
