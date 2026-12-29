package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUserDirectRefusalDoesNotEraseRecoveryUnknownClaim(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)

	unknownErr := errors.New("uncertain direct send")
	const claimKey = "inbox:send-ud-race"
	req := NewAuditedSendRequest("larkcli", "oc_group", "Update", "Update", "send-ud-race", 4000, nil).
		WithApproval(
			"obe_00000000000000000000000000009001", "appr-ud", "user_direct", "inbox_suggestion", "inbox_reply",
			"user", "mac-1", "sess-1", "", "", "larkcli:user", "", "", "", "", "", false,
		).
		WithScope("1", connectorwire.TargetKindGroup, "", "item-1", 1).
		WithHooks(nil, nil, errors.New("unrecorded"), ErrAlreadyAttempted, func() error { return unknownErr })

	_, err := comp.ExecuteAuditedSend(t.Context(), req, func(string) (AuditedSendSettlement, error) {
		st.mu.Lock()
		rowID := st.rows[0].ID
		st.mu.Unlock()
		if _, changed, recErr := st.ReconcilePendingSentAsUser(t.Context(), rowID, claimKey); recErr != nil || !changed {
			t.Fatalf("ReconcilePendingSentAsUser: changed=%v err=%v", changed, recErr)
		}
		return NewAuditedSendSettlement(false, "", "", nil, string(connectorwire.SendFactOutcomeRefused), true), errors.New("refused")
	})
	if !errors.Is(err, unknownErr) {
		t.Fatalf("ExecuteAuditedSend err = %v, want %v", err, unknownErr)
	}
	st.mu.Lock()
	gotClaim := st.claims[claimKey]
	st.mu.Unlock()
	if gotClaim != db.SendStateUnknown {
		t.Fatalf("sent_messages claim state = %q, want %q (must not erase recovery unknown claim)", gotClaim, db.SendStateUnknown)
	}
}

func TestSendFactFromRowMalformedLetThroughFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
	}{
		{"truncated object", json.RawMessage(`{"outcome":"pending`)},
		{"array instead of object", json.RawMessage(`["sent"]`)},
		{"bare string", json.RawMessage(`"sent"`)},
		{"bare number", json.RawMessage(`123`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := SendFactFromRow(connectorwire.SentAsUser{
				ID:         55,
				SettledSeq: 55,
				Connector:  "lark",
				LetThrough: tc.raw,
			})
			if f.Outcome() != connectorwire.SendFactOutcomeOutcomeUnknown || f.Delivered() {
				t.Fatalf("malformed LetThrough %s -> outcome=%q delivered=%v, want outcome_unknown / false",
					tc.raw, f.Outcome(), f.Delivered())
			}
		})
	}
	// Legacy empty or valid JSON without outcome stays compatible.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{}`)} {
		if f := SendFactFromRow(connectorwire.SentAsUser{ID: 56, LetThrough: raw}); f.Outcome() != connectorwire.SendFactOutcomeSent || !f.Delivered() {
			t.Fatalf("legacy LetThrough %q -> outcome=%q delivered=%v, want sent / true", raw, f.Outcome(), f.Delivered())
		}
	}
}

type nonAtomicReconcileStore struct {
	*platformtest.MemStore
	rows       []db.SentAsUser
	sendState  error
	settledIDs []int64
}

func (s *nonAtomicReconcileStore) PendingSentAsUsers(_ context.Context, _ int) ([]db.SentAsUser, error) {
	return slices.Clone(s.rows), nil
}

func (s *nonAtomicReconcileStore) SetSentAsUserSettlementSeq(_ context.Context, id int64, _, _, _ string, _ map[string]string) (int64, bool, error) {
	s.settledIDs = append(s.settledIDs, id)
	return id, true, nil
}

func (s *nonAtomicReconcileStore) SendState(_ context.Context, _ string) (string, error) {
	return "", s.sendState
}

func (s *nonAtomicReconcileStore) SettleSend(_ context.Context, _, _ string) error { return nil }

