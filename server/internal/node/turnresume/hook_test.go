package turnresume

import (
	"fmt"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

const wantPreToolDenyReason = "This automatic continuation may only produce its final answer; tool execution is disabled."

func TestPreToolDenyAllProcStateCombinations(t *testing.T) {
	if reason, deny := PreToolDeny(nil, "sess-nil"); reason != "" || deny {
		t.Fatalf("PreToolDeny(nil) = (%q, %v), want (\"\", false)", reason, deny)
	}

	for _, alive := range []bool{false, true} {
		for _, disabled := range []bool{false, true} {
			for _, busy := range []bool{false, true} {
				name := fmt.Sprintf("alive=%v_disabled=%v_busy=%v", alive, disabled, busy)
				t.Run(name, func(t *testing.T) {
					d := newConcurrentGateDeps(sessionState{
						alive:         alive,
						toolsDisabled: disabled,
						busy:          busy,
					})
					reason, deny := PreToolDeny(d, "sess-hook")
					if deny != disabled {
						t.Fatalf("deny = %v, want %v", deny, disabled)
					}
					wantReason := ""
					if disabled {
						wantReason = wantPreToolDenyReason
					}
					if reason != wantReason {
						t.Fatalf("reason = %q, want %q", reason, wantReason)
					}
					// Only ProcState must be consulted, with exact session id.
					if d.procStateCalls != 1 || d.totalCalls() != 1 {
						t.Fatalf("calls: procState=%d total=%d, want 1/1", d.procStateCalls, d.totalCalls())
					}
					if ids := d.seenIDs["ProcState"]; len(ids) != 1 || ids[0] != "sess-hook" {
						t.Fatalf("ProcState ids = %v, want [sess-hook]", ids)
					}
				})
			}
		}
	}
}

func TestPreToolDenyMultiSessionConcurrent(t *testing.T) {
	d := newConcurrentGateDeps(sessionState{})
	const numSessions = 8
	for i := range numSessions {
		id := fmt.Sprintf("sess-%d", i)
		d.setSession(id, sessionState{
			alive:         i%3 != 0,
			toolsDisabled: i%2 == 0,
			busy:          i%4 == 0,
		})
	}

	const workersPerSession = 8
	start := make(chan struct{})
	errCh := make(chan string, numSessions*workersPerSession)
	var wg sync.WaitGroup

	for i := range numSessions {
		id := fmt.Sprintf("sess-%d", i)
		wantDeny := i%2 == 0
		for range workersPerSession {
			wg.Add(1)
			go func(id string, wantDeny bool) {
				defer wg.Done()
				<-start
				reason, deny := PreToolDeny(d, id)
				if deny != wantDeny {
					errCh <- fmt.Sprintf("%s: deny=%v, want %v", id, deny, wantDeny)
				}
				if wantDeny && reason != wantPreToolDenyReason {
					errCh <- fmt.Sprintf("%s: reason=%q, want %q", id, reason, wantPreToolDenyReason)
				}
				if !wantDeny && reason != "" {
					errCh <- fmt.Sprintf("%s: reason=%q, want empty", id, reason)
				}
			}(id, wantDeny)
		}
	}

	close(start)
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
}

func TestRapidPreToolDenyInvariance(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.String().Draw(rt, "id")
		alive := rapid.Bool().Draw(rt, "alive")
		disabled := rapid.Bool().Draw(rt, "disabled")
		busy := rapid.Bool().Draw(rt, "busy")

		d := newConcurrentGateDeps(sessionState{alive: alive, toolsDisabled: disabled, busy: busy})
		reason, deny := PreToolDeny(d, id)
		if deny != disabled {
			rt.Fatalf("deny=%v, want %v", deny, disabled)
		}
		if deny && reason != wantPreToolDenyReason {
			rt.Fatalf("deny reason=%q, want %q", reason, wantPreToolDenyReason)
		}
		if !deny && reason != "" {
			rt.Fatalf("allow reason=%q, want empty", reason)
		}

		// Flipping alive and busy must not change PreToolDeny result.
		dFlipped := newConcurrentGateDeps(sessionState{alive: !alive, toolsDisabled: disabled, busy: !busy})
		reason2, deny2 := PreToolDeny(dFlipped, id)
		if deny2 != deny || reason2 != reason {
			rt.Fatalf("PreToolDeny depended on alive/busy: (%q,%v) vs (%q,%v)", reason, deny, reason2, deny2)
		}
	})
}
