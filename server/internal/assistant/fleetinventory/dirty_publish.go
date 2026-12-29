package fleetinventory

import (
	"encoding/binary"
	"hash/fnv"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// ambientFullRefreshEvery bounds consecutive incremental publishes before forcing one full
	// reconciliation sweep so long-horizon time windows (24h completed counts, 48h upstream marks)
	// stay bounded even under continuous patch streams.
	ambientFullRefreshEvery = 32
	ambientFullRefreshMax   = 5 * time.Minute
)

// DirtyBatch accumulates per-machine dirty session IDs between hub publications.
type DirtyBatch struct {
	full bool
	ids  map[string]struct{}
}

// Record merges delta into the batch; once full, the batch stays full until consumed.
func (b *DirtyBatch) Record(delta devices.SessionDelta) {
	if delta.IsFull() {
		b.full = true
		b.ids = nil
		return
	}
	if b.full {
		return
	}
	for id := range delta.Changed() {
		if b.ids == nil {
			b.ids = make(map[string]struct{}, len(delta.Changed()))
		}
		b.ids[id] = struct{}{}
	}
	for id := range delta.Removed() {
		if b.ids == nil {
			b.ids = make(map[string]struct{}, len(delta.Removed()))
		}
		b.ids[id] = struct{}{}
	}
}

// IsFull reports whether this batch requires a full publish scan.
func (b *DirtyBatch) IsFull() bool { return b == nil || b.full }

// PublishAmbient captures ambient non-row inputs that can alter decorated rows
// or views for sessions outside a narrow devices.SessionDelta.
type PublishAmbient struct {
	archiveMark      uint64
	repRev           uint64
	seenRev          uint64
	todosGen         uint64
	snoozeRev        uint64
	lang             string
	justFinished     time.Duration
	hideDispatched   bool
	supervisedQuiet  bool
	interactionsHash uint64
	heldHash         uint64
	reviewsCount     int
	hideCount        int
	mutedCount       int
	mainSession      string
	mainMachine      string
}

// NewPublishAmbient starts building a comparable ambient signature.
func NewPublishAmbient() PublishAmbient { return PublishAmbient{} }

// WithRevisions records monotonic store/cache revision counters.
func (a PublishAmbient) WithRevisions(archiveMark, repRev, seenRev, todosGen uint64) PublishAmbient {
	a.archiveMark, a.repRev, a.seenRev, a.todosGen = archiveMark, repRev, seenRev, todosGen
	return a
}

// WithSnoozeRev records the monotonic snooze revision counter so snooze mutations invalidate incremental caches.
func (a PublishAmbient) WithSnoozeRev(snoozeRev uint64) PublishAmbient {
	a.snoozeRev = snoozeRev
	return a
}

// WithPolicy records display language and user preference settings.
func (a PublishAmbient) WithPolicy(lang string, justFinished time.Duration, hideDispatched, supervisedQuiet bool) PublishAmbient {
	a.lang, a.justFinished, a.hideDispatched, a.supervisedQuiet = lang, justFinished, hideDispatched, supervisedQuiet
	return a
}

// WithDigests records content digests of pending interactions and held rows.
func (a PublishAmbient) WithDigests(interactionsHash, heldHash uint64) PublishAmbient {
	a.interactionsHash, a.heldHash = interactionsHash, heldHash
	return a
}

// WithCounts records machine-level filter/mute set cardinalities.
func (a PublishAmbient) WithCounts(reviewsCount, hideCount, mutedCount int) PublishAmbient {
	a.reviewsCount, a.hideCount, a.mutedCount = reviewsCount, hideCount, mutedCount
	return a
}

// WithMainRoute records the active main conversation route.
func (a PublishAmbient) WithMainRoute(mainSession, mainMachine string) PublishAmbient {
	a.mainSession, a.mainMachine = mainSession, mainMachine
	return a
}