func TestReconcileInterruptedSendsSkipsRowWhenSendStateFails(t *testing.T) {
	h := newFakeHost(t)
	st := &nonAtomicReconcileStore{
		MemStore: &platformtest.MemStore{},
		rows: []db.SentAsUser{{
			ID:         7,
			Connector:  "lark",
			LetThrough: json.RawMessage(`{"outcome":"pending","boot_epoch":"prior-boot","claim_key":"inbox:k7"}`),
		}},
		sendState: errors.New("temporary db read failure"),
	}
	h.SetStore(st)
	comp := New(h)
	comp.SetBootEpoch("current-boot")

	comp.ReconcileInterruptedSends(t.Context())
	if len(st.settledIDs) != 0 {
		t.Fatalf("settled sent_as_user rows %v despite SendState error; claim could stay stranded in sending", st.settledIDs)
	}
}

func TestJournalBookApplyingAndAdoptRollBackOnSaveError(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	ix := detachedGrantCard("ix_rb_apply")
	_, fp, err := JournalOccurrence(ix)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("Applying rolls back existing entry on save error", func(t *testing.T) {
		st := &grantMemStore{}
		b := &JournalBook{}
		if err := b.Start(ctx, st, ix, ix.CreatedAt, fp, ix.ExpiresAt); err != nil {
			t.Fatal(err)
		}
		st.putErr = errors.New("pg write timeout")
		if err := b.Applying(ctx, st, ix, ix.CreatedAt, fp); err == nil {
			t.Fatal("Applying expected save error")
		}
		if got := b.List(); len(got) != 1 || got[0].Status != "" {
			t.Fatalf("failed Applying left dirty status in memory: %+v", got)
		}
		st.putErr = nil
		if err := b.Aborted(ctx, st, ix); err != nil {
			t.Fatalf("Aborted after rolled-back Applying: %v", err)
		}
		if len(b.List()) != 0 {
			t.Fatalf("Aborted could not clean entry after failed Applying: %+v", b.List())
		}
	})

	t.Run("Applying rolls back newly upserted entry on save error", func(t *testing.T) {
		st := &grantMemStore{putErr: errors.New("pg write timeout")}
		b := &JournalBook{}
		if err := b.Applying(ctx, st, ix, ix.CreatedAt, fp); err == nil {
			t.Fatal("Applying expected save error")
		}
		if len(b.List()) != 0 {
			t.Fatalf("failed Applying left newly inserted entry in memory: %+v", b.List())
		}
	})

	t.Run("AdoptRecoveredTerminal rolls back entry on save error", func(t *testing.T) {
		st := &grantMemStore{}
		b := &JournalBook{}
		orig := JournalEntry{
			ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
			CreatedAt: now, Fingerprint: fp, Status: "cancelled", Result: "old result", UpdatedAt: now,
		}
		b.SetList([]JournalEntry{orig})
		st.putErr = errors.New("pg write timeout")
		if _, err := b.AdoptRecoveredTerminal(ctx, st, orig, ix, "denied", nil); err == nil {
			t.Fatal("AdoptRecoveredTerminal expected save error")
		}
		if got := b.List()[0]; got.Status != orig.Status || got.Result != orig.Result || !got.UpdatedAt.Equal(orig.UpdatedAt) {
			t.Fatalf("failed AdoptRecoveredTerminal mutated memory entry: got %+v, want %+v", got, orig)
		}
	})
}

type summaryBackfillRecoverPort struct {
	*handoverPort
	onRetainDurable func(JournalEntry) (bool, error)
}

func (p *summaryBackfillRecoverPort) RetainDurableWaiting(_ context.Context, entry JournalEntry) (bool, error) {
	if p.onRetainDurable != nil {
		return p.onRetainDurable(entry)
	}
	return false, nil
}

