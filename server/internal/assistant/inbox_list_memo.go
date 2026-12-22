package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// Under inboxBook.mu, publishItem covers membership and replacement. Mutations forget
// the item at touched, at saveInboxPrepared (before waiting, on capture and after rollback),
// and before intervening calls (chainAdd, putEvent, startInboxAgents). All invalidate both
// the row bytes and the ordered list, including a list still encoding outside the lock.
func (b *inboxBook) publishItem(id string, it *InboxItem) {
	if prev := b.items[id]; prev != nil && prev != it {
		b.closing.Finish(prev, false, nil)
	}
	b.items[id] = it
	b.listMemo.forget(id)
}

func (m *inboxListMemo) forget(id string) {
	delete(m.kept, id)
	m.current.Invalidate(id)
}

// inboxListMemoOn: off, GET /api/v1/inbox encodes every item again, as before the memo.
const inboxListMemoOn = true

// inboxMemoVerify is set by the package's tests (TestMain): every list also encodes each kept item again and notes a
// difference (inboxMemoStale), so a change of an item that forgets nothing (touched, chainAdd, saveInboxPrepared)
// fails the run.
var inboxMemoVerify bool

// inboxListMemo is the items' kept bytes, under inboxBook.mu.
type inboxListMemo struct {
	current inboxview.Current
	kept    map[string]inboxListed
	tok     uint64 // the last token handed to an encoding in flight
	encoded int    // items encoded for a GET so far (tests)
}

// inboxListed is one item's bytes as listed, for that item (pointer): nil raw is an encoding in flight, stored only by
// the GET holding tok, and only while nothing forgot it meanwhile. lean is the item as a list asked with chain=last
// lists it (leanListed): the same slice as raw unless the item is done with more than one chain entry.
type inboxListed struct {
	it   *InboxItem
	raw  []byte
	lean []byte
	tok  uint64
}

// leanListed is a listed copy as a list asked with chain=last lists it (#4742): a done item keeps its newest chain
// entry and says how many it has. Nearly every listed item is a done one, kept for undo; their chains were about half
// of a busy hub's list (1.7 of 3.5 MB), and an app draws one only when the item is opened, where it reads the item
// itself. nil when the copy is listed the same either way.
func leanListed(c *InboxItem) *InboxItem {
	if c.DoneAt == nil || len(c.Chain) < 2 {
		return nil
	}
	l := *c
	l.Chain, l.ChainCount = c.Chain[len(c.Chain)-1:], len(c.Chain)
	return &l
}

// keepWithoutFoldedNoise keeps handoffs so conversations can show their wrap-up chips.
func (it *InboxItem) keepWithoutFoldedNoise() bool {
	return len(it.Handoffs) > 0 || it.status() != StatusNoise || it.nowKey() != NowFolded
}

// forgetListed drops the kept bytes of the items changed, under b.mu.
func (b *inboxBook) forgetListed(changed []*InboxItem) {
	for _, it := range changed {
		b.listMemo.forget(it.ID)
	}
}

// inboxListRow is one listed item of a GET: its bytes, or the copy to encode once b.mu is let go.
type inboxListRow struct {
	id  string // Copy under the lock. A committed post can replace the entire item.
	it  *InboxItem
	at  time.Time
	raw []byte
	c   *InboxItem
	tok uint64
}

// inboxListRaw is inboxListAt as GET /api/v1/inbox writes it: each item's JSON, newest first, and as_of. Only the
// items without kept bytes are copied (under b.mu) and encoded (after it). False when an item cannot be encoded.
func (s *Service) inboxListRaw(all bool) ([][]byte, time.Time, bool) {
	out, _, now, ok := s.inboxListBytes(inboxShape{all: all}, false, nil)
	return out, now, ok
}

