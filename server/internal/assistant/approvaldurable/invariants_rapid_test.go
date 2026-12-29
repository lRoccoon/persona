package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidCompositeOneShotBookStateMachine verifies single-use, capacity, expiry,
// and post-consume scope recheck invariants under randomized command sequences.
func TestRapidCompositeOneShotBookStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var book CompositeOneShotBook
		now := time.Unix(1_700_000_000, 0).UTC()
		todos := []string{"td_1", "td_2", "td_3", "td_4"}
		texts := []string{"alpha", "beta", "gamma"}
		targets := []string{"oc_group_1", "oc_group_2"}

		consumedIDs := map[string]int{}
		nextSeq := 0
		steps := rapid.IntRange(1, 25).Draw(t, "steps")
		for step := 0; step < steps; step++ {
			switch rapid.IntRange(0, 4).Draw(t, "op") {
			case 0: // Advance clock
				now = now.Add(time.Duration(rapid.Int64Range(0, 20).Draw(t, "advanceMin")) * time.Minute)
			case 1: // Issue valid, expired, or empty-ID grant
				nextSeq++
				todo := rapid.SampledFrom(todos).Draw(t, "todo")
				target := rapid.SampledFrom(targets).Draw(t, "target")
				text := rapid.SampledFrom(texts).Draw(t, "text")
				ttlMin := rapid.Int64Range(-10, 40).Draw(t, "ttlMin")
				id := fmt.Sprintf("cos_%d", nextSeq)
				if rapid.IntRange(0, 7).Draw(t, "emptyID") == 0 {
					id = ""
				}
				g := oneShotGrant{
					ID: id, TodoID: todo, Channel: "larkcli", Identity: "bot",
					Target: target, PayloadHash: text,
					IssuedAt: now, ExpiresAt: now.Add(time.Duration(ttlMin) * time.Minute),
				}
				stored := book.issue(g, now)
				if (id == "" || ttlMin <= 0) && stored.ID != "" {
					t.Fatalf("step %d: invalid/expired grant stored: %+v", step, stored)
				}
			case 2: // MatchScoped with optional post-consume scope flip
				target := rapid.SampledFrom(targets).Draw(t, "target")
				text := rapid.SampledFrom(texts).Draw(t, "text")
				consume := rapid.Bool().Draw(t, "consume")
				preActive := rapid.Bool().Draw(t, "preActive")
				preInScope := rapid.Bool().Draw(t, "preInScope")
				postActive := rapid.Bool().Draw(t, "postActive")
				postInScope := rapid.Bool().Draw(t, "postInScope")

				// Distinct tasks can authorize the same destination and body.
				// Each candidate gets its own first check before consumption.
				checks := map[string]int{}
				scope := func(todo, _, _, _ string) (bool, bool) {
					checks[todo]++
					if checks[todo] == 1 {
						return preActive, preInScope
					}
					return postActive, postInScope
				}
				got, ok := book.MatchScoped(now, "larkcli", "bot", target, text, scope, consume)
				if ok {
					want := 1
					if consume {
						want++
					}
					if checks[got.TodoID] != want {
						t.Fatalf("step %d: task %q checked %d times, want %d", step, got.TodoID, checks[got.TodoID], want)
					}
					if !preActive || !preInScope {
						t.Fatalf("step %d: authorized despite pre-scope (%v, %v)", step, preActive, preInScope)
					}
					if consume {
						if !postActive || !postInScope {
							t.Fatalf("step %d: authorized despite post-consume scope (%v, %v)", step, postActive, postInScope)
						}
						if !now.Before(got.ExpiresAt) {
							t.Fatalf("step %d: consumed expired grant %+v at %v", step, got, now)
						}
						consumedIDs[got.ID]++
						if consumedIDs[got.ID] > 1 {
							t.Fatalf("step %d: grant %q consumed %d times", step, got.ID, consumedIDs[got.ID])
						}
					}
				}
			case 3: // Direct ConsumeCandidate
				target := rapid.SampledFrom(targets).Draw(t, "target")
				text := rapid.SampledFrom(texts).Draw(t, "text")
				cands := book.Candidates(now, "larkcli", "bot", target, text)
				if len(cands) > 0 {
					pick := cands[rapid.IntRange(0, len(cands)-1).Draw(t, "candIdx")]
					if got, ok := book.ConsumeCandidate(pick.ID, now, "larkcli", "bot", target, text); ok {
						if !now.Before(got.ExpiresAt) {
							t.Fatalf("step %d: ConsumeCandidate accepted expired grant %+v", step, got)
						}
						consumedIDs[got.ID]++
						if consumedIDs[got.ID] > 1 {
							t.Fatalf("step %d: grant %q consumed %d times", step, got.ID, consumedIDs[got.ID])
						}
					}
				}
			case 4: // RevokeTodo
				book.RevokeTodo(rapid.SampledFrom(todos).Draw(t, "revokeTodo"))
			}

			book.mu.Lock()
			size := len(book.grants)
			book.mu.Unlock()
			if size > CompositeOneShotMaxGrants {
				t.Fatalf("step %d: grant book size %d exceeded cap %d", step, size, CompositeOneShotMaxGrants)
			}
		}
	})
}

