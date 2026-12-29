//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pause the older snapshot's task cleanup before it reconciles phone cards.
func startOlderApprovalSnapshotPublisher(t *testing.T, ft *fleetTest) (<-chan struct{}, func()) {
	t.Helper()
	key := [2]string{"mac", "left_before_approval_snapshot"}
	r := &ft.s.fleet.rep
	r.mu.Lock()
	r.links = map[[2]string]TodoLink{key: {MachineID: key[0], SessionID: key[1], TodoID: "old_approval_snapshot_link"}}
	r.mu.Unlock()

	quiet := &ft.s.tasks.quiet
	quiet.mu.Lock()
	release := sync.OnceFunc(quiet.mu.Unlock)

	done := make(chan struct{})
	go func() {
		ft.s.publish(context.Background())
		close(done)
	}()
	for {
		r.mu.RLock()
		reached := r.got && len(r.links) == 0
		r.mu.RUnlock()
		if reached {
			return done, release
		}
		runtime.Gosched()
	}
}

// startPreparedInteractionAtSnapshotGate is startPreparedInteraction with a
// scheduler handoff instead of its sleep-based waitPending: the older publisher
// is still parked on an ordinary mutex, so virtual time cannot advance yet.
func startPreparedInteractionAtSnapshotGate(t *testing.T, ft *fleetTest, ix proto.Interaction, op approvalops.Operation) <-chan preparedTestResult {
	t.Helper()
	// The snapshot gate holds quiet.mu, which a cache-miss session lookup also
	// needs. Register against the already-observed complete session list so the
	// prepared caller can reach its card without passing through that gate.
	ft.s.fleetKeepPrevious(ix.MachineID, []proto.Session{{SessionID: ix.SessionID, Status: proto.StatusIdle}})
	done := make(chan preparedTestResult, 1)
	go func() {
		out, err := ft.s.waitPreparedCard(t.Context(), ix, op) // a failed setup withdraws it
		done <- preparedTestResult{out: out, err: err}
	}()
	for spins := 0; ; spins++ {
		if got := len(ft.s.pendingInteractions()); got == 1 {
			break
		} else if got > 1 || spins == 1e6 { // a session read before the card waits on the gate for good (#26014)
			t.Fatalf("pending interactions during gated setup = %d, want one", got)
		}
		runtime.Gosched()
	}
	t.Cleanup(func() { cancelPrepared(ft.s, ix.ID) })
	return done
}

// The card registers while the older publisher holds the snapshot gate: an ordinary conversation's outside autonomous
// mode reads no session for it (#26014), and an explicit privacy track's confirmation policy resolves first (#26000).
func TestApprovalSnapshotOrderPreservesPreparedCard(t *testing.T) {
	for name, cwd := range map[string]string{"ordinary": "", "privacy_track": "/home/example/.persona/health"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft := newFleetTestNoStore(t)
				preparedTestConversation(ft)
				olderDone, releaseOlder := startOlderApprovalSnapshotPublisher(t, ft)
				defer releaseOlder()

				const id = "ix_out_of_order_snapshot"
				var applies atomic.Int32
				originalDone := startPreparedInteractionAtSnapshotGate(t, ft, proto.Interaction{
					ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission,
					Cwd:      cwd,
					ToolName: "persona_settings", Summary: "Change the example setting",
					ExpiresAt: time.Now().Add(time.Hour),
				}, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) {
					applies.Add(1)
					return "setting applied", nil
				}})

				st := newSettingsFaultStore()
				st.setFailRead(sessionreview.BookSettingKey)
				ft.s.setStore(func() Store { return st })
				ft.s.publish(context.Background())
				ft.s.setStore(nil)
				ft.f.mu.Lock()
				snaps := ft.f.snaps
				ft.f.mu.Unlock()
				if len(snaps) != 2 || snaps[0].Seq != 1 || snaps[0].Partial || snaps[1].Seq != 2 || !snaps[1].Partial {
					t.Fatalf("Hub snapshots did not arrive complete then partial: %+v", snaps)
				}
				<-olderDone
				releaseOlder()
				synctest.Wait()

				select {
				case got := <-originalDone:
					t.Fatalf("a stale snapshot ended the original prepared call before the owner answered: %+v, %v", got.out, got.err)
				default:
				}
				if _, ok := ft.s.pendingIx(id); !ok {
					t.Fatal("a stale snapshot removed the still-unanswered owner card")
				}
				if got := applies.Load(); got != 0 {
					t.Fatalf("a stale snapshot applied the operation %d times", got)
				}

				allow := true
				if err := ft.s.resolve(id, proto.Resolution{Allow: &allow}); err != nil {
					t.Fatalf("the owner's fresh Allow was rejected after a stale snapshot: %v", err)
				}
				got := awaitPreparedTest(t, originalDone)
				if got.err != nil || got.out.Clarifying || got.out.Text != "setting applied" {
					t.Fatalf("original prepared call after owner Allow = %+v, %v", got.out, got.err)
				}
				select {
				case duplicate := <-originalDone:
					t.Fatalf("owner Allow returned the original prepared call twice: %+v", duplicate)
				default:
				}
				synctest.Wait()
				if got := applies.Load(); got != 1 {
					t.Fatalf("owner Allow applied %d times, want exactly one", got)
				}
				ft.waitPending(0)
			})
		})
	}
}

func TestApprovalSnapshotOrderConcurrentPublishersAllowOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		preparedTestConversation(ft)
		const id = "ix_concurrent_snapshot_publishers"
		var applies atomic.Int32
		originalDone := startPreparedInteraction(t, ft, proto.Interaction{
			ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission,
			ToolName: "persona_settings", Summary: "Change the example setting",
			ExpiresAt: time.Now().Add(time.Hour),
		}, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) {
			applies.Add(1)
			return "setting applied", nil
		}})

		const publisherCount = 16
		start := make(chan struct{})
		var publishers sync.WaitGroup
		publishers.Add(publisherCount)
		for range publisherCount {
			go func() {
				defer publishers.Done()
				<-start
				ft.s.publish(context.Background())
			}()
		}
		close(start)
		publishers.Wait()
		synctest.Wait()

		select {
		case got := <-originalDone:
			t.Fatalf("concurrent current snapshots ended the unanswered prepared call: %+v, %v", got.out, got.err)
		default:
		}
		allow := true
		if err := ft.s.resolve(id, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatalf("owner Allow after concurrent publishers: %v", err)
		}
		got := awaitPreparedTest(t, originalDone)
		if got.err != nil || got.out.Clarifying || got.out.Text != "setting applied" {
			t.Fatalf("original prepared call = %+v, %v", got.out, got.err)
		}
		synctest.Wait()
		if got := applies.Load(); got != 1 {
			t.Fatalf("concurrent publishers made owner Allow apply %d times, want exactly one", got)
		}
		ft.waitPending(0)
	})
}
