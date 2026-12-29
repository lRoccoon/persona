package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	defaultWriterLeaseTTL            = 15 * time.Second
	defaultWriterLeaseRetry          = 250 * time.Millisecond
	writerLeaseWriteReclaimTimeout   = 250 * time.Millisecond
	defaultWriterLeaseReleaseTimeout = 3 * time.Second
	defaultShutdownDrainTimeout      = 5 * time.Second
	handoverMaxMapEntries            = 1024
	handoverDefaultMaxAge            = 24 * time.Hour
)

type managerWriterLeaseStore = dbpools.WriterLeaseStore

func writerLeaseHolderID(managerID string) string {
	return fmt.Sprintf("%s-%s", cmp.Or(managerID, "assistant"), randomHex(8))
}
func acquireManagerWriterLease(ctx context.Context, store managerWriterLeaseStore, holder string, ttl, retry time.Duration, logf func(string, ...any)) (*db.ManagerWriterLease, error) {
	lease, err := dbpools.AcquireWriterLease(db.Control(ctx), store.AcquireManagerWriterLease, holder, cmp.Or(ttl, defaultWriterLeaseTTL), cmp.Or(retry, defaultWriterLeaseRetry), logf)
	if err == nil {
		store.SetWriterLease(lease)
	}
	return lease, err
}
func startWriterLeaseRenewal(ctx context.Context, store managerWriterLeaseStore, lease *db.ManagerWriterLease, ttl time.Duration, onLost func(), logf func(string, ...any)) (func(), *dbpools.WriterLeaseFence) {
	return dbpools.RenewWriterLease(ctx, store.RenewManagerWriterLease, store.ReclaimManagerWriterLease, lease, cmp.Or(ttl, defaultWriterLeaseTTL), onLost, logf)
}
func (s *Service) setWriterLeaseLostHandler(fn func()) { s.writerLease.SetOnLost(fn) }
func (s *Service) boundWriterLease() *db.ManagerWriterLease {
	if store, ok := s.store().(managerWriterLeaseStore); ok {
		return store.WriterLease()
	}
	return nil
}
func (s *Service) observeStoreWriteErr(err error) {
	if !errors.Is(err, db.ErrWriterLeaseLost) || s.writerLease.InPlannedHandover() {
		return
	}
	if store, ok := s.store().(managerWriterLeaseStore); ok {
		dbpools.ObserveWriteLeaseErrPaused(s.runCtx(), store, store.WriterLease(), defaultWriterLeaseTTL, writerLeaseWriteReclaimTimeout,
			s.writerLease.RenewPaused(), s.writerLease.BeginReclaim, s.writerLease.EndReclaim, s.writerLease.LostOnce, s.writerLease.OnLost(), s.logf)
	}
}
func (s *Service) shutdownDrainBudget() time.Duration {
	return cmp.Or(s.shutdownDrain, defaultShutdownDrainTimeout)
}
func (s *Service) drainInflight(timeout time.Duration) bool {
	return drainServiceWork(s, timeout, true)
}
func drainServiceWork(s *Service, timeout time.Duration, stopping bool) bool {
	if stopping {
		s.stopping.Store(true)
	}
	b := &s.relays
	b.mu.Lock()
	for id, t := range b.holds {
		if t != nil {
			t.Stop()
		}
		delete(b.holds, id)
	}
	b.mu.Unlock()
	s.fleet.cards.StopReminders() // the planned times stay, for the card_reminders snapshot
	s.supervise.mu.Lock()
	if stopping {
		s.supervise.stopped = true
	}
	if s.supervise.timer != nil {
		s.supervise.timer.Stop()
		s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
	}
	s.supervise.mu.Unlock()
	timeout = cmp.Or(timeout, defaultShutdownDrainTimeout)
	stage1 := []func(){
		s.schedule().WaitInflight, s.relays.inflight.Wait, s.supervise.sentinelWg.Wait,
		s.parkWatchSweep.Wait, s.agentWaitWg.Wait, s.notifs.deliveryWG.Wait,
		s.tasks.turns.judging.Wait, s.tasks.turns.recover.Wait, s.tasks.outcomeRuns.Wait,
	}
	var stage2 []func()
	if stopping {
		stage1 = append(stage1, s.stopSuperviseTimers, s.approvals.Sends.Stop, func() { waitTaskTimers(s) }, func() { s.flushQuietNotices(context.Background()); s.stopQuietTimers() })
		stage2 = []func(){s.waitInboxTaskTerminal}
	} else {
		stage1 = append(stage1, func() { s.flushQuietNotices(context.Background()) })
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	drained := writerlease.DrainOrdered(timeout, stage1, stage2)
	// Seal even on producer timeout. Handover only waits for the current batch.
	if s.notifs.pushes.Drain(ctx, stopping) && drained {
		return true
	}
	s.logf("drain: timed out after %s waiting for in-flight work (%d scheduled task(s), %d relay handler(s) still running)",
		timeout, s.schedule().InflightCount(), s.relays.inflightCount.Load())
	return false
}
func resumeServiceAfterHandover(s *Service) {
	armRestoredCardReminders(s)
	s.rescheduleSupervision()
}
func newServiceHandoverController(store dbpools.HandoverLeaseStore, handoverStore writerlease.HandoverStore, sess *dbpools.WriterLeaseSession, bh *BusHub, svc *Service, devs Devices, holder string, logf func(string, ...any)) *dbpools.HandoverController {
	drainDevs := func(ctx context.Context) bool {
		if d, ok := devs.(interface{ DrainQueues(context.Context) bool }); ok {
			return d.DrainQueues(ctx)
		}
		return true
	}
	bcastDevs := func(ctx context.Context, msg assistantwire.ManagerHandover) int {
		if d, ok := devs.(interface {
			BroadcastHandover(context.Context, assistantwire.ManagerHandover) int
		}); ok {
			return d.BroadcastHandover(ctx, msg)
		}
		return 0
	}
	coord := dbpools.NewHandoverCoordinator(store, sess, &svc.writerLease, holder, defaultWriterLeaseTTL).
		WithLogf(logf).
		WithPoolProbe(func(ctx context.Context) error {
			_, err := handoverStore.Setting(ctx, db.ManagerWriterLeaseKey, &struct{}{})
			return err
		}).
		WithActiveAudioStreams(func() int { return svc.dictationSocket().ActiveSessions() + svc.calls.ActiveCount(time.Now()) }).
		WithHubNotifier(bh.SendManagerHandover).WithNodesNotifier(bcastDevs).
		WithDrainers(
			func(ctx context.Context) bool {
				return dbpools.WaitAtomicZero(ctx, &bh.answering) && dbpools.WaitAtomicZero(ctx, &svc.nodeAnswering)
			},
			func(ctx context.Context) bool { return dbpools.WaitAtomicZero(ctx, &bh.pending) },
			drainDevs,
			func(d time.Duration) bool { return drainServiceWork(svc, d, false) },
		).
		WithSnapshotHooks(
			func(ctx context.Context, succ, tb string) (int64, error) {
				return CaptureHandoverSnapshotWithTokens(ctx, svc, succ, tb)
			},
			func(ctx context.Context, gen int64) error {
				return HandoverRegistry(svc).MarkRolledBack(ctx, handoverStore, gen)
			},
		).
		WithResumeAfterAbort(func(context.Context) { resumeServiceAfterHandover(svc) })
	return dbpools.NewHandoverController(coord)
}

// HandoverRegistry returns s's Class-C handover snapshot registry, lazily registering all 8 participants.
func HandoverRegistry(s *Service) *writerlease.HandoverRegistry {
	reg := s.writerLease.Handover()
	reg.InitOnce(func() { registerHandoverParticipants(s, reg) })
	return reg
}

// CaptureHandoverSnapshot captures all 8 Class-C participants and writes the SHA-256 verified envelope to assistant.handover.
func CaptureHandoverSnapshot(ctx context.Context, s *Service) (int64, error) {
	return CaptureHandoverSnapshotWithTokens(ctx, s, "", "")
}

// CaptureHandoverSnapshotWithTokens captures all 8 Class-C participants along with one-time handover tokens.
func CaptureHandoverSnapshotWithTokens(ctx context.Context, s *Service, successorToken, takebackToken string) (int64, error) {
	st := s.store()
	if st == nil {
		return 0, nil
	}
	var epoch int64
	if l := s.boundWriterLease(); l != nil {
		epoch = l.Epoch
	}
	return HandoverRegistry(s).CaptureAndSaveWithTokens(ctx, st, epoch, s.build, successorToken, takebackToken, s.logf)
}

// RestoreHandoverSnapshot verifies and restores the latest valid generation from assistant.handover into s.
func RestoreHandoverSnapshot(ctx context.Context, s *Service) (int64, error) {
	st := s.store()
	if st == nil {
		return 0, nil
	}
	return HandoverRegistry(s).RestoreLatest(ctx, st, s.logf)
}

// ConfirmHandoverSnapshot marks generation gen confirmed in assistant.handover so it is not replayed on later crashes.
func ConfirmHandoverSnapshot(ctx context.Context, s *Service, gen int64) error {
	st := s.store()
	if st == nil || gen <= 0 {
		return nil
	}
	return HandoverRegistry(s).ConfirmGeneration(ctx, st, gen)
}

type handoverCardReminder struct {
	Reminded bool
	RemindAt time.Time
}
type handoverStallRef struct{ Todo, Tag, Key, Machine, Session string }
type handoverHold struct {
	At                time.Time
	Machine, Relay    string
	Released, Visible bool
	Stalled           []handoverStallRef
}
type handoverPendingMeta struct {
	To, Urgency string
	Until       time.Time
}
type handoverFailSeen struct {
	At time.Time
	To string
}
type handoverWakeRec struct {
	Key string
	At  time.Time
	Seq uint64
}
type handoverSuperviseMem struct {
	Batch, Told, TodoTold map[string]time.Time
	Sent, Asks            map[string]string
	Interval              time.Duration
	Last, Outage          time.Time
	EndedHolds            map[string]handoverHold
	PendingMeta           map[string]handoverPendingMeta
	FailSeen              map[string]handoverFailSeen
	Wakes                 map[string]handoverWakeRec
}
type handoverOwnerTurn struct {
	Msg                      string
	At                       time.Time
	Working, SinceInput, Agy bool
}
type handoverRelayMem struct {
	db.DeliveryTries  // its fields are the payload's own
	Sent, A2A         map[string][]time.Time
	Woke, Quoted, Rnd map[string]time.Time
	Owner             map[string]handoverOwnerTurn
	Announced         []string
}
type handoverChannelPush struct {
	Answered, Notified map[string]time.Time
	StopSigs, Turns    []byte
}

func registerHandoverParticipants(s *Service, reg *writerlease.HandoverRegistry) {
	const lim = handoverMaxMapEntries
	reg.Register(writerlease.NewParticipant("schedule_mem", s.schedule().HandoverSnapshot, s.schedule().HandoverRestore))
	inboxSnap, inboxRestore := inboxTaskTermHandover(s)
	reg.Register(writerlease.NewParticipant("inbox_task_events", inboxSnap, inboxRestore))
	reg.Register(writerlease.NewParticipant("notif_followups", s.notifs.followups.HandoverSnapshot, s.notifs.followups.HandoverRestore))
	reg.Register(writerlease.NewParticipant("agent_send_waits", func(context.Context) (int, []byte, error) {
		return s.tasks.replyWaits.Snapshot(time.Now(), lim)
	}, func(_ context.Context, ver int, raw []byte) error {
		return s.tasks.replyWaits.Restore(ver, raw, time.Now())
	}))
	reg.Register(writerlease.NewParticipant("card_reminders", func(context.Context) (int, []byte, error) {
		now, out := time.Now(), map[string]handoverCardReminder{}
		reg.ForEachDeferredCardReminder(now, func(c string, rem bool, at time.Time) { out[c] = handoverCardReminder{rem, at.UTC()} })
		for id, r := range s.fleet.cards.PlannedReminders() {
			out[id] = handoverCardReminder{r.Sent(), r.Due().UTC()}
		}
		raw, err := writerlease.MarshalHandoverJSON(writerlease.CapMap(out, lim))
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var in map[string]handoverCardReminder
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &in); err != nil {
			return err
		}
		now := time.Now()
		// Never start reminder timers inside Restore (Stage-A probation has zero side effects).
		for card, r := range in {
			if !r.Reminded || !s.fleet.cards.NoteReminded(card) {
				reg.StoreCardReminder(card, r.Reminded, r.RemindAt, now)
			}
		}
		return nil
	}))
	reg.Register(writerlease.NewParticipant("supervise_mem", func(context.Context) (int, []byte, error) {
		now, cut, b := time.Now(), time.Now().Add(-handoverDefaultMaxAge), &s.supervise
		pendingMeta := map[string]handoverPendingMeta{}
		reg.ForEachDeferredSuperviseMeta(now, func(k, to string, until time.Time, urg string) {
			pendingMeta[k] = handoverPendingMeta{to, urg, until.UTC()}
		})
		b.mu.Lock()
		d := handoverSuperviseMem{
			Batch: writerlease.PruneTimeMap(b.batch, cut, lim), Told: writerlease.PruneTimeMap(b.told, cut, lim), TodoTold: writerlease.PruneTimeMap(b.todoTold, cut, lim),
			Sent: writerlease.CapMap(b.sent, lim), Asks: writerlease.CapMap(b.asks, lim),
			Interval: b.batchInterval, Last: b.last.UTC(), Outage: b.lastOutageSince.UTC(),
			EndedHolds: map[string]handoverHold{}, PendingMeta: pendingMeta, FailSeen: map[string]handoverFailSeen{}, Wakes: map[string]handoverWakeRec{},
		}
		for k, h := range b.endedUncertainHolds {
			if h.active(now) {
				hh := handoverHold{h.At.UTC(), h.Machine, h.RelayID, h.PushReleased, h.Visible, make([]handoverStallRef, 0, len(h.Stalled))}
				for _, sr := range h.Stalled {
					hh.Stalled = append(hh.Stalled, handoverStallRef{sr.Todo, sr.Kind, sr.Key, sr.Machine, sr.Session})
				}
				d.EndedHolds[k] = hh
			}
		}
		for k, g := range b.pending {
			if g.batchTo != "" || !g.batchUntil.IsZero() || g.digestUrgency != "" {
				d.PendingMeta[k] = handoverPendingMeta{g.batchTo, g.digestUrgency, g.batchUntil.UTC()}
			}
		}
		for k, fs := range b.failSeen {
			if !fs.at.Before(cut) {
				d.FailSeen[k] = handoverFailSeen{fs.at.UTC(), fs.to}
			}
		}
		for k, iw := range b.investigationWakes {
			if !iw.at.Before(cut) {
				d.Wakes[k] = handoverWakeRec{iw.key, iw.at.UTC(), iw.seq}
			}
		}
		b.mu.Unlock()
		d.EndedHolds, d.PendingMeta = writerlease.CapMap(d.EndedHolds, lim), writerlease.CapMap(d.PendingMeta, lim)
		d.FailSeen, d.Wakes = writerlease.CapMap(d.FailSeen, lim), writerlease.CapMap(d.Wakes, lim)
		raw, err := writerlease.MarshalHandoverJSON(d)
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverSuperviseMem
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		now, cut, b, defMeta := time.Now(), time.Now().Add(-handoverDefaultMaxAge), &s.supervise, map[string]handoverPendingMeta{}
		b.mu.Lock()
		b.init()
		if d.Interval > 0 {
			b.batchInterval = d.Interval
		}
		if d.Last.After(b.last) {
			b.last = d.Last
		}
		if d.Outage.After(b.lastOutageSince) {
			b.lastOutageSince = d.Outage
		}
		writerlease.CopyMapInto(&b.batch, writerlease.PruneTimeMap(d.Batch, cut, lim))
		writerlease.CopyMapInto(&b.told, writerlease.PruneTimeMap(d.Told, cut, lim))
		writerlease.CopyMapInto(&b.todoTold, writerlease.PruneTimeMap(d.TodoTold, cut, lim))
		writerlease.CopyMapInto(&b.sent, d.Sent)
		s.tasks.replyWaits.ObserveRestored(nil, d.Sent)
		writerlease.CopyMapInto(&b.asks, d.Asks)
		for k, hh := range d.EndedHolds {
			h := supervisionHold{At: hh.At, Machine: hh.Machine, RelayID: hh.Relay, PushReleased: hh.Released, Visible: hh.Visible}
			for _, sr := range hh.Stalled {
				h.Stalled = append(h.Stalled, supervisionStallRef{sr.Todo, sr.Tag, sr.Key, sr.Machine, sr.Session})
			}
			if h.active(now) {
				writerlease.SetMapEntry(&b.endedUncertainHolds, k, h)
			}
		}
		for k, m := range d.PendingMeta {
			if g, ok := b.pending[k]; ok {
				g.batchTo, g.batchUntil, g.digestUrgency = m.To, m.Until, m.Urgency
				b.pending[k] = g
			} else {
				defMeta[k] = m
			}
		}
		for k, fs := range d.FailSeen {
			if !fs.At.Before(cut) {
				b.failSeen[k] = failSeen{fs.At, fs.To}
			}
		}
		for k, iw := range d.Wakes {
			if !iw.At.Before(cut) {
				writerlease.SetMapEntry(&b.investigationWakes, k, investigationWakeRecord{iw.Key, iw.At, iw.Seq})
			}
		}
		b.mu.Unlock()
		for k, m := range defMeta {
			reg.StoreSuperviseMeta(k, m.To, m.Until, m.Urgency, now)
		}
		return nil
	}))
	reg.Register(writerlease.NewParticipant("relay_mem", func(context.Context) (int, []byte, error) {
		cut, b := time.Now().Add(-handoverDefaultMaxAge), &s.relays
		b.mu.Lock()
		d := handoverRelayMem{
			Sent: writerlease.PackPairTimes(b.sent, cut, lim, 64), A2A: writerlease.PackPairTimes(b.a2aSent, cut, lim, 64),
			Woke: writerlease.PruneTimeMap(b.woke, cut, lim), Quoted: writerlease.PruneTimeMap(b.quoted, cut, lim), Rnd: writerlease.PruneTimeMap(b.roundsFrom, cut, lim),
			DeliveryTries: b.tries.Snapshot(cut, lim, 64), Owner: map[string]handoverOwnerTurn{},
		}
		for k, ot := range b.ownerTurns {
			if !ot.at.Before(cut) {
				d.Owner[k] = handoverOwnerTurn{ot.clientMsgID, ot.at.UTC(), ot.working, ot.workingSinceInput, ot.agyStatusUnknown}
			}
		}
		if len(b.ownerNoticeAnnounced) > 0 {
			keys := slices.Sorted(maps.Keys(b.ownerNoticeAnnounced))
			d.Announced = keys[:min(len(keys), lim)]
		}
		b.mu.Unlock()
		d.Owner = writerlease.CapMap(d.Owner, lim)
		raw, err := writerlease.MarshalHandoverJSON(d)
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverRelayMem
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		cut, b := time.Now().Add(-handoverDefaultMaxAge), &s.relays
		b.mu.Lock()
		defer b.mu.Unlock()
		writerlease.UnpackPairTimes(&b.sent, d.Sent, cut)
		writerlease.UnpackPairTimes(&b.a2aSent, d.A2A, cut)
		writerlease.CopyMapInto(&b.woke, writerlease.PruneTimeMap(d.Woke, cut, lim))
		writerlease.CopyMapInto(&b.quoted, writerlease.PruneTimeMap(d.Quoted, cut, lim))
		writerlease.CopyMapInto(&b.roundsFrom, writerlease.PruneTimeMap(d.Rnd, cut, lim))
		b.tries.Restore(d.DeliveryTries, cut, lim, 64)
		for k, ot := range d.Owner {
			if !ot.At.Before(cut) {
				writerlease.SetMapEntry(&b.ownerTurns, k, ownerTurn{ot.Msg, ot.At, ot.Working, ot.SinceInput, ot.Agy})
			}
		}
		for _, k := range d.Announced {
			writerlease.SetMapEntry(&b.ownerNoticeAnnounced, k, struct{}{})
		}
		return nil
	}))
	reg.Register(writerlease.NewParticipant("channel_and_push_mem", func(context.Context) (int, []byte, error) {
		now, cut := time.Now(), time.Now().Add(-handoverDefaultMaxAge)
		keep := func(at time.Time) bool { return !at.Before(cut) }
		s.chans.mu.Lock()
		ans, not := s.chans.mem.HandoverSnapshot(keep, lim)
		s.chans.mu.Unlock()
		sigsRaw, err := s.fleet.done.StopSigsSnapshot()
		if err != nil {
			return 1, nil, err
		}
		turnsRaw, err := s.fleet.done.HandoverSnapshot(now)
		if err != nil {
			return 1, nil, err
		}
		raw, err := writerlease.MarshalHandoverJSON(handoverChannelPush{ans, not, sigsRaw, turnsRaw})
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverChannelPush
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		now, cut := time.Now(), time.Now().Add(-handoverDefaultMaxAge)
		keep := func(at time.Time) bool { return !at.Before(cut) }
		s.chans.mu.Lock()
		s.chans.mem.HandoverRestore(d.Answered, d.Notified, keep)
		s.chans.mu.Unlock()
		if err := s.fleet.done.RestoreStopSigs(d.StopSigs); err != nil {
			return err
		}
		if len(d.Turns) > 0 {
			return s.fleet.done.HandoverRestore(d.Turns, now)
		}
		return nil
	}))
}