// TestRapidJournalBookPersistenceAtomicity checks that failed durable writes never
// leave mutated or dirty state in memory across JournalBook transitions.
func TestRapidJournalBookPersistenceAtomicity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		st := &grantMemStore{}
		b := &JournalBook{}
		if err := b.Load(ctx, st); err != nil {
			t.Fatal(err)
		}
		base := time.Unix(1_700_000_000, 0).UTC()
		ids := []string{"ix_1", "ix_2", "ix_3"}

		steps := rapid.IntRange(1, 20).Draw(t, "steps")
		for step := 0; step < steps; step++ {
			id := rapid.SampledFrom(ids).Draw(t, "id")
			createdAt := base.Add(time.Duration(rapid.IntRange(0, 2).Draw(t, "occ")) * time.Minute)
			ix := proto.Interaction{
				ID: id, MachineID: "mac", SessionID: "s1",
				Kind: proto.IxPermission, ToolName: "persona_settings",
				CreatedAt: createdAt, ExpiresAt: createdAt.Add(time.Hour),
			}
			failMode := rapid.IntRange(0, 2).Draw(t, "failMode")
			switch failMode {
			case 0:
				st.putErr = nil
			case 1:
				st.putErr = errors.New("transient store failure")
			case 2:
				st.putErr = db.ErrWriterLeaseLost
			}

			beforeList := slices.Clone(b.List())
			beforeHandled := b.Handled(id)
			putsBefore := st.puts

			switch rapid.IntRange(0, 4).Draw(t, "transition") {
			case 0: // Start
				err := b.Start(ctx, st, ix, createdAt, "", createdAt.Add(time.Hour))
				if err != nil && !reflect.DeepEqual(b.List(), beforeList) {
					t.Fatalf("step %d: failed Start mutated memory list:\nbefore=%+v\nafter=%+v", step, beforeList, b.List())
				}
			case 1: // Applying
				err := b.Applying(ctx, st, ix, createdAt, "")
				if err != nil && !reflect.DeepEqual(b.List(), beforeList) {
					t.Fatalf("step %d: failed Applying mutated memory list:\nbefore=%+v\nafter=%+v", step, beforeList, b.List())
				}
			case 2: // Finalized
				if len(beforeList) > 0 {
					entry := beforeList[rapid.IntRange(0, len(beforeList)-1).Draw(t, "idx")]
					err := b.Finalized(ctx, st, entry)
					if err != nil && !reflect.DeepEqual(b.List(), beforeList) {
						t.Fatalf("step %d: failed Finalized mutated memory list:\nbefore=%+v\nafter=%+v", step, beforeList, b.List())
					}
				}
			case 3: // AdoptRecoveredTerminal
				if len(beforeList) > 0 {
					entry := beforeList[rapid.IntRange(0, len(beforeList)-1).Draw(t, "idx")]
					_, err := b.AdoptRecoveredTerminal(ctx, st, entry, ix, "denied", nil)
					if err != nil && !reflect.DeepEqual(b.List(), beforeList) {
						t.Fatalf("step %d: failed AdoptRecoveredTerminal mutated memory list:\nbefore=%+v\nafter=%+v", step, beforeList, b.List())
					}
				}
			case 4: // Finished
				_, err := b.Finished(ctx, st, ix, createdAt, "", "resolved", "ok", true)
				if errors.Is(err, db.ErrWriterLeaseLost) {
					if !reflect.DeepEqual(b.List(), beforeList) || b.Handled(id) != beforeHandled {
						t.Fatalf("step %d: lease-lost Finished mutated memory state", step)
					}
				}
			}

			if st.puts > putsBefore {
				// On any committed save, reloading from store matches durable length.
				var reloaded JournalBook
				if err := reloaded.Load(ctx, st); err != nil {
					t.Fatalf("step %d: reload failed: %v", step, err)
				}
				if len(reloaded.List()) != len(b.List()) {
					t.Fatalf("step %d: stored len %d != memory len %d", step, len(reloaded.List()), len(b.List()))
				}
			}
		}
	})
}