// inboxListBytes returns the base JSON. Projection inputs, when requested, are captured under the same lock.
func (s *Service) inboxListBytes(shape inboxShape, withIDs bool, hints *inboxview.Hints) ([][]byte, []string, time.Time, bool) {
	all := shape.all
	b := &s.inbox
	m := &b.listMemo
	b.mu.Lock()
	now := time.Now()
	shape.read.Acquired(now)
	cutoff := now.Add(-inboxKeepDone)
	if inboxMemoVerify && shape.read != nil {
		for id, e := range m.kept {
			if e.it != b.items[id] {
				m.forget(id)
			} else if e.raw != nil {
				verifyListed(e.it, e.raw, e.lean)
			}
		}
	}
	if raw, ids, hit := m.current.Lookup(shape.read, shape.view(), len(b.items), cutoff, hints); hit {
		b.mu.Unlock()
		shape.read.Released()
		return raw, ids, now, true
	}
	var cut inboxDoneCut
	var duplicates inboxLarkDuplicates
	items := inboxview.SingleEdit(shape.read, b.items, func(it *InboxItem) (string, bool) {
		return it.Source, it.DoneAt == nil && inboxShows(it, cutoff, cut, all) && (!shape.omitFolded || it.keepWithoutFoldedNoise())
	}, func(it *InboxItem) time.Time { return it.UpdatedAt })
	if items == nil {
		items = b.items
		cut = b.listedDoneCut(cutoff, all)
		duplicates = b.larkDuplicates(cutoff, cut, all)
	}
	if m.kept == nil {
		m.kept = make(map[string]inboxListed, len(b.items))
	}
	visible := func(it *InboxItem) bool { return !duplicates.hidden[it.ID] && inboxShows(it, cutoff, cut, all) }
	items = inboxview.SelectInitial(shape.read, items, visible, func(it *InboxItem) (time.Time, bool) { return it.UpdatedAt, it.status() == StatusAction })
	rows := make([]inboxListRow, 0, len(items))
	misses := 0
	for _, it := range items {
		shape.read.Observe(it.ID, it.Source, it.DoneAt)
		if !visible(it) {
			continue
		}
		it.arrived(now)
		if shape.omitFolded && !it.keepWithoutFoldedNoise() {
			continue
		}
		row := inboxListRow{id: it.ID, it: it, at: it.UpdatedAt}
		if shape.owner {
			hints.Capture(it.ID, inboxViewItem(it))
		}
		if _, linked := duplicates.related[it.ID]; linked {
			// This copy depends on another row. Keep the ordinary memo item-local.
			c := it.listed()
			duplicates.link(&c)
			row.c = &c
		} else if e := m.kept[it.ID]; e.it == it && e.raw != nil {
			row.raw = e.raw
			if shape.lean {
				row.raw = e.lean
			}
			if inboxMemoVerify && shape.read == nil {
				verifyListed(it, e.raw, e.lean)
			}
		} else {
			c := it.listed()
			m.tok++
			row.c, row.tok = &c, m.tok
			m.kept[it.ID] = inboxListed{it: it, tok: m.tok}
			misses++
		}
		rows = append(rows, row)
	}
	if len(m.kept) > len(b.items) { // items gone some other way than drop (a new item's row undone)
		for id, e := range m.kept {
			if b.items[id] != e.it {
				delete(m.kept, id)
			}
		}
	}
	b.mu.Unlock()
	shape.read.Released()
	slices.SortFunc(rows, func(x, y inboxListRow) int { return inboxview.CompareListRows(x.at, x.id, y.at, y.id) })
	out := make([][]byte, len(rows))
	var encoded []inboxListed // the misses' bytes, both shapes, to keep (tok is the row's)
	if misses > 0 {
		encoded = make([]inboxListed, 0, misses)
	}
	var ids []string
	withIDs = withIDs || shape.owner && len(*hints) > 0
	if withIDs {
		ids = make([]string, len(rows))
	}
	for i := range rows {
		if withIDs {
			ids[i] = rows[i].id
		}
		if rows[i].c != nil {
			raw, err := json.Marshal(rows[i].c) // by pointer, as an element of the []InboxItem it was encoded in
			if err != nil {
				return nil, nil, now, false
			}
			lean := raw
			if l := leanListed(rows[i].c); l != nil {
				if lean, err = json.Marshal(l); err != nil {
					return nil, nil, now, false
				}
			}
			if rows[i].tok != 0 {
				encoded = append(encoded, inboxListed{it: rows[i].it, raw: raw, lean: lean, tok: rows[i].tok})
			}
			rows[i].raw = raw
			if shape.lean {
				rows[i].raw = lean
			}
		}
		out[i] = rows[i].raw
	}
	ids, out = shape.read.Splice(ids, out, hints)
	if misses > 0 || shape.read != nil {
		b.mu.Lock()
		for _, r := range encoded {
			if e, ok := m.kept[r.it.ID]; ok && e.raw == nil && e.tok == r.tok {
				m.kept[r.it.ID] = inboxListed{it: r.it, raw: r.raw, lean: r.lean}
			}
		}
		m.encoded += misses
		m.current.Publish(shape.read, ids, out, hints)
		b.mu.Unlock()
	}
	return out, ids, now, true
}

// inboxListResponse is GET /api/v1/inbox's typed answer when the item memo is off. stored_sources is unknown when the
// store could not supply it; an older client ignores it either way.
type inboxListResponse struct {
	AsOf          time.Time                         `json:"as_of"`
	Items         []InboxItem                       `json:"items"`
	StoredSources *assistantwire.InboxStoredSources `json:"stored_sources,omitempty"`
	Triage        InboxTriage                       `json:"triage"`
	AIVisible     bool                              `json:"ai_visible,omitempty"`
}

