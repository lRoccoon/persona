package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func reactionFixture(t *testing.T, n int) (*DB, ConversationPage, ReactionWrite) {
	t.Helper()
	d, _ := historyDB(t)
	p := ConversationPage{MachineID: "m", SessionID: "s", History: "h", ThroughSeq: n, Tail: true}
	for i := 1; i <= n; i++ {
		it := historyItem(fmt.Sprintf("line%d#0", i), i, "test")
		it.SourceFingerprint = "0123456789abcdef0123456789abcdef"
		p.Items = append(p.Items, it)
	}
	if err := d.PutConversationPage(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := d.AdoptConversation(t.Context(), "m", "s", "seg", "test", "h"); err != nil {
		t.Fatal(err)
	}
	p.ExpectedHistory = "h"
	return d, p, ReactionWrite{ReactionChange: ReactionChange{History: "h", ItemID: p.Items[0].ID, OpID: "put", Key: "ok", Fingerprint: p.Items[0].SourceFingerprint, Expected: new(int64)}}
}

func mustReact(t *testing.T, d *DB, w ReactionWrite) ReactionResult {
	t.Helper()
	out, err := d.WriteReaction(t.Context(), "m", "s", w)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func reactionSQL(t *testing.T, d *DB, sql string, args ...any) {
	t.Helper()
	if _, err := d.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestReactionWriteReplayAndConcurrentSlots(t *testing.T) {
	d, _, w := reactionFixture(t, 1)
	ctx := t.Context()
	var wg sync.WaitGroup
	results := make(chan ReactionResult, 8)
	for range 8 {
		wg.Go(func() {
			r, err := d.WriteReaction(ctx, "m", "s", w)
			if err != nil {
				t.Error(err)
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	first := 0
	for r := range results {
		if !r.Replayed {
			first++
		}
		if r.Revision != 1 || r.Base != 0 || !r.Changed {
			t.Errorf("result %+v", r)
		}
	}
	if first != 1 {
		t.Fatalf("originals %d", first)
	}
	w.Expected = new(int64(1))
	if _, err := d.WriteReaction(ctx, "m", "s", w); !errors.Is(err, ErrReactionConflict) {
		t.Fatal("hash did not bind version", err)
	}
	w.OpID = "same"
	if r := mustReact(t, d, w); r.Changed || r.Revision != 1 {
		t.Fatal(r)
	}
	w.OpID = "remove"
	w.Remove = true
	w.Key = "no"
	if _, err := d.WriteReaction(ctx, "m", "s", w); !errors.Is(err, ErrReactionConflict) {
		t.Fatal("wrong key", err)
	}
	w.Key = "ok"
	reactionSQL(t, d, `UPDATE assistant_message_reactions SET fingerprint='incorrect'`)
	if _, err := d.WriteReaction(ctx, "m", "s", w); !errors.Is(err, ErrReactionConflict) {
		t.Fatal("stored fingerprint", err)
	}
	reactionSQL(t, d, `UPDATE assistant_message_reactions SET fingerprint=$1`, w.Fingerprint)
	if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_message_reactions SELECT * FROM assistant_message_reactions`); err == nil {
		t.Fatal("duplicate actor")
	}
	mustReact(t, d, w)
	l, err := d.ClaimReaction(ctx, "auto", "", "", false)
	if err != nil || l.Token != "" {
		t.Fatal(l, err)
	}
}

func TestReactionSnapshotAndHistoryInvalidation(t *testing.T) {
	d, p, w := reactionFixture(t, reactionPageSize+1)
	ctx := t.Context()
	for _, it := range p.Items {
		w.ItemID = it.ID
		w.OpID = it.ID
		mustReact(t, d, w)
	}
	page, err := d.Reactions(ctx, "m", "s", "", nil)
	if err != nil || len(page.Items) != 100 || page.Next == "" {
		t.Fatal(page.Next, err)
	}
	last, err := d.Reactions(ctx, "m", "s", page.Next, nil)
	if err != nil || len(last.Items) != 1 || last.Revision != page.Revision {
		t.Fatal(last, err)
	}
	p.Items[len(p.Items)-1].Text = "replaced"
	if err = d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Reactions(ctx, "m", "s", page.Next, nil); !errors.Is(err, ErrStaleSnapshot) {
		t.Fatal(err)
	}
	window, err := d.Reactions(ctx, "m", "s", "", []string{w.ItemID})
	if err != nil || len(window.Items) != 0 || window.Revision != page.Revision+1 {
		t.Fatal(window, err)
	}
	if r := mustReact(t, d, w); r.Replayed {
		t.Fatal("obsolete receipt")
	}
	p.Items = p.Items[:1]
	if err = d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 1, 1, 1, 0)
	if err = d.ObserveConversationSource(ctx, "m", "s", "replacement"); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 0, 0, 0, 0)
	if _, err = d.WriteReaction(ctx, "m", "s", w); !errors.Is(err, ErrReactionConflict) {
		t.Fatal(err)
	}
}

func checkReactionRows(t *testing.T, d *DB, slots, ops, pending, sent int) {
	t.Helper()
	for table, want := range map[string]int{"assistant_message_reactions": slots, "assistant_message_reaction_ops WHERE op_id<>''": ops, "assistant_message_reaction_deliveries": pending, "assistant_message_reaction_turns": sent} {
		var n int
		if err := d.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s %d want %d: %v", table, n, want, err)
		}
	}
}

func TestReactionDeleteFence(t *testing.T) {
	d, _, w := reactionFixture(t, 1)
	ctx := t.Context()
	for range 5 {
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := d.WriteReaction(ctx, "m", "s", w); err != nil && !errors.Is(err, ErrConversationDeleted) {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := d.PutConversationDeletion(ctx, "m", "s", json.RawMessage(`{"session_id":"s"}`)); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		checkReactionRows(t, d, 0, 0, 0, 0)
	}
}

func TestReactionWakeModeMatrix(t *testing.T) {
	d, _, w := reactionFixture(t, 1)
	ctx := t.Context()
	for _, mode := range []string{"auto", "negative_only", "context_only"} {
		for _, key := range []string{"no", "minus1", "thumbs_down", "ok"} {
			for _, owner := range []bool{false, true} {
				w.Key = key
				w.OpID = fmt.Sprint(mode, key, owner)
				r := mustReact(t, d, w)
				l, err := d.ClaimReaction(ctx, mode, "m", "s", owner)
				if err != nil || l.Token != "" {
					t.Fatal("debounce", l, err)
				}
				reactionSQL(t, d, `UPDATE assistant_message_reaction_deliveries SET not_before=now()`)
				l, err = d.ClaimReaction(ctx, mode, "m", "s", owner)
				idle := mode == "auto" || mode == "negative_only" && key != "ok"
				if err != nil || (l.Token != "") != (idle != owner) {
					t.Fatal(mode, key, owner, l, err)
				}
				del := w
				del.OpID += "delete"
				del.Remove = true
				del.Expected = &r.Revision
				mustReact(t, d, del)
				if l.Token != "" && !errors.Is(d.StartReaction(ctx, l, "late", "", ""), ErrReactionConflict) {
					t.Fatal("removed claim sent")
				}
			}
		}
	}
	w.Assistant = true
	w.OpID = "assistant"
	mustReact(t, d, w)
	checkReactionRows(t, d, 1, 49, 0, 0)
}

func TestReactionWakeDeliveryAndSilentRecovery(t *testing.T) {
	d, _, w := reactionFixture(t, 1)
	ctx := t.Context()
	send := func(id string) {
		r := mustReact(t, d, w)
		w.Expected = &r.Revision
		reactionSQL(t, d, `UPDATE assistant_message_reaction_deliveries SET not_before=now()`)
		old, err := d.ClaimReaction(ctx, "auto", "", "", false)
		if err != nil || old.Token == "" {
			t.Fatal(err)
		}
		other, err := d.ClaimReaction(ctx, "auto", "", "", false)
		if err != nil || other.Token != "" {
			t.Fatal(other, err)
		}
		reactionSQL(t, d, `UPDATE assistant_message_reaction_deliveries SET claim_until=now()`)
		l, err := d.ClaimReaction(ctx, "auto", "", "", false)
		if err != nil || l.Token == old.Token {
			t.Fatal(err)
		}
		if !errors.Is(d.StartReaction(ctx, old, id, "body", ""), ErrReactionConflict) {
			t.Fatal("expired lease")
		}
		if err = d.StartReaction(ctx, l, id, "body", ""); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(d.StartReaction(ctx, l, id, "body", ""), ErrReactionConflict) {
			t.Fatal("double send")
		}
	}
	send("one")
	w.Key = "no"
	w.OpID = "switch"
	send("two")
	checkReactionRows(t, d, 1, 2, 0, 2)
	close := ReactionWrite{Assistant: true, Silent: true, VerifiedTurn: true, ReactionID: "one"}
	close.OpID = "old"
	if mustReact(t, d, close).Disposition != "" {
		t.Fatal("superseded")
	}
	close.OpID = "new"
	close.ReactionID = "two"
	if r := mustReact(t, d, close); r.Disposition != "silent" || r.ReactionID != "two" {
		t.Fatal(r)
	}
	w.Key = "yes"
	w.OpID = "again"
	send("three")
	if err := d.PromoteReaction(ctx, "m", "s"); err != nil {
		t.Fatal(err)
	}
	close.OpID = "mixed"
	close.ReactionID = "three"
	if mustReact(t, d, close).Disposition != "" {
		t.Fatal("promoted")
	}
	if err := d.PutConversationDeletion(ctx, "m", "s", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 0, 0, 0, 0)
}

func TestReactionLogicalClearRollbackAndSegmentPrefix(t *testing.T) {
	for _, clear := range []bool{true, false} {
		t.Run(fmt.Sprint("clear=", clear), func(t *testing.T) {
			d, _ := historyDB(t)
			ctx := t.Context()
			op := prepareLogicalSwitch(t, d)
			m, s := "root-machine", "root-chat"
			it := historyItem("line1#0", 1, "hello")
			it.SourceFingerprint = "0123456789abcdef0123456789abcdef"
			page := ConversationPage{MachineID: m, SessionID: s, History: "source-one", ThroughSeq: 1, Items: []proto.Item{it}}
			if err := d.PutConversationPage(ctx, page); err != nil {
				t.Fatal(err)
			}
			w := ReactionWrite{ReactionChange: ReactionChange{History: "source-one", ItemID: it.ID, OpID: "first", Key: "ok", Fingerprint: it.SourceFingerprint, Expected: new(int64)}}
			if _, err := d.WriteReaction(ctx, m, s, w); err != nil {
				t.Fatal(err)
			}
			if clear {
				reactionSQL(t, d, `UPDATE conversation_switches SET request=convert_to('{"direction_clear":{}}','UTF8')`)
				if err := d.ActivateClearedConversationSegment(ctx, m, s, op.OperationID, 1, 100); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := d.ActivateConversationSegment(ctx, m, s, op.OperationID, 1); err != nil {
					t.Fatal(err)
				}
				page.MachineID, page.SessionID, page.History = "target-machine", "target-chat", "source-two"
				if err := d.PutConversationPage(ctx, page); err != nil {
					t.Fatal(err)
				}
				w.OpID = "second"
				w.ItemID = proto.SegmentItemID("second", it.ID)
				if _, err := d.WriteReaction(ctx, m, s, w); !errors.Is(err, ErrReactionConflict) {
					t.Fatal("unscoped fingerprint accepted", err)
				}
				w.Fingerprint = proto.SegmentItemID("second", it.SourceFingerprint)
				if _, err := d.WriteReaction(ctx, m, s, w); err != nil {
					t.Fatal(err)
				}
				checkReactionRows(t, d, 2, 2, 2, 0)
				if err := d.ResolveConversationSwitch(ctx, m, s, op.OperationID, "rejected", "policy"); err != nil {
					t.Fatal(err)
				}
			}
			checkReactionRows(t, d, 0, 0, 0, 0)
			if _, err := d.WriteReaction(ctx, m, s, w); !errors.Is(err, ErrReactionConflict) {
				t.Fatal("obsolete write", err)
			}
		})
	}
}

func TestReactionPhysicalRewriteLockFence(t *testing.T) {
	d, p, w := reactionFixture(t, 1)
	ctx := t.Context()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT FROM conversation_histories WHERE machine_id='m' AND session_id='s' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	blocked, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err = d.WriteReaction(blocked, "m", "s", w); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("physical write fence: %v", err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	mustReact(t, d, w)
	p.History = "replaced"
	if err = d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 0, 0, 0, 0)
	if _, err = d.WriteReaction(ctx, "m", "s", w); !errors.Is(err, ErrReactionConflict) {
		t.Fatal(err)
	}
}

func TestReactionRefusalRecoveryAndInvalidation(t *testing.T) {
	d, p, w := reactionFixture(t, 1)
	ctx := t.Context()
	mustReact(t, d, w)
	claim := func() ReactionLease {
		reactionSQL(t, d, `UPDATE assistant_message_reaction_deliveries SET not_before=now()`)
		l, err := d.ClaimReaction(ctx, "context_only", "m", "s", true)
		if err != nil || l.Token == "" {
			t.Fatal(l, err)
		}
		return l
	}
	if err := d.StartReaction(ctx, claim(), "a", "first", "owner1"); err != nil {
		t.Fatal(err)
	}
	if err := d.ReactionNotSent(ctx, "m", "s", "", "owner1"); err != nil {
		t.Fatal(err)
	}
	if err := d.StartReaction(ctx, claim(), "b", "second", "owner2"); err != nil {
		t.Fatal(err)
	}
	body, err := d.ReactionCarry(ctx, "m", "s", "owner2")
	if err != nil || body != "second" {
		t.Fatal(body, err)
	}
	reactionSQL(t, d, `UPDATE assistant_message_reaction_turns SET checked_at=now()-interval '1 minute'`)
	out, err := d.UnconfirmedReactions(ctx)
	if err != nil || len(out) != 1 || out[0].OnceID != "b" {
		t.Fatal(out, err)
	}
	if err = d.ConfirmReaction(ctx, "m", "s", "", "owner2"); err != nil {
		t.Fatal(err)
	}
	if err = d.ReactionNotSent(ctx, "m", "s", "", "owner2"); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 1, 1, 0, 1)
	reactionSQL(t, d, `UPDATE assistant_message_reaction_ops SET expires_at=now() WHERE op_id<>''`)
	if err = d.ExpireReactionReceipts(ctx); err != nil {
		t.Fatal(err)
	}
	checkReactionRows(t, d, 1, 0, 0, 1)
	p.Items[0].Text = "edited"
	if err = d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	notices, err := d.ReactionInvalidations(ctx)
	if err != nil || len(notices) != 1 || notices[0].Revision != 2 || notices[0].History != "h" {
		t.Fatal(notices, err)
	}
	if again, err := d.ReactionInvalidations(ctx); err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
}

// Block the page SELECT after it has read the watermark, then publish a second
// version. A READ COMMITTED implementation would return mismatched versions.
func TestReactionSnapshotDuringConcurrentCommit(t *testing.T) {
	d, _, w := reactionFixture(t, 1)
	mustReact(t, d, w)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err = tx.Exec(ctx, "LOCK TABLE assistant_message_reactions IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		page ReactionPage
		err  error
	}
	done := make(chan result, 1)
	go func() {
		page, err := d.Reactions(ctx, "m", "s", "", nil)
		done <- result{page, err}
	}()
	for {
		var waiting bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE relation='assistant_message_reactions'::regclass
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database()) AND NOT granted AND mode='AccessShareLock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case early := <-done:
			t.Fatal("page did not wait for the writer", early)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE assistant_message_reaction_ops SET revision=2 WHERE op_id='';
		UPDATE assistant_message_reactions SET revision=2, reaction_key='no'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	old := <-done
	if old.err != nil || old.page.Revision != 1 || len(old.page.Items) != 1 || old.page.Items[0].Revision != 1 || old.page.Items[0].Key != "ok" {
		t.Fatal(old)
	}
	fresh, err := d.Reactions(ctx, "m", "s", "", nil)
	if err != nil || fresh.Revision != 2 || len(fresh.Items) != 1 || fresh.Items[0].Revision != 2 || fresh.Items[0].Key != "no" {
		t.Fatal(fresh, err)
	}
}