// InteractionDigestItem is one machine interaction fed into HashInteractions.
type InteractionDigestItem struct {
	id          string
	sessionID   string
	toolName    string
	needsAnswer bool
	createdUnix int64
	title       string
	question    string
}

// NewInteractionDigestItem builds an interaction digest item.
func NewInteractionDigestItem(id, sessionID, toolName string, needsAnswer bool, createdAt time.Time, title, question string) InteractionDigestItem {
	return InteractionDigestItem{
		id: id, sessionID: sessionID, toolName: toolName,
		needsAnswer: needsAnswer, createdUnix: createdAt.UnixNano(),
		title: title, question: question,
	}
}

// InteractionDigestFromProto builds a digest item from a pending interaction and its display form.
func InteractionDigestFromProto(ix, disp proto.Interaction) InteractionDigestItem {
	q := string(disp.ToolInput)
	if len(disp.Questions) > 0 {
		q = disp.Questions[0].Question
	}
	return NewInteractionDigestItem(
		ix.ID, ix.SessionID, ix.ToolName, disp.NeedsAnswer(), ix.CreatedAt,
		disp.Kind+":"+disp.SessionTitle, q+":"+disp.Plan,
	)
}

// HashPendingInteractions returns a stable digest over one machine's pending interaction map.
func HashPendingInteractions(pending []fleetstate.ActiveCardView) uint64 {
	items := make([]InteractionDigestItem, 0, len(pending))
	for _, v := range pending {
		items = append(items, InteractionDigestFromProto(v.Ix(), v.Display()))
	}
	return HashInteractions(items)
}

// HashInteractions returns a stable content+timestamp hash of a machine's interactions.
func HashInteractions(items []InteractionDigestItem) uint64 {
	if len(items) == 0 {
		return 0
	}
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	h := fnv.New64a()
	var buf [8]byte
	for _, it := range items {
		_, _ = h.Write([]byte(it.id))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.sessionID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.toolName))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.title))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.question))
		if it.needsAnswer {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
		binary.LittleEndian.PutUint64(buf[:], uint64(it.createdUnix))
		_, _ = h.Write(buf[:])
	}
	return h.Sum64()
}

// hashUndelivered returns a stable content digest over all fields of a session's undelivered messages
// so in-place state, text, error, retry-count, or next-attempt edits invalidate the row even when count/Rev stay equal.
func hashUndelivered(list []proto.UndeliveredMessage) uint64 {
	if len(list) == 0 {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	for _, u := range list {
		_, _ = h.Write([]byte(u.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(u.State))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(u.Text))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(u.Error))
		_, _ = h.Write([]byte{0})
		binary.LittleEndian.PutUint64(buf[:], uint64(u.Images))
		_, _ = h.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], uint64(u.Attempts))
		_, _ = h.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], uint64(u.At.UnixNano()))
		_, _ = h.Write(buf[:])
		var nextNano uint64
		if u.NextAt != nil {
			nextNano = uint64(u.NextAt.UnixNano())
		}
		binary.LittleEndian.PutUint64(buf[:], nextNano)
		_, _ = h.Write(buf[:])
		var flags byte
		if u.DeleteOnly {
			flags |= 1
		}
		if u.Queued {
			flags |= 2
		}
		_, _ = h.Write([]byte{flags})
	}
	return h.Sum64()
}