func TestJournalFlowRecoverKeepsWaitingEntryAfterConcurrentSummaryBackfill(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	ix := proto.Interaction{
		ID: "ix_backfill_wait", MachineID: "mac", SessionID: "s1",
		Kind: proto.IxPermission, ToolName: "persona_settings", Summary: "Enable mode",
		CanClarify: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}

	var flow JournalFlow
	base := newHandoverPort(t, nil, false)
	port := &summaryBackfillRecoverPort{handoverPort: base}
	port.onRetainDurable = func(entry JournalEntry) (bool, error) {
		// Concurrent summary backfill while Recover does not hold flow.Mu.
		flow.RecordRestartInvalidation(port, ctx, ix)
		return true, nil
	}

	flow.Mu.Lock()
	if !flow.LoadLocked(port, ctx) {
		t.Fatal("LoadLocked failed")
	}
	flow.Journal.SetList([]JournalEntry{{
		ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
		CreatedAt: now, WaitingUntil: now.Add(time.Hour), UpdatedAt: now,
	}})
	if err := flow.SaveLocked(port, ctx); err != nil {
		t.Fatal(err)
	}
	flow.Mu.Unlock()

	flow.Recover(port, ctx)

	flow.Mu.Lock()
	defer flow.Mu.Unlock()
	list := flow.Journal.List()
	if len(list) != 1 {
		t.Fatalf("journal list len = %d, want 1", len(list))
	}
	if list[0].Status != "" || list[0].Result != "" {
		t.Fatalf("retained waiting entry was wrongfully terminalized after concurrent summary backfill: %+v", list[0])
	}
}

func TestWaitOneShotPreparedCardRejectsExpiredAndRememberedNonMaintenance(t *testing.T) {
	yes := true
	past := time.Now().UTC().Add(-time.Minute)
	future := time.Now().UTC().Add(time.Hour)

	t.Run("expired non-maintenance card never applies", func(t *testing.T) {
		var applies atomic.Int32
		ix := proto.Interaction{
			ID: "ix_os_exp", Kind: proto.IxPermission, ToolName: "persona_settings",
			CreatedAt: past.Add(-time.Minute), ExpiresAt: past,
		}
		op := approvalops.Operation{
			Apply: func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "applied", nil
			},
		}
		_, err := WaitOneShotPreparedCard(t.Context(), ix, op, func(context.Context, proto.Interaction) (proto.Resolution, error) {
			return proto.Resolution{Allow: &yes}, nil
		})
		if err != nil {
			t.Fatalf("WaitOneShotPreparedCard err = %v", err)
		}
		if applies.Load() != 0 {
			t.Fatalf("expired one-shot card applied %d times, want 0", applies.Load())
		}
	})

	t.Run("remembered authorization cannot approve non-detachable or private prepared card", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			detachable bool
			private    bool
		}{
			{"non-detachable", false, false},
			{"private detachable", true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var applies atomic.Int32
				ix := proto.Interaction{
					ID: "ix_os_rem", Kind: proto.IxPermission, ToolName: "persona_settings",
					Detachable: tc.detachable, Private: tc.private,
					CreatedAt: time.Now().UTC(), ExpiresAt: future,
				}
				op := approvalops.Operation{
					Apply: func(context.Context, proto.Resolution) (string, error) {
						applies.Add(1)
						return "applied", nil
					},
				}
				_, err := WaitOneShotPreparedCard(t.Context(), ix, op, func(context.Context, proto.Interaction) (proto.Resolution, error) {
					return proto.Resolution{Allow: &yes, Remembered: true}, nil
				})
				if err != nil {
					t.Fatalf("WaitOneShotPreparedCard err = %v", err)
				}
				if applies.Load() != 0 {
					t.Fatalf("remembered resolution applied %d times on %s card, want 0", applies.Load(), tc.name)
				}
			})
		}
	})
}