// TestRapidWakeKeyCollisionFreedomAndMalformedFactSafety checks collision freedom
// of CanonicalTargetKeyForWake across arbitrary pipe-containing tokens, order
// independence, and fail-closed parsing of malformed SendFact LetThrough payloads.
func TestRapidWakeKeyCollisionFreedomAndMalformedFactSafety(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tokGen := rapid.StringMatching(`[a-z0-9|_-]{1,12}`)
		kinds := []connectorwire.TargetKind{
			connectorwire.TargetKindGroup,
			connectorwire.TargetKindUserP2P,
			connectorwire.TargetKindBotP2P,
		}
		k1 := NewTargetKey(
			tokGen.Draw(t, "acct1"),
			rapid.SampledFrom(kinds).Draw(t, "kind1"),
			tokGen.Draw(t, "conn1"),
			tokGen.Draw(t, "tgt1"),
			"",
		)
		k2 := NewTargetKey(
			tokGen.Draw(t, "acct2"),
			rapid.SampledFrom(kinds).Draw(t, "kind2"),
			tokGen.Draw(t, "conn2"),
			tokGen.Draw(t, "tgt2"),
			"",
		)
		w1 := CanonicalTargetKeyForWake([]TargetKey{k1})
		w2 := CanonicalTargetKeyForWake([]TargetKey{k2})
		if k1 != k2 && w1 == w2 {
			t.Fatalf("distinct target keys %+v and %+v collided on wake key %q", k1, k2, w1)
		}
		// Order independence.
		ab := CanonicalTargetKeyForWake([]TargetKey{k1, k2})
		ba := CanonicalTargetKeyForWake([]TargetKey{k2, k1})
		if ab != ba {
			t.Fatalf("wake key depended on peer order: %q != %q", ab, ba)
		}
		// Adding a default-account peer never shifts a non-default canonical key.
		if k1.AccountScope() != "default" {
			defPeer := NewTargetKey("default", k1.Kind(), "aaa", "000", "")
			if got := CanonicalTargetKeyForWake([]TargetKey{defPeer, k1}); got != w1 {
				t.Fatalf("default peer altered non-default wake key: got %q, want %q", got, w1)
			}
		}

		// Malformed non-object JSON in LetThrough always fails closed to outcome_unknown.
		badRaw := rapid.SampledFrom([]string{
			`{"outcome":"sent"`,
			`[1,2,3]`,
			`"sent"`,
			`true`,
			`42`,
			`{bad`,
		}).Draw(t, "badJSON")
		fact := SendFactFromRow(connectorwire.SentAsUser{
			ID:         1,
			SettledSeq: 1,
			Connector:  "lark",
			LetThrough: json.RawMessage(badRaw),
		})
		if fact.Outcome() != connectorwire.SendFactOutcomeOutcomeUnknown || fact.Delivered() {
			t.Fatalf("malformed LetThrough %q classified as %q (delivered=%v)", badRaw, fact.Outcome(), fact.Delivered())
		}
	})
}