// HashHeldRows returns a stable content digest of a machine's display-only held rows,
// including full undelivered-message state, text, and error fields.
func HashHeldRows(held map[string]proto.Session) uint64 {
	if len(held) == 0 {
		return 0
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	h := fnv.New64a()
	var buf [8]byte
	for _, id := range ids {
		row := held[id]
		_, _ = h.Write([]byte(id))
		_, _ = h.Write([]byte{0})
		binary.LittleEndian.PutUint64(buf[:], uint64(row.Rev))
		_, _ = h.Write(buf[:])
		var uh uint64
		if row.Undelivered != nil {
			uh = hashUndelivered(*row.Undelivered)
		}
		binary.LittleEndian.PutUint64(buf[:], uh)
		_, _ = h.Write(buf[:])
	}
	return h.Sum64()
}

// hashReportedModels returns a stable content digest over a session's configured pick -> reported_model map
// so editing or clearing a provider's reported_model marks settled rows dirty without needing a raw node delta.
func hashReportedModels(m map[string]string) uint64 {
	if len(m) == 0 {
		return 0
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := fnv.New64a()
	for _, k := range keys {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(m[k]))
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}

// rowProjectionSig captures every server-projected field that can change on an otherwise
// settled row outside a raw device delta: all Fold.Apply outputs, unified state/quiet/unread/
// archive/attention flags, computed AgentView (phase/counted/rank/reason), full
// Undelivered message content (state/text/error/retry), and configured ReportedModels.
type rowProjectionSig struct {
	underMachine       string
	under              string
	as                 string
	side               string
	hasChildren        bool
	children           proto.SessionChildren
	state              string
	quiet              bool
	unseenResult       bool
	archived           bool
	attentionReason    string
	viewPhase          string
	viewCounted        bool
	viewRank           int
	viewReasonKind     string
	undeliveredHash    uint64
	reportedModelsHash uint64
}

func rowProjectionSigOf(r *proto.Session) rowProjectionSig {
	sig := rowProjectionSig{
		state:           r.State,
		quiet:           r.Quiet,
		unseenResult:    r.UnseenResult,
		archived:        r.Archived,
		attentionReason: r.AttentionReason,
	}
	if r.Undelivered != nil {
		sig.undeliveredHash = hashUndelivered(*r.Undelivered)
	}
	if r.Hierarchy != nil {
		sig.underMachine = r.Hierarchy.FoldedUnderMachineID
		sig.under = r.Hierarchy.FoldedUnder
		sig.as = r.Hierarchy.FoldedAs
		sig.side = r.Hierarchy.FoldedSide
		if r.Hierarchy.Children != nil {
			sig.hasChildren = true
			sig.children = *r.Hierarchy.Children
		}
		if r.Hierarchy.View != nil {
			sig.viewPhase = string(r.Hierarchy.View.Phase)
			sig.viewCounted = r.Hierarchy.View.Counted
			sig.viewRank = r.Hierarchy.View.Rank
			if r.Hierarchy.View.Reason != nil {
				sig.viewReasonKind = string(r.Hierarchy.View.Reason.Kind)
			}
		}
		if len(r.Hierarchy.ReportedModels) > 0 {
			sig.reportedModelsHash = hashReportedModels(r.Hierarchy.ReportedModels)
		}
	}
	return sig
}

func collectRowProjections(list []proto.Session) map[string]rowProjectionSig {
	if len(list) == 0 {
		return nil
	}
	out := make(map[string]rowProjectionSig, len(list))
	for i := range list {
		out[list[i].SessionID] = rowProjectionSigOf(&list[i])
	}
	return out
}

// PublishAmbientState remembers the last published ambient signature, due boundary,
// previously active session IDs, and previously published per-row projection signatures.
type PublishAmbientState struct {
	valid            bool
	sig              PublishAmbient
	nextDue          time.Time
	fullRefreshAfter time.Time
	incrementalCount int
	prevActive       map[string]struct{}
	prevProj         map[string]rowProjectionSig
}

// DirtyBook coordinates per-machine delta cursors, dirty batches, and ambient publish states.
type DirtyBook struct {
	mu           sync.Mutex
	lastDeltaRev map[string]uint64
	pending      map[string]*DirtyBatch
	ambient      map[string]PublishAmbientState
}

// ConsumeDelta fetches machine's incremental delta since the last consumed revision and advances the cursor.
func (d *DirtyBook) ConsumeDelta(machine string, fetch func(sinceRev uint64) (devices.SessionDelta, bool)) devices.SessionDelta {
	return d.consumeDelta(machine, 0, func(sinceRev, _ uint64) (devices.SessionDelta, bool) {
		return fetch(sinceRev)
	})
}

// ConsumeDeltaUntil fetches the delta bounded by untilRev, the revision captured with the event's list snapshot.
// It advances the cursor only to the returned revision, so a slower projection cannot consume a newer event's delta.
func (d *DirtyBook) ConsumeDeltaUntil(machine string, untilRev uint64, fetch func(sinceRev, untilRev uint64) (devices.SessionDelta, bool)) devices.SessionDelta {
	return d.consumeDelta(machine, untilRev, fetch)
}

func (d *DirtyBook) consumeDelta(machine string, untilRev uint64, fetch func(sinceRev, untilRev uint64) (devices.SessionDelta, bool)) devices.SessionDelta {
	d.mu.Lock()
	prevRev := d.lastDeltaRev[machine]
	d.mu.Unlock()
	delta, found := fetch(prevRev, untilRev)
	if !found {
		return devices.NewFullSessionDelta(0)
	}
	d.mu.Lock()
	if d.lastDeltaRev == nil {
		d.lastDeltaRev = map[string]uint64{}
	}
	if delta.Revision() > d.lastDeltaRev[machine] {
		d.lastDeltaRev[machine] = delta.Revision()
	}
	d.mu.Unlock()
	return delta
}

// Note merges delta into machine's pending batch.
func (d *DirtyBook) Note(machine string, delta devices.SessionDelta) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending == nil {
		d.pending = map[string]*DirtyBatch{}
	}
	b := d.pending[machine]
	if b == nil {
		b = &DirtyBatch{}
		d.pending[machine] = b
	}
	b.Record(delta)
}

// Consume removes and returns machine's pending batch. Callers take the batch
// before reading the session snapshot and restore it via RestoreIf on early return.
func (d *DirtyBook) Consume(machine string) *DirtyBatch {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending == nil {
		return nil
	}
	b := d.pending[machine]
	delete(d.pending, machine)
	return b
}

// RestoreIf merges batch back into machine's pending batch when *admitted is false
// so aborted publishes (including full publishes where batch is nil) never drop pending refreshes.
func (d *DirtyBook) RestoreIf(machine string, batch *DirtyBatch, admitted *bool) {
	if admitted != nil && *admitted {
		return
	}
	if batch == nil {
		batch = &DirtyBatch{full: true}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending == nil {
		d.pending = map[string]*DirtyBatch{}
	}
	cur := d.pending[machine]
	if cur == nil {
		d.pending[machine] = batch
		return
	}
	if batch.full || cur.full {
		cur.full = true
		cur.ids = nil
		return
	}
	if len(batch.ids) > 0 {
		if cur.ids == nil {
			cur.ids = make(map[string]struct{}, len(batch.ids))
		}
		maps.Copy(cur.ids, batch.ids)
	}
}

// PreparePublish selects dirty vs full preparation, invokes the chosen preparer, and records ambient state.
func PreparePublish[P any](
	d *DirtyBook, machine string, list []proto.Session, batch *DirtyBatch,
	ambient PublishAmbient, mainSession, mainMachine string, due, now time.Time, patches bool,
	prepareDirty func(map[string]struct{}) (string, P), prepareFull func() (string, P),
) (string, P) {
	var event string
	var payload P
	usedDirty := false
	if patches {
		if dirty := d.DirtyForPublish(machine, list, batch, ambient, mainSession, mainMachine, now); dirty != nil {
			event, payload = prepareDirty(dirty)
			usedDirty = true
		}
	}
	if !usedDirty {
		event, payload = prepareFull()
	}
	d.RecordPublished(machine, list, ambient, due, now, usedDirty)
	return event, payload
}

// DirtyForPublish decides whether this publish may use PrepareDirty. When it returns a non-nil
// map, the caller can pass it to PrepareDirty; nil means fall back to full Prepare.
func (d *DirtyBook) DirtyForPublish(
	machine string, list []proto.Session, batch *DirtyBatch,
	ambient PublishAmbient, mainSession, mainMachine string, now time.Time,
) map[string]struct{} {
	if batch.IsFull() {
		return nil
	}
	prev := d.ambient[machine]
	if !prev.valid || prev.sig != ambient {
		return nil
	}
	if !prev.nextDue.IsZero() && !now.Before(prev.nextDue) {
		return nil
	}
	if !prev.fullRefreshAfter.IsZero() && !now.Before(prev.fullRefreshAfter) {
		return nil
	}
	if prev.incrementalCount >= ambientFullRefreshEvery {
		return nil
	}
	return expandDirtyForPublish(machine, list, batch, prev.prevActive, prev.prevProj, mainSession, mainMachine)
}

// RecordPublished stores the ambient state, active-row set, and projection signatures of the completed publish.
func (d *DirtyBook) RecordPublished(machine string, list []proto.Session, ambient PublishAmbient, due, now time.Time, incremental bool) {
	if d.ambient == nil {
		d.ambient = map[string]PublishAmbientState{}
	}
	prev := d.ambient[machine]
	nextCount := 0
	fullAfter := now.Add(ambientFullRefreshMax)
	if incremental {
		nextCount = prev.incrementalCount + 1
		if !prev.fullRefreshAfter.IsZero() {
			fullAfter = prev.fullRefreshAfter
		}
	}
	d.ambient[machine] = PublishAmbientState{
		valid:            true,
		sig:              ambient,
		nextDue:          due,
		fullRefreshAfter: fullAfter,
		incrementalCount: nextCount,
		prevActive:       collectActiveIDs(list),
		prevProj:         collectRowProjections(list),
	}
}

func isActiveOrTimeSensitiveRow(r *proto.Session) bool {
	return r.Status == proto.StatusWorking || r.Status == proto.StatusBlocked ||
		r.State == proto.StateNeedsYou || r.UnseenResult ||
		r.PendingInteractions > 0 || r.ForegroundStalledSince != 0 ||
		r.BackgroundWorking || r.BackgroundWaiting || r.Work != nil
}

func collectActiveIDs(list []proto.Session) map[string]struct{} {
	var out map[string]struct{}
	for i := range list {
		if isActiveOrTimeSensitiveRow(&list[i]) {
			if out == nil {
				out = make(map[string]struct{}, 8)
			}
			out[list[i].SessionID] = struct{}{}
		}
	}
	return out
}

func expandDirtyForPublish(
	machine string, list []proto.Session, batch *DirtyBatch, prevActive map[string]struct{},
	prevProj map[string]rowProjectionSig, mainSession, mainMachine string,
) map[string]struct{} {
	dirty := make(map[string]struct{}, len(batch.ids)+len(prevActive)+8)
	maps.Copy(dirty, batch.ids)
	maps.Copy(dirty, prevActive)
	if machine == mainMachine && mainSession != "" {
		dirty[mainSession] = struct{}{}
	}
	for i := range list {
		r := &list[i]
		prevSig, existed := prevProj[r.SessionID]
		if isActiveOrTimeSensitiveRow(r) || !existed || rowProjectionSigOf(r) != prevSig {
			dirty[r.SessionID] = struct{}{}
		}
		if _, childDirty := batch.ids[r.SessionID]; childDirty {
			if r.ParentSessionID != "" {
				dirty[r.ParentSessionID] = struct{}{}
			}
			if r.RootSessionID != "" {
				dirty[r.RootSessionID] = struct{}{}
			}
		}
		if r.ParentSessionID != "" {
			if _, parentDirty := batch.ids[r.ParentSessionID]; parentDirty {
				dirty[r.SessionID] = struct{}{}
			}
		}
		if r.RootSessionID != "" {
			if _, rootDirty := batch.ids[r.RootSessionID]; rootDirty {
				dirty[r.SessionID] = struct{}{}
			}
		}
	}
	return dirty
}