// writeInboxList writes GET /api/v1/inbox's answer for all (and POST /api/v1/inbox/refresh's): the bytes
// apierr.WriteJSON writes of inboxListResponse, its keys in declaration order, HTML escaped as encoding/json escapes
// them and a newline at the end, with each item's kept bytes in place.
func (s *Service) writeInboxList(w http.ResponseWriter, r *http.Request, all, omitFolded bool) {
	presence := s.inboxPresence(r)
	if inboxListMemoOn {
		var hints inboxview.Hints
		owner := fullRole(r)
		shape := inboxShape{all: all, owner: owner, omitFolded: omitFolded}
		_, collected := telemetry.ListPhase(r.Context(), telemetry.ListInbox, telemetry.PhaseCollect)
		items, ids, asOf, ok := s.inboxListBytes(shape, owner && s.inboxTodoLinkReader() != nil, &hints)
		collected(len(items))
		if ok {
			if !s.projectInboxBytes(w, r, ids, hints, items) || inboxview.WriteList(w, items, asOf, s.inboxTriageJSON(), presence) {
				return
			}
		}
	}
	var keep func(*InboxItem) bool
	if omitFolded {
		keep = (*InboxItem).keepWithoutFoldedNoise
	}
	items, asOf := s.inboxListWhere(all, keep)
	if s.projectInboxItems(w, r, items) {
		apierr.WriteJSON(w, inboxListResponse{AsOf: asOf, Items: items, StoredSources: presence, Triage: s.inboxTriage()})
	}
}

func (s *Service) inboxTriageJSON() json.RawMessage {
	raw, _ := json.Marshal(s.inboxTriage()) // Triage contains only strings and counts.
	return raw
}

func (s *Service) projectInboxBytes(w http.ResponseWriter, r *http.Request, ids []string, hints inboxview.Hints, raws [][]byte) bool {
	if len(ids) == 0 || !fullRole(r) {
		return true
	}
	ctx, projectedSpan := telemetry.ListPhase(r.Context(), telemetry.ListInbox, telemetry.PhaseProject)
	projected, ok := s.readInboxProjection(w, r.WithContext(ctx), ids, hints)
	projectedSpan(len(ids))
	inboxview.AppendProjections(raws, ids, projected)
	return ok
}

// Tests check memoized rows against fresh encodings even when the whole list hits.
var inboxMemoStale inboxview.Verification

func verifyListed(it *InboxItem, kept, keptLean []byte) {
	c := it.listed()
	lean := leanListed(&c)
	if lean == nil {
		lean = &c
	}
	inboxMemoStale.Check(it.ID, kept, &c)
	inboxMemoStale.Check(it.ID, keptLean, lean)
}

type larkMentionKey struct {
	chat, sender, body string
	minute             time.Time
}

type inboxLarkDuplicates struct {
	hidden  map[string]bool
	related map[string]InboxRelated
}

// larkDuplicates projects a single Inbox row for an unambiguous latest mention.
// The stored rows and their source-specific actions keep their original identity.
// Called under b.mu with the same visibility rules as the list.
func (b *inboxBook) larkDuplicates(cutoff time.Time, cut inboxDoneCut, all bool) inboxLarkDuplicates {
	var duplicates inboxLarkDuplicates
	if !all {
		return duplicates
	}
	type candidates struct {
		cli, other *InboxItem
		ambiguous  bool
	}
	var matches map[larkMentionKey]candidates
	for _, it := range b.items {
		if (it.Source != "larkcli" && it.Source != "larkx") || !inboxShows(it, cutoff, cut, all) {
			continue
		}
		key, ok := larkMentionMatchKey(it)
		if !ok {
			continue
		}
		if matches == nil {
			matches = make(map[larkMentionKey]candidates)
		}
		match := matches[key]
		if it.Source == "larkcli" {
			match.ambiguous = match.ambiguous || match.cli != nil
			match.cli = it
		} else {
			match.ambiguous = match.ambiguous || match.other != nil
			match.other = it
		}
		matches[key] = match
	}
	for _, match := range matches {
		cli, other := match.cli, match.other
		if match.ambiguous || cli == nil || other == nil {
			continue
		}
		// Keep a known working reply route and any separately managed work visible.
		if (cli.Connector.CanReply && !other.Connector.CanReply) ||
			(cli.status() == StatusAction && other.DoneAt == nil && other.status() != StatusAction) ||
			cli.Follow != nil ||
			cli.Handling != nil || cli.Agent != nil || cli.Suggestion != nil || cli.Parent != nil ||
			len(cli.Handoffs) != 0 || len(cli.MergedFrom) != 0 || cli.FolderBy == FolderByUser || cli.TitleBy == TitleByUser {
			continue
		}
		if duplicates.hidden == nil {
			duplicates.hidden = make(map[string]bool)
			duplicates.related = make(map[string]InboxRelated)
		}
		duplicates.hidden[cli.ID] = true
		duplicates.related[other.ID] = InboxRelated{ID: cli.ID, Title: cli.Title, Source: cli.Source}
	}
	return duplicates
}