func TestCompositeOneShotMatchScopedRechecksInScopeAndIssueRejectsExpired(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("MatchScoped rejects when inScope becomes false after consume", func(t *testing.T) {
		var book CompositeOneShotBook
		book.issue(testGrant("cos_scope_toctou", "exact text", now), now)
		calls := 0
		scope := func(_, _, _, _ string) (active, inScope bool) {
			calls++
			if calls == 1 {
				return true, true
			}
			return true, false
		}
		if _, ok := book.MatchScoped(now, "larkcli", "bot", testChatTarget, "exact text", scope, true); ok {
			t.Fatal("MatchScoped authorized send after inScope turned false post-consume")
		}
	})

	t.Run("Issue ignores already-expired grant without evicting valid entries", func(t *testing.T) {
		var book CompositeOneShotBook
		for i := 0; i < CompositeOneShotMaxGrants; i++ {
			g := testGrant(fmt.Sprintf("cos_valid_%03d", i), "valid", now)
			g.TodoID = fmt.Sprintf("td_%03d", i)
			g.ExpiresAt = now.Add(time.Duration(i+1) * time.Minute)
			book.issue(g, now)
		}
		expired := testGrant("cos_expired_new", "expired", now.Add(-time.Hour))
		expired.TodoID = "td_expired"
		expired.ExpiresAt = now.Add(-time.Second)
		book.issue(expired, now)

		if got := len(book.Candidates(now, "larkcli", "bot", testChatTarget, "valid")); got != CompositeOneShotMaxGrants {
			t.Fatalf("valid grants after expired Issue = %d, want %d (expired grant must not evict valid grants)", got, CompositeOneShotMaxGrants)
		}
	})
}

func TestDetachedGrantBookExpiredPutAndBlockedOlderGrant(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()

	t.Run("Put replaces expired grant under same ID", func(t *testing.T) {
		st := &grantMemStore{}
		oldIx := detachedGrantCard("ix_reuse")
		oldFP, err := commandgateFingerprintForTest(oldIx)
		if err != nil {
			t.Fatal(err)
		}
		expired := map[string]detachedGrant{
			"ix_reuse": {
				Fingerprint: oldFP,
				CreatedAt:   now.Add(-48 * time.Hour),
				ExpiresAt:   now.Add(-24 * time.Hour),
			},
		}
		raw, _ := json.Marshal(expired)
		st.vals = map[string][]byte{DetachedGrantSetting: raw}

		// Same fingerprint after expiry must refresh ExpiresAt so Consume succeeds.
		b := &DetachedGrantBook{}
		if err := b.Put(ctx, st, oldIx, proto.Resolution{}); err != nil {
			t.Fatalf("Put same fingerprint over expired grant: %v", err)
		}
		retry := oldIx
		retry.ID = "ix_reuse_retry"
		if _, ok, err := b.Consume(ctx, st, retry, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {}); err != nil || !ok {
			t.Fatalf("Consume after refreshing expired grant = (ok=%v, err=%v), want (true, nil)", ok, err)
		}

		// Different fingerprint under expired ID must also succeed.
		st.vals[DetachedGrantSetting] = raw
		b2 := &DetachedGrantBook{}
		newIx := detachedGrantCard("ix_reuse")
		newIx.ToolInput = json.RawMessage(`{"command":"printf refreshed"}`)
		if err := b2.Put(ctx, st, newIx, proto.Resolution{}); err != nil {
			t.Fatalf("Put different fingerprint over expired grant: %v", err)
		}
	})

	t.Run("Consume skips older non-approved grant to consume newer approved grant", func(t *testing.T) {
		st := &grantMemStore{}
		b := &DetachedGrantBook{}
		ix1 := detachedGrantCard("ix_blocked_old")
		ix2 := detachedGrantCard("ix_approved_new")
		if err := b.Put(ctx, st, ix1, proto.Resolution{}); err != nil {
			t.Fatal(err)
		}
		// Ensure ix2 sorts after ix1.
		b.Lock()
		g1 := b.grants[ix1.ID]
		g1.CreatedAt = now.Add(-10 * time.Minute)
		b.grants[ix1.ID] = g1
		b.Unlock()
		if err := b.Put(ctx, st, ix2, proto.Resolution{}); err != nil {
			t.Fatal(err)
		}

		lookup := func(_ context.Context, id, _ string, _ time.Time) (string, string, bool, bool, error) {
			if id == ix1.ID {
				return "denied", "denied by owner", true, true, nil
			}
			return "approved", "approved by owner", true, true, nil
		}
		retry := ix2
		retry.ID = "ix_retry_call"
		res, ok, err := b.Consume(ctx, st, retry, lookup, func(context.Context, string, string, func(string, time.Time) bool) {})
		if err != nil || !ok || res.Allow == nil || !*res.Allow || res.ApprovalID != ix2.ID {
			t.Fatalf("Consume with older denied + newer approved = (res=%+v, ok=%v, err=%v), want Allow for %s", res, ok, err, ix2.ID)
		}
	})
}