// TestRapidDetachedGrantBookExpiryAndSingleConsume verifies single-consume, expiry
// replacement on Put, and non-blocking skip over older non-approved grants.
func TestRapidDetachedGrantBookExpiryAndSingleConsume(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		st := &grantMemStore{}
		b := &DetachedGrantBook{}
		now := time.Now().UTC()

		nExpired := rapid.IntRange(0, 3).Draw(t, "nExpired")
		nBlocked := rapid.IntRange(0, 3).Draw(t, "nBlocked")
		nApproved := rapid.IntRange(0, 3).Draw(t, "nApproved")

		journalStatus := map[string]string{}
		seq := 0
		baseIx := detachedGrantCard("ix_base")
		for i := 0; i < nExpired; i++ {
			seq++
			ix := baseIx
			ix.ID = fmt.Sprintf("ix_exp_%d", seq)
			if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
				t.Fatal(err)
			}
			b.Lock()
			g := b.grants[ix.ID]
			g.CreatedAt = now.Add(-48 * time.Hour)
			g.ExpiresAt = now.Add(-24 * time.Hour)
			b.grants[ix.ID] = g
			b.Unlock()
			journalStatus[ix.ID] = "approved"
		}
		for i := 0; i < nBlocked; i++ {
			seq++
			ix := baseIx
			ix.ID = fmt.Sprintf("ix_blk_%d", seq)
			if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
				t.Fatal(err)
			}
			b.Lock()
			g := b.grants[ix.ID]
			g.CreatedAt = now.Add(-time.Duration(10-i) * time.Minute)
			b.grants[ix.ID] = g
			b.Unlock()
			journalStatus[ix.ID] = rapid.SampledFrom([]string{"denied", "failed", "cancelled"}).Draw(t, "blkStatus")
		}
		for i := 0; i < nApproved; i++ {
			seq++
			ix := baseIx
			ix.ID = fmt.Sprintf("ix_ok_%d", seq)
			if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
				t.Fatal(err)
			}
			journalStatus[ix.ID] = "approved"
		}

		lookup := func(_ context.Context, id, _ string, _ time.Time) (string, string, bool, bool, error) {
			status, ok := journalStatus[id]
			if !ok {
				return "", "", false, false, nil
			}
			return status, "recorded", true, true, nil
		}
		retry := baseIx
		retry.ID = "ix_retry"

		consumed := map[string]bool{}
		for i := 0; i < nApproved; i++ {
			res, ok, err := b.Consume(ctx, st, retry, lookup, func(context.Context, string, string, func(string, time.Time) bool) {})
			if err != nil || !ok || res.Allow == nil || !*res.Allow {
				t.Fatalf("attempt %d/%d: Consume = (res=%+v, ok=%v, err=%v), want Allow", i+1, nApproved, res, ok, err)
			}
			if consumed[res.ApprovalID] {
				t.Fatalf("grant %q consumed more than once", res.ApprovalID)
			}
			consumed[res.ApprovalID] = true
		}

		// After all approved grants are spent, no further Allow can ever be issued.
		res, ok, err := b.Consume(ctx, st, retry, lookup, func(context.Context, string, string, func(string, time.Time) bool) {})
		if err != nil {
			t.Fatalf("post-exhaustion Consume err = %v", err)
		}
		if ok && res.Allow != nil && *res.Allow {
			t.Fatalf("post-exhaustion Consume unexpectedly allowed %+v", res)
		}
		if nBlocked > 0 && (!ok || !res.Dismiss) {
			t.Fatalf("with remaining blocked grants, expected fail-closed Dismiss, got ok=%v res=%+v", ok, res)
		}
		if nBlocked == 0 && ok {
			t.Fatalf("with no remaining unexpired grants, expected ok=false, got res=%+v", res)
		}
	})
}

func TestRapidGrantCannotRetryRefusalOrUnknown(t *testing.T) {
	ctx := t.Context()
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"standing_authorization", "composite_one_shot"}).Draw(rt, "grant")
		source := rapid.StringMatching(`[a-z][a-z0-9]{1,15}`).Draw(rt, "source")
		sendID := rapid.StringMatching(`[a-z0-9]{4,20}`).Draw(rt, "request")
		outcome := rapid.SampledFrom([]connectorwire.SendFactOutcome{connectorwire.SendFactOutcomeOutcomeUnknown, connectorwire.SendFactOutcomeRefused}).Draw(rt, "outcome")
		h := newFakeHost(t)
		h.SetStore(newSendFactMemStore())
		c := New(h)
		attempts := 0
		for _, route := range []string{source, "peer", source} {
			req := NewAuditedSendRequest(route, "oc_group", "body", "body", sendID, 4000, nil).
				WithApproval("", "approval", kind, "", "assistant_message", "bot", "box", "session", "", "", route+":bot", "", "", "", "", "", false).
				WithHooks(nil, nil, errors.New("unrecorded"), ErrAlreadyAttempted, nil)
			_, err := c.ExecuteAuditedSend(ctx, req, func(string) (AuditedSendSettlement, error) {
				attempts++
				return NewAuditedSendSettlement(false, "", "", nil, string(outcome), false), errors.New("transport stopped")
			})
			if err == nil || attempts != 1 {
				rt.Fatalf("%s: attempts %d, error %v", route, attempts, err)
			}
		}
	})
}