func (d inboxLarkDuplicates) link(it *InboxItem) {
	ref, ok := d.related[it.ID]
	if ok && !slices.ContainsFunc(it.Related, func(r InboxRelated) bool { return r.ID == ref.ID }) {
		it.Related = append(it.Related, ref)
	}
}

const (
	larkCurrentMessages = inboxread.LarkCurrentMessages
	larkBackground      = inboxread.LarkBackground
)

var larkContextMessageLine = inboxread.LarkContextMessageLine

func larkMentionMatchKey(it *InboxItem) (larkMentionKey, bool) {
	if it.Connector == nil {
		return larkMentionKey{}, false
	}
	tags := make([][3]string, 0, len(it.Connector.Tags))
	for _, tag := range it.Connector.Tags {
		tags = append(tags, [3]string{tag.Key, tag.Name, tag.Value})
	}
	matched, ok := inboxread.MatchLarkMention(it.Source, it.Kind, it.Title, it.Sender, it.Last, it.Preview,
		it.Context, it.UpdatedAt, tags)
	if !ok {
		return larkMentionKey{}, false
	}
	parts := strings.SplitN(matched, "\x00", 4)
	minute, _ := time.Parse(time.RFC3339, parts[2])
	return larkMentionKey{chat: parts[0], sender: parts[1], minute: minute, body: parts[3]}, true
}

// GET /api/v1/inbox lists every open item and the newest inboxListDone of the items done within inboxKeepDone. It
// used to list every item done within inboxKeepDone: after a few thousand were marked done at once, a hub listed
// about 10,000 items (21 MB, 0.8 s), every app downloaded and decoded all of them on every inbox push, and Android's
// bounded reader (4 MiB, 100,000 structural tokens) turned the list down altogether. The done items it no longer
// carries are where they were: GET /api/v1/inbox/done pages every done item from the newest (inbox_history.go),
// GET /api/v1/inbox/{id} reads any of them, and the day counts count them all.
//
// The newest are by done_at, not by updated_at: an old item marked done just now is listed, so a client that marked it
// finds it in the next list (its Undo, its Done row). Ties are by id, so the same items give the same list (the
// merged answer's validator, #4739).

// inboxDoneCut is the oldest done item a list still carries (by done_at, then id): a done item older than it is left
// out. The zero value leaves none out (the window holds at most inboxListDone).
type inboxDoneCut struct {
	at time.Time
	id string
}

// listedDoneCut is where a list of all (connectors' items too) or not cuts the done items within cutoff. Under b.mu.
func (b *inboxBook) listedDoneCut(cutoff time.Time, all bool) inboxDoneCut {
	n := 0
	for _, it := range b.items {
		if doneWithin(it, cutoff, all) {
			n++
		}
	}
	if n <= inboxListDone {
		return inboxDoneCut{}
	}
	done := make([]*InboxItem, 0, n)
	for _, it := range b.items {
		if doneWithin(it, cutoff, all) {
			done = append(done, it)
		}
	}
	slices.SortFunc(done, func(x, y *InboxItem) int { return inboxview.DoneOrder(x.DoneAt, x.ID, y.DoneAt, y.ID) })
	last := done[inboxListDone-1]
	return inboxDoneCut{at: *last.DoneAt, id: last.ID}
}

// doneWithin: a done item within cutoff that a list of all (or not) would show.
func doneWithin(it *InboxItem, cutoff time.Time, all bool) bool {
	return it.DoneAt != nil && !it.DoneAt.Before(cutoff) && (all || it.Connector == nil)
}

// inboxShows says whether a list of all (or not) made with cutoff and cut shows the item.
func inboxShows(it *InboxItem, cutoff time.Time, cut inboxDoneCut, all bool) bool {
	if it.MergedInto != "" { // a member of a merged row: its survivor shows
		return false
	}
	if !all && it.Connector != nil {
		return false
	}
	if it.DoneAt == nil {
		return true
	}
	if it.DoneAt.Before(cutoff) {
		return false
	}
	return cut.at.IsZero() || inboxview.DoneOrder(it.DoneAt, it.ID, &cut.at, cut.id) <= 0
}