func commandgateFingerprintForTest(ix proto.Interaction) (string, error) {
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	if err := b.Put(context.Background(), st, ix, proto.Resolution{}); err != nil {
		return "", err
	}
	b.Lock()
	defer b.Unlock()
	return b.grants[ix.ID].Fingerprint, nil
}

type plainPreparedStore struct {
	*platformtest.MemStore
	state     string
	createdAt time.Time
	expiresAt time.Time
	finishErr error
	finished  int
}

func (s *plainPreparedStore) SavePreparedApproval(context.Context, string, time.Time, time.Time, string, string, string, string, string, []byte) error {
	return nil
}
func (s *plainPreparedStore) UpdatePreparedApprovalExpiry(context.Context, string, time.Time, time.Time, []byte) error {
	return nil
}
func (s *plainPreparedStore) GetPreparedApproval(context.Context, string) (string, time.Time, time.Time, []byte, bool, error) {
	return s.state, s.createdAt, s.expiresAt, nil, true, nil
}
func (s *plainPreparedStore) ClaimPreparedApprovalExecution(context.Context, string, time.Time, time.Time) (bool, string, error) {
	return false, s.state, nil
}
func (s *plainPreparedStore) FinishPreparedApproval(context.Context, string, time.Time, string) error {
	s.finished++
	return s.finishErr
}
func (s *plainPreparedStore) ScanPreparedApprovalsByState(context.Context, string, func(string, time.Time, time.Time, []byte) error) error {
	return nil
}

func TestAuthorizeWithdrawWhitelistAndWithdrawLiveStoreSafety(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	t.Run("AuthorizeMessageSendWithdraw rejects non-message_send liveIx without durable row", func(t *testing.T) {
		h := newFakeHost(t)
		h.SetStore(&platformtest.MemStore{})
		c := New(h)
		bashIx := proto.Interaction{
			ID: "ix_bash_live", Kind: proto.IxPermission, ToolName: "Bash",
			MachineID: "m1", SessionID: "s1", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		_, _, _, err := c.AuthorizeMessageSendWithdraw(ctx, bashIx.ID, "m1", "s1", "obsolete", &bashIx, nil)
		if err == nil {
			t.Fatal("AuthorizeMessageSendWithdraw allowed non-message_send live interaction")
		}
		if strings.Contains(err.Error(), "Bash") {
			t.Fatalf("error leaked tool name: %v", err)
		}
	})

	t.Run("WithdrawLive propagates FinishPreparedApproval error on plain preparedApprovalStore", func(t *testing.T) {
		h := newFakeHost(t)
		writeBoom := errors.New("finish write failed")
		st := &plainPreparedStore{
			MemStore:  &platformtest.MemStore{},
			state:     db.PreparedApprovalPending,
			createdAt: now,
			expiresAt: now.Add(time.Hour),
			finishErr: writeBoom,
		}
		h.SetStore(st)
		c := New(h)
		ix := proto.Interaction{ID: "ix_plain_fail", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
		won, _, _, err := c.WithdrawLive(ctx, ix.ID, ix, true, "obsolete", now.Add(time.Second))
		if won || !errors.Is(err, writeBoom) {
			t.Fatalf("WithdrawLive(write error) = (won=%v, err=%v), want (false, %v)", won, err, writeBoom)
		}
	})

	t.Run("WithdrawLive ignores different occurrence on plain preparedApprovalStore", func(t *testing.T) {
		h := newFakeHost(t)
		st := &plainPreparedStore{
			MemStore:  &platformtest.MemStore{},
			state:     db.PreparedApprovalPending,
			createdAt: now.Add(-10 * time.Minute),
			expiresAt: now.Add(time.Hour),
		}
		h.SetStore(st)
		c := New(h)
		ix := proto.Interaction{ID: "ix_plain_occ", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
		won, _, _, err := c.WithdrawLive(ctx, ix.ID, ix, true, "obsolete", now.Add(time.Second))
		if err != nil || !won {
			t.Fatalf("WithdrawLive(other occurrence) = (won=%v, err=%v), want (true, nil)", won, err)
		}
		if st.finished != 0 {
			t.Fatalf("WithdrawLive finished %d rows belonging to a different occurrence", st.finished)
		}
	})
}

type nonGuardedFinishStore struct {
	*platformtest.MemStore
	state string
}

func (s *nonGuardedFinishStore) SavePreparedApproval(context.Context, string, time.Time, time.Time, string, string, string, string, string, []byte) error {
	return nil
}
func (s *nonGuardedFinishStore) UpdatePreparedApprovalExpiry(context.Context, string, time.Time, time.Time, []byte) error {
	return nil
}
func (s *nonGuardedFinishStore) GetPreparedApproval(context.Context, string) (string, time.Time, time.Time, []byte, bool, error) {
	return s.state, time.Time{}, time.Time{}, nil, true, nil
}
func (s *nonGuardedFinishStore) ClaimPreparedApprovalExecution(context.Context, string, time.Time, time.Time) (bool, string, error) {
	return false, s.state, nil
}
func (s *nonGuardedFinishStore) FinishPreparedApproval(_ context.Context, _ string, _ time.Time, state string) error {
	s.state = state
	return nil
}
func (s *nonGuardedFinishStore) ScanPreparedApprovalsByState(context.Context, string, func(string, time.Time, time.Time, []byte) error) error {
	return nil
}

type dirtyDefaultAliasStore struct {
	*sendFactMemStore
	rows []db.OutboundTargetAlias
}

func (s *dirtyDefaultAliasStore) ExpandOutboundTargetAliasesForDefaultAccount(_ context.Context, _ connectorwire.TargetKind, _, _, _ string) ([]db.OutboundTargetAlias, error) {
	return s.rows, nil
}

func TestSymmetricAliasFilterWakeKeyCollisionAndNoticeUpdateEviction(t *testing.T) {
	t.Run("ExpandTargetAliasesSymmetric enforces kind, active status, and single non-default account", func(t *testing.T) {
		ctx := t.Context()
		target := NewTargetKey("default", connectorwire.TargetKindGroup, "larkcli", "oc_1", "")

		// Wrong kind and conflicted rows must be ignored.
		h := newFakeHost(t)
		h.SetStore(&dirtyDefaultAliasStore{
			sendFactMemStore: newSendFactMemStore(),
			rows: []db.OutboundTargetAlias{
				{
					AccountScope: "acct_1", Kind: connectorwire.TargetKindUserP2P, Status: connectorwire.AliasStatusActive,
					Left:  db.OutboundTargetAliasEndpoint{Connector: "lark", Target: "u1"},
					Right: db.OutboundTargetAliasEndpoint{Connector: "larkcli", Target: "oc_1"},
				},
				{
					AccountScope: "acct_1", Kind: connectorwire.TargetKindGroup, Status: connectorwire.AliasStatusConflicted,
					Left:  db.OutboundTargetAliasEndpoint{Connector: "lark", Target: "feed_bad"},
					Right: db.OutboundTargetAliasEndpoint{Connector: "larkcli", Target: "oc_1"},
				},
			},
		})
		peers, err := New(h).ExpandTargetAliasesSymmetric(ctx, target)
		if err != nil || len(peers) != 1 || peers[0] != target {
			t.Fatalf("wrong-kind/conflicted rows leaked: peers=%+v err=%v", peers, err)
		}

		// Two distinct non-default accounts in returned rows must fail closed.
		h2 := newFakeHost(t)
		h2.SetStore(&dirtyDefaultAliasStore{
			sendFactMemStore: newSendFactMemStore(),
			rows: []db.OutboundTargetAlias{
				{
					AccountScope: "acct_1", Kind: connectorwire.TargetKindGroup, Status: connectorwire.AliasStatusActive,
					Left:  db.OutboundTargetAliasEndpoint{Connector: "lark", Target: "feed_1"},
					Right: db.OutboundTargetAliasEndpoint{Connector: "larkcli", Target: "oc_1"},
				},
				{
					AccountScope: "acct_2", Kind: connectorwire.TargetKindGroup, Status: connectorwire.AliasStatusActive,
					Left:  db.OutboundTargetAliasEndpoint{Connector: "lark", Target: "feed_2"},
					Right: db.OutboundTargetAliasEndpoint{Connector: "larkcli", Target: "oc_1"},
				},
			},
		})
		peers2, err := New(h2).ExpandTargetAliasesSymmetric(ctx, target)
		if err != nil || len(peers2) != 1 || peers2[0] != target {
			t.Fatalf("multi-account rows were merged instead of failing closed: peers=%+v err=%v", peers2, err)
		}
	})

	t.Run("CanonicalTargetKeyForWake does not collide on pipe characters", func(t *testing.T) {
		k1 := CanonicalTargetKeyForWake([]TargetKey{NewTargetKey("acct", connectorwire.TargetKindGroup, "a|b", "c", "")})
		k2 := CanonicalTargetKeyForWake([]TargetKey{NewTargetKey("acct", connectorwire.TargetKindGroup, "a", "b|c", "")})
		if k1 == k2 {
			t.Fatalf("CanonicalTargetKeyForWake collided across pipe separator: %q", k1)
		}
	})

	t.Run("SetCardNotice and ShouldWakeOrigin update existing key at capacity without evicting", func(t *testing.T) {
		comp := New(newFakeHost(t))
		base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		for i := 0; i < maxCardNotices; i++ {
			comp.SetCardNotice(fmt.Sprintf("ix_%04d", i), base.Add(time.Duration(i)*time.Second), "n1")
		}
		// Refreshing an existing key at full capacity must not evict ix_0000.
		comp.SetCardNotice("ix_0001", base.Add(time.Second), "n2")
		if got := comp.CardNotice("ix_0000", base); got != "n1" {
			t.Fatalf("updating existing card notice at capacity evicted ix_0000 (got %q)", got)
		}
		if got := comp.CardNotice("ix_0001", base.Add(time.Second)); got != "n2" {
			t.Fatalf("updated card notice = %q, want n2", got)
		}

		// Fill wakeDedup to maxWakeDedupKeys with future timestamps so prune does not
		// drop entries, then refresh an existing key at full capacity and verify the
		// oldest unrelated key is not evicted.
		comp2 := New(newFakeHost(t))
		comp2.coord.wakeDedup = make(map[string]time.Time, maxWakeDedupKeys)
		for i := 0; i < maxWakeDedupKeys; i++ {
			comp2.coord.wakeDedup[fmt.Sprintf("c_%04d\x00t", i)] = base.Add(time.Duration(i+1) * time.Second)
		}
		if !comp2.ShouldWakeOrigin("c_0001", "t", base) {
			t.Fatal("expected wake to succeed")
		}
		comp2.coord.mu.Lock()
		_, keptOldest := comp2.coord.wakeDedup["c_0000\x00t"]
		comp2.coord.mu.Unlock()
		if !keptOldest {
			t.Fatal("refreshing existing wakeDedup key at capacity evicted c_0000")
		}
	})
}
